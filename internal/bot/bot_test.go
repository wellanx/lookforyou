package bot

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tele "gopkg.in/telebot.v4"

	"ishu-tebya-cu-bot/internal/config"
	"ishu-tebya-cu-bot/internal/store"
)

const (
	channelID   int64 = -1001111111111
	adminChatID int64 = -1002222222222
)

var (
	anya      = &tele.User{ID: 77001, FirstName: "Аня", Username: "anya_cu"}
	boris     = &tele.User{ID: 77002, FirstName: "Борис", LastName: "Безников"}
	moderator = &tele.User{ID: 2001, FirstName: "Марк", Username: "mark_mod"}
)

// apiCall is one request the bot made to the fake Bot API.
type apiCall struct {
	Method string
	Params map[string]any
	Chat   int64
	MsgID  int
}

func (c apiCall) str(key string) string {
	if v, ok := c.Params[key]; ok {
		return fmt.Sprint(v)
	}
	return ""
}

// buttons maps button text to callback data for the call's inline keyboard.
func (c apiCall) buttons() map[string]string {
	var markup struct {
		InlineKeyboard [][]struct {
			Text string `json:"text"`
			Data string `json:"callback_data"`
		} `json:"inline_keyboard"`
	}
	_ = json.Unmarshal([]byte(c.str("reply_markup")), &markup)
	out := map[string]string{}
	for _, row := range markup.InlineKeyboard {
		for _, b := range row {
			out[b.Text] = b.Data
		}
	}
	return out
}

// fakeTelegram is a minimal Bot API server that records every request.
type fakeTelegram struct {
	mu     sync.Mutex
	calls  []apiCall
	lastID int
	// fail holds "method:chat_id" keys that should return an API error.
	fail map[string]bool
}

