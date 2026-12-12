package daemon

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A GitHub fact of tree A, held inside its transaction after its handlers ran, holding the
// barrier and A's key, lets a Dispatch fact of tree B commit, its processed_events mark visible,
// before A is released; A then commits. While A is held, pg_locks shows A's transaction holding
// the barrier in shared mode and no legion.apply_fact. The negative control is `fact_scope:
// serial`, under which B waits for A, and the test fails on B's mark.
func TestFactsOfTwoTreesFromTwoConsumersCommitAtTheSameTime(t *testing.T) {
	// Not parallel: a daemon's boot sets the process's one fact scope (treelock.UseSerial).
	r := newTreesRig(t, 2, phase.Implementing)
	a, b := r.roots[0], r.roots[1]
	hold := newTreesFactHold(checksOf(a))
	r.boot(func(o *overrides) { o.afterFactHandlers = afterFactHolds(t, hold) })

	checks := r.publishChecks(a, 1)
	hold.await(t, "the settlement of "+a.key)
	issue := r.publishIssue(b, "in_progress")
	r.awaitWhile("B's Dispatch fact "+issue+" did not commit while A's settlement was held",
		func() bool { return r.applied("dispatch", issue) }, func() string { return "fallbacks " + strings.Join(r.fallbacks(), ", ") })
	if r.applied("github", checks) {
		t.Fatalf("A's settlement %s committed while it was held", checks)
	}
	pid := r.heldPID(a.key)
	if barrier, applyFact := r.lockModes(pid); !slices.Equal(barrier, []string{"ShareLock granted"}) || applyFact {
		t.Fatalf("A's transaction holds barrier %v and legion.apply_fact %v; want the barrier shared and no legion.apply_fact", barrier, applyFact)
	}
	if waiters := r.barrierWaiters(); len(waiters) != 0 {
		t.Fatalf("backends wait on the barrier while A is held: %v", waiters)
	}
	hold.let()
	r.awaitApplied("github", checks)
	if fallbacks := r.fallbacks(); len(fallbacks) != 0 {
		t.Fatalf("facts ran again exclusive: %v", fallbacks)
	}
}

// rendezvous holds each fact it accepts inside its transaction until every fact it waits for has
// arrived, or until its bound runs out; met says whether they all were inside at once, so a fact
// that arrives after another gave up waiting does not count as a meeting.
type rendezvous struct {
	mu       sync.Mutex
	waiting  int
	arrived  map[string]bool
	all      chan struct{}
	met      bool
	gaveUp   bool
	waitTime time.Duration
}

func newRendezvous(n int) *rendezvous {
	return &rendezvous{waiting: n, arrived: map[string]bool{}, all: make(chan struct{}), waitTime: treesWait}
}

// meet holds the fact named name until every fact has arrived, or waitTime passes.
func (r *rendezvous) meet(name string) {
	r.mu.Lock()
	if !r.arrived[name] {
		r.arrived[name] = true
		if len(r.arrived) == r.waiting {
			r.met = !r.gaveUp
			close(r.all)
		}
	}
	r.mu.Unlock()
	select {
	case <-r.all:
	case <-time.After(r.waitTime):
		r.mu.Lock()
		r.gaveUp = true
		r.mu.Unlock()
	}
}

func (r *rendezvous) wereTogether() (bool, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.met, slices.Sorted(maps.Keys(r.arrived))
}

// Two shared facts of unrelated trees, one GitHub fact of tree A and one Dispatch fact of tree B,
// each on its own consumer, run admission's Apply at once under the barrier: the afterFactHandlers
// seam holds each inside its transaction, past Apply, until both have arrived, and then both
// commit. Under -race the race detector reports none. The negative control is an ordinary fact
// taking the barrier exclusive: the second fact never arrives while the first is held, the first
// gives up waiting, and the test fails on the meeting. A field of Admission that Apply writes for
// each fact is no control here: between two facts' Apply calls each fact passes sync objects the
// other also takes (the pool's tracer, the logger, the fact gate), so the race detector orders the
// two writes; the race control of admission's shared state is
// admit.TestUnclassifiedLoggedIsGuardedForTwoFactsAtOnce.
func TestTwoFactsInAdmissionCodeAtOnceShareNoState(t *testing.T) {
	// Not parallel: a daemon's boot sets the process's one fact scope (treelock.UseSerial).
	r := newTreesRig(t, 2, phase.Implementing)
	a, b := r.roots[0], r.roots[1]
	meeting := newRendezvous(2)
	meeting.waitTime = treesWait / 3
	r.boot(func(o *overrides) {
		o.afterFactHandlers = func(_ context.Context, fact intake.Fact) {
			switch {
			case checksOf(a)(fact):
				meeting.meet("github " + a.key)
			case issueFactOf(b)(fact):
				meeting.meet("dispatch " + b.key)
			}
		}
	})
	checks := r.publishChecks(a, 1)
	issue := r.publishIssue(b, "in_progress")
	r.awaitApplied("github", checks)
	r.awaitApplied("dispatch", issue)
	if together, arrived := meeting.wereTogether(); !together {
		t.Fatalf("the two facts were never inside their transactions at once: %v arrived before the bound; fallbacks %v", arrived, r.fallbacks())
	}
}

