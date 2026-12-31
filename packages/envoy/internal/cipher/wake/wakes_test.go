package wake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerservertest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestMain(m *testing.M) { os.Exit(listenerservertest.Main(m)) }

const (
	hubToken  = "example-platform-token"
	requestID = "7a1f2f5e-3c5b-4a57-9d0e-6f1f0f5b8c11"
)

type hub struct {
	url    string
	client *bus.Client
}

func startHub(t *testing.T) *hub {
	t.Helper()
	grant := natsgrant.BrokerWake()
	permissions := testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}.Config()
	server, _ := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: "admin", password: "admin" }
    { user: "service", password: %q, permissions: %s }
  ]
}
`, hubToken, permissions), []string{"-js"}, false)
	admin := strings.Replace(server.URL(), "://", "://admin:admin@", 1)
	bustest.ProvisionURL(t, admin, 1)
	bustest.ProvisionStream(t, []string{admin}, testnatsstream.Settings{Replicas: 1})
	client := bustest.Client(t, admin)
	storeLane(t, client)
	return &hub{url: server.URL(), client: client}
}

func storeLane(t *testing.T, client *bus.Client) {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	bustest.SetStreamSubjects(t, client.JS(), append(info.Config.Subjects, native.BrokerWakePrefix+">"))
}

func openLane(t *testing.T, url string) *Lane {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte(hubToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lane, err := NewLane([]string{url}, token, "BROKER_ENVOY_WAKE_TOKEN_FILE")
	if err != nil {
		t.Fatalf("make the lane: %v", err)
	}
	if err := lane.Dial(); err != nil {
		t.Fatalf("dial the lane: %v", err)
	}
	t.Cleanup(lane.conn.Close)
	testwait.Until(t, "the lane's connection to stand", func() (natsgo.Status, bool) { return lane.conn.Status(), lane.conn.IsConnected() })
	return lane
}

func storedOn(t *testing.T, client *bus.Client, subject string) []bus.StoredMessage {
	t.Helper()
	ctx := testwait.Context(t)
	var held []bus.StoredMessage
	for next := uint64(1); ; {
		stored, err := client.NextStoredMessage(ctx, subject, next)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return held
		}
		if err != nil {
			t.Fatalf("read what the stream holds on %s: %v", subject, err)
		}
		held = append(held, stored)
		next = stored.Sequence + 1
	}
}

func laneOf(t *testing.T, session string) string {
	t.Helper()
	subject, err := native.BrokerWakeSubject(session)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func record(t *testing.T, w *Wakes, session, request, state string, now time.Time) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), w.Pool, func(tx pgx.Tx) error { return w.Record(t.Context(), tx, session, request, state, now) }); err != nil {
		t.Fatalf("record the wake of %s: %v", session, err)
	}
}

func owedIn(t *testing.T, pool *pgxpool.Pool) []owedWake {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select `+owedColumns+` from session_wakes order by nonce`)
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowToStructByName[owedWake])
	if err != nil {
		t.Fatalf("read the owed wakes: %v", err)
	}
	return owed
}

func sendOwed(t *testing.T, w *Wakes, now time.Time) {
	t.Helper()
	if err := w.SendOwed(t.Context(), now); err != nil {
		t.Fatalf("send the owed wakes: %v", err)
	}
}

func dieIn(t *testing.T, w *Wakes, now time.Time, afterSend bool) {
	t.Helper()
	owed, err := w.claim(t.Context(), now)
	if err != nil {
		t.Fatalf("claim the owed wake: %v", err)
	}
	if !afterSend {
		return
	}
	if err := w.send(t.Context(), owed); err != nil {
		t.Fatalf("send the owed wake: %v", err)
	}
}

type wakeIDs struct{ message, event, dedupe string }

func idsOf(t *testing.T, messageID string, data []byte) wakeIDs {
	t.Helper()
	item, err := listenerwire.DecodeEnvelope(data)
	if err != nil {
		t.Fatalf("a listener cannot read the wake %s: %v", data, err)
	}
	return wakeIDs{messageID, item.EventID, item.DedupeKey}
}

func recordedIDs(owed owedWake) wakeIDs {
	return wakeIDs{"brokerwake." + owed.Nonce, owed.EventID, owed.DedupeKey}
}

