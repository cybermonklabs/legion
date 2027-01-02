package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/alertline"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	unappliedLine  = "legion daemon left a claim's terminal fact unapplied"
	heldBackText   = "legion daemon held back a claim's fact behind an earlier one it left unapplied"
	unappliedAlert = "terminal-fact-failed"
)

type failingTerminalHandler struct {
	mu      sync.Mutex
	fails   string
	refusal error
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
		if h.refusal != nil {
			return intake.Result{}, h.refusal
		}
		return intake.Result{}, errors.New("ask the merge forward of " + issue + "'s task servers again: its plan holds no such task")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.applied = append(h.applied, fact)
	return intake.Result{}, nil
}

func (h *failingTerminalHandler) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.applied)
}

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

func alertsOnceThere(t *testing.T, logged *testlog.Buffer, want int) []map[string]any {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d alert lines", want), func() bool { return len(jsonLines(t, logged, alertline.Message)) >= want })
	return jsonLines(t, logged, alertline.Message)
}

func logText(v any) string {
	s, _ := v.(string)
	return s
}

func terminalUnappliedRuntime(t *testing.T, fails string, refusal error) (*workflowRuntime, *failingTerminalHandler, *testlog.Buffer) {
	t.Helper()
	logged := &testlog.Buffer{}
	log := slog.New(slog.NewJSONHandler(logged, nil))
	alerts, err := alertline.NewRoute(t.Context(), log, "LEGION", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := &failingTerminalHandler{fails: fails, refusal: refusal}
	return &workflowRuntime{pool: isolatedOutboxPool(t), handlers: []intake.Handler{handler}, log: log, alerts: alerts,
		dispatchProject: "LEGION", limits: replayLimits}, handler, logged
}

func appliedFacts(t *testing.T, w *workflowRuntime, claims []supervise.Claim) map[string]bool {
	t.Helper()
	ids := make([]string, len(claims))
	for i, c := range claims {
		ids[i] = terminalEventID(c, c.State)
	}
	applied, err := intake.Applied(t.Context(), w.pool, terminalSource, ids)
	if err != nil {
		t.Fatal(err)
	}
	return applied
}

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
			w, handler, logged := terminalUnappliedRuntime(t, tc.fails, nil)
			claims := terminalClaims(t, "legion", 4)
			if err := w.replayTerminal(t.Context(), claims, bootTimeout); err != nil {
				t.Fatalf("the replay = %v, want the boot to go on", err)
			}
			applied := appliedFacts(t, w, claims)
			for _, c := range claims {
				if want := c.Issue != tc.fails; applied[terminalEventID(c, c.State)] != want {
					t.Errorf("the fact of %s (%s) applied %t, want %t", c.Issue, c.State, applied[terminalEventID(c, c.State)], want)
				}
			}
			wantApplied := len(claims)
			if tc.fails != "" {
				wantApplied--
			}
			if got := handler.count(); got != wantApplied {
				t.Errorf("the handler applied %d facts, want %d", got, wantApplied)
			}
			errorsLogged := jsonLines(t, logged, unappliedLine)
			if tc.fails == "" {
				if alerted := jsonLines(t, logged, alertline.Message); len(errorsLogged) != 0 || len(alerted) != 0 {
					t.Errorf("the control logged %+v and alerted %+v, want neither", errorsLogged, alerted)
				}
				return
			}
			failing := claims[2]
			if len(errorsLogged) != 1 || errorsLogged[0]["level"] != "ERROR" || errorsLogged[0]["claim"] != string(failing.Token) ||
				errorsLogged[0]["launch"] != float64(failing.Generation) || !strings.Contains(logText(errorsLogged[0]["error"]), "its plan holds no such task") {
				t.Errorf("the ERROR lines = %+v, want one naming claim %s, launch %d and the fact's error", errorsLogged, failing.Token, failing.Generation)
			}
			if alerted := alertsOnceThere(t, logged, 1); len(alerted) != 1 || alerted[0]["kind"] != unappliedAlert ||
				alerted[0]["issue"] != "LEGION-3" || alerted[0]["key"] != terminalEventID(failing, failing.State) {
				t.Errorf("the alert lines = %+v, want one %s alert of LEGION-3 keyed by its event id alone", alerted, unappliedAlert)
			}

			if err := w.replayTerminal(t.Context(), claims, bootTimeout); err != nil {
				t.Fatalf("the second replay = %v, want the boot to go on", err)
			}
			if got, held := len(jsonLines(t, logged, unappliedLine)), len(jsonLines(t, logged, heldBackText)); got != 1 || held != 1 {
				t.Errorf("after a second replay the unapplied lines number %d and the held-back lines %d, want 1 and 1", got, held)
			}
			if got := len(jsonLines(t, logged, alertline.Message)); got != 1 {
				t.Errorf("after a second replay the alert lines number %d, want 1: one alert of a fact for each boot", got)
			}
		})
	}
}

