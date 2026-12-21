package store

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// designNewsAgentsVersion is the migration that keys holder records by agent.
const designNewsAgentsVersion = 20261201070351

// designNewsAgentsReleaseBeforeVersion is the newest migration in legion-v26.80.1 (84720ebc),
// the release before legion-v26.80.2 added 20261201070351_design_news_agents.
const designNewsAgentsReleaseBeforeVersion = 20261202072700

// designNewsAgentsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const designNewsAgentsRelease = "the release that keys each holder record of the design news by its agent"

// 20261201070351 keys each holder record of design_news_told by its agent, on a database of
// legion-v26.80.1, holding rows as that release writes them. The tree's root
// stands in reviewing, its holder row at version 4 of the spec, and its tester, whose phase is
// over, holds a delivery confirmed with the spec from 4 to 5 whose turn has not ended: a standing
// credit. LEGION-2 waits in awaiting_children with its holder row at version 4, and LEGION-1's
// architect row stands at 5. LEGION-3 stands in accepting with its holder row at version 4, and the
// tree's architect, which holds it there, holds a delivery confirmed with LEGION-3's spec from 4 to
// 5 in the holder form whose turn has not ended.
//
// After the migration LEGION-1's row is the record of the reviewer, the agent that holds its phase,
// with the session of the reviewer's claim. The pending item names the tester's agent, and the
// tester has a record equal to the row, with its own claim's session, so the standing credit raises
// the tester's record alone; when the tester's turn ends, the fold raises the tester's row and
// leaves the reviewer's as it was. LEGION-2's row, whose phase no agent holds, names agent "", and
// the architect row names none. The architect's item names agent "", the record this release reads
// LEGION-3's accepting step's news on (record.DeliveryNewsItem.Agent), and the architect gets no
// holder record, so its standing credit and then its fold raise LEGION-3's own record. The way back,
// highest version each took, drops the key and the columns, and gives design_news_told_in back the
// shape the release before reads; the roll-forward keys the rows again. After st.Migrate applies
// every migration, the test runs only the tree run's way back, then this migration's. The first
// restores the three-argument design_news_current that this block's functions call. All other
// migration versions remain recorded, including the lower-stamped claim backstop and idle
// decline migrations; this is not the guide's full release rollback. Among them stands the
// children holds' release (20261219223719), which took LEGION-2 out of its wait to the step it
// held, implementing, so the roll-forward keys LEGION-2's row by the implementer, the agent that
// holds that phase now.
//
// The controls: a migration that names the pending item with the phase holder's agent folds the
// tester's credit into the reviewer's record, one that names no agent leaves the item without the
// tester's, and one that names the architect's item by its claim's agent writes an architect record
// of LEGION-3 that its credit raises in place of LEGION-3's own; each fails here.
func TestTheDesignNewsMigrationGivesEachHolderRowItsPhaseHoldersAgent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	embedded := make(map[int]bool, len(all))
	for _, migration := range all {
		embedded[migration.Version] = true
	}
	if !embedded[designNewsAgentsReleaseBeforeVersion] {
		t.Fatalf("the embedded migrations hold no legion-v26.80.1 newest migration %d", designNewsAgentsReleaseBeforeVersion)
	}
	// legion-v26.80.1 carries every embedded version through its newest except these.
	// The list is closed: a migration written later takes a later stamp.
	notInRelease := map[int]bool{
		20261121103000: true, 20261128145835: true, 20261128145838: true,
		designNewsAgentsVersion: true,
		20261201072042:          true, 20261201090000: true, 20261201135504: true,
		20261201154351: true, 20261201160224: true,
	}
	for version := range notInRelease {
		if !embedded[version] {
			t.Fatalf("the legion-v26.80.1 exclusion list names %d, which is not an embedded migration", version)
		}
	}
	release := slices.DeleteFunc(slices.Clone(all), func(m migrations.Migration) bool {
		return m.Version > designNewsAgentsReleaseBeforeVersion || notInRelease[m.Version]
	})
	if _, err := st.migrate(ctx, release); err != nil {
		t.Fatalf("migrate through legion-v26.80.1: %v", err)
	}
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	tester, err := claim.NewToken("legion", "LEGION-1", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.NewToken("legion", "LEGION-1", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken("legion", "LEGION-1", claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	exec("seed the issues", `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		children_wait_start, children_wait_task, children_wait_reason, children_wait_since) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'in review', 'reviewing', 1, 'in_progress', 'A', 1, null, null, null, null),
		('LEGION-2', 'LEGION-1', 'LEGION', 'waiting on its children', 'awaiting_children', 1, 'in_progress', 'B', 1,
			'implementing', 'the held task', 'a child is open', now()),
		('LEGION-3', 'LEGION-1', 'LEGION', 'in acceptance', 'accepting', 1, 'in_progress', 'C', 1, null, null, null, null)`)
	for _, seed := range []struct{ token, role, session string }{
		{string(reviewer), "reviewer", "ses-reviewer"}, {string(tester), "tester", "ses-tester"},
		{string(architect), "architect", "ses-architect"},
	} {
		exec("seed the claim of the "+seed.role, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', 'LEGION-1', 'LEGION-1', $2, 1, $3, '/session.jsonl', 'idle', 0, 0, 0, 0)`, seed.token, seed.role, seed.session)
	}
	exec("seed the told rows", `insert into design_news_told (issue, audience, versions, opening_owed, told_at) values
		('LEGION-1', 'holder', '{"spec": 4}', false, now()), ('LEGION-2', 'holder', '{"spec": 4}', false, now()),
		('LEGION-3', 'holder', '{"spec": 4}', false, now()), ('LEGION-1', 'architect', '{"spec": 5}', false, now())`)
	const credit = `{"task": "Test it.", "items": [{"issue": "LEGION-1", "audience": "holder", "step": "spec", "artifact": "doc-1",
		"from": 4, "to": 5, "generation": 1, "tree_generation": 1}]}`
	exec("seed the tester's confirmed delivery", `insert into pending_task_deliveries
		(claim_token, delivery_id, task, queued_at, delivered_at, confirmed_at, phase, generation, design_news, carried_news)
		values ($1, 'outbox:7', 'Test it.', now(), now(), now(), 'testing', 1, $2, $2)`, string(tester), credit)
	const accepting = `{"task": "Accept it.", "items": [{"issue": "LEGION-3", "audience": "holder", "step": "spec", "artifact": "doc-1",
		"from": 4, "to": 5, "generation": 1, "tree_generation": 1}]}`
	exec("seed the architect's confirmed delivery", `insert into pending_task_deliveries
		(claim_token, delivery_id, task, queued_at, delivered_at, confirmed_at, phase, generation, design_news, carried_news)
		values ($1, 'outbox:8', 'Accept it.', now(), now(), now(), 'accepting', 1, $2, $2)`, string(architect), accepting)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the agents of the design news: %v", err)
	}
	const records = `select issue || '/' || audience || '/' || agent || '/' || session || '/' || (versions ->> 'spec')
		from design_news_told order by issue, audience, agent`
	want := []string{"LEGION-1/architect///5", "LEGION-1/holder/reviewer/ses-reviewer/4", "LEGION-1/holder/tester/ses-tester/4",
		"LEGION-2/holder///4", "LEGION-3/holder///4"}
	if got := rowsAsText(t, st, records); !reflect.DeepEqual(got, want) {
		t.Fatalf("the told rows after the migration = %q, want %q: the row is the phase holder's record, the tester's is equal to it, the waiting issue's names no agent and neither does the architect's, and the architect has no holder record", got, want)
	}
	const named = `select delivery_id || '/' || coalesce(held.news -> 'items' -> 0 ->> 'agent', '') from pending_task_deliveries,
		lateral (values (design_news), (carried_news)) as held (news) order by 1`
	if got, want := rowsAsText(t, st, named), []string{"outbox:7/tester", "outbox:7/tester", "outbox:8/", "outbox:8/"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the agents the pending items name = %q, want %q: the tester's in its news and in the copy its prompt carried, and \"\" in the architect's, the record of LEGION-3's accepting step", got, want)
	}
	const read = `select issue || '/' || agent || '/' || (versions ->> 'spec') from design_news_told_in('LEGION-1')
		where issue in ('LEGION-1', 'LEGION-3') and audience = 'holder' order by issue, agent`
	if got, want := rowsAsText(t, st, read), []string{"LEGION-1/reviewer/4", "LEGION-1/tester/5", "LEGION-3//5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the records of LEGION-1 and LEGION-3 as every reader reads them = %q, want %q: the tester's raised by its standing credit, the reviewer's at 4, and LEGION-3's own raised by the architect's", got, want)
	}

	claims, err := everyStoredClaim(ctx, st)
	if err != nil {
		t.Fatalf("read the claims: %v", err)
	}
	ended := map[claim.Token]bool{}
	for _, held := range claims {
		if (held.Token != tester && held.Token != architect) || held.Pending == nil {
			continue
		}
		ran := *held.Pending
		ran.Ran = true
		if err := st.PutDelivery(ctx, held.Token, ran); err != nil {
			t.Fatalf("end the turn of %s: %v", held.Token, err)
		}
		ended[held.Token] = true
	}
	if !ended[tester] || !ended[architect] {
		t.Fatalf("the claims that held a pending delivery after the migration = %v, want the tester's and the architect's", ended)
	}
	const stored = `select issue || '/' || agent || '/' || (versions ->> 'spec') from design_news_told
		where issue in ('LEGION-1', 'LEGION-3') and audience = 'holder' order by issue, agent`
	if got, want := rowsAsText(t, st, stored), []string{"LEGION-1/reviewer/4", "LEGION-1/tester/5", "LEGION-3//5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the rows of LEGION-1 and LEGION-3 after the turns ended = %q, want %q: the tester's raised to 5, the reviewer's left at 4, and LEGION-3's own raised to 5", got, want)
	}

	// The tree run's way back writes the witness that reads issues.linger_until, which the linger
	// removal dropped, so a rollback runs the linger removal's way back before it.
	exec("run the way back of "+noLingerRelease, wayBackOf(t, noLingerVersion, noLingerRelease))
	exec("run the way back of "+treeRunRelease, wayBackOf(t, treeRunVersion, treeRunRelease))
	exec("run the way back", wayBackOf(t, designNewsAgentsVersion, designNewsAgentsRelease))
	// What the way back drops (the last paragraph of the migration's header) is gone: design_news_told's
	// three columns, without which its key (issue, audience, agent) cannot stand; the table
	// design_news_inherited; pending_task_deliveries' two marks and the sequence they are drawn from;
	// each function this migration creates under a name or arguments 20261119203047 gave none; and
	// this migration's version of each of the three reads it replaces, whose result names each row's
	// agent. So is the migration's version row. Each row the query answers names an object that stands.
	const dropped = `select 'column ' || table_name || '.' || column_name from information_schema.columns
		where table_schema = current_schema() and table_name || '.' || column_name in ('design_news_told.agent',
			'design_news_told.session', 'design_news_told.opening_mark', 'pending_task_deliveries.news_mark',
			'pending_task_deliveries.carried_mark')
		union all
		select 'relation ' || relname from pg_class
		where relnamespace = current_schema()::regnamespace and relname in ('design_news_inherited', 'design_news_opening_marks')
		union all
		select 'function ' || signature from unnest(array['design_news_standing()', 'design_news_recipient(text, text, text)',
			'design_news_folded(text, text, text, text, jsonb, timestamptz)', 'design_news_opening_settled(text, text, text, boolean)',
			'design_news_opening_told(text, text, text, integer, bigint)']) signature
		where to_regprocedure(signature) is not null
		union all
		select 'function ' || signature || ' returns ' || pg_get_function_result(to_regprocedure(signature)::oid)
		from unnest(array['design_news_credits(jsonb)', 'design_news_openings(jsonb)', 'design_news_told_in(text)']) signature
		where pg_get_function_result(to_regprocedure(signature)::oid) like '%agent%'
		union all
		select 'version ' || version::text from schema_version where version = 20261201070351
		order by 1`
	if got := rowsAsText(t, st, dropped); len(got) > 0 {
		t.Fatalf("after the way back %q stand, want none: the way back drops each", got)
	}
	const folded = `select issue || '/' || audience || '/' || (versions ->> 'spec') from design_news_told order by issue, audience`
	wantFolded := []string{"LEGION-1/architect/5", "LEGION-1/holder/5", "LEGION-2/holder/4", "LEGION-3/holder/5"}
	if got := rowsAsText(t, st, folded); !reflect.DeepEqual(got, wantFolded) {
		t.Fatalf("the told rows after the way back = %q, want one row for each issue and audience at the highest version its records took", got)
	}
	const before = `select issue || '/' || audience || '/' || (versions ->> 'spec') from design_news_told_in('LEGION-1') order by issue, audience`
	if got := rowsAsText(t, st, before); !reflect.DeepEqual(got, wantFolded) {
		t.Fatalf("design_news_told_in after the way back = %q, want the rows in the shape the release before reads", got)
	}
	exec("fold a credit as the release before does", `select design_news_folded('LEGION-2', 'holder', '[{"step": "spec", "from": 4, "to": 6}]'::jsonb, now())`)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	const keyed = `select issue || '/' || audience || '/' || agent || '/' || (versions ->> 'spec') from design_news_told order by issue, audience, agent`
	wantKeyed := []string{"LEGION-1/architect//5", "LEGION-1/holder/reviewer/5", "LEGION-1/holder/tester/5", "LEGION-2/holder/implementer/6", "LEGION-3/holder//5"}
	if got := rowsAsText(t, st, keyed); !reflect.DeepEqual(got, wantKeyed) {
		t.Fatalf("the told rows after the roll-forward = %q, want %q", got, wantKeyed)
	}
}

