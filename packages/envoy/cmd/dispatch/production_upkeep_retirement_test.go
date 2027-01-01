package main

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	worker := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Binary: cmdtest.Build(t, "envoy-dispatch"), Env: map[string]string{"DISPATCH_ROLES": "worker"}, ListedSettingsOnly: true,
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
}
