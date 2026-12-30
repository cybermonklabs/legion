//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
)

type ListenerBridgeFixture struct {
	Mu         sync.Mutex
	State      cirecord.State
	Held       bool
	Err        error
	ErrNumber  string
	GapNumber  string
	Gap        error
	ByNumber   map[string]cirecord.State
	Repository string
	Commit     string
	BeforeRead func(context.Context)
}

func (f *ListenerBridgeFixture) Set(state cirecord.State, held bool, err error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.State, f.Held, f.Err = state, held, err
}

func (f *ListenerBridgeFixture) SetNumber(number string, state cirecord.State) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if f.ByNumber == nil {
		f.ByNumber = map[string]cirecord.State{}
	}
	f.ByNumber[number] = state
}

func (f *ListenerBridgeFixture) Head(ctx context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
	commit := f.Commit
	if commit == "" {
		commit = HeadCommit
	}
	if owner == "acme" && repo == "gadgets" && number == "71" && sha == commit {
		return cirecord.State{
			Owner: owner, Repo: repo, Number: number, SHA: sha, RunsWhole: true,
			Checks: map[string]cirecord.Check{"runme": {
				Name: "runme", CheckRunID: 4, Status: "in_progress", AppID: contracts.GithubActionsAppID, SuiteID: "100",
			}},
			SuiteFacts: BridgeSuiteFacts(),
		}, true, nil
	}
	repository := f.Repository
	if repository == "" {
		repository = "acme/widgets"
	}
	if owner+"/"+repo != repository || sha != commit {
		return cirecord.State{}, false, nil
	}
	if f.BeforeRead != nil && number == "70" {
		f.BeforeRead(ctx)
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if number == f.ErrNumber {
		return cirecord.State{}, false, errors.New("listener read interrupted")
	}
	if number == f.GapNumber {
		return cirecord.State{}, false, f.Gap
	}
	if state, ok := f.ByNumber[number]; ok {
		return state, true, nil
	}
	if number != "70" {
		return cirecord.State{}, false, nil
	}
	return f.State, f.Held, f.Err
}

func BridgeSuiteFacts() map[string]cirecord.SuiteFacts {
	return map[string]cirecord.SuiteFacts{
		"100": {
			Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: "100",
			Attempts: []cirecord.Attempt{{Number: 1, StartedAt: CiSuiteStartedAt}},
		},
	}
}

func SettledBridgeFixture(conclusion string) cirecord.State {
	state := cirecord.State{Owner: "acme", Repo: "widgets", Number: "70", SHA: HeadCommit, RunsWhole: true}
	if conclusion != "" {
		state.Checks = map[string]cirecord.Check{"runme": {
			Name: "runme", AppID: contracts.GithubActionsAppID, SuiteID: "100", CheckRunID: 23, Status: "completed", Conclusion: conclusion,
			StartedAt: CiRunStartedAt, CompletedAt: CiRunCompletedAt, ObservedAt: CiRunCompletedAt,
		}}
		state.SuiteFacts = BridgeSuiteFacts()
	}
	state.SettledHash = state.Hash()
	return state
}

func LegacyBridgeRun(sha string, held ...map[string]any) GitHubRoute {
	return GitHubRoute{
		Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			runs := []map[string]any{}
			if r.PathValue("sha") == sha {
				runs = append(runs, held...)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": runs, "total_count": len(runs)})
		},
	}
}
