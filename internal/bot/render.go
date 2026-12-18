package bot

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"

	tele "gopkg.in/telebot.v4"

	"ishu-tebya-cu-bot/internal/store"
)

const (
	// Telegram allows 1024 characters in a photo caption and 4096 in a message.
	// The limits below leave room for the signature of a non-anonymous post.
	maxTextWithPhoto = 900
	maxText          = 3900
	maxNameRunes     = 32
)

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func esc(s string) string { return htmlEscaper.Replace(s) }

// telegramLen counts characters the way Telegram does: in UTF-16 code units.
func telegramLen(s string) int { return len(utf16.Encode([]rune(s))) }

// renderPost returns the post as HTML, exactly as it appears in the channel.
func renderPost(p store.Post) string {
	body := esc(p.Text)
	if p.Anonymous {
		return body
	}
	if body != "" {
		body += "\n\n"
	}
	return body + "От: " + authorRef(p)
}

func authorRef(p store.Post) string {
	if p.AuthorUsername != "" {
		return "@" + esc(p.AuthorUsername)
	}
	name := []rune(strings.TrimSpace(p.AuthorName))
	if len(name) > maxNameRunes {
		name = name[:maxNameRunes]
	}
	if len(name) == 0 {
		name = []rune("автор")
	}
	return fmt.Sprintf(`<a href="tg://user?id=%d">%s</a>`, p.AuthorID, esc(string(name)))
}

func displayName(u *tele.User) string {
	return strings.TrimSpace(u.FirstName + " " + u.LastName)
}

func moderatorName(u *tele.User) string {
	if u.Username != "" {
		return "@" + u.Username
	}
	return displayName(u)
}

// postLink builds a t.me link to a message in the channel.
func postLink(channel *tele.Chat, msgID int) string {
	if channel.Username != "" {
		return fmt.Sprintf("https://t.me/%s/%d", channel.Username, msgID)
	}
	// Private channels are addressed by their id without the -100 prefix.
	id := strings.TrimPrefix(strconv.FormatInt(channel.ID, 10), "-100")
	return fmt.Sprintf("https://t.me/c/%s/%d", id, msgID)
}
