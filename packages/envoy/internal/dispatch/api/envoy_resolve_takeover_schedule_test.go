package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	tries, _ := triesOnAFakeClock(t, 0)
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
// tries, the try the wait comes before, counted from 1 after the first try, the moment the
// schedule put that try at and the moment it starts, both from the first: an operator reads a
// take-over's tries from the log, and the row that drives a take-over between two processes reads
// from it which try the listener accepted, when it was planned and when it started. Tries that take
// no time start where the schedule put them.
func TestEachTakeOverWaitLogsTheTryItComesBeforeAndWhenItWasPlanned(t *testing.T) {
	t.Parallel()
	tries, logged := triesOnAFakeClock(t, 0)
	lines := takeoverRetryLines(t, logged)
	if len(lines) != len(tries)-1 {
		t.Fatalf("the sender logged %d lines over %d tries, want one before each try after the first: %+v; the sender tried at %v",
			len(lines), len(tries), lines, tries)
	}
	for index, line := range lines {
		if want := (takeoverRetryLine{Target: scheduleTarget, Try: index + 1, Planned: tries[index+1], Started: tries[index+1]}); line != want {
			t.Fatalf("line %d reads %+v, want %+v: the sender tried at %v", index+1, line, want, tries)
		}
	}
}

// The schedule sleeps each backoff after a try ends, so slow tries push every later try past the
// moment the schedule planned it, and the line says where each one started. With every try taking
// a second, as a listener that holds each 503 that long makes it, try 5, planned 5.75 s after the
// first, starts 10.75 s after it, past the 10 s a take-over is meant to end by; the window closes
// before a sixth.
func TestATakeOverWaitAfterSlowTriesLogsTheNextTryStartingPastItsPlan(t *testing.T) {
	t.Parallel()
	tries, logged := triesOnAFakeClock(t, time.Second)
	want := []takeoverRetryLine{
		{Target: scheduleTarget, Try: 1, Planned: 250 * time.Millisecond, Started: 1250 * time.Millisecond},
		{Target: scheduleTarget, Try: 2, Planned: 750 * time.Millisecond, Started: 2750 * time.Millisecond},
		{Target: scheduleTarget, Try: 3, Planned: 1750 * time.Millisecond, Started: 4750 * time.Millisecond},
		{Target: scheduleTarget, Try: 4, Planned: 3750 * time.Millisecond, Started: 7750 * time.Millisecond},
		{Target: scheduleTarget, Try: 5, Planned: 5750 * time.Millisecond, Started: 10750 * time.Millisecond},
	}
	if lines := takeoverRetryLines(t, logged); !slices.Equal(lines, want) {
		t.Fatalf("the sender logged %+v, want %+v: the sender tried at %v", lines, want, tries)
	}
}

// A direct message's first try is its first registry read, before its claim, so its lines count
// each later try's start from that read: a read the listener answers 503 "service starting" a
// second after it was made puts the try after the first wait 1.25 s after the first try, where the
// schedule planned it at 0.25 s. The server runs the production window on a fake clock, which the
// listener moves by that second while it holds the read and the test moves through the wait
// (answerWhileCallsAreHeld).
func TestADirectMessagesTakeOverLinesCountItsTriesFromItsFirstRegistryRead(t *testing.T) {
	t.Parallel()
	logged := &logBuffer{}
	listener := startTakeOverListener(t)
	clock := clocktest.New(time.Now())
	listener.calls.on(clock)
	handler, _, _ := newTestServer(t, testServerOptions{
		envoyURL: listener.server.URL, clock: clock, takeoverWindow: listenerTakeoverWindow,
		logger: slog.New(slog.NewJSONHandler(logged, nil)),
	})
	listener.play(takeOverAnswer{takeOverRegistry, func(l *takeOverListener, w http.ResponseWriter, r *http.Request, send resumeSend) {
		clock.Advance(time.Second)
		answerJSON(http.StatusServiceUnavailable, `{"error":"service starting"}`)(l, w, r, send)
	}})
	sent := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		sent <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/s1/messages",
			map[string]any{"body": "Sent as the listener starts", "delivery": "steer"}, "alice")
	}()
	response := answerWhileCallsAreHeld(t, clock, &listener.calls, sent)
	if response.Code != http.StatusCreated {
		t.Fatalf("send: status=%d body=%s", response.Code, response.Body.String())
	}
	if message := decodeBody[model.Message](t, response); len(message.Deliveries) != 1 || message.Deliveries[0].State != "sent" {
		t.Fatalf("deliveries = %#v, want attempt 1 sent once the listener answered", message.Deliveries)
	}
	want := []takeoverRetryLine{{Target: "session:s1", Try: 1, Planned: 250 * time.Millisecond, Started: 1250 * time.Millisecond}}
	if lines := takeoverRetryLines(t, logged.String()); !slices.Equal(lines, want) {
		t.Fatalf("the sender logged %+v, want %+v", lines, want)
	}
}

// takeoverRetryLine is what one line takeoverRetry.again logged says, as the JSON handler writes
// it: a duration as its nanoseconds.
type takeoverRetryLine struct {
	Target  string        `json:"target"`
	Try     int           `json:"try"`
	Planned time.Duration `json:"planned"`
	Started time.Duration `json:"started"`
}

// takeoverRetryLines is each line takeoverRetry.again wrote among logged, a JSON handler's output,
// one object a line, in the order they were written.
func takeoverRetryLines(t *testing.T, logged string) []takeoverRetryLine {
	t.Helper()
	var lines []takeoverRetryLine
	for text := range strings.Lines(logged) {
		var line struct {
			Msg string `json:"msg"`
			takeoverRetryLine
		}
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("read the logged line %q: %v", text, err)
		}
		if line.Msg == "dispatch: a sender tries again through a listener take-over" {
			lines = append(lines, line.takeoverRetryLine)
		}
	}
	return lines
}

// scheduleTarget is the route the sender triesOnAFakeClock runs tries.
const scheduleTarget = "session:schedule"

// triesOnAFakeClock is when a sender whose every try meets a take-over and lasts cost tries, from
// its first try until its window closes, read on a fake clock that moves to each wait as the sender
// arms it, and what its server logged meanwhile, one JSON object a line.
func triesOnAFakeClock(t *testing.T, cost time.Duration) ([]time.Duration, string) {
	t.Helper()
	fake := clocktest.New(time.Unix(0, 0).UTC())
	fake.MoveAtEachArm(t)
	var logged bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logged, nil))
	takeover := (&server{deps: Deps{Clock: fake, Logger: logger}}).newTakeoverRetry(scheduleTarget)
	var tries []time.Duration
	if err := takeover.retry(context.Background(), func() string {
		tries = append(tries, fake.Now().Sub(takeover.first))
		// The try lasts cost as a wait MoveAtEachArm ends, as a held listener call's window would:
		// an Advance here could race that goroutine's move to the wait before, which ends by setting
		// the fake back to that wait's moment. A wait on a context that never ends returns no error.
		_ = fake.Sleep(context.Background(), cost)
		return listenerUnreachablePrefix + "service starting"
	}, nil); err != nil {
		t.Fatalf("a sender with nothing to renew ended its tries with %v", err)
	}
	return tries, logged.String()
}
