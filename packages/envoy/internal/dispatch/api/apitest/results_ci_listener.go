//go:build testhooks

package apitest

import (
	"context"
	"errors"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

type ListenerBridgeFixture struct {
	Mu         sync.Mutex
	State      cirecord.State
	held       bool
	err        error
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
	f.State, f.held, f.err = state, held, err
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
	return f.State, f.held, f.err
}

func BridgeSuiteFacts() map[string]cirecord.SuiteFacts {
	return map[string]cirecord.SuiteFacts{
		"100": {
			Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: "100",
			Attempts: []cirecord.Attempt{{Number: 1, StartedAt: CiSuiteStartedAt}},
		},
	}
}
