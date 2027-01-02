//go:build twobuild

package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func plannerEnv(t *testing.T, decisions *gatedDecisions, sweep time.Duration) map[string]string {
	t.Helper()
	return standInGroup("DISPATCH_COMMAND_BAR_MODEL_", "anthropic", map[string]string{
		"DISPATCH_TEST_HOOKS":                      "1",
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": sweep.String(),
		"DISPATCH_TEST_MODEL_URL":                  modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"issues":[{"title":"Test the harbour beacon"}]}`}}).URL,
		"DISPATCH_DECISION_MODEL":                  "jev-latest",
		"DISPATCH_DECISION_MODEL_ENDPOINT":         decisions.url,
		"DISPATCH_DECISION_MODEL_TOKEN_FILE":       writeFile(t, "decision-token", "two-build-bearer"),
		"SSL_CERT_FILE":                            decisions.roots,
	})
}

func savedRunShape(t *testing.T, pool *store.Pool, id string) (shape, steps int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select r.shape, (select count(*) from going_run_steps s where s.run_id = r.id)::int
		from going_runs r where r.id = $1::uuid`, id).Scan(&shape, &steps); err != nil {
		t.Fatalf("read the shape of run %s: %v", id, err)
	}
	return shape, steps
}

// TestARunTheReleaseBeforeQueuedIsCarriedOutOnlyByTheHead: a run saved as the release before saves
// one, at its shape 2 with nothing stored, is taken and planned by the head, which raises its shape
// to its mode's. While the person's three other runs hold the head's claims, the plan is approved,
// the release before starts beside the head with its planner on, and the head stops. The release
// before takes nothing, though the run waits and the person holds no run: its plan holds rows that
// only the head makes. The head, started again, carries it out.
func TestARunTheReleaseBeforeQueuedIsCarriedOutOnlyByTheHead(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOf(t, openReleaseBeforeBuild(t))
	dispatchSlots.reserve(t, 2)
	decisions := newGatedDecisions(t)
	head := builds.startCurrent(t, plannerEnv(t, decisions, headSweepPeriod))
	logOutputOnFailure(t, "the head", head)
	pool := builds.database.Pool
	key, _ := head.createIssue(t)
	fileWords := "file a beacon test like " + key + " for STOP"
	decisions.answer([]string{"op:create"}, map[string]string{"project:$0": "STOP"})
	queued := recordRunAtShape(t, pool, fileWords, 2)
	requireGoingRunState(t, head, queued, "waiting")
	if shape, _ := savedRunShape(t, pool, queued); shape <= 2 {
		t.Errorf("the head planned the run the release before queued at shape 2, and the run holds shape %d; want its mode's", shape)
	}

	decisions.close()
	for i := range 3 {
		startCommandBarRun(t, head, dispatchTestLogin, fileWords, fmt.Sprintf("two-build-held-%d", i))
		testwait.Receive(t, "the first decision of the person's held run", decisions.entered)
	}
	if answer := approveFirstRow(t, head, queued, readShownPlan(t, head, queued)); answer.status != http.StatusOK {
		t.Fatalf("approve on the head the plan it saved on the run the release before queued: %s", answer)
	}
	previous := builds.startPrevious(t, plannerEnv(t, decisions, releaseSweepPeriod))
	logOutputOnFailure(t, "the release before", previous)
	stop(t, head)
	testwait.Span(t, 10*time.Second, "a build that claims nothing writes nothing that a test can wait for")
	var state string
	var owner *string
	if err := pool.QueryRow(t.Context(), `select state, lease_owner from going_runs where id = $1::uuid`, queued).Scan(&state, &owner); err != nil {
		t.Fatalf("read the approved run: %v", err)
	}
	if state != "queued" || owner != nil {
		t.Fatalf("with the head stopped, the release before leaves the approved run %s, held by %v; want it queued and held by no build", state, owner)
	}

	decisions.open()
	head = builds.startCurrent(t, plannerEnv(t, decisions, headSweepPeriod))
	requireGoingRunState(t, head, queued, "done")
}

// TestAPlanTheReleaseBeforeMadeIsRefusedOnTheHeadAndStillWaits: the release before, alone, plans a
// run at its shape 2 and saves its steps and plan. The head, started in its place, refuses the
// approval with GOING_PLAN_FROM_EARLIER, which tells the person to discard the plan and ask again, and
// leaves the plan waiting with every step the release before saved.
func TestAPlanTheReleaseBeforeMadeIsRefusedOnTheHeadAndStillWaits(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOf(t, openReleaseBeforeBuild(t))
	dispatchSlots.reserve(t, 2)
	decisions := newGatedDecisions(t)
	previous := builds.startPrevious(t, plannerEnv(t, decisions, releaseSweepPeriod))
	logOutputOnFailure(t, "the release before", previous)
	pool := builds.database.Pool
	key, _ := previous.createIssue(t)
	decisions.answer([]string{"op:create"}, map[string]string{"project:$0": "STOP"})
	planned := startCommandBarRun(t, previous, dispatchTestLogin, "file a beacon test like "+key+" for STOP", "release-before-planned")
	requireGoingRunState(t, previous, planned, "waiting")
	shape, steps := savedRunShape(t, pool, planned)
	if shape != 2 || steps == 0 {
		t.Fatalf("the release before planned its run at shape %d with %d steps; want shape 2 with its steps", shape, steps)
	}
	stop(t, previous)

	head := builds.startCurrent(t, plannerEnv(t, decisions, headSweepPeriod))
	logOutputOnFailure(t, "the head", head)
	answer := approveFirstRow(t, head, planned, readShownPlan(t, head, planned))
	if answer.status != http.StatusConflict || !strings.Contains(string(answer.body), `"code":"GOING_PLAN_FROM_EARLIER"`) {
		t.Fatalf("approve on the head the plan the release before saved: %s; want 409 GOING_PLAN_FROM_EARLIER", answer)
	}
	t.Logf("the person who approves the plan the release before made is told: %s", answer.body)
	if state, _ := goingRunState(t, head, planned); state != "waiting" {
		t.Fatalf("the run whose plan the release before made is %s after the refusal; want its plan still waiting", state)
	}
	if after, kept := savedRunShape(t, pool, planned); after != shape || kept != steps {
		t.Fatalf("after the refusal the run holds shape %d with %d steps; want shape %d with the %d steps the release before saved", after, kept, shape, steps)
	}
}
