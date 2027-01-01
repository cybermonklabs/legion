package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttreefill"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var textTreeFillDeferral = logLine("dispatch: the display tree fill is deferred; this process fills and drops no display tree", "setting", "DISPATCH_TEXT_TREE_FILL", "value", "off")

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

func TestDispatchTextTreeFillOffDefersTheFillAndOnTakesItUpAtItsCursor(t *testing.T) {
	t.Parallel()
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

	off := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"DISPATCH_TEXT_TREE_FILL": "off", "DISPATCH_PPROF_PORT": "0"}})
	off.waitHealthy(t)
	awaitRegistryAdmission(t, database, off)
	var recordedVersion int
	if err := database.Pool.QueryRow(ctx, `select version from text_tree_builds where build_commit = ''`).Scan(&recordedVersion); err != nil {
		t.Fatalf("read the unstamped serving build's display version: %v", err)
	}
	if recordedVersion != pmdoc.DisplayTreeVersionNow() {
		t.Errorf("unstamped serving build recorded version %d, want %d", recordedVersion, pmdoc.DisplayTreeVersionNow())
	}
	if started := off.startedJobs(t); slices.Contains(started, jobs[jobDisplayTreeFill].name) {
		t.Errorf("with DISPATCH_TEXT_TREE_FILL=off the process started its fill: %q", started)
	}
	if filling := off.goroutinesIn(t, functionName(texttreefill.Run)); len(filling) != 0 {
		t.Errorf("with DISPATCH_TEXT_TREE_FILL=off the process runs the fill:\n%s", strings.Join(filling, "\n\n"))
	}
	off.Terminate(t)
	off.WaitExit(t, "SIGTERM")
	if held := storedBodies(t, database, bodies); fmt.Sprint(held) != fmt.Sprint(make([]bool, len(bodies))) {
		t.Errorf("with the fill off the table holds trees of the broadcasts %v, want none", held)
	}
	if cursor := readTextTreeFillCursor(t, database); !cursor.through.Equal(paused.through) || cursor.done {
		t.Errorf("with the fill off the cursor reads %+v, want it where it stood, %+v", cursor, paused)
	}
	if lines := off.linesMatching(textTreeFillDeferral); len(lines) != 1 {
		t.Errorf("the process logged the deferral %d times, want once:\n%s", len(lines), off.Output.String())
	}

	on := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"DISPATCH_TEXT_TREE_FILL": "on", "DISPATCH_PPROF_PORT": "0"}})
	on.waitHealthy(t)
	testwait.Until(t, "the resumed fill to record its pass done", func() (fmt.Stringer, bool) {
		return on.Output, readTextTreeFillCursor(t, database).done
	})
	if started := on.startedJobs(t); !slices.Contains(started, jobs[jobDisplayTreeFill].name) {
		t.Errorf("the jobs of a process that fills name no fill, so the list of the process with the fill off shows nothing: %q", started)
	}
	if filling := on.goroutinesIn(t, functionName(texttreefill.Run)); len(filling) == 0 {
		t.Error("the goroutines of a process that fills name no fill, so the read of the process with the fill off shows nothing")
	}
	if held := storedBodies(t, database, below); fmt.Sprint(held) != "[true true true]" {
		t.Errorf("the resumed fill stored trees of the broadcasts below the cursor %v, want all three", held)
	}
	if held := storedBodies(t, database, above); fmt.Sprint(held) != "[false false false]" {
		t.Errorf("the resumed fill stored trees of the broadcasts at or above the cursor %v, want none: it started again rather than resuming", held)
	}
	if on.loggedLine(textTreeFillDeferral) {
		t.Errorf("the process logged the deferral with DISPATCH_TEXT_TREE_FILL=on:\n%s", on.Output.String())
	}
}
