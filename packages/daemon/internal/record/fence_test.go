package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// fenceSeed is two trees, A and B, each of one issue with a claim and a pull request.
const fenceSeed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
	('A-1', 'A', 'TEST', 'a', 'implementing', 1, 'in_progress', 'A', 1),
	('B-1', 'B', 'TEST', 'b', 'implementing', 1, 'in_progress', 'B', 1);
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
	('claim-a', 'TEST', 'A', 'A-1', 'implementer', 1, 'session-a', '', 'working', 0, 0, 0, 0),
	('claim-b', 'TEST', 'B', 'B-1', 'implementer', 1, 'session-b', '', 'working', 0, 0, 0, 0);
insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts,
	blocked_attempts, check_runs, generation, snapshot, head_counted) values
	('A-1', 'acme/widgets', 1, 'A-1', 'a', now(), '[]', 0, 0, '[]', 1, '', ''),
	('B-1', 'acme/widgets', 2, 'B-1', 'b', now(), '[]', 0, 0, '[]', 1, '', '')`

// fenceWrite is one write of a class under one scope, and whether the fence passes it.
type fenceWrite struct {
	name   string
	scope  *treelock.Scope
	writes []string
	passes bool
}

// writeUnder runs writes in order in a transaction of st, after taking scope where it is set, and
// rolls the transaction back: the error is the first write's, or the take's. The transaction stands
// for the runner's (treelock.Held.MarkRunner, as testpg.Held marks it): the runner would answer the
// fence's refusal by running the write again exclusive, and the test reads the refusal itself.
func writeUnder(ctx context.Context, st *store.Store, scope *treelock.Scope, prepare string, writes ...string) error {
	tx, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	scoped := treelock.WithHeld(ctx, testpg.Project, pgx.ReadCommitted)
	defer treelock.HeldOf(scoped).End()
	treelock.HeldOf(scoped).MarkRunner()
	if prepare != "" {
		if _, err := tx.Exec(ctx, prepare); err != nil {
			return fmt.Errorf("prepare: %w", err)
		}
	}
	if scope != nil {
		if err := treelock.Take(scoped, tx, *scope); err != nil {
			return fmt.Errorf("take: %w", err)
		}
	}
	for _, write := range writes {
		if _, err := tx.Exec(ctx, write); err != nil {
			return err
		}
	}
	return nil
}

// fenceVerdict is "" where err is what the write wants: none where the fence passes it, SQLSTATE
// LGT01 where it refuses it. Otherwise it says what went wrong.
func fenceVerdict(err error, passes bool) string {
	var pgerr *pgconn.PgError
	refused := errors.As(err, &pgerr) && pgerr.Code == "LGT01"
	switch {
	case passes && err != nil:
		return fmt.Sprintf("the fence refused a write it passes: %v", err)
	case !passes && err == nil:
		return "the write went through, and the fence refuses it (LGT01)"
	case !passes && !refused:
		return fmt.Sprintf("the write failed with %v, not the fence's LGT01", err)
	}
	return ""
}

// A transaction that holds tree keys writes the rows of the trees it holds, and the write fence
// refuses (LGT01) a row of any other tree, a row moved from a held tree to another or from another
// to a held one (an update's old row is judged as its new one is), and a row of an exclusive
// table, in each class: tree, issue (by issue and by issue_key), claim and pull request.
// A row of an open table, and an outbox row of a state kind, pass. Under None() no tree is held, so
// a row of A is refused. With nothing taken the fence is unset, and a row of B passes: that is every
// transaction of the daemon until facts take tree scopes. The control drops issues_tree_fence in the
// write's own transaction: the write of B's issue then goes through, and the verdict the test asserts
// fails.
func TestAWriteOutsideTheHeldTreesRefuses(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	if _, err := st.Pool().Exec(ctx, fenceSeed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	trees, none := treelock.ForTrees("A"), treelock.None()
	for _, write := range []fenceWrite{
		{"tree: a row of A", &trees, []string{`update issues set title = 'a.' where key = 'A-1'`}, true},
		{"tree: a row of B", &trees, []string{`update issues set title = 'b.' where key = 'B-1'`}, false},
		{"tree: a new row of B", &trees, []string{`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('B-2', 'B', 'TEST', 'b', 'implementing', 1, 'in_progress', 'B', 1)`}, false},
		{"tree: a row moved from A to B", &trees, []string{`update claims set tree = 'B' where token = 'claim-a'`}, false},
		{"tree: a row moved from B to A", &trees, []string{`update claims set tree = 'A' where token = 'claim-b'`}, false},
		{"issue: a row of A", &trees, []string{`insert into issue_holds (issue, held_at) values ('A-1', now())`}, true},
		{"issue: a row of B", &trees, []string{`insert into issue_holds (issue, held_at) values ('B-1', now())`}, false},
		{"issue: a row moved from A to B", &trees, []string{`insert into issue_holds (issue, held_at) values ('A-1', now())`,
			`update issue_holds set issue = 'B-1' where issue = 'A-1'`}, false},
		{"issue: a row of an issue with no record", &trees, []string{outboxRow("supervise", "C-1")}, false},
		{"issue_key: a row of A", &trees, []string{`insert into experiment_assignments (issue_key, experiment, unit) values ('A-1', 'e', 'tree')`}, true},
		{"issue_key: a row of B", &trees, []string{`insert into experiment_assignments (issue_key, experiment, unit) values ('B-1', 'e', 'tree')`}, false},
		{"owner-plan selection: a row of A", &trees, []string{`insert into experiment_owner_plan_selections (issue_key, generation) values ('A-1', 1)`}, true},
		{"owner-plan selection: a row of B", &trees, []string{`insert into experiment_owner_plan_selections (issue_key, generation) values ('B-1', 1)`}, false},
		{"claim: a row of A", &trees, []string{claimCapability("claim-a")}, true},
		{"claim: a row of B", &trees, []string{claimCapability("claim-b")}, false},
		{"claim: a row moved from A to B", &trees, []string{claimCapability("claim-a"),
			`update claim_capabilities set claim_token = 'claim-b' where claim_token = 'claim-a'`}, false},
		{"pull_request: a row of A", &trees, []string{settledHead(1)}, true},
		{"pull_request: a row of B", &trees, []string{settledHead(2)}, false},
		{"pull_request: a row moved from A to B", &trees, []string{settledHead(1),
			`update pull_request_settled_heads set number = 2 where number = 1`}, false},
		{"pull_request: a row deleted from B", &trees, []string{`delete from pull_requests where number = 2`}, false},
		{"exclusive: a row", &trees, []string{`insert into listener_reports (project, ready_at) values ('TEST', now())`}, false},
		{"project release under a tree scope", &trees, []string{`insert into project_releases (project, started_at, bound_at) values ('test', now(), now())`}, false},
		{"project release without a fence", nil, []string{`insert into project_releases (project, started_at, bound_at) values ('test', now(), now())`}, true},
		{"open: a row", &trees, []string{`insert into processed_events (source, event_id) values ('github', 'e-1')`}, true},
		{"outbox: a state_change row of B", &trees, []string{outboxRow("state_change", "B-1")}, true},
		{"outbox: a supervise row of B", &trees, []string{outboxRow("supervise", "B-1")}, false},
		{"outbox: a supervise row of A", &trees, []string{outboxRow("supervise", "A-1")}, true},
		{"none: a row of A", &none, []string{`insert into issue_holds (issue, held_at) values ('A-1', now())`}, false},
		{"none: a state_admission row", &none, []string{outboxRow("state_admission", "A-1")}, true},
		{"nothing taken: a row of B", nil, []string{`update issues set title = 'b.' where key = 'B-1'`}, true},
		{"nothing taken: an exclusive row", nil, []string{`insert into listener_reports (project, ready_at) values ('TEST', now())`}, true},
	} {
		if verdict := fenceVerdict(writeUnder(ctx, st, write.scope, "", write.writes...), write.passes); verdict != "" {
			t.Errorf("%s: %s", write.name, verdict)
		}
	}

	if err := writeUnder(ctx, st, &trees, `drop trigger issues_tree_fence on issues`, `update issues set title = 'b.' where key = 'B-1'`); err != nil {
		t.Fatalf("control: write B's issue with issues_tree_fence dropped: %v", err)
	}
}

func TestTruncatingAFencedTableNeedsTheExclusiveBarrier(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	if _, err := st.Pool().Exec(ctx, fenceSeed+`;
		insert into issue_holds (issue, held_at) values ('A-1', now()), ('B-1', now())`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	trees, none, exclusive := treelock.ForTrees("A"), treelock.None(), treelock.Exclusive()
	for _, tc := range []struct {
		name   string
		scope  *treelock.Scope
		passes bool
	}{
		{"held tree A", &trees, false},
		{"no held tree", &none, false},
		{"exclusive barrier", &exclusive, true},
		{"nothing taken", nil, true},
	} {
		if verdict := fenceVerdict(writeUnder(ctx, st, tc.scope, "", `truncate issue_holds`), tc.passes); verdict != "" {
			t.Errorf("truncate issue_holds with %s: %s", tc.name, verdict)
		}
	}
}

func TestReviewFactWritesAndCascadesRespectThePullRequestFence(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	if _, err := st.Pool().Exec(ctx, fenceSeed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	a, exclusive := treelock.ForTrees("A"), treelock.Exclusive()
	const rename = `update pull_requests set repo = 'acme/renamed' where number = 1`
	const remove = `delete from pull_requests where number = 1`
	const truncate = `truncate pull_request_reviews`
	for _, tc := range []cascadeWrite{
		{name: "control: insert B without the row fence", scope: a,
			prepare: `drop trigger pull_request_reviews_tree_fence on pull_request_reviews`, write: reviewFactRow(2), passes: true},
		{name: "control: truncate without the truncate fence", scope: a,
			prepare: reviewFactRow(1) + "; drop trigger pull_request_reviews_truncate_fence on pull_request_reviews", write: truncate, passes: true},
		{name: "insert A", scope: a, write: reviewFactRow(1), passes: true},
		{name: "insert B", scope: a, write: reviewFactRow(2), refuser: "pull_request_reviews"},
		{name: "move a fact from A to B", scope: a, prepare: reviewFactRow(1),
			write: `update pull_request_reviews set number = 2 where number = 1`, refuser: "pull_request_reviews"},
		{name: "move a fact from B to A", scope: a, prepare: reviewFactRow(2),
			write: `update pull_request_reviews set number = 1 where number = 2`, refuser: "pull_request_reviews"},
		{name: "delete B's fact directly", scope: a, prepare: reviewFactRow(2),
			write: `delete from pull_request_reviews where number = 2`, refuser: "pull_request_reviews"},
		{name: "delete A's pull request and cascade to its fact", scope: a, prepare: reviewFactRow(1), write: remove, passes: true},
		{name: "delete B's pull request", scope: a, prepare: reviewFactRow(2),
			write: `delete from pull_requests where number = 2`, refuser: "pull_requests"},
		{name: "rename A under a tree scope", scope: a, prepare: reviewFactRow(1), write: rename, refuser: "pull_request_reviews"},
		{name: "rename A under the exclusive barrier", scope: exclusive, prepare: reviewFactRow(1), write: rename, passes: true},
		{name: "truncate under a tree scope", scope: a, prepare: reviewFactRow(1), write: truncate, refuser: "pull_request_reviews"},
		{name: "truncate under the exclusive barrier", scope: exclusive, prepare: reviewFactRow(1), write: truncate, passes: true},
	} {
		if verdict := cascadeVerdict(writeUnder(ctx, st, &tc.scope, tc.prepare, tc.write), tc); verdict != "" {
			t.Errorf("%s: %s", tc.name, verdict)
		}
	}
}

func TestReviewFactFencesReturnAfterADeepRollback(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	const treeFenceVersion = 20261222035058
	wayBack, err := migrations.WayBack(treeFenceVersion)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, fenceSeed+"; "+reviewFactRow(1)); err != nil {
		t.Fatalf("seed: %v", err)
	}
	reviewWayBack, err := migrations.WayBack(migrations.PullRequestReviews)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, strings.ReplaceAll(reviewWayBack, "<PROJECT>", "TEST")); err != nil {
		t.Fatalf("roll back the project's review facts: %v", err)
	}
	for range 2 {
		// The first call removes the newer schema; the second finds it already absent.
		if _, err := st.Pool().Exec(ctx, wayBack); err != nil {
			t.Fatalf("roll back the tree fences: %v", err)
		}
	}
	var tableExists bool
	var versions int
	var seen int64
	if err := st.Pool().QueryRow(ctx, `select to_regclass('pull_request_reviews') is not null,
		(select count(*) from schema_version where version in ($1, $2)),
		(select review_seen from pull_requests where repo = 'acme/widgets' and number = 1)`,
		treeFenceVersion, migrations.PullRequestReviews).Scan(&tableExists, &versions, &seen); err != nil {
		t.Fatalf("read the schema and pull request after rollback: %v", err)
	}
	if tableExists || versions != 0 || seen != 17 {
		t.Fatalf("after rollback: review table present=%t, migration stamps=%d, saved review=%d; want no table or stamps and review 17",
			tableExists, versions, seen)
	}
	if applied, err := st.Migrate(ctx); err != nil || applied != 2 {
		t.Fatalf("roll forward tree fences and review facts = %d migrations, %v; want two", applied, err)
	}
	if _, err := st.Pool().Exec(ctx, reviewFactRow(1)); err != nil {
		t.Fatalf("seed the recreated review table: %v", err)
	}
	a := treelock.ForTrees("A")
	const truncate = `truncate pull_request_reviews`
	for _, write := range []string{reviewFactRow(2), truncate} {
		if verdict := fenceVerdict(writeUnder(ctx, st, &a, "", write), false); verdict != "" {
			t.Errorf("after roll-forward, %s: %s", write, verdict)
		}
	}
}

func reviewFactRow(number int) string {
	return fmt.Sprintf(`insert into pull_request_reviews
		(repo, number, review_id, author, state, commit_id, body, recorded_at, can_write, dismissed)
		values ('acme/widgets', %d, 17, 'maintainer', 'approved', 'h', '', now(), true, false)`, number)
}

func TestCoreRowsFollowTheirIssueAndProjectTablesStayOpen(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	if _, err := st.Pool().Exec(ctx, fenceSeed+`;
		insert into core_obligation_tables (core, project, state) values ('workflow', 'TEST', '{}')`); err != nil {
		t.Fatalf("seed issues and obligation table: %v", err)
	}
	scope := treelock.ForTrees("A")
	for _, row := range []struct{ name, insert string }{
		{"core_subjects", `insert into core_subjects values ('workflow', '%s', 0, 0)`},
		{"core_events", `insert into core_events (core, subject, key, at, source_at, effects) values ('workflow', '%s', 'report', 0, 0, '[]')`},
		{"core_effects", `insert into core_effects values ('workflow', '%s', 1, 'start', '{}')`},
		{"core_live_obligations", `insert into core_live_obligations values ('workflow', 'TEST', '%s', 1, 'step', 'ref', 1)`},
		{"core_start_errors", `insert into core_start_errors (project, issue, generation, owed_effect, last_error) values ('TEST', '%s', 1, 1, 'refused')`},
		{"core_point", outboxRow("core_point", "%s")},
		{"core_outage", outboxRow("core_outage", "%s")},
	} {
		for _, issue := range []string{"A-1", "B-1"} {
			if verdict := fenceVerdict(writeUnder(ctx, st, &scope, "", fmt.Sprintf(row.insert, issue)), issue == "A-1"); verdict != "" {
				t.Errorf("%s on %s under tree A: %s", row.name, issue, verdict)
			}
		}
	}
	// Take the project row lock before recording the origin, as the composed apply does.
	if err := writeUnder(ctx, st, &scope, "",
		`update core_obligation_tables set now = 1 where core = 'workflow' and project = 'TEST'`,
		`insert into core_outage_origins values ('workflow', 'TEST', 1, 'B-1')`); err != nil {
		t.Fatalf("write the project row and an outage origin in another tree: %v", err)
	}
}

// cascadeSeed adds, to fenceSeed's trees, a capability of each claim and a hold of each issue
// (each a child row whose foreign key cascades from its parent), design news A-1's holder was told
// and a delivery inherited (design_news_inherited cascades from design_news_told, which cascades
// from issues: two levels), a settled head of A's pull request (its key cascades on the pull
// request's update and delete), issue A-2 of tree A holding a slot (a row of the exclusive class
// that cascades from its issue), an outbox row of C-1, an issue with no record (the outbox has no
// key to issues), and a plan of Z-9, an issue with no record: plan_steps cascades from plan_tasks,
// which cascades from issue_plans, which has no key to issues, so the chain never reaches the row
// that names a tree.
const cascadeSeed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
	('A-2', 'A', 'TEST', 'a', 'implementing', 1, 'in_progress', 'A', 1);
insert into slots (issue, index, admitted_at) values ('A-2', 0, now());
insert into experiment_owner_plan_selections (issue_key, generation) values ('A-1', 1);
insert into claim_capabilities (claim_token, generation, incarnation, locator, measured_at, reported_at, report) values
	('claim-a', 1, 'i', '{}', now(), now(), '{}'), ('claim-b', 1, 'i', '{}', now(), now(), '{}');
insert into issue_holds (issue, held_at) values ('A-1', now()), ('B-1', now());
insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at) values ('claim-a', 'd-1', 't', now());
insert into design_news_told (issue, audience, agent) values ('A-1', 'holder', 'agent-a');
insert into design_news_inherited (issue, audience, agent, claim_token, confirmed_at, carried)
	values ('A-1', 'holder', 'agent-a', 'claim-a', now(), '{}');
insert into pull_request_settled_heads (kind, position, head, fence, repo, number)
	values ('pull_request', 0, 'h', '{}', 'acme/widgets', 1);
insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('supervise', 'C-1', '{}', 0, now(), '');
insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
	values ('Z-9', 1, 1, 'owner', 'plan', 'architect', now());
insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
	values ('Z-9', 1, 't1', 1, 'one', 'waiting'), ('Z-9', 1, 't2', 1, 'two', 'waiting');
insert into plan_steps (issue, generation, task, position, role, type) values ('Z-9', 1, 't2', 1, 'implementer', 'work')`

