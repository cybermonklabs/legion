package store

import (
	"context"
	"reflect"
	"testing"
)

// heldForVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const heldForVersion = 20261125223008

// storedCauses is the row of token as SQL holds it: failure_cause, pending_cause and held_for.
func storedCauses(t *testing.T, store *Store, token string) []string {
	t.Helper()
	return rowsAsText(t, store, `select row(failure_cause, pending_cause, held_for)::text from claims where token = '`+token+`'`)
}

// 20261125223008 moves `cyber_policy` out of the two cause columns: each becomes `provider_error`,
// a word the release before knows, and that row's held_for holds `cyber_policy`. A row with any
// other cause, provider_error itself and none at all among them, keeps its causes and an empty
// held_for. Migration 20261205174728_release_cyber_policy_holds, above it, clears held_for again
// (migration_20261205174728_test.go), so this test migrates through this version alone.
func TestTheHeldForMigrationMovesCyberPolicyOutOfTheCauseColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, heldForVersion-1)
	// The rows a build of that change could have written before held_for existed, and two any
	// release writes: provider_error itself, and no cause at all.
	seeds := []struct{ token, failureCause, pendingCause, want string }{
		{"legion-LEGION-208-architect", "cyber_policy", "", `(legion-LEGION-208-architect,provider_error,"",cyber_policy)`},
		{"legion-LEGION-209-planner", "", "cyber_policy", `(legion-LEGION-209-planner,"",provider_error,cyber_policy)`},
		{"legion-LEGION-210-implementer", "provider_error", "", `(legion-LEGION-210-implementer,provider_error,"","")`},
		{"legion-LEGION-211-tester", "", "died", `(legion-LEGION-211-tester,"",died,"")`},
	}
	for _, seed := range seeds {
		if _, err := store.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation,
			session, session_file, state, failure, launch_failures, prompt_failures, prompt_retires, uncertain_streak,
			failure_cause, pending_cause)
			values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, '', '', 'failed', 'failed', 0, 0, 0, 0, $2, $3)`,
			seed.token, seed.failureCause, seed.pendingCause); err != nil {
			t.Fatalf("record %s before the migration: %v", seed.token, err)
		}
	}
	const column = `select count(*)::text from information_schema.columns where table_name = 'claims' and column_name = 'held_for'`
	if got := rowsAsText(t, store, column); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the column before the migration = %v, want none", got)
	}

	migrateThrough(t, store, heldForVersion)

	got := rowsAsText(t, store, `select row(token, failure_cause, pending_cause, held_for)::text from claims order by token`)
	var want []string
	for _, seed := range seeds {
		want = append(want, seed.want)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the claims after the migration (token, failure_cause, pending_cause, held_for) = %v, want %v", got, want)
	}
}
