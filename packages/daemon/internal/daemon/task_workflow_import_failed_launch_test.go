package daemon

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// The release before held an issue whose step's launch failed at each try, and sent that claim its
// run's entry again once the hold was released, so the claim went on in its kept session. The import
// gives the run it opens for that step, which no start of the release before counted, the failed
// claim's session as its launch, as it gives a live claim's, so the step goes on under its claim. A
// claim the release before failed for another cause, or with no cause the staged source kept, failed
// its work or says nothing of its launch, and its run takes no launch.
func TestTheImportKeepsTheSessionOfAClaimWhoseLaunchFailedAtTheHeldStep(t *testing.T) {
	t.Parallel()
	const (
		issue   = "LEGION-72"
		run     = "a2c1d9e8-3b47-4f6a-8e5d-2c9b7f1a6e33"
		checker = "legion-p-legion-72-tester"
		session = "ses_tester_legion-72"
	)
	stage := store.TaskWorkflowImportStage{
		ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
		Tasks: json.RawMessage(`[{"id":"default.2","role":"tester","generation":1,"legacy_task":"default","legacy_place":2}]`),
	}
	entered := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, state, session, cause string
		uncounted, launched         bool
	}{
		{name: "a claim whose launch was refused at each try goes on in its session", state: "failed", cause: "launch_refused",
			session: session, uncounted: true, launched: true},
		{name: "a claim whose launches never registered goes on in its session", state: "failed", cause: "never_registered",
			session: session, uncounted: true, launched: true},
		{name: "a launching claim of that run goes on in its session", state: "launching", session: session, uncounted: true, launched: true},
		{name: "a claim failed by a provider error after a turn gets no launch", state: "failed", cause: "provider_error",
			session: session, uncounted: true},
		{name: "a failed claim whose staged source kept no cause gets no launch", state: "failed", session: session, uncounted: true},
		{name: "a failed claim with no session gets no launch", state: "failed", cause: "launch_refused", uncounted: true},
		{name: "a retired claim gets no launch", state: "retired", cause: "launch_refused", session: session, uncounted: true},
		{name: "a failed claim of a counted run gets no launch", state: "failed", cause: "launch_refused", session: session},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			starts := 1
			if tc.uncounted {
				starts = 0
			}
			var source legacyTaskWorkflow
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{
				"tasks":[{"task":"default","generation":1,"state":"running","running_kind":"step","position":2}],
				"runs":[{"task":"default","kind":"step","place":2,"starts":%d,"generation":1,"run":"open","role":"tester","claim":%q,
					"entry":1,"started_at":%q,"record":{"id":%q},"uncounted":%t}],
				"claims":[{"token":%q,"session":%q,"generation":1,"state":%q,"serving_generation":1,"failure_cause":%q}]
			}`, starts, checker, entered.Format(time.RFC3339Nano), run, tc.uncounted, checker, tc.session, tc.state, tc.cause)), &source); err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, stage, stage.ID, source, nil)
			if err != nil {
				t.Fatal(err)
			}
			attempt := findImportAttempt(imported.Attempts, run)
			if attempt == nil || !attempt.Current {
				t.Fatalf("the import lost the current run %s of %s: %+v", run, issue, imported.Attempts)
			}
			if !tc.launched {
				if len(attempt.Launches) != 0 {
					t.Fatalf("the run of a %s claim (cause %q) with the session %q took the launches %+v, want none",
						tc.state, tc.cause, tc.session, attempt.Launches)
				}
				return
			}
			if len(attempt.Launches) != 1 || attempt.Launches[0].Agent != checker || attempt.Launches[0].Session != tc.session ||
				attempt.Launches[0].Number != 1 || attempt.Launches[0].Retired {
				t.Fatalf("the run of the %s claim %s took the launches %+v, want one unretired launch, number 1, of that claim in its session %s",
					tc.state, checker, attempt.Launches, tc.session)
			}
		})
	}
}
