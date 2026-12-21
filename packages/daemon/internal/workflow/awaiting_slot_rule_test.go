package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestARootWhoseWorkStartedEntersNoWaitOnAPerson(t *testing.T) {
	t.Parallel()
	view := awaitRootView()
	if got := decideAwait(view); got.Act != actEnter {
		t.Fatalf("before the work starts: %+v, want a question wait", got)
	}
	view.Root.WorkStart = &record.WorkStartMark{Generation: view.Root.Generation}
	if got := decideAwait(view); got.Act != actStay {
		t.Fatalf("after the work starts: %+v, want no question wait for a root whose children can start", got)
	}
}

// neverStarted is rule 0's answer for a root the daemon has not started, word for word as
// workflow's decideAwait writes it (awaiting_reconcile.go). Two facts say the daemon started a
// root: the row it holds, and the mark of a row a pass took back for a wait on another issue
// (record.Issue.ReleasedForWaitAt, blockers.waitsOf). The row says the daemon started the issue
// rather than that a worker of it has work, since an issue keeps its row while it waits on a
// person as well, and while it waits on its review (record.KeepsSlot).
const neverStarted = "the daemon has not started it, so it holds no admission slot"

// A root that gave its slot back to wait on its child must not be described as never started.
// It has already begun work.
func TestARootReleasedForAWaitIsNotReadAsNeverStarted(t *testing.T) {
	t.Parallel()
	view := awaitRootView()
	released := time.Date(2026, 9, 22, 22, 0, 0, 0, time.UTC)
	view.Root.Phase, view.Root.ReleasedForWaitAt = phase.Admitted, &released
	view.Slotted = false
	view.Root.WorkStart = &record.WorkStartMark{Generation: view.Root.Generation}
	decision := decideAwait(view)
	const opened = "it is not an admitted root of a tree in the workflow whose spec its architect is still writing"
	if decision.Act != actStay || decision.Why != opened {
		t.Fatalf("the decision for a root released for a wait on its child = %+v, want it left where it stands for %q: the daemon started it", decision, opened)
	}
}

// A root re-admitted and still waiting in line for its row holds none, so it enters no wait on
// a person however its hand-back stands. Re-admission clears the mark (record.Store.StartHandout),
// but the architect of the generation before is live until the linger's queued suspend runs, and
// a declaration of its makes the mark non-zero again, so rule 1 does not keep such a root out.
// Rule 0 does, and only because it reads the root's own row: the row says the daemon started
// this root, and one that was never promoted holds none. Were it to enter the wait, the next
// pass would promote it as an answered root rather than through its admission — no lifecycle
// opened, no issue branch written — and the pass after that would read an in_progress root of
// no running tree and let it linger (admit's releaseUnslotted). (Round 4, the reviewer's
// medium finding on rule 0.)
func TestAQueuedRootWithAHandBackEntersNoWaitOnAPerson(t *testing.T) {
	t.Parallel()
	view := awaitRootView()
	view.Root.Generation, view.Root.Status, view.Root.DispatchStatus = 2, "todo", "todo"
	view.Slotted = false
	if decision := decideAwait(view); decision.Act != actStay || decision.Why != neverStarted {
		t.Fatalf("the decision for a re-admitted root still waiting in line = %+v, want it left where it stands: the daemon never started it", decision)
	}

	// The control: the same root once admission promoted it and gave it its row enters the wait.
	view.Slotted = true
	if decision := decideAwait(view); decision.Act != actEnter {
		t.Fatalf("the decision for the same root holding its row = %+v, want it to enter the wait", decision)
	}
}

// ReconcileAwaiting reads the admission rows of the record, so the rule above holds of the pass
// and not only of its decision: over one record holding two roots that have each handed a
// question to a person, it moves the one the daemon started, which holds a row, and leaves the
// one still waiting in line, which holds none.
func TestReconcileAwaitingMovesOnlyTheRootHoldingItsSlot(t *testing.T) {
	t.Parallel()
	const slottedKey, queuedKey = "LEGION-208", "LEGION-300"
	pool := migratedPool(t)
	slotted := askRoot()
	slotted.HandedOver = true
	queued := record.Issue{Key: queuedKey, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: queuedKey,
		Project: "LEGION", Title: "a root waiting in line", Phase: phase.Admitted, Generation: 2, Status: "todo", DispatchStatus: "todo",
		Rank: "V", HandedOver: true, LastDispatchSeq: 1}
	handedBack := record.EventMark{Seq: 5, At: time.Date(2026, 9, 22, 23, 0, 0, 0, time.UTC)}
	for _, root := range []record.Issue{slotted, queued} {
		seedIssue(t, pool, root)
		seedArchitectWorking(t, pool, root)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			store := record.NewStore()
			if err := store.PutRootAsk(context.Background(), tx, record.RootAsk{Issue: root.Key, Ask: "ask-" + root.Key,
				Kind: record.AskQuestion, Open: true, Seq: 5, WaitingOn: "human", WaitingOnSeq: 5, ByTree: true}); err != nil {
				return err
			}
			return store.Declare(context.Background(), tx, root.Key, handedBack)
		})
	}
	seedSlot(t, pool, record.Slot{Issue: slottedKey, Index: 0, AdmittedAt: time.Date(2026, 9, 22, 22, 0, 0, 0, time.UTC)})

	entered := reconcileRoots(t, pool, slottedKey, queuedKey)
	if len(entered) != 1 || entered[0] != slottedKey {
		t.Fatalf("the roots that entered the wait = %v, want only the one the daemon started, which holds a row", entered)
	}
	if got := phaseOf(t, pool, queuedKey); got != phase.Admitted {
		t.Fatalf("the root still waiting in line = %s, want it left admitted: the daemon never started it, so it holds no row", got)
	}
	if got := phaseOf(t, pool, slottedKey); got != phase.AwaitingPerson {
		t.Fatalf("the root holding its row = %s, want it waiting on its person", got)
	}
}

// reconcileRoots runs one ReconcileAwaiting pass over keys, read from the record as they stand,
// under the root-issues design gate, and returns the roots that entered the wait.
func reconcileRoots(t *testing.T, pool *pgxpool.Pool, keys ...string) []string {
	t.Helper()
	var entered []string
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issues := make([]record.Issue, 0, len(keys))
		for _, key := range keys {
			issue, err := records.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			issues = append(issues, *issue)
		}
		var err error
		entered, _, err = testEngine(config.DesignGateRootIssues, nil).ReconcileAwaiting(ctx, tx, "LEGION", issues, nil)
		return err
	}); err != nil {
		t.Fatalf("reconcile the roots that wait: %v", err)
	}
	return entered
}

// seedArchitectWorking records root's architect claim working a task it took, so the root's
// architect owes nothing (decideAwait's rule 5) and the wait may begin.
func seedArchitectWorking(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
	t.Helper()
	project, err := claim.ProjectToken(root.Project)
	if err != nil {
		t.Fatalf("project token: %v", err)
	}
	token, err := claim.NewToken(project, root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("architect token: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $4, 'architect', $5, 'session-architect', '', 'working', 0, 0, 0, 0)`,
		string(token), root.Project, root.Tree, root.Key, int64(root.Generation)); err != nil {
		t.Fatalf("seed the architect's claim: %v", err)
	}
}
