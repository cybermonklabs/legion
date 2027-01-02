package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

// A review the release before entered before it counted starts kept no start commit. Its issue's
// one open pull request, which stood at the implementation's handoff commit since before the review's
// entry was raised, says the review began on that commit, so the import gives the review the
// implementation it attests.
func TestTheImportGivesAnUncountedReviewTheImplementationItsPullRequestStoodAt(t *testing.T) {
	t.Parallel()
	const (
		issue    = "LEGION-72"
		review   = "a2c1d9e8-3b47-4f6a-8e5d-2c9b7f1a6e33"
		builder  = "legion-p-legion-72-implementer"
		reviewer = "legion-p-legion-72-reviewer"
		head     = "e322e40000000000000000000000000000000000"
	)
	implemented := workflow.StepID(issue, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}, 0)
	stage := store.TaskWorkflowImportStage{
		ID: "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab", Generation: 1,
		Tasks: json.RawMessage(`[
			{"id":"a.1","role":"implementer","generation":1,"legacy_task":"a","legacy_place":1},
			{"id":"a.2","role":"reviewer","generation":1,"legacy_task":"a","legacy_place":2,"needs":["a.1"],"attests":["a.1"]}
		]`),
	}
	completed := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	pushed, entered := completed.Add(-time.Hour), completed.Add(time.Hour)
	for _, tc := range []struct {
		name     string
		edit     func(*legacyTaskWorkflow)
		attests  bool
		revision string
	}{
		{name: "the pull request stood at the handoff commit before the review entered", attests: true},
		{name: "a head pushed after the review entered gives no attested input",
			edit: func(s *legacyTaskWorkflow) { s.PullRequests[0].HeadUpdatedAt = new(entered.Add(time.Minute)) }},
		{name: "a pull request at another head binds the review there without giving it the handoff as input",
			revision: "ea11ed0000000000000000000000000000000000",
			edit:     func(s *legacyTaskWorkflow) { s.PullRequests[0].HeadSHA = "ea11ed0000000000000000000000000000000000" }},
		{name: "a closed pull request gives no attested input",
			edit: func(s *legacyTaskWorkflow) { s.PullRequests[0].State = "closed" }},
		{name: "two open pull requests of the branch give no attested input",
			edit: func(s *legacyTaskWorkflow) { s.PullRequests = append(s.PullRequests, s.PullRequests[0]) }},
		{name: "a pull request of a sibling task's branch alone gives no attested input",
			edit: func(s *legacyTaskWorkflow) { s.PullRequests[0].Branch = "legion/LEGION-72.b" }},
		{name: "the issue's pull request beside an open one of a sibling task's branch gives the attested input", attests: true,
			edit: func(s *legacyTaskWorkflow) {
				sibling := s.PullRequests[0]
				sibling.Number, sibling.Branch = 8, "legion/LEGION-72.b"
				s.PullRequests = append(s.PullRequests, sibling)
			}},
		{name: "the issue's pull request beside an open one of another repository gives the attested input", attests: true,
			edit: func(s *legacyTaskWorkflow) {
				foreign := s.PullRequests[0]
				foreign.Repo, foreign.HeadSHA = "other/widgets", "ea11ed0000000000000000000000000000000000"
				s.PullRequests = append(s.PullRequests, foreign)
			}},
		{name: "the same branch in another repository alone gives no attested input",
			edit: func(s *legacyTaskWorkflow) { s.PullRequests[0].Repo = "other/widgets" }},
		{name: "a review that names another pull request gives no attested input",
			edit: func(s *legacyTaskWorkflow) { s.Runs[0].PRRepo, s.Runs[0].PRNumber = "acme/widgets", 9 }},
		{name: "a review that names its pull request gives the attested input", attests: true,
			edit: func(s *legacyTaskWorkflow) { s.Runs[0].PRRepo, s.Runs[0].PRNumber = "acme/widgets", 7 }},
		{name: "an owner-hosted review also needs pull request evidence",
			edit: func(s *legacyTaskWorkflow) {
				s.Runs[0].Role, s.Runs[0].Record.Type = "architect", "review"
				s.Runs[0].Claim = "legion-p-legion-72-architect"
				s.PullRequests[0].HeadUpdatedAt = new(entered.Add(time.Minute))
			}},
		{name: "a recorded start proves the input even if the pull request later closed", attests: true,
			edit: func(s *legacyTaskWorkflow) {
				s.Runs[0].StartCommit = head
				s.PullRequests[0].State = "closed"
			}},
		{name: "a counted review with no start commit gives no attested input",
			edit: func(s *legacyTaskWorkflow) {
				s.Runs[0].Uncounted, s.Runs[0].Starts = false, 1
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var source legacyTaskWorkflow
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{
				"issue":{"repo":"acme/widgets","github_repo":"ACME/Widgets"},
				"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2}],
				"runs":[{"task":"a","kind":"step","place":2,"starts":0,"generation":1,"run":"open","role":"reviewer","claim":%q,
					"entry":1,"started_at":%q,"record":{"id":%q},"uncounted":true}],
				"claims":[{"token":%q,"role":"reviewer","state":"registered","session":"ses-reviewer","generation":1,"serving_generation":1,"served_entry":1}],
				"phases":[{"step_task":"a","step_place":1,"role":"implementer","claim":%q,"handoff_commit":%q,"completed_at":%q}],
				"pull_requests":[{"repo":"acme/widgets","number":7,"branch":"legion/LEGION-72","head_sha":%q,"head_updated_at":%q,"state":"open"}]
			}`, reviewer, entered.Format(time.RFC3339Nano), review, reviewer, builder, head, completed.Format(time.RFC3339Nano),
				head, pushed.Format(time.RFC3339Nano))), &source); err != nil {
				t.Fatal(err)
			}
			if tc.edit != nil {
				tc.edit(&source)
			}
			staged := stage
			var err error
			staged.Legacy, err = json.Marshal(source)
			if err != nil {
				t.Fatal(err)
			}
			source, err = decodeTaskImportSource(issue, staged)
			if err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, staged, stage.ID, source, nil)
			if err != nil {
				t.Fatal(err)
			}
			reviewing := findImportAttempt(imported.Attempts, review)
			if reviewing == nil || findImportAttempt(imported.Attempts, implemented) == nil {
				t.Fatalf("the import lost the review %s or the implementation %s of %s: %+v", review, implemented, issue, imported.Attempts)
			}
			var want []dispatch.WorkflowInput
			if tc.attests {
				want = []dispatch.WorkflowInput{{Attempt: implemented, Attests: true}}
			}
			if !slices.Equal(reviewing.Inputs, want) {
				t.Fatalf("the review's inputs are %+v, want %+v", reviewing.Inputs, want)
			}
			if source.Runs[0].Role != "reviewer" {
				return
			}
			revision := tc.revision
			if tc.attests {
				revision = head
			}
			if len(reviewing.Launches) != 1 || reviewing.Launches[0].Placement == nil ||
				reviewing.Launches[0].Placement.Revision != revision {
				t.Fatalf("the review's launches are %+v, want one launch bound to revision %q", reviewing.Launches, revision)
			}
		})
	}
}
