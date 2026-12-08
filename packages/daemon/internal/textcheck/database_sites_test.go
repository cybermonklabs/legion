package textcheck

import (
	"slices"
	"strings"
	"testing"
)

// databaseSitesExempt names the functions of the daemon's own code whose database sites record no
// span, by file and function, each with why: the daemon's code links no testdbcost, whose init
// writes a test binary's lines and sets the migrationtime observer, so a site there is one no test
// binary runs against a server. A function of test code is refused the listing (judgeSites).
var databaseSitesExempt = map[string]string{
	"internal/launcher/testpg.go CheckTestPostgres": "the image probe's check of the pod's test server (legion probe-image --test-postgres), " +
		"a command of the legion binary, which links no testdbcost: it makes and drops a probe database in a probe pod, and no test " +
		"binary runs it against a server (TestCheckTestPostgresRunsEveryStepAndStopsTheServer runs it on a stand-in psql)",
}

// Every database a Go file of this module creates is timed: a string literal that opens a
// database's creation is a site, and the function holding it records a testdbcost.Start span of
// kind "create" for each such site it holds, so a function that makes two databases records two
// spans (ompsessions' prepareLeftServer). A function whose body only returns a statement built
// from such a literal is a builder, and each call of it is a site of its caller's. The check reads
// every Go file of the module, tests included, so a new helper written without its span, or an
// edit that drops one, fails here naming its file and function, with no database needed.
func TestEveryCreatedDatabaseIsRecorded(t *testing.T) {
	t.Parallel()
	requireRecorded(t, "create")
}

// Every database a Go file of this module drops is timed, as TestEveryCreatedDatabaseIsRecorded
// holds its creations: a literal that opens a drop of a database is a site, recorded by a span of
// kind "drop" (testdb's Drop, which every helper of the module drops through).
func TestEveryDroppedDatabaseIsRecorded(t *testing.T) {
	t.Parallel()
	requireRecorded(t, "drop")
}

// Every database a Go file of this module renames is timed: a concatenation, or a literal, that
// opens an alter of a database and names rename is a site, recorded by a span of kind "rename".
// No file of the module renames one today; the check holds the next that does.
func TestEveryRenamedDatabaseIsRecorded(t *testing.T) {
	t.Parallel()
	requireRecorded(t, "rename")
}

// requireRecorded fails t naming each function under packages/daemon whose sites of kind record
// fewer spans of it than they number, each exemption no function uses, and each exempt function
// that is test code.
func requireRecorded(t *testing.T, kind string) {
	t.Helper()
	inventory, err := databaseWork()
	if err != nil {
		t.Fatalf("read the module's Go files: %v", err)
	}
	if offences := slices.Clone(inventory.unrecorded[kind]); len(offences) > 0 {
		t.Fatalf("%d functions %s a database and record no span for each:\n\t%s\n"+
			"time each with testdbcost.Start(t, %q, <key>, testdbcost.DB(name)) before its admin connection and End after its last statement (packages/envoy/testdbcost)",
			len(offences), kind, strings.Join(offences, "\n\t"), kind)
	}
}

func (w *workWalk) statementExempt(f *funcFacts) bool {
	_, exempt := w.exempt.sites[f.key()]
	return exempt && !f.testCode
}

func (w *workWalk) statementDelegate(f *funcFacts) string { return "" }
