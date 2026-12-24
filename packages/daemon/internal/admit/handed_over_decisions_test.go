package admit

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func keepParkedDecision(t *testing.T, pool *pgxpool.Pool, root, issue, ref string) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	inTx(t, pool, func(tx pgx.Tx) {
		stored, err := records.Issue(ctx, tx, root)
		if err != nil || stored == nil {
			t.Fatalf("read the root %s: %v", root, err)
		}
		outcome, err := record.RelayParkedDecision(ctx, tx, records, issue, *stored, true,
			record.ParkedDecision{Ref: ref, Decision: record.DecisionAskAnswered,
				Actor: "user:alice", At: fixedNow}, nil)
		if err != nil {
			t.Fatalf("keep the decision %s: %v", ref, err)
		}
		if outcome != record.RelayKept {
			t.Fatalf("the decision %s on %s was not kept: outcome %d", ref, issue, outcome)
		}
	})
}

func architectStartTask(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var tasks []string
	for _, queued := range effects(t, pool) {
		request, ok := queued.payload.(record.SuperviseRequest)
		if ok && queued.issue == key && request.Op == "start" && request.Role == claim.RoleArchitect {
			tasks = append(tasks, request.Task)
		}
	}
	if len(tasks) != 1 {
		t.Fatalf("%d architect starts queued for %s, want the one its admission writes", len(tasks), key)
	}
	return tasks[0]
}

func keptRefs(t *testing.T, pool *pgxpool.Pool, root string) []string {
	t.Helper()
	var refs []string
	for _, decision := range keptDecisionsOfTree(t, pool, root) {
		refs = append(refs, decision.Ref)
	}
	return refs
}

func keptDecisionsOfTree(t *testing.T, pool *pgxpool.Pool, root string) []record.ParkedDecision {
	t.Helper()
	ctx := t.Context()
	var kept []record.ParkedDecision
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		kept, err = record.NewStore().ParkedDecisions(ctx, tx, root)
		if err != nil {
			t.Fatalf("read the decisions kept for %s: %v", root, err)
		}
	})
	return kept
}

func TestAHandedOverChildTakesTheDecisionsKeptOnIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	const old, child, grandchild = "LEGION-208", "LEGION-209", "LEGION-210"
	seedLingeringHandovers(t, pool, old, child)
	parent := child
	putIssue(t, pool, record.Issue{Key: grandchild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: old, Project: testProject, Title: grandchild, Parent: &parent, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "C", LastDispatchSeq: 1})
	childAsk, grandAsk, rootAsk := "dispatch://LEGION-209/ask/ask-1", "dispatch://LEGION-210/ask/ask-2", "dispatch://LEGION-208/ask/ask-3"
	keepParkedDecision(t, pool, old, child, childAsk)
	keepParkedDecision(t, pool, old, grandchild, grandAsk)
	keepParkedDecision(t, pool, old, old, rootAsk)

	applyMirrored(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets",
		Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: old, Ancestry: []string{old}, Rank: "B",
		HandedOver: handed, DaemonActor: true}, admission.engine)
	if got := issue(t, pool, child); got.Tree != child {
		t.Fatalf("%s = %#v, want a tree of its own", child, got)
	}

	task := architectStartTask(t, pool, child)
	if !strings.Contains(task, childAsk) {
		t.Fatalf("the start task of %s = %q, want it to name the answer on %s, which a person made on it",
			child, task, childAsk)
	}
	for _, elsewhere := range []string{rootAsk, grandAsk} {
		if strings.Contains(task, elsewhere) {
			t.Fatalf("the start task of %s = %q, want nothing of %s, which a person decided on an issue of the tree it left",
				child, task, elsewhere)
		}
	}
	if left := keptRefs(t, pool, old); len(left) != 2 || left[0] != rootAsk || left[1] != grandAsk {
		t.Fatalf("%s keeps %q after the hand-over, want %s and %s: what was decided on the child went with it, and what was "+
			"decided on the members it left behind did not", old, left, rootAsk, grandAsk)
	}
}

func TestAHandedOverChildTakesWhatTheOldArchitectsHeldTaskHolds(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	const old, child = "LEGION-208", "LEGION-209"
	seedLingeringHandovers(t, pool, old, child)
	childAsk, rootAsk := "dispatch://LEGION-209/ask/ask-1", "dispatch://LEGION-208/ask/ask-3"
	seedHeldArchitectTask(t, pool, old, record.KeptDecisions{Decisions: []record.DecisionMark{
		{Ref: childAsk, At: fixedNow, Issue: child, Decision: record.DecisionAskAnswered, Actor: "user:alice"},
		{Ref: rootAsk, At: fixedNow, Issue: old, Decision: record.DecisionAskResolved, Actor: "user:bob"},
	}})

	applyMirrored(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets",
		Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: old, Ancestry: []string{old}, Rank: "B",
		HandedOver: handed, DaemonActor: true}, admission.engine)

	task := architectStartTask(t, pool, child)
	if !strings.Contains(task, childAsk) {
		t.Fatalf("the start task of %s = %q, want it to name %s, which the old architect's held task still holds",
			child, task, childAsk)
	}
	if strings.Contains(task, rootAsk) {
		t.Fatalf("the start task of %s = %q, want nothing of %s, which a person decided on the tree it left", child, task, rootAsk)
	}
	if left := keptRefs(t, pool, old); len(left) != 1 || left[0] != rootAsk {
		t.Fatalf("%s keeps %q after the hand-over, want %s alone: its architect's held task still holds what was decided on it",
			old, left, rootAsk)
	}
}

func seedHeldArchitectTask(t *testing.T, pool *pgxpool.Pool, root string, kept record.KeptDecisions) {
	t.Helper()
	token := awaitingArchitect(t, root)
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, delivered_rows)
		values ($1, $2, $3, $3, 'architect', 1, 'ses_architect', '', 'ready', 0, 0, 0, 0, '{7}')`,
		string(token), testProject, root); err != nil {
		t.Fatalf("record the architect claim of %s: %v", root, err)
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		t.Fatalf("encode the decisions the task names: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `insert into pending_task_deliveries (claim_token, delivery_id, task,
		queued_at, generation, phase, kept_decisions)
		values ($1, 'outbox:7', 'While nobody in the tree could hear it, a person decided on the tree.', now(), 1, '', $2::jsonb)`,
		string(token), encoded); err != nil {
		t.Fatalf("record the architect's held task of %s: %v", root, err)
	}
	for _, named := range kept.Decisions {
		if _, err := pool.Exec(context.Background(), `insert into parked_decisions (issue, ref, decision, actor, at,
			held_by_claim, held_by_delivery) values ($1, $2, $3, $4, $5, $6, 'outbox:7')`,
			named.Issue, named.Ref, string(named.Decision), named.Actor, named.At, string(token)); err != nil {
			t.Fatalf("hold the decision %s on the architect's task of %s: %v", named.Ref, root, err)
		}
	}
}
