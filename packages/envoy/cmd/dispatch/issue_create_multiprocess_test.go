//go:build multiprocess && testhooks

package main

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTwoProcessesNumberTheNewIssuesOfOneProjectWithNoGap(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "NUM")
	pair.a.createProject(t, project, "Creates of two processes")

	const each = 8
	failed := make(chan error, 2*each)
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		for i := range each {
			go func() {
				_, _, err := process.tryCreateIssueIn(project, fmt.Sprintf("Issue %d of process %s", i, pair.name(process)), "A text.\n")
				failed <- err
			}()
		}
	}
	for range 2 * each {
		if err := testwait.Receive(t, "a create to answer", failed); err != nil {
			t.Error(err)
		}
	}
	rows, err := pair.database.Pool.Query(t.Context(), `select number from issues where project_key = $1 order by rank`, project)
	if err != nil {
		t.Fatal(err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	if len(numbers) != 2*each {
		t.Errorf("%d issues are stored, want %d", len(numbers), 2*each)
	}
	for i, number := range numbers {
		if number != i+1 {
			t.Fatalf("the issues in the order of their ranks are numbered %v, want 1 to %d", numbers, 2*each)
		}
	}
}
