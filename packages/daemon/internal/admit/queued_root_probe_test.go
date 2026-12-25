package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAReadmittedRootWithAHandBackNeitherWaitsOnAPersonNorLeavesTheWorkflow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const root, running = "LEGION-100", "LEGION-99999050"

	seedSlotted(t, pool, running, "A")

	putIssue(t, pool, record.Issue{Key: root, Tree: root, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: testProject, Title: root, Phase: phase.Admitted,
		Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true})
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().Declare(context.Background(), tx, root, record.EventMark{Seq: 9, At: fixedNow.Add(-time.Hour)}); err != nil {
			t.Fatalf("declare the hand-back of %s: %v", root, err)
		}
	})
	seedMirror(t, pool, root, "todo")
	mirrorAsk(t, pool, record.RootAsk{Issue: root, Ask: "ask-1", Kind: record.AskQuestion, Open: true,
		Seq: 9, WaitingOn: "human", WaitingOnSeq: 9, ByTree: true})
	seedSuspendedArchitect(t, pool, root, 1)

	tick(t, pool, admission, "tick")

	got := issue(t, pool, root)
	if got.Phase != phase.Admitted {
		t.Fatalf("%s stands at %s after the pass, want admitted: a root that was never promoted holds no slot, cannot wait on a person, and leaves the workflow for nothing", root, got.Phase)
	}
	if got.Awaiting != nil {
		t.Fatalf("%s recorded a wait on a person: %+v. Only a root that holds its slot waits on a person, and it holds none", root, got.Awaiting)
	}
	if got.Status != "todo" {
		t.Fatalf("%s reads %q after the pass, want todo: nothing of this pass moves a root waiting in the line", root, got.Status)
	}
	for _, slot := range slots(t, pool) {
		if slot.Issue == root {
			t.Fatalf("%s holds a slot after the pass: the cap's one slot is %s's", root, running)
		}
	}
	assertWaiting(t, pool, []string{running, root})
}

func seedSuspendedArchitect(t *testing.T, pool *pgxpool.Pool, root string, generation uint64) {
	t.Helper()
	token := awaitingArchitect(t, root)
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, suspended_by, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, 'architect', $4, 'ses_architect', '/sessions/ses_architect.jsonl', 'suspended', 'daemon', 0, 0, 0, 0)`,
		string(token), testProject, root, int64(generation)); err != nil {
		t.Fatalf("record the suspended architect claim of %s: %v", root, err)
	}
	if _, err := pool.Exec(context.Background(), `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at,
		generation, phase, confirmed_at) values ($1, 'outbox:7', 'Decompose it.', $2, $3, 'admitted', $2)`,
		string(token), fixedNow, int64(generation)); err != nil {
		t.Fatalf("record the task the architect of %s took: %v", root, err)
	}
}