// A member that runs no step reads after 20261201070351 as its one row read before it. LEGION-2
// stands at admitted under LEGION-1's gate, open at version 5 of the spec, and its one row took
// version 5 and owes the opening, which the tester's delivery, confirmed with its turn not run,
// carried: the release before reads the row as owing nothing. The upgrade leaves the row under
// agent "", since no agent holds admitted, and gives the tester a record equal to it, which the
// standing credit clears. LEGION-2 is then weighed on both records folded into one
// (record.OwedNews) and is owed nothing, since the mark the upgrade draws for the credit after
// writing the rows ranks the clear above the row. The control, the migration with no mark drawn for
// the pending deliveries, ties the clear with the row at 0, so LEGION-2 owes the opening and fails
// here.
func TestTheDesignNewsMigrationLeavesAMemberThatRunsNoStepOwedWhatItsOneRowOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, designNewsAgentsVersion-1)
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	tester, err := claim.NewToken("legion", "LEGION-2", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	exec("seed the issues", `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'in review', 'reviewing', 1, 'in_progress', 'A', 1),
		('LEGION-2', 'LEGION-1', 'LEGION', 'admitted', 'admitted', 1, 'in_progress', 'B', 1)`)
	exec("seed the tester's claim", `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-1', 'LEGION-2', 'tester', 1, 'ses-tester', '/session.jsonl', 'idle', 0, 0, 0, 0)`, string(tester))
	exec("seed the told row", `insert into design_news_told (issue, audience, versions, opening_owed, opening_seq, told_at)
		values ('LEGION-2', 'holder', '{"spec": 5}', true, 1, now())`)
	const opening = `{"task": "Test it.", "openings": [{"issue": "LEGION-2", "audience": "holder", "seq": 1, "generation": 1,
		"tree_generation": 1}]}`
	exec("seed the tester's confirmed delivery", `insert into pending_task_deliveries
		(claim_token, delivery_id, task, queued_at, delivered_at, confirmed_at, phase, generation, design_news, carried_news)
		values ($1, 'outbox:7', 'Test it.', now(), now(), now(), 'testing', 1, $2, $2)`, string(tester), opening)
	const owedBefore = `select opening_owed::text from design_news_told_in('LEGION-1') where issue = 'LEGION-2' and audience = 'holder'`
	if got := rowsAsText(t, st, owedBefore); !reflect.DeepEqual(got, []string{"false"}) {
		t.Fatalf("the release before reads LEGION-2's row as owing the opening %v, want [false]: the tester's standing credit cleared it", got)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the agents of the design news: %v", err)
	}
	records := record.NewStore()
	var news record.TreeNews
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "doc-1",
			LatestVersion: 5, ApprovedVersion: new(5)}); err != nil {
			return err
		}
		facts, err := record.TreeNewsFacts(ctx, records, tx, nil, "LEGION-1")
		news = record.OwedNews(facts)
		return err
	}); err != nil {
		t.Fatalf("open the gate and read the tree's news: %v", err)
	}
	if got := news.Untold["LEGION-2"]; got != record.UntoldTaken {
		t.Fatalf("LEGION-2 after the migration reads %q, want %q: owed nothing, as its one row read before", got, record.UntoldTaken)
	}
	const read = `select agent || '/' || opening_owed::text || '/' || (opening_mark > 0)::text from design_news_told_in('LEGION-1')
		where issue = 'LEGION-2' and audience = 'holder' order by agent`
	if got, want := rowsAsText(t, st, read), []string{"/true/false", "tester/false/true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("LEGION-2's records after the migration = %q, want %q: the issue's own row owing at 0, and the tester's cleared by its standing credit above 0", got, want)
	}
}