// The broker's publisher receives the stream's acknowledgement under its real grant, but the
// server refuses a subscription for that acknowledgement under another inbox.
func TestTheBrokerWakePublisherUsesItsGrantedInbox(t *testing.T) {
	t.Parallel()
	hub := startHub(t)
	owed := owedWake{
		Nonce: "0123456789abcdef0123456789abcdef", EventID: "fedcba9876543210fedcba9876543210",
		DedupeKey: "publish.example", SessionID: "ses-granted",
		RequestID: requestID, State: "expired", Lane: true, RecordedAt: time.Now(),
	}
	lane := openLane(t, hub.url)
	allowed, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	lane.conn.SetErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, _ error) { stop() })
	if err := lane.send(allowed, owed); err != nil {
		t.Fatalf("publish under the broker's grant: %v", err)
	}
	stored := storedOn(t, hub.client, laneOf(t, owed.SessionID))
	if len(stored) != 1 {
		t.Fatalf("the stream holds %d wakes; want one", len(stored))
	}
	if got, want := idsOf(t, stored[0].MsgID, stored[0].Data), recordedIDs(owed); got != want {
		t.Fatalf("the stored wake has %+v; want %+v", got, want)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	refused := make(chan error, 1)
	conn, err := natsgo.Connect(hub.url, natsgo.UserInfo("service", hubToken),
		natsgo.CustomInboxPrefix("_INBOX_other.broker_wake"), natsgo.NoReconnect(),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			refused <- err
			cancel()
		}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	other := &Lane{conn: conn, js: js}
	if err := other.send(ctx, owed); err == nil {
		t.Fatal("a wake with another reply inbox was acknowledged")
	}
	if err := testwait.Receive(t, "the server to refuse the other inbox", refused); !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), "_INBOX_other.broker_wake") {
		t.Fatalf("the other inbox was not refused by its grant: %v", err)
	}
}

// A wake on the lane goes out under the ids that its row held before anything was published, and the
// stream stores it once: a broker that dies after it wrote the row, or after it published and before
// it deleted the row, leaves a wake that the next broker sends under those ids. The stored message is
// the one the listener's send route makes, to its topic, and passes the lane's readers' rule.
func TestAWakeOnTheLaneIsStoredOnceUnderTheIDsOfItsRow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		afterSend bool
		publishes int
	}{
		{"a broker that died before it published", false, 1},
		{"a broker that died after it published", true, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session = "ses-lane"
			hub, pool, now := startHub(t), storetest.Open(t).Pool, time.Now()
			lane := laneOf(t, session)
			published, err := hub.client.Conn.SubscribeSync(lane)
			if err != nil {
				t.Fatalf("listen on the lane: %v", err)
			}
			if err := hub.client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("listen on the lane: %v", err)
			}

			first := &Wakes{Pool: pool, OnLane: true, Lane: openLane(t, hub.url)}
			record(t, first, session, requestID, "expired", now)
			owed := owedIn(t, pool)
			if len(owed) != 1 || len(storedOn(t, hub.client, lane)) != 0 {
				t.Fatalf("before the first send the broker holds %+v; want one row and nothing stored", owed)
			}
			want := recordedIDs(owed[0])
			dieIn(t, first, now, row.afterSend)

			next := &Wakes{Pool: pool, OnLane: true, Lane: openLane(t, hub.url)}
			sendOwed(t, next, now.Add(shortestPause))
			if left := owedIn(t, pool); len(left) != 0 {
				t.Fatalf("a stored wake is still owed: %+v", left)
			}
			for n := range row.publishes {
				message, err := published.NextMsgWithContext(testwait.Context(t))
				if err != nil {
					t.Fatalf("publish %d of the wake: %v", n+1, err)
				}
				if got := idsOf(t, message.Header.Get(natsgo.MsgIdHdr), message.Data); got != want {
					t.Fatalf("publish %d of the wake carries %+v; want its row's %+v", n+1, got, want)
				}
			}
			stored := storedOn(t, hub.client, lane)
			if len(stored) != 1 {
				t.Fatalf("the stream holds the wake %d times; want once", len(stored))
			}
			if refusal := copyrules.LaneMessageRefusal(stored[0].Subject, stored[0].HeaderBlock); refusal != "" {
				t.Fatalf("the lane's readers refuse the wake: %s", refusal)
			}
			if onAgent := storedOn(t, hub.client, contracts.LegacyAgentSubject(session)); len(onAgent) != 0 {
				t.Fatalf("the stream holds %d messages on the session's agent subject; want none", len(onAgent))
			}
			if size := len(stored[0].Data); size >= 4096 {
				t.Fatalf("the wake is %d bytes; want it under 4 KiB", size)
			}
			item, err := listenerwire.DecodeEnvelope(stored[0].Data)
			if err != nil {
				t.Fatal(err)
			}
			if item.Source != "envoy" || item.Topic != contracts.LegacyAgentSubject(session) || item.PayloadSummary != "secret request expired" ||
				item.IssuedAt != now.UnixMilli() || !regexp.MustCompile(contracts.MintedDedupeKeyPattern).MatchString(item.DedupeKey) {
				t.Fatalf("the wake is %+v; want source envoy to the agent topic, issued when it was recorded, under a minted dedupe key", item)
			}
			var payload secretRequestPayload
			if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil || payload != (secretRequestPayload{"secret-request", requestID, "expired"}) {
				t.Fatalf("the wake's payload is %s, %v", item.Payload, err)
			}
		})
	}
}

