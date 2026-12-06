package main

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheBootStartsTheRuleProjectFill (plan section 12, the fill's row; section 6, "Where" and "The
// pass at each start"): the boot takes the lease rule-project-fill and runs the pass this start
// owes INFRA-7591's copied projects in the background (api.RunRuleProjectFill). On a database no
// full pass has reached, it is the full pass, which turns writing on, walks every table and turns
// reading on. On a database whose copies act, it is the pass at start, and the process answers
// ready on /healthz while that pass holds a batch open, here a batch a table lock refuses until
// the test lets it go.
func TestTheBootStartsTheRuleProjectFill(t *testing.T) {
	t.Parallel()

	t.Run("a_first_boot_runs_the_full_pass", func(t *testing.T) {
		t.Parallel()
		database := storetest.OpenCopiesOff(t)
		// The migration stamps the mark at its own now(), so a full pass waits one
		// store.OwnerLockMarkWindow for an earlier build between its publish and its registration;
		// the test ages it rather than wait an hour.
		if err := storetest.AgeRuleProjectMark(context.Background(), database); err != nil {
			t.Fatal(err)
		}
		process := startDispatchProcess(t, databaseURLOf(t, database))
		process.waitHealthy(t)
		process.awaitLog(t, `msg="dispatch: the rule project fill turned writing on"`)
		process.awaitLog(t, `msg="dispatch: the rule project fill finished a table"`)
		process.awaitLog(t, `msg="dispatch: the rule project fill finished"`, "reading=true", "full=true")
		var writing, reading bool
		if err := database.Pool.QueryRow(context.Background(), `select m.writing, r.reading from rule_project_earlier_mark m, rule_project_reading r`).Scan(&writing, &reading); err != nil {
			t.Fatal(err)
		}
		if !writing || !reading {
			t.Errorf("after the boot's full pass writing is %t and reading %t, want both on", writing, reading)
		}
	})

	t.Run("a_later_boot_runs_the_pass_at_start_while_it_serves", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		// A hand transaction holds user_ask_snooze in share mode, which no boot step writes: the pass
		// at start's batch of that table is refused its row exclusive lock and tries again.
		holder, err := database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		released := false
		t.Cleanup(func() {
			if !released {
				holder.Rollback(context.Background())
			}
		})
		if _, err := holder.Exec(context.Background(), `lock table public.user_ask_snooze in share mode`); err != nil {
			t.Fatal(err)
		}
		process := startDispatchProcess(t, databaseURLOf(t, database))
		process.awaitLog(t, `msg="dispatch: a rule project fill batch was refused a lock"`, "table=user_ask_snooze", "refused=user_ask_snooze", "sqlstate=55P03")
		process.waitHealthy(t)
		if strings.Contains(process.Output.String(), `msg="dispatch: the rule project fill's pass at start finished"`) {
			t.Fatal("the pass at start ended while a batch of it was refused its table's lock")
		}
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		released = true
		process.awaitLog(t, `msg="dispatch: the rule project fill's pass at start finished"`)
		if strings.Contains(process.Output.String(), `msg="dispatch: the rule project fill turned writing on"`) {
			t.Error("a boot on a database whose copies act ran a full pass, where it owes the pass at start")
		}
	})
}
