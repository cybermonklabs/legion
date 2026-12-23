package store

import (
	"context"
	"reflect"
	"testing"
)

const heldForVersion = 20261125223008

func TestTheHeldForMigrationMovesCyberPolicyOutOfTheCauseColumns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, heldForVersion-1)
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
