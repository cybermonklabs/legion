package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// dispatchHistory is a fake Dispatch's event log: each event it holds is stored in the feed the
// read-back reads, and served by id from the global log the repair reads
// (ConsumerSpec.ReadDispatchLog).
type dispatchHistory struct {
	t    *testing.T
	feed *dispatchFeed

	mu     sync.Mutex
	events map[int64]json.RawMessage
	afters []int64
}

// nowStamp is the time now as Dispatch writes an event's created_at. A repair applies no event
// created more than dispatchReorderWindow before its consumer's chain began
// (record.IntakeEpoch.ChainStartedAt), so a test event is stamped when the test makes it, as
// Dispatch stamps one when it writes it, unless the test means it to be older.
func nowStamp() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func newDispatchHistory(t *testing.T) *dispatchHistory {
	t.Helper()
	return &dispatchHistory{t: t, feed: capturedFeed(t), events: map[int64]json.RawMessage{}}
}

// issueEvent is issue event id of key as Dispatch stores it, whose seq is id, created at at.
func (h *dispatchHistory) issueEvent(id int64, key string, at time.Time) json.RawMessage {
	h.t.Helper()
	h.feed.renumbered(h.t, capturedIssueUpdatedEnvelope(h.t), id)
	raw, found, err := h.feed.read(context.Background(), "CAPTURE-3", id)
	if err != nil || !found {
		h.t.Fatalf("read the made event %d: found=%t err=%v", id, found, err)
	}
	return editedJSON(h.t, raw, func(fields map[string]any) {
		fields["seq"] = id
		fields["issue_key"] = key
		fields["created_at"] = at.UTC().Format(time.RFC3339Nano)
		if payload, ok := fields["payload"].(map[string]any); ok {
			payload["key"] = key
		}
	})
}

// fixtureEvent is the event a captured fixture of testdata/dispatch holds (ask-answered.json,
// say), as Dispatch stores it, made event id of key, whose seq is id, created now.
func (h *dispatchHistory) fixtureEvent(fixture string, id int64, key string) json.RawMessage {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "dispatch", fixture))
	if err != nil {
		h.t.Fatal(err)
	}
	var envelope struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		h.t.Fatalf("decode the envelope of %s: %v", fixture, err)
	}
	return editedJSON(h.t, []byte(envelope.Payload), func(fields map[string]any) {
		fields["id"], fields["seq"], fields["issue_key"] = id, id, key
		fields["created_at"] = nowStamp()
		if payload, ok := fields["payload"].(map[string]any); ok {
			payload["issue_key"] = key
		}
	})
}

// put makes Dispatch hold raw as its event id: in the global log and, for an issue key, as that
// issue's event the read-back reads ("" for an event no issue's read-back reads). It answers the
// envelope the stream carries it in.
func (h *dispatchHistory) put(id int64, key string, raw json.RawMessage) []byte {
	h.t.Helper()
	if key != "" {
		h.feed.store(key, id, raw)
	}
	h.mu.Lock()
	h.events[id] = raw
	h.mu.Unlock()
	return envelopeJSON(h.t, fmt.Sprintf("dispatch-%d", id), "dispatch", string(raw))
}

// make writes issue event id of key, created now, and answers its envelope.
func (h *dispatchHistory) make(id int64, key string) []byte {
	h.t.Helper()
	return h.put(id, key, h.issueEvent(id, key, time.Now()))
}

// publish makes event id of key and publishes it on key's subject.
func (h *dispatchHistory) publish(js jetstream.JetStream, id int64, key string) *jetstream.PubAck {
	h.t.Helper()
	return publish(h.t, js, issueSubject(key), h.make(id, key))
}

func issueSubject(key string) string {
	return "notifications.dispatch.issue." + key + ".issue.updated"
}

