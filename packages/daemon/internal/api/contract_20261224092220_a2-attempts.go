package api

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// 20261224092220 a2-attempts: each issue of the state names its mode, run epoch and mode epoch,
// and each claim that serves an A2 session request names its request, run epoch, mode epoch,
// attempt and attempt state. `POST /legion/v1/claims/wait` takes `waitId` and `endsOn` for a
// wait on the claim, which a session with no open step declares, and answers them back.
// `GET /legion/v1/runtime-handles/{handle}` answers Dispatch's runtime handle (contract
// `EngineRuntimeHandle`), read on the daemon's own Dispatch credential, for a state reader.
// A caller below this entry is served none of these keys and calls no such route.
const a2AttemptsContract = 20261224092220

const AnswerRuntimeHandle AnswerID = "runtime-handle"

func init() {
	registerEntry(contractEntry{
		id: a2AttemptsContract, slug: "a2-attempts",
		answers: []Answer{
			{ID: AnswerRuntimeHandle, Routes: []string{"GET /legion/v1/runtime-handles/{handle}"}, Since: a2AttemptsContract},
		},
		identityAnswers: []AnswerID{AnswerRuntimeHandle},
		bands: []stateNarrowing{
			{contract: a2AttemptsContract, state: withoutA2Attempts, dropped: "the issue modes and A2 attempts"},
		},
		enumeratedFields: []EnumeratedField{
			{Answer: AnswerState, KeyPath: issueKeyPath + "mode", Values: a2AttemptValues(dispatch.ModeA1, dispatch.ModeA2)},
			{Answer: AnswerState, KeyPath: issueKeyPath + "architect.attemptState", Values: attemptStates},
			{Answer: AnswerState, KeyPath: issueKeyPath + "workers.*.claim.attemptState", Values: attemptStates},
			{Answer: AnswerState, KeyPath: issueKeyPath + "claims.*.claim.attemptState", Values: attemptStates},
		},
	})
}

var attemptStates = a2AttemptValues(supervise.AttemptFailed, supervise.AttemptRunning, supervise.AttemptStarting, supervise.AttemptWanted)

func a2AttemptValues(values ...string) []EnumeratedValue {
	enumerated := make([]EnumeratedValue, len(values))
	for i, value := range values {
		enumerated[i] = EnumeratedValue{Value: value, Since: a2AttemptsContract}
	}
	return enumerated
}

func withoutA2Attempts(state State) (State, bool) {
	moved := false
	plain := func(c *ClaimView) {
		moved = moved || c.RequestID != "" || c.AttemptState != ""
		c.RequestID, c.RunEpoch, c.ModeEpoch, c.Attempt, c.AttemptState = "", 0, 0, "", ""
	}
	issues := make(map[string]Issue, len(state.Issues))
	for key, issue := range state.Issues {
		moved = moved || issue.Mode != ""
		issue.Mode, issue.RunEpoch, issue.ModeEpoch = "", 0, 0
		if issue.Architect != nil {
			architect := *issue.Architect
			plain(&architect)
			issue.Architect = &architect
		}
		if issue.Claims != nil {
			claims := make(map[claim.Token]IssueClaimView, len(issue.Claims))
			for token, held := range issue.Claims {
				plain(&held.Claim)
				claims[token] = held
			}
			issue.Claims = claims
		}
		if issue.Workers != nil {
			workers := make(map[claim.Role]PhaseView, len(issue.Workers))
			for role, worker := range issue.Workers {
				plain(&worker.Claim)
				workers[role] = worker
			}
			issue.Workers = workers
		}
		if len(issue.Waits) > 0 {
			waits := make([]*WaitView, len(issue.Waits))
			for i, wait := range issue.Waits {
				waits[i] = wait
				if wait != nil && len(wait.EndsOn) > 0 {
					shown := *wait
					shown.EndsOn, moved = nil, true
					waits[i] = &shown
				}
			}
			issue.Waits = waits
		}
		issues[key] = issue
	}
	state.Issues = issues
	return state, moved
}
