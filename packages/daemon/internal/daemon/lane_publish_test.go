package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

const (
	testStateLane  = "notifications.legion.legion.state"
	testWorkerLane = "notifications.legion.legion.worker"
)

type laneRig struct {
	*stateRig
	server *testnats.RefusingProxy
	conn   *nats.Conn
	stream jetstream.Stream
	clock  time.Time
}

func newLaneRig(t *testing.T, captured ...string) *laneRig {
	t.Helper()
	_, url := testnats.StartInProcess(t)
	admin, err := jetstream.New(testnats.Connect(t, url))
	if err != nil {
		t.Fatal(err)
	}
	r := &laneRig{stateRig: newStateRig(t), server: testnats.NewRefusingProxy(t, strings.TrimPrefix(url, "nats://")), clock: time.Now(),
		stream: testnats.CreateStream(t, admin, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: captured, MaxMsgSize: 8 << 10})}
	r.conn = testnats.Connect(t, "nats://"+r.server.Addr, nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
	r.runner.now = func() time.Time { return r.clock }
	r.runner.life = t.Context()
	r.runner.laneStream = notify.NewLanes(func() *nats.Conn { return r.conn }, r.runner.now)
	r.runner.alerts, err = alertline.NewRoute(t.Context(), r.runner.log, "LEGION", "")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *laneRig) queue(t *testing.T, payload record.OutboxPayload) int64 {
	t.Helper()
	var id int64
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		row, err := record.NewOutboxRow("LEGION", payload, r.clock)
		if err != nil {
			return err
		}
		id, err = r.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("queue a %T: %v", payload, err)
	}
	return id
}

func (r *laneRig) queueState(t *testing.T) int64 {
	t.Helper()
	return r.queue(t, record.StateAdmission{Project: "LEGION", Run: stateTestRun, Admission: json.RawMessage(`{"cap":4}`)})
}

func (r *laneRig) queueWorker(t *testing.T) int64 {
	t.Helper()
	return r.queue(t, record.WorkerEvent{Project: "LEGION", Run: stateTestRun, At: r.clock,
		Events: []workerevent.Event{{Kind: workerevent.End, Issue: "LEGION-1", Role: "implementer", Session: "session-1"}}})
}

func (r *laneRig) keyOf(t *testing.T, id int64) string {
	t.Helper()
	var created time.Time
	if err := r.pool.QueryRow(t.Context(), `select created_at from outbox where id = $1`, id).Scan(&created); err != nil {
		t.Fatalf("read the row %d: %v", id, err)
	}
	return record.OutboxPublishKey(id, created)
}

func (r *laneRig) pass(t *testing.T) {
	t.Helper()
	if err := r.runner.RunOnce(pg.Worker(t.Context(), pg.ClassSupervise)); err != nil {
		t.Fatalf("run the due rows: %v", err)
	}
}

