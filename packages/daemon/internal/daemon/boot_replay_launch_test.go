package daemon

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// unappliedLaunchLine and unappliedLaunchAlert are the ERROR line and the alert kind of a claim's
// launch fact that the daemon could not apply (fact_unapplied.go).
const (
	unappliedLaunchLine  = "legion daemon left a claim's launch fact unapplied"
	unappliedLaunchAlert = "launch-fact-failed"
)

// failingLaunchHandler applies every claim's launch fact but those of the issue fails, or of the
// generation failsAt where it is not 0, which it refuses as a defect of the workflow does, and
// counts the launches it applied.
type failingLaunchHandler struct {
	mu      sync.Mutex
	fails   string
	failsAt uint64
	applied []intake.ClaimLaunched
}

func (h *failingLaunchHandler) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	launched, ok := fact.(intake.ClaimLaunched)
	if !ok {
		return intake.Result{}, nil
	}
	if launched.Issue == h.fails || (h.failsAt != 0 && launched.Generation == h.failsAt) {
		return intake.Result{}, errors.New("split the run of " + launched.Issue + " at its launch: its plan holds no such task")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.applied = append(h.applied, launched)
	return intake.Result{}, nil
}

// generations is the generation of each launch the handler applied, in order.
func (h *failingLaunchHandler) generations() []uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []uint64
	for _, launched := range h.applied {
		out = append(out, launched.Generation)
	}
	return out
}

// launchUnappliedRig is a runtime over a store holding the planner claim of each of issues, at
// generation latest, each with the launch row of every generation from 1 to latest and no applied
// launch fact, as a stop between a launch row's insert and its fact leaves them (replayLaunches).
// Its one handler refuses the launches of fails ("" for none); it logs to a buffer and alerts
// through a route with no topic, whose alert line that buffer holds too.
func launchUnappliedRig(t *testing.T, fails string, latest uint64, issues ...string) (*workflowRuntime, *failingLaunchHandler, *testlog.Buffer, []supervise.Claim) {
	t.Helper()
	s := newSeeding(t)
	s.openTrees("legion", issues...)
	var claims []supervise.Claim
	for _, issue := range issues {
		token, err := claim.NewToken("legion", issue, claim.RolePlanner)
		if err != nil {
			t.Fatal(err)
		}
		c := s.claimAs(supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RolePlanner, Generation: latest,
			State: supervise.StateLaunching})
		for generation := uint64(1); generation <= latest; generation++ {
			if _, err := s.st.Pool().Exec(t.Context(), `insert into claim_launches (claim, generation) values ($1, $2) on conflict do nothing`,
				string(token), int64(generation)); err != nil {
				t.Fatalf("record the launch of %s at %d: %v", token, generation, err)
			}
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
// fails for a cause of its own, as the replay of a claim's ready does (replayTerminal): the fact
// stays unapplied, the replay applies the other claim's launch after it, and the daemon logs it at
// ERROR with the claim, its launch and the error and raises one alert of it, keyed by its event
// id. The control applies both launches, and logs and alerts nothing.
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
			w, handler, logged, claims := launchUnappliedRig(t, tc.fails, 1, "LEGION-1", "LEGION-2")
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
			if got := len(handler.generations()); got != want {
				t.Errorf("the handler applied %d launches, want %d", got, want)
			}
			errorsLogged := jsonLines(t, logged, unappliedLaunchLine)
			if tc.fails == "" {
				if alerted := jsonLines(t, logged, alertline.Message); len(errorsLogged) != 0 || len(alerted) != 0 {
					t.Errorf("the control logged %+v and alerted %+v, want neither", errorsLogged, alerted)
				}
				return
			}
			failing := claims[0]
			if len(errorsLogged) != 1 || errorsLogged[0]["level"] != "ERROR" || errorsLogged[0]["claim"] != string(failing.Token) ||
				errorsLogged[0]["launch"] != float64(1) || !strings.Contains(logText(errorsLogged[0]["error"]), "its plan holds no such task") {
				t.Errorf("the ERROR lines = %+v, want one naming claim %s, launch 1 and the fact's error", errorsLogged, failing.Token)
			}
			if alerted := alertsOnceThere(t, logged, 1); len(alerted) != 1 || alerted[0]["kind"] != unappliedLaunchAlert ||
				alerted[0]["issue"] != "LEGION-1" || alerted[0]["key"] != launchEventID(failing.Token, 1) {
				t.Errorf("the alert lines = %+v, want one %s alert of LEGION-1 keyed by its event id alone", alerted, unappliedLaunchAlert)
			}
		})
	}
}

