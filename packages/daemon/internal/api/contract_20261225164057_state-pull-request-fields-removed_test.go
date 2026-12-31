package api

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  statePullRequestFieldsRemovedContract,
		states: func(*testing.T) []State { return []State{pullRequestFieldsState()} },
		answers: func(t *testing.T) map[AnswerID]answerFixture {
			below := entryNumber(statePullRequestFieldsRemovedContract) - 1
			historical := stateFor(pullRequestFieldsState(), below, below, nil)
			values := stateFor(stateCarryingEveryDeclaredValue(t), below, below, nil)
			issues := []any{historical.Issues["LEGION-208"]}
			for _, key := range slices.Sorted(maps.Keys(values.Issues)) {
				issues = append(issues, values.Issues[key])
			}
			return map[AnswerID]answerFixture{
				AnswerState:       {bodies: []any{historical, values}},
				AnswerIssueRecord: {bodies: issues},
			}
		},
		carry: func(state State) State {
			issues := maps.Clone(state.Issues)
			keys := slices.Sorted(maps.Keys(issues))
			if len(keys) > 0 {
				carried := pullRequestFieldsState().Issues["LEGION-208"]
				issue := issues[keys[0]]
				wait := *carried.CloseWait
				if issue.CloseWait != nil {
					wait.InFlight = issue.CloseWait.InFlight
				}
				issue.PullRequest, issue.PullRequests = carried.PullRequest, carried.PullRequests
				issue.MergeWait, issue.CloseWait, issue.SubmittedReviews = carried.MergeWait, &wait, carried.SubmittedReviews
				issues[keys[0]] = issue
			}
			state.Issues = issues
			return state
		},
	})
}

func pullRequestFieldsState() State {
	at := time.Date(2026, 12, 25, 16, 40, 57, 0, time.UTC)
	head := "4f1c7b2e9a35d80c6b1f4e7a2d9c3b5e8f0a6d21"
	pull := PullRequestView{Repo: "acme/widgets", Number: 1251, Head: head, State: "open",
		MergeState: "blocked", ReviewDecision: "approved"}
	return State{
		Daemon: DaemonInfo{Project: "legion", SchemaVersion: 1, Boots: 1, FirstBootAt: at, StartedAt: at},
		Issues: map[string]Issue{
			"LEGION-208": {
				Key: "LEGION-208", Generation: 3, Phase: phase.Verifying, Status: "testing", Tree: "LEGION-208",
				Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{},
				PullRequest:  &pull,
				PullRequests: []SetPullRequestView{{PullRequestView: pull, Task: "a", Linked: true}},
				MergeWait: &MergeWaitView{WaitsOn: head, MergeState: "blocked", StateReadAt: &at, HeadUpdatedAt: &at,
					CheckRuns: 2, ToldHead: head, ToldState: "blocked"},
				CloseWait: &CloseWaitView{
					Since:        &at,
					Beneath:      []CloseWaitIssueView{{Key: "LEGION-209", Status: "in_progress", Since: at}},
					OpenChildren: []CloseWaitIssueView{{Key: "LEGION-210", Status: "backlog", Since: at}},
					PullRequests: []CloseWaitPullRequestView{{Repo: "acme/gadgets", Number: 7, Hold: "open", Since: at}},
					Checks:       []CloseWaitCheckView{{ID: "c-after", When: "after_merge", Answer: "no", Reason: "it failed", Since: at}},
					Production: &CloseWaitProductionView{State: "open", Generation: 3, Merge: head,
						Outcome: "pass", NextLookAt: &at, Since: at},
					ProductionChecks: []CloseWaitProductionView{{State: "open", Generation: 3, Merge: head,
						OpenedAt: &at, Outcome: "pass", NextLookAt: &at, Since: at}},
					Defects: []CloseWaitDefectView{{ID: "7", Kind: "defect", Role: "merger", Text: "the retry never stops",
						Head: head, Check: "c-after", Since: at}},
					NextChanges: 2,
					Unapproved:  &CloseWaitUnapprovedView{Checks: []string{"c-old"}, Since: at},
					Unread:      &CloseWaitUnreadView{Cause: "no read of the checks since the merge", Since: at},
				},
				SubmittedReviews: []SubmittedReviewView{{Repo: "acme/widgets", Number: 1251, ReviewID: 4203, Event: "approve",
					Head: head, Claim: "legion-legion-legion-208-reviewer", Session: "ses_reviewer", Entry: 2, SubmittedAt: at}},
				Tasks: []TaskView{{ID: "a", State: "running", Needs: []string{}, Kind: "step", Phase: "reviewing",
					Branch: "legion/LEGION-208", Position: 2, Role: "reviewer", Agent: "reviewer",
					PullRequest: &pull,
					MergeWait: &MergeWaitView{WaitsOn: head, MergeState: "blocked", StateReadAt: &at, HeadUpdatedAt: &at,
						CheckRuns: 2, ToldHead: head, ToldState: "blocked"},
				}},
			},
		},
	}
}
