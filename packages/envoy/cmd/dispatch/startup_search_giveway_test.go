package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func holdASearchIndexBuild(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, "drop index search_items_kind_written_at"); err != nil {
		t.Fatal(err)
	}
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	tx, err := holder.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "select 1"); err != nil {
		t.Fatal(err)
	}
}

func heldSearchIndexBuild(t *testing.T, database *store.Store) int32 {
	t.Helper()
	return testwait.Until(t, "the search index build's old-snapshot wait", func() (int32, bool) {
		var pid int32
		err := database.Pool.QueryRow(testwait.Context(t), `select pid from pg_stat_progress_create_index
			where datid = (select oid from pg_database where datname = current_database())
			and index_relid = to_regclass('public.search_items_kind_written_at') and phase = 'waiting for old snapshots'`).Scan(&pid)
		return pid, err == nil
	})
}

func TestAStopDuringTheSearchIndexBuildsFailsTheStep(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	holdASearchIndexBuild(t, database)
	step := startReleaseCommand(t, stepEnvironment(t, database), "migrate")
	heldSearchIndexBuild(t, database)
	step.Terminate(t)
	releaseProcessExit(t, step, 1)
	if output := step.Output.String(); strings.Contains(output, "completed release build") {
		t.Fatalf("a stopped step says that it completed:\n%s", output)
	}
}

//nolint:paralleltest // it swaps the default logger to read the synchronous caller's outcome.
func TestASmallSearchBuildThatGivesWayLeavesBackgroundWorkWithoutAFailure(t *testing.T) {
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	holdASearchIndexBuild(t, database)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	done := make(chan bool, 1)
	go func() {
		done <- buildSearchIndexesWhereSmall(ctx, database, bootConfig{}, searchIndexLines{
			built: "built", background: "background", deferred: "deferred", readFailed: "read failed", sizeFailed: "size failed", buildFailed: "build failed",
		})
	}()
	pid := heldSearchIndexBuild(t, database)
	if _, err := database.Pool.Exec(ctx, "select pg_cancel_backend($1)", pid); err != nil {
		t.Fatal(err)
	}
	if !testwait.Receive(t, "the synchronous caller to leave background work", done) {
		t.Fatal("the cancelled synchronous pass reported no background work")
	}
	gaveWay := false
	for _, line := range records.Records() {
		if line.Level >= slog.LevelError {
			t.Fatalf("a proven cancellation logged a failure: %s", line.Message)
		}
		line.Attrs(func(attr slog.Attr) bool {
			if failure, ok := attr.Value.Any().(error); ok && errors.Is(failure, store.ErrIndexBuildGaveWay) {
				gaveWay = true
			}
			return true
		})
	}
	if !gaveWay {
		t.Fatal("the synchronous caller lost the proven give-way outcome")
	}
}