// orphanTable is a scratch table of the issue class whose cascading key to issues is added NOT
// VALID over a row of an issue with no record: a key that never checked its rows.
const orphanTable = `create table fence_orphans (issue text not null);
insert into fence_orphans (issue) values ('C-1');
alter table fence_orphans add foreign key (issue) references issues (key) on delete cascade not valid;
create trigger fence_orphans_tree_fence after insert or update or delete on fence_orphans
	for each row execute function legion_tree_fence('issue', 'issue')`

// cycleTables are two scratch tables of the issue class whose cascading keys name each other, with
// an orphan row of an issue with no record in each: a cycle the cascade check must not walk round.
const cycleTables = `create table fence_cycle_a (issue text not null primary key);
create table fence_cycle_b (issue text not null primary key);
insert into fence_cycle_a (issue) values ('Z-7');
insert into fence_cycle_b (issue) values ('Z-7');
alter table fence_cycle_a add foreign key (issue) references fence_cycle_b (issue) on delete cascade;
alter table fence_cycle_b add foreign key (issue) references fence_cycle_a (issue) on delete cascade;
create trigger fence_cycle_a_tree_fence after insert or update or delete on fence_cycle_a
	for each row execute function legion_tree_fence('issue', 'issue');
create trigger fence_cycle_b_tree_fence after insert or update or delete on fence_cycle_b
	for each row execute function legion_tree_fence('issue', 'issue')`

