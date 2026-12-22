package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The daemon's builder of the indexes of claims (buildClaimIndexes) calls its build until an
// attempt succeeds, with the pause it is given after each failed attempt, by the attempt's number:
// a build that fails twice and then passes is called three times, each call at least its pause
// after the one before, and each failure logs a WARN line with its error and the time of the next
// attempt, and the success an INFO line with its duration. The daemon's stop ends it, whether it
// waits out a pause after a build that never passes or waits for a build that runs, and a stop
// during a build logs no attempt to try again. A build that finds an index's name held by another
// relation (store.ErrClaimIndexNameTaken) is logged at ERROR and not tried again. The default
// pauses (claimIndexPause) double from a minute up to an hour, and stay there.
func TestTheClaimIndexBuildIsTriedAgainUntilItIsValid(t *testing.T) {
	t.Parallel()
	t.Run("a build that fails twice and then passes", func(t *testing.T) {
		t.Parallel()
		var logs testlog.Buffer
		var calls []time.Time
		var paused []int
		build := func(context.Context) error {
			calls = append(calls, time.Now())
			if len(calls) <= 2 {
				return fmt.Errorf("attempt %d: the server went away", len(calls))
			}
			return nil
		}
		pause := func(attempt int) time.Duration {
			paused = append(paused, attempt)
			return time.Duration(attempt) * 20 * time.Millisecond
		}
		buildClaimIndexes(context.Background(), build, pause, slog.New(slog.NewJSONHandler(&logs, nil)))
		if len(calls) != 3 || !slices.Equal(paused, []int{1, 2}) {
			t.Fatalf("the builder called the build %d times and paused after the attempts %v, want 3 calls and pauses after the attempts [1 2]", len(calls), paused)
		}
		for i, gap := range []time.Duration{calls[1].Sub(calls[0]), calls[2].Sub(calls[1])} {
			if want := time.Duration(i+1) * 20 * time.Millisecond; gap < want {
				t.Errorf("the attempt %d came %s after the one before, want at least the pause of %s", i+2, gap, want)
			}
		}
		retried := loggedMessages(t, logs.String(), claimIndexBuildRetried)
		if len(retried) != 2 {
			t.Fatalf("the builder logged %d retries, want 2:\n%s", len(retried), logs.String())
		}
		for i, line := range retried {
			next, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["next"]))
			if line["level"] != "WARN" || !strings.Contains(fmt.Sprint(line["error"]), "the server went away") || err != nil || next.Before(calls[i]) {
				t.Errorf("the retry line %v, want a WARN line with the failure's error and the time of the next attempt", line)
			}
		}
		if ended := loggedMessages(t, logs.String(), claimIndexBuildEnded); len(ended) != 1 || ended[0]["level"] != "INFO" || ended[0]["took"] == nil {
			t.Errorf("the builder logged the ends %v, want one INFO line with the build's duration", ended)
		}
	})
	t.Run("the daemon's stop", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			build func(context.Context) error
			// retries is the retry lines the builder logs before the stop: the stop comes once
			// they are logged.
			retries int
		}{
			{"in a pause after a build that never passes", func(context.Context) error { return errors.New("the server went away") }, 1},
			{"during a build", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var logs testlog.Buffer
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				called := make(chan struct{}, 1)
				build := func(ctx context.Context) error {
					called <- struct{}{}
					return tc.build(ctx)
				}
				done := make(chan struct{})
				go func() {
					defer close(done)
					buildClaimIndexes(ctx, build, func(int) time.Duration { return time.Hour }, slog.New(slog.NewJSONHandler(&logs, nil)))
				}()
				testwait.Receive(t, "the first attempt", called)
				testwait.Eventually(t, "the retry lines before the stop", func() bool {
					return len(loggedMessages(t, logs.String(), claimIndexBuildRetried)) == tc.retries
				})
				cancel()
				testwait.Receive(t, "the builder's return at the stop", done)
				if len(called) != 0 {
					t.Error("the builder tried the build again after the stop")
				}
				if retried := loggedMessages(t, logs.String(), claimIndexBuildRetried); len(retried) != tc.retries {
					t.Errorf("the builder logged %d retries, want %d:\n%s", len(retried), tc.retries, logs.String())
				}
			})
		}
	})
	t.Run("a name another relation holds", func(t *testing.T) {
		t.Parallel()
		var logs testlog.Buffer
		calls := 0
		build := func(context.Context) error {
			calls++
			return fmt.Errorf("%w: claims_architect is no index of claims but table claims_architect", store.ErrClaimIndexNameTaken)
		}
		buildClaimIndexes(context.Background(), build, func(int) time.Duration { return 0 }, slog.New(slog.NewJSONHandler(&logs, nil)))
		if calls != 1 {
			t.Errorf("the builder called the build %d times, want 1", calls)
		}
		refused := loggedMessages(t, logs.String(), claimIndexBuildRefused)
		if len(refused) != 1 || refused[0]["level"] != "ERROR" || !strings.Contains(fmt.Sprint(refused[0]["error"]), "table claims_architect") {
			t.Errorf("the builder logged %v, want one ERROR line naming the relation:\n%s", refused, logs.String())
		}
		if retried := loggedMessages(t, logs.String(), claimIndexBuildRetried); len(retried) != 0 {
			t.Errorf("the builder logged %v, want no retry", retried)
		}
	})
	t.Run("the default pauses", func(t *testing.T) {
		t.Parallel()
		var pauses []time.Duration
		for _, attempt := range []int{1, 2, 3, 6, 7, 8, 1000} {
			pauses = append(pauses, claimIndexPause(attempt))
		}
		want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 32 * time.Minute, time.Hour, time.Hour, time.Hour}
		if !slices.Equal(pauses, want) {
			t.Errorf("the pauses after the attempts 1, 2, 3, 6, 7, 8 and 1000 are %v, want %v", pauses, want)
		}
	})
}
