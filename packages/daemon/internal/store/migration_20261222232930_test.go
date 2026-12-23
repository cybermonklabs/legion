package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// endKeptTaskVersion is 20261222232930_claims_end_kept_task.
const endKeptTaskVersion = 20261222232930

// A claim the release before retired, which kept its phase task for the retry, reads as one whose
// last end kept that task after the upgrade (end_kept_task), and the store's read gives it to the
// machine (supervise.Claim.EndKeptTask), whose build then keeps the task across the restart. A
// claim queued after a launch, which the release before suspended, and a ready claim read false:
// those are the controls. A claim write records the mark and the read gives it back, set and
// cleared. The way back drops the column and leaves every claim as it stands.
func TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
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
	// The store's read of a claim names release_stopped and the delivery's plugin_contract_floor,
	// which the migrations after this one add.
	applyVersion(t, st, claimsReleaseStoppedVersion)
	applyVersion(t, st, deliveryPluginContractFloorVersion)
	for token, want := range map[string]bool{
		"legion-legion-legion-2-implementer": true,
		"legion-legion-legion-2-planner":     false,
		"legion-legion-legion-2-tester":      false,
	} {
		c, found, err := st.ReadClaim(ctx, claim.Token(token))
		if err != nil || !found || c.EndKeptTask != want {
			t.Fatalf("the store reads %s with EndKeptTask %t (found %t, error %v), want %t", token, c.EndKeptTask, found, err, want)
		}
	}

	// A claim write records the mark, and the read gives it back, set and then cleared.
	c := tmuxClaim("legion-LEGION-209-implementer")
	for _, kept := range []bool{true, false} {
		c.EndKeptTask = kept
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		got, found, err := st.ReadClaim(ctx, c.Token)
		if err != nil || !found || got.EndKeptTask != kept {
			t.Fatalf("the claim written with EndKeptTask %t reads %t (found %t, error %v)", kept, got.EndKeptTask, found, err)
		}
	}

	// The ways back run newest first, as a rollback runs them: that of release_stopped, then this one's.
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
		"legion-LEGION-209-implementer " + string(c.State),
		"legion-legion-legion-2-implementer queued",
		"legion-legion-legion-2-planner queued",
		"legion-legion-legion-2-tester ready",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back the claims are %q, want %q", got, want)
	}
}
