package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// This file holds the tests of the wait for the state lane (awaitStateLane) that the snapshot
// answer's body and the state route's observed view each make, over serve's own wiring
// (serveState), and their rig, laneRig.

// laneHeldPublisher is the listener as the daemon's outbox and its answer to snapshot requests both
// publish through it (outboxPublisher, which keeps each publish it takes, in order): while held, it
// refuses every message of the state lane's rows as a listener that cannot reach the bus does, and
// takes the answer's messages.
type laneHeldPublisher struct {
	*outboxPublisher
	held atomic.Bool
}

func (p *laneHeldPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	if p.held.Load() && !strings.HasPrefix(key, "legion-state-snapshot:") {
		return "", errors.New(`publish notice to notifications.legion.legion.state: listener returned 503 Service Unavailable: {"error":"envoy: the message bus did not answer: nats: timeout"}`)
	}
	return p.outboxPublisher.Publish(ctx, topic, message, payload, key)
}

// laneRig is the daemon's answer to snapshot requests and the options its API serves its state
// from, both built by serve's own wiring (serveState) over a stateRig's outbox, whose lane runs on
// clock: the outbox and the answer publish through listener, the answer reads its body through the
// state route's typed read over the rig's database (api.ObservedReader over opts), counts its
// stream budget there, and logs as JSON into answerLog, and opts's observed view waits for the
// rig's state lane where serveState wires it (api.Options.StateLane). Its project's state lane has
// published sequence 1, and holds sequences 2 and 3, the rows held, committed in two transactions,
// sequence 2 refused once while listener is held.
type laneRig struct {
	*stateRig
	listener  *laneHeldPublisher
	clock     *heldClock
	answer    *stateSnapshots
	answerLog *syncBuffer
	opts      api.Options
	held      []int64
}

func newLaneRig(t *testing.T) *laneRig {
	t.Helper()
	r := &laneRig{stateRig: newStateRig(t), clock: &heldClock{}, answerLog: &syncBuffer{}}
	r.listener = &laneHeldPublisher{outboxPublisher: r.publisher}
	r.runner.notices, r.runner.now = r.listener, r.clock.Now
	issue := stateIssue()
	moveTo := func(at phase.Phase) stateWrite {
		return func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			issue.Phase = at
			return records.PutIssue(ctx, tx, issue)
		}
	}
	r.commit(t, r.records, moveTo(phase.Admitted))
	r.drain(t)
	r.listener.held.Store(true)
	for _, at := range []phase.Phase{phase.Planning, phase.Implementing} {
		r.held = append(r.held, r.commit(t, r.records, moveTo(at))...)
	}
	r.drain(t)
	if rows := r.stateRows(t); len(rows) != 2 || rows[0].seq != 2 || rows[0].attempts != 1 || rows[1].seq != 3 {
		t.Fatalf("the state rows after the held drain = %+v, want sequence 2 refused once and sequence 3 behind it", rows)
	}
	st, opts := r.stateOptions(t, source{runtime: "tmux", admissionCap: 1, startedAt: time.Now()})
	w := &workflowRuntime{pool: r.pool, records: r.records, outbox: r.runner, consumers: &intake.Consumers{}, projectID: "legion",
		dispatchProject: "LEGION", stateRun: stateTestRun, log: slog.New(slog.NewJSONHandler(r.answerLog, nil))}
	w.serveState(&opts, st)
	r.opts = opts
	r.answer = w.snapshots
	t.Cleanup(r.answer.wait)
	return r
}

// messagesOf is every message of the answer to request the publisher took, in order, with the
// place each holds among all the publisher took.
func (r *laneRig) messagesOf(t *testing.T, request string) (messages []publishedSnapshot, places []int) {
	t.Helper()
	for place, published := range r.listener.publishes() {
		if !strings.HasPrefix(published.key, "legion-state-snapshot:"+request+":") {
			continue
		}
		var message publishedSnapshot
		if err := json.Unmarshal(published.payload.(json.RawMessage), &message); err != nil {
			t.Fatalf("decode the published message %s: %v", published.payload, err)
		}
		messages, places = append(messages, message), append(places, place)
	}
	return messages, places
}

