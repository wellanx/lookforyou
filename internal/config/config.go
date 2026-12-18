// Package config reads bot settings from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

type Config struct {
	BotToken string
	// ChannelID and AdminChatID are zero until configured; see SetupMode.
	ChannelID    int64
	AdminChatID  int64
	DBPath       string
	PostCooldown time.Duration
}

// SetupMode reports whether the channel or the moderators chat is still
// missing. In that mode the bot only tells chat ids, so they can be filled in.
func (c Config) SetupMode() bool {
	return c.ChannelID == 0 || c.AdminChatID == 0
}

func Load() (Config, error) {
	cfg := Config{
		BotToken:     os.Getenv("BOT_TOKEN"),
		DBPath:       envOr("DB_PATH", "data/bot.db"),
		PostCooldown: 10 * time.Minute,
	}

	var errs []error
	if cfg.BotToken == "" {
		errs = append(errs, errors.New("BOT_TOKEN is not set"))
	}

	var err error
	if cfg.ChannelID, err = chatID("CHANNEL_ID"); err != nil {
		errs = append(errs, err)
	}
	if cfg.AdminChatID, err = chatID("ADMIN_CHAT_ID"); err != nil {
		errs = append(errs, err)
	}

	if v := os.Getenv("POST_COOLDOWN"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			errs = append(errs, fmt.Errorf("POST_COOLDOWN: %q is not a valid duration", v))
		} else {
			cfg.PostCooldown = d
		}
	}

	return cfg, errors.Join(errs...)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// chatID reads an optional numeric chat id; an unset variable yields zero.
func chatID(key string) (int64, error) {
	v := os.Getenv(key)
	if v == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(v, 10, 64)
	if err != nil || id == 0 {
		return 0, fmt.Errorf("%s: %q is not a numeric chat id", key, v)
	}
	return id, nil
}
