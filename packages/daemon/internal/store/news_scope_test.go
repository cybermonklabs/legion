package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// A read of the news told in one tree counts the credit a standing delivery of another tree's claim
// carries: a scope that names the first tree's news holds the second too and reads on its first
// attempt; a scope of the first tree alone is refused; and a delivery that appears after the take is
// refused too, so the fact runs again exclusive. Control: a guard that does not check the held set
// passes the second and third reads, and the test fails.
func TestAReadOfATreesNewsHoldsTheTreesOfTheDeliveriesCarryingIt(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'the ancestor', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-50', 'LEGION-50', 'LEGION', 'a root resting on it', 'implementing', 1, 'in_progress', 'B', 1),
		('LEGION-60', 'LEGION-60', 'LEGION', 'another root', 'implementing', 1, 'in_progress', 'C', 1)`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, death_charged)
		values ('legion-legion-legion-50-architect', 'legion', 'LEGION-50', 'LEGION-50', 'architect', 1, '', '', 'working', 0, 0, 0, 0, false),
		('legion-legion-legion-60-architect', 'legion', 'LEGION-60', 'LEGION-60', 'architect', 1, '', '', 'working', 0, 0, 0, 0, false)`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, confirmed_at, carried_news) values
		('legion-legion-legion-50-architect', 'delivery-50', 'the task', now(), now(), '{"items": [{"issue": "LEGION-1", "audience": "architect"}]}')`)
	firstRead := func(scope treelock.Scope, between func()) error {
		var first error
		tries := 0
		if err := TransactScoped(ctx, st.Pool(), "a sign-off of LEGION-1", scope, func(ctx context.Context, tx pgx.Tx) error {
			if tries++; tries > 1 {
				return nil
			}
			if between != nil {
				between()
			}
			first = treelock.ProjectReadOfNews(ctx, tx, "LEGION-1")
			return first
		}); err != nil {
			t.Fatal(err)
		}
		return first
	}
	news := treelock.Scope{Kind: treelock.KindTrees, Issues: []string{"LEGION-1"}, NewsOfIssues: []string{"LEGION-1"}}
	if err := firstRead(news, nil); err != nil {
		t.Fatalf("the news of LEGION-1 under a scope naming it: %v, want it read on the first attempt", err)
	}
	if err := firstRead(treelock.ForIssues("LEGION-1"), nil); !errors.Is(err, treelock.ErrNeedsExclusive) {
		t.Fatalf("the news of LEGION-1 under LEGION-1's key alone: %v, want ErrNeedsExclusive", err)
	}
	added := func() {
		execAll(t, st, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, confirmed_at, carried_news) values
			('legion-legion-legion-60-architect', 'delivery-60', 'the task', now(), now(), '{"items": [{"issue": "LEGION-1", "audience": "architect"}]}')`)
	}
	if err := firstRead(news, added); !errors.Is(err, treelock.ErrNeedsExclusive) {
		t.Fatalf("the news of LEGION-1 with a delivery of LEGION-60 added after the take: %v, want ErrNeedsExclusive", err)
	}
}

// A fresh agent's entry on an issue copies the credit a standing delivery carries of the issue's
// news onto its record (record.Postgres.BaselineAgentTold), and the delivery may be of a claim of
// another tree. Under the issue's own key alone its first attempt is refused, so the fact runs
// again exclusive; under a scope that names the issue's news, which holds the other tree too, the
// first attempt copies the credit. Control: a guard of the issue's own tree alone
// (treelock.RequireTrees) lets the copy run under the issue's key, and the test fails.
func TestAFreshAgentsCopyOfAnotherTreesStandingCreditHoldsThatTree(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'the entered issue', 'implementing', 1, 1, 'in_progress', 'A', 1),
		('LEGION-60', 'LEGION-60', 'LEGION', 'another root', 'implementing', 1, 1, 'in_progress', 'C', 1)`,
		`insert into design_news_told (issue, audience, versions, opening_owed, told_at) values ('LEGION-1', 'holder', '{"spec": 4}', false, now())`,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, death_charged)
		values ('legion-legion-legion-60-architect', 'legion', 'LEGION-60', 'LEGION-60', 'architect', 1, '', '', 'working', 0, 0, 0, 0, false)`,
		`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, confirmed_at, carried_news) values
		('legion-legion-legion-60-architect', 'delivery-60', 'the task', now(), now(), '{"task": "the task", "items": [{"issue": "LEGION-1",
			"audience": "holder", "step": "spec", "artifact": "doc-1", "from": 4, "to": 5, "generation": 1, "tree_generation": 1}]}')`)
	records := record.NewStore()
	// enter is how many credits the record of agent on the entered issue inherits after its entry
	// under scope, and the first attempt's answer. An attempt after a refusal, which would run
	// exclusive, writes nothing.
	enter := func(scope treelock.Scope, agent string) (int, error) {
		var first error
		tries := 0
		if err := TransactScoped(ctx, st.Pool(), "the entry of "+agent+" on LEGION-1", scope, func(ctx context.Context, tx pgx.Tx) error {
			if tries++; tries > 1 {
				return nil
			}
			first = records.BaselineAgentTold(ctx, tx, "LEGION-1", record.ToldAgent{Name: claim.Agent(agent), Session: "session-" + agent}, "LEGION-1", time.Now())
			return first
		}); err != nil {
			t.Fatal(err)
		}
		var inherited int
		if err := st.Pool().QueryRow(ctx, `select count(*) from design_news_inherited where issue = 'LEGION-1' and audience = 'holder' and agent = $1`,
			agent).Scan(&inherited); err != nil {
			t.Fatal(err)
		}
		return inherited, first
	}
	if inherited, err := enter(treelock.ForIssues("LEGION-1"), "tester"); !errors.Is(err, treelock.ErrNeedsExclusive) || inherited != 0 {
		t.Fatalf("the copy under LEGION-1's key alone answered %v and inherited %d credits, want ErrNeedsExclusive and none", err, inherited)
	}
	news := treelock.Scope{Kind: treelock.KindTrees, Issues: []string{"LEGION-1"}, NewsOfIssues: []string{"LEGION-1"}}
	if inherited, err := enter(news, "reviewer"); err != nil || inherited != 1 {
		t.Fatalf("the copy under a scope naming LEGION-1's news answered %v and inherited %d credits, want it run on the first attempt and LEGION-60's one credit copied", err, inherited)
	}
}
