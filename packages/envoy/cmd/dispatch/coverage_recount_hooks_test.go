//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embedqueue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// requireRecountHeld waits for a backend of the coverage server (coverageOptions) running the
// recount of the components to queue behind hold, so no other backend's lock wait answers for it.
func requireRecountHeld(t *testing.T, database *store.Store, hold pgx.Tx) {
	t.Helper()
	statement := embedqueue.RecountStatementOf("component")
	if statement == "" {
		t.Fatal("embedqueue counts no group of kind component, so no recount reads components")
	}
	t.Log("waiting for the server's recount to wait on the hold")
	storetest.WaitForSessionBehind(t, database, hold, coverageApplication, statement)
}

func TestAServerListensBeforeItsRecountEnds(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		options dispatchOptions
	}{{"no embedder", dispatchOptions{}}, {"the dev embedder", devEmbedderOptions}} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			database := coverageDatabase(t)
			hold := coverageHold(t, database, "components")
			process := startDispatchProcessWith(t, storetest.CoverageClockDSN(t, database), coverageOptions(run.options))
			requireRecountHeld(t, database, hold)
			requireHealthy(t, process)
			answer := process.coverage(t)
			var kept model.SearchCoverage
			if err := json.Unmarshal(answer.body, &kept); err != nil || answer.status != http.StatusOK ||
				kept.Kinds.Issue.Items != 3 || kept.Kinds.DocumentBlock.Items != 2 {
				t.Fatalf("while the recount is held the coverage route answers %s, want 200 with the counts the writes kept: 3 issues and 2 document windows", answer)
			}
			process.awaitLinesQueuedSoFar(t)
			if process.loggedLine(coverageRecountedLine) {
				t.Fatal("the recount ended while it was held")
			}

			endHold(t, hold)
			process.awaitLoggedLine(t, coverageRecountedLine)
			requireCoverageIsMains(t, process, database)
		})
	}
}

func TestARecountCutOffByAStopRunsAgainAtTheNextStart(t *testing.T) {
	t.Parallel()
	database := coverageDatabase(t)
	// With no count kept, only a recount can make the route's counts main's again.
	if _, err := database.Pool.Exec(context.Background(), `truncate search_coverage_counts, search_coverage_deltas`); err != nil {
		t.Fatalf("empty the kept counts: %v", err)
	}
	hold := coverageHold(t, database, "components")
	first := startDispatchProcessWith(t, storetest.CoverageClockDSN(t, database), coverageOptions(dispatchOptions{}))
	first.waitHealthy(t)
	requireRecountHeld(t, database, hold)
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	if first.loggedLine(coverageRecountedLine) {
		t.Fatalf("a recount cut off by a stop logged its end:\n%s", first.Output.String())
	}
	endHold(t, hold)

	second := startDispatchProcess(t, storetest.CoverageClockDSN(t, database))
	second.waitHealthy(t)
	second.awaitLoggedLine(t, coverageRecountedLine)
	requireCoverageIsMains(t, second, database)
}