func TestTwoWakesOfOneRequestShareNoID(t *testing.T) {
	t.Parallel()
	const session = "ses-twice"
	hub, now := startHub(t), time.Now()
	w := &Wakes{Pool: storetest.Open(t).Pool, OnLane: true, Lane: openLane(t, hub.url)}
	record(t, w, session, requestID, "expired", now)
	record(t, w, session, requestID, "expired", now)
	sendOwed(t, w, now)
	stored := storedOn(t, hub.client, laneOf(t, session))
	if len(stored) != 2 {
		t.Fatalf("the stream holds %d wakes; want both", len(stored))
	}
	one, two := idsOf(t, stored[0].MsgID, stored[0].Data), idsOf(t, stored[1].MsgID, stored[1].Data)
	if one.message == two.message || one.event == two.event || one.dedupe == two.dedupe {
		t.Fatalf("two wakes of one request carry %+v and %+v; want no id in both", one, two)
	}
	for _, message := range stored {
		if refusal := copyrules.LaneMessageRefusal(message.Subject, message.HeaderBlock); refusal != "" {
			t.Fatalf("the lane's readers refuse a wake: %s", refusal)
		}
		for _, known := range []string{session, requestID} {
			ids := idsOf(t, message.MsgID, message.Data)
			if strings.Contains(ids.message+ids.event+ids.dedupe, known) {
				t.Fatalf("the ids %+v hold %q, which the session knows", ids, known)
			}
		}
	}
}

// A repeat takes the path of the wake's first send, whatever the broker's setting names by then, and
// is the same message there: one the listener may have stored goes to the listener again, under the
// key it was sent with, and one published on the lane goes to the lane again.
func TestARepeatTakesThePathOfTheFirstSend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		onLane        bool
		sends, stored int
	}{
		{"first through the listener, then the setting names the lane", false, 2, 0},
		{"first on the lane, then the setting is cleared", true, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session = "ses-moved"
			hub, listener, pool, now := startHub(t), startListener(t), storetest.Open(t).Pool, time.Now()
			before := &Wakes{Pool: pool, OnLane: row.onLane, Lane: openLane(t, hub.url), Listener: listener.envoy(), Log: slog.New(slog.DiscardHandler)}
			record(t, before, session, requestID, "expired", now)
			dieIn(t, before, now, true)

			after := &Wakes{Pool: pool, OnLane: !row.onLane, Lane: before.Lane, Listener: before.Listener, Log: before.Log}
			sendOwed(t, after, now.Add(shortestPause))
			if left := owedIn(t, pool); len(left) != 0 {
				t.Fatalf("a wake is still owed after its repeat: %+v", left)
			}
			sent := listener.sent()
			if len(sent) != row.sends {
				t.Fatalf("the listener was sent the wake %d times; want %d", len(sent), row.sends)
			}
			for _, send := range sent {
				if send.IdempotencyKey == "" || send.IdempotencyKey != sent[0].IdempotencyKey {
					t.Fatalf("the listener was sent the wake under the keys %q and %q; want one key", sent[0].IdempotencyKey, send.IdempotencyKey)
				}
			}
			if stored := storedOn(t, hub.client, laneOf(t, session)); len(stored) != row.stored {
				t.Fatalf("the lane holds the wake %d times; want %d", len(stored), row.stored)
			}
		})
	}
}

