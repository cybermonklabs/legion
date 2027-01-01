package indexretirement

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
func TestTheIndexRetirementTriesAgainUntilTheKeyIsFree(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	wantDropped := []string{"public.embeddings_cosine", "public.user_threads_unread", "public.user_threads_dismissed"}
	for _, statement := range []string{
		`create index embeddings_cosine on public.embeddings using hnsw (embedding vector_cosine_ops) where embedding is not null`,
		`create index user_threads_unread on public.user_threads (login, replied_at desc, thread_id desc) where unread`,
		`create index user_threads_dismissed on public.user_threads (login, dismissed_at desc, thread_id desc) where dismissed_at is not null`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("rebuild an old index with %q: %v", statement, err)
		}
	}
	countStanding := func() int {
		t.Helper()
		var standing int
		if err := database.Pool.QueryRow(ctx,
			`select count(*) from unnest($1::text[]) as retired(name) where to_regclass(name) is not null`,
			wantDropped).Scan(&standing); err != nil {
			t.Fatalf("read the retired indexes: %v", err)
		}
		return standing
	}
	if got := countStanding(); got != len(wantDropped) {
		t.Fatalf("after the rebuild %d of %d indexes stand", got, len(wantDropped))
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
		if got := countStanding(); got != len(wantDropped) {
			t.Fatalf("after try %d with the key held %d indexes stand; want all %d", try, got, len(wantDropped))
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
	if got := countStanding(); got != 0 {
		t.Fatalf("after the retirement ended %d indexes stand; want all dropped", got)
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
	if !slices.Equal(dropped, wantDropped) {
		t.Fatalf("the removal's line names %q dropped; want %q", dropped, wantDropped)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the task's lines.
func TestTheIndexRetirementTriesNothingUntilTheProcessServes(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	testwait.Bubble(t, func(t testing.TB) {
		serving, done := make(chan struct{}), make(chan struct{})
		tries := 0
		retire := func(context.Context) ([]string, error) {
			tries++
			return nil, nil
		}
		go func() {
			defer close(done)
			runIndexRetirementOn(context.Background(), clock.Real(), retire, time.Minute, serving)
		}()
		testwait.Idle(t, 24*time.Hour, "the task's own retry is a minute, so a timer of its that could start it before the process serves fires within the day")
		if logged := len(records.Records()); tries != 0 || logged != 0 {
			t.Fatalf("in the day before the process served the task tried %d times and logged %d lines, want no try at all", tries, logged)
		}
		close(serving)
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Error("the task still runs after the process served, want it ended by its first try")
		}
		if tries != 1 {
			t.Errorf("the task tried %d times once the process served, want once", tries)
		}
	})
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

// A try that waits for a session holding another index build's key logs at INFO: that build can take
// hours, and the wait ends with it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the task's lines.
func TestTheIndexRetirementLogsItsWaitForAnotherBuildAtInfo(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	behind := fmt.Errorf("%w: a session holds its key", store.ErrIndexRetirementBehindBuild)
	tries := 0
	retire := func(context.Context) ([]string, error) {
		tries++
		if tries == 1 {
			return nil, behind
		}
		return nil, nil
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
	fake.AwaitArmed(t, "the retirement's wait after its first try", 1)
	fake.Advance(retry)
	testwait.Receive(t, "the retirement to end at its second try", done)
	logged := records.Records()
	if len(logged) != 1 {
		t.Fatalf("the task logged %d records; want only the wait after its first try", len(logged))
	}
	gotError, gotRetry := logField(logged[0], "error"), logField(logged[0], "retry")
	if logged[0].Level != slog.LevelInfo || gotError != behind || gotRetry != retry.String() {
		t.Errorf("the task logged level %s, error %v and retry %v; want level INFO, error %v and retry %s", logged[0].Level, gotError, gotRetry, behind, retry)
	}
}
