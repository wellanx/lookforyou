package bot

import (
	"errors"
	"fmt"
	"log"
	"math"
	"strings"

	tele "gopkg.in/telebot.v4"

	"ishu-tebya-cu-bot/internal/store"
)

func (b *Bot) onStart(c tele.Context) error {
	if m := c.Message(); m == nil || !m.Private() {
		return nil
	}
	return c.Send(msgStart)
}

// onContent turns a private text or photo message into a draft and asks
// whether to publish it anonymously.
func (b *Bot) onContent(c tele.Context) error {
	m := c.Message()
	if m == nil || !m.Private() || m.Sender == nil {
		return nil
	}

	text, photo := strings.TrimSpace(m.Text), ""
	if m.Photo != nil {
		text, photo = strings.TrimSpace(m.Caption), m.Photo.FileID
	}
	if photo == "" && strings.HasPrefix(text, "/") {
		return c.Send(msgUnknownCommand)
	}

	refusal, err := b.refusal(m.Sender.ID)
	if err != nil {
		return err
	}
	if refusal != "" {
		return c.Send(refusal)
	}

	if m.AlbumID != "" {
		if b.albums.firstSeen(m.AlbumID, b.now()) {
			return c.Send(msgAlbum)
		}
		return nil
	}

	limit := maxText
	if photo != "" {
		limit = maxTextWithPhoto
	}
	if n := telegramLen(text); n > limit {
		return c.Send(fmt.Sprintf(msgTooLong, n, limit))
	}

	id, err := b.store.CreateDraft(store.Post{
		AuthorID:       m.Sender.ID,
		AuthorUsername: m.Sender.Username,
		AuthorName:     displayName(m.Sender),
		Text:           text,
		PhotoFileID:    photo,
	}, b.now())
	if err != nil {
		return err
	}

	markup := &tele.ReplyMarkup{}
	markup.Inline(markup.Row(
		markup.Data(btnAnonymous, cbAnonymous, fmt.Sprint(id)),
		markup.Data(btnSigned, cbSigned, fmt.Sprint(id)),
	))
	return c.Send(msgAskAnonymity, markup)
}

func (b *Bot) onUnsupported(c tele.Context) error {
	if m := c.Message(); m == nil || !m.Private() {
		return nil
	}
	return c.Send(msgUnsupported)
}

// refusal returns the reason this user may not post right now, or "".
func (b *Bot) refusal(userID int64) (string, error) {
	banned, err := b.store.IsBanned(userID)
	if err != nil {
		return "", err
	}
	if banned {
		return msgBanned, nil
	}

	last, err := b.store.LastSubmitted(userID)
	if err != nil {
		return "", err
	}
	if wait := b.cfg.PostCooldown - b.now().Sub(last); !last.IsZero() && wait > 0 {
		return fmt.Sprintf(msgCooldown, int(math.Ceil(wait.Minutes()))), nil
	}
	return "", nil
}

func (b *Bot) onAnonymity(anonymous bool) tele.HandlerFunc {
	return func(c tele.Context) error {
		id, ok := callbackPostID(c)
		if !ok {
			return c.Respond()
		}
		post, err := b.store.ChooseAnonymity(id, c.Sender().ID, anonymous)
		if errors.Is(err, store.ErrStale) {
			return b.staleDraft(c)
		}
		if err != nil {
			return err
		}

		_ = c.Respond()
		_ = c.Delete()
		if _, err := b.tb.Send(c.Sender(), msgPreview); err != nil {
			return err
		}
		_, err = b.sendPost(c.Sender(), post, postButtons(id,
			[2]string{btnSubmit, cbSubmit},
			[2]string{btnCancel, cbCancel},
		))
		return err
	}
}

func (b *Bot) onSubmit(c tele.Context) error {
	id, ok := callbackPostID(c)
	if !ok {
		return c.Respond()
	}
	author := c.Sender()

	refusal, err := b.refusal(author.ID)
	if err != nil {
		return err
	}
	if refusal != "" {
		return c.RespondAlert(refusal)
	}

	post, err := b.store.Submit(id, author.ID, b.now())
	if errors.Is(err, store.ErrStale) {
		return b.staleDraft(c)
	}
	if err != nil {
		return err
	}

	if err := b.sendToModeration(post); err != nil {
		if rerr := b.store.Unsubmit(id); rerr != nil {
			log.Printf("post %d: return to draft: %v", id, rerr)
		}
		_ = c.RespondAlert(msgSubmitFailed)
		return fmt.Errorf("post %d: send to moderators: %w", id, err)
	}

	_ = c.Respond()
	b.removeButtons(c)
	_, err = b.tb.Send(author, msgSubmitted)
	return err
}

func (b *Bot) onCancel(c tele.Context) error {
	id, ok := callbackPostID(c)
	if !ok {
		return c.Respond()
	}
	err := b.store.Cancel(id, c.Sender().ID)
	if errors.Is(err, store.ErrStale) {
		return b.staleDraft(c)
	}
	if err != nil {
		return err
	}
	_ = c.Respond()
	_ = c.Delete()
	_, err = b.tb.Send(c.Sender(), msgCancelled)
	return err
}

func (b *Bot) staleDraft(c tele.Context) error {
	b.removeButtons(c)
	return c.RespondAlert(msgStaleDraft)
}

func (b *Bot) removeButtons(c tele.Context) {
	if m := c.Message(); m != nil {
		_, _ = b.tb.EditReplyMarkup(m, nil)
	}
}
