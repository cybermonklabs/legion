package api

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// 20261222043510 claim-words: a claim's state is served as one of four claim words, the words of a
// session's start and run (amendment v10 R42: a session is starting, running or failed to start;
// dispatch://SAMI-1/comment/35c0397e-d495-4e7f-83ee-99070beafe51), with whether its agent is in a
// turn beside the word. The word of each state a claim is stored in (ClaimWordOf):
//
//   - `queued` for queued, a claim no session of which runs;
//   - `starting` for launching, shim_connected and registered, a launch that has not reached its
//     agent's ready;
//   - `running` for ready, working and idle, an agent that said it is ready;
//   - `failed to start` for failed, with its cause beside it as before (`failure`,
//     `lastStartFailure`, `lastDeathCause`).
//
// No other word is served. `inTurn` is true exactly for a claim stored working, whose agent's turn
// or compaction is under way, the one fact of the stored state `running` does not say.
//
// The words are added to `state` of each claim view of `GET /legion/v1/state`, of its observed
// view and of `GET /legion/v1/issues/{key}/record` (`issues.*.architect.state`,
// `issues.*.workers.*.claim.state` and `issues.*.claims.*.claim.state`, the claim-identities
// entry's map), and to `state` of the agent actions' answer (`POST
// /legion/v1/agents/stop` and `/retry`); `packages/contracts/src/legion-api.ts` admits them in
// LEGION_CLAIM_STATES. A caller below this entry reads each field with an enumeration of the stored
// states, so it is served the stored state in place of the word: on the claim views by this
// entry's value strip (withStoredClaimStates), which follows the contract the caller states, else
// its pod's lowest, and on the agent actions' answer by this entry's row of shapeAnswer, which
// follows the same contract. `inTurn` is a key this entry adds to each claim view of those three
// bodies, so a caller below the entry is served no such key (this entry's band, withoutInTurn,
// which follows the contract the caller states, else its pod's highest). The operator's claim view
// (`legion claims list` and `show`) carries the word and `inTurn` too, and no contract shapes it:
// the `legion` command that reads it is built from the daemon's own commit.
//
// The state lane carries the words as well. Each claim write that moves the stored state queues its
// row as before, holding the stored states it moved between (store's queueClaimState), and the
// lane's executor serves the row at the daemon's own contract (StateChangesAt, internal/daemon's
// stateEventOf): a `claim` change names the word where the word moved, and an `inTurn` change,
// with the claim's role, whether the claim is in a turn where that moved. A move inside one word
// that leaves `inTurn` as it was, ready to idle, names no field: its event keeps its sequence with
// `changes: []`. The lane names no reader's contract, and a daemon of a release before the entry
// publishes the same rows as the stored states, as it did. `legionStateMessage` admits an
// `inTurn` change and a change event of no field.
//
// No claim is `retired` or `launch_uncertain` any more. What each former producer does now:
//
//   - The operator's stop, the tree's and the issue's close, the operator's close, a spawn the
//     workflow no longer wants and a worker's exit used to retire the claim. Each now ends its
//     session: the process goes, the recorded session is kept, and the claim stands queued, so the
//     desired state decides whether it starts again (supervise's ended).
//   - A launch the previous daemon did not finish was restored `launch_uncertain`, and so was a
//     refused release of one. It is now restored launching with no process recorded
//     (supervise.Claim.UnfinishedLaunch), and the boot releases it to queued
//     (supervise.Machine.ReleaseUnfinishedLaunch) before it starts the claim again.
//
// So no answer serves `retired` or `launch_uncertain` as a claim's state, nor `retired` as a
// stranded claim's. Each stays a recorded value of its field, because a value, once a contract
// admits it, stays admitted.
const claimWordsContract = 20261222043510

func init() {
	registerEntry(contractEntry{
		id: claimWordsContract, slug: "claim-words",
		bands: []stateNarrowing{{
			contract: claimWordsContract, issue: withoutInTurn, dropped: "the claim views' inTurn",
		}},
		valueStrips: []valueStrip{{issue: withStoredClaimStates, dropped: droppedClaimWord}},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: issueKeyPath + "architect.state", values: claimWords},
			{answer: AnswerState, keyPath: issueKeyPath + "workers.*.claim.state", values: claimWords},
			{answer: AnswerState, keyPath: issueKeyPath + "claims.*.claim.state", values: claimWords},
			{answer: AnswerAgentAction, keyPath: "state", values: claimWords},
		},
	})
}

// claimWords is the three words this entry adds to a claim's `state`. `queued` is a stored state
// every reader admits already, so it arrives with no entry.
var claimWords = []EnumeratedValue{
	{Value: string(ClaimStarting), Since: claimWordsContract},
	{Value: string(ClaimRunning), Since: claimWordsContract},
	{Value: string(ClaimFailedToStart), Since: claimWordsContract},
}

