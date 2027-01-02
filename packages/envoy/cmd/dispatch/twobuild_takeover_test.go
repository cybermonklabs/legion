//go:build twobuild

package main

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARunThePreviousReleaseQueuedGoesOnOnlyOnTheHead: a run saved as the release before saves one,
// at its shape 1 with nothing stored, is planned by the head and approved. While the person's three
// other runs hold the head's claims, the release before starts beside it, and the head stops. The
// release before then takes nothing, though the run waits and the person holds no run: a build
// before the dispatch tool cannot make the head's plan. The head, started again, makes it.
func TestARunThePreviousReleaseQueuedGoesOnOnlyOnTheHead(t *testing.T) {
	builds := newTwoBuildsOf(t, openReleaseBeforeBuild(t))
	decisions := newGatedDecisions(t)
	model := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: `{"issues":[{"title":"Test the harbour beacon"}]}`}}).URL
	headEnv := standInGroup("DISPATCH_COMMAND_BAR_MODEL_", "anthropic", map[string]string{
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": headSweepPeriod.String(),
		"DISPATCH_TEST_MODEL_URL":                  model,
		"DISPATCH_DECISION_MODEL":                  "jev-latest",
		"DISPATCH_DECISION_MODEL_ENDPOINT":         decisions.url,
		"DISPATCH_DECISION_MODEL_TOKEN_FILE":       writeFile(t, "decision-token", "two-build-bearer"),
		"SSL_CERT_FILE":                            decisions.roots,
	})
	head := builds.startCurrent(t, headEnv)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the head's output:\n%s", head.Output.String())
		}
	})
	pool := builds.database.Pool
	key, _ := head.createIssue(t)
	fileWords := "file a beacon test like " + key + " for STOP"
	decisions.answer([]string{"op:create"}, map[string]string{"project:$0": "STOP"})
	queued := recordRunAtShape(t, pool, fileWords, 1)
	requireGoingRunState(t, head, queued, "waiting")

	decisions.close()
	for i := range 3 {
		startCommandBarRun(t, head, dispatchTestLogin, fileWords, fmt.Sprintf("two-build-held-%d", i))
		testwait.Receive(t, "the first decision of the person's held run", decisions.entered)
	}
	if answer := approveFirstRow(t, head, queued, readShownPlan(t, head, queued)); answer.status != http.StatusOK {
		t.Fatalf("approve on the head the plan it saved on the run the release before queued: %s", answer)
	}
	previous := builds.startPrevious(t, map[string]string{
		"DISPATCH_TEST_HOOKS":                 "1",
		commandBarModel + "KIND":              "anthropic",
		commandBarModel + "ENDPOINT":          model,
		commandBarModel + "DEPLOYMENT":        cardTestModel,
		commandBarModel + "KEY_FILE":          writeFile(t, "previous-key", "card-key\n"),
		commandBarModel + "TOKENS_PER_MINUTE": "300000",
	})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the release before's output:\n%s", previous.Output.String())
		}
	})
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
	head = builds.startCurrent(t, headEnv)
	requireGoingRunState(t, head, queued, "done")
}