// A broker leaves a wake whose path it is not set up for to a broker that is: its own pass moves
// nothing of the wake's next send.
func TestABrokerLeavesAWakeItCannotSendToOneThatCan(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		onLane        bool
		sends, stored int
	}{
		{"a wake on the lane, first met by a broker with the listener alone", true, 0, 1},
		{"a wake through the listener, first met by a broker with the lane alone", false, 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session = "ses-two-brokers"
			hub, listener, pool, now := startHub(t), startListener(t), storetest.Open(t).Pool, time.Now()
			can := &Wakes{Pool: pool, OnLane: true, Lane: openLane(t, hub.url), Log: slog.New(slog.DiscardHandler)}
			cannot := &Wakes{Pool: pool, Listener: listener.envoy(), Log: can.Log}
			if !row.onLane {
				can, cannot = cannot, can
			}
			record(t, can, session, requestID, "expired", now)
			failure := cannot.SendOwed(t.Context(), now)
			sendOwed(t, can, now)
			if left := owedIn(t, pool); len(left) != 0 {
				t.Fatalf("the broker that can send the wake was left none to send, and it is still owed: %+v", left)
			}
			if sent, stored := len(listener.sent()), len(storedOn(t, hub.client, laneOf(t, session))); sent != row.sends || stored != row.stored {
				t.Fatalf("the listener was sent the wake %d times and the lane holds it %d times; want %d and %d", sent, stored, row.sends, row.stored)
			}
			if failure != nil {
				t.Fatalf("the broker that cannot send the wake answered %v; want no failure of its own", failure)
			}
		})
	}
}

// A wake is repeated for as long as the stream is sure to know its first send, and no longer: a pass
// that begins in the last minute of the duplicate window ends it unsent.
func TestNoWakeIsRepeatedInTheLastMinuteOfTheDuplicateWindow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		left            time.Duration
		sends, warnings int
	}{
		{2 * time.Minute, 1, 0},
		{30 * time.Second, 0, 1},
	} {
		t.Run(row.left.String(), func(t *testing.T) {
			t.Parallel()
			listener, now, capture := startListener(t), time.Now(), &logtest.Recorder{}
			w := &Wakes{Pool: storetest.Open(t).Pool, Listener: listener.envoy(), Log: slog.New(capture)}
			record(t, w, "ses-last", requestID, "expired", now)
			sendOwed(t, w, now.Add(contracts.DeliveryDuplicateWindow-row.left))
			if left := owedIn(t, w.Pool); len(left) != 0 {
				t.Fatalf("the broker still owes %+v", left)
			}
			if sent, warnings := len(listener.sent()), len(linesAt(capture, slog.LevelWarn)); sent != row.sends || warnings != row.warnings {
				t.Fatalf("with %s of the window left the wake was sent %d times with %d warnings; want %d and %d", row.left, sent, warnings, row.sends, row.warnings)
			}
		})
	}
}

// A wake that cannot be sent now holds no other back, is due again after a pause, and is given up
// one minute before the stream could store its repeat a second time. A pass that sends nothing in
// between still answers the failure.
func TestAWakeThatCannotBeSentWaitsAndIsGivenUp(t *testing.T) {
	t.Parallel()
	listener, pool, now := startListener(t, http.StatusServiceUnavailable, http.StatusOK, http.StatusServiceUnavailable), storetest.Open(t).Pool, time.Now()
	capture := &logtest.Recorder{}
	w := &Wakes{Pool: pool, Listener: listener.envoy(), Log: slog.New(capture)}
	record(t, w, "ses-stuck", requestID, "expired", now.Add(-time.Second))
	record(t, w, "ses-sent", requestID, "expired", now)

	pass := func(name string, at time.Time, want ...string) {
		t.Helper()
		if err := w.SendOwed(t.Context(), at); err == nil || !strings.Contains(err.Error(), "ses-stuck") {
			t.Fatalf("%s answered %v; want the failure of the unsent wake named", name, err)
		}
		var sessions []string
		for _, send := range listener.sent() {
			sessions = append(sessions, send.TargetSession)
		}
		if !slices.Equal(sessions, want) {
			t.Fatalf("%s sent the wakes of %q; want %q", name, sessions, want)
		}
	}
	pass("the first pass", now, "ses-stuck", "ses-sent")
	pass("a pass before the pause is over", now.Add(shortestPause-time.Second))
	pass("the pass after the pause", now.Add(shortestPause), "ses-stuck")
	if left := owedIn(t, pool); len(left) != 1 {
		t.Fatalf("the broker still owes %+v; want the unsent wake", left)
	}
	pass("the pass a minute before the duplicate window is over", now.Add(contracts.DeliveryDuplicateWindow-time.Minute))
	if left := owedIn(t, pool); len(left) != 0 {
		t.Fatalf("the broker still owes %+v at the end of its repeats", left)
	}
	if lines := linesAt(capture, slog.LevelWarn); len(lines) != 1 || lines[0]["session"] != "ses-stuck" || lines[0]["request"] != requestID {
		t.Fatalf("the broker's warnings are %v; want one naming the wake it gave up", lines)
	}
}

