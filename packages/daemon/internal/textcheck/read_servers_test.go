package textcheck

import (
	"strings"
	"testing"
)

// serverStartsExempt names the functions that start a Postgres server no test's cost is measured
// on, by file and function, each with why.
var serverStartsExempt = map[string]string{
	"internal/launcher/testpg.go ensureTestPG": "the launcher's own ensure of the pod's test server, a step of the legion binary, which " +
		"links no testdbcost; a test that has the script serve a real server reads that server itself (newPGDiskRig)",
	"internal/launcher/testpg.go checkTestPGDisk": "the launcher's own disk check, whose reset starts a new cluster for the pod: a step of " +
		"the legion binary, which links no testdbcost; a test that runs it does so on the server newPGDiskRig started and reads",
	"internal/launcher/testpg.go CheckTestPostgres": "the image probe's check of the pod's test server (legion probe-image --test-postgres), " +
		"a command of the legion binary, which links no testdbcost; its test runs it on a stand-in legion-testpg " +
		"(TestCheckTestPostgresRunsEveryStepAndStopsTheServer)",
	"internal/launcher/testpg_test.go TestTheGuardForgetsAChildOnceItsWaitHasRead": "runs ensure on the stand-in legion-testpg that " +
		"stubTestPG puts on PATH, a shell script that appends a line to a file and starts no server",
	"internal/launcher/testpg_test.go TestATestDatabaseRunThatHangsIsBounded": "runs ensure on a stand-in legion-testpg the test writes, " +
		"a shell script that only sleeps and starts no server",
}

// Every Postgres server a test starts itself is read: its checkpoint counters once after it starts
// and once before it stops (testdb.ServerReading, phase "before" and then "after"), so the reader
// puts a test's checkpoints on the server the test ran them on, never on the CI service a job's
// variables name. A function starts a server where it runs postgres, or pg_ctl with start, or
// legion-testpg (the worker image's script) with ensure, start or reset, by its own exec or by a
// run of the launcher's runner (a testPGRun whose command is one of those, or a call of a builder
// of one such as ensureRun), or starts a container of a Postgres image (Postgres16Image); it
// records two ServerReading calls, with both phases. A function that starts a server no test
// measures, the launcher's own and a test's run of a stand-in script, is listed in
// serverStartsExempt, as is one that only runs initdb.
func TestEveryServerATestStartsIsRead(t *testing.T) {
	t.Parallel()
	inventory, err := databaseWork()
	if err != nil {
		t.Fatalf("read the module's Go files: %v", err)
	}
	if offences := inventory.unreadServers; len(offences) > 0 {
		t.Fatalf("%d functions start a Postgres server and do not read it:\n\t%s\n"+
			"read its counters with testdb.ServerReading(t, dsn, \"before\") once it takes a connection and with \"after\" before it stops (packages/envoy/testdbcost)",
			len(offences), strings.Join(offences, "\n\t"))
	}
}
