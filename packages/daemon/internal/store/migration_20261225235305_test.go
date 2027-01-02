package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

const endKeptTaskVersion = 20261225235305

func TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seeded := func() *Store {
		st := emptyStore(t)
		migrateThrough(t, st, claimsOverVersion-1)
		execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-2', 'LEGION-2', 'LEGION', 'a root at work', 'implementing', 1, 'in_progress', 'B', 1)`)
		execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, session, session_file, locator,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select token, 'legion', 'LEGION-2', 'LEGION-2', role, 1, state, 'ses_' || token, 'ses_' || token || '.jsonl',
			case when state = 'ready' then jsonb_build_object('runtime', 'tmux', 'claim', token, 'incarnation', '31001:900001',
				'tmux', jsonb_build_object('window', '@3', 'pane', '%41')) end, 0, 0, 0, 0
		from (values ('legion-legion-legion-2-implementer', 'implementer', 'retired'),
			('legion-legion-legion-2-planner', 'planner', 'queued'),
			('legion-legion-legion-2-tester', 'tester', 'ready')) seed(token, role, state)`)
		return st
	}
	st := seeded()

	migrateThrough(t, st, endKeptTaskVersion)

	const marks = `select token || ' ' || state || ' ' || (case when end_kept_task then 'kept' else 'retires' end)
		from claims order by token`
	if got, want := rowsAsText(t, st, marks), []string{
		"legion-legion-legion-2-implementer queued kept",
		"legion-legion-legion-2-planner queued retires",
		"legion-legion-legion-2-tester ready retires",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the claims are %q, want %q", got, want)
	}
	current := seeded()
	if _, err := current.Migrate(ctx); err != nil {
		t.Fatalf("migrate the same claims to the newest schema: %v", err)
	}
	for token, want := range map[string]bool{
		"legion-legion-legion-2-implementer": true,
		"legion-legion-legion-2-planner":     false,
		"legion-legion-legion-2-tester":      false,
	} {
		c, found, err := current.ReadClaim(ctx, claim.Token(token))
		if err != nil || !found || c.EndKeptTask != want {
			t.Fatalf("the store reads %s with EndKeptTask %t (found %t, error %v), want %t", token, c.EndKeptTask, found, err, want)
		}
	}

	c := tmuxClaim("legion-LEGION-209-implementer")
	for _, kept := range []bool{true, false} {
		c.EndKeptTask = kept
		if _, err := current.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		got, found, err := current.ReadClaim(ctx, c.Token)
		if err != nil || !found || got.EndKeptTask != kept {
			t.Fatalf("the claim written with EndKeptTask %t reads %t (found %t, error %v)", kept, got.EndKeptTask, found, err)
		}
	}

	execAll(t, st, `insert into claims (token, project, tree, issue, role, generation, state, session, session_file,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, end_kept_task) values
		('legion-LEGION-209-implementer', 'legion', 'LEGION-208', 'LEGION-209', 'implementer', 4, 'idle', 'ses_implementer', '', 0, 0, 0, 0, false)`)
	applyVersion(t, st, claimsReleaseStoppedVersion)
	if err := runWayBack(t, st, wayBackOf(t, claimsReleaseStoppedVersion, "the project release's stop mark")); err != nil {
		t.Fatalf("run the way back of %d: %v", claimsReleaseStoppedVersion, err)
	}
	if err := runWayBack(t, st, wayBackOf(t, endKeptTaskVersion, "the end's kept task")); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if left := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_name = 'claims' and column_name = 'end_kept_task'`); len(left) != 0 {
		t.Fatalf("after the way back the claims table still has the column %q", left)
	}
	if got, want := rowsAsText(t, st, `select token || ' ' || state from claims order by token`), []string{
		"legion-LEGION-209-implementer idle",
		"legion-legion-legion-2-implementer queued",
		"legion-legion-legion-2-planner queued",
		"legion-legion-legion-2-tester ready",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back the claims are %q, want %q", got, want)
	}
}
