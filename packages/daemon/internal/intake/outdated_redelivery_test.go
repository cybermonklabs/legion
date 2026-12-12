package intake_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The rows below run the daemon's Dispatch consumer on a stream of its own, with the handlers the
// daemon runs in its order (the copy of Dispatch's issues, the workflow, admission) and one more
// last that keeps every fact it is handed, reading each event back from a feed as Dispatch serves
// it. An event a row holds behind another fails its read-back until that other event is applied,
// so the consumer naks it and JetStream delivers it again once the other has applied: the order
// dispatch://INFRA-9098 names, an older event of an issue redelivered after a newer one applied.

const (
	outdatedProject = "ACME"
	outdatedIssue   = "ACME-31"
	outdatedSession = "00000000-0000-7000-8000-000000000031"
)

// errOutdatedHeld is the read-back's failure while an event waits for the one it is held behind.
var errOutdatedHeld = errors.New("the test holds this event's read back until the event it is held behind applies")

// outdatedEvent is one event of outdatedIssue that a row stores in the feed and publishes, in the
// row's order: its Dispatch id, its sequence in the issue's log, its type and its payload, and the
// id of the event whose apply its read-back waits for (heldBehind, 0 for none).
type outdatedEvent struct {
	id, seq    int64
	typ        string
	payload    map[string]any
	heldBehind int64
}

// mark is the processed_events id the event is applied under, and the envelope's event_id.
func (e outdatedEvent) mark() string { return intake.DispatchEventID(e.id) }

// issueEvent is an issue.created or issue.updated of outdatedIssue showing it at status, with the
// legion label, on acme/widgets. It carries no claim, as an event of an older Dispatch does, so it
// leaves the claims mirror as it stands.
func issueEvent(id, seq int64, typ, status string) outdatedEvent {
	return outdatedEvent{id: id, seq: seq, typ: typ, payload: map[string]any{
		"key": outdatedIssue, "status": status, "title": "widgets at " + status, "parent": nil, "rank": "M",
		"labels": []string{"legion"}, "resolved_repo": drainRepo, "blocked_by": []string{},
	}}
}

// claimEvent is an issue.claimed of outdatedIssue by outdatedSession, as Dispatch writes it.
func claimEvent(id, seq int64) outdatedEvent {
	return outdatedEvent{id: id, seq: seq, typ: "issue.claimed", payload: map[string]any{
		"key": outdatedIssue, "repo": nil, "reason": "claimed", "status": "backlog", "resolved_repo": drainRepo,
		"claim": map[string]any{"at": "2026-12-12T09:00:00Z", "actor": map[string]string{"kind": "session", "id": outdatedSession}},
	}}
}

// answerEvent is an ask.answered of a question on outdatedIssue, as Dispatch writes it.
func answerEvent(id, seq int64) outdatedEvent {
	return outdatedEvent{id: id, seq: seq, typ: "ask.answered", payload: map[string]any{
		"id": "11f7e832-4443-4644-8dbd-f25e6599cc31", "issue_key": outdatedIssue, "kind": "question", "state": "answered",
		"question": "Which region goes first?", "options": []string{}, "multiple": false, "urgency": "med", "revision": 2,
		"opened_event_id": 1, "artifact_id": nil, "block_id": nil, "anchor": nil, "asked_of": nil, "asked_of_at": nil,
		"asked_of_by": nil, "edited_at": nil, "created_at": "2026-12-12T08:59:00Z", "referenced_by_count": 0,
		"thread_logins": []string{"smoke"}, "author": map[string]string{"kind": "session", "id": outdatedSession},
		"answer": map[string]any{"at": "2026-12-12T09:00:00Z", "id": "b2", "selected": []string{}, "text": "East first.", "user": "smoke"},
	}}
}

// outdatedRig is one row's consumer and what it read and handed.
type outdatedRig struct {
	t    *testing.T
	pool *pgxpool.Pool
	logs *testlog.Buffer

	mu     sync.Mutex
	handed []intake.Fact
	held   map[int64]int // failed read-backs of each held event
}

// Apply keeps fact: the rig's last handler.
func (r *outdatedRig) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handed = append(r.handed, fact)
	return intake.Result{}, nil
}