// log is the global log: the events after after, in id order, at most limit. It refuses the reads
// Dispatch's client refuses (dispatch.HTTPClient.EventLogPage), more than a page among them.
func (h *dispatchHistory) log(_ context.Context, after int64, limit int) ([]json.RawMessage, error) {
	if after < 0 || limit < 1 || limit > repairPage {
		return nil, fmt.Errorf("read Dispatch event log: after %d and limit %d are invalid", after, limit)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.afters = append(h.afters, after)
	ids := make([]int64, 0, len(h.events))
	for id := range h.events {
		if id > after {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	page := []json.RawMessage{}
	for _, id := range ids {
		if len(page) == limit {
			break
		}
		page = append(page, h.events[id])
	}
	return page, nil
}

// reads is the after of every log read made so far.
func (h *dispatchHistory) reads() []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.afters)
}

// logGate is a fake Dispatch's global log (dispatchHistory.log) whose reads, numbered from 1, a
// test decides: fail answers each read's error, nil for one that answers, and the read numbered
// hold waits until the test opens the gate (open), closing entered as it starts to wait.
type logGate struct {
	h       *dispatchHistory
	fail    func(read int) error
	hold    int
	entered chan struct{}
	release chan struct{}
	opened  sync.Once

	mu    sync.Mutex
	asked []time.Time
	// full is when each read of a whole page (repairPage) was asked: each try of a repair begins
	// with one, and the smaller reads that narrow a failed page follow it at once.
	full []time.Time
}

// gate is h's global log through a logGate.
func (h *dispatchHistory) gate(fail func(read int) error, hold int) *logGate {
	return &logGate{h: h, fail: fail, hold: hold, entered: make(chan struct{}), release: make(chan struct{})}
}

// held holds h's global log at its first read.
func (h *dispatchHistory) held() *logGate {
	return h.gate(nil, 1)
}

func (g *logGate) read(ctx context.Context, after int64, limit int) ([]json.RawMessage, error) {
	g.mu.Lock()
	g.asked = append(g.asked, time.Now())
	if limit == repairPage {
		g.full = append(g.full, g.asked[len(g.asked)-1])
	}
	n := len(g.asked)
	g.mu.Unlock()
	if g.fail != nil {
		if err := g.fail(n); err != nil {
			return nil, err
		}
	}
	if n == g.hold {
		close(g.entered)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-g.release:
		}
	}
	return g.h.log(ctx, after, limit)
}

// open lets the held read, and every later one, answer.
func (g *logGate) open() {
	g.opened.Do(func() { close(g.release) })
}

// waitHeld waits until the held read is made.
func (g *logGate) waitHeld(t *testing.T) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(testwait.Bounded(t, time.Minute, time.Second)):
		t.Fatalf("the repair did not make read %d of the global log", g.hold)
	}
}

// times is when each read was asked.
func (g *logGate) times() []time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.asked)
}

// tries is when each read of a whole page was asked (full).
func (g *logGate) tries() []time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.full)
}

// seqWrites records each applied Dispatch issue as its seq, each foreign issue as foreign-<seq>,
// and each project update as project-<seq>.
func seqWrites() Handler {
	return failingSeqWrites(nil)
}

// failingSeqWrites is seqWrites whose apply of Dispatch issue seq answers fail(seq) when that is
// not nil.
func failingSeqWrites(fail func(seq int64) error) Handler {
	return handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		var mark string
		switch fact := fact.(type) {
		case DispatchIssue:
			if fail != nil {
				if err := fail(fact.Seq); err != nil {
					return Result{}, err
				}
			}
			mark = strconv.FormatInt(fact.Seq, 10)
		case ForeignIssue:
			mark = fmt.Sprintf("foreign-%d", fact.Seq)
		case ProjectUpdated:
			mark = fmt.Sprintf("project-%d", fact.Seq)
		default:
			return Result{}, nil
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, mark)
		return Result{}, err
	})
}

// mirroredSeqWrites is seqWrites that, for each Dispatch issue it applies, also raises the issue's
// applied sequence in the fact's own transaction, the write blockers.Mirror makes in the daemon
// (record.Store.PutDispatchIssue of an applied reading), and records every other fact as its type
// (intake.DispatchAskClosed, say).
func mirroredSeqWrites() Handler {
	writes := seqWrites()
	return handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		switch fact := fact.(type) {
		case DispatchIssue:
			project, _, _ := strings.Cut(fact.Key, "-")
			if err := record.NewStore().PutDispatchIssue(ctx, tx, record.DispatchReading{Key: fact.Key, Project: project, Seq: fact.Seq,
				Status: record.Carry(fact.Status), Applied: true}); err != nil {
				return Result{}, err
			}
		case ForeignIssue, ProjectUpdated:
		default:
			_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, fmt.Sprintf("%T", fact))
			return Result{}, err
		}
		return writes.Apply(ctx, tx, fact)
	})
}