// The live apply of a claim's launch fact that fails for a cause of its own answers that the
// launch row is not durable (supervise's Deps.LaunchStarted) and leaves the workflow running: the
// daemon logs it at ERROR and raises its alert.
func TestALiveLaunchFactThatFailsLeavesTheWorkflowRunning(t *testing.T) {
	t.Parallel()
	w, _, logged, claims := launchUnappliedRig(t, "LEGION-1", 1, "LEGION-1")
	if w.launchStarted(claims[0]) {
		t.Errorf("the launch whose fact failed answered durable, want not")
	}
	if got := len(jsonLines(t, logged, unappliedLaunchLine)); got != 1 {
		t.Errorf("the ERROR lines number %d, want 1:\n%s", got, logged.String())
	}
	if got := len(alertsOnceThere(t, logged, 1)); got != 1 {
		t.Errorf("the alert lines number %d, want 1:\n%s", got, logged.String())
	}
}

// One claim holds two launch rows with no applied fact (generations 1 and 2). When the replay
// leaves generation 1's fact unapplied, generation 2's is held back behind it, and the claim's
// later facts too: a later launch applied first would start its run from zero past the earlier one
// (workflow's splitAtProfile), which the earlier fact could then no longer split. The control
// applies both, in order.
func TestABootReplayKeepsOneClaimsLaunchesInOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		failsAt uint64
		want    []uint64
	}{
		{name: "generation 1 fails", failsAt: 1},
		{name: "the control: none fails", want: []uint64{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, handler, logged, _ := launchUnappliedRig(t, "", 2, "LEGION-1")
			handler.failsAt = tc.failsAt
			if err := w.replayLaunches(t.Context(), bootTimeout); err != nil {
				t.Fatalf("the replay = %v", err)
			}
			if got := handler.generations(); !slices.Equal(got, tc.want) {
				t.Errorf("the replay applied the generations %v, want %v", got, tc.want)
			}
			if held := len(jsonLines(t, logged, heldBackText)); (tc.failsAt != 0) != (held == 1) {
				t.Errorf("the held-back lines number %d, want 1 where generation 1 fails and none in the control", held)
			}
		})
	}
}

// Live: generation 1's launch fact fails, and the claim's relaunch at generation 2 is held back
// behind it: its fact is not applied, and it answers that its launch row is not durable.
func TestALiveRelaunchWaitsBehindAnUnappliedLaunch(t *testing.T) {
	t.Parallel()
	w, handler, _, claims := launchUnappliedRig(t, "", 2, "LEGION-1")
	handler.failsAt = 1
	first := claims[0]
	first.Generation = 1
	if w.launchStarted(first) {
		t.Fatal("generation 1, whose fact is refused, answered durable")
	}
	if w.launchStarted(claims[0]) {
		t.Errorf("generation 2 answered durable behind generation 1's unapplied launch")
	}
	if got := handler.generations(); len(got) != 0 {
		t.Errorf("the live launches applied %v, want none: generation 2 waits behind generation 1", got)
	}
}

// A boot's replay of the launches still ends the boot where a fact runs past its budget or the
// daemon stops while it waits, as before the change: the replay answers an error, the fact holds
// no processed_events row, and nothing is logged as left unapplied or alerted.
func TestABootReplayOfLaunchesStillEndsTheBootAtItsBudgetAndAtTheStop(t *testing.T) {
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
			w, _, logged, claims := launchUnappliedRig(t, "", 1, "LEGION-1")
			waiting := make(chan struct{}, 1)
			w.handlers = []intake.Handler{waitingHandler{waiting: waiting}}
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
			err := w.replayLaunches(ctx, budget)
			switch {
			case err == nil:
				t.Errorf("the replay = nil, want the boot to end")
			case !tc.stop && !errors.Is(err, context.DeadlineExceeded):
				t.Errorf("the replay = %v, want an error that wraps the deadline", err)
			}
			id := launchEventID(claims[0].Token, 1)
			applied, err := intake.Applied(t.Context(), w.pool, terminalSource, []string{id})
			if err != nil {
				t.Fatal(err)
			}
			if applied[id] {
				t.Errorf("the launch fact is applied, want it unapplied")
			}
			if got, alerted := len(jsonLines(t, logged, unappliedLaunchLine)), len(jsonLines(t, logged, alertline.Message)); got != 0 || alerted != 0 {
				t.Errorf("the unapplied lines number %d and the alert lines %d, want none", got, alerted)
			}
		})
	}
}
