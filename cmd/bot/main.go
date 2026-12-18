package main

import (
	"context"
	"log"
	"os/signal"
	"syscall"
	"time"

	tele "gopkg.in/telebot.v4"

	"ishu-tebya-cu-bot/internal/bot"
	"ishu-tebya-cu-bot/internal/config"
	"ishu-tebya-cu-bot/internal/store"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config:\n%v", err)
	}

	updates := []string{"message", "callback_query"}
	if cfg.SetupMode() {
		updates = []string{"message", "channel_post"}
	}
	tb, err := tele.NewBot(tele.Settings{
		Token:  cfg.BotToken,
		Poller: &tele.LongPoller{Timeout: 30 * time.Second, AllowedUpdates: updates},
		OnError: func(err error, _ tele.Context) {
			log.Printf("handler: %v", err)
		},
	})
	if err != nil {
		log.Fatalf("telegram: %v", err)
	}

	if cfg.SetupMode() {
		bot.RegisterSetup(tb)
		log.Print("setup mode: CHANNEL_ID or ADMIN_CHAT_ID is not set; the bot only answers /id")
	} else {
		st, err := store.Open(cfg.DBPath)
		if err != nil {
			log.Fatalf("database: %v", err)
		}
		defer st.Close()
		if _, err := bot.New(tb, st, cfg); err != nil {
			log.Fatalf("bot: %v", err)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		tb.Stop()
	}()

	log.Printf("bot @%s started", tb.Me.Username)
	tb.Start()
	log.Print("bot stopped")
}