// droppedClaimWord is what the log line of this entry's value strip names as dropped.
const droppedClaimWord = "the claim word of every claim view a caller's reader does not admit, served as the stored state"

// withoutInTurn is the issue with no claim view carrying `inTurn`, the one key this entry added to
// a claim view.
func withoutInTurn(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.InTurn = nil
		return view
	})
}

// withStoredClaimStates is the issue with each claim view whose word restore's reader does not
// admit served as the state the claim is stored in (ClaimView's stored), the value that reader
// read before this entry. It follows the declared table (claimViewStates with this entry's words)
// and takes any word the table holds back from restore (fieldArrivals.heldBack says which words
// and why): today the `starting`, `running` and `failed to start` of this entry. The two claim
// views' rows take one list, so the architect's row answers for both. A view whose word restore's
// reader admits, `queued` among them, stays as it is.
//
// The issue is a value of its own, and withEachClaimView copies each view it changes, so the
// state the source answered is left as it was. It reports whether it served a view its stored
// state, which is what the log line of this strip is written from (tookOff).
func withStoredClaimStates(issue Issue, restore int) (Issue, bool) {
	arrivals := arrivalsAt(issueKeyPath + "architect.state")
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		if arrivals.heldBack(view.State, restore) {
			view.State = string(view.stored)
		}
		return view
	})
}

// StateChangesAt is changes, the field changes of one state row, as the state lane serves them to
// a reader at contract. A row's claim change keeps the stored states it moved between, as every
// release before the claim-words entry queued and published it (store's queueClaimState), so a
// reader below the entry is served the row's changes as they stand. A reader at or above it is
// served, for each claim change, the claim's word where the word moved and an inTurn change
// (stateevent.FieldInTurn) where whether it is in a turn moved, each from null where the store held
// no row of the claim; a raw move inside one word that leaves inTurn as it was, a claim from ready
// to idle, is no change to that reader. Every other change stays as it is. So the event of a row
// whose one change is such a move names no field at that contract, and still holds its sequence,
// which the reader counts its events by. It refuses a claim change whose old or new value is no
// JSON string and no null: no row is written so.
func StateChangesAt(changes []stateevent.FieldChange, contract int) ([]stateevent.FieldChange, error) {
	if contract < entryNumber(claimWordsContract) {
		return changes, nil
	}
	served := make([]stateevent.FieldChange, 0, len(changes))
	for _, change := range changes {
		if change.Field != stateevent.FieldClaim {
			served = append(served, change)
			continue
		}
		old, err := storedClaimState(change.Old)
		if err != nil {
			return nil, fmt.Errorf("the old value of the %s claim change: %w", change.Role, err)
		}
		moved, err := storedClaimState(change.New)
		if err != nil {
			return nil, fmt.Errorf("the new value of the %s claim change: %w", change.Role, err)
		}
		if oldWord, newWord := claimWordValue(old), claimWordValue(moved); string(oldWord) != string(newWord) {
			served = append(served, stateevent.FieldChange{Field: stateevent.FieldClaim, Role: change.Role, Old: oldWord, New: newWord})
		}
		if oldTurn, newTurn := inTurnValue(old), inTurnValue(moved); string(oldTurn) != string(newTurn) {
			served = append(served, stateevent.FieldChange{Field: stateevent.FieldInTurn, Role: change.Role, Old: oldTurn, New: newTurn})
		}
	}
	return served, nil
}

// storedClaimState is the stored state a row's claim value holds, and the empty state for null,
// the old value of a claim the store held no row of. A row the release before queued holds that
// release's states, which the upgrade's migrations rewrote in the claims table but not in pending
// rows: a suspended or retired claim is queued with its session kept
// (20261222043500_claim_suspension_removed, 20261222043505_claims_over), and a launch_uncertain
// claim is launching, so such a row is served in those states' words.
func storedClaimState(value json.RawMessage) (supervise.ClaimState, error) {
	var state *string
	if err := json.Unmarshal(value, &state); err != nil {
		return "", fmt.Errorf("%s is no JSON string and no null: %w", value, err)
	}
	if state == nil {
		return "", nil
	}
	switch *state {
	case "suspended", "retired":
		return supervise.StateQueued, nil
	case "launch_uncertain":
		return supervise.StateLaunching, nil
	}
	return supervise.ClaimState(*state), nil
}

// claimWordValue is the claim word of a claim stored in state as a published change carries it,
// and null for the empty state.
func claimWordValue(state supervise.ClaimState) json.RawMessage {
	if state == "" {
		return stateevent.Null
	}
	encoded, _ := json.Marshal(string(ClaimWordOf(state)))
	return encoded
}

// inTurnValue is whether a claim stored in state is in a turn as a published change carries it,
// and null for the empty state.
func inTurnValue(state supervise.ClaimState) json.RawMessage {
	if state == "" {
		return stateevent.Null
	}
	encoded, _ := json.Marshal(InTurn(state))
	return encoded
}