func (f *fakeTelegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	call := apiCall{Method: path.Base(r.URL.Path)}
	_ = json.NewDecoder(r.Body).Decode(&call.Params)
	call.Chat, _ = strconv.ParseInt(call.str("chat_id"), 10, 64)

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.fail[fmt.Sprintf("%s:%d", call.Method, call.Chat)] {
		f.calls = append(f.calls, call)
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"ok":false,"error_code":400,"description":"Bad Request: simulated failure"}`)
		return
	}

	chat := map[string]any{"id": call.Chat, "type": "private"}
	var result any = true
	switch call.Method {
	case "getChat":
		if call.Chat == channelID {
			chat["type"], chat["username"] = "channel", "ishu_cu"
		}
		result = chat
	case "sendMessage":
		f.lastID++
		call.MsgID = f.lastID
		result = map[string]any{"message_id": call.MsgID, "chat": chat, "text": call.str("text")}
	case "sendPhoto":
		f.lastID++
		call.MsgID = f.lastID
		result = map[string]any{
			"message_id": call.MsgID, "chat": chat, "caption": call.str("caption"),
			"photo": []map[string]any{{"file_id": call.str("photo"), "width": 1, "height": 1}},
		}
	case "editMessageText", "editMessageReplyMarkup":
		call.MsgID, _ = strconv.Atoi(call.str("message_id"))
		result = map[string]any{"message_id": call.MsgID, "chat": chat}
	}
	f.calls = append(f.calls, call)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
}

type env struct {
	t     *testing.T
	api   *fakeTelegram
	tb    *tele.Bot
	bot   *Bot
	clock time.Time
	msgID int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	api := &fakeTelegram{fail: map[string]bool{}}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)

	st, err := store.Open(filepath.Join(t.TempDir(), "bot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	e := &env{t: t, api: api, clock: time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC), msgID: 5000}
	e.tb, err = tele.NewBot(tele.Settings{
		URL: srv.URL, Token: "TEST", Offline: true, Synchronous: true,
		OnError: func(err error, _ tele.Context) { t.Logf("handler error: %v", err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	e.bot, err = New(e.tb, st, config.Config{
		ChannelID: channelID, AdminChatID: adminChatID, PostCooldown: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	e.bot.now = func() time.Time { return e.clock }
	e.take()
	return e
}

// take returns the API calls made since the previous take.
func (e *env) take() []apiCall {
	e.api.mu.Lock()
	defer e.api.mu.Unlock()
	calls := e.api.calls
	e.api.calls = nil
	return calls
}

func (e *env) message(from *tele.User, chat *tele.Chat, fill func(*tele.Message)) []apiCall {
	e.msgID++
	m := &tele.Message{ID: e.msgID, Sender: from, Chat: chat}
	fill(m)
	e.tb.ProcessUpdate(tele.Update{Message: m})
	return e.take()
}

func private(u *tele.User) *tele.Chat { return &tele.Chat{ID: u.ID, Type: tele.ChatPrivate} }

func (e *env) text(from *tele.User, text string) []apiCall {
	return e.message(from, private(from), func(m *tele.Message) { m.Text = text })
}

func (e *env) photo(from *tele.User, fileID, caption string) []apiCall {
	return e.message(from, private(from), func(m *tele.Message) {
		m.Photo = &tele.Photo{File: tele.File{FileID: fileID}}
		m.Caption = caption
	})
}

func (e *env) adminText(from *tele.User, text string) []apiCall {
	chat := &tele.Chat{ID: adminChatID, Type: tele.ChatSuperGroup}
	return e.message(from, chat, func(m *tele.Message) { m.Text = text })
}

// press clicks the button with the given text under the message sent by call.
func (e *env) press(from *tele.User, call apiCall, button string) []apiCall {
	e.t.Helper()
	data, ok := call.buttons()[button]
	if !ok {
		e.t.Fatalf("no button %q under %s to %d; have %v", button, call.Method, call.Chat, call.buttons())
	}
	return e.pressRaw(from, call.Chat, call.MsgID, data)
}

func (e *env) pressRaw(from *tele.User, chatID int64, msgID int, data string) []apiCall {
	e.tb.ProcessUpdate(tele.Update{Callback: &tele.Callback{
		ID: "cb", Sender: from, Data: data,
		Message: &tele.Message{ID: msgID, Chat: &tele.Chat{ID: chatID}},
	}})
	return e.take()
}

// one returns the single call of the given method to the given chat.
func one(t *testing.T, calls []apiCall, method string, chat int64) apiCall {
	t.Helper()
	found := all(calls, method, chat)
	if len(found) != 1 {
		t.Fatalf("want exactly one %s to %d, got %d in %s", method, chat, len(found), describe(calls))
	}
	return found[0]
}

func all(calls []apiCall, method string, chat int64) []apiCall {
	var out []apiCall
	for _, c := range calls {
		if c.Method == method && c.Chat == chat {
			out = append(out, c)
		}
	}
	return out
}

func describe(calls []apiCall) string {
	var sb strings.Builder
	for _, c := range calls {
		fmt.Fprintf(&sb, "\n  %s %v", c.Method, c.Params)
	}
	return sb.String()
}

// last returns the final message the bot sent to a chat among calls.
func last(t *testing.T, calls []apiCall, chat int64) apiCall {
	t.Helper()
	for i := len(calls) - 1; i >= 0; i-- {
		if c := calls[i]; c.Chat == chat && (c.Method == "sendMessage" || c.Method == "sendPhoto") {
			return c
		}
	}
	t.Fatalf("no message to %d in %s", chat, describe(calls))
	return apiCall{}
}

func alert(t *testing.T, calls []apiCall) string {
	t.Helper()
	for _, c := range calls {
		if c.Method == "answerCallbackQuery" && c.str("show_alert") == "true" {
			return c.str("text")
		}
	}
	t.Fatalf("no alert in %s", describe(calls))
	return ""
}

// submit walks an author through draft, anonymity choice and submission.
// It returns the moderation message with the buttons.
func (e *env) submit(author *tele.User, anonymous bool, send func() []apiCall) apiCall {
	e.t.Helper()
	question := last(e.t, send(), author.ID)
	choice := btnSigned
	if anonymous {
		choice = btnAnonymous
	}
	preview := last(e.t, e.press(author, question, choice), author.ID)
	calls := e.press(author, preview, btnSubmit)
	if got := last(e.t, calls, author.ID).str("text"); got != msgSubmitted {
		e.t.Fatalf("author was told %q, want %q", got, msgSubmitted)
	}
	return last(e.t, calls, adminChatID)
}

func assertNoTrace(t *testing.T, calls []apiCall, who *tele.User) {
	t.Helper()
	for _, c := range calls {
		raw, _ := json.Marshal(c.Params)
		for _, secret := range []string{who.Username, who.FirstName, strconv.FormatInt(who.ID, 10)} {
			if secret != "" && strings.Contains(string(raw), secret) {
				t.Errorf("%s to %d leaks %q: %s", c.Method, c.Chat, secret, raw)
			}
		}
	}
}

func TestAnonymousTextPost(t *testing.T) {
	e := newEnv(t)
	const text = "Девушка в красном шарфе у кофейни на втором этаже"

	question := one(t, e.text(anya, text), "sendMessage", anya.ID)
	if question.str("text") != msgAskAnonymity {
		t.Fatalf("got %q", question.str("text"))
	}

	calls := e.press(anya, question, btnAnonymous)
	one(t, calls, "deleteMessage", anya.ID)
	preview := last(t, calls, anya.ID)
	if preview.str("text") != text {
		t.Fatalf("preview is %q, want the post itself", preview.str("text"))
	}

	calls = e.press(anya, preview, btnSubmit)
	one(t, calls, "editMessageReplyMarkup", anya.ID)
	inAdminChat := all(calls, "sendMessage", adminChatID)
	if len(inAdminChat) != 2 {
		t.Fatalf("want post and control message in moderators chat, got %s", describe(calls))
	}
	assertNoTrace(t, inAdminChat, anya)
	if all(calls, "sendMessage", channelID) != nil {
		t.Fatal("post reached the channel before moderation")
	}

	control := inAdminChat[1]
	calls = e.press(moderator, control, btnPublish)
	published := one(t, calls, "sendMessage", channelID)
	if published.str("text") != text {
		t.Fatalf("channel got %q", published.str("text"))
	}
	assertNoTrace(t, []apiCall{published}, anya)

	status := one(t, calls, "editMessageText", adminChatID)
	if !strings.Contains(status.str("text"), "Опубликован · @mark_mod") {
		t.Errorf("control message says %q", status.str("text"))
	}
	assertNoTrace(t, []apiCall{status}, anya)

	want := fmt.Sprintf(msgPublished, fmt.Sprintf("https://t.me/ishu_cu/%d", published.MsgID))
	if got := one(t, calls, "sendMessage", anya.ID).str("text"); got != want {
		t.Errorf("author was told %q, want %q", got, want)
	}
}

func TestSignedPhotoPost(t *testing.T) {
	e := newEnv(t)
	control := e.submit(anya, false, func() []apiCall {
		return e.photo(anya, "FILE123", "<b>Парень</b> с гитарой & собакой")
	})
	published := one(t, e.press(moderator, control, btnPublish), "sendPhoto", channelID)

	if published.str("photo") != "FILE123" {
		t.Errorf("photo is %q", published.str("photo"))
	}
	want := "&lt;b&gt;Парень&lt;/b&gt; с гитарой &amp; собакой\n\nОт: @anya_cu"
	if published.str("caption") != want {
		t.Errorf("caption is %q, want %q", published.str("caption"), want)
	}
	if published.str("parse_mode") != "HTML" {
		t.Errorf("parse_mode is %q", published.str("parse_mode"))
	}
}

func TestSignedPostWithoutUsername(t *testing.T) {
	e := newEnv(t)
	control := e.submit(boris, false, func() []apiCall { return e.text(boris, "Ищу девушку с книгой") })
	published := one(t, e.press(moderator, control, btnPublish), "sendMessage", channelID)

	want := `Ищу девушку с книгой` + "\n\n" + `От: <a href="tg://user?id=77002">Борис Безников</a>`
	if published.str("text") != want {
		t.Errorf("text is %q, want %q", published.str("text"), want)
	}
}

func TestPhotoWithoutText(t *testing.T) {
	e := newEnv(t)
	control := e.submit(anya, true, func() []apiCall { return e.photo(anya, "FILE9", "") })
	published := one(t, e.press(moderator, control, btnPublish), "sendPhoto", channelID)
	if published.str("caption") != "" {
		t.Errorf("caption is %q, want empty", published.str("caption"))
	}
}

func TestReject(t *testing.T) {
	e := newEnv(t)
	control := e.submit(anya, true, func() []apiCall { return e.text(anya, "пост") })
	calls := e.press(moderator, control, btnReject)

	if got := one(t, calls, "sendMessage", anya.ID).str("text"); got != msgRejected {
		t.Errorf("author was told %q", got)
	}
	if len(all(calls, "sendMessage", channelID)) != 0 {
		t.Error("rejected post was published")
	}
	status := one(t, calls, "editMessageText", adminChatID)
	if _, ok := status.buttons()[btnPublish]; ok {
		t.Error("publish button is still there after rejection")
	}
}

func TestSecondDecisionIsRefused(t *testing.T) {
	e := newEnv(t)
	control := e.submit(anya, true, func() []apiCall { return e.text(anya, "пост") })
	e.press(moderator, control, btnPublish)

	// Another moderator still sees the old buttons and presses them.
	for _, button := range []string{btnPublish, btnReject} {
		calls := e.press(moderator, control, button)
		if got := alert(t, calls); got != msgAlreadyDecided {
			t.Errorf("%s: alert is %q", button, got)
		}
		if len(calls) != 1 {
			t.Errorf("%s: expected only the alert, got %s", button, describe(calls))
		}
	}
}

func TestCooldown(t *testing.T) {
	e := newEnv(t)
	e.submit(anya, true, func() []apiCall { return e.text(anya, "первый") })

	e.clock = e.clock.Add(3*time.Minute + 20*time.Second)
	want := fmt.Sprintf(msgCooldown, 7)
	if got := one(t, e.text(anya, "второй"), "sendMessage", anya.ID).str("text"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	// Someone else is not affected.
	if got := one(t, e.text(boris, "мой пост"), "sendMessage", boris.ID).str("text"); got != msgAskAnonymity {
		t.Errorf("other author got %q", got)
	}

	e.clock = e.clock.Add(7 * time.Minute)
	if got := one(t, e.text(anya, "второй"), "sendMessage", anya.ID).str("text"); got != msgAskAnonymity {
		t.Errorf("after cooldown got %q", got)
	}
}

func TestBanAndUnban(t *testing.T) {
	e := newEnv(t)
	control := e.submit(anya, true, func() []apiCall { return e.text(anya, "гадость") })

	calls := e.press(moderator, control, btnBan)
	if got := one(t, calls, "sendMessage", anya.ID).str("text"); got != msgRejected {
		t.Errorf("author was told %q", got)
	}
	status := one(t, calls, "editMessageText", adminChatID)
	if !strings.Contains(status.str("text"), "Отклонён") || !strings.Contains(status.str("text"), "/unban 1") {
		t.Errorf("control message says %q", status.str("text"))
	}
	if len(status.buttons()) != 0 {
		t.Errorf("buttons left after ban: %v", status.buttons())
	}
	assertNoTrace(t, []apiCall{status}, anya)

	e.clock = e.clock.Add(time.Hour)
	if got := one(t, e.text(anya, "ещё"), "sendMessage", anya.ID).str("text"); got != msgBanned {
		t.Errorf("banned author got %q", got)
	}

	if got := last(t, e.adminText(moderator, "/unban 1"), adminChatID).str("text"); got != fmt.Sprintf(msgUnbanned, 1) {
		t.Errorf("unban replied %q", got)
	}
	if got := one(t, e.text(anya, "ещё"), "sendMessage", anya.ID).str("text"); got != msgAskAnonymity {
		t.Errorf("unbanned author got %q", got)
	}
}

func TestUnbanIsForModeratorsOnly(t *testing.T) {
	e := newEnv(t)
	control := e.submit(anya, true, func() []apiCall { return e.text(anya, "пост") })
	e.press(moderator, control, btnBan)

	if calls := e.text(anya, "/unban 1"); len(calls) != 0 {
		t.Errorf("bot answered /unban in a private chat: %s", describe(calls))
	}
	e.clock = e.clock.Add(time.Hour)
	if got := one(t, e.text(anya, "ещё"), "sendMessage", anya.ID).str("text"); got != msgBanned {
		t.Errorf("author unbanned themselves: %q", got)
	}
}

func TestDeleteFromChannel(t *testing.T) {
	e := newEnv(t)
	control := e.submit(anya, true, func() []apiCall { return e.text(anya, "пост") })
	calls := e.press(moderator, control, btnPublish)
	published := one(t, calls, "sendMessage", channelID)
	status := one(t, calls, "editMessageText", adminChatID)

	calls = e.press(moderator, status, btnDelete)
	deleted := one(t, calls, "deleteMessage", channelID)
	if deleted.str("message_id") != strconv.Itoa(published.MsgID) {
		t.Errorf("deleted message %s, published %d", deleted.str("message_id"), published.MsgID)
	}
	if got := one(t, calls, "sendMessage", anya.ID).str("text"); got != msgDeleted {
		t.Errorf("author was told %q", got)
	}
	if text := one(t, calls, "editMessageText", adminChatID).str("text"); !strings.Contains(text, "Удалён из канала") {
		t.Errorf("control message says %q", text)
	}
}

func TestDeleteFailureKeepsPostPublished(t *testing.T) {
	e := newEnv(t)
	control := e.submit(anya, true, func() []apiCall { return e.text(anya, "пост") })
	status := one(t, e.press(moderator, control, btnPublish), "editMessageText", adminChatID)

	e.api.fail[fmt.Sprintf("deleteMessage:%d", channelID)] = true
	if got := alert(t, e.press(moderator, status, btnDelete)); !strings.Contains(got, "вручную") {
		t.Errorf("alert is %q", got)
	}

	delete(e.api.fail, fmt.Sprintf("deleteMessage:%d", channelID))
	one(t, e.press(moderator, status, btnDelete), "deleteMessage", channelID)
}

func TestPublishFailureKeepsPostPending(t *testing.T) {
	e := newEnv(t)
	control := e.submit(anya, true, func() []apiCall { return e.text(anya, "пост") })

	e.api.fail[fmt.Sprintf("sendMessage:%d", channelID)] = true
	calls := e.press(moderator, control, btnPublish)
	if got := alert(t, calls); !strings.Contains(got, "Не удалось опубликовать") {
		t.Errorf("alert is %q", got)
	}
	if len(all(calls, "sendMessage", anya.ID)) != 0 {
		t.Error("author was notified about a post that was not published")
	}

	delete(e.api.fail, fmt.Sprintf("sendMessage:%d", channelID))
	one(t, e.press(moderator, control, btnPublish), "sendMessage", channelID)
}

func TestSubmitFailureKeepsDraft(t *testing.T) {
	e := newEnv(t)
	question := last(t, e.text(anya, "пост"), anya.ID)
	preview := last(t, e.press(anya, question, btnAnonymous), anya.ID)

	e.api.fail[fmt.Sprintf("sendMessage:%d", adminChatID)] = true
	if got := alert(t, e.press(anya, preview, btnSubmit)); got != msgSubmitFailed {
		t.Errorf("alert is %q", got)
	}

	delete(e.api.fail, fmt.Sprintf("sendMessage:%d", adminChatID))
	calls := e.press(anya, preview, btnSubmit)
	if len(all(calls, "sendMessage", adminChatID)) != 2 {
		t.Errorf("retry did not reach moderators: %s", describe(calls))
	}
}

func TestCancelDraft(t *testing.T) {
	e := newEnv(t)
	question := last(t, e.text(anya, "пост"), anya.ID)
	preview := last(t, e.press(anya, question, btnSigned), anya.ID)

	calls := e.press(anya, preview, btnCancel)
	one(t, calls, "deleteMessage", anya.ID)
	if got := last(t, calls, anya.ID).str("text"); got != msgCancelled {
		t.Errorf("got %q", got)
	}
	if got := alert(t, e.press(anya, preview, btnSubmit)); got != msgStaleDraft {
		t.Errorf("cancelled draft could be submitted: %q", got)
	}
}

func TestNewDraftReplacesOld(t *testing.T) {
	e := newEnv(t)
	first := last(t, e.text(anya, "первый"), anya.ID)
	second := last(t, e.text(anya, "второй"), anya.ID)

	if got := alert(t, e.press(anya, first, btnAnonymous)); got != msgStaleDraft {
		t.Errorf("old draft is still usable: %q", got)
	}
	preview := last(t, e.press(anya, second, btnAnonymous), anya.ID)
	if preview.str("text") != "второй" {
		t.Errorf("preview is %q", preview.str("text"))
	}
}

func TestDraftBelongsToItsAuthor(t *testing.T) {
	e := newEnv(t)
	question := last(t, e.text(anya, "пост"), anya.ID)
	preview := last(t, e.press(anya, question, btnAnonymous), anya.ID)

	calls := e.pressRaw(boris, boris.ID, 1, preview.buttons()[btnSubmit])
	if got := alert(t, calls); got != msgStaleDraft {
		t.Errorf("alert is %q", got)
	}
	if len(all(calls, "sendMessage", adminChatID)) != 0 {
		t.Error("someone else's draft was submitted")
	}
}

func TestModerationButtonsWorkOnlyInModeratorsChat(t *testing.T) {
	e := newEnv(t)
	control := e.submit(anya, true, func() []apiCall { return e.text(anya, "пост") })

	// The author forges the callback data from their own private chat.
	calls := e.pressRaw(anya, anya.ID, 1, control.buttons()[btnPublish])
	if len(all(calls, "sendMessage", channelID)) != 0 {
		t.Fatal("author published their own post")
	}
	one(t, e.press(moderator, control, btnPublish), "sendMessage", channelID)
}

func TestContentLimits(t *testing.T) {
	e := newEnv(t)

	long := strings.Repeat("я", maxText+1)
	want := fmt.Sprintf(msgTooLong, maxText+1, maxText)
	if got := one(t, e.text(anya, long), "sendMessage", anya.ID).str("text"); got != want {
		t.Errorf("long text: got %q", got)
	}

	caption := strings.Repeat("я", maxTextWithPhoto+1)
	want = fmt.Sprintf(msgTooLong, maxTextWithPhoto+1, maxTextWithPhoto)
	if got := one(t, e.photo(anya, "F", caption), "sendMessage", anya.ID).str("text"); got != want {
		t.Errorf("long caption: got %q", got)
	}

	// Emoji take two UTF-16 units each, which is how Telegram counts.
	emoji := strings.Repeat("😀", maxTextWithPhoto/2+1)
	if got := one(t, e.photo(anya, "F", emoji), "sendMessage", anya.ID).str("text"); !strings.Contains(got, "Слишком длинный") {
		t.Errorf("emoji caption: got %q", got)
	}

	if got := one(t, e.photo(anya, "F", strings.Repeat("я", maxTextWithPhoto)), "sendMessage", anya.ID).str("text"); got != msgAskAnonymity {
		t.Errorf("caption at the limit: got %q", got)
	}
}

func TestLongestSignedCaptionFitsTelegramLimit(t *testing.T) {
	longName := &tele.User{ID: 1003, FirstName: strings.Repeat("😀", 64), LastName: strings.Repeat("😀", 64)}
	caption := renderPost(store.Post{
		AuthorID: longName.ID, AuthorName: displayName(longName),
		Text: strings.Repeat("я", maxTextWithPhoto),
	})
	visible := strings.NewReplacer(`<a href="tg://user?id=1003">`, "", "</a>", "").Replace(caption)
	if n := telegramLen(visible); n > 1024 {
		t.Errorf("caption is %d characters, Telegram allows 1024", n)
	}
}

func TestAlbumGetsOneReply(t *testing.T) {
	e := newEnv(t)
	send := func() []apiCall {
		return e.message(anya, private(anya), func(m *tele.Message) {
			m.Photo = &tele.Photo{File: tele.File{FileID: "F"}}
			m.AlbumID = "album-1"
		})
	}
	if got := one(t, send(), "sendMessage", anya.ID).str("text"); got != msgAlbum {
		t.Errorf("got %q", got)
	}
	if calls := append(send(), send()...); len(calls) != 0 {
		t.Errorf("bot replied to every photo of the album: %s", describe(calls))
	}
}

func TestUnsupportedContent(t *testing.T) {
	e := newEnv(t)
	calls := e.message(anya, private(anya), func(m *tele.Message) { m.Video = &tele.Video{} })
	if got := one(t, calls, "sendMessage", anya.ID).str("text"); got != msgUnsupported {
		t.Errorf("video: got %q", got)
	}
	if got := one(t, e.text(anya, "/whatever"), "sendMessage", anya.ID).str("text"); got != msgUnknownCommand {
		t.Errorf("unknown command: got %q", got)
	}
	if got := one(t, e.text(anya, "/start"), "sendMessage", anya.ID).str("text"); got != msgStart {
		t.Errorf("/start: got %q", got)
	}
}

func TestIgnoresChatterInModeratorsChat(t *testing.T) {
	e := newEnv(t)
	if calls := e.adminText(moderator, "как думаете, публикуем?"); len(calls) != 0 {
		t.Errorf("bot reacted to a message in moderators chat: %s", describe(calls))
	}
}

func TestPostLink(t *testing.T) {
	if got := postLink(&tele.Chat{ID: -1001234567890}, 42); got != "https://t.me/c/1234567890/42" {
		t.Errorf("private channel link is %q", got)
	}
	if got := postLink(&tele.Chat{ID: -1001234567890, Username: "ishu_cu"}, 42); got != "https://t.me/ishu_cu/42" {
		t.Errorf("public channel link is %q", got)
	}
}

func TestSetupModeTellsChatID(t *testing.T) {
	api := &fakeTelegram{fail: map[string]bool{}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	tb, err := tele.NewBot(tele.Settings{URL: srv.URL, Token: "TEST", Offline: true, Synchronous: true})
	if err != nil {
		t.Fatal(err)
	}
	RegisterSetup(tb)

	group := &tele.Chat{ID: adminChatID, Type: tele.ChatSuperGroup}
	tb.ProcessUpdate(tele.Update{Message: &tele.Message{ID: 1, Sender: moderator, Chat: group, Text: "/id"}})
	channel := &tele.Chat{ID: channelID, Type: tele.ChatChannel}
	tb.ProcessUpdate(tele.Update{ChannelPost: &tele.Message{ID: 2, Chat: channel, Text: "/id"}})

	for _, id := range []int64{adminChatID, channelID} {
		got := one(t, api.calls, "sendMessage", id).str("text")
		if want := fmt.Sprintf(msgSetupID, id); got != want {
			t.Errorf("chat %d: got %q, want %q", id, got, want)
		}
	}
}

func TestSimultaneousPublishPostsOnce(t *testing.T) {
	e := newEnv(t)
	control := e.submit(anya, true, func() []apiCall { return e.text(anya, "пост") })
	data := control.buttons()[btnPublish]

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.tb.ProcessUpdate(tele.Update{Callback: &tele.Callback{
				ID: "cb", Sender: moderator, Data: data,
				Message: &tele.Message{ID: control.MsgID, Chat: &tele.Chat{ID: adminChatID}},
			}})
		}()
	}
	wg.Wait()

	if n := len(all(e.take(), "sendMessage", channelID)); n != 1 {
		t.Errorf("post was published %d times", n)
	}
}