// publishedAt is the place among all the publisher took of the state message the outbox published
// under key, -1 where it published none.
func (r *laneRig) publishedAt(key string) int {
	return slices.IndexFunc(r.listener.publishes(), func(published outboxPublish) bool { return published.key == key })
}

// observedAnswer is one answer of the state route's observed view: its status, its Retry-After
// header and its body.
type observedAnswer struct {
	status     int
	retryAfter string
	body       []byte
}

// observedRoute serves the daemon's API over the rig's options (opts), its observed view waiting
// up to bound for the rig's state lane (api.Options.ObservedLaneBound) and logging as JSON into
// log, and answers a GET of that view, which Dispatch's address read makes, as a function that may
// run on any goroutine. Each GET goes through the server's own client and gives up with the test.
func (r *laneRig) observedRoute(t *testing.T, bound time.Duration, log *syncBuffer) func() (observedAnswer, error) {
	t.Helper()
	opts := r.opts
	opts.ObservedLaneBound, opts.Log = bound, slog.New(slog.NewJSONHandler(log, nil))
	server := httptest.NewServer(api.NewServer("127.0.0.1", 0, opts).Handler)
	t.Cleanup(server.Close)
	client := server.Client()
	return func() (observedAnswer, error) {
		ctx, cancel := replyContext(t)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/legion/v1/state?view=observed", nil)
		if err != nil {
			return observedAnswer{}, err
		}
		response, err := client.Do(request)
		if err != nil {
			return observedAnswer{}, err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		return observedAnswer{status: response.StatusCode, retryAfter: response.Header.Get("Retry-After"), body: body}, err
	}
}

// observedSeqOf is the `daemon.stateSeq` an observed body names, and false for a body that names
// none, a refusal's among them.
func observedSeqOf(t *testing.T, body []byte) (int64, bool) {
	t.Helper()
	var observed struct {
		Daemon *struct {
			StateSeq *int64 `json:"stateSeq"`
		} `json:"daemon"`
	}
	if err := json.Unmarshal(body, &observed); err != nil {
		t.Fatalf("decode the observed view's answer %s: %v", body, err)
	}
	if observed.Daemon == nil || observed.Daemon.StateSeq == nil {
		return 0, false
	}
	return *observed.Daemon.StateSeq, true
}

// The answer publishes its body parts only once the state lane has published every state row at
// or below the body's sequence, `daemon.stateSeq`, so a body never reaches the stream ahead of the
// moves it covers. With the lane holding sequences 2 and 3, a request is answered part 0, and the
// answer logs that its body, at sequence 3, waits for the lane; once the lane publishes both rows
// the body parts follow them. Where the lane does not catch up within the answer's transfer bound,
// the answer is part 0 and one error naming the row the lane still holds, and no body part.
func TestTheSnapshotsBodyWaitsForTheStateLane(t *testing.T) {
	t.Parallel()
	t.Run("the lane catches up", func(t *testing.T) {
		t.Parallel()
		r := newLaneRig(t)
		request := intake.StateRequest{Project: "LEGION", ID: uuid.NewString(), RequestedAt: time.Now(), Left: subjectforms.LegionStateRequestMaxAge}
		r.answer.Answer(t.Context(), request)
		const waits = "legion state snapshot: the body waits for the state lane to publish its rows through the body's sequence"
		reading := testwait.Until(t, "the answer to wait for the state lane or to publish its body", func() (string, bool) {
			messages, _ := r.messagesOf(t, request.ID)
			if len(messages) > 1 {
				return fmt.Sprintf("the answer %+v", messages), true
			}
			return waits, len(loggedLines(t, r.answerLog.String(), waits)) > 0
		})
		if reading != waits {
			t.Fatalf("while the state lane held sequences 2 and 3 unpublished, %s went out: a body at sequence 3 ahead of the moves it covers", reading)
		}
		line := loggedLines(t, r.answerLog.String(), waits)[0]
		if line["level"] != "INFO" || line["project"] != "LEGION" || line["request"] != request.ID || line["seq"] != float64(3) || line["unpublished"] != float64(2) {
			t.Fatalf("the wait's line = %v, want INFO naming LEGION, request %s, sequence 3 and the unpublished row at 2", line, request.ID)
		}
		if messages, _ := r.messagesOf(t, request.ID); len(messages) != 1 || messages[0].Snapshot.Part == nil || *messages[0].Snapshot.Part != 0 {
			t.Fatalf("while the answer waits it has published %+v, want part 0 alone", messages)
		}

		r.listener.held.Store(false)
		r.clock.advance(time.Minute)
		r.drain(t)
		testwait.Until(t, "the answer's last body part", func() ([]publishedSnapshot, bool) {
			messages, _ := r.messagesOf(t, request.ID)
			return messages, len(messages) > 1 && messages[len(messages)-1].final()
		})
		r.answer.wait()
		messages, places := r.messagesOf(t, request.ID)
		if messages[len(messages)-1].Snapshot.Error != "" {
			t.Fatalf("the answer = %+v, want its body parts once the lane caught up", messages)
		}
		if _, _, seq := bodyOf(t, messages); seq != 3 {
			t.Fatalf("the body parts carry sequence %d, want 3", seq)
		}
		for i, id := range r.held {
			if at := r.publishedAt(record.OutboxKey(id)); at < 0 || at > places[1] {
				t.Fatalf("the state message of sequence %d went out at place %d and the first body part at %d: want the message first", i+2, at, places[1])
			}
		}
	})

	t.Run("the lane does not catch up within the bound", func(t *testing.T) {
		t.Parallel()
		r := newLaneRig(t)
		request := intake.StateRequest{Project: "LEGION", ID: uuid.NewString(), RequestedAt: time.Now(), Left: 2 * time.Second}
		r.answer.Answer(t.Context(), request)
		messages := testwait.Until(t, "the answer's last message", func() ([]publishedSnapshot, bool) {
			messages, _ := r.messagesOf(t, request.ID)
			return messages, len(messages) > 1 && messages[len(messages)-1].final()
		})
		r.answer.wait()
		if len(messages) != 2 || messages[0].Snapshot.Part == nil || *messages[0].Snapshot.Part != 0 ||
			!strings.Contains(messages[1].Snapshot.Error, "the state lane has not published state row 2, at or below sequence 3") {
			t.Fatalf("the answer = %+v, want part 0 and one error naming the unpublished row 2, with no body part", messages)
		}
		if rows := r.stateRows(t); len(rows) != 2 {
			t.Fatalf("the state rows after the answer = %+v, want sequences 2 and 3 still held", rows)
		}
	})
}

// Dispatch reads the project's address in place of a snapshot no daemon accepted, and that read
// records no body ahead of the daemon's state lane: the observed view waits for the lane to
// publish, or drop as refused, every state row at or below the body's `daemon.stateSeq` before it
// answers the body, as the snapshot answer's body waits. The daemon's outbox and its answer publish
// through one listener client, so a listener that refuses the state rows refuses part 0 too: the
// request is answered with nothing more, and Dispatch reads the address while the lane holds the
// rows the body covers.
//
// With the lane holding sequences 2 and 3 and the listener refusing every message, a request gets
// no part 0, and a GET of the observed view is no body at sequence 3: it is refused 503, with a
// Retry-After of the bound and a sentence naming row 2, once the bound has passed. Once the
// listener takes messages again and the lane publishes both rows, the same GET answers the body at
// sequence 3. A GET made while the lane still holds the rows, under a bound longer than the test,
// waits, logs that it waits, and answers the body once the lane publishes them.
func TestTheObservedViewWaitsForTheStateLane(t *testing.T) {
	t.Parallel()
	const waits = "api: the observed view waits for the state lane to publish its rows through the body's sequence"
	t.Run("the lane does not catch up within the bound", func(t *testing.T) {
		t.Parallel()
		r := newLaneRig(t)
		down := errors.New(`publish notice to notifications.legion.legion.state: listener returned 503 Service Unavailable: {"error":"envoy: the message bus did not answer: nats: timeout"}`)
		r.publisher.refuseWith(down)
		request := intake.StateRequest{Project: "LEGION", ID: uuid.NewString(), RequestedAt: time.Now(), Left: subjectforms.LegionStateRequestMaxAge}
		r.answer.Answer(t.Context(), request)
		r.answer.wait()
		const unanswered = "legion state snapshot: part 0 could not be published, so the request is answered with nothing more"
		if lines := loggedLines(t, r.answerLog.String(), unanswered); len(lines) != 1 {
			t.Fatalf("the answer logged %v, want the one line %q: the premise, a request Dispatch then reads the address for", lines, unanswered)
		}

		const bound = 2 * time.Second
		routeLog := &syncBuffer{}
		get := r.observedRoute(t, bound, routeLog)
		began := time.Now()
		refused, err := get()
		took := time.Since(began)
		if err != nil {
			t.Fatalf("GET the observed view: %v", err)
		}
		if seq, carried := observedSeqOf(t, refused.body); carried {
			t.Fatalf("while the state lane held sequences 2 and 3 unpublished, the observed view answered %d with a body at sequence %d: a body ahead of the moves it covers", refused.status, seq)
		}
		if refused.status != http.StatusServiceUnavailable || refused.retryAfter != "2" || !strings.Contains(string(refused.body), "state row 2") || took < bound {
			t.Fatalf("the observed view answered %d, Retry-After %q, %s, after %s; want 503, Retry-After 2 and a sentence naming state row 2, once the bound of %s passed",
				refused.status, refused.retryAfter, refused.body, took, bound)
		}
		if lines := loggedLines(t, routeLog.String(), waits); len(lines) != 1 || lines[0]["seq"] != float64(3) || lines[0]["unpublished"] != float64(2) {
			t.Fatalf("the route logged %v as it waited, want one line naming sequence 3 and the unpublished row 2", lines)
		}
		if rows := r.stateRows(t); len(rows) != 2 {
			t.Fatalf("the state rows after the refusal = %+v, want sequences 2 and 3 still held", rows)
		}

		r.publisher.refuseWith(nil)
		r.listener.held.Store(false)
		r.clock.advance(time.Minute)
		r.drain(t)
		answered, err := get()
		if err != nil {
			t.Fatalf("GET the observed view: %v", err)
		}
		if seq, carried := observedSeqOf(t, answered.body); answered.status != http.StatusOK || !carried || seq != 3 {
			t.Fatalf("once the lane published sequences 2 and 3 the observed view answered %d: %s; want the body at sequence 3", answered.status, answered.body)
		}
	})

	t.Run("the lane catches up within the bound", func(t *testing.T) {
		t.Parallel()
		r := newLaneRig(t)
		routeLog := &syncBuffer{}
		get := r.observedRoute(t, time.Hour, routeLog)
		type result struct {
			answer observedAnswer
			err    error
		}
		results := make(chan result, 1)
		go func() {
			answer, err := get()
			results <- result{answer, err}
		}()
		// The wait ends at the route's line or at its answer, whichever comes first, so a route that
		// answers without waiting fails here at once, not at the test binary's deadline.
		var early *result
		testwait.Until(t, "the observed view to wait for the state lane, or to answer", func() (struct{}, bool) {
			select {
			case got := <-results:
				early = &got
				return struct{}{}, true
			default:
			}
			return struct{}{}, len(loggedLines(t, routeLog.String(), waits)) > 0
		})
		if early == nil {
			select {
			case got := <-results:
				early = &got
			default:
			}
		}
		if early != nil {
			t.Fatalf("the observed view answered %d: %s while the state lane held sequences 2 and 3, want it to wait", early.answer.status, early.answer.body)
		}
		r.listener.held.Store(false)
		r.clock.advance(time.Minute)
		r.drain(t)
		answered := testwait.Receive(t, "the observed view's answer once the lane published", results)
		if answered.err != nil {
			t.Fatalf("GET the observed view: %v", answered.err)
		}
		if seq, carried := observedSeqOf(t, answered.answer.body); answered.answer.status != http.StatusOK || !carried || seq != 3 {
			t.Fatalf("the observed view answered %d: %s once the lane published, want the body at sequence 3", answered.answer.status, answered.answer.body)
		}
		for i, id := range r.held {
			if r.publishedAt(record.OutboxKey(id)) < 0 {
				t.Fatalf("the observed view answered before the state message of sequence %d went out", i+2)
			}
		}
	})
}
