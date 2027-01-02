package wake

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wake/waketest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

const requestID = "7a1f2f5e-3c5b-4a57-9d0e-6f1f0f5b8c11"

func startHub(t *testing.T) *waketest.Hub {
	t.Helper()
	hub := waketest.StartHub(t)
	hub.StoreLane(t)
	return hub
}

func openLane(t *testing.T, hub *waketest.Hub) *Lane {
	t.Helper()
	lane, err := NewLane([]string{hub.URL}, hub.TokenFile, "BROKER_ENVOY_WAKE_TOKEN_FILE")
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

// publisher is the lane's JetStream with publish in place of the hub, for a test that says which
// publishes fail and when.
type publisher struct {
	jetstream.JetStream
	publish func(session string) error
}

func (p publisher) PublishMsg(_ context.Context, message *natsgo.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	session, _ := native.ParseBrokerWakeSubject(message.Subject)
	if err := p.publish(session); err != nil {
		return nil, err
	}
	return &jetstream.PubAck{Stream: bus.Stream}, nil
}

func laneTo(publish func(session string) error) *Lane { return &Lane{js: publisher{publish: publish}} }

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
	if err := w.Lane.send(t.Context(), owed); err != nil {
		t.Fatalf("send the owed wake: %v", err)
	}
}

type wakeIDs struct{ message, event, dedupe string }

func idsOf(t *testing.T, messageID string, data []byte) wakeIDs {
	t.Helper()
	item, err := listenerwire.DecodeEnvelope(data)
	if err != nil {
		t.Fatalf("nobody can read the wake %s: %v", data, err)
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
		RequestID: requestID, State: "expired", RecordedAt: time.Now(),
	}
	lane := openLane(t, hub)
	allowed, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	lane.conn.SetErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, _ error) { stop() })
	if err := lane.send(allowed, owed); err != nil {
		t.Fatalf("publish under the broker's grant: %v", err)
	}
	stored := storedOn(t, hub.Client, laneOf(t, owed.SessionID))
	if len(stored) != 1 {
		t.Fatalf("the stream holds %d wakes; want one", len(stored))
	}
	if got, want := idsOf(t, stored[0].MsgID, stored[0].Data), recordedIDs(owed); got != want {
		t.Fatalf("the stored wake has %+v; want %+v", got, want)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	refused := make(chan error, 1)
	conn, err := natsgo.Connect(hub.URL, natsgo.UserInfo("service", waketest.Token),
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
// addressed to the session's agent topic and passes the lane's readers' rule.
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
			published, err := hub.Client.Conn.SubscribeSync(lane)
			if err != nil {
				t.Fatalf("listen on the lane: %v", err)
			}
			if err := hub.Client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("listen on the lane: %v", err)
			}

			first := &Wakes{Pool: pool, OnLane: true, Lane: openLane(t, hub)}
			record(t, first, session, requestID, "expired", now)
			owed := owedIn(t, pool)
			if len(owed) != 1 || len(storedOn(t, hub.Client, lane)) != 0 {
				t.Fatalf("before the first send the broker holds %+v; want one row and nothing stored", owed)
			}
			want := recordedIDs(owed[0])
			dieIn(t, first, now, row.afterSend)

			next := &Wakes{Pool: pool, OnLane: true, Lane: openLane(t, hub)}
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
			stored := storedOn(t, hub.Client, lane)
			if len(stored) != 1 {
				t.Fatalf("the stream holds the wake %d times; want once", len(stored))
			}
			if refusal := copyrules.LaneMessageRefusal(stored[0].Subject, stored[0].HeaderBlock); refusal != "" {
				t.Fatalf("the lane's readers refuse the wake: %s", refusal)
			}
			if onAgent := storedOn(t, hub.Client, contracts.LegacyAgentSubject(session)); len(onAgent) != 0 {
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
	w := &Wakes{Pool: storetest.Open(t).Pool, OnLane: true, Lane: openLane(t, hub)}
	record(t, w, session, requestID, "expired", now)
	record(t, w, session, requestID, "expired", now)
	sendOwed(t, w, now)
	stored := storedOn(t, hub.Client, laneOf(t, session))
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

// A broker whose setting no longer names the lane records no new wake, and still sends the wakes that
// it owes there: one that the stream already has is the same message again, so it is stored once.
func TestAnOwedWakeGoesOutOnceTheLaneSettingIsCleared(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		afterSend bool
	}{
		{"not yet published", false},
		{"published once", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session = "ses-cleared"
			hub, pool, now := startHub(t), storetest.Open(t).Pool, time.Now()
			before := &Wakes{Pool: pool, OnLane: true, Lane: openLane(t, hub)}
			record(t, before, session, requestID, "expired", now)
			dieIn(t, before, now, row.afterSend)

			after := &Wakes{Pool: pool, Lane: before.Lane}
			record(t, after, "ses-later", requestID, "expired", now)
			sendOwed(t, after, now.Add(shortestPause))
			if left := owedIn(t, pool); len(left) != 0 {
				t.Fatalf("a wake is still owed after its repeat: %+v", left)
			}
			if stored := storedOn(t, hub.Client, laneOf(t, session)); len(stored) != 1 {
				t.Fatalf("the lane holds the wake %d times; want once", len(stored))
			}
			if stored := storedOn(t, hub.Client, laneOf(t, "ses-later")); len(stored) != 0 {
				t.Fatalf("the lane holds %d wakes of a request that ended with the setting cleared; want none", len(stored))
			}
		})
	}
}