func TestABootReplayLeavesTheTerminalFactOfAClaimInTaskCustodyToItsTaskObservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	worker := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	if _, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1},
		take.TeamRun, worker); err != nil {
		t.Fatal(err)
	}
	plain := terminalClaims(t, "legion", 2)
	custody := supervise.Claim{Token: worker, Project: "legion", Tree: custodyTestIssue, Issue: custodyTestIssue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateReady}
	claims := append([]supervise.Claim{custody}, plain...)
	logged := &testlog.Buffer{}
	log := slog.New(slog.NewJSONHandler(logged, nil))
	alerts, err := alertline.NewRoute(ctx, log, "LEGION", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := &failingTerminalHandler{}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, handlers: []intake.Handler{handler}, log: log, alerts: alerts,
		dispatchProject: "LEGION", limits: replayLimits}

	if err := w.replayTerminal(ctx, claims, bootTimeout); err != nil {
		t.Fatalf("the replay = %v, want the boot to go on", err)
	}
	applied := appliedFacts(t, w, claims)
	if applied[terminalEventID(custody, custody.State)] {
		t.Errorf("the replay applied %s of %s, a claim in task custody; want it left to the claim's task observation",
			terminalEventID(custody, custody.State), custody.Token)
	}
	for _, c := range plain {
		if !applied[terminalEventID(c, c.State)] {
			t.Errorf("the replay left %s of %s unapplied, want the fact of a claim outside task custody applied", terminalEventID(c, c.State), c.Token)
		}
	}
	if got := handler.count(); got != len(plain) {
		t.Errorf("the handler applied %d facts, want %d", got, len(plain))
	}
	if lines := jsonLines(t, logged, taskCustodyTerminalLine); len(lines) != 1 || lines[0]["count"] != float64(1) {
		t.Errorf("the custody lines = %+v, want one that counts one claim", lines)
	}
}

func TestALiveTerminalFactThatFailsLeavesTheWorkflowRunning(t *testing.T) {
	t.Parallel()
	w, _, logged := terminalUnappliedRuntime(t, "LEGION-1", nil)
	c := terminalClaims(t, "legion", 1)[0]
	w.terminal(c, supervise.StateReady)
	if got := len(jsonLines(t, logged, unappliedLine)); got != 1 {
		t.Errorf("the ERROR lines number %d, want 1", got)
	}
	if got := len(alertsOnceThere(t, logged, 1)); got != 1 {
		t.Errorf("the alert lines number %d, want 1", got)
	}
}

func TestALiveTerminalFactThatFailsOnceForATransientCauseIsApplied(t *testing.T) {
	t.Parallel()
	w, handler, logged := terminalUnappliedRuntime(t, "LEGION-1", nil)
	refused := false
	handler.fails, handler.refusal = "", nil
	w.handlers = []intake.Handler{applyFunc(func(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
		if _, ok := fact.(intake.ClaimReady); ok && !refused {
			refused = true
			return intake.Result{}, &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
		}
		return handler.Apply(ctx, tx, fact)
	})}
	c := terminalClaims(t, "legion", 1)[0]
	w.terminal(c, supervise.StateReady)
	if !appliedFacts(t, w, []supervise.Claim{c})[terminalEventID(c, c.State)] {
		t.Errorf("the ready refused once with 40P01 is unapplied after its live apply returned, want it tried again and applied")
	}
	if got := len(jsonLines(t, logged, unappliedLine)); got != 0 {
		t.Errorf("the ERROR lines number %d, want none", got)
	}
}

