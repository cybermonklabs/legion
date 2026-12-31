package api

import (
	"encoding/json"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// 20261231051937 claims-exhausted: a claim whose retry budget ran out now ends in a state of its
// own, `exhausted` (supervise.StateExhausted), where it ended `failed` before: a worker of any role
// but the architect, and the controller, whose launch failures, deaths with work outstanding or
// prompt retirements ran out. Every other end of a claim stays `failed`, so a reader can tell a
// claim that spent its budget, which the daemon starts no more until a person or the controller
// retries it, from one that failed for a cause no retry of the daemon's own would clear. An
// architect never spends a budget: a refused launch keeps it launching and the daemon retries it at
// a capped interval, so no architect is ever exhausted and `issues.*.architect.state` takes no new
// value. The word of an exhausted claim is `exhausted` too (api.ClaimExhausted), beside the claim
// words of the claim-words entry (20261225163408). Four key paths take the value: the claim state
// of an issue's workers and of an issue's claims, `issues.*.workers.*.claim.state` and
// `issues.*.claims.*.claim.state` of `GET /legion/v1/state` (and `workers.*.claim.state` and
// `claims.*.claim.state` of `GET /legion/v1/issues/{key}/record`), the agent actions' `state`, and
// the end of a claim a project release stopped, `projectRelease.result.claims.*.ended`
// (api.ReleasedClaimEndOf). `strandedClaims.*.state` takes none: no answer writes `strandedClaims`
// since claim-suspension-removed (20261225163407). A reader before this entry parses each of them
// with a `z.enum` that refuses a value it does not name, and the whole body with it, so a caller
// that states a contract below this entry is served the older value that stands for an exhausted
// claim: `failed to start`, the claim word of a failed claim, from the claim-words entry on, and
// below it the stored state `failed`. The claim views' value strip (withExhaustedClaimViews) and
// the project release's (withExhaustedReleaseEnds, `failed` too) do it for the state and the issue
// record, shapeAnswer's row does it for the agent actions' answer, the operator's claim routes do
// it for the contract their caller states (`failed` to one that states none), and StateChangesAt
// does it in stored states before it serves a claim's change as words, so the state lane serves an
// older reader `failed`, or `failed to start`, and leaves out a move that then moves nothing.
const claimsExhaustedContract = 20261231051937

var exhaustedClaims = []EnumeratedValue{{Value: string(supervise.StateExhausted), Since: claimsExhaustedContract}}

func init() {
	registerEntry(contractEntry{
		id: claimsExhaustedContract, slug: "claims-exhausted",
		valueStrips: []valueStrip{
			{issue: withExhaustedClaimViews, dropped: droppedExhaustedClaim},
			{state: withExhaustedReleaseEnds, dropped: droppedExhaustedReleaseEnd},
		},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: issueKeyPath + "workers.*.claim.state", values: exhaustedClaims},
			{answer: AnswerState, keyPath: issueKeyPath + "claims.*.claim.state", values: exhaustedClaims},
			{answer: AnswerAgentAction, keyPath: "state", values: exhaustedClaims},
			{answer: AnswerState, keyPath: releasedClaimEndPath, values: exhaustedClaims},
		},
	})
}

const (
	droppedExhaustedClaim      = "the claim state of every claim view a caller's reader does not admit, served as the older value that stands for it: an exhausted claim as failed to start, or below the claim words as failed"
	droppedExhaustedReleaseEnd = "the end of every claim a project release stopped that a caller's reader does not admit, served as the older word that stands for it: exhausted as failed, else unrecorded"
	releasedClaimEndPath       = "projectRelease.result.claims.*.ended"
)

// claimStateAt is the claim state a caller served at contract reads for state, a claim word or a
// stored state: the older value that stands for an exhausted claim below this entry, and state
// itself otherwise.
func claimStateAt(state string, contract int) string {
	switch {
	case state != string(ClaimExhausted) || contract >= entryNumber(claimsExhaustedContract):
		return state
	case contract < entryNumber(claimWordsContract):
		return string(supervise.StateFailed)
	}
	return string(ClaimFailedToStart)
}

func withExhaustedClaimViews(issue Issue, restore int) (Issue, bool) {
	arrivals := arrivalsAt(issueKeyPath + "workers.*.claim.state")
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		if !arrivals.heldBack(view.State, restore) {
			return view
		}
		if view.State == string(ClaimExhausted) {
			view.State = claimStateAt(view.State, restore)
		} else {
			view.State = ""
		}
		return view
	})
}

func withExhaustedReleaseEnds(state State, restore int) (State, bool) {
	release := state.ProjectRelease
	if release == nil {
		return state, false
	}
	arrivals := arrivalsAt(releasedClaimEndPath)
	unadmitted := func(line ReleasedClaim) bool {
		return line.Ended != "" && arrivals.heldBack(string(line.Ended), restore)
	}
	if !slices.ContainsFunc(release.Result.Claims, unadmitted) {
		return state, false
	}
	served := *release
	served.Result.Claims = slices.Clone(release.Result.Claims)
	for i, line := range served.Result.Claims {
		if !unadmitted(line) {
			continue
		}
		served.Result.Claims[i].Ended = ReleasedClaimUnrecorded
		if line.Ended == ReleasedClaimEnd(supervise.StateExhausted) {
			served.Result.Claims[i].Ended = ReleasedClaimEnd(supervise.StateFailed)
		}
	}
	state.ProjectRelease = &served
	return state, true
}

// withExhaustedClaimsFailed serves a caller below this entry the stored state `failed` where a
// claim's change of the state lane names `exhausted`, and leaves out a change that then moves
// nothing. It reads stored states, before StateChangesAt serves them as claim words.
func withExhaustedClaimsFailed(changes []stateevent.FieldChange, contract int) []stateevent.FieldChange {
	if contract >= entryNumber(claimsExhaustedContract) {
		return changes
	}
	exhausted := func(value json.RawMessage) bool {
		var state string
		return json.Unmarshal(value, &state) == nil && state == string(supervise.StateExhausted)
	}
	failed, _ := json.Marshal(string(supervise.StateFailed))
	served := make([]stateevent.FieldChange, 0, len(changes))
	for _, change := range changes {
		if change.Field == stateevent.FieldClaim && (exhausted(change.Old) || exhausted(change.New)) {
			if exhausted(change.Old) {
				change.Old = failed
			}
			if exhausted(change.New) {
				change.New = failed
			}
			if string(change.Old) == string(change.New) {
				continue
			}
		}
		served = append(served, change)
	}
	return served
}
