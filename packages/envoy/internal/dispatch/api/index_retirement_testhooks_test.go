//go:build testhooks

package api

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rebuildRetiredIndexes builds each retired index again on database, whose template's retirement
// dropped it, as a rollback's rebuild does, so a test has one to retire.
func rebuildRetiredIndexes(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range store.RetiredIndexRebuildsForTest() {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("rebuild %q: %v", statement, err)
		}
	}
	if !retiredGraphStands(t, database) {
		t.Fatal("after the rebuild embeddings_cosine does not stand")
	}
}

// The retirement (RunIndexRetirement) tries nothing until the process serves: with serving open,
// it neither drops the graph nor logs a try. Once serving closes, it tries, finds the retirement's
// key held by another session, says so, and tries again on its fixed interval: on a fake clock the
// test moves past one interval it finds the key held again; once the key is free, the next
// interval's try drops the graph, logs the removal with the index it dropped, and the task ends.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the task's lines.
func TestTheIndexRetirementWaitsForServingAndTriesAgainUntilTheKeyIsFree(t *testing.T) {
	_, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	rebuildRetiredIndexes(t, database)
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", store.IndexRetirementLockKey); err != nil {
		t.Fatalf("hold the index retirement's key: %v", err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Now())
	const retry = time.Minute
	taskCtx, stop := context.WithCancel(ctx)
	defer stop()
	serving := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		runIndexRetirementOn(taskCtx, fake, database.RetireIndexes, retry, serving)
	}()
	testwait.Span(t, 500*time.Millisecond, "the test's state cannot show a task that waits for serving: before serving closes it arms no clock wait, logs nothing and reads no catalog, so no later action's effect reaches it either, and only a span shows it tried nothing")
	if messages := recordedMessages(records, slog.LevelInfo); len(messages) != 0 || !retiredGraphStands(t, database) {
		t.Fatalf("before the process serves the task logged %q and the graph stands: %t; want no try at all", messages, retiredGraphStands(t, database))
	}
	close(serving)
	for try := 1; try <= 2; try++ {
		fake.AwaitArmed(t, fmt.Sprintf("the retirement's wait after its try %d, which the held key turned away", try), 1)
		select {
		case <-done:
			t.Fatalf("the task ended after try %d while the key was held; want it waiting to try again", try)
		default:
		}
		if held := recordedMessages(records, slog.LevelInfo); len(held) != try || held[try-1] != indexRetirementHeldLine {
			t.Fatalf("after try %d the task logged %q; want %d lines reading %q", try, held, try, indexRetirementHeldLine)
		}
		if !retiredGraphStands(t, database) {
			t.Fatalf("after try %d with the key held the graph is gone; want it standing", try)
		}
		if try == 2 {
			var freed bool
			if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", store.IndexRetirementLockKey).Scan(&freed); err != nil || !freed {
				t.Fatalf("let the key go: %t, %v", freed, err)
			}
		}
		fake.Advance(retry)
	}
	testwait.Receive(t, "the retirement to end once the key is free", done)
	if retiredGraphStands(t, database) {
		t.Fatal("after the retirement ended the graph stands; want it dropped")
	}
	var retired []slog.Record
	for _, record := range records.Records() {
		if record.Message == indexesRetiredLine {
			retired = append(retired, record)
		}
	}
	if len(retired) != 1 {
		t.Fatalf("the task logged %q %d times; want once", indexesRetiredLine, len(retired))
	}
	var dropped []string
	retired[0].Attrs(func(attr slog.Attr) bool {
		if attr.Key == "dropped" {
			dropped, _ = attr.Value.Any().([]string)
		}
		return true
	})
	if !slices.Equal(dropped, store.RetiredIndexes()) {
		t.Fatalf("the removal's line names %q dropped; want %q", dropped, store.RetiredIndexes())
	}
}
