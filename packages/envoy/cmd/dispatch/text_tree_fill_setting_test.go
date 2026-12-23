package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

// textTreeFillDeferral is the line a process booted with DISPATCH_TEXT_TREE_FILL=off logs, as an
// operator reads it in the boot log. It is written out rather than taken from
// startup_store_loops.go's textTreeFillDeferredLine, so the test holds the text itself.
var textTreeFillDeferral = logLine("dispatch: the display tree fill is deferred; this process fills and drops no display tree", "setting", "DISPATCH_TEXT_TREE_FILL", "value", "off")

// textTreeFillCursor is the display tree fill's cursor row at this build's version: how far its
// pass has reached and whether it has finished.
type textTreeFillCursor struct {
	through time.Time
	done    bool
}

func readTextTreeFillCursor(t *testing.T, database *store.Store) textTreeFillCursor {
	t.Helper()
	var cursor textTreeFillCursor
	if err := database.Pool.QueryRow(context.Background(),
		`select through, done from text_tree_rebuild where version = $1`, pmdoc.DisplayTreeVersionNow(),
	).Scan(&cursor.through, &cursor.done); err != nil {
		t.Fatalf("read the display tree fill's cursor: %v", err)
	}
	return cursor
}

// storedBodies is which of bodies the table holds a body-mode tree of at this build's version,
// the row a broadcast's reader is served.
func storedBodies(t *testing.T, database *store.Store, bodies []string) []bool {
	t.Helper()
	keys := make([]texttrees.Key, len(bodies))
	for index, body := range bodies {
		keys[index] = texttrees.Key{Sum: pmdoc.TextSum(body), Mode: pmdoc.DisplayBody}
	}
	stored, err := texttrees.New(database.Pool).ReadKeys(context.Background(), keys)
	if err != nil {
		t.Fatalf("read the stored trees: %v", err)
	}
	held := make([]bool, len(bodies))
	for index, key := range keys {
		_, held[index] = stored[key]
	}
	return held
}

// DISPATCH_TEXT_TREE_FILL decides whether a serving process runs the display tree fill, and a
// fill the setting paused is taken up where it stopped. The database holds six broadcasts written
// before their trees and the fill's cursor at this build's version between them, unfinished, as a
// process stopped mid-pass leaves it: three broadcasts at or above the cursor, which that pass
// counts as stored, and three below it. Booted with the setting off, a process that the registry
// of live server processes admitted logs the deferral once and, for a span past the moment a fill
// that started at boot would have written, stores no tree of the six and leaves the cursor where it
// stood. Stopped and booted again with it on, on the same database, a process takes the fill up at
// the cursor: it stores the trees of the three below it and records the pass done, and stores none
// of the three above it, which a fill that started again from the top would have.
//
//nolint:paralleltest // it holds a quiet window (the span below), which the parallel tests' load could stretch past a fill that started anyway and so pass with the defect present.
func TestDispatchTextTreeFillOffDefersTheFillAndOnTakesItUpAtItsCursor(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	bodies := make([]string, 6)
	for index := range bodies {
		bodies[index] = fmt.Sprintf("Broadcast **%d** of the paused fill, written %d hours ago.", index, index+1)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into broadcasts (author, body, delivery, created_at)
		select '{"kind":"user","id":"alice"}', body, 'all', now() - make_interval(hours => ordinality::int)
		  from unnest($1::text[]) with ordinality as seeded (body, ordinality)
	`, bodies); err != nil {
		t.Fatalf("seed the broadcasts: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into text_tree_rebuild (version, through, done) values ($1, now() - interval '3 hours 30 minutes', false)
	`, pmdoc.DisplayTreeVersionNow()); err != nil {
		t.Fatalf("seed the fill's cursor: %v", err)
	}
	paused := readTextTreeFillCursor(t, database)
	above, below := bodies[:3], bodies[3:]

	off := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"DISPATCH_TEXT_TREE_FILL": "off"}})
	off.waitHealthy(t)
	awaitRegistryAdmission(t, database, off)
	var recordedVersion int
	if err := database.Pool.QueryRow(ctx, `select version from text_tree_builds where build_commit = ''`).Scan(&recordedVersion); err != nil {
		t.Fatalf("read the unstamped serving build's display version: %v", err)
	}
	if recordedVersion != pmdoc.DisplayTreeVersionNow() {
		t.Errorf("unstamped serving build recorded version %d, want %d", recordedVersion, pmdoc.DisplayTreeVersionNow())
	}
	testwait.Span(t, 2*time.Second, "No test state can show that the fill never started: the off path "+
		"writes nothing a later action could read. A fill that started anyway takes its lease and its "+
		"first batch at its first tick, at the moment the process starts its loops, well inside this span.")
	if held := storedBodies(t, database, bodies); fmt.Sprint(held) != fmt.Sprint(make([]bool, len(bodies))) {
		t.Errorf("with the fill off the table holds trees of the broadcasts %v, want none", held)
	}
	if cursor := readTextTreeFillCursor(t, database); !cursor.through.Equal(paused.through) || cursor.done {
		t.Errorf("with the fill off the cursor reads %+v, want it where it stood, %+v", cursor, paused)
	}
	if lines := off.logLines(textTreeFillDeferral); len(lines) != 1 {
		t.Errorf("the process logged the deferral %d times, want once:\n%s", len(lines), off.Output.String())
	}
	off.Terminate(t)
	off.WaitExit(t, "SIGTERM")

	on := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"DISPATCH_TEXT_TREE_FILL": "on"}})
	on.waitHealthy(t)
	testwait.Until(t, "the resumed fill to record its pass done", func() (fmt.Stringer, bool) {
		return on.Output, readTextTreeFillCursor(t, database).done
	})
	if held := storedBodies(t, database, below); fmt.Sprint(held) != "[true true true]" {
		t.Errorf("the resumed fill stored trees of the broadcasts below the cursor %v, want all three", held)
	}
	if held := storedBodies(t, database, above); fmt.Sprint(held) != "[false false false]" {
		t.Errorf("the resumed fill stored trees of the broadcasts at or above the cursor %v, want none: it started again rather than resuming", held)
	}
	if on.logged(textTreeFillDeferral) {
		t.Errorf("the process logged the deferral with DISPATCH_TEXT_TREE_FILL=on:\n%s", on.Output.String())
	}
}
