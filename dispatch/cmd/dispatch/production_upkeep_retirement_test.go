package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// A build with the tag testhooks gives each retirement a list of its own, so only the build that
// production runs shows a retirement that changes the list for the one after it.
func TestTheProductionWorkerRetiresTheWholeOlderSearchUpkeep(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	activateUpkeep(t, database)
	before, err := store.RetiredUpkeepStanding(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"public.embeddings_pending", "public.embeddings_window_unembedded_since", "public.embeddings_window_embedded_since",
		"public.embeddings_dead_model", "public.issues.issues_embeddings_enqueue", "public.embeddings.dead",
		"public.search_coverage_counts", "public.search_upkeep_off()",
	} {
		if !slices.Contains(before, name) {
			t.Fatalf("before the worker starts %s is gone; want it among the %d objects of the older search upkeep", name, len(before))
		}
	}
	binary, databaseURL := cmdtest.Build(t, "envoy-dispatch"), database.Pool.Config().ConnString()
	worker := startDispatchProcessWith(t, databaseURL, dispatchOptions{
		Binary: binary, Env: map[string]string{"DISPATCH_ROLES": "worker"}, ListedSettingsOnly: true,
	})
	type reading struct {
		standing []string
		err      error
	}
	ctx := testwait.ReadingContext(t)
	testwait.Until(t, "the production worker to drop the whole older search upkeep", func() (withOutput[reading], bool) {
		standing, err := store.RetiredUpkeepStanding(ctx, database.Pool)
		return readWith(reading{standing, err}, worker.Output), err == nil && len(standing) == 0
	})
	worker.Terminate(t)
	worker.WaitExit(t, "SIGTERM")

	rowSecurity := func(word string, wantCode int, says string) {
		t.Helper()
		cmd := dispatchCommand(t, binary, map[string]string{"DATABASE_URL": databaseURL}, "row-security", word)
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil {
			t.Fatalf("row-security %s: %v", word, err)
		}
		if code := cmd.ProcessState.ExitCode(); code != wantCode || !strings.Contains(string(out), says) {
			t.Errorf("row-security %s after the removal exits %d, want %d with %q:\n%s", word, code, wantCode, says, out)
		}
		for _, table := range []string{"embedding_issue_sources", "search_coverage_"} {
			if strings.Contains(string(out), table) {
				t.Errorf("row-security %s names %s, which the removal dropped:\n%s", word, table, out)
			}
		}
	}
	rowSecurity("status", 0, "row security is off")
	rowSecurity("on", 1, "the database has no validated checks of the stored keys")
	if _, err := database.Pool.Exec(t.Context(), `update row_security_switch set turned_on_at = '2026-12-28T06:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	rowSecurity("on", 0, "row security is on since 2026-12-28T06:00:00Z")
	rowSecurity("off", 0, "row security is off")

	server := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: binary, ListedSettingsOnly: true})
	server.waitHealthy(t)
	if answer := server.coverage(t); answer.status != http.StatusOK {
		t.Errorf("the coverage of a server started after the removal answers %d %s, want 200", answer.status, answer.body)
	}
}