func (r *laneRig) queued(t *testing.T) []int64 {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select id from outbox order by id`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func (r *laneRig) stored(t *testing.T) []listenerwire.Envelope {
	t.Helper()
	info, err := r.stream.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var stored []listenerwire.Envelope
	for seq := uint64(1); seq <= info.State.LastSeq; seq++ {
		held, err := r.stream.GetMsg(t.Context(), seq)
		if err != nil {
			t.Fatalf("read message %d of the stream: %v", seq, err)
		}
		var envelope listenerwire.Envelope
		if err := json.Unmarshal(held.Data, &envelope); err != nil || envelope.Topic != held.Subject {
			t.Fatalf("message %d on %s is %s (%v), want an envelope of that topic", seq, held.Subject, held.Data, err)
		}
		stored = append(stored, envelope)
	}
	return stored
}

func laneReader(t *testing.T, js jetstream.JetStream) func(topic string) []listenerPublish {
	t.Helper()
	return func(topic string) []listenerPublish {
		t.Helper()
		stream, err := js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
		if err != nil {
			t.Fatalf("open the notification stream: %v", err)
		}
		var stored []listenerPublish
		for from := uint64(1); ; {
			held, err := stream.GetMsg(t.Context(), from, jetstream.WithGetMsgSubject(topic))
			if errors.Is(err, jetstream.ErrMsgNotFound) {
				return stored
			}
			if err != nil {
				t.Fatalf("read the stream's message on %s from %d: %v", topic, from, err)
			}
			var envelope listenerwire.Envelope
			if err := json.Unmarshal(held.Data, &envelope); err != nil {
				t.Fatalf("decode the message %d on %s: %v", held.Sequence, topic, err)
			}
			stored = append(stored, listenerPublish{Topic: envelope.Topic, Message: envelope.PayloadSummary, Payload: envelope.Payload, DedupeKey: envelope.DedupeKey})
			from = held.Sequence + 1
		}
	}
}

func (r *laneRig) alertKeys(t *testing.T) []string {
	t.Helper()
	var keys []string
	for line := range strings.Lines(r.logged.String()) {
		var entry struct{ Msg, Kind, Key string }
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("read the log line %s: %v", line, err)
		}
		if entry.Msg == alertline.Message {
			keys = append(keys, entry.Key)
		}
	}
	return keys
}

func (r *laneRig) alerted(t *testing.T, want string) {
	t.Helper()
	testwait.Eventually(t, "the alert "+want+" alone", func() bool { return slices.Equal(r.alertKeys(t), []string{want}) })
}

// The daemon stores its state and worker messages in Envoy's stream itself, under the row's key and with the payload
// that the listener's route would have sent, and the route sees neither.
func TestAStateAndAWorkerRowAreStoredInTheStreamWithoutTheRoute(t *testing.T) {
	t.Parallel()
	r := newLaneRig(t, "notifications.>")
	state, worker := r.queueState(t), r.queueWorker(t)
	keys := map[string]string{testStateLane: r.keyOf(t, state), testWorkerLane: r.keyOf(t, worker)}
	r.pass(t)
	stored := r.stored(t)
	if len(stored) != 2 || len(r.queued(t)) != 0 || len(r.publisher.publishes()) != 0 {
		t.Fatalf("the stream holds %+v, the outbox %v and the route sent %+v; want both messages in the stream alone; log:\n%s",
			stored, r.queued(t), r.publisher.publishes(), r.logged.String())
	}
	for _, envelope := range stored {
		if envelope.DedupeKey != keys[envelope.Topic] || envelope.Source != "agent" || envelope.EventID == "" || envelope.PayloadSummary == "" {
			t.Errorf("the message on %s is %+v, want the key %s and the route's own form", envelope.Topic, envelope, keys[envelope.Topic])
		}
		switch envelope.Topic {
		case testStateLane:
			var message stateevent.Message
			if err := json.Unmarshal([]byte(envelope.Payload), &message); err != nil || message.Project != "LEGION" || message.Seq != 1 || len(message.Events) != 1 {
				t.Errorf("the state message is %s (%v), want the one event of LEGION at 1", envelope.Payload, err)
			}
		case testWorkerLane:
			var message record.WorkerEvent
			if err := json.Unmarshal([]byte(envelope.Payload), &message); err != nil || len(message.Events) != 1 || message.Events[0].Session != "session-1" {
				t.Errorf("the worker message is %s (%v), want the end of session-1", envelope.Payload, err)
			}
		}
	}
}

func (r *laneRig) sendAndLoseTheFinish(t *testing.T, id int64) {
	t.Helper()
	var row record.OutboxRow
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var claimed bool
		var err error
		row, claimed, err = r.records.ClaimRow(ctx, tx, id, r.clock, time.Minute)
		if err == nil && !claimed {
			t.Fatalf("row %d was not claimable", id)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `update outbox set lease_token = 'lost', lease_until = $2 where id = $1`, id, r.clock.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := r.runner.run(pg.Worker(t.Context(), pg.ClassSupervise), row); err != nil {
		t.Fatalf("send row %d under the lease it lost: %v", id, err)
	}
}

// A daemon that stops between the stream's answer and the row's finish sends the row again, and the stream keeps the one
// copy. It catches an id that changes with the attempt.
func TestALaneRowSentAgainAfterItsFinishWasLostIsStoredOnce(t *testing.T) {
	t.Parallel()
	r := newLaneRig(t, "notifications.>")
	for _, id := range []int64{r.queueState(t), r.queueWorker(t)} {
		r.sendAndLoseTheFinish(t, id)
	}
	if stored, queued := r.stored(t), r.queued(t); len(stored) != 2 || len(queued) != 2 {
		t.Fatalf("after the first send the stream holds %d messages and the outbox %v, want both in each", len(stored), queued)
	}
	r.pass(t)
	if stored, queued := r.stored(t), r.queued(t); len(stored) != 2 || len(queued) != 0 {
		t.Fatalf("after the second send the stream holds %d messages and the outbox %v, want the two messages once and no row", len(stored), queued)
	}
}

// A state row sent again with more rows of its transaction is a message of its own, because a daemon of another release can
// end a message at another row. It catches an id that does not name the last row: the stream would drop the second message
// as a repeat, and the daemon would delete the rows that only it carries.
func TestAStateRowSentAgainWithMoreRowsIsStoredAgain(t *testing.T) {
	t.Parallel()
	r := newLaneRig(t, "notifications.>")
	head := r.queueState(t)
	r.sendAndLoseTheFinish(t, head)
	next := r.queueState(t)
	if _, err := r.pool.Exec(t.Context(), `update outbox set state_tx = (select state_tx from outbox where id = $1) where id = $2`, head, next); err != nil {
		t.Fatal(err)
	}
	r.pass(t)
	var carried [][2]int64
	for _, envelope := range r.stored(t) {
		var message stateevent.Message
		if err := json.Unmarshal([]byte(envelope.Payload), &message); err != nil {
			t.Fatalf("read the state message %s: %v", envelope.Payload, err)
		}
		carried = append(carried, [2]int64{message.FirstSeq, message.Seq})
	}
	if want := [][2]int64{{1, 1}, {1, 2}}; !slices.Equal(carried, want) || len(r.queued(t)) != 0 {
		t.Fatalf("the stream's messages carry the sequences %v and the outbox holds %v, want %v and no row; log:\n%s", carried, r.queued(t), want, r.logged.String())
	}
}

// A login that may not publish to a lane leaves the lane to the listener's route, under the row's key and with one
// alert. The daemon asks the server again with its next login, and after GrantRefusalLasts where the login stands.
func TestALaneOutsideTheLoginsGrantGoesByTheRouteUntilTheServerTakesIt(t *testing.T) {
	t.Parallel()
	r := newLaneRig(t, "notifications.>")
	r.server.Refuse(testStateLane)
	routed := func(want int) {
		t.Helper()
		id := r.queueState(t)
		key := r.keyOf(t, id)
		r.pass(t)
		sent := r.publisher.publishes()
		if len(sent) != want || sent[want-1].topic != testStateLane || sent[want-1].key != key || len(r.queued(t)) != 0 || len(r.stored(t)) != 0 {
			t.Fatalf("the route sent %+v and the stream holds %d messages, want %d by the route alone, the last under %s; log:\n%s",
				sent, len(r.stored(t)), want, key, r.logged.String())
		}
	}
	asked := func(want int) {
		t.Helper()
		if refused := r.server.Refused(testStateLane); refused != want {
			t.Fatalf("the server refused %d publishes, want %d", refused, want)
		}
	}
	routed(1)
	routed(2)
	asked(1)
	r.clock = r.clock.Add(notify.GrantRefusalLasts)
	routed(3)
	asked(2)
	r.alerted(t, "lane-not-stored/"+testStateLane+"/outside_grant")

	r.server.Allow(testStateLane)
	before := r.conn.Stats().Reconnects
	r.server.Drop()
	testwait.Eventually(t, "the daemon's connection to come back", func() bool {
		return r.conn.IsConnected() && r.conn.Stats().Reconnects > before
	})
	r.queueState(t)
	r.pass(t)
	if stored, sent := r.stored(t), r.publisher.publishes(); len(stored) != 1 || len(sent) != 3 {
		t.Fatalf("with a login that may publish, the stream holds %d messages and the route sent %d, want the new message in the stream", len(stored), len(sent))
	}
}

// An alert topic that does not answer holds up no lane: the lane's messages go out while the one publish of the alert is
// still open.
func TestAnAlertTopicThatHangsHoldsUpNoLane(t *testing.T) {
	t.Parallel()
	r := newLaneRig(t, "notifications.>")
	var asked, ended atomic.Int32
	r.runner.alerts = alertRouteTo(t, r.logged, http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		_, _ = io.Copy(io.Discard, request.Body)
		asked.Add(1)
		<-request.Context().Done()
		ended.Add(1)
	}))
	r.server.Refuse(testStateLane)
	for range 2 {
		r.queueState(t)
		r.pass(t)
	}
	if sent := r.publisher.publishes(); len(sent) != 2 || len(r.queued(t)) != 0 {
		t.Fatalf("the route sent %+v and the outbox holds %v, want both messages sent", sent, r.queued(t))
	}
	testwait.Eventually(t, "the alert topic to be asked", func() bool { return asked.Load() > 0 })
	if asked.Load() != 1 || ended.Load() != 0 {
		t.Fatalf("the alert topic was asked %d times and %d of them ended before the lane went on, want one that is still open", asked.Load(), ended.Load())
	}
}

// A message on a subject that the stream does not capture stays queued with one alert, and the route, which writes to the
// same stream, does not get it.
func TestALaneMessageThatTheStreamDoesNotCaptureStaysQueued(t *testing.T) {
	t.Parallel()
	r := newLaneRig(t, "notifications.agent.>")
	id := r.queueWorker(t)
	for range 2 {
		r.pass(t)
		r.clock = r.clock.Add(time.Hour)
	}
	if queued := r.queued(t); !slices.Equal(queued, []int64{id}) || len(r.publisher.publishes()) != 0 || len(r.stored(t)) != 0 {
		t.Fatalf("the outbox holds %v and the route sent %+v, want the row %d still queued and nothing sent; log:\n%s",
			queued, r.publisher.publishes(), id, r.logged.String())
	}
	r.alerted(t, "lane-not-stored/"+testWorkerLane+"/uncaptured")
}

// A message that is larger than the stream takes ends its row with one alert, and the lane goes on with its next message.
func TestALaneMessageThatIsTooLargeEndsItsRowAndTheLaneGoesOn(t *testing.T) {
	t.Parallel()
	for lane, payload := range map[string]func(text string) record.OutboxPayload{
		testStateLane: func(text string) record.OutboxPayload {
			return record.StateAdmission{Project: "LEGION", Run: stateTestRun, Admission: json.RawMessage(`{"text":"` + text + `"}`)}
		},
		testWorkerLane: func(text string) record.OutboxPayload {
			return record.WorkerEvent{Project: "LEGION", Run: stateTestRun, At: time.Now(),
				Events: []workerevent.Event{{Kind: workerevent.End, Issue: "LEGION-1", Role: "implementer", Session: text}}}
		},
	} {
		t.Run(lane, func(t *testing.T) {
			t.Parallel()
			r := newLaneRig(t, "notifications.>")
			r.queue(t, payload(strings.Repeat("L", 9<<10)))
			next := r.keyOf(t, r.queue(t, payload("short")))
			for range 2 {
				r.pass(t)
				r.clock = r.clock.Add(time.Hour)
			}
			stored := r.stored(t)
			if queued := r.queued(t); len(queued) != 0 || len(stored) != 1 || stored[0].Topic != lane || stored[0].DedupeKey != next {
				t.Fatalf("the outbox holds %v and the stream %+v, want no row and the next message, %s, alone; log:\n%s", queued, stored, next, r.logged.String())
			}
			if sent := r.publisher.publishes(); len(sent) != 0 {
				t.Fatalf("the route sent %+v, want nothing", sent)
			}
			r.alerted(t, "lane-not-stored/"+lane+"/too_large")
			if dropped := strings.Count(r.logged.String(), "refused by Envoy and dropped"); dropped != 1 {
				t.Fatalf("the log names %d dropped messages, want one:\n%s", dropped, r.logged.String())
			}
		})
	}
}

// Without its NATS connection the daemon keeps a lane's row and sends it by no other way, since the stream could hold an
// earlier attempt's message. A row whose nonce cannot make an id ends, as no attempt can store it.
func TestALaneRowWaitsForTheConnectionAndEndsOnlyWhenNoAttemptCanStoreIt(t *testing.T) {
	t.Parallel()
	r := newLaneRig(t, "notifications.>")
	conn := r.conn
	r.conn = nil
	id := r.queueWorker(t)
	r.pass(t)
	if queued := r.queued(t); !slices.Equal(queued, []int64{id}) || len(r.publisher.publishes()) != 0 || len(r.alertKeys(t)) != 0 {
		t.Fatalf("without a connection the outbox holds %v, the route sent %+v and the alerts are %v; want the row %d kept and nothing else",
			queued, r.publisher.publishes(), r.alertKeys(t), id)
	}
	r.conn, r.clock = conn, r.clock.Add(time.Hour)
	if _, err := r.pool.Exec(t.Context(), `update outbox set publish_nonce = 'no nonce' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	r.pass(t)
	if queued := r.queued(t); len(queued) != 0 || len(r.stored(t)) != 0 || len(r.publisher.publishes()) != 0 {
		t.Fatalf("the outbox holds %v, want the row with no usable nonce ended and nothing sent; log:\n%s", queued, r.logged.String())
	}
}