// sortedWrites is writeHandlers in numeric order.
func sortedWrites(t *testing.T, pool interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select handler from intake_test_writes`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(got, func(a, b string) int {
		x, errA := strconv.Atoi(a)
		y, errB := strconv.Atoi(b)
		if errA != nil || errB != nil {
			return strings.Compare(a, b)
		}
		return x - y
	})
	return got
}

func numbers(from, to int) []string {
	var out []string
	for n := from; n <= to; n++ {
		out = append(out, strconv.Itoa(n))
	}
	return out
}

// openGaps counts consumer's unresolved coverage gaps.
func openGaps(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, consumer string) int {
	t.Helper()
	var open int
	if err := pool.QueryRow(context.Background(), `select count(*) from intake_epochs
		where consumer = $1 and gap_reason is not null and gap_resolved_at is null`, consumer).Scan(&open); err != nil {
		t.Fatal(err)
	}
	return open
}

// latestGap is the note of consumer's latest gap and whether it closed as given up.
func latestGap(t *testing.T, pool *pgxpool.Pool, consumer string) (note string, givenUp bool) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select coalesce(gap_note, ''), gap_given_up from intake_epochs
		where consumer = $1 and gap_reason is not null order by epoch desc limit 1`, consumer).Scan(&note, &givenUp); err != nil {
		t.Fatal(err)
	}
	return note, givenUp
}

// lossRig is a project whose durable consumers lose a range: a migrated pool with the test writes
// table, a JetStream stream, a fake Dispatch (h) and a consumer spec reading from it with a short
// checkpoint period and nak delay. name is the Dispatch durable's.
type lossRig struct {
	pool   *pgxpool.Pool
	js     jetstream.JetStream
	stream jetstream.Stream
	h      *dispatchHistory
	logs   *lockedBuffer
	spec   ConsumerSpec
	name   string
}

func newLossRig(t *testing.T) *lossRig {
	t.Helper()
	return newLossRigOn(t, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
}

// newLossRigOn is a lossRig whose stream is made with config.
func newLossRigOn(t *testing.T, config jetstream.StreamConfig) *lossRig {
	t.Helper()
	pool := migratedPool(t)
	createWrites(t, pool)
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, config)
	h := newDispatchHistory(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.ReadDispatchEvent, spec.ReadDispatchLog = h.feed.read, h.log
	spec.CheckpointEvery, spec.NakDelay = 100*time.Millisecond, 100*time.Millisecond
	spec.AckWait = testwait.Remaining(t)
	return &lossRig{pool: pool, js: js, stream: stream, h: h, logs: logs, spec: spec, name: dispatchConsumerName(spec.Project)}
}

// open opens the project's consumers with the rig's spec as it is now.
func (r *lossRig) open(t *testing.T) *Consumers {
	t.Helper()
	consumers, err := OpenConsumers(t.Context(), r.js, testpg.ForProject(r.pool), r.spec)
	if err != nil {
		t.Fatal(err)
	}
	return consumers
}

// checkpoint runs consumers with handler while publish publishes, until consumer has applied
// every message and checkpointed the last, at stream sequence through, then stops them.
func (r *lossRig) checkpoint(t *testing.T, consumer string, handler Handler, publish func() (through uint64)) {
	t.Helper()
	stop := startConsume(t, r.js, r.spec, r.pool, handler)
	through := publish()
	waitDelivered(t, r.stream, consumer)
	testwait.Eventually(t, fmt.Sprintf("%s checkpointed at stream sequence %d", consumer, through), func() bool {
		return storedStreamSeq(t, r.pool, consumer) == int64(through)
	})
	stop()
}

// lose deletes consumer's durable, runs publish, which publishes what the stream receives while
// the durable is gone and answers the stream sequence of the first message the stream keeps, and
// purges every message before that one.
func (r *lossRig) lose(t *testing.T, consumer string, publish func() (keep uint64)) {
	t.Helper()
	if err := r.stream.DeleteConsumer(t.Context(), consumer); err != nil {
		t.Fatalf("delete the durable %s: %v", consumer, err)
	}
	if err := r.stream.Purge(t.Context(), jetstream.WithPurgeSequence(publish())); err != nil {
		t.Fatalf("purge the lost messages: %v", err)
	}
}

// publishEvents publishes events from to through of key on key's subject, and answers the last's
// acknowledgement.
func (r *lossRig) publishEvents(t *testing.T, key string, from, through int64) *jetstream.PubAck {
	t.Helper()
	var last *jetstream.PubAck
	for id := from; id <= through; id++ {
		last = r.h.publish(r.js, id, key)
	}
	return last
}
