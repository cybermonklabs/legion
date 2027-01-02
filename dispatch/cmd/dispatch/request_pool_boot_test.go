package main

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

// TestAnUnusableRoleOfRequestsStopsAServerOnlyWhileRowSecurityIsOn: the role owns a table, so row security could not hold a
// request. While row security is off the server logs that and serves.
func TestAnUnusableRoleOfRequestsStopsAServerOnlyWhileRowSecurityIsOn(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("row security on: %t", on), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			migrateSQL(t, database, `create table public.boot_owned (id int)`)
			migrateSQL(t, database, `alter table public.boot_owned owner to `+store.RequestRole)
			if on {
				storetest.TurnRowSecurityOn(t, database)
			}
			process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{})
			line := requestsRunAsOwnerLine
			if on {
				process.WaitExit(t, "its refused start")
				if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
					t.Errorf("Dispatch exited %d, want 1", code)
				}
				line = "dispatch: open the request pool; refusing to start"
			} else {
				process.waitHealthy(t)
			}
			if want := logLine(line).holding("error", "owns 1 relations of schema public"); !process.loggedLine(want) {
				t.Errorf("Dispatch logged no line of %s:\n%s", want, process.Output)
			}
		})
	}
}
