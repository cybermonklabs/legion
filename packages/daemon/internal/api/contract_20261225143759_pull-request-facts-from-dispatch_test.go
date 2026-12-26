package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// shownPullRequestFacts is state as a caller below the entry is served it: every issue writing its
// generation and the pull requests of the issue and of its tasks.
func shownPullRequestFacts(state State) State {
	issues := make(map[string]Issue, len(state.Issues))
	for key, issue := range state.Issues {
		issues[key] = withPullRequestFacts(issue)
	}
	state.Issues = issues
	return state
}

func pullRequestFactsState() State {
	pull := PullRequestView{Repo: "acme/widgets", Number: 7, Head: strings.Repeat("a", 40), State: "open"}
	taskPull := PullRequestView{Repo: "acme/widgets", Number: 8, Head: strings.Repeat("b", 40), State: "merged"}
	return State{Issues: map[string]Issue{"LEGION-208": {
		Key: "LEGION-208", Generation: 3, Phase: phase.Implementing, Status: "in_progress",
		Workers:      map[claim.Role]PhaseView{},
		PullRequest:  &pull,
		PullRequests: []SetPullRequestView{{PullRequestView: pull}, {PullRequestView: taskPull, Task: "b", Linked: true}},
		Tasks:        []TaskView{{ID: "b", State: "running", Needs: []string{}, PullRequest: &taskPull}},
	}}}
}

type servedPullRequestFacts struct {
	generation                                 *uint64
	pullRequest, pullRequests, taskPullRequest bool
}

func pullRequestFactsOf(t *testing.T, body []byte) servedPullRequestFacts {
	t.Helper()
	var issue map[string]json.RawMessage
	if err := json.Unmarshal(body, &issue); err != nil {
		t.Fatalf("decode the issue %s: %v", body, err)
	}
	var served servedPullRequestFacts
	if raw, held := issue["generation"]; held {
		var generation uint64
		if err := json.Unmarshal(raw, &generation); err != nil {
			t.Fatalf("decode generation %s: %v", raw, err)
		}
		served.generation = &generation
	}
	_, served.pullRequest = issue["pullRequest"]
	_, served.pullRequests = issue["pullRequests"]
	var tasks []map[string]json.RawMessage
	if err := json.Unmarshal(issue["tasks"], &tasks); err != nil || len(tasks) != 1 {
		t.Fatalf("the issue serves tasks %s, want the one task: %v", issue["tasks"], err)
	}
	_, served.taskPullRequest = tasks[0]["pullRequest"]
	return served
}

func TestAStateReaderAtTheEntryReadsNoGenerationAndNoPullRequestOfAnIssue(t *testing.T) {
	t.Parallel()
	state := pullRequestFactsState()
	handler := stateServer(t, state, nil)
	const operator = "192.0.2.1:41000"
	for _, tc := range []struct {
		name     string
		contract int
		legacy   bool
	}{
		{name: "a caller stating the contract just below the entry", contract: entryNumber(pullRequestFactsFromDispatchContract) - 1, legacy: true},
		{name: "a caller stating the entry", contract: entryNumber(pullRequestFactsFromDispatchContract)},
		{name: "a caller stating nothing", contract: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var served struct {
				Issues map[string]json.RawMessage `json:"issues"`
			}
			if err := json.Unmarshal(stateStating(t, handler, operator, tc.contract), &served); err != nil {
				t.Fatal(err)
			}
			recorded := asked(t, handler, operator, "/legion/v1/issues/LEGION-208/record", tc.contract)
			if recorded.Code != http.StatusOK {
				t.Fatalf("the record of LEGION-208 = %d, want 200; body %s", recorded.Code, recorded.Body)
			}
			for answer, body := range map[string][]byte{"the state": served.Issues["LEGION-208"], "the record": recorded.Body.Bytes()} {
				facts := pullRequestFactsOf(t, body)
				want := servedPullRequestFacts{pullRequest: tc.legacy, pullRequests: tc.legacy, taskPullRequest: tc.legacy}
				if tc.legacy && (facts.generation == nil || *facts.generation != 3) {
					t.Errorf("%s serves LEGION-208's generation %v, want 3 below the entry", answer, facts.generation)
				}
				if !tc.legacy && facts.generation != nil {
					t.Errorf("%s serves LEGION-208's generation %d at the entry, want none", answer, *facts.generation)
				}
				facts.generation = nil
				if facts != want {
					t.Errorf("%s serves pullRequest %t, pullRequests %t and tasks[].pullRequest %t, want %t for each",
						answer, facts.pullRequest, facts.pullRequests, facts.taskPullRequest, tc.legacy)
				}
			}
		})
	}
	if source := state.Issues["LEGION-208"]; source.PullRequest == nil || len(source.PullRequests) != 2 ||
		source.Tasks[0].PullRequest == nil || source.Generation != 3 {
		t.Errorf("serving the entry changed the source issue: %+v", source)
	}
}