// argumentTables plants a scratch chain below issue A-1. The middle table's key cascades from
// issues, and the leaf's key cascades from that middle column. The leaf passes only if the middle
// trigger guards the same column. A text trim of the rendered trigger arguments can change a name
// that ends in 0 or a backslash.
func argumentTables(column string) string {
	quoted := `"` + column + `"`
	return `create table fence_arg_mid (` + quoted + ` text not null primary key references issues (key) on delete cascade);
insert into fence_arg_mid values ('A-1');
create table fence_arg_leaf (issue text not null references fence_arg_mid (` + quoted + `) on delete cascade);
insert into fence_arg_leaf values ('A-1');
create trigger fence_arg_mid_tree_fence after insert or update or delete on fence_arg_mid
	for each row execute function legion_tree_fence('issue', '` + column + `');
create trigger fence_arg_leaf_tree_fence after insert or update or delete on fence_arg_leaf
	for each row execute function legion_tree_fence('issue', 'issue')`
}

// otherColumnTables plants below issue A-1 a scratch chain whose middle table has two columns
// that each cascade from issues, col1 and col10, and a trigger that judges col10 alone, while
// fence_arg_leaf's key cascades from col1: fence_arg_mid's trigger does not hold the issue class
// over the column the leaf's key maps onto, so the leaf's row is refused. A trim of the rendered
// arguments read the trigger's col10 as col1.
const otherColumnTables = `create table fence_arg_mid (col1 text not null unique references issues (key) on delete cascade,
	col10 text not null references issues (key) on delete cascade);
insert into fence_arg_mid values ('A-1', 'A-1');
create table fence_arg_leaf (issue text not null references fence_arg_mid (col1) on delete cascade);
insert into fence_arg_leaf values ('A-1');
create trigger fence_arg_mid_tree_fence after insert or update or delete on fence_arg_mid
	for each row execute function legion_tree_fence('issue', 'col10');
create trigger fence_arg_leaf_tree_fence after insert or update or delete on fence_arg_leaf
	for each row execute function legion_tree_fence('issue', 'issue')`

