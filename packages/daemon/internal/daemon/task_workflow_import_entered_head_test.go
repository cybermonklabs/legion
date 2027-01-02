package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A review the release before entered before it counted starts kept no start commit. The import starts
// it at the latest earlier pass of its task, the implementation's handoff commit, and the review attests
// that pass. The head the issue's pull request had reached when the review entered is a branch tip, not
// a pass: the import reads no pull request for it, so each state of the pull requests the release
// before kept gives the same input and the same revision. An implementation that completed only after
// the review entered is no earlier pass, and the review takes no input.
func TestTheImportGivesALeftReviewTheLatestEarlierPassWhateverItsPullRequestSays(t *testing.T) {
	t.Parallel()
	const (
		issue    = "LEGION-72"
		review   = "a2c1d9e8-3b47-4f6a-8e5d-2c9b7f1a6e33"
		builder  = "legion-p-legion-72-implementer"
		reviewer = "legion-p-legion-72-reviewer"
		head     = "e322e40000000000000000000000000000000000"
		other    = "ea11ed0000000000000000000000000000000000"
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
	pull := func(repo string, number int, branch, sha string, at time.Time, state string) string {
		return fmt.Sprintf(`{"repo":%q,"number":%d,"branch":%q,"head_sha":%q,"head_updated_at":%q,"state":%q}`,
			repo, number, branch, sha, at.Format(time.RFC3339Nano), state)
	}
	issuePull := pull("acme/widgets", 7, "legion/LEGION-72", head, pushed, "open")
	for _, tc := range []struct {
		name  string
		pulls []string
		edit  func(*legacyTaskWorkflow)
		none  bool
	}{
		{name: "the pull request stood at the handoff commit before the review entered", pulls: []string{issuePull}},
		{name: "no pull request"},
		{name: "a head pushed after the review entered",
			pulls: []string{pull("acme/widgets", 7, "legion/LEGION-72", head, entered.Add(time.Minute), "open")}},
		{name: "a pull request at another head", pulls: []string{pull("acme/widgets", 7, "legion/LEGION-72", other, pushed, "open")}},
		{name: "a closed pull request", pulls: []string{pull("acme/widgets", 7, "legion/LEGION-72", head, pushed, "closed")}},
		{name: "two open pull requests of the branch", pulls: []string{issuePull, issuePull}},
		{name: "a pull request of a sibling task's branch alone",
			pulls: []string{pull("acme/widgets", 7, "legion/LEGION-72.b", head, pushed, "open")}},
		{name: "the issue's pull request beside an open one of a sibling task's branch",
			pulls: []string{issuePull, pull("acme/widgets", 8, "legion/LEGION-72.b", head, pushed, "open")}},
		{name: "the issue's pull request beside an open one of another repository",
			pulls: []string{issuePull, pull("other/widgets", 7, "legion/LEGION-72", other, pushed, "open")}},
		{name: "the same branch in another repository alone",
			pulls: []string{pull("other/widgets", 7, "legion/LEGION-72", head, pushed, "open")}},
		{name: "a review that names another pull request", pulls: []string{issuePull},
			edit: func(s *legacyTaskWorkflow) { s.Runs[0].PRRepo, s.Runs[0].PRNumber = "acme/widgets", 9 }},
		{name: "a review that names its pull request", pulls: []string{issuePull},
			edit: func(s *legacyTaskWorkflow) { s.Runs[0].PRRepo, s.Runs[0].PRNumber = "acme/widgets", 7 }},
		{name: "an owner-hosted review", pulls: []string{pull("acme/widgets", 7, "legion/LEGION-72", head, entered.Add(time.Minute), "open")},
			edit: func(s *legacyTaskWorkflow) {
				s.Runs[0].Role, s.Runs[0].Record.Type = "architect", "review"
				s.Runs[0].Claim = "legion-p-legion-72-architect"
			}},
		{name: "a recorded start and a pull request that later closed",
			pulls: []string{pull("acme/widgets", 7, "legion/LEGION-72", head, pushed, "closed")},
			edit:  func(s *legacyTaskWorkflow) { s.Runs[0].StartCommit = head }},
		{name: "a counted review with no start commit", pulls: []string{issuePull},
			edit: func(s *legacyTaskWorkflow) { s.Runs[0].Uncounted, s.Runs[0].Starts = false, 1 }},
		{name: "an implementation completed after the review entered gives no input", pulls: []string{issuePull}, none: true,
			edit: func(s *legacyTaskWorkflow) { s.Phases[0].CompletedAt = new(entered.Add(time.Minute)) }},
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
				"phases":[{"step_task":"a","step_place":1,"role":"implementer","claim":%q,"handoff_commit":%q,"completed_at":%q}]
			}`, reviewer, entered.Format(time.RFC3339Nano), review, reviewer, builder, head, completed.Format(time.RFC3339Nano))), &source); err != nil {
				t.Fatal(err)
			}
			if tc.edit != nil {
				tc.edit(&source)
			}
			kept, err := json.Marshal(source)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(kept, &fields); err != nil {
				t.Fatal(err)
			}
			fields["pull_requests"] = json.RawMessage("[" + strings.Join(tc.pulls, ",") + "]")
			staged := stage
			if staged.Legacy, err = json.Marshal(fields); err != nil {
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
			want, revision := []dispatch.WorkflowInput{{Attempt: implemented, Attests: true}}, head
			if tc.none {
				want, revision = nil, ""
			}
			if !slices.Equal(reviewing.Inputs, want) {
				t.Fatalf("the review's inputs are %+v, want %+v", reviewing.Inputs, want)
			}
			if source.Runs[0].Role != "reviewer" {
				return
			}
			if len(reviewing.Launches) != 1 || reviewing.Launches[0].Placement == nil ||
				reviewing.Launches[0].Placement.Revision != revision {
				t.Fatalf("the review's launches are %+v, want one launch bound to revision %q", reviewing.Launches, revision)
			}
		})
	}
}