func TestAStoredWakeEndsTheFailureEvenWhereItsPassThenLosesTheDatabase(t *testing.T) {
	t.Parallel()
	pool, now := storetest.Open(t).Pool, time.Now()
	rename := func(from, to string) {
		if _, err := pool.Exec(context.Background(), "alter table "+from+" rename to "+to); err != nil {
			t.Errorf("rename %s: %v", from, err)
		}
	}
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		if sends.Add(1) == 1 {
			rw.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		rename("session_wakes", "session_wakes_away")
		_, _ = rw.Write([]byte(`{"event_id":"stored"}`))
	}))
	t.Cleanup(server.Close)
	w := &Wakes{Pool: pool, Listener: &Envoy{URL: server.URL, Account: staticAccount("account-token"), HTTP: server.Client()}, Log: slog.New(slog.DiscardHandler)}
	record(t, w, "ses-late", requestID, "expired", now)
	if err := w.SendOwed(t.Context(), now); err == nil {
		t.Fatal("the pass whose send failed answered no failure")
	}
	later := now.Add(shortestPause)
	if err := w.SendOwed(t.Context(), later); err == nil {
		t.Fatal("the pass that lost the database answered no failure")
	}
	rename("session_wakes_away", "session_wakes")
	if err := w.SendOwed(t.Context(), later); err != nil {
		t.Fatalf("with the wake stored and the database back, a pass answers %v; want no failure", err)
	}
}

func linesAt(capture *logtest.Recorder, level slog.Level) []map[string]string {
	var lines []map[string]string
	for _, line := range capture.Records() {
		if line.Level != level {
			continue
		}
		attrs := map[string]string{"msg": line.Message}
		line.Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value.String(); return true })
		lines = append(lines, attrs)
	}
	return lines
}

// A session hears its wake once from the listener's own binary, on either path, also where the
// broker died after the first send and sent it again: on the lane as its row's event, and through
// the listener on its agent subject, as the event that the broker's lines name.
func TestASessionHearsItsWakeOnceFromTheListener(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t)
	client := bustest.Client(t, server.NATSURL())
	storeLane(t, client)
	pool, now := storetest.Open(t).Pool, time.Now()
	lane := openLane(t, server.NATSURL())
	for _, row := range []struct {
		name, session, request string
		onLane                 bool
		onAgent                int
	}{
		{"on the lane", "ses-hears-lane", "11111111-3c5b-4a57-9d0e-6f1f0f5b8c11", true, 0},
		{"with the setting empty", "ses-hears-agent", "22222222-3c5b-4a57-9d0e-6f1f0f5b8c11", false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			host := server.Register(t, row.session, "Waits for a secret", "steer")
			capture := &logtest.Recorder{}
			w := &Wakes{Pool: pool, OnLane: row.onLane, Lane: lane, Log: slog.New(capture),
				Listener: &Envoy{URL: server.URL, Account: staticAccount(listenerservertest.SharedToken), HTTP: listenerClient(t)}}
			record(t, w, row.session, row.request, "expired", now)
			owed := owedIn(t, pool)
			dieIn(t, w, now, true)
			sendOwed(t, w, now.Add(shortestPause))

			frames := host.Heard(t, []string{row.request})[row.request]
			if len(frames) != 1 {
				t.Fatalf("the session heard its wake %d times; want once", len(frames))
			}
			if got := frames[0].Envelope; got.Source != "envoy" || got.Topic != contracts.LegacyAgentSubject(row.session) {
				t.Fatalf("the session heard %+v; want its own wake from envoy", got)
			}
			if stored := server.StoredForSession(t, row.session, row.request); stored != row.onAgent {
				t.Fatalf("the stream holds the wake %d times on the agent subject; want %d", stored, row.onAgent)
			}
			lines := linesAt(capture, slog.LevelInfo)
			if row.onLane {
				if len(lines) != 0 || frames[0].Envelope.EventID != owed[0].EventID {
					t.Fatalf("the lane's wake is event %s with the lines %v; want its row's event %s and no agent-subject line", frames[0].Envelope.EventID, lines, owed[0].EventID)
				}
				return
			}
			if len(lines) != 2 {
				t.Fatalf("the broker wrote %v for its two sends; want a line for each", lines)
			}
			for _, line := range lines {
				if line["event_id"] != frames[0].Envelope.EventID || line["session"] != row.session {
					t.Fatalf("the broker logged %v; want the event %s that session %s heard", line, frames[0].Envelope.EventID, row.session)
				}
			}
		})
	}
}