// runOutdated stores every event of batches in the feed, starts the consumer, and publishes each
// batch in order, waiting before the next until every event published so far is applied and
// acknowledged.
func runOutdated(t *testing.T, batches ...[]outdatedEvent) *outdatedRig {
	t.Helper()
	pool := testpg.ClonePool(t, "legion_intake_outdated_test")
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	r := &outdatedRig{t: t, pool: pool, logs: &testlog.Buffer{}, held: map[int64]int{}}
	log := slog.New(slog.NewJSONHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	feed := &dispatchtest.Feed{}
	heldBehind := map[int64]string{}
	for _, batch := range batches {
		for _, event := range batch {
			feed.Store(outdatedIssue, event.id, drainJSON(map[string]any{
				"id": event.id, "issue_key": outdatedIssue, "artifact_id": nil, "project": outdatedProject, "seq": event.seq, "type": event.typ,
				"actor": map[string]string{"kind": "user", "id": "someone"}, "notify": true, "created_at": "2026-12-12T09:00:00Z",
				"payload": event.payload,
			}))
			if event.heldBehind != 0 {
				heldBehind[event.id] = intake.DispatchEventID(event.heldBehind)
			}
		}
	}
	read := func(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
		if behind, ok := heldBehind[id]; ok {
			applied, err := intake.Applied(ctx, pool, "dispatch", []string{behind})
			if err != nil {
				return nil, false, err
			}
			if !applied[behind] {
				r.mu.Lock()
				r.held[id]++
				r.mu.Unlock()
				return nil, false, errOutdatedHeld
			}
		}
		return feed.Read(ctx, key, id)
	}
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: outdatedProject, Repositories: drainRepositories{}, Steps: config.DesignGateRootIssues.Steps()}, log)
	admission := admit.New(records, engine, 10, outdatedProject, log)
	consumers, err := intake.OpenConsumers(t.Context(), js, store.NewPool(pool), intake.ConsumerSpec{
		Project: outdatedProject, Repositories: []ghrepo.Repository{ghrepo.MustParse(drainRepo)},
		AckWait: testwait.Remaining(t), NakDelay: time.Second, Logger: log, ReadDispatchEvent: read,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the outdated rows' consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	run, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, blockers.NewMirror(records, outdatedProject), engine, admission, r) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})

	consumer, err := stream.Consumer(requestContext(t), "legion-go-"+outdatedProject+"-dispatch")
	if err != nil {
		t.Fatalf("read the Dispatch consumer: %v", err)
	}
	for _, batch := range batches {
		var last uint64
		for _, event := range batch {
			subject := "notifications.dispatch.issue." + outdatedProject + "." + outdatedIssue + "." + event.typ
			raw, _, err := feed.Read(context.Background(), outdatedIssue, event.id)
			if err != nil {
				t.Fatal(err)
			}
			sent, err := js.Publish(requestContext(t), subject, drainJSON(map[string]any{
				"event_id": event.mark(), "source": "dispatch", "source_event_id": fmt.Sprint(event.id), "topic": subject,
				"dedupe_key": event.mark(), "issued_at": int64(1_796_115_600_000), "payload_summary": outdatedIssue + " " + event.typ,
				"payload": string(raw), "trace_id": event.mark(),
			}))
			if err != nil {
				t.Fatalf("publish %s: %v", subject, err)
			}
			last = sent.Sequence
		}
		var info *jetstream.ConsumerInfo
		if !testwait.Holds(testwait.Remaining(t), 50*time.Millisecond, func() bool {
			info, err = consumer.Info(requestContext(t))
			return err == nil && info.AckFloor.Stream >= last && info.NumAckPending == 0
		}) {
			t.Fatalf("the Dispatch consumer did not acknowledge every event through stream sequence %d (%+v, %v); it logged:\n%s", last, info, err, r.logs.String())
		}
		for _, event := range batch {
			if event.heldBehind != 0 && r.failedReads(event.id) == 0 {
				t.Fatalf("event %d was never held behind event %d: the row did not deliver it again after the other applied", event.id, event.heldBehind)
			}
		}
	}
	return r
}

// failedReads is how many read-backs of the held event id failed.
func (r *outdatedRig) failedReads(id int64) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.held[id]
}

