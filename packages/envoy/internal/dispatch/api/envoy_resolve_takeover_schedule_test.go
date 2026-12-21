package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// A listener's take-over is meant to end within 10 seconds (listenerTakeoverWindow), so a sender
// that made its first try as one began has to try again soon after it ends: for every end up to
// 9.75 s after the first try, the sender's first try at or after that end is planned within 10 s of
// the first. The tries are read on a fake clock (triesOnAFakeClock), so each try stands at the
// moment the schedule planned it (takeoverRetry.again), whatever a try would cost on a machine. An
// end in the last quarter second before 10 s meets the try planned at 11.75 s, inside the
// 12-second window; this test leaves that band out.
func TestEveryTakeOverEndUpTo9750msAfterTheFirstTryMeetsATryPlannedWithin10s(t *testing.T) {
	t.Parallel()
	const lastEnd, within = 9750 * time.Millisecond, 10 * time.Second
	tries, _ := triesOnAFakeClock(t)
	for end := time.Duration(0); end <= lastEnd; end += time.Millisecond {
		next, _ := slices.BinarySearch(tries, end)
		if next == len(tries) {
			t.Fatalf("a take-over that ended %v after the first try meets no later try: the sender tried at %v", end, tries)
		}
		if tries[next] > within {
			t.Fatalf("a take-over that ended %v after the first try meets the try planned %v after it, past %v: the sender tried at %v",
				end, tries[next], within, tries)
		}
	}
}

// Each wait a sender makes through a take-over is logged as it ends, with the route the sender
// tries, the try the wait comes before, counted from 1 after the first try, and the moment the
// schedule put that try at, from the first: an operator reads a take-over's tries from the log, and
// the row that drives a take-over between two processes reads from it which planned try the
// listener accepted.
func TestEachTakeOverWaitLogsTheTryItComesBeforeAndWhenItWasPlanned(t *testing.T) {
	t.Parallel()
	tries, logged := triesOnAFakeClock(t)
	var lines []takeoverRetryLine
	for text := range strings.Lines(logged) {
		var line takeoverRetryLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("read the logged line %q: %v", text, err)
		}
		lines = append(lines, line)
	}
	if len(lines) != len(tries)-1 {
		t.Fatalf("the sender logged %d lines over %d tries, want one before each try after the first: %+v; the sender tried at %v",
			len(lines), len(tries), lines, tries)
	}
	for index, line := range lines {
		if want := (takeoverRetryLine{Target: scheduleTarget, Try: index + 1, Planned: tries[index+1]}); line != want {
			t.Fatalf("line %d reads %+v, want %+v: the sender tried at %v", index+1, line, want, tries)
		}
	}
}

// takeoverRetryLine is what one line takeoverRetry.again logged says, as the JSON handler writes
// it: a duration as its nanoseconds.
type takeoverRetryLine struct {
	Target  string        `json:"target"`
	Try     int           `json:"try"`
	Planned time.Duration `json:"planned"`
}

// scheduleTarget is the route the sender triesOnAFakeClock runs tries.
const scheduleTarget = "session:schedule"

// triesOnAFakeClock is when a sender whose every try meets a take-over tries, from its first try
// until its window closes, read on a fake clock that moves to each wait as the sender arms it, and
// what its server logged meanwhile, one JSON object a line.
func triesOnAFakeClock(t *testing.T) ([]time.Duration, string) {
	t.Helper()
	fake := clocktest.New(time.Unix(0, 0).UTC())
	fake.MoveAtEachArm(t)
	var logged bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logged, nil))
	takeover := (&server{deps: Deps{Clock: fake, Logger: logger}}).newTakeoverRetry(scheduleTarget)
	var tries []time.Duration
	if err := takeover.retry(context.Background(), func() string {
		tries = append(tries, fake.Now().Sub(takeover.first))
		return listenerUnreachablePrefix + "service starting"
	}, nil); err != nil {
		t.Fatalf("a sender with nothing to renew ended its tries with %v", err)
	}
	return tries, logged.String()
}
