package api

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func nativeWaitContractIssue(issue Issue) Issue {
	at := time.Date(2027, 1, 1, 22, 5, 0, 0, time.UTC)
	issue.Waits = append(slices.Clone(issue.Waits), &WaitView{ID: "native-wait", Issue: issue.Key, Kind: "task", Task: "tests/check",
		Claim: "legion-legion-legion-208-tester", TaskAttempt: "native-attempt", TaskLaunch: 2,
		WaitingOn: "the integration job", DeclaredAt: at, WakeAt: at.Add(time.Hour)})
	issue.TaskWaitsUnavailable = true
	issue.TaskLaunchClaims = []TaskLaunchClaimView{{Task: "tests/check", Attempt: "native-attempt", Launch: 2,
		Session: "native-session", Claim: "legion-legion-legion-208-tester"}}
	return issue
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry: nativeTaskWaitReadContract,
		states: func(*testing.T) []State {
			retained := waitContractView()
			return []State{{Issues: map[string]Issue{retained.Issue: nativeWaitContractIssue(Issue{
				Key: retained.Issue, Generation: 1, Phase: phase.Testing, Status: "in_progress", Tree: retained.Issue,
				Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{}, Waits: []*WaitView{retained},
			})}}}
		},
		carry: func(state State) State {
			state.Issues = maps.Clone(state.Issues)
			if keys := slices.Sorted(maps.Keys(state.Issues)); len(keys) != 0 {
				key := keys[0]
				state.Issues[key] = nativeWaitContractIssue(state.Issues[key])
			}
			return state
		},
	})
}
