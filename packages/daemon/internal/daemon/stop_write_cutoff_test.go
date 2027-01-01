package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// stopWriteBound is how long after Dispatch commits a stop, or after a daemon's first successful
// read that shows a stop it missed, an affected writer may still start a write (R45).
const stopWriteBound = 10 * time.Second

// stopCutRig is a running daemon over a root and its open child whose implementers are each in a
// turn. Its outbox runs on a clock that never moves, so no sweep runs after the first: the outbox
// sweeps every outboxLease, longer than the bound, and a stop that waited for a sweep would never
// reach a turn here. The workflow engine's commits wake that outbox, as the daemon's do.
type stopCutRig struct {
	pool    *store.Pool
	records record.Store
	rt      *fake.Runtime
	clock   *heldClock
	sweeps  int
	engine  *workflow.Engine
	workers map[claim.Token]*supervise.Machine
}

func newStopCutRig(t *testing.T, root, child record.Issue) *stopCutRig {
	t.Helper()
	if outboxLease <= stopWriteBound {
		t.Fatalf("premise: the outbox sweeps every %s, within the %s bound: a stop that waited for the sweep would pass", outboxLease, stopWriteBound)
	}
	ctx := context.Background()
	r := &stopCutRig{pool: isolatedOutboxPool(t), records: record.NewStore(), workers: map[claim.Token]*supervise.Machine{}}
	putOutboxIssue(t, r.pool, r.records, root)
	putOutboxIssue(t, r.pool, r.records, child)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	r.rt = rt
	for _, issue := range []string{root.Key, child.Key} {
		token, err := claim.NewToken("legion", issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Tree, Issue: issue, Role: claim.RoleImplementer, State: supervise.StateQueued})
		if err != nil {
			t.Fatal(err)
		}
		sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
		if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
			t.Fatal(err)
		}
		generation := machine.Claim().Generation
		for _, ev := range []supervise.Event{
			supervise.StreamHello{Claim: token, Generation: generation},
			supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-" + issue, SessionFile: "/tmp/" + issue + ".jsonl"},
			supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-" + issue},
		} {
			if err := machine.Handle(ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
		if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
			t.Fatalf("start the turn of %s's implementer: %v", issue, err)
		}
		r.workers[token] = machine
	}
	r.requireInTurn(t, "before the stop")

	r.clock = microClock()
	runner := &outbox{pool: r.pool, dispatchProject: "LEGION", records: r.records, supervisor: sup, trees: outboxTreeStore(t, r.pool, root.Key), project: "legion",
		log: quietLogger(), dispatch: &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Status: "backlog"}}, notices: &outboxPublisher{},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	runLanes(t, runner, r.clock)
	r.engine = workflow.New(projectRecords{Store: r.records, project: "LEGION", wake: runner.wake},
		workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
			Linger: time.Hour, Clock: r.clock.Now}, quietLogger(), workflowtest.Core)
	runner.handlers = []intake.Handler{r.engine}
	_, r.sweeps = r.clock.armed(outboxLease)
	return r
}

func (r *stopCutRig) requireInTurn(t *testing.T, when string) {
	t.Helper()
	for token, machine := range r.workers {
		if got := machine.Claim(); got.State != supervise.StateWorking || got.EndedWork.Turn {
			t.Fatalf("%s is %s with ended work %+v %s, want it in its turn", token, got.State, got.EndedWork, when)
		}
	}
}

func (r *stopCutRig) cut() bool {
	for _, machine := range r.workers {
		if got := machine.Claim(); got.State != supervise.StateQueued || !got.EndedWork.Turn {
			return false
		}
	}
	return true
}

// requireCutWithin waits for each turn to be cut for at most stopWriteBound after from, then
// requires that no outbox sweep carried the stop and that each process was released once.
func (r *stopCutRig) requireCutWithin(t *testing.T, from time.Time, what string) time.Duration {
	t.Helper()
	for !r.cut() && time.Since(from) < stopWriteBound {
		time.Sleep(10 * time.Millisecond)
	}
	took := time.Since(from)
	if !r.cut() {
		for token, machine := range r.workers {
			got := machine.Claim()
			t.Errorf("%s is %s with ended work %+v %s after %s, want its turn cut within %s", token, got.State, got.EndedWork, took, what, stopWriteBound)
		}
		t.FailNow()
	}
	if _, after := r.clock.armed(outboxLease); after != r.sweeps {
		t.Fatalf("the outbox armed %d sweeps while the stop ran, want %d: no sweep may carry the stop", after, r.sweeps)
	}
	for token := range r.workers {
		releases := 0
		for _, call := range r.rt.CallsOf("Release") {
			if call.Released.Claim == token {
				releases++
			}
		}
		if releases != 1 {
			t.Errorf("%s's process was released %d times after the stop, want once", token, releases)
		}
	}
	return took
}