// handedAt is each fact of outdatedIssue the last handler was handed, as its type and the sequence
// it carries.
func (r *outdatedRig) handedAt() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var got []string
	for _, fact := range r.handed {
		switch fact := fact.(type) {
		case intake.DispatchIssue:
			if fact.Key == outdatedIssue {
				got = append(got, fmt.Sprintf("issue@%d", fact.Seq))
			}
		case intake.DispatchClaim:
			got = append(got, fmt.Sprintf("claim@%d", fact.Seq))
		case intake.DispatchAskClosed:
			got = append(got, fmt.Sprintf("answer@%d", fact.Mark.Seq))
		}
	}
	return got
}

// outdatedLines is each line OutdatedIssueFactLine the consumer wrote, as its event id, sequence
// and applied sequence.
func (r *outdatedRig) outdatedLines() []string {
	var got []string
	scanner := bufio.NewScanner(strings.NewReader(r.logs.String()))
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		var line map[string]any
		if json.Unmarshal(scanner.Bytes(), &line) != nil || line["msg"] != intake.OutdatedIssueFactLine {
			continue
		}
		got = append(got, fmt.Sprintf("%v seq %v applied %v", line["event_id"], line["seq"], line["applied"]))
	}
	return got
}

// recordOf is the record of outdatedIssue, nil for none.
func (r *outdatedRig) recordOf() *record.Issue {
	var issue *record.Issue
	if err := pgx.BeginFunc(context.Background(), r.pool, func(tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(context.Background(), tx, outdatedIssue)
		return err
	}); err != nil {
		r.t.Fatalf("read the record of %s: %v", outdatedIssue, err)
	}
	return issue
}

// copied is the copy's row of outdatedIssue: its status and applied sequence, and the claim the
// claims mirror holds.
func (r *outdatedRig) copied() string {
	var status, claim string
	var applied int64
	if err := r.pool.QueryRow(context.Background(), `select status, applied_seq from dispatch_issues where key = $1`, outdatedIssue).Scan(&status, &applied); err != nil {
		r.t.Fatalf("read the copy's row of %s: %v", outdatedIssue, err)
	}
	if err := r.pool.QueryRow(context.Background(), `select coalesce((select claimed_by from dispatch_claims where key = $1), '')`, outdatedIssue).Scan(&claim); err != nil {
		r.t.Fatalf("read the claim of %s: %v", outdatedIssue, err)
	}
	return fmt.Sprintf("%s applied %d claim %q", status, applied, claim)
}

// An issue the daemon records nothing of is handed to Legion in todo at sequence 1, and a person
// parks it in backlog at 2. The event at 1 fails its read-back and is naked, the event at 2
// applies, recording nothing (an unrecorded backlog root), and JetStream then delivers the event
// at 1 again. That event applies nothing: the issue stays unrecorded, as the event at 2 left it,
// the copy holds it in backlog at applied sequence 2, no handler is handed the event at 1, and the
// consumer counts it with one OutdatedIssueFactLine. Before the fix, admission recorded the issue
// as a new todo root at sequence 1 from the redelivered event, over the person's park.
// dispatch://INFRA-9098 R1, the first check.
func TestAnOlderEventOfAnUnrecordedIssueRedeliveredAfterANewerOneAppliedAppliesNothing(t *testing.T) {
	t.Parallel()
	handed := issueEvent(11, 1, "issue.created", "todo")
	handed.heldBehind = 12
	r := runOutdated(t, []outdatedEvent{handed, issueEvent(12, 2, "issue.updated", "backlog")})

	if got := r.recordOf(); got != nil {
		t.Errorf("%s is recorded at sequence %d in %s (phase %s), want it unrecorded as the event at 2 left it: the redelivered event at 1 reached admission",
			outdatedIssue, got.LastDispatchSeq, got.DispatchStatus, got.Phase)
	}
	if got, want := r.copied(), `backlog applied 2 claim ""`; got != want {
		t.Errorf("the copy of %s = %s, want %s", outdatedIssue, got, want)
	}
	if got, want := r.handedAt(), []string{"issue@2"}; !equalStrings(got, want) {
		t.Errorf("the handlers were handed %v, want %v: the event at 1 is outdated and applies nothing", got, want)
	}
	if got, want := r.outdatedLines(), []string{"dispatch-11 seq 1 applied 2"}; !equalStrings(got, want) {
		t.Errorf("the consumer counted %v as outdated, want %v; it logged:\n%s", got, want, r.logs.String())
	}
}