// A wake is recorded only for a session that the path it takes names as a target: the listener's
// send route (contracts.ServiceSendTarget) and, on the broker's own lane, the lane's subject too
// (native.BrokerWakeSubject), which takes fewer names, so a name with a ':' is a target of the
// route but not of the lane. Record refuses any other name with ErrSessionRefused and writes
// nothing, so no wake stands that its own path refuses and then deletes. The wakes are counted in
// Record's own transaction, before it ends: the sweep commits that transaction after a refusal,
// so a row written before the refusal would stand.
func TestAWakeIsRecordedOnlyForASessionItsPathTakes(t *testing.T) {
	t.Parallel()
	pool, now := storetest.Open(t).Pool, time.Now()
	for _, row := range []struct {
		session       string
		onLane, takes bool
	}{
		{"ses-plain", true, true},
		{"ses-plain", false, true},
		{"ses:colon", true, false},
		{"ses:colon", false, true},
		{"legacy.dotted", true, false},
		{"legacy.dotted", false, false},
		{"takeover", false, false},
		{" ses-padded ", false, false},
	} {
		w := &Wakes{Pool: pool, OnLane: row.onLane, Listener: &Envoy{}}
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		err = w.Record(t.Context(), tx, row.session, requestID, "expired", now)
		var recorded int
		if err := tx.QueryRow(t.Context(), `select count(*) from session_wakes where session_id = $1 and lane = $2`, row.session, row.onLane).Scan(&recorded); err != nil {
			t.Fatalf("read the owed wakes: %v", err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatalf("end the transaction: %v", err)
		}
		if row.takes && (err != nil || recorded != 1) {
			t.Errorf("Record(%q, lane %t) = %v with %d wakes recorded; want one wake and no error", row.session, row.onLane, err, recorded)
		}
		if !row.takes && (!errors.Is(err, ErrSessionRefused) || recorded != 0) {
			t.Errorf("Record(%q, lane %t) = %v with %d wakes recorded; want ErrSessionRefused and none", row.session, row.onLane, err, recorded)
		}
	}
}

// A wake recorded before the broker held a receipt's session to its rule can name a session with
// spaces around it. The listener's send route trims a target before it reads it, so such a wake,
// sent, reaches the session that the trimmed name names, which can be another session. The broker
// sends it to no session: it deletes the wake with a warning, as one the listener refused.
func TestAStoredWakeForAPaddedNameReachesNoSessionAtTheTrimmedName(t *testing.T) {
	t.Parallel()
	server := listenerservertest.Start(t)
	pool, now := storetest.Open(t).Pool, time.Now()
	const trimmed = "ses-at-the-trimmed-name"
	server.Register(t, trimmed, "Waits for a secret", "steer")
	capture := &logtest.Recorder{}
	w := &Wakes{Pool: pool, Log: slog.New(capture),
		Listener: &Envoy{URL: server.URL, Account: staticAccount(listenerservertest.SharedToken), HTTP: listenerClient(t)}}
	record(t, w, trimmed, requestID, "expired", now)
	if _, err := pool.Exec(t.Context(), `update session_wakes set session_id = ' ' || session_id || ' '`); err != nil {
		t.Fatalf("store the wake under the padded name: %v", err)
	}
	if err := w.SendOwed(t.Context(), now); err != nil {
		t.Fatalf("send the owed wakes: %v", err)
	}
	if stored := server.StoredForSession(t, trimmed, requestID); stored != 0 {
		t.Fatalf("the session %s was sent the wake of %q %d times; want none", trimmed, " "+trimmed+" ", stored)
	}
	if left := owedIn(t, pool); len(left) != 0 {
		t.Fatalf("the broker still owes %+v; want the wake deleted", left)
	}
	if warnings := linesAt(capture, slog.LevelWarn); len(warnings) != 1 || warnings[0]["session"] != " "+trimmed+" " || warnings[0]["request"] != requestID {
		t.Fatalf("the broker warned %v; want one warning naming the padded session and its request", warnings)
	}
}
