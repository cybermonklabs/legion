package indexretirement

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}

func logField(record slog.Record, key string) any {
	var value any
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key != key {
			return true
		}
		value = attr.Value.Any()
		return false
	})
	return value
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the task's lines.
func TestTheIndexRetirementWaitsForServingAndTriesAgainUntilTheKeyIsFree(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	const graph = "embeddings_cosine"
	if _, err := database.Pool.Exec(ctx, "create index "+graph+" on public.embeddings using hnsw (embedding vector_cosine_ops) where embedding is not null"); err != nil {
		t.Fatalf("rebuild %s: %v", graph, err)
	}
	if !storetest.RetiredGraphStands(t, database) {
		t.Fatalf("after the rebuild %s does not stand", graph)
	}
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
	if logged := records.Records(); len(logged) != 0 || !storetest.RetiredGraphStands(t, database) {
		t.Fatalf("before the process serves the task logged %d records and the graph stands: %t; want no try at all", len(logged), storetest.RetiredGraphStands(t, database))
	}
	close(serving)
	for try := 1; try <= 2; try++ {
		fake.AwaitArmed(t, fmt.Sprintf("the retirement's wait after its try %d, which the held key turned away", try), 1)
		select {
		case <-done:
			t.Fatalf("the task ended after try %d while the key was held; want it waiting to try again", try)
		default:
		}
		held := records.Records()
		if len(held) != try {
			t.Fatalf("after try %d the task logged %d records; want %d", try, len(held), try)
		}
		record := held[try-1]
		if got := logField(record, "retry"); record.Level != slog.LevelInfo || got != retry.String() {
			t.Fatalf("after try %d the task logged level %s and retry %v; want level INFO and retry %s", try, record.Level, got, retry)
		}
		if !storetest.RetiredGraphStands(t, database) {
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
	if storetest.RetiredGraphStands(t, database) {
		t.Fatal("after the retirement ended the graph stands; want it dropped")
	}
	var retired []slog.Record
	for _, record := range records.Records() {
		if logField(record, "dropped") != nil {
			retired = append(retired, record)
		}
	}
	if len(retired) != 1 {
		t.Fatalf("the task logged %d successful retirements; want one", len(retired))
	}
	if retired[0].Level != slog.LevelInfo {
		t.Fatalf("the retirement was logged at %s; want INFO", retired[0].Level)
	}
	dropped, _ := logField(retired[0], "dropped").([]string)
	if want := []string{"public." + graph}; !slices.Equal(dropped, want) {
		t.Fatalf("the removal's line names %q dropped; want %q", dropped, want)
	}
}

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
	for i, level := range []slog.Level{slog.LevelWarn, slog.LevelError} {
		try := i + 1
		fake.AwaitArmed(t, fmt.Sprintf("the retirement's wait after its try %d", try), 1)
		logged := records.Records()
		if len(logged) != try {
			t.Fatalf("after try %d the task logged %d records; want %d", try, len(logged), try)
		}
		record := logged[i]
		gotError, gotRetry := logField(record, "error"), logField(record, "retry")
		if record.Level != level || gotError != answers[i] || gotRetry != retry.String() {
			t.Fatalf("after try %d the task logged level %s, error %v and retry %v; want level %s, error %v and retry %s", try, record.Level, gotError, gotRetry, level, answers[i], retry)
		}
		fake.Advance(retry)
	}
	testwait.Receive(t, "the retirement to end at the try that answers", done)
	if tries != len(answers) {
		t.Fatalf("the task tried %d times; want %d", tries, len(answers))
	}
	if count := len(records.Records()); count != len(answers)-1 {
		t.Fatalf("the task logged %d records; want only the two failed attempts", count)
	}
}
