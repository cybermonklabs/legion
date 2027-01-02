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
// input it attests, so Dispatch can let the review go on. An attestation row decides by itself, over
// the commit the review started at; with no row, that commit decides.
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
		{name: "an attestation of another head of a review that started at the pass's commit", reviewID: counted, implementedAt: head,
			review: fmt.Sprintf(`,{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"entry":1,"run":"open","claim":%q,"role":"reviewer",
				"started_at":"2026-12-27T23:00:00Z","start_commit":%q,"record":{"id":%q,"type":"review","session":%q}}`, reviewer, head, counted, session),
			attestation: fmt.Sprintf(`{"generation":1,"task":"a","attester":"a","position":2,"entry":1,"source_head":%q}`, other)},
		{name: "an attestation of the pass's head of a review that started at another commit", reviewID: counted, implementedAt: head, want: attested,
			review: fmt.Sprintf(`,{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"entry":1,"run":"open","claim":%q,"role":"reviewer",
				"started_at":"2026-12-27T23:00:00Z","start_commit":%q,"record":{"id":%q,"type":"review","session":%q}}`, reviewer, other, counted, session),
			attestation: fmt.Sprintf(`{"generation":1,"task":"a","attester":"a","position":2,"entry":1,"source_head":%q}`, head)},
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