// cascadeWrite is a delete under one scope and whether it passes. The refuser is the table whose
// trigger must refuse the normal write, or the control when the normal write passes.
type cascadeWrite struct {
	name    string
	scope   treelock.Scope
	prepare string
	write   string
	refuser string
	passes  bool
}

// cascadeVerdict is fenceVerdict, and where the write is refused, that the refusal is the
// refuser table's trigger's.
func cascadeVerdict(err error, write cascadeWrite) string {
	if verdict := fenceVerdict(err, write.passes); verdict != "" || write.passes {
		return verdict
	}
	if on := " on " + write.refuser + " "; !strings.Contains(err.Error(), on) {
		return fmt.Sprintf("refused by another table's trigger than %s's: %v", write.refuser, err)
	}
	return ""
}

// A delete of an issue or a claim of a held tree passes with the rows its foreign keys cascade to,
// one level or two: their triggers run after their parent is gone, and a row whose tree the
// trigger cannot find passes where a validated, immediate ON DELETE CASCADE key over its class
// columns leads to the class's parent (issues, claims or pull_requests) or to a fenced table whose
// own rows pass the same way (legion_fence_cascades), because the parent row's own trigger judged
// it in the same statement. So the same delete under a scope that does not hold the parent's tree
// is refused, on the parent's trigger. A slot that cascades from its issue is of the exclusive
// class and is refused. An outbox row of an issue with no record is refused: the outbox has no key
// to issues. A plan task or a plan step of an issue with no record is refused, under a tree scope
// and under None(): its chain of keys ends at issue_plans, which has no key to issues, so no row
// on the chain names a tree. An orphan of a key added NOT VALID is refused on its own delete. A
// rename of A's pull request is refused on its settled head, whose key cascades the update: the
// head's old row names a pull request the rename has moved, and the rule takes deletes only, so a
// rename under a tree scope falls back to exclusive (the rename pass runs exclusive). A chain
// through a fenced table passes only where that table's trigger holds the class over exactly the
// columns the key maps onto: one whose column ends in 0 or a backslash passes, and one onto col1
// of a table whose trigger judges col10 is refused on the leaf.
func TestADeleteThatCascadesFromAHeldParentPasses(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	if _, err := st.Pool().Exec(ctx, fenceSeed+";\n"+cascadeSeed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	a, b, none := treelock.ForTrees("A"), treelock.ForTrees("B"), treelock.None()
	writes := []cascadeWrite{
		{name: "a claim of A, under A", scope: a, write: `delete from claims where token = 'claim-a'`, refuser: "pending_task_deliveries", passes: true},
		{name: "an issue of A, its design news two levels down, under A", scope: a, write: `delete from issues where key = 'A-1'`, refuser: "design_news_inherited", passes: true},
		{name: "a pull request of A, under A", scope: a, write: `delete from pull_requests where number = 1`, refuser: "pull_request_settled_heads", passes: true},
		{name: "a claim of A, under B", scope: b, write: `delete from claims where token = 'claim-a'`, refuser: "claims"},
		{name: "an issue of A, under B", scope: b, write: `delete from issues where key = 'A-1'`, refuser: "issues"},
		{name: "an issue of A holding a slot, under A", scope: a, write: `delete from issues where key = 'A-2'`, refuser: "slots"},
		{name: "an outbox row of an issue with no record, under A", scope: a, write: `delete from outbox where issue = 'C-1'`, refuser: "outbox"},
		{name: "a plan task of an issue with no record, under A", scope: a, write: `delete from plan_tasks where issue = 'Z-9' and task = 't1'`, refuser: "plan_tasks"},
		{name: "a plan step of an issue with no record, under A", scope: a, write: `delete from plan_steps where issue = 'Z-9'`, refuser: "plan_steps"},
		{name: "a plan step of an issue with no record, under None()", scope: none, write: `delete from plan_steps where issue = 'Z-9'`, refuser: "plan_steps"},
		{name: "an orphan of a key added NOT VALID, under A", scope: a, prepare: orphanTable, write: `delete from fence_orphans`, refuser: "fence_orphans"},
		{name: "an orphan of a cycle of cascading keys, under A", scope: a, prepare: cycleTables, write: `delete from fence_cycle_a`, refuser: "fence_cycle_a"},
		{name: "an issue of A, through a fenced table whose column ends in 0, under A", scope: a, prepare: argumentTables("col10"), write: `delete from issues where key = 'A-1'`, refuser: "fence_arg_leaf", passes: true},
		{name: "an issue of A, through a fenced table whose column ends in a backslash, under A", scope: a, prepare: argumentTables(`col\`), write: `delete from issues where key = 'A-1'`, refuser: "fence_arg_leaf", passes: true},
		{name: "an issue of A, through a key onto a column its fenced table's trigger does not judge, under A", scope: a, prepare: otherColumnTables, write: `delete from issues where key = 'A-1'`, refuser: "fence_arg_leaf"},
		{name: "a pull request of A renamed, under A", scope: a, write: `update pull_requests set repo = 'acme/gadgets' where number = 1`, refuser: "pull_request_settled_heads"},
	}
	for _, write := range writes {
		if verdict := cascadeVerdict(writeUnder(ctx, st, &write.scope, write.prepare, write.write), write); verdict != "" {
			t.Errorf("%s: %s", write.name, verdict)
		}
	}

	// Let the other tables through so a different child cannot satisfy the control.
	const refuseCascade = `create or replace function legion_fence_cascades(relid oid, kind text, columns text[], seen oid[] default '{}')
		returns boolean language sql stable as 'select relid <> ''%s''::regclass'`
	for _, write := range writes {
		if !write.passes {
			continue
		}
		prepare := fmt.Sprintf(refuseCascade, write.refuser)
		if write.prepare != "" {
			prepare = write.prepare + ";\n" + prepare
		}
		err := writeUnder(ctx, st, &write.scope, prepare, write.write)
		write.passes = false
		if verdict := cascadeVerdict(err, write); verdict != "" {
			t.Errorf("control: %s: %s", write.name, verdict)
		}
	}
}

func claimCapability(token string) string {
	return `insert into claim_capabilities (claim_token, generation, incarnation, locator, measured_at, reported_at, report)
		values ('` + token + `', 1, 'i', '{}', now(), now(), '{}')`
}

func settledHead(number int) string {
	return fmt.Sprintf(`insert into pull_request_settled_heads (kind, position, head, fence, repo, number)
		values ('pull_request', 0, 'h', '{}', 'acme/widgets', %d)`, number)
}

func outboxRow(kind, issue string) string {
	return `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('` + kind + `', '` + issue + `', '{}', 0, now(), '')`
}

// openTables are the store's tables that no write fence trigger holds, each with the reason a write
// of any tree may write them: none holds a row of one tree's state.
var openTables = map[string]string{
	"processed_events":            "the intake's mark of each event it applied, by source and event id",
	"dispatch_issues":             "the copy of Dispatch's issues and their blockers that a Dispatch read writes; the daemon's own record of an issue is issues'",
	"dispatch_claims":             "the copy of Dispatch's claims, by issue key, that a Dispatch read writes",
	"github_rate_installations":   "the GitHub App installations a token_command released, by installation id, which each daemon on the database writes and its rate messages read",
	"blocker_merge_reads":         "the evidence a blocker's Dispatch and GitHub reads write, by project and blocker; the daemon's own record of an issue is issues'",
	"intake_failures":             "a consumer's messages that failed, by consumer and stream sequence",
	"state_publication":           "the project's last published state event, one row a project",
	"state_published":             "the highest state sequence the outbox has published, one row a project, raised as the state lane finishes its rows",
	"admission_rank":              "admission's rank decision, one row a project, which each write keeps by its version (M6)",
	"schema_version":              "the migrator's record of the migrations it applied",
	"consumer_positions":          "each consumer's stream position, one row a consumer",
	"intake_consumers":            "logical consumer names and their provisioning revisions",
	"core_obligation_tables":      "the composed workflow's project row, locked before loading or carrying obligations",
	"core_outage_origins":         "the originating issue of a project outage, serialized by the project obligation row's lock",
	"kept_pull_request_facts":     "intake stores a fact under the pull request identity lock before its issue may be known",
	"agent_conversations":         "the answer loop's per-session conversation records",
	"answer_questions":            "the answer loop's independently claimed question deliveries",
	"answer_tool_calls":           "the answer loop's per-question tool-call log",
	"answer_spend":                "the answer loop's project-wide daily model spend",
	"legacy_agent_waits_migrated": "the migration's rollback record, not read or written by facts",
	"phase_completed_at_backfill": "the migration's rollback record, not read or written by facts",
}

// Every table has both write-fence triggers or is listed in openTables. The read check uses
// the row triggers to know which tables hold tree state. The controls add a table without a
// trigger or drop a trigger from a fenced table.
func TestEveryTableCarriesTheWriteFenceOrIsOpenWithAReason(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	rows, err := st.Pool().Query(t.Context(), `select c.relname::text,
		  exists (select 1 from pg_trigger t join pg_proc p on p.oid = t.tgfoid
		    where t.tgrelid = c.oid and t.tgname = c.relname || '_tree_fence' and p.proname = 'legion_tree_fence'),
		  exists (select 1 from pg_trigger t join pg_proc p on p.oid = t.tgfoid
		    where t.tgrelid = c.oid and t.tgname = c.relname || '_truncate_fence' and p.proname = 'legion_tree_fence'
		      and t.tgtype = 34) -- BEFORE (2) | TRUNCATE (32); no FOR EACH ROW (1)
		from pg_class c where c.relnamespace = current_schema()::regnamespace and c.relkind in ('r', 'p')
		order by 1`)
	if err != nil {
		t.Fatalf("list the tables and their fence triggers: %v", err)
	}
	type tableFence struct {
		Table         string
		Row, Truncate bool
	}
	tables, err := pgx.CollectRows(rows, pgx.RowToStructByPos[tableFence])
	if err != nil {
		t.Fatalf("read the tables and their fence triggers: %v", err)
	}
	for _, table := range tables {
		if _, open := openTables[table.Table]; open {
			if table.Row || table.Truncate {
				t.Errorf("openTables names %s, which has a fence trigger", table.Table)
			}
			continue
		}
		if !table.Row {
			t.Errorf("table %s has no %s_tree_fence trigger and openTables gives no reason it may stay open", table.Table, table.Table)
		}
		if !table.Truncate {
			t.Errorf("table %s has no %s_truncate_fence BEFORE TRUNCATE trigger", table.Table, table.Table)
		}
	}
	for table, reason := range openTables {
		if !slices.ContainsFunc(tables, func(fence tableFence) bool { return fence.Table == table }) {
			t.Errorf("openTables names %s (%s), which is not a table of the store", table, reason)
		}
	}
}
