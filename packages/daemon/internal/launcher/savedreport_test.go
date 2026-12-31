package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestASavedReportGetsTheDaemonsFinalAnswer(t *testing.T) {
	t.Parallel()
	const file = `{"kind":"report","body":"{\"summary\": \"<b> & \\u003c\"}","nobody_knows":[1.0]}`
	for name, tc := range map[string]struct {
		answer func(id string) shimwire.Frame
		status int
		body   string
		says   string
	}{
		"a receipt": {
			answer: func(id string) shimwire.Frame {
				return shimwire.LauncherSavedReportAnswer{ID: id, Status: 200, Body: "{\"id\": \"r1\"}\n"}
			},
			status: 200, body: "{\"id\": \"r1\"}\n",
		},
		"a refusal": {
			answer: func(id string) shimwire.Frame {
				return shimwire.LauncherSavedReportAnswer{ID: id, Status: 403, Body: `{"code":"NOT_YOURS"}`}
			},
			status: 403, body: `{"code":"NOT_YOURS"}`,
		},
		"no final answer": {
			answer: func(id string) shimwire.Frame {
				return shimwire.LauncherSavedReportAnswer{ID: id, Error: "Dispatch is away"}
			},
			says: "Dispatch is away",
		},
		"an answer that says nothing": {
			answer: func(id string) shimwire.Frame { return shimwire.LauncherSavedReportAnswer{ID: id} },
			says:   "status",
		},
		"the answer to another line": {
			answer: func(id string) shimwire.Frame { return shimwire.LauncherTurnEndedAnswer{ID: id} },
			says:   "LauncherTurnEndedAnswer",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := commandManager(t)
			toDaemon, launcherWrites := io.Pipe()
			t.Cleanup(func() { _ = toDaemon.Close() })
			calls := &agentCalls{conn: launcherWrites, waits: map[string]chan shimwire.Frame{}}
			m.mu.Lock()
			m.writer, m.agentRuns, m.agentCalls = shimwire.NewWriter(launcherWrites), true, calls
			m.mu.Unlock()
			go func() {
				defer m.agentCallsEnded(calls)
				line, err := shimwire.NewReader(toDaemon).ReadLine()
				if err != nil {
					return
				}
				frame, err := shimwire.Decode(line)
				sent, ok := frame.(shimwire.LauncherSavedReport)
				if err != nil || !ok || sent.ID == "" || sent.Generation != 7 || string(sent.Request) != file {
					t.Errorf("the daemon got %s (%v), want the generation 7 and the saved file as it is", line, err)
				}
				if answer := tc.answer(sent.ID); !m.agentAnswerFrame(calls)(answer) {
					t.Errorf("the launcher takes %#v for a command", answer)
				}
			}()
			status, body, err := (&agentDaemon{m: m, generation: 7}).SendReport(t.Context(), "r1", json.RawMessage(file))
			if tc.says != "" {
				if err == nil || !strings.Contains(err.Error(), tc.says) {
					t.Fatalf("got the status %d and the error %v, want an error that says %q: the runner takes an answer without an error as final", status, err, tc.says)
				}
				return
			}
			if err != nil || status != tc.status || body != tc.body {
				t.Fatalf("got the status %d, the body %q and the error %v, want %d and %q", status, body, err, tc.status, tc.body)
			}
		})
	}
}

func TestADaemonThatDoesNotKnowSavedReportsGetsNone(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	written := &lockedBuffer{}
	m.mu.Lock()
	m.writer = shimwire.NewWriter(written)
	m.agentCalls = &agentCalls{waits: map[string]chan shimwire.Frame{}}
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, _, err := (&agentDaemon{m: m, generation: 7}).SendReport(ctx, "r1", json.RawMessage("{}")); !errors.Is(err, errNoAgentRuns) {
		t.Fatalf("got the error %v, want errNoAgentRuns", err)
	}
	if written.String() != "" {
		t.Fatalf("the launcher sent %s to a daemon that ends the connection on an unknown line", written.String())
	}
}

func TestASavedWaitGoesToADaemonThatTakesThem(t *testing.T) {
	t.Parallel()
	if !newRig(t).hello.SavedWaits {
		t.Error("the launcher does not say that it sends saved waits, so the daemon takes none")
	}
	wait := launcherwire.SavedWait{Key: "wait-1", Body: `{"waiting_on": "<b>", "wake_at": "2026-12-31T09:00:00Z", "own_job": true}`, Issue: "LEG-7",
		Attempt: "a1", Launch: 1, BindingID: "b", Session: "s", SavedAt: time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC)}
	m := commandManager(t)
	toDaemon, launcherWrites := io.Pipe()
	t.Cleanup(func() { _ = toDaemon.Close() })
	calls := &agentCalls{conn: launcherWrites, waits: map[string]chan shimwire.Frame{}}
	m.mu.Lock()
	m.writer, m.agentRuns, m.agentCalls = shimwire.NewWriter(launcherWrites), true, calls
	m.mu.Unlock()
	daemon := &agentDaemon{m: m, generation: 7}
	bounded, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	defer context.AfterFunc(bounded, func() { _ = toDaemon.Close() })()
	if _, _, err := daemon.DeclareWait(bounded, wait); !errors.Is(err, agentrun.ErrWaitNotTaken) {
		t.Fatalf("a daemon that takes no waits gave the error %v, want ErrWaitNotTaken: any other one holds the ends of turns back", err)
	}

	m.mu.Lock()
	m.declaredWaits = true
	m.mu.Unlock()
	go func() {
		defer m.agentCallsEnded(calls)
		line, err := shimwire.NewReader(toDaemon).ReadLine()
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		sent, ok := frame.(shimwire.LauncherSavedReport)
		if err != nil || !ok || sent.Generation != 7 {
			t.Errorf("the daemon got %s (%v), want a saved request of the generation 7", line, err)
			return
		}
		if got, err := launcherwire.DecodeSavedRequest(sent.Request); err != nil || got != launcherwire.SavedRequest(wait) {
			t.Errorf("the daemon got the request %+v (%v), want the wait %+v", got, err, wait)
		}
		m.agentAnswerFrame(calls)(shimwire.LauncherSavedReportAnswer{ID: sent.ID, Status: 409, Body: `{"code":"RUN_REPORT_CONFLICT"}`})
	}()
	status, body, err := daemon.DeclareWait(bounded, wait)
	if err != nil || status != 409 || body != `{"code":"RUN_REPORT_CONFLICT"}` {
		t.Fatalf("got the status %d, the body %q and the error %v, want the daemon's final answer", status, body, err)
	}
}