// The release before left task a at its review, step 2, with a counted start but no commit it started
// at, and its pull request on the run (migration 20261207052831 fills pr_repo and pr_number). The pass
// before the review kept no commit of its own, but its phase row kept the head it handed off. The
// import gives the review that pass as its input and starts the review's launch at that head: a launch
// with a pull request and no revision on the issue's workspace never goes on (revisionlessImportedPull).
// A review that names the commit it started at keeps it.
func TestTaskWorkflowImportStartsALeftCountedReviewAtThePassItAttests(t *testing.T) {
	t.Parallel()
	const (
		issue       = "TRC0C4D7-1"
		importID    = "2f8a61c3-7d4e-4b9a-8c15-6e0d3a9b7f42"
		implemented = "5c3e9a17-0b6d-4f28-9e41-7a2d8c6b1f05"
		counted     = "8b4f2d6a-1c9e-4a37-b052-3e7f9d1a6c28"
		implementer = "legion-trc0c4d7-trc0c4d7-1-implementer"
		reviewer    = "legion-trc0c4d7-trc0c4d7-1-reviewer"
		session     = "ses_reviewer_trc0c4d7-1"
		head        = "5555555555555555555555555555555555555555"
		other       = "6666666666666666666666666666666666666666"
	)
	attested := []dispatch.WorkflowInput{{Attempt: implemented, Attests: true}}
	for _, tc := range []struct {
		name, started, want string
		inputs              []dispatch.WorkflowInput
	}{
		{name: "a counted review that names no commit it started at", want: head, inputs: attested},
		{name: "a counted review that started at another commit", started: other, want: other},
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
					"started_at":"2026-12-27T21:00:00Z",
					"record":{"id":%q,"type":"implementation","session":"ses_implementer_trc0c4d7-1","result":"passed","ended_at":"2026-12-27T22:00:00Z"}},
					{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"entry":1,"run":"open","claim":%q,"role":"reviewer",
					"started_at":"2026-12-27T23:00:00Z","start_commit":%q,"pr_repo":"example-org/source","pr_number":7,
					"record":{"id":%q,"type":"review","session":%q}}]
			}`, implementer, head, reviewer, reviewer, session, implementer, implemented, reviewer, tc.started, counted, session))}
			source, err := decodeTaskImportSource(issue, stage)
			if err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, stage, importID, source, nil)
			if err != nil {
				t.Fatalf("convert the import: %v", err)
			}
			review := findImportAttempt(imported.Attempts, counted)
			if review == nil || !review.Current || len(review.Launches) == 0 || review.Launches[len(review.Launches)-1].Placement == nil {
				t.Fatalf("the import's attempts are %+v, want the current review attempt %s with a placed launch", imported.Attempts, counted)
			}
			if !slices.Equal(review.Inputs, tc.inputs) {
				t.Fatalf("the review attempt %s has the inputs %+v, want %+v", counted, review.Inputs, tc.inputs)
			}
			if place := review.Launches[len(review.Launches)-1].Placement; place.Revision != tc.want || place.PullRequest != 7 {
				t.Fatalf("the review the release before left running with a counted start on example-org/source#7 starts its launch at %+v, "+
					"want the revision %q and the pull request 7: with a pull request and no revision on the issue's workspace, "+
					"the launch never goes on (revisionlessImportedPull)", *place, tc.want)
			}
		})
	}
}

// The release before left task a at its review, step 2, with a counted start and no commit it started
// at, after several runs of the implementer's step 1. The review read the work of the latest pass that
// had ended when it started: not a failed run, not a pass that ended after it started, and not a pass
// that started after it. The import gives the review that pass as the input it attests and starts the
// review's launch at that pass's commit, where the pass kept one. A review that names the commit it
// started at takes the pass that ended there.
func TestTaskWorkflowImportGivesALeftReviewThePassThatEndedBeforeItStarted(t *testing.T) {
	t.Parallel()
	const (
		issue       = "TRC0C4DA-1"
		importID    = "e3b6d9f2-4a18-4c7e-9f53-8d2a1c6e0b74"
		counted     = "1f9c4e7b-3d26-4a8f-b5e0-6c2d8a4f1e93"
		first       = "a2d7f5c1-8e39-4b64-9a0d-3f6b2e8c7d15"
		second      = "b4e1a8d6-2f73-4c95-8d1b-7a3e9f5c0e26"
		failed      = "c6f3b2e9-5a14-4d87-a2c6-9e1d4b7f3a38"
		later       = "d8a5c7f4-1b62-4e39-b7d8-2c5f8a1e6b49"
		implementer = "legion-trc0c4da-trc0c4da-1-implementer"
		reviewer    = "legion-trc0c4da-trc0c4da-1-reviewer"
		session     = "ses_reviewer_trc0c4da-1"
		headOne     = "8888888888888888888888888888888888888888"
		headTwo     = "9999999999999999999999999999999999999999"
		headThree   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		headFour    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	run := func(starts int, id, started, ended, result, commit string) string {
		return fmt.Sprintf(`{"task":"a","kind":"step","place":1,"starts":%d,"generation":1,"run":"ended","claim":%q,"role":"implementer",
			"started_at":"2026-12-27T%s:00Z","end_commit":%q,"record":{"id":%q,"type":"implementation","session":"ses_implementer_trc0c4da-1",
			"result":%q,"ended_at":"2026-12-27T%s:00Z"}},`, starts, implementer, started, commit, id, result, ended)
	}
	for _, tc := range []struct {
		name, runs, started string
		input, revision     string
	}{
		{name: "a pass that ended after the review started, where no pass kept a commit",
			runs:  run(1, first, "19:00", "20:00", "passed", "") + run(2, second, "21:00", "23:30", "passed", ""),
			input: first},
		{name: "a pass that ended after the review started, where each pass kept its commit",
			runs:  run(1, first, "19:00", "20:00", "passed", headOne) + run(2, second, "21:00", "23:30", "passed", headTwo),
			input: first, revision: headOne},
		{name: "two passes, a later failed run and a pass after the review",
			runs: run(1, first, "19:00", "19:30", "passed", headOne) + run(2, second, "20:00", "20:30", "passed", headTwo) +
				run(3, failed, "21:00", "21:30", "failed", headThree) + run(4, later, "23:30", "23:45", "passed", headFour),
			input: second, revision: headTwo},
		{name: "a review that started at the older pass's commit", started: headOne,
			runs: run(1, first, "19:00", "19:30", "passed", headOne) + run(2, second, "20:00", "20:30", "passed", headTwo) +
				run(3, failed, "21:00", "21:30", "failed", headThree) + run(4, later, "23:30", "23:45", "passed", headFour),
			input: first, revision: headOne},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stage := store.TaskWorkflowImportStage{ID: importID, Generation: 1, Tasks: json.RawMessage(`[
				{"id":"a","role":"implementer","type":"implementation","generation":1,"legacy_task":"a","legacy_place":1},
				{"id":"converted-review","role":"reviewer","type":"review","generation":1,"legacy_task":"a","legacy_place":2,
				 "needs":["a"],"attests":["a"]}
			]`), Legacy: json.RawMessage(fmt.Sprintf(`{
				"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2,"step_wait":"","plan_version":1}],
				"phases":[{"role":"reviewer","claim":%q,"entry":1,"step_task":"a","step_place":2,"entry_raised_at":"2026-12-27T23:00:00Z"}],
				"claims":[{"token":%q,"role":"reviewer","session":%q,"generation":1,"state":"launching","serving_generation":1,"served_entry":1}],
				"runs":[%s{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"entry":1,"run":"open","claim":%q,"role":"reviewer",
					"started_at":"2026-12-27T23:00:00Z","start_commit":%q,"record":{"id":%q,"type":"review","session":%q}}]
			}`, reviewer, reviewer, session, tc.runs, reviewer, tc.started, counted, session))}
			source, err := decodeTaskImportSource(issue, stage)
			if err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, stage, importID, source, nil)
			if err != nil {
				t.Fatalf("convert the import: %v", err)
			}
			review := findImportAttempt(imported.Attempts, counted)
			if review == nil || !review.Current || len(review.Launches) == 0 || review.Launches[len(review.Launches)-1].Placement == nil {
				t.Fatalf("the import's attempts are %+v, want the current review attempt %s with a placed launch", imported.Attempts, counted)
			}
			if want := []dispatch.WorkflowInput{{Attempt: tc.input, Attests: true}}; !slices.Equal(review.Inputs, want) {
				t.Fatalf("the review attempt %s, started at 23:00, has the inputs %+v, want %+v: the latest pass that had ended when the review started",
					counted, review.Inputs, want)
			}
			if got := review.Launches[len(review.Launches)-1].Placement.Revision; got != tc.revision {
				t.Fatalf("the review attempt %s starts its launch at %q, want %q, the commit of the pass it attests", counted, got, tc.revision)
			}
		})
	}
}
