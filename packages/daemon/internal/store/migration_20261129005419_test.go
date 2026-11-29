package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// designNewsAgentsVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const designNewsAgentsVersion = 20261129005419

// designNewsAgentsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const designNewsAgentsRelease = "the release that keys each holder record of the design news by its agent"

// 20261129005419 keys each holder record of design_news_told by its agent (spec v8 R12 of
// dispatch://INFRA-4113, dispatch://INFRA-5760), on a database the release before wrote, whose
// newest migration is 20261128145838_idle_decline_claim. LEGION-1 stands in reviewing, its holder
// row at version 4 of the spec, and its tester, whose phase is over, holds a delivery confirmed
// with the spec from 4 to 5 whose turn has not ended: a standing credit. LEGION-2 waits in
// awaiting_children with its holder row at version 4, and LEGION-1's architect row stands at 5.
//
// After the migration LEGION-1's row is the record of the reviewer, the agent that holds its phase,
// with the session of the reviewer's claim. The pending item names the tester's agent, and the
// tester has a record equal to the row, with its own claim's session, so the standing credit raises
// the tester's record alone; when the tester's turn ends, the fold raises the tester's row and
// leaves the reviewer's as it was. LEGION-2's row, whose phase no agent holds, names agent "", and
// the architect row names none. The way back, the last paragraph of the migration's header, folds
// each issue's records into one row at the highest version each took, drops the key and the
// columns, and gives design_news_told_in back the shape the release before reads; the roll-forward
// keys the rows again.
//
// The controls: a migration that names the pending item with the phase holder's agent folds the
// tester's credit into the reviewer's record, and one that names no agent leaves the item without
// the tester's; each fails here.
func TestTheDesignNewsMigrationGivesEachHolderRowItsPhaseHoldersAgent(t *testing.T) {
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
	tester, err := claim.NewToken("legion", "LEGION-1", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.NewToken("legion", "LEGION-1", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	exec("seed the issues", `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		children_wait_start, children_wait_task, children_wait_reason, children_wait_since) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'in review', 'reviewing', 1, 'in_progress', 'A', 1, null, null, null, null),
		('LEGION-2', 'LEGION-1', 'LEGION', 'waiting on its children', 'awaiting_children', 1, 'in_progress', 'B', 1,
			'implementing', 'the held task', 'a child is open', now())`)
	for _, seed := range []struct{ token, role, session string }{
		{string(reviewer), "reviewer", "ses-reviewer"}, {string(tester), "tester", "ses-tester"},
	} {
		exec("seed the claim of the "+seed.role, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', 'LEGION-1', 'LEGION-1', $2, 1, $3, '/session.jsonl', 'idle', 0, 0, 0, 0)`, seed.token, seed.role, seed.session)
	}
	exec("seed the told rows", `insert into design_news_told (issue, audience, versions, opening_owed, told_at) values
		('LEGION-1', 'holder', '{"spec": 4}', false, now()), ('LEGION-2', 'holder', '{"spec": 4}', false, now()),
		('LEGION-1', 'architect', '{"spec": 5}', false, now())`)
	const credit = `{"task": "Test it.", "items": [{"issue": "LEGION-1", "audience": "holder", "step": "spec", "artifact": "doc-1",
		"from": 4, "to": 5, "generation": 1, "tree_generation": 1}]}`
	exec("seed the tester's confirmed delivery", `insert into pending_task_deliveries
		(claim_token, delivery_id, task, queued_at, delivered_at, confirmed_at, phase, generation, design_news, carried_news)
		values ($1, 'outbox:7', 'Test it.', now(), now(), now(), 'testing', 1, $2, $2)`, string(tester), credit)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the agents of the design news: %v", err)
	}
	const records = `select issue || '/' || audience || '/' || agent || '/' || session || '/' || (versions ->> 'spec')
		from design_news_told order by issue, audience, agent`
	want := []string{"LEGION-1/architect///5", "LEGION-1/holder/reviewer/ses-reviewer/4", "LEGION-1/holder/tester/ses-tester/4",
		"LEGION-2/holder///4"}
	if got := rowsAsText(t, st, records); !reflect.DeepEqual(got, want) {
		t.Fatalf("the told rows after the migration = %q, want %q: the row is the phase holder's record, the tester's is equal to it, the waiting issue's names no agent and neither does the architect's", got, want)
	}
	const named = `select coalesce(held.news -> 'items' -> 0 ->> 'agent', '') from pending_task_deliveries,
		lateral (values (design_news), (carried_news)) as held (news) order by 1`
	if got := rowsAsText(t, st, named); !reflect.DeepEqual(got, []string{"tester", "tester"}) {
		t.Fatalf("the agents the pending item names = %q, want the tester's in its news and in the copy its prompt carried", got)
	}
	const read = `select agent || '/' || (versions ->> 'spec') from design_news_told_in('LEGION-1')
		where issue = 'LEGION-1' and audience = 'holder' order by agent`
	if got := rowsAsText(t, st, read); !reflect.DeepEqual(got, []string{"reviewer/4", "tester/5"}) {
		t.Fatalf("the records of LEGION-1 as every reader reads them = %q, want the tester's raised by its standing credit and the reviewer's at 4", got)
	}

	claims, err := st.Claims(ctx)
	if err != nil {
		t.Fatalf("read the claims: %v", err)
	}
	ended := false
	for _, held := range claims {
		if held.Token != tester || held.Pending == nil {
			continue
		}
		ran := *held.Pending
		ran.Ran = true
		if err := st.PutDelivery(ctx, tester, ran); err != nil {
			t.Fatalf("end the tester's turn: %v", err)
		}
		ended = true
	}
	if !ended {
		t.Fatal("the tester's claim holds no pending delivery after the migration")
	}
	const stored = `select agent || '/' || (versions ->> 'spec') from design_news_told where issue = 'LEGION-1' and audience = 'holder' order by agent`
	if got := rowsAsText(t, st, stored); !reflect.DeepEqual(got, []string{"reviewer/4", "tester/5"}) {
		t.Fatalf("the rows of LEGION-1 after the tester's turn ended = %q, want the tester's raised to 5 and the reviewer's left at 4", got)
	}

	exec("run the way back", wayBackOf(t, designNewsAgentsVersion, designNewsAgentsRelease))
	const columns = `select count(*)::text from information_schema.columns where table_name = 'design_news_told' and column_name in ('agent', 'session')`
	const version = `select count(*)::text from schema_version where version = 20261129005419`
	if got := append(rowsAsText(t, st, columns), rowsAsText(t, st, version)...); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("after the way back the two columns and the version row = %v, want none", got)
	}
	const folded = `select issue || '/' || audience || '/' || (versions ->> 'spec') from design_news_told order by issue, audience`
	wantFolded := []string{"LEGION-1/architect/5", "LEGION-1/holder/5", "LEGION-2/holder/4"}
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
	wantKeyed := []string{"LEGION-1/architect//5", "LEGION-1/holder/reviewer/5", "LEGION-1/holder/tester/5", "LEGION-2/holder//6"}
	if got := rowsAsText(t, st, keyed); !reflect.DeepEqual(got, wantKeyed) {
		t.Fatalf("the told rows after the roll-forward = %q, want %q", got, wantKeyed)
	}
}