// A broker with no login for the lane leaves a wake to a broker that has one: its own pass moves
// nothing of the wake's next send.
func TestABrokerWithNoLaneLeavesAWakeToOneThatHasIt(t *testing.T) {
	t.Parallel()
	pool, now := storetest.Open(t).Pool, time.Now()
	var sent []string
	can := &Wakes{Pool: pool, OnLane: true, Lane: laneTo(func(session string) error { sent = append(sent, session); return nil })}
	cannot := &Wakes{Pool: pool}
	record(t, can, "ses-two-brokers", requestID, "expired", now)
	sendOwed(t, cannot, now)
	if left := owedIn(t, pool); len(left) != 1 {
		t.Fatalf("after the pass of a broker with no lane the table holds %+v; want the wake", left)
	}
	sendOwed(t, can, now)
	if left := owedIn(t, pool); len(left) != 0 || !slices.Equal(sent, []string{"ses-two-brokers"}) {
		t.Fatalf("the broker with the lane sent %q and the table still holds %+v; want the one wake sent at once", sent, left)
	}
}

// A broker that publishes on no lane owes no wake. The same request owes one on the lane.
func TestABrokerWithNoLaneOwesNoWake(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	record(t, &Wakes{Pool: pool}, "ses-untold", requestID, "expired", time.Now())
	if owed := owedIn(t, pool); len(owed) != 0 {
		t.Fatalf("a broker with no lane recorded %+v", owed)
	}
	record(t, &Wakes{Pool: pool, OnLane: true}, "ses-untold", requestID, "expired", time.Now())
	if owed := owedIn(t, pool); len(owed) != 1 || owed[0].SessionID != "ses-untold" {
		t.Fatalf("a broker on the lane recorded %+v; want the one wake of ses-untold", owed)
	}
}

// A row whose lane is false is never sent, neither on the lane nor on the session's agent subject, by a
// broker that sends the lane's wake beside it. It stays until its repeats are over, and then it is
// deleted with one warning.
func TestAWakeThatIsNotTheLanesIsNeverSentAndEndsWithItsRepeats(t *testing.T) {
	t.Parallel()
	const former, onLane = "ses-former-path", "ses-on-the-lane"
	hub, pool, now := startHub(t), storetest.Open(t).Pool, time.Now()
	capture := &logtest.Recorder{}
	w := &Wakes{Pool: pool, OnLane: true, Lane: openLane(t, hub), Log: slog.New(capture)}
	record(t, w, former, requestID, "expired", now)
	if _, err := pool.Exec(t.Context(), `update session_wakes set lane = false`); err != nil {
		t.Fatalf("store the wake as one that is not the lane's: %v", err)
	}
	record(t, w, onLane, requestID, "expired", now)

	for _, age := range []time.Duration{0, shortestPause, 71 * time.Hour} {
		sendOwed(t, w, now.Add(age))
		if left := owedIn(t, pool); len(left) != 1 || left[0].SessionID != former {
			t.Fatalf("at the age of %s the table holds %+v; want the wake of %s alone", age, left, former)
		}
	}
	sendOwed(t, w, now.Add(contracts.DeliveryDuplicateWindow))
	if left := owedIn(t, pool); len(left) != 0 {
		t.Fatalf("at the end of the duplicate window the table holds %+v; want nothing", left)
	}
	for _, subject := range []string{laneOf(t, former), contracts.LegacyAgentSubject(former)} {
		if stored := storedOn(t, hub.Client, subject); len(stored) != 0 {
			t.Fatalf("the stream holds %d messages on %s; want none", len(stored), subject)
		}
	}
	if stored := storedOn(t, hub.Client, laneOf(t, onLane)); len(stored) != 1 {
		t.Fatalf("the stream holds the lane's own wake %d times; want once", len(stored))
	}
	if lines := linesAt(capture, slog.LevelWarn); len(lines) != 1 || lines[0]["session"] != former || lines[0]["request"] != requestID {
		t.Fatalf("the broker's warnings are %v; want one naming the wake it gave up", lines)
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
			sends, now, capture := 0, time.Now(), &logtest.Recorder{}
			w := &Wakes{Pool: storetest.Open(t).Pool, OnLane: true, Lane: laneTo(func(string) error { sends++; return nil }), Log: slog.New(capture)}
			record(t, w, "ses-last", requestID, "expired", now)
			sendOwed(t, w, now.Add(contracts.DeliveryDuplicateWindow-row.left))
			if left := owedIn(t, w.Pool); len(left) != 0 {
				t.Fatalf("the broker still owes %+v", left)
			}
			if warnings := len(linesAt(capture, slog.LevelWarn)); sends != row.sends || warnings != row.warnings {
				t.Fatalf("with %s of the window left the wake was sent %d times with %d warnings; want %d and %d", row.left, sends, warnings, row.sends, row.warnings)
			}
		})
	}
}

