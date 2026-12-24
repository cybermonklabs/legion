//go:build multiprocess && testhooks

package main

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	factsReleaseC1 = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"
	factsReleaseC2 = "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"
)

const factsSeedTrees = 3

const factsRecordWait = time.Minute

// TestASecondReleaseReadsTheProjectWholeAndRecordsItsOwnCommit is R9 through the value a released
// binary carries. Two binaries are built and stamped with a commit each, and run one after the
// other against one seeded database, as a deploy replaces a release with the next.
//
// The first records its own commit against the project. Only a whole read writes that record
// (legionfacts.markComputedWhole), so the record naming C1's commit is the pass that read the
// project whole under C1. The second finds a record that names a commit that is not its own,
// reads the project whole again, and moves the record to its own commit at a later moment. A
// second process that swept instead would leave the record where the first left it, and this row
// would fail on the build it still named.
func TestASecondReleaseReadsTheProjectWholeAndRecordsItsOwnCommit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fixture := legiontest.Seed(t, database.Pool, legiontest.Spec{Trees: factsSeedTrees})
	if len(fixture.PhaseWork) == 0 {
		t.Fatal("the seeded project holds no issue with Legion phase work, so a whole read of it writes no row: this test examined nothing")
	}
	databaseURL := databaseURLOf(t, database)
	c1 := cmdtest.BuildStamped(t, "envoy-dispatch-facts-c1", factsReleaseC1, serverTag)
	c2 := cmdtest.BuildStamped(t, "envoy-dispatch-facts-c2", factsReleaseC2, serverTag)

	first := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: c1})
	first.waitHealthy(t)
	readWhole := waitForComputedBuild(t, database, first, fixture.Project, factsReleaseC1)
	written := storedFactRows(t, database, fixture.Project)
	if written == 0 {
		t.Fatalf("the process stamped %s recorded a whole read of %s and the table holds no row of that project, and %d of its issues carry Legion phase work",
			factsReleaseC1, fixture.Project, len(fixture.PhaseWork))
	}
	t.Logf("the binary stamped %s read %s whole as of %s and wrote %d rows", factsReleaseC1, fixture.Project, readWhole.UTC(), written)

	first.Terminate(t)
	first.WaitExit(t, "SIGTERM to the process stamped "+factsReleaseC1)

	second := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: c2})
	second.waitHealthy(t)
	readAgain := waitForComputedBuild(t, database, second, fixture.Project, factsReleaseC2)
	if !readAgain.After(readWhole) {
		t.Errorf("the record of %s moved to %s as of %s, which is not after the %s the release before it recorded: a whole read computes as of the moment its page read the observations at",
			fixture.Project, factsReleaseC2, readAgain.UTC(), readWhole.UTC())
	}
	t.Logf("the binary stamped %s read %s whole again as of %s, %s after the release before it",
		factsReleaseC2, fixture.Project, readAgain.UTC(), readAgain.Sub(readWhole).Round(time.Millisecond))
}

func waitForComputedBuild(t *testing.T, database *store.Store, process *dispatchProcess, project, want string) time.Time {
	t.Helper()
	var build string
	var at time.Time
	if !testwait.Holds(factsRecordWait, 100*time.Millisecond, func() bool {
		build = "no record at all"
		err := database.Pool.QueryRow(t.Context(), `
			select coalesce(computed_build, 'null'), computed_at
			from issue_facts_computed where project_key = $1
		`, project).Scan(&build, &at)
		switch {
		case err == nil && build == want:
			return true
		case err != nil && !errors.Is(err, pgx.ErrNoRows):
			t.Fatalf("read the record of %s's last whole read: %v", project, err)
		}
		select {
		case <-process.Exited:
			t.Fatalf("the process stamped %s exited before it recorded that build against %s, whose record names %q:\n%s",
				want, project, build, process.Output.String())
		default:
		}
		return false
	}) {
		t.Fatalf("%s after the process stamped %s started serving, the record of %s names %q, want %q:\n%s",
			factsRecordWait, want, project, build, want, process.Output.String())
	}
	return at
}

func storedFactRows(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(t.Context(),
		`select count(*) from issue_facts where project_key = $1`, project).Scan(&rows); err != nil {
		t.Fatalf("count the stored facts of %s: %v", project, err)
	}
	return rows
}
