package dispatchlauncher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
)

func TestTaskStartReportsOnlyUnansweredLaunchesOfThisSession(t *testing.T) {
	saved := t.TempDir()
	const (
		pending  = "11111111-1111-4111-8111-111111111111"
		answered = "22222222-2222-4222-8222-222222222222"
		foreign  = "33333333-3333-4333-8333-333333333333"
		wait     = "44444444-4444-4444-8444-444444444444"
		nonfinal = "55555555-5555-4555-8555-555555555555"
		query    = "reported=aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa%3A3&reported=eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee%3A4"
	)
	startSavedReport(t, saved, pending, startSession, startAttemptA, 3, 1)
	startSavedReport(t, saved, answered, startSession, startAttemptA, 5, 2)
	startSavedAnswer(t, saved, answered, 200, `{"status":"historical"}`)
	startSavedReport(t, saved, foreign, "other-session", startAttemptB, 7, 3)
	startSavedWait(t, saved, wait, startSession, startAttemptB, 8, 4)
	startSavedReport(t, saved, nonfinal, startSession, startAttemptB, 4, 5)
	startSavedAnswer(t, saved, nonfinal, 503, `{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"}`)

	launcher := startAgent(t, saved, startSession)
	d := &startDoer{t: t, launcher: launcher, clock: startNewClock(t), script: []startReply{{check: func(req *http.Request) startReply {
		if req.URL.RawQuery != query {
			return startReply{status: 200, body: strings.Replace(startTaskBody, "Build the widget.", "Already reported.", 1)}
		}
		return startReply{status: 200, body: startTaskBody}
	}}}}
	result, err := TaskStart(t.Context(), launcher.Socket, "", startBaseURL, d, d.clock)
	d.startAssert(t, 1, query)
	launcher.startAssertAgent(t, 1)
	if err != nil || result.Text != "Build the widget.\n" {
		t.Errorf("task start gave %#v, %v, want the next launch's text", result, err)
	}
}

func TestTaskStartRetriesFor90SecondsWithTheSameWholeQuery(t *testing.T) {
	for _, test := range []struct{ name, before string }{
		{"writes failure without started", `{"state":"failed","reason":"previous failure","session":"s","at":"2027-01-01T15:00:00Z"}`},
		{"preserves started bytes", " \n" + startStartedJSON},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved := t.TempDir()
			startWrite(t, saved, "task.json", test.before)
			const first = "11111111-1111-4111-8111-111111111111"
			const second = "22222222-2222-4222-8222-222222222222"
			startSavedReport(t, saved, first, startSession, startAttemptA, 2, 1)
			startSavedReport(t, saved, second, startSession, startAttemptB, 4, 2)
			launcher := startAgent(t, saved, startSession)
			clock := startNewClock(t)
			d := &startDoer{t: t, launcher: launcher, clock: clock, script: []startReply{
				{check: func(*http.Request) startReply {
					startSavedAnswer(t, saved, first, 200, `{"status":"accepted"}`)
					return startReply{status: 429}
				}},
				{status: 500}, {err: io.EOF}, {status: 503}, {err: io.ErrUnexpectedEOF}, {status: 429}, {status: 504},
			}}
			done := startAsync(t.Context(), d)
			startAwaitTimer(t, clock, done, 35*time.Second)
			startAwaitTimer(t, clock, done, 90*time.Second)
			for _, seconds := range []int{1, 2, 4, 8, 16, 32, 27} {
				delay := time.Duration(seconds) * time.Second
				startAwaitTimer(t, clock, done, delay)
				clock.startAdvance(delay)
			}
			outcome := <-done
			problem := startError(t, outcome.err, "TASK_START_TIMEOUT", 1)
			if !strings.Contains(problem.Detail, "90 seconds") || outcome.result.Text != "" {
				t.Errorf("timeout = %#v, %v, want deadline reason and no task text", outcome.result, outcome.err)
			}
			launcher.startAssertAgent(t, 1)
			d.startAssert(t, 7, "reported=aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa%3A2&reported=eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee%3A4")
			if len(d.calls) == 7 {
				for i, seconds := range []int{0, 1, 3, 7, 15, 31, 63} {
					if since := d.calls[i].at.Sub(d.calls[0].at); since != time.Duration(seconds)*time.Second {
						t.Errorf("try %d at %s, want %d seconds", i+1, since, seconds)
					}
				}
				if elapsed := clock.Now().Sub(d.calls[0].at); elapsed != 90*time.Second {
					t.Errorf("elapsed = %s, want 90 seconds", elapsed)
				}
			}
			data := startRead(t, saved, "task.json")
			if strings.Contains(test.name, "preserves") {
				if data != test.before {
					t.Errorf("timed-out read changed started task: %q", data)
				}
			} else {
				startAssertFailed(t, data, launcherwire.TaskFailed{Reason: problem.Detail, Session: startSession, At: startTime(t, "2027-01-01T16:01:30Z")})
			}
		})
	}
}

