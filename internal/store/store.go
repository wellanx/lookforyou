// Package store keeps posts and bans in a SQLite file.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

type Status string

const (
	StatusDraft     Status = "draft"
	StatusPending   Status = "pending"
	StatusPublished Status = "published"
	StatusRejected  Status = "rejected"
	StatusCancelled Status = "cancelled"
	StatusDeleted   Status = "deleted"
)

var (
	// ErrNotFound means there is no post with the given id.
	ErrNotFound = errors.New("post not found")
	// ErrStale means the post exists but is no longer in the state the caller
	// expected: someone else already acted on it, or it belongs to another author.
	ErrStale = errors.New("post is not in the expected state")
)

type Post struct {
	ID             int64
	AuthorID       int64
	AuthorUsername string
	AuthorName     string
	Text           string
	PhotoFileID    string
	Anonymous      bool
	Status         Status
	// AdminMsgID is the message with moderation buttons in the moderators chat.
	AdminMsgID   int
	ChannelMsgID int
	// Moderator is the display name of whoever made the last decision.
	Moderator string
}

const schema = `
CREATE TABLE IF NOT EXISTS posts (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	author_id       INTEGER NOT NULL,
	author_username TEXT    NOT NULL DEFAULT '',
	author_name     TEXT    NOT NULL DEFAULT '',
	text            TEXT    NOT NULL DEFAULT '',
	photo_file_id   TEXT    NOT NULL DEFAULT '',
	anonymous       INTEGER,
	status          TEXT    NOT NULL,
	admin_msg_id    INTEGER NOT NULL DEFAULT 0,
	channel_msg_id  INTEGER NOT NULL DEFAULT 0,
	moderator       TEXT    NOT NULL DEFAULT '',
	created_at      INTEGER NOT NULL,
	submitted_at    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS posts_author ON posts (author_id, submitted_at);
CREATE TABLE IF NOT EXISTS bans (
	user_id    INTEGER PRIMARY KEY,
	post_id    INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);`

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	// One connection serialises writes, so state transitions never hit SQLITE_BUSY.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// CreateDraft saves a new draft and cancels the author's earlier drafts,
// so an author has at most one draft at a time.
func (s *Store) CreateDraft(p Post, now time.Time) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`UPDATE posts SET status = ? WHERE author_id = ? AND status = ?`,
		StatusCancelled, p.AuthorID, StatusDraft); err != nil {
		return 0, err
	}
	res, err := tx.Exec(`INSERT INTO posts
		(author_id, author_username, author_name, text, photo_file_id, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		p.AuthorID, p.AuthorUsername, p.AuthorName, p.Text, p.PhotoFileID, StatusDraft, now.Unix())
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// ChooseAnonymity records the author's choice. It works once per draft.
func (s *Store) ChooseAnonymity(id, authorID int64, anonymous bool) (Post, error) {
	return s.update(id, `UPDATE posts SET anonymous = ?
		WHERE id = ? AND author_id = ? AND status = ? AND anonymous IS NULL`,
		anonymous, id, authorID, StatusDraft)
}

// Submit moves the author's draft to moderation.
func (s *Store) Submit(id, authorID int64, now time.Time) (Post, error) {
	return s.update(id, `UPDATE posts SET status = ?, submitted_at = ?
		WHERE id = ? AND author_id = ? AND status = ? AND anonymous IS NOT NULL`,
		StatusPending, now.Unix(), id, authorID, StatusDraft)
}

// Unsubmit returns a pending post to draft, for when it could not be
// delivered to the moderators.
func (s *Store) Unsubmit(id int64) error {
	_, err := s.update(id, `UPDATE posts SET status = ?, submitted_at = 0 WHERE id = ? AND status = ?`,
		StatusDraft, id, StatusPending)
	return err
}

func (s *Store) Cancel(id, authorID int64) error {
	_, err := s.update(id, `UPDATE posts SET status = ? WHERE id = ? AND author_id = ? AND status = ?`,
		StatusCancelled, id, authorID, StatusDraft)
	return err
}

// Decide moves a post from one status to another and records who did it.
// It returns ErrStale if the post is not in the from status, which is how
// two moderators pressing a button at once are told apart.
func (s *Store) Decide(id int64, from, to Status, moderator string) (Post, error) {
	return s.update(id, `UPDATE posts SET status = ?, moderator = ? WHERE id = ? AND status = ?`,
		to, moderator, id, from)
}

func (s *Store) SetAdminMessage(id int64, msgID int) error {
	_, err := s.db.Exec(`UPDATE posts SET admin_msg_id = ? WHERE id = ?`, msgID, id)
	return err
}

func (s *Store) SetChannelMessage(id int64, msgID int) error {
	_, err := s.db.Exec(`UPDATE posts SET channel_msg_id = ? WHERE id = ?`, msgID, id)
	return err
}

func (s *Store) Get(id int64) (Post, error) {
	var (
		p    Post
		anon sql.NullBool
	)
	err := s.db.QueryRow(`SELECT id, author_id, author_username, author_name, text, photo_file_id,
		anonymous, status, admin_msg_id, channel_msg_id, moderator FROM posts WHERE id = ?`, id).
		Scan(&p.ID, &p.AuthorID, &p.AuthorUsername, &p.AuthorName, &p.Text, &p.PhotoFileID,
			&anon, &p.Status, &p.AdminMsgID, &p.ChannelMsgID, &p.Moderator)
	if errors.Is(err, sql.ErrNoRows) {
		return Post{}, ErrNotFound
	}
	p.Anonymous = anon.Bool
	return p, err
}

// LastSubmitted returns when the author last sent a post to moderation,
// or the zero time if they never did.
func (s *Store) LastSubmitted(authorID int64) (time.Time, error) {
	var ts int64
	err := s.db.QueryRow(`SELECT COALESCE(MAX(submitted_at), 0) FROM posts WHERE author_id = ?`, authorID).Scan(&ts)
	if err != nil || ts == 0 {
		return time.Time{}, err
	}
	return time.Unix(ts, 0), nil
}

func (s *Store) Ban(userID, postID int64, now time.Time) error {
	_, err := s.db.Exec(`INSERT INTO bans (user_id, post_id, created_at) VALUES (?, ?, ?)
		ON CONFLICT (user_id) DO NOTHING`, userID, postID, now.Unix())
	return err
}

func (s *Store) Unban(userID int64) error {
	_, err := s.db.Exec(`DELETE FROM bans WHERE user_id = ?`, userID)
	return err
}

func (s *Store) IsBanned(userID int64) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM bans WHERE user_id = ?`, userID).Scan(&n)
	return n > 0, err
}

// update runs a conditional UPDATE and returns the post afterwards.
// No matching row means ErrStale.
func (s *Store) update(id int64, query string, args ...any) (Post, error) {
	res, err := s.db.Exec(query, args...)
	if err != nil {
		return Post{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Post{}, err
	}
	if n == 0 {
		return Post{}, ErrStale
	}
	return s.Get(id)
}
