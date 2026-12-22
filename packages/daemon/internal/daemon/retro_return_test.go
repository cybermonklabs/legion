// A merger's move back during the implementer's retro turn leaves the retro open. The daemon
// accepts the implementer's report, records the retro as passed with its rating, and keeps the
// posts the retro made. The implementation task is delivered only after the retro turn ends.
// The claim stops serving the retro, and the next sign-off starts the merger without a second retro.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAReturnWhileTheRetroRunsKeepsItOpenAndTakesItsReport exercises the merger's return while the
// implementer is mid-turn in the retro beside the merge, through the whole daemon over the real
// Dispatch and fake runtime.
func TestAReturnWhileTheRetroRunsKeepsItOpenAndTakesItsReport(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	plan := r.document("plan.md", textPlan("a", "implementer tester acceptance:owner", "Implement the change."))
	if status, body := r.registerPlan(plan, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's version 1 = %d %s, want 200", r.key, status, body)
	}
	r.openGate(phase.Implementing)
	implementer := r.worker(claim.RoleImplementer)
	takeText(implementer)
	if !r.github.opened(r.number) {
		r.github.open("legion/"+r.key, r.number)
	}
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Testing)
	r.runStep("tester", answerPass, phase.Accepting)

	// Keep the retro unsent until the merger takes its phase task. Otherwise the retro can
	// reach the live implementer first and hold the merger's working-copy adoption.
	// The resumed implementer has sent no report for its new launch, so the merger's adoption
	// waits for its last turn's report until that turn's grace ends. Only a timer ends that
	// hold, so the daemon booted by the release runs on the real clock.
	r.clock = supervise.RealClock{}
	r.releaseIdlePod(implementer)

	if into := r.signOff(r.key); into != phase.Merging {
		t.Fatalf("the owner's sign-off of %s moved it into %s, want merging", r.key, into)
	}

	// The merger takes its phase task while the implementer waits for ready after release.
	// Reattach the implementer only then, so the retro runs beside the merger's turn.
	merger := r.worker(claim.RoleMerger)
	takeText(merger)
	r.awaitLaunch(implementer.token)
	if held := r.heldRetroTask(implementer); held.Phase != "" || held.DeliveredAt != nil || held.ConfirmedAt != nil {
		t.Fatalf("the retro before the implementer is ready = %+v, want an unsent task of no phase", held)
	}
	r.reattach(implementer)
	retroTask := takeText(implementer)
	retroTaskOfTheMerge(t, "retro", retroTask)
	implementer.waitState(supervise.StateWorking)

	const learningsComment = "Retro learnings: add a regression test for the edge case."
	const retroMessage = "Retro summary: learnings recorded on the issue."
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/comments", map[string]any{"body": learningsComment}, http.StatusCreated, nil)
	var postedMessage struct {
		ID string `json:"id"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/messages", map[string]any{"body": retroMessage}, http.StatusCreated, &postedMessage)
	if postedMessage.ID == "" {
		t.Fatalf("POST /api/v1/issues/%s/messages returned no message id", r.key)
	}

	// While the implementer is still in its retro turn, the merger sends the work back to
	// implementing.
	if status, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{
		GrantID: merger.grant(),
		To:      phase.Implementing,
		Reason:  "the head needs one more change before it merges",
	}, false); status != http.StatusOK {
		t.Fatalf("the merger's backward move of %s to implementing = %d %s, want 200", r.key, status, body)
	}
	merger.endTurn()
	r.waitPhase(phase.Implementing)

	// The merger's move back leaves the retro and its step record open.
	readRunRetro := func() (endedAt *time.Time, outcome, endedBy string) {
		t.Helper()
		if err := r.st.Pool().QueryRow(context.Background(),
			`select ended_at, coalesce(outcome, ''), coalesce(ended_by, '') from task_retros where issue = $1 and generation = 1 and task = 'a'`,
			r.key).Scan(&endedAt, &outcome, &endedBy); err != nil {
			t.Fatalf("read task a's retro of %s run 1: %v", r.key, err)
		}
		return endedAt, outcome, endedBy
	}
	if endedAt, outcome, endedBy := readRunRetro(); endedAt != nil {
		t.Fatalf("task a's retro of %s run 1 at the return = ended %v outcome %q ended_by %q, want it still open: the merger's move back ends no retro",
			r.key, endedAt, outcome, endedBy)
	}
	if steps, err := r.readSteps(); err != nil {
		t.Fatalf("read steps after the return: %v", err)
	} else if retro := steps.find("retro", 0, 1); retro.EndedAt != nil {
		t.Fatalf("retro step record after the return = %+v, want not ended", retro)
	}

	// Wait for the outbox to queue the implementing task behind the implementer's running retro
	// turn, and verify the implementing task has NOT been sent while that turn still runs.
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the implementing task queued behind the running retro turn", func() bool {
		p := r.d.claim(implementer.token).Pending
		return p != nil && p.Phase == phase.Implementing && p.DeliveredAt == nil
	})
	select {
	case unexpected := <-implementer.prompts:
		t.Fatalf("the implementer received prompt %q while its retro turn was still running, want it held until that turn ends", unexpected.Message)
	default:
	}

	// Still inside the retro turn, the implementer gives its retro report: the retro is open, so the
	// report is taken, and it ends the retro passed with its rating while the issue stays in
	// implementing.
	rating, reason := 4, "The plan matched the implementation."
	status, body := r.complete(implementer, api.HandoffCompleteRequest{
		Summary:    "Retro report after the return.",
		PlanRating: &rating,
		PlanReason: &reason,
	})
	if status != http.StatusOK {
		t.Fatalf("the retro report after the return answered %d %s, want 200: the retro beside the merge is still open", status, body)
	}
	if endedAt, outcome, endedBy := readRunRetro(); endedAt == nil || outcome != string(record.RetroOutcomePassed) || endedBy != string(record.RetroEndReport) {
		t.Fatalf("task a's retro after the report = ended %v outcome %q ended_by %q, want ended passed by %q", endedAt, outcome, endedBy, record.RetroEndReport)
	}
	if got := r.d.state().Issues[r.key].Phase; got != phase.Implementing {
		t.Fatalf("%s stands in %s after the retro report, want implementing", r.key, got)
	}
	r.waitSteps("the retro step record ended passed with its rating", func(got stepRecordsRead) error {
		retro := got.find("retro", 0, 1)
		if retro.EndedAt == nil || retro.Result != "passed" || retro.Rating == nil || *retro.Rating != rating {
			return fmt.Errorf("retro step record = %+v, want ended passed with rating %d", retro, rating)
		}
		return nil
	})
	var comments []struct {
		Body string `json:"body"`
	}
	r.person(http.MethodGet, "/api/v1/issues/"+r.key+"/comments", nil, http.StatusOK, &comments)
	foundComment := false
	for _, c := range comments {
		if strings.Contains(c.Body, learningsComment) {
			foundComment = true
		}
	}
	if !foundComment {
		t.Fatalf("issue comments %+v do not hold the retro's learnings comment %q", comments, learningsComment)
	}
	var readMessage struct {
		Message struct {
			ID   string `json:"id"`
			Body string `json:"body"`
		} `json:"message"`
	}
	r.person(http.MethodGet, "/api/v1/issues/"+r.key+"/messages/"+postedMessage.ID, nil, http.StatusOK, &readMessage)
	if readMessage.Message.ID != postedMessage.ID || !strings.Contains(readMessage.Message.Body, retroMessage) {
		t.Fatalf("issue message %s = %+v, want it to hold %q", postedMessage.ID, readMessage.Message, retroMessage)
	}

	// Once the retro turn ends, the implementation task reaches the implementer and its claim
	// stops serving the retro.
	implementer.endTurn()
	implTask := takeText(implementer)
	if !strings.Contains(implTask, "Phase: implementing.") {
		t.Fatalf("the implementer's task after the retro turn ended = %q, want Phase: implementing.", implTask)
	}
	if p := r.d.claim(implementer.token).Pending; p == nil || p.Phase != phase.Implementing || p.ConfirmedAt == nil {
		t.Fatalf("the implementer's pending task during implementation = %+v, want confirmed implementing task", p)
	}

	// Completing implementing succeeds as a phase completion (rather than being routed as a retro
	// report) and leaves serving_retro_run 0 in the store. The issue reaches testing once the
	// completion is applied; the claim's column is written by the retirement of the implementing
	// task, at the end of the implementer's turn, in a write of its own (supervise's RetireDelivery),
	// which can land after that. #10014's merge group (run 50193439129) read the column first and
	// saw 1. The machine lets the claim's task go only once that write has returned
	// (retirePendingWithCompletion), so the row reads the store once the claim no longer holds it.
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented again", Commit: stepRecordsHead}, phase.Testing)
	testwait.Eventually(t, "the implementer's claim to retire its implementing task", func() bool {
		p := r.d.claim(implementer.token).Pending
		return p == nil || p.Phase != phase.Implementing
	})
	var storedServing uint64
	if err := r.st.Pool().QueryRow(context.Background(),
		`select serving_retro_run from claims where token = $1`, string(implementer.token)).Scan(&storedServing); err != nil {
		t.Fatalf("read claims.serving_retro_run for %s: %v", implementer.token, err)
	}
	if storedServing != 0 {
		t.Fatalf("stored claims.serving_retro_run = %d after implementation turn, want 0", storedServing)
	}
	r.runStep("tester", answerPass, phase.Accepting)

	// The next sign-off starts the merger alone and opens no second retro.
	beforeRetro := slices.DeleteFunc(r.stepStarts(), func(start string) bool {
		return !strings.HasPrefix(start, "a retro ")
	})
	if len(beforeRetro) != 1 || !strings.HasPrefix(beforeRetro[0], "a retro 0 starts 1 ") {
		t.Fatalf("retro starts before second sign-off = %v, want the one stopped retro's start", beforeRetro)
	}
	if into := r.signOff(r.key); into != phase.Merging {
		t.Fatalf("the owner's second sign-off of %s moved it into %s, want merging", r.key, into)
	}
	mergeTask := takeText(merger)
	if !strings.Contains(mergeTask, "Phase: merging.") {
		t.Fatalf("the merger's second task = %q, want Phase: merging.", mergeTask)
	}
	merger.endTurn()
	afterRetro := slices.DeleteFunc(r.stepStarts(), func(start string) bool {
		return !strings.HasPrefix(start, "a retro ")
	})
	if !slices.Equal(afterRetro, beforeRetro) {
		t.Fatalf("retro starts after second sign-off = %v, want unchanged from %v", afterRetro, beforeRetro)
	}
	select {
	case unexpected := <-implementer.prompts:
		t.Fatalf("the implementer received prompt %q after the second sign-off, want no second retro", unexpected.Message)
	default:
	}
}