func TestTaskStartDoesNotRetryA403(t *testing.T) {
	for _, test := range []struct{ name, before string }{
		{"writes failure without started", ""},
		{"preserves started bytes", " \n" + startStartedJSON},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved := t.TempDir()
			if test.before != "" {
				startWrite(t, saved, "task.json", test.before)
			}
			launcher := startAgent(t, saved, startSession)
			clock := startNewClock(t)
			d := &startDoer{t: t, launcher: launcher, clock: clock, script: []startReply{{status: 403, body: startForbidden}}}
			done := startAsync(t.Context(), d)
			startAwaitTimer(t, clock, done, 35*time.Second)
			startAwaitTimer(t, clock, done, 90*time.Second)
			var outcome startOutcome
			select {
			case outcome = <-done:
			case d := <-clock.scheduled:
				t.Fatalf("a 403 scheduled a retry after %s", d)
			}
			startError(t, outcome.err, "RUN_REPORT_FORBIDDEN", 1)
			if outcome.result.Text != "" {
				t.Errorf("403 gave task text: %q", outcome.result.Text)
			}
			d.startAssert(t, 1, "")
			launcher.startAssertAgent(t, 1)
			data := startRead(t, saved, "task.json")
			if test.before == "" {
				startAssertFailed(t, data, launcherwire.TaskFailed{Reason: "The session credential cannot read this task.", Session: startSession, At: startTime(t, "2027-01-01T16:00:00Z")})
			} else if data != test.before {
				t.Errorf("403 changed started task: %q", data)
			}
		})
	}
}

func TestTaskStartEarlierNoticePrecedesTaskTextOnlyAfterSuccess(t *testing.T) {
	for _, test := range []struct {
		name, body, reason string
		status, report     int
	}{
		{name: "historical", body: startTaskBody, status: 200, report: 200, reason: `{"status":"historical"}`},
		{name: "refused", body: startTaskBody, status: 200, report: 409, reason: `{"code":"RUN_REPORT_CONFLICT"}`},
		{name: "pending", body: startTaskBody, status: 200},
		{name: "accepted counts", body: startTaskBody, status: 200, report: 201, reason: `{"status":"accepted"}`},
		{name: "no notice on 404", body: startNotReady, status: 404},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved := t.TempDir()
			const (
				latest = "11111111-1111-4111-8111-111111111111"
				older  = "22222222-2222-4222-8222-222222222222"
				wait   = "33333333-3333-4333-8333-333333333333"
				other  = "44444444-4444-4444-8444-444444444444"
			)
			startSavedReport(t, saved, latest, startSession, startAttemptA, 1, 4)
			startSavedReport(t, saved, older, startSession, startAttemptA, 1, 1)
			startSavedReport(t, saved, other, startSession, startAttemptB, 1, 6)
			startSavedWait(t, saved, wait, startSession, startAttemptA, 1, 5)
			if test.name == "accepted counts" {
				startSavedAnswer(t, saved, older, 200, `{"status":"accepted"}`)
			} else {
				startSavedAnswer(t, saved, older, 409, `{"code":"RUN_REPORT_CONFLICT"}`)
			}
			startSavedAnswer(t, saved, other, 200, `{"status":"historical"}`)
			if test.report != 0 {
				startSavedAnswer(t, saved, latest, test.report, test.reason)
			}
			launcher := startAgent(t, saved, startSession)
			body := strings.Replace(test.body, `"launch":1`, `"launch":2`, 1)
			d := &startDoer{t: t, launcher: launcher, clock: startNewClock(t), script: []startReply{{status: test.status, body: body}}}
			result, err := TaskStart(t.Context(), launcher.Socket, "", startBaseURL, d, d.clock)
			query := ""
			if test.report == 0 {
				query = "reported=aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa%3A1"
			}
			d.startAssert(t, 1, query)
			launcher.startAssertAgent(t, 1)
			if test.status == 404 {
				startError(t, err, "NO_TASK_READY", 1)
				if result.Text != "" {
					t.Errorf("404 printed earlier notice: %q", result.Text)
				}
				if _, err := os.Stat(filepath.Join(saved, "task.json")); !os.IsNotExist(err) {
					t.Errorf("404 created task.json: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(result.Text, "\n\nBuild the widget.\n") || !strings.Contains(result.Text, wait+".json") || strings.Contains(result.Text, older+".json") || strings.Contains(result.Text, other+".json") {
				t.Errorf("text = %q, want only eligible notices before the unchanged task text", result.Text)
			}
			if test.name == "accepted counts" {
				if strings.Contains(result.Text, latest+".json") {
					t.Errorf("accepted report appeared in a notice: %q", result.Text)
				}
			} else if !strings.HasPrefix(result.Text, "An earlier start of this work saved a report that does not count.") || !strings.Contains(result.Text, latest+".json") {
				t.Errorf("text = %q, want the newest eligible report notice first", result.Text)
			}
		})
	}
}

