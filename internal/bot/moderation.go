package bot

import (
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"

	tele "gopkg.in/telebot.v4"

	"ishu-tebya-cu-bot/internal/store"
)

// sendToModeration posts the submission to the moderators chat: first the
// post as it will look in the channel, then a reply carrying the buttons.
func (b *Bot) sendToModeration(p store.Post) error {
	preview, err := b.sendPost(b.admins, p, nil)
	if err != nil {
		return err
	}
	text, markup := controlView(p, false)
	control, err := b.tb.Send(b.admins, text, &tele.SendOptions{
		ReplyTo:     preview,
		ReplyMarkup: markup,
		ParseMode:   tele.ModeHTML,
	})
	if err != nil {
		_ = b.tb.Delete(preview)
		return err
	}
	return b.store.SetAdminMessage(p.ID, control.ID)
}

// controlView renders the moderation message for a post: its status and
// the buttons that still make sense in that status.
func controlView(p store.Post, authorBanned bool) (string, *tele.ReplyMarkup) {
	kind := "с подписью"
	if p.Anonymous {
		kind = "анонимный"
	}
	text := fmt.Sprintf("<b>Пост #%d</b> · %s\n", p.ID, kind)

	var buttons [][2]string
	switch p.Status {
	case store.StatusPending:
		text += "Ждёт решения"
		buttons = append(buttons, [2]string{btnPublish, cbPublish}, [2]string{btnReject, cbReject})
	case store.StatusPublished:
		text += "✅ Опубликован · " + esc(p.Moderator)
		buttons = append(buttons, [2]string{btnDelete, cbDelete})
	case store.StatusRejected:
		text += "❌ Отклонён · " + esc(p.Moderator)
	case store.StatusDeleted:
		text += "🗑 Удалён из канала · " + esc(p.Moderator)
	}

	if authorBanned {
		text += fmt.Sprintf("\n🚫 Автор заблокирован. Разблокировать: /unban %d", p.ID)
	} else {
		buttons = append(buttons, [2]string{btnBan, cbBan})
	}

	if len(buttons) == 0 {
		return text, nil
	}
	return text, postButtons(p.ID, buttons...)
}

// refreshControl redraws the moderation message after the post changed.
func (b *Bot) refreshControl(msg tele.Editable, p store.Post) {
	banned, err := b.store.IsBanned(p.AuthorID)
	if err != nil {
		log.Printf("post %d: check ban: %v", p.ID, err)
	}
	text, markup := controlView(p, banned)
	opts := []any{tele.ModeHTML}
	if markup != nil {
		opts = append(opts, markup)
	}
	if _, err := b.tb.Edit(msg, text, opts...); err != nil && !errors.Is(err, tele.ErrSameMessageContent) {
		log.Printf("post %d: update moderation message: %v", p.ID, err)
	}
}

// moderatorCallback accepts a button press only if it came from the
// moderators chat, and extracts the post id.
func (b *Bot) moderatorCallback(c tele.Context) (int64, bool) {
	chat := c.Chat()
	id, ok := callbackPostID(c)
	if chat == nil || chat.ID != b.cfg.AdminChatID || !ok {
		_ = c.Respond()
		return 0, false
	}
	return id, true
}

func (b *Bot) onPublish(c tele.Context) error {
	id, ok := b.moderatorCallback(c)
	if !ok {
		return nil
	}
	post, err := b.store.Decide(id, store.StatusPending, store.StatusPublished, moderatorName(c.Sender()))
	if errors.Is(err, store.ErrStale) {
		return c.RespondAlert(msgAlreadyDecided)
	}
	if err != nil {
		return err
	}

	msg, err := b.sendPost(tele.ChatID(b.cfg.ChannelID), post, nil)
	if err != nil {
		if _, rerr := b.store.Decide(id, store.StatusPublished, store.StatusPending, ""); rerr != nil {
			log.Printf("post %d: return to pending: %v", id, rerr)
		}
		_ = c.RespondAlert(alertText(msgPublishFailed, err))
		return fmt.Errorf("post %d: publish: %w", id, err)
	}
	if err := b.store.SetChannelMessage(id, msg.ID); err != nil {
		log.Printf("post %d: save channel message id: %v", id, err)
	}
	post.ChannelMsgID = msg.ID

	_ = c.Respond()
	b.refreshControl(c.Message(), post)
	b.notify(post.AuthorID, fmt.Sprintf(msgPublished, postLink(b.channel, msg.ID)))
	return nil
}

