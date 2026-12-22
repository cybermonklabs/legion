package api

import (
	"context"
	"errors"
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

// retiredGraphStands reports whether embeddings_cosine is an index of embeddings in database.
func retiredGraphStands(t *testing.T, database *store.Store) bool {
	t.Helper()
	var stands bool
	if err := database.Pool.QueryRow(context.Background(), `select exists (select from pg_index
		where indexrelid = to_regclass('public.embeddings_cosine') and indrelid = 'public.embeddings'::regclass)`).Scan(&stands); err != nil {
		t.Fatalf("read whether embeddings_cosine stands: %v", err)
	}
	return stands
}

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

// recordedMessages is the message of each record of recorder at level that is one of the lines the
// retirement writes, in order: the test server's other tasks log through the same default logger.
func recordedMessages(recorder *logtest.Recorder, level slog.Level) []string {
	own := []string{indexesRetiredLine, indexRetirementHeldLine, indexRetirementDeferredLine, indexRetirementFailedLine}
	var messages []string
	for _, record := range recorder.Records() {
		if record.Level == level && slices.Contains(own, record.Message) {
			messages = append(messages, record.Message)
		}
	}
	return messages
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

// Each try the retirement defers is logged at WARN and each that fails at ERROR, each with its
// error, and each is tried again an interval later; the try that answers drops nothing more and
// ends the task, and one that dropped nothing logs no removal. The tries' answers are the test's
// own, so each kind of try is one the task meets.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the task's lines.
func TestTheIndexRetirementLogsEachDeferredOrFailedTryAndTriesAgain(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	answers := []error{
		fmt.Errorf("%w: a lock wait timed out", store.ErrIndexRetirementDeferred),
		errors.New("the catalog could not be read"),
		nil,
	}
	tries := 0
	retire := func(context.Context) ([]string, error) {
		err := answers[tries]
		tries++
		return nil, err
	}
	fake := clocktest.New(time.Now())
	const retry = time.Minute
	serving := make(chan struct{})
	close(serving)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runIndexRetirementOn(context.Background(), fake, retire, retry, serving)
	}()
	for try := 1; try < len(answers); try++ {
		fake.AwaitArmed(t, fmt.Sprintf("the retirement's wait after its try %d", try), 1)
		fake.Advance(retry)
	}
	testwait.Receive(t, "the retirement to end at the try that answers", done)
	if tries != len(answers) {
		t.Fatalf("the task tried %d times; want %d", tries, len(answers))
	}
	if warned := recordedMessages(records, slog.LevelWarn); !slices.Equal(warned, []string{indexRetirementDeferredLine}) {
		t.Fatalf("the task warned %q; want [%q]", warned, indexRetirementDeferredLine)
	}
	if failed := recordedMessages(records, slog.LevelError); !slices.Equal(failed, []string{indexRetirementFailedLine}) {
		t.Fatalf("the task logged errors %q; want [%q]", failed, indexRetirementFailedLine)
	}
	if info := recordedMessages(records, slog.LevelInfo); len(info) != 0 {
		t.Fatalf("the task logged %q at INFO; want nothing, since no try dropped an index", info)
	}
}