// counts is the owed count the timer was told and the count paid.
func (o *owedPassTimer) counts() (owed, paid uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.owed, o.paid
}

// A shared fact records what it owes the owed pass within the release of its gate
// (intake.OnCommitBeforeNextFact), so the owe is there before any later exclusive holder enters.
// A Dispatch fact of tree A, which owes a pass, is held inside its transaction while an owed pass,
// applied with the daemon's handlers, asks for the gate exclusive and waits for it. Once A
// commits, the pass enters, and the count its report pays includes A's owe: what the timer was
// told paid is the owed count after A. The owed pass's own timer rests an hour, so no other pass
// runs. The negative control registers the owe as a hook after the commit (pg.OnCommit) and holds
// it until the pass has begun: the pass then pays a count without A's owe, and the test fails on
// what it paid.
func TestAnOweIsRecordedBeforeTheNextExclusivePass(t *testing.T) {
	// Not parallel: a daemon's boot sets the process's one fact scope (treelock.UseSerial).
	r := newTreesRig(t, 1, phase.Implementing)
	a := r.roots[0]
	held := newTreesFactHold(issueFactOf(a))
	var timer *owedPassTimer
	var sup *supervisor
	var apply func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error)
	r.boot(func(o *overrides) {
		o.owedRest = time.Hour
		o.owedPasses = func(owed *owedPassTimer) { timer = owed }
		o.supervising = func(s *supervisor, applying func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error)) {
			sup, apply = s, applying
		}
		o.afterFactHandlers = afterFactHolds(t, held)
	})
	issue := r.publishIssue(a, "in_progress")
	held.await(t, "the Dispatch fact of "+a.key)
	owedBefore, _ := timer.counts()
	passed := make(chan error, 1)
	go func() {
		_, err := apply(context.Background(), owedPassSource, "owed-behind-"+a.key, intake.OwedPass{Since: time.Now()})
		passed <- err
	}()
	r.awaitWhile("the owed pass never waited for the fact gate", func() bool { return sup.store.Pool().FactGateWaiting() > 0 },
		func() string { return "" })
	held.let()
	if err := testwait.Receive(t, "the owed pass to return", passed); err != nil {
		t.Fatalf("the owed pass: %v", err)
	}
	r.awaitApplied("dispatch", issue)
	// The owe is recorded before the gate's release in the code under test, so it is there now;
	// the wait only lets a later owe arrive, so that what the pass paid is judged against it.
	testwait.Eventually(t, "A's fact to owe a pass", func() bool {
		owed, _ := timer.counts()
		return owed > owedBefore
	})
	owed, paid := timer.counts()
	if paid < owed {
		t.Fatalf("the owed pass paid %d of the owed count %d: it began before A's owe was recorded", paid, owed)
	}
}

// recordDump is the part of a rig's record the facts it applied decide, with nothing that names a
// moment, a row id or the rig's own project key (written P): every issue's tree, phase, status,
// generation, Dispatch sequence and rank, every pull request's state, mergeability, whether its
// checked head is its head, and its failing checks, the mark of every fact the rig published or
// Dispatch and GitHub sent, and the outbox rows by issue and kind. The marks of the daemon's own
// timer facts are left out: an owed pass's and a rank read's ids name the boot and the moment, and
// how many owed passes the timer folds a run's facts into depends on timing in either mode.
func (r *treesRig) recordDump() string {
	r.t.Helper()
	var dump strings.Builder
	for _, query := range []string{
		`select key || ' ' || tree || ' ' || phase || ' ' || status || ' ' || generation || ' ' || last_dispatch_seq || ' ' || rank from issues order by key`,
		`select issue || ' #' || number || ' ' || state || ' ' || mergeability || ' checked-head=' || (head_sha = coalesce(checked_head, ''))::text ||
			' ' || failing::text from pull_requests order by issue, number`,
		`select source || ' ' || event_id from processed_events where source not in ('owed-pass', 'delivery-rank') order by source, event_id`,
		`select issue || ' ' || kind || ' ' || count(*) from outbox group by issue, kind order by issue, kind`,
	} {
		rows, err := r.pool.Query(context.Background(), query)
		if err != nil {
			r.t.Fatalf("dump the record (%s): %v", query, err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				r.t.Fatal(err)
			}
			dump.WriteString(strings.ReplaceAll(line, r.cfg.Project, "P") + "\n")
		}
		if err := rows.Err(); err != nil {
			r.t.Fatal(err)
		}
	}
	return dump.String()
}