func TestALiveReadyThatFailsIsNotOvertakenByTheClaimsFailure(t *testing.T) {
	t.Parallel()
	w, handler, logged := terminalUnappliedRuntime(t, "LEGION-1", errors.New("planted: the ready is refused"))
	ready := terminalClaims(t, "legion", 1)[0]
	w.terminal(ready, supervise.StateReady)
	failed := ready
	failed.State, failed.FailureCause, failed.Budgets = supervise.StateFailed, supervise.CauseDied, supervise.Budgets{Deaths: 3}
	handler.fails = ""
	w.terminal(failed, supervise.StateFailed)
	if err := w.replayTerminal(t.Context(), []supervise.Claim{failed}, bootTimeout); err != nil {
		t.Fatalf("the replay = %v", err)
	}
	if applied := appliedFacts(t, w, []supervise.Claim{ready, failed}); applied[terminalEventID(failed, failed.State)] {
		t.Errorf("the claim's failure applied over its unapplied ready in the same boot, want it held back")
	}
	if got := len(jsonLines(t, logged, heldBackText)); got != 2 {
		t.Errorf("the held-back lines number %d, want 2: the live failure and its replay", got)
	}
}

func TestABootReplayEndsTheBootOnAStoreFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal error
	}{
		{"57P01 administrator shutdown", &pgconn.PgError{Severity: "FATAL", Code: "57P01", Message: "terminating connection due to administrator command"}},
		{"42703 undefined column", &pgconn.PgError{Severity: "ERROR", Code: "42703", Message: `column "x" does not exist`}},
		{"control: a deadline", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _, logged := terminalUnappliedRuntime(t, "LEGION-1", tc.refusal)
			if err := w.replayTerminal(t.Context(), terminalClaims(t, "legion", 1), bootTimeout); err == nil {
				t.Errorf("the replay skipped a fact the store failed (%v) and the boot goes on, want the boot to end", tc.refusal)
			}
			if got := len(jsonLines(t, logged, unappliedLine)); got != 0 {
				t.Errorf("the unapplied lines number %d, want none: the failure is the store's", got)
			}
		})
	}
}

type waitingHandler struct{ waiting chan struct{} }

func (h waitingHandler) Apply(ctx context.Context, _ pgx.Tx, _ intake.Fact) (intake.Result, error) {
	select {
	case h.waiting <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return intake.Result{}, ctx.Err()
}

func TestABootReplayStillEndsTheBootAtItsBudgetAndAtTheStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop bool
	}{
		{name: "the fact runs past its budget"},
		{name: "the daemon stops while the fact waits", stop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _, logged := terminalUnappliedRuntime(t, "", nil)
			waiting := make(chan struct{}, 1)
			w.handlers = []intake.Handler{waitingHandler{waiting: waiting}}
			c := terminalClaims(t, "legion", 1)[0]
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			budget := time.Second
			if tc.stop {
				budget = bootTimeout
				go func() {
					<-waiting
					stop()
				}()
			}
			err := w.replayTerminal(ctx, []supervise.Claim{c}, budget)
			switch {
			case err == nil:
				t.Errorf("the replay = nil, want the boot to end")
			case !tc.stop && !errors.Is(err, context.DeadlineExceeded):
				t.Errorf("the replay = %v, want an error that wraps the deadline", err)
			}
			if appliedFacts(t, w, []supervise.Claim{c})[terminalEventID(c, c.State)] {
				t.Errorf("the fact is applied, want it unapplied")
			}
			if got, alerted := len(jsonLines(t, logged, unappliedLine)), len(jsonLines(t, logged, alertline.Message)); got != 0 || alerted != 0 {
				t.Errorf("the unapplied lines number %d and the alert lines %d, want none", got, alerted)
			}
		})
	}
}

func TestABootAlertsOfTenFactsOfAKindAndThenOnceThatMoreWereLeft(t *testing.T) {
	t.Parallel()
	w, _, logged := terminalUnappliedRuntime(t, "", nil)
	w.handlers = []intake.Handler{applyFunc(func(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
		return intake.Result{}, errors.New("planted: every fact is refused")
	})}
	claims := terminalClaims(t, "legion", 12)
	if err := w.replayTerminal(t.Context(), claims, bootTimeout); err != nil {
		t.Fatalf("the replay = %v", err)
	}
	if got := len(jsonLines(t, logged, unappliedLine)) + len(jsonLines(t, logged, "legion daemon left a claim's terminal fact unapplied; the next boot applies it again")); got != 12 {
		t.Errorf("the unapplied lines number %d, want 12", got)
	}
	alerted := alertsOnceThere(t, logged, 11)
	keys := map[string]bool{}
	for _, line := range alerted {
		keys[logText(line["key"])] = true
	}
	if len(alerted) != 11 || !keys[unappliedAlert+"/more"] || !keys[terminalEventID(claims[0], claims[0].State)] {
		t.Errorf("the alert lines = %d with keys %v, want 11: ten keyed by event ids, one %s/more", len(alerted), keys, unappliedAlert)
	}
}