type startStalledBody struct {
	ctx     context.Context
	reading chan struct{}
}

func (b startStalledBody) Read([]byte) (int, error) {
	close(b.reading)
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (b startStalledBody) Close() error { return nil }

func TestTaskStartDeadlineIncludesWithheldHeadersAndStalledBody(t *testing.T) {
	for _, part := range []string{"headers", "body"} {
		t.Run(part, func(t *testing.T) {
			saved := t.TempDir()
			launcher := startAgent(t, saved, startSession)
			clock := startNewClock(t)
			reading := make(chan struct{})
			d := &startDoer{t: t, launcher: launcher, clock: clock, script: []startReply{{check: func(req *http.Request) startReply {
				if part == "body" {
					return startReply{status: 200, reader: startStalledBody{ctx: req.Context(), reading: reading}}
				}
				close(reading)
				<-req.Context().Done()
				return startReply{err: req.Context().Err()}
			}}}}
			done := startAsync(t.Context(), d)
			startAwaitTimer(t, clock, done, 35*time.Second)
			startAwaitTimer(t, clock, done, 90*time.Second)
			select {
			case <-reading:
			case outcome := <-done:
				t.Fatalf("task start did not wait for response %s: %#v, %v", part, outcome.result, outcome.err)
			}
			clock.startAdvance(90 * time.Second)
			outcome := <-done
			problem := startError(t, outcome.err, "TASK_START_TIMEOUT", 1)
			if !errors.Is(outcome.err, context.DeadlineExceeded) || outcome.result.Text != "" {
				t.Errorf("got %#v, %v at deadline, want timeout without task text", outcome.result, outcome.err)
			}
			d.startAssert(t, 1, "")
			startAssertFailed(t, startRead(t, saved, "task.json"), launcherwire.TaskFailed{
				Reason: problem.Detail, Session: startSession, At: startTime(t, "2027-01-01T16:01:30Z"),
			})
		})
	}
}

func TestTaskStartRejectsIncompleteSuccess(t *testing.T) {
	for _, body := range []string{`{}`, strings.Replace(startTaskBody, `"launch":1`, `"launch":0`, 1), `{} {}`} {
		t.Run(fmt.Sprintf("body length %d", len(body)), func(t *testing.T) {
			saved := t.TempDir()
			startWrite(t, saved, "task.json", startStartedJSON)
			launcher := startAgent(t, saved, startSession)
			d := &startDoer{t: t, launcher: launcher, clock: startNewClock(t), script: []startReply{{status: 200, body: body}}}
			result, err := TaskStart(t.Context(), launcher.Socket, "", startBaseURL, d, d.clock)
			startError(t, err, "TASK_START_INVALID_ANSWER", 1)
			if result.Text != "" {
				t.Errorf("invalid 200 produced output %q", result.Text)
			}
			if current := startRead(t, saved, "task.json"); current != startStartedJSON {
				t.Errorf("invalid 200 replaced existing task: %q", current)
			}
			d.startAssert(t, 1, "")
		})
	}
}
