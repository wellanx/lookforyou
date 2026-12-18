// Package bot implements the "Ищу тебя ЦУ" flow: authors send posts in a
// private chat, moderators approve them, and approved posts go to the channel.
package bot

import (
	"fmt"
	"log"
	"strconv"
	"sync"
	"time"

	tele "gopkg.in/telebot.v4"
	"gopkg.in/telebot.v4/middleware"

	"ishu-tebya-cu-bot/internal/config"
	"ishu-tebya-cu-bot/internal/store"
)

// Callback button identifiers. The post id travels as the button payload.
const (
	cbAnonymous = "anon"
	cbSigned    = "signed"
	cbSubmit    = "submit"
	cbCancel    = "cancel"
	cbPublish   = "publish"
	cbReject    = "reject"
	cbDelete    = "delete"
	cbBan       = "ban"
)

type Bot struct {
	tb      *tele.Bot
	store   *store.Store
	cfg     config.Config
	channel *tele.Chat
	admins  tele.ChatID
	now     func() time.Time
	albums  albumSet
}

// New checks that the bot can see the channel and the moderators chat,
// then registers all handlers on tb.
func New(tb *tele.Bot, st *store.Store, cfg config.Config) (*Bot, error) {
	channel, err := tb.ChatByID(cfg.ChannelID)
	if err != nil {
		return nil, fmt.Errorf("channel %d is not reachable (is the bot an admin there?): %w", cfg.ChannelID, err)
	}
	if _, err := tb.ChatByID(cfg.AdminChatID); err != nil {
		return nil, fmt.Errorf("moderators chat %d is not reachable (is the bot a member?): %w", cfg.AdminChatID, err)
	}

	b := &Bot{
		tb:      tb,
		store:   st,
		cfg:     cfg,
		channel: channel,
		admins:  tele.ChatID(cfg.AdminChatID),
		now:     time.Now,
	}

	tb.Use(middleware.Recover())

	tb.Handle("/start", b.onStart)
	tb.Handle("/help", b.onStart)
	tb.Handle("/unban", b.onUnban)
	tb.Handle(tele.OnText, b.onContent)
	tb.Handle(tele.OnPhoto, b.onContent)
	tb.Handle(tele.OnMedia, b.onUnsupported)

	tb.Handle("\f"+cbAnonymous, b.onAnonymity(true))
	tb.Handle("\f"+cbSigned, b.onAnonymity(false))
	tb.Handle("\f"+cbSubmit, b.onSubmit)
	tb.Handle("\f"+cbCancel, b.onCancel)

	tb.Handle("\f"+cbPublish, b.onPublish)
	tb.Handle("\f"+cbReject, b.onReject)
	tb.Handle("\f"+cbDelete, b.onDelete)
	tb.Handle("\f"+cbBan, b.onBan)

	return b, nil
}

// sendPost sends the post the way it looks in the channel: a photo with a
// caption, or a plain message.
func (b *Bot) sendPost(to tele.Recipient, p store.Post, markup *tele.ReplyMarkup) (*tele.Message, error) {
	opts := &tele.SendOptions{
		ParseMode:             tele.ModeHTML,
		ReplyMarkup:           markup,
		DisableWebPagePreview: true,
	}
	body := renderPost(p)
	if p.PhotoFileID != "" {
		photo := &tele.Photo{File: tele.File{FileID: p.PhotoFileID}, Caption: body}
		return b.tb.Send(to, photo, opts)
	}
	return b.tb.Send(to, body, opts)
}

// notify messages an author. A failure only means they blocked the bot,
// so it is logged and never stops moderation.
func (b *Bot) notify(userID int64, text string) {
	if _, err := b.tb.Send(tele.ChatID(userID), text, tele.NoPreview); err != nil {
		log.Printf("notify user %d: %v", userID, err)
	}
}

func postButtons(id int64, buttons ...[2]string) *tele.ReplyMarkup {
	markup := &tele.ReplyMarkup{}
	rows := make([]tele.Row, 0, len(buttons))
	for _, btn := range buttons {
		rows = append(rows, markup.Row(markup.Data(btn[0], btn[1], strconv.FormatInt(id, 10))))
	}
	markup.Inline(rows...)
	return markup
}

func callbackPostID(c tele.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Data(), 10, 64)
	return id, err == nil
}

// albumSet remembers recently seen media groups, so an album of ten photos
// gets one reply instead of ten.
type albumSet struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func (a *albumSet) firstSeen(id string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, t := range a.seen {
		if now.Sub(t) > time.Minute {
			delete(a.seen, k)
		}
	}
	if _, ok := a.seen[id]; ok {
		return false
	}
	if a.seen == nil {
		a.seen = make(map[string]time.Time)
	}
	a.seen[id] = now
	return true
}
