package main

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A process that has an embedder prewarms the meaning graphs with DISPATCH_MEANING_VECTOR_ARMS off
// (startStoreLoops): on a database whose meaning_vectors fill is done and whose one project has a
// valid graph of each kind, none of them recorded warm, the process records each of them in
// meaning_vectors_residency. Then it reads the pages that a search by meaning reads, no more of them
// than DISPATCH_MEANING_PAGES_WARM_BYTES. The control is a start that runs the prewarm only with the
// arms on, which records none before the test gives up, and one that does not hand the setting on,
// which leaves nothing out.
func TestAProcessWithTheArmsOffPrewarmsTheMeaningGraphs(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('WARM', 'Warm', 'alice')`,
		`update meaning_vectors_fill set done = true, paused = false`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the project's partition of meaning_vectors: %v", err)
	}
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatalf("build the project's graphs: %v", err)
	}
	warm := func() (graphs, recorded int) {
		t.Helper()
		indexes, err := store.ReadMeaningVectorIndexes(context.Background(), database.Pool)
		if err != nil {
			t.Fatalf("read the project's valid graphs: %v", err)
		}
		for _, index := range indexes {
			if index.Resident {
				recorded++
			}
		}
		return len(indexes), recorded
	}
	graphs, recorded := warm()
	if graphs != len(store.MeaningGraphKinds) || recorded != 0 {
		t.Fatalf("before the start %d graphs are valid and %d of them recorded warm, want %d and none", graphs, recorded, len(store.MeaningGraphKinds))
	}

	env := maps.Clone(devEmbedderOptions.Env)
	env["DISPATCH_MEANING_VECTOR_ARMS"], env["DISPATCH_MEANING_PAGES_WARM_BYTES"] = "off", "8192"
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env})
	testwait.Until(t, "a process with an embedder and the arms off to record each valid graph warm", func() (int, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("the process exited before it recorded the graphs:\n%s", process.Output.String())
		default:
		}
		_, recorded := warm()
		return recorded, recorded == graphs
	})
	testwait.Until(t, "the process to read the pages of meaning_vectors within its limit", func() (bool, bool) {
		for line := range strings.Lines(process.Output.String()) {
			if strings.Contains(line, "dispatch: read the pages of meaning_vectors") {
				return true, strings.Contains(line, "graphs and keys: ")
			}
		}
		return false, false
	})
}
