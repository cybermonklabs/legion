package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// unappliedLaunchLine and unappliedLaunchAlert are the ERROR line and the alert kind of a claim's
// launch fact that the daemon could not apply (workflowRuntime.launchUnapplied).
const (
	unappliedLaunchLine  = "legion daemon left a claim's launch fact unapplied; the next boot applies it again"
	unappliedLaunchAlert = "launch-fact-failed"
)

// failingLaunchHandler applies every claim's launch fact but the one of the issue fails, which it
// refuses as a defect of the workflow does, and counts the launches it applied.
type failingLaunchHandler struct {
	mu      sync.Mutex
	fails   string
	applied []intake.ClaimLaunched
}

func (h *failingLaunchHandler) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	launched, ok := fact.(intake.ClaimLaunched)
	if !ok {
		return intake.Result{}, nil
	}
	if launched.Issue == h.fails {
		return intake.Result{}, errors.New("split the run of " + launched.Issue + " at its launch: its plan holds no such task")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.applied = append(h.applied, launched)
	return intake.Result{}, nil
}

// launchUnappliedRig is a runtime over a store holding the planner claims of LEGION-1 and
// LEGION-2, each with the launch row of its generation 1 and no applied launch fact, as a stop
// between a launch row's insert and its fact leaves them (replayLaunches). Its one handler refuses
// the launch of fails ("" for none); it logs to a buffer and alerts through a route with no topic,
// whose alert line that buffer holds too.
func launchUnappliedRig(t *testing.T, fails string) (*workflowRuntime, *failingLaunchHandler, *testlog.Buffer, []supervise.Claim) {
	t.Helper()
	s := newSeeding(t)
	s.openTrees("legion", "LEGION-1", "LEGION-2")
	var claims []supervise.Claim
	for _, issue := range []string{"LEGION-1", "LEGION-2"} {
		token, err := claim.NewToken("legion", issue, claim.RolePlanner)
		if err != nil {
			t.Fatal(err)
		}
		c := s.claimAs(supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RolePlanner, Generation: 1,
			State: supervise.StateLaunching})
		if _, err := s.st.Pool().Exec(t.Context(), `insert into claim_launches (claim, generation) values ($1, 1) on conflict do nothing`,
			string(token)); err != nil {
			t.Fatalf("record the launch of %s: %v", token, err)
		}
		claims = append(claims, c)
	}
	logged := &testlog.Buffer{}
	log := slog.New(slog.NewJSONHandler(logged, nil))
	alerts, err := alertline.NewRoute(t.Context(), log, "LEGION", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := &failingLaunchHandler{fails: fails}
	return &workflowRuntime{pool: s.st.Pool(), handlers: []intake.Handler{handler}, log: log, alerts: alerts, projectID: "legion",
		dispatchProject: "LEGION"}, handler, logged, claims
}

// A boot's replay of the launch rows no launch fact was applied for goes on past one whose fact
// fails to apply, as the replay of a claim's ready does (replayTerminal): the fact stays unapplied
// for the next boot, the replay applies the launch after it, and the daemon logs it at ERROR with
// the claim, its launch and the error and raises one alert of it for the boot. The control applies
// both launches, and logs and alerts nothing.
//
// The fault it catches is the replay returning the fact's error, which the boot turns into an exit
// (daemon.go's settle) at every start, as one bad terminal fact did on 2026-12-19.
func TestABootReplayGoesOnPastALaunchFactThatFailsAndLeavesItUnapplied(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fails string
	}{
		{name: "the launch of LEGION-1 fails", fails: "LEGION-1"},
		{name: "the control: every launch applies"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, handler, logged, claims := launchUnappliedRig(t, tc.fails)
			if err := w.replayLaunches(t.Context(), bootTimeout); err != nil {
				t.Fatalf("the replay of the launches = %v, want the boot to go on", err)
			}
			ids := make([]string, len(claims))
			for i, c := range claims {
				ids[i] = launchEventID(c.Token, c.Generation)
			}
			applied, err := intake.Applied(t.Context(), w.pool, terminalSource, ids)
			if err != nil {
				t.Fatal(err)
			}
			for i, c := range claims {
				if want := c.Issue != tc.fails; applied[ids[i]] != want {
					t.Errorf("the launch fact of %s applied %t, want %t", c.Issue, applied[ids[i]], want)
				}
			}
			want := len(claims)
			if tc.fails != "" {
				want--
			}
			if len(handler.applied) != want {
				t.Errorf("the handler applied %d launches, want %d", len(handler.applied), want)
			}
			errorsLogged := jsonLines(t, logged, unappliedLaunchLine)
			alerted := jsonLines(t, logged, alertline.Message)
			if tc.fails == "" {
				if len(errorsLogged) != 0 || len(alerted) != 0 {
					t.Errorf("the control logged %+v and alerted %+v, want neither", errorsLogged, alerted)
				}
				return
			}
			failing := claims[0]
			if len(errorsLogged) != 1 || errorsLogged[0]["level"] != "ERROR" || errorsLogged[0]["claim"] != string(failing.Token) ||
				errorsLogged[0]["launch"] != float64(1) || !strings.Contains(logText(errorsLogged[0]["error"]), "its plan holds no such task") {
				t.Errorf("the ERROR lines = %+v, want one naming claim %s, launch 1 and the fact's error", errorsLogged, failing.Token)
			}
			if len(alerted) != 1 || alerted[0]["kind"] != unappliedLaunchAlert || alerted[0]["issue"] != "LEGION-1" ||
				!strings.Contains(logText(alerted[0]["key"]), launchEventID(failing.Token, 1)) {
				t.Errorf("the alert lines = %+v, want one %s alert of LEGION-1 keyed by its fact", alerted, unappliedLaunchAlert)
			}
		})
	}
}

// The live apply of a claim's launch fact that fails answers that the launch row is not durable
// (supervise's Deps.LaunchStarted), and no longer ends the workflow: the daemon logs it at ERROR
// and raises its alert, and the next boot's replay applies the fact.
func TestALiveLaunchFactThatFailsLeavesTheWorkflowRunning(t *testing.T) {
	t.Parallel()
	w, _, logged, claims := launchUnappliedRig(t, "LEGION-1")
	if w.launchStarted(claims[0]) {
		t.Errorf("the launch whose fact failed answered durable, want not")
	}
	if got := len(jsonLines(t, logged, unappliedLaunchLine)); got != 1 {
		t.Errorf("the ERROR lines number %d, want 1:\n%s", got, logged.String())
	}
	if got := len(jsonLines(t, logged, alertline.Message)); got != 1 {
		t.Errorf("the alert lines number %d, want 1:\n%s", got, logged.String())
	}
}