// concurrentRun boots a rig of 16 trees with factScope, publishes 320 facts to it, ten Dispatch
// issue updates and ten CI settlements of each tree, interleaved across trees, waits until every
// consumer has handled every message, and answers the record's dump.
func concurrentRun(t *testing.T, factScope string) string {
	t.Helper()
	r := newTreesRig(t, 16, phase.Implementing)
	r.cfg.FactScope = factScope
	r.boot(nil)
	var ids []string
	for n := 1; n <= 10; n++ {
		for _, root := range r.roots {
			ids = append(ids, r.publishIssue(root, "in_progress"), r.publishChecks(root, n))
		}
	}
	r.awaitAcknowledged()
	for i, id := range ids {
		source := "dispatch"
		if i%2 == 1 {
			source = "github"
		}
		r.awaitApplied(source, id)
	}
	return r.recordDump()
}

// 16 trees and 320 facts end where they end when every fact runs exclusive: the same facts
// published in the same order to a daemon with `fact_scope: serial` and to one with tree scopes
// leave the same record, and the run is clean under the race detector. The control is the dump
// itself: a tree-scoped run whose facts lost or doubled a write leaves another dump.
func TestConcurrentFactsEndWhereSerialFactsEnd(t *testing.T) {
	// Not parallel: a daemon's boot sets the process's one fact scope (treelock.UseSerial).
	// Each arm is a subtest of its own, since a test takes the package's NATS server once.
	var serial, trees string
	t.Run("serial", func(t *testing.T) { serial = concurrentRun(t, "serial") })
	t.Run("trees", func(t *testing.T) { trees = concurrentRun(t, "") })
	if t.Failed() {
		return
	}
	if serial != trees {
		t.Fatalf("the tree-scoped run's record differs from the serial run's:\nserial:\n%s\ntrees:\n%s", serial, trees)
	}
	if lines := strings.Count(serial, "\n"); lines < 320 {
		t.Fatalf("the dump holds %d lines, want the 320 facts' marks at least: the runs applied too little to compare", lines)
	}
}

// observeHeldRuntime is the fake runtime with its sweep's start held: Observe, which supervision's
// start calls after it restored the claims and settled the workflow's boot state and before it
// returns, closes reached and waits for release.
type observeHeldRuntime struct {
	*fake.Runtime
	reached, release chan struct{}
}

func (r observeHeldRuntime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	close(r.reached)
	select {
	case <-r.release:
	case <-ctx.Done():
	}
	return r.Runtime.Observe(ctx)
}

// A fact applies while supervision's start still runs: the start is held inside its last step
// (the runtime's sweep, observeHeldRuntime), and a Dispatch fact of tree A, applied through the
// daemon's own handlers (overrides.supervising's apply), commits under tree A's key before the
// start returns; the daemon then serves. C3's barrier and runner hold nothing across the start,
// so a consumer started before the start returns (INFRA-8673's order) applies its facts as this
// one does. The control would be a runner that took the exclusive fact gate for the boot's start:
// the fact would then wait for the start, and the test fails at its bound.
func TestAFactAppliesWhileSupervisionsStartRuns(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	r := newTreesRig(t, 2, phase.Implementing)
	a := r.roots[0]
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	held := observeHeldRuntime{Runtime: fake.NewRuntime(), reached: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(func() {
		select {
		case <-held.release:
		default:
			close(held.release)
		}
	})
	o := fakeRuntime(held, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerTicks = make(chan time.Time)
	o.entrySweep = time.Hour
	var apply func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error)
	o.supervising = func(_ *supervisor, applying func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error)) {
		apply = applying
	}
	booted := make(chan *daemon, 1)
	go func() { booted <- startDaemonLogging(t, r.cfg, o, slog.New(slog.NewJSONHandler(r.logs, nil))) }()
	select {
	case <-held.reached:
	case <-time.After(treesWait):
		t.Fatal("supervision's start never reached the runtime's sweep")
	}
	applied := make(chan error, 1)
	go func() {
		_, err := apply(markHold(t.Context(), "during-start"), "test", "during-start", intake.DispatchIssue{Key: a.key, Seq: 2, Type: "issue.updated",
			Status: "in_progress", Title: a.key, Rank: "M0001", ResolvedRepo: liveRepo, HandedOver: true})
		applied <- err
	}()
	select {
	case err := <-applied:
		if err != nil {
			t.Fatalf("the fact applied while the start ran: %v", err)
		}
	case <-time.After(treesWait):
		t.Fatal("the fact did not apply while supervision's start ran")
	}
	if got := takes.of("during-start"); len(got) == 0 || got[0] != "trees ["+a.key+"]" {
		t.Fatalf("the fact applied while the start ran took %v, want tree %s's key first", got, a.key)
	}
	close(held.release)
	select {
	case r.d = <-booted:
	case <-time.After(treesWait):
		t.Fatal("the daemon did not serve once the start returned")
	}
	r.awaitApplied("test", "during-start")
}