func (b *Bot) onReject(c tele.Context) error {
	id, ok := b.moderatorCallback(c)
	if !ok {
		return nil
	}
	post, err := b.store.Decide(id, store.StatusPending, store.StatusRejected, moderatorName(c.Sender()))
	if errors.Is(err, store.ErrStale) {
		return c.RespondAlert(msgAlreadyDecided)
	}
	if err != nil {
		return err
	}

	_ = c.Respond()
	b.refreshControl(c.Message(), post)
	b.notify(post.AuthorID, msgRejected)
	return nil
}

// onDelete removes a published post from the channel, for example when the
// person in it asked for that.
func (b *Bot) onDelete(c tele.Context) error {
	id, ok := b.moderatorCallback(c)
	if !ok {
		return nil
	}
	before, err := b.store.Get(id)
	if err != nil {
		return err
	}
	post, err := b.store.Decide(id, store.StatusPublished, store.StatusDeleted, moderatorName(c.Sender()))
	if errors.Is(err, store.ErrStale) {
		return c.RespondAlert(msgAlreadyDecided)
	}
	if err != nil {
		return err
	}

	channelMsg := tele.StoredMessage{MessageID: strconv.Itoa(post.ChannelMsgID), ChatID: b.cfg.ChannelID}
	if err := b.tb.Delete(channelMsg); err != nil {
		if _, rerr := b.store.Decide(id, store.StatusDeleted, store.StatusPublished, before.Moderator); rerr != nil {
			log.Printf("post %d: return to published: %v", id, rerr)
		}
		_ = c.RespondAlert(alertText(msgDeleteFailed, err))
		return fmt.Errorf("post %d: delete from channel: %w", id, err)
	}

	_ = c.Respond()
	b.refreshControl(c.Message(), post)
	b.notify(post.AuthorID, msgDeleted)
	return nil
}

// onBan blocks the author of a post. A post still waiting for a decision
// is rejected along the way.
func (b *Bot) onBan(c tele.Context) error {
	id, ok := b.moderatorCallback(c)
	if !ok {
		return nil
	}
	post, err := b.store.Get(id)
	if err != nil {
		return err
	}
	if err := b.store.Ban(post.AuthorID, id, b.now()); err != nil {
		return err
	}
	if post.Status == store.StatusPending {
		rejected, err := b.store.Decide(id, store.StatusPending, store.StatusRejected, moderatorName(c.Sender()))
		switch {
		case err == nil:
			post = rejected
			b.notify(post.AuthorID, msgRejected)
		case errors.Is(err, store.ErrStale):
			// Another moderator decided in the meantime; show their decision.
			if post, err = b.store.Get(id); err != nil {
				return err
			}
		default:
			return err
		}
	}

	_ = c.Respond()
	b.refreshControl(c.Message(), post)
	return nil
}

// onUnban handles "/unban <post number>" in the moderators chat. Moderators
// never see who wrote an anonymous post, so bans are addressed by post.
func (b *Bot) onUnban(c tele.Context) error {
	m := c.Message()
	if m == nil || m.Chat == nil || m.Chat.ID != b.cfg.AdminChatID {
		return nil
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimSpace(m.Payload), "#"), 10, 64)
	if err != nil {
		return c.Send(msgUnbanUsage)
	}
	post, err := b.store.Get(id)
	if errors.Is(err, store.ErrNotFound) {
		return c.Send(msgUnbanNoPost)
	}
	if err != nil {
		return err
	}
	if err := b.store.Unban(post.AuthorID); err != nil {
		return err
	}
	if post.AdminMsgID != 0 {
		b.refreshControl(tele.StoredMessage{MessageID: strconv.Itoa(post.AdminMsgID), ChatID: b.cfg.AdminChatID}, post)
	}
	return c.Send(fmt.Sprintf(msgUnbanned, id))
}

// alertText fits an error into a callback alert, which Telegram caps at 200 characters.
func alertText(format string, err error) string {
	r := []rune(fmt.Sprintf(format, err))
	if len(r) > 200 {
		r = r[:200]
	}
	return string(r)
}
