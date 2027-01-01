package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const podStopBound = time.Second

const cutShortLine = "supervise: launch cut short while it waited for its issue pod's start"

const waitsAtGateLine = "supervise: the launch waits for its issue pod's start"

func podGated(sup *supervisor) *testlog.Buffer {
	logs := &testlog.Buffer{}
	sup.deps.PodStarts = supervise.NewPodStarts(sup.deps.Clock)
	sup.deps.Log = slog.New(slog.NewJSONHandler(logs, nil))
	return logs
}

type podPair struct {
	loading, waiting           *supervise.Machine
	loadingToken, waitingToken claim.Token
}

func loadingPair(t *testing.T, sup *supervisor, waiting supervise.ClaimState) podPair {
	t.Helper()
	ctx := context.Background()
	p := podPair{loadingToken: mustClaimToken(t, pauseIssue, claim.RoleImplementer), waitingToken: mustClaimToken(t, pauseIssue, claim.RoleTester)}
	var err error
	p.loading, _, err = createPinnedForTest(t, sup, ctx, supervise.Claim{Token: p.loadingToken, Project: "legion", Tree: pauseIssue, Issue: pauseIssue,
		Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("create the implementer: %v", err)
	}
	if err := p.loading.Handle(ctx, supervise.RequestSpawn{Claim: p.loadingToken}); err != nil {
		t.Fatalf("start the implementer: %v", err)
	}
	if c := p.loading.View().Claim; c.State != supervise.StateLaunching || c.Locator == nil {
		t.Fatalf("the implementer is %s recording %+v, want its process started and loading", c.State, c.Locator)
	}
	tester := supervise.Claim{Token: p.waitingToken, Project: "legion", Tree: pauseIssue, Issue: pauseIssue, Role: claim.RoleTester,
		Generation: 1, ServingGeneration: 1, State: waiting, Session: "ses-tester", SessionFile: t.TempDir() + "/session.jsonl"}
	switch waiting {
	case supervise.StateQueued:
	case supervise.StateFailed:
		tester.Failure = "launch failures ran out: the runtime refused the start"
	}
	p.waiting, _, err = createPinnedForTest(t, sup, ctx, tester)
	if err != nil {
		t.Fatalf("create the tester: %v", err)
	}
	return p
}

func parkedBehindALoad(t *testing.T, sup *supervisor, rt *fake.Runtime, logs *testlog.Buffer) podPair {
	t.Helper()
	p := loadingPair(t, sup, supervise.StateQueued)
	resumed := make(chan error, 1)
	go func() {
		resumed <- p.waiting.Handle(context.Background(), supervise.RequestSpawn{Claim: p.waitingToken})
	}()
	if err := actsPromptly(t, "the tester's resume by rule", resumed); err != nil {
		t.Fatalf("resume the tester by rule: %v", err)
	}
	if c := p.waiting.View().Claim; c.State != supervise.StateLaunching || c.Locator != nil {
		t.Fatalf("the tester is %s recording %+v after its resume, want it launching with no process while its launch waits at the gate", c.State, c.Locator)
	}
	if waits := p.testerLines(t, logs, waitsAtGateLine); waits != 1 {
		t.Fatalf("the tester's lines that its launch waits at the gate = %d, want 1; log:\n%s", waits, logs.String())
	}
	if launched := launchesOf(rt, p.waitingToken); len(launched) != 0 {
		t.Fatalf("the tester was launched %d times, want its launch waiting behind the implementer's load", len(launched))
	}
	return p
}

func (p podPair) testerLines(t *testing.T, logs *testlog.Buffer, msg string) int {
	t.Helper()
	n := 0
	for _, line := range loggedMessages(t, logs.String(), msg) {
		if line["claim"] == string(p.waitingToken) {
			n++
		}
	}
	return n
}

func (p podPair) wantStopped(t *testing.T, rt *fake.Runtime, logs *testlog.Buffer, state supervise.ClaimState) {
	t.Helper()
	p.wantNeverStarted(t, rt, state)
	if cut := p.testerLines(t, logs, cutShortLine); cut != 1 {
		t.Fatalf("the tester's lines that its launch was cut short at the gate = %d, want 1; log:\n%s", cut, logs.String())
	}
}

func (p podPair) wantNeverStarted(t *testing.T, rt *fake.Runtime, state supervise.ClaimState) {
	t.Helper()
	if c := p.waiting.View().Claim; c.State != state {
		t.Fatalf("the tester is %s after its stop, want %s", c.State, state)
	}
	if launched := launchesOf(rt, p.waitingToken); len(launched) != 0 {
		t.Fatalf("the tester was launched %d times, want none: its process is never asked of the runtime", len(launched))
	}
	if c := p.loading.View().Claim; c.State != supervise.StateLaunching || c.Locator == nil {
		t.Fatalf("the implementer is %s recording %+v after the tester's stop, want it still loading", c.State, c.Locator)
	}
	if launched := launchesOf(rt, p.loadingToken); len(launched) != 1 {
		t.Fatalf("the implementer was launched %d times, want the one launch whose load holds the pod", len(launched))
	}
}

func actsPromptly(t *testing.T, what string, done <-chan error) error {
	t.Helper()
	return testwait.ReceiveWithin(t, podStopBound, what, "it waits on the load of another role of its pod", done)
}

func runsPromptly(t *testing.T, runner *outbox, what string, row record.OutboxRow) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- runner.execute(context.Background(), row) }()
	return actsPromptly(t, what, done)
}

type podStopRig struct {
	pool   *store.Pool
	st     *store.Store
	sup    *supervisor
	runner *outbox
	rt     *fake.Runtime
	logs   *testlog.Buffer
}