// A wake that cannot be sent now holds no other back, is due again after a pause, and is given up
// one minute before the stream could store its repeat a second time. A pass that sends nothing in
// between still answers the failure.
func TestAWakeThatCannotBeSentWaitsAndIsGivenUp(t *testing.T) {
	t.Parallel()
	pool, now := storetest.Open(t).Pool, time.Now()
	capture := &logtest.Recorder{}
	var sends []string
	lane := laneTo(func(session string) error {
		sends = append(sends, session)
		if session == "ses-stuck" {
			return errors.New("the stream gives no answer")
		}
		return nil
	})
	w := &Wakes{Pool: pool, OnLane: true, Lane: lane, Log: slog.New(capture)}
	record(t, w, "ses-stuck", requestID, "expired", now.Add(-time.Second))
	record(t, w, "ses-sent", requestID, "expired", now)

	pass := func(name string, at time.Time, want ...string) {
		t.Helper()
		sends = nil
		if err := w.SendOwed(t.Context(), at); err == nil || !strings.Contains(err.Error(), "ses-stuck") {
			t.Fatalf("%s answered %v; want the failure of the unsent wake named", name, err)
		}
		if !slices.Equal(sends, want) {
			t.Fatalf("%s sent the wakes of %q; want %q", name, sends, want)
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
	sends := 0
	lane := laneTo(func(string) error {
		if sends++; sends == 1 {
			return errors.New("the stream gives no answer")
		}
		rename("session_wakes", "session_wakes_away")
		return nil
	})
	w := &Wakes{Pool: pool, OnLane: true, Lane: lane, Log: slog.New(slog.DiscardHandler)}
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

// A wake is recorded only for a session that the lane takes as a target: one that a service may send
// to (contracts.ServiceSendTarget), by a name that the lane's subject can hold
// (native.BrokerWakeSubject). Record refuses any other name with ErrSessionRefused and writes
// nothing, so no wake stands that the lane refuses and then deletes. The wakes are counted in
// Record's own transaction, before it ends: the sweep commits that transaction after a refusal,
// so a row written before the refusal would stand.
func TestAWakeIsRecordedOnlyForASessionTheLaneTakes(t *testing.T) {
	t.Parallel()
	pool, now := storetest.Open(t).Pool, time.Now()
	w := &Wakes{Pool: pool, OnLane: true}
	for _, row := range []struct {
		session string
		takes   bool
	}{
		{"ses-plain", true},
		{"ses:colon", false},
		{"legacy.dotted", false},
		{"takeover", false},
		{" ses-padded ", false},
	} {
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		err = w.Record(t.Context(), tx, row.session, requestID, "expired", now)
		var recorded int
		if err := tx.QueryRow(t.Context(), `select count(*) from session_wakes where session_id = $1 and lane`, row.session).Scan(&recorded); err != nil {
			t.Fatalf("read the owed wakes: %v", err)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatalf("end the transaction: %v", err)
		}
		if row.takes && (err != nil || recorded != 1) {
			t.Errorf("Record(%q) = %v with %d wakes recorded; want one wake and no error", row.session, err, recorded)
		}
		if !row.takes && (!errors.Is(err, ErrSessionRefused) || recorded != 0) {
			t.Errorf("Record(%q) = %v with %d wakes recorded; want ErrSessionRefused and none", row.session, err, recorded)
		}
	}
}

// A stored wake can name a session with spaces around it, which the lane's subject cannot hold. It
// reaches no session, also not the one of the trimmed name: the broker deletes it with a warning.
func TestAStoredWakeForAPaddedNameReachesNoSession(t *testing.T) {
	t.Parallel()
	const trimmed = "ses-at-the-trimmed-name"
	hub, pool, now := startHub(t), storetest.Open(t).Pool, time.Now()
	capture := &logtest.Recorder{}
	w := &Wakes{Pool: pool, OnLane: true, Lane: openLane(t, hub), Log: slog.New(capture)}
	record(t, w, trimmed, requestID, "expired", now)
	if _, err := pool.Exec(t.Context(), `update session_wakes set session_id = ' ' || session_id || ' '`); err != nil {
		t.Fatalf("store the wake under the padded name: %v", err)
	}
	sendOwed(t, w, now)
	for _, subject := range []string{laneOf(t, trimmed), contracts.LegacyAgentSubject(trimmed)} {
		if stored := storedOn(t, hub.Client, subject); len(stored) != 0 {
			t.Fatalf("the stream holds %d messages on %s; want none", len(stored), subject)
		}
	}
	if left := owedIn(t, pool); len(left) != 0 {
		t.Fatalf("the broker still owes %+v; want the wake deleted", left)
	}
	if warnings := linesAt(capture, slog.LevelWarn); len(warnings) != 1 || warnings[0]["session"] != " "+trimmed+" " || warnings[0]["request"] != requestID {
		t.Fatalf("the broker warned %v; want one warning naming the padded session and its request", warnings)
	}
}
