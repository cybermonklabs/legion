package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type movedTestingRun struct {
	*tasksRig
	issue, managing string
	worker          *stepClaimant
	step            taskStep
	generation      uint64
}

func newMovedTestingRun(t *testing.T) movedTestingRun {
	t.Helper()
	r := newTakeInRig(t, 2, nil, func(r *tasksRig) { r.cfg.Linger = time.Hour })
	managing, issue := r.key, r.issues[1].key
	taker := r.workerOf(managing, claim.RoleArchitect)
	former := r.workerOf(issue, claim.RoleArchitect)
	r.on(issue)
	r.giveTasksPlan(tasksPlan{
		order: []string{"a", "finish"},
		needs: map[string][]string{"finish": {"a"}},
		steps: map[string]string{"a": "implementer tester", "finish": "tester"},
	})
	r.openGate(phase.Implementing)
	implementer, implementation := r.stepWhere("the issue's implementation", func(s taskStep) bool {
		return s.task == "a" && s.phase == string(phase.Implementing)
	})
	r.workStep(implementer, implementation)
	worker, step := r.stepWhere("the issue's live tester", func(s taskStep) bool {
		return s.task == "a" && s.phase == string(phase.Testing)
	})
	generation := r.d.state().Issues[issue].Generation
	terms := takeoverTerms{Issue: issue, Tree: managing, Parent: managing, Operation: uuid.NewString()}
	status, body := terms.acknowledge(r, former.grant())
	acceptTakeoverAcknowledgement(t, terms.Operation, status, body)
	takeOver(r, terms, taker, &managing)

	// Leave only the open test run holding the environment move, not the former architect.
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the former architect's session to end", func() bool {
		held, found, err := r.st.ReadClaim(t.Context(), former.token)
		return err == nil && found && held.Session == ""
	})
	m := movedTestingRun{tasksRig: r, issue: issue, managing: managing, worker: worker, step: step, generation: generation}
	m.assertUnjoined()
	if got := r.d.claim(worker.token); got.State != string(supervise.StateWorking) || got.Tree != issue || got.Session != worker.session {
		t.Fatalf("the running tester did not survive takeover in the old environment: %+v", got)
	}
	return m
}

func (m movedTestingRun) assertUnjoined() {
	m.t.Helper()
	got := readIssue(m.t, m.st.Pool(), m.issue)
	if got == nil || got.Tree != m.issue || got.Managing != m.managing || !got.ManagedAway || got.Generation != m.generation {
		m.t.Fatalf("%s = %+v, want generation %d in the original environment under management of %s", m.issue, got, m.generation, m.managing)
	}
}

func (m movedTestingRun) openTesterRun() record.Run {
	m.t.Helper()
	runs, err := store.ReadOnly(m.t.Context(), m.st.Pool(), "read the test's open attempt", func(ctx context.Context, tx pgx.Tx) ([]record.Run, error) {
		return m.records.OpenRuns(ctx, tx, []string{m.issue})
	})
	if err != nil || len(runs) != 1 || runs[0].Claim != m.worker.token ||
		runs[0].Ref.Place().Task != m.step.task || runs[0].Ref.Position() != m.step.place {
		m.t.Fatalf("open attempts of %s = %+v (err %v), want just the tester's attempt on %s step %d", m.issue, runs, err, m.step.task, m.step.place)
	}
	return runs[0]
}

func (m movedTestingRun) assertAttemptEnded(ref record.StepRef) {
	m.t.Helper()
	got, err := store.ReadOnly(m.t.Context(), m.st.Pool(), "read the parked test's exact attempt", func(ctx context.Context, tx pgx.Tx) (record.Run, error) {
		run, _, err := m.records.Run(ctx, tx, ref)
		return run, err
	})
	if err != nil || got.Mark != record.RunEnded || got.Claim != m.worker.token {
		m.t.Fatalf("attempt %d of %s = %+v (err %v), want the original tester's attempt retained and ended", ref.Starts(), m.issue, got, err)
	}
}

func (m movedTestingRun) parkManagingRoot() {
	m.t.Helper()
	m.person(http.MethodPatch, "/api/v1/issues/"+m.managing, map[string]string{"status": "backlog"}, http.StatusOK, nil)
	testwait.WithinPolling(m.t, stepRecordsWait, testwait.Poll, "the managing root to enter backlog with a linger", func() bool {
		root := m.d.state().Issues[m.managing]
		return root.Phase == phase.Done && root.Status == "backlog" && root.LingerUntil != nil
	})
	m.assertUnjoined()
	m.worker.endTurn()
	m.worker.waitState(supervise.StateSuspended)
	if got := m.d.claim(m.worker.token); got.Tree != m.issue || got.Session != m.worker.session || got.SuspendedBy != string(supervise.SuspendedByDaemon) {
		m.t.Fatalf("the managing root's backlog did not suspend the tester in its old environment and session: %+v", got)
	}
	m.assertUnjoined()
}

