package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The release before left task a at its review, step 2, after the implementer's step 1 ended with
// a pass. That release kept no commit on a run and no attestation (step_starts' commits and
// task_attestations came after it), so a review it left with a counted start, or one whose earlier
// steps kept no head at all, names no commit it started at. Its steps ran in order: the review read
// the work the pass before it ended with. The import gives the review's attempt that pass as the
// input it attests, so Dispatch can let the review go on. An attestation row, or a commit the review
// started at, still decides by itself.
func TestTaskWorkflowImportGivesALeftReviewThePassBeforeIt(t *testing.T) {
	t.Parallel()
	const (
		issue       = "TRA7E57E-1"
		importID    = "6f1d7c42-8a0e-4b8d-9c55-3f2a7f0f9e61"
		implemented = "0d7b3c1e-55a2-4f0e-9b3c-2e6a1f7d8c40"
		counted     = "9a51e0c4-2b7d-4e8f-a6c3-71d04f2e5b19"
		implementer = "legion-tra7e57e-tra7e57e-1-implementer"
		reviewer    = "legion-tra7e57e-tra7e57e-1-reviewer"
		session     = "ses_reviewer_tra7e57e-1"
		head        = "1111111111111111111111111111111111111111"
		other       = "2222222222222222222222222222222222222222"
	)
	place := record.StepPlace{Task: "a", Kind: "step", Place: 2}
	opened := workflow.StepID(issue, 1, place, 0)
	attested := []dispatch.WorkflowInput{{Attempt: implemented, Attests: true}}
	for _, tc := range []struct {
		name                       string
		review                     string
		reviewID                   string
		implementedAt, attestation string
		handoff                    string
		want                       []dispatch.WorkflowInput
	}{
		{name: "the review's run the import opens", reviewID: opened, want: attested},
		{name: "the review's run the release before counted", reviewID: counted, want: attested,
			review: fmt.Sprintf(`,{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"entry":1,"run":"open","claim":%q,"role":"reviewer",
				"started_at":"2026-12-27T23:00:00Z","record":{"id":%q,"type":"review","session":%q}}`, reviewer, counted, session)},
		{name: "a review that started at the pass's commit", reviewID: counted, implementedAt: head, want: attested,
			review: fmt.Sprintf(`,{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"entry":1,"run":"open","claim":%q,"role":"reviewer",
				"started_at":"2026-12-27T23:00:00Z","start_commit":%q,"record":{"id":%q,"type":"review","session":%q}}`, reviewer, head, counted, session)},
		{name: "a review that started at another commit", reviewID: counted, implementedAt: head,
			review: fmt.Sprintf(`,{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"entry":1,"run":"open","claim":%q,"role":"reviewer",
				"started_at":"2026-12-27T23:00:00Z","start_commit":%q,"record":{"id":%q,"type":"review","session":%q}}`, reviewer, other, counted, session)},
		{name: "a review that started where the pass kept no commit", reviewID: counted,
			review: fmt.Sprintf(`,{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"entry":1,"run":"open","claim":%q,"role":"reviewer",
				"started_at":"2026-12-27T23:00:00Z","start_commit":%q,"record":{"id":%q,"type":"review","session":%q}}`, reviewer, head, counted, session)},
		{name: "a counted review after a pass whose phase row kept its head", reviewID: counted, handoff: head, want: attested,
			review: fmt.Sprintf(`,{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"entry":1,"run":"open","claim":%q,"role":"reviewer",
				"started_at":"2026-12-27T23:00:00Z","record":{"id":%q,"type":"review","session":%q}}`, reviewer, counted, session)},
		{name: "an opened review after a pass that kept its commit", reviewID: opened, implementedAt: head, want: attested},
		{name: "an attestation of another head", reviewID: opened,
			attestation: fmt.Sprintf(`{"generation":1,"task":"a","attester":"a","position":2,"entry":1,"source_head":%q}`, other)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stage := store.TaskWorkflowImportStage{ID: importID, Generation: 1, Tasks: json.RawMessage(`[
				{"id":"a","role":"implementer","type":"implementation","generation":1,"legacy_task":"a","legacy_place":1},
				{"id":"converted-review","role":"reviewer","type":"review","generation":1,"legacy_task":"a","legacy_place":2,
				 "needs":["a"],"attests":["a"]}
			]`), Legacy: json.RawMessage(fmt.Sprintf(`{
				"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2,"step_wait":"","plan_version":1}],
				"phases":[
					{"role":"implementer","claim":%q,"entry":0,"step_task":"a","step_place":1,"completed_at":"2026-12-27T22:00:00Z",
					 "handoff_commit":%q},
					{"role":"reviewer","claim":%q,"entry":1,"step_task":"a","step_place":2,"entry_raised_at":"2026-12-27T23:00:00Z"}],
				"claims":[{"token":%q,"role":"reviewer","session":%q,"generation":1,"state":"launching","serving_generation":1,"served_entry":1}],
				"runs":[{"task":"a","kind":"step","place":1,"starts":1,"generation":1,"run":"ended","claim":%q,"role":"implementer",
					"started_at":"2026-12-27T21:00:00Z","end_commit":%q,
					"record":{"id":%q,"type":"implementation","session":"ses_implementer_tra7e57e-1","result":"passed","ended_at":"2026-12-27T22:00:00Z"}}%s],
				"attestations":[%s]
			}`, implementer, tc.handoff, reviewer, reviewer, session, implementer, tc.implementedAt, implemented, tc.review, tc.attestation))}
			source, err := decodeTaskImportSource(issue, stage)
			if err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, stage, importID, source, nil)
			if err != nil {
				t.Fatalf("convert the import: %v", err)
			}
			review := findImportAttempt(imported.Attempts, tc.reviewID)
			if review == nil || !review.Current || review.Task != "converted-review" {
				t.Fatalf("the import's attempts are %+v, want the current review attempt %s", imported.Attempts, tc.reviewID)
			}
			if !slices.Equal(review.Inputs, tc.want) {
				t.Fatalf("the review attempt %s has the inputs %+v, want %+v: with no input that it attests, Dispatch gives its live launch "+
					"no launch readiness (launchAllowed) and its task no new take, so the review the release before left never goes on",
					review.ID, review.Inputs, tc.want)
			}
		})
	}
}