func newPodStopRig(t *testing.T, issue record.Issue, tree bool) *podStopRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, issue)
	holdSlot(t, pool, issue.Key)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	logs := podGated(sup)
	var roots []string
	if tree {
		roots = append(roots, issue.Tree)
	}
	st := outboxTreeStore(t, pool, roots...)
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: st, tokens: outboxTokens{},
		project: "legion", stateDir: t.TempDir(), notices: &outboxPublisher{}, now: time.Now, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + issue.Key}, nil
		}}}
	return &podStopRig{pool: pool, st: st, sup: sup, runner: runner, rt: rt, logs: logs}
}

func podIssueRecord() record.Issue {
	return record.Issue{Key: pauseIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: pauseIssue, Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5}
}

func testerSuspendRow(t *testing.T, _ *podStopRig) record.OutboxRow {
	return mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "end_session", Tree: pauseIssue, Role: claim.RoleTester,
		Generation: 1, Reason: "the tree was parked"}, time.Now())
}

func testerPauseStopRow(t *testing.T, pause int64) record.OutboxRow {
	return mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue, Role: claim.RoleTester,
		Generation: 1, Pause: pause, Reason: "project LEGION is paused"}, time.Now())
}

func podPauseRunner(p *pauseRig, sup *supervisor) *outbox {
	return &outbox{pool: p.pool, records: record.NewStore(), supervisor: sup, trees: p.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
}

//nolint:paralleltest // each stop must act within podStopBound (a second) of real time, which the load of the package's parallel tests on a 4-CPU runner can take from a row that does not wait.
func TestAPodStartsItsRolesOneLoadAtATime(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lingers bool
		row     func(t *testing.T, r *podStopRig) record.OutboxRow
		state   supervise.ClaimState
	}{
		{name: "the outbox's suspend row", state: supervise.StateQueued, row: testerSuspendRow},
		{name: "the outbox's issue_close row", state: supervise.StateQueued,
			row: func(t *testing.T, _ *podStopRig) record.OutboxRow {
				return mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "issue_close", Tree: pauseIssue, Role: claim.RoleTester,
					Generation: 1}, time.Now())
			}},
		{name: "the outbox's tree_close row", lingers: true, state: supervise.StateQueued,
			row: func(t *testing.T, _ *podStopRig) record.OutboxRow {
				return mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "tree_close", Tree: pauseIssue, Role: claim.RoleTester,
					Generation: 1, Linger: 1}, time.Now())
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := podIssueRecord()
			if tc.lingers {
				until := time.Now().Add(24 * time.Hour)
				issue.Phase, issue.Status, issue.LingerUntil = phase.Done, "done", &until
			}
			r := newPodStopRig(t, issue, !tc.lingers)
			pair := parkedBehindALoad(t, r.sup, r.rt, r.logs)

			if err := runsPromptly(t, r.runner, tc.name, tc.row(t, r)); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			pair.wantStopped(t, r.rt, r.logs, tc.state)
		})
	}

	t.Run("a pending legacy Pause stop is cancelled", func(t *testing.T) {
		p := newPauseRig(t)
		sup, rt := p.supervisor()
		p.pauses.supervisor = sup
		logs := podGated(sup)
		pair := parkedBehindALoad(t, sup, rt, logs)
		if _, err := p.st.PutClaim(p.ctx, p.claim(claim.RoleTester, supervise.StateLaunching)); err != nil {
			t.Fatalf("store the tester's claim: %v", err)
		}
		held := p.pauseLegion()
		runner := podPauseRunner(p, sup)

		if err := runsPromptly(t, runner, "cancel the pending legacy Pause stop", testerPauseStopRow(t, held.ID)); err != nil {
			t.Fatalf("cancel the pending legacy Pause stop: %v", err)
		}
		pair.wantNeverStarted(t, rt, supervise.StateLaunching)
		if cut := pair.testerLines(t, logs, cutShortLine); cut != 0 {
			t.Fatalf("the tester's launch was cut short %d times, want zero", cut)
		}
		if got := p.stops(held.ID, claim.RoleTester); len(got) != 1 || got[0].end != store.PauseStopCancelled {
			t.Fatalf("the tester's stops = %+v, want one cancelled", got)
		}
	})

	t.Run("a stop row behind a start row whose launch waits, on the issue's lifecycle lane", func(t *testing.T) {
		r := newPodStopRig(t, podIssueRecord(), true)
		pair := loadingPair(t, r.sup, supervise.StateQueued)
		for _, row := range []record.OutboxRow{
			mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "start", Tree: pauseIssue, Role: claim.RoleTester, Generation: 1}, time.Now()),
			mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "end_session", Tree: pauseIssue, Role: claim.RoleTester, Generation: 1,
				Reason: "the tree was parked"}, time.Now()),
		} {
			enqueueOutbox(t, r.pool, r.runner.records, row)
		}
		drained := make(chan bool, 1)
		go func() {
			done, _ := r.runner.drain(context.Background(), pauseIssue, record.LaneKinds(record.LaneLifecycle))
			drained <- done
		}()

		launched := func() bool { return pair.waiting.View().Claim.Generation > 1 }
		testwait.Eventually(t, "the start row to launch the tester", launched)
		testwait.WithinPolling(t, podStopBound, testwait.Poll, "the suspend row behind the start row to act within a second", func() bool {
			return pair.waiting.View().Claim.State == supervise.StateQueued
		})
		if done := testwait.Receive(t, "the lane's drain", drained); !done {
			t.Fatal("the lane did not drain its rows")
		}
		if left := unfinishedSuperviseRows(t, r.pool); left != 0 {
			t.Fatalf("unfinished supervise rows = %d, want the start and the stop both finished", left)
		}
		pair.wantStopped(t, r.rt, r.logs, supervise.StateQueued)
	})
}