func TestManagingRootBacklogAndReturnStopAndResumeTheUnjoinedWorker(t *testing.T) {
	m := newMovedTestingRun(t)
	before := m.openTesterRun().Ref
	m.parkManagingRoot()
	m.assertAttemptEnded(before)

	generation := m.d.state().Issues[m.managing].Generation
	m.person(http.MethodPatch, "/api/v1/issues/"+m.managing, map[string]string{"status": "todo"}, http.StatusOK, nil)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the managing root to return from backlog", func() bool {
		root := m.d.state().Issues[m.managing]
		return root.Generation > generation && root.LingerUntil == nil
	})
	// A role can wait for another role in the pod to register. Meet every relaunched pane
	// as it appears rather than waiting for the tester's launch before attaching.
	for token := range m.claims {
		m.ended[token] = true
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the tester to relaunch when its managing root returns", func() bool {
		m.attach()
		return m.claims[m.worker.token] != m.worker
	})
	launch := lastLaunch(t, m.rt, m.worker.token)
	if resumedSession(launch) != m.worker.session || (launch.Tree != m.issue && launch.Tree != m.managing) {
		t.Fatalf("the return launched the tester in %s on session %q, want the retained session %s in the old or joined environment",
			launch.Tree, resumedSession(launch), m.worker.session)
	}
	resumed := m.claims[m.worker.token]
	worker, step := m.stepWhere("the resumed test at the same plan position", func(s taskStep) bool {
		return s.task == m.step.task && s.place == m.step.place && s.phase == m.step.phase
	})
	if worker != resumed || worker.token != m.worker.token || worker.session != m.worker.session || step.branch != m.step.branch {
		t.Fatalf("resumed %s/%s on %s, want the old worker %s/%s on %s",
			worker.token, worker.session, step.branch, m.worker.token, m.worker.session, m.step.branch)
	}
	after := m.openTesterRun().Ref
	if after.Generation() != before.Generation() || after.Place() != before.Place() || after.Starts() <= before.Starts() {
		t.Fatalf("return opened attempt %+v, want a new attempt at the original generation and place %+v", after, before)
	}
	m.assertAttemptEnded(before)
}

func TestUnjoinedRunEndingDoesNotEnterALingeringOrExpiredManagingRoot(t *testing.T) {
	m := newMovedTestingRun(t)
	before := m.openTesterRun().Ref
	m.parkManagingRoot()
	m.assertAttemptEnded(before)
	pool := m.st.Pool()
	engine := workflow.New(m.records, workflow.Config{Project: m.cfg.Project}, quietLogger(), workflowtest.Core)
	// The park ended the last run while the managing root lingered. Exercise a late settlement
	// of that same end after the linger expires: it must still not join the expired destination.
	endLinger(t, pool, m.managing, func(what string, cond func() bool) {
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, what, cond)
	})
	m.on(m.managing)
	m.waitLingerEnded(m.d.state().Issues[m.managing].Generation)
	m.worker.waitState(supervise.StateRetired)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := m.records.OpenRuns(ctx, tx, []string{m.issue})
		if err != nil {
			return err
		}
		operations, err := m.records.TakeoversWaitingFor(ctx, tx, []string{m.issue})
		if err != nil {
			return err
		}
		if len(open) != 0 || len(operations) != 1 {
			return fmt.Errorf("late settlement needs one takeover ready to join: open runs %+v, operations %v", open, operations)
		}
		return engine.JoinAfterTakeover(ctx, tx, []string{m.issue}, nil)
	}); err != nil {
		t.Fatalf("settle the ended run again after the linger expired: %v", err)
	}
	m.assertUnjoined()
}

func TestVerifyingUnjoinedMemberHoldsOnlyItsManagingRootsClose(t *testing.T) {
	t.Parallel()
	const old, managing, moved = "LEGION-208", "LEGION-209", "LEGION-210"
	pool, records := isolatedOutboxPool(t), record.NewStore()
	for _, tree := range []string{old, managing} {
		putOutboxIssue(t, pool, records, record.Issue{Key: tree, Tree: tree, Project: "LEGION", Repo: "acme/widgets",
			DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: tree, Phase: phase.Admitted, Status: "in_progress", Generation: 1})
	}
	putOutboxIssue(t, pool, records, record.Issue{Key: moved, Tree: old, Project: "LEGION", Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: moved, Phase: phase.Verifying, Status: "testing", Generation: 1,
		Parent: record.ParentOf(managing)})
	putTakeoverTestManager(t, pool, records, moved, record.Manager{Tree: managing, ManagedAway: true, Operation: uuid.NewString()})
	engine := workflow.New(records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
	closeRefusal := func(root string) *intake.Refusal {
		t.Helper()
		got, err := store.ReadOnly(t.Context(), pool, "judge a root's close", func(ctx context.Context, tx pgx.Tx) (*intake.Refusal, error) {
			return engine.CloseRootRefusal(ctx, tx, intake.CloseRoot{Issue: root, Reason: "the work is no longer needed"})
		})
		if err != nil {
			t.Fatalf("judge close of %s: %v", root, err)
		}
		return got
	}
	if refusal := closeRefusal(managing); refusal == nil || refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" || !strings.Contains(refusal.Message, moved) {
		t.Fatalf("close of managing root %s = %+v, want a refusal naming verifying member %s", managing, refusal, moved)
	}
	if refusal := closeRefusal(old); refusal != nil {
		t.Fatalf("close of the old environment root %s = %+v, want no refusal after management moved", old, refusal)
	}
}

func TestChildFiledUnderUnjoinedParentEntersTheManagingTree(t *testing.T) {
	m := newMovedTestingRun(t)
	var created createdIssue
	m.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": m.cfg.Project, "title": "Expose the scanner's raw input range", "parent": m.issue,
	}, http.StatusCreated, &created)
	m.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]string{"status": "todo"}, http.StatusOK, nil)
	var tree string
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the new child to have a recorded tree", func() bool {
		tree = m.d.state().Issues[created.Key].Tree
		return tree != ""
	})
	if tree != m.managing {
		t.Fatalf("new child %s entered %s, want the unjoined parent's managing tree %s", created.Key, tree, m.managing)
	}
	m.assertUnjoined()
}
