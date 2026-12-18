package bot

import (
	"fmt"
	"strings"

	tele "gopkg.in/telebot.v4"
)

// RegisterSetup wires the handlers for setup mode, when the channel and the
// moderators chat are not configured yet. The bot then only answers /id with
// the id of the chat it was asked in, which is what goes into the config.
func RegisterSetup(tb *tele.Bot) {
	sendID := func(c tele.Context) error {
		return c.Send(fmt.Sprintf(msgSetupID, c.Chat().ID), tele.ModeHTML)
	}

	tb.Handle("/id", sendID)
	// Commands in channels arrive as channel posts and are not routed by name.
	tb.Handle(tele.OnChannelPost, func(c tele.Context) error {
		if m := c.Message(); m != nil && strings.HasPrefix(strings.TrimSpace(m.Text), "/id") {
			return sendID(c)
		}
		return nil
	})
	tb.Handle("/start", func(c tele.Context) error {
		if m := c.Message(); m == nil || !m.Private() {
			return nil
		}
		return c.Send(msgSetupStart)
	})
}