// An event of an unrecorded issue past the newest one the daemon applied still applies: in order,
// a todo at 2 after a backlog at 1 records the issue at 2, and once an older event was counted
// outdated (the row above), the next event, a todo at 3 published after it, records it at 3.
// dispatch://INFRA-9098 R1, the second check.
func TestANewerEventOfAnUnrecordedIssueStillApplies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		batches  func() [][]outdatedEvent
		seq      int64
		handed   []string
		outdated []string
	}{
		{name: "the next event, in order", seq: 2, handed: []string{"issue@1", "issue@2"},
			batches: func() [][]outdatedEvent {
				return [][]outdatedEvent{{issueEvent(21, 1, "issue.created", "backlog"), issueEvent(22, 2, "issue.updated", "todo")}}
			}},
		{name: "an event past one counted outdated", seq: 3, handed: []string{"issue@2", "issue@3"}, outdated: []string{"dispatch-31 seq 1 applied 2"},
			batches: func() [][]outdatedEvent {
				held := issueEvent(31, 1, "issue.created", "todo")
				held.heldBehind = 32
				return [][]outdatedEvent{{held, issueEvent(32, 2, "issue.updated", "backlog")}, {issueEvent(33, 3, "issue.updated", "todo")}}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := runOutdated(t, row.batches()...)
			if got := r.recordOf(); got == nil || got.LastDispatchSeq != row.seq || got.DispatchStatus != "todo" {
				t.Errorf("the record of %s = %+v, want it recorded in todo at sequence %d", outdatedIssue, got, row.seq)
			}
			if got := r.handedAt(); !equalStrings(got, row.handed) {
				t.Errorf("the handlers were handed %v, want %v", got, row.handed)
			}
			if got := r.outdatedLines(); !equalStrings(got, row.outdated) {
				t.Errorf("the consumer counted %v as outdated, want %v", got, row.outdated)
			}
		})
	}
}

// Only issue events count on either side of the rule: an answer or a claim of the issue stands in
// the same log of the issue, and its sequence below an issue event the daemon applied does not make
// it outdated, since such a fact never raised the applied sequence and is no issue event. Each row
// applies an issue.updated at 3 first and then, delivered again after it, the older fact at 2: the
// handlers are handed it, the consumer counts nothing outdated, and the claim reaches the claims
// mirror (the event at 3, of a Dispatch that wrote no claim in it, left the claim unread). A rule
// that held every older fact of the issue back would fail each row.
func TestAnOlderFactOfAnUnrecordedIssueThatIsNoIssueEventStillApplies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		older  outdatedEvent
		handed []string
		copied string
	}{
		{name: "an answer", older: answerEvent(42, 2), handed: []string{"issue@3", "answer@2"}, copied: `backlog applied 3 claim ""`},
		{name: "a claim", older: claimEvent(52, 2), handed: []string{"issue@3", "claim@2"},
			copied: fmt.Sprintf(`backlog applied 3 claim "session:%s"`, outdatedSession)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			older := row.older
			older.heldBehind = older.id - 1
			r := runOutdated(t, []outdatedEvent{older, issueEvent(older.id-1, 3, "issue.updated", "backlog")})
			if got := r.handedAt(); !equalStrings(got, row.handed) {
				t.Errorf("the handlers were handed %v, want %v: the older %s is no issue event and applies", got, row.handed, row.name)
			}
			if got := r.outdatedLines(); len(got) != 0 {
				t.Errorf("the consumer counted %v as outdated, want nothing: only an issue event is", got)
			}
			if got := r.copied(); got != row.copied {
				t.Errorf("the copy of %s = %s, want %s", outdatedIssue, got, row.copied)
			}
		})
	}
}

// equalStrings is whether a and b hold the same strings in the same order, nil and empty alike.
func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
