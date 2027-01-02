//go:build twobuild

package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/messagedrop"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func rowsWhoseFillStoodInEvents(t *testing.T) *store.Store {
	t.Helper()
	const theMigration = 20270102140000
	database := storetest.OpenThrough(t, storetest.MigrationBefore(t, theMigration))
	rows, err := os.ReadFile("../../internal/dispatch/store/messagedrop/testdata/fill_in_events.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, script := range []string{
		string(rows),
		`select setval(oid::regclass, 1000000) from pg_class where relkind = 'S' and relnamespace = 'public'::regnamespace`,
		`update issues set last_seq = (select coalesce(max(seq), 0) from events where issue_key = key)`,
		`update release_pass_receipts set completed_at = clock_timestamp()`,
	} {
		if err := storetest.RunScript(t.Context(), database.Pool, script); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.Migrate(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return database
}

// TestTheBuildBeforeServesAfterTheDrop runs the build of the release before, which reads the messages in its key fill alone.
func TestTheBuildBeforeServesAfterTheDrop(t *testing.T) {
	t.Parallel()
	build := openReleaseBeforeBuild(t)
	const thisBuild = "this-build"
	b := &twoBuilds{dispatchPair: newPairOn(t, rowsWhoseFillStoodInEvents(t)), build: build}
	fill := func() string {
		t.Helper()
		var state string
		if err := b.database.Pool.QueryRow(t.Context(), `select case when paused then 'paused' else 'goes on' end || ': ' || coalesce(stopped_because, '-') from key_fill_control`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	startRun := func(wake <-chan struct{}) (stopRun func()) {
		t.Helper()
		ctx, cancel := context.WithCancel(testwait.Context(t))
		t.Cleanup(cancel)
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			messagedrop.Run(ctx, b.database, thisBuild, time.Hour, wake)
		}()
		return func() {
			t.Helper()
			cancel()
			testwait.Receive(t, "the step", ended)
		}
	}
	runUntilTheFillGoesOn := func() {
		t.Helper()
		stopRun := startRun(nil)
		testwait.Until(t, "the step to let the fill go on", func() (string, bool) { state := fill(); return state, state == "goes on: -" })
		stopRun()
	}

	passesOverTheSteps := func(when string) {
		t.Helper()
		var steps int
		if err := b.database.Pool.QueryRow(t.Context(), `select count(*) from key_fills where table_name = any($1) and started_at is not null and done_at is not null`,
			store.StepsOfMessages()).Scan(&steps); err != nil || steps != len(store.StepsOfMessages()) {
			t.Errorf("%s the build before passes over %d steps of the messages (%v), want %d", when, steps, err, len(store.StepsOfMessages()))
		}
	}

	earlier := b.startPrevious(t, nil)
	waitReadyz(t, earlier)
	wake := make(chan struct{})
	stopRun := startRun(wake)
	testwait.Until(t, "the step to rest after its first try", func() (struct{}, bool) {
		select {
		case wake <- struct{}{}:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	stopRun()
	var stand bool
	if err := b.database.Pool.QueryRow(t.Context(), `select to_regclass('public.messages') is not null`).Scan(&stand); err != nil || !stand {
		t.Fatalf("beside a server of the build before, the message tables stand: %t (%v), want true", stand, err)
	}
	passesOverTheSteps("before the drop")
	stop(t, earlier)
	runUntilTheFillGoesOn()

	earlier = b.startPrevious(t, startIntentListener(t).env())
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of the build before:\n%s", earlier.Output.String())
		}
	})
	waitReadyz(t, earlier)
	earlier.call(t, http.MethodPost, "/api/v1/issues/MOVED-1/comments", `{"body":"Written after the drop."}`, http.StatusCreated)
	earlier.call(t, http.MethodPost, "/api/v2/broadcasts", `{"body":"To one agent, after the drop.","delivery":"aside","session_ids":["s-moved-one"]}`, http.StatusCreated)
	var post string
	if err := b.database.Pool.QueryRow(t.Context(), `select id::text from comments where body = 'A broadcast.' and direct_session_id = 's-moved-one'`).Scan(&post); err != nil {
		t.Fatal(err)
	}
	if answer := earlier.send(t, http.MethodPost, "/api/v1/comments/"+post+"/reply",
		`{"actor":{"kind":"session","id":"s-moved-one"},"attempt":1,"body":"Answered after the drop."}`, agentBearer()); answer.status != http.StatusCreated {
		t.Errorf("the agent's answer: %s", answer)
	}
	stopped := testwait.Until(t, "the fill of the build before to stop itself", func() (string, bool) { state := fill(); return state, strings.HasPrefix(state, "paused: ") })
	t.Logf("the fill of the build before is %s", stopped)
	passesOverTheSteps("after the drop")
	stop(t, earlier)
	runUntilTheFillGoesOn()
	if err := b.database.FillKeysInBackground(testwait.Context(t), slog.New(slog.DiscardHandler), clock.Real(),
		func(float64, int64, time.Duration, int64) time.Duration { return 0 }); err != nil {
		t.Errorf("the fill of this build does not end: %v", err)
	}
	var left int
	if err := b.database.Pool.QueryRow(t.Context(), `select count(*) from key_fills where done_at is null`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d steps of the fill are left: %v", left, err)
	}
}
