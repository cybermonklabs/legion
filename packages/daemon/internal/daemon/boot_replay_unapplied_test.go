package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// failingTerminalHandler applies every claim's ready and failure but the one of the issue fails,
// which it refuses with the error INFRA's daemon met on 2026-12-19, as a defect of the workflow
// does. It counts the facts it applied.
type failingTerminalHandler struct {
	mu      sync.Mutex
	fails   string
	applied []intake.Fact
}

func (h *failingTerminalHandler) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	issue := ""
	switch f := fact.(type) {
	case intake.ClaimReady:
		issue = f.Issue
	case intake.ClaimFailed:
		issue = f.Issue
	}
	if issue != "" && issue == h.fails {
		return intake.Result{}, errors.New("ask the merge forward of " + issue + "'s task servers again: its plan holds no such task")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.applied = append(h.applied, fact)
	return intake.Result{}, nil
}

// jsonLines is each JSON line of logged whose message is msg, decoded.
func jsonLines(t *testing.T, logged *testlog.Buffer, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		if entry["msg"] == msg {
			out = append(out, entry)
		}
	}
	return out
}

// unappliedLine and unappliedAlert are the ERROR line and the alert kind of a claim's terminal fact
// that the daemon could not apply (workflowRuntime.terminalUnapplied).
const (
	unappliedLine  = "legion daemon left a claim's terminal fact unapplied; the next boot applies it again"
	unappliedAlert = "terminal-fact-failed"
)

// terminalUnappliedRuntime is a runtime over its own database whose one handler refuses the
// terminal fact of fails ("" for none), logging to a buffer and alerting through a route with no
// topic, whose alert line that buffer holds too.
func terminalUnappliedRuntime(t *testing.T, fails string) (*workflowRuntime, *failingTerminalHandler, *testlog.Buffer) {
	t.Helper()
	logged := &testlog.Buffer{}
	log := slog.New(slog.NewJSONHandler(logged, nil))
	alerts, err := alertline.NewRoute(t.Context(), log, "LEGION", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := &failingTerminalHandler{fails: fails}
	return &workflowRuntime{pool: isolatedOutboxPool(t), handlers: []intake.Handler{handler}, log: log, alerts: alerts,
		dispatchProject: "LEGION", failed: make(chan error, 1)}, handler, logged
}

// A boot's replay of the stored claims' terminal facts goes on past one that fails to apply, as
// INFRA-8856's planner's ready failed on 2026-12-19 and stopped INFRA's daemon at every start: the
// fact stays unapplied (no processed_events row, so the next boot applies it again), the replay
// applies the facts after it, the daemon logs it at ERROR with the claim, its launch and the error,
// and raises one alert of it for the boot. A second replay in the same boot logs it again and raises
// no second alert. The control applies every fact, and logs and alerts nothing.
//
// The fault it catches is the replay returning the fact's error, which the boot turns into an exit
// (daemon.go's settle): the red run on main fails at the replay's answer.
func TestABootReplayGoesOnPastATerminalFactThatFailsAndLeavesItUnapplied(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fails string
	}{
		{name: "the ready of LEGION-3 fails", fails: "LEGION-3"},
		{name: "the control: every fact applies"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, handler, logged := terminalUnappliedRuntime(t, tc.fails)
			// LEGION-1 ready, LEGION-2 failed, LEGION-3 ready, LEGION-4 failed: the failing ready is
			// not the last, so the fact after it shows the replay went on.
			claims := terminalClaims(t, "legion", 4)
			if err := w.replayTerminal(t.Context(), claims, bootTimeout); err != nil {
				t.Fatalf("the replay = %v, want the boot to go on", err)
			}
			ids := make([]string, len(claims))
			for i, c := range claims {
				ids[i] = terminalEventID(c, c.State)
			}
			applied, err := intake.Applied(t.Context(), w.pool, terminalSource, ids)
			if err != nil {
				t.Fatal(err)
			}
			for i, c := range claims {
				if want := c.Issue != tc.fails; applied[ids[i]] != want {
					t.Errorf("the fact of %s (%s) applied %t, want %t", c.Issue, c.State, applied[ids[i]], want)
				}
			}
			wantApplied := len(claims)
			if tc.fails != "" {
				wantApplied--
			}
			if got := len(handler.applied); got != wantApplied {
				t.Errorf("the handler applied %d facts, want %d", got, wantApplied)
			}
			errorsLogged := jsonLines(t, logged, unappliedLine)
			alerted := jsonLines(t, logged, alertline.Message)
			if tc.fails == "" {
				if len(errorsLogged) != 0 || len(alerted) != 0 {
					t.Errorf("the control logged %+v and alerted %+v, want neither", errorsLogged, alerted)
				}
				return
			}
			failing := claims[2]
			if len(errorsLogged) != 1 || errorsLogged[0]["level"] != "ERROR" || errorsLogged[0]["claim"] != string(failing.Token) ||
				errorsLogged[0]["launch"] != float64(failing.Generation) || !strings.Contains(logText(errorsLogged[0]["error"]), "its plan holds no such task") {
				t.Errorf("the ERROR lines = %+v, want one naming claim %s, launch %d and the fact's error", errorsLogged, failing.Token, failing.Generation)
			}
			if len(alerted) != 1 || alerted[0]["kind"] != unappliedAlert || alerted[0]["issue"] != "LEGION-3" ||
				!strings.Contains(logText(alerted[0]["key"]), terminalEventID(failing, failing.State)) {
				t.Errorf("the alert lines = %+v, want one %s alert of LEGION-3 keyed by its fact", alerted, unappliedAlert)
			}

			if err := w.replayTerminal(t.Context(), claims, bootTimeout); err != nil {
				t.Fatalf("the second replay = %v, want the boot to go on", err)
			}
			if got := len(jsonLines(t, logged, unappliedLine)); got != 2 {
				t.Errorf("after a second replay the ERROR lines number %d, want 2: each failure is logged", got)
			}
			if got := len(jsonLines(t, logged, alertline.Message)); got != 1 {
				t.Errorf("after a second replay the alert lines number %d, want 1: one alert of a fact for each boot", got)
			}
		})
	}
}

// The live apply of a claim's ready that fails no longer ends the workflow (w.failed): the fact
// stays unapplied for the next boot, and the daemon logs it at ERROR and raises its alert, as the
// replay does.
func TestALiveTerminalFactThatFailsLeavesTheWorkflowRunning(t *testing.T) {
	t.Parallel()
	w, _, logged := terminalUnappliedRuntime(t, "LEGION-1")
	c := terminalClaims(t, "legion", 1)[0]
	w.terminal(c, supervise.StateReady)
	select {
	case err := <-w.failed:
		t.Fatalf("the failed live apply ended the workflow with %v, want it to go on", err)
	default:
	}
	if got := len(jsonLines(t, logged, unappliedLine)); got != 1 {
		t.Errorf("the ERROR lines number %d, want 1", got)
	}
	if got := len(jsonLines(t, logged, alertline.Message)); got != 1 {
		t.Errorf("the alert lines number %d, want 1", got)
	}
}

// logText is a log field v as text, "" for one that is no string.
func logText(v any) string {
	s, _ := v.(string)
	return s
}