// TestAReceivedStopCutsEachTurnItReachesFromItsCommitNotFromTheOutboxSweep gives a running daemon a
// person's backlog of a running root while the implementers of the root and of its child are in a
// turn (R36, R45). Each turn must be cut within the bound of real time from the commit of the stop,
// and each process released.
func TestAReceivedStopCutsEachTurnItReachesFromItsCommitNotFromTheOutboxSweep(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208",
		Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208",
		Parent: &parent, Title: "Child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
	rig := newStopCutRig(t, root, child)

	stop := intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "backlog", Title: root.Title, Rank: "U",
		PersonActor: "smoke", StatusChanged: true}
	applying := time.Now()
	if _, err := intake.ApplyFact(context.Background(), rig.pool, "dispatch", "ev-backlog", stop, rig.engine); err != nil {
		t.Fatalf("the person's backlog: %v", err)
	}
	took := rig.requireCutWithin(t, applying, "the stop committed")
	t.Logf("the stop cut %d turns %s after it was applied", len(rig.workers), took)
}

// TestAStopTheDaemonMissedCutsEachTurnAtItsFirstSuccessfulRead withholds a person's backlog of a
// running root from a daemon whose implementers of the root and of its child are in a turn: the
// daemon was disconnected when the stop committed and next hears of a later title edit, or it was
// down and reads the root again as it starts (R45). Its first read of the root's log fails, which
// proves nothing, so each turn runs on. Its first successful read shows the stop, and must cut each
// turn within the bound of real time from that read.
func TestAStopTheDaemonMissedCutsEachTurnAtItsFirstSuccessfulRead(t *testing.T) {
	t.Parallel()
	const key, childKey = "LEGION-210", "LEGION-211"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	event := func(seq int64, status string, changed string) json.RawMessage {
		return issueEvent(key, seq, "issue.updated", person, map[string]any{"key": key, "title": key, "status": status, "rank": "U",
			"labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets", "changed": []string{changed}})
	}
	for _, tc := range []struct {
		name string
		hint intake.IssueHint
	}{
		{name: "disconnected, then a later edit", hint: intake.IssueHint{Issue: key, Kind: "issue.updated", Event: 1003, Revision: 3}},
		{name: "down, then the read as it starts", hint: intake.IssueHint{Issue: key, Reload: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: key,
				Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U",
				LastDispatchSeq: 1, HandedOver: true}
			parent := root.Key
			child := record.Issue{Key: childKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: key,
				Parent: &parent, Title: childKey, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: "V", LastDispatchSeq: 1}
			rig := newStopCutRig(t, root, child)

			backlog, edit := event(2, "backlog", "status"), event(3, "backlog", "title")
			snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Labeled: true, Status: "backlog", Revision: 3}
			unreachable := errors.New("Dispatch answered 503 to the read of the events page")
			board := &nativeRecoveryBoard{
				nativeStopBoard: &nativeStopBoard{
					events:   map[int64]json.RawMessage{1002: backlog, 1003: edit},
					children: map[string][]dispatch.IssueSummary{key: {{Key: childKey, Status: "in_progress", Parent: &parent}}},
				},
				log:      map[string][]json.RawMessage{key: {event(1, "in_progress", "title"), backlog, edit}},
				snapshot: &snapshot,
				pageErr:  unreachable,
			}
			queue := nativeStopQueue(t, rig.pool, rig.records, board, rig.engine)
			queue.client = nativeRecoverySnapshots{snapshot: &snapshot}

			if err := queue.reconcile(t.Context(), tc.hint); !errors.Is(err, unreachable) {
				t.Fatalf("the daemon's read of %s while the events page fails answered %v; want the page's error", key, err)
			}
			rig.requireInTurn(t, "after a read that failed")
			board.pageErr = nil
			reading := time.Now()
			if err := queue.reconcile(t.Context(), tc.hint); err != nil {
				t.Fatalf("the daemon's first successful read of %s: %v", key, err)
			}
			took := rig.requireCutWithin(t, reading, "the first successful read")
			if got := readIssue(t, rig.pool, key); got.StoppedBy != key || record.InWorkflow(*got) {
				t.Fatalf("%s after the first successful read stands at %s/%s, stopped by %q; want it out of the workflow, stopped by itself",
					key, got.Phase, got.Status, got.StoppedBy)
			}
			t.Logf("the first successful read cut %d turns %s after it began", len(rig.workers), took)
		})
	}
}
