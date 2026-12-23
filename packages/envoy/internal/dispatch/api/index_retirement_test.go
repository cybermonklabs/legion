package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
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
