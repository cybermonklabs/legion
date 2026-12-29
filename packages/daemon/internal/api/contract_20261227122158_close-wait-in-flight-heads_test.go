package api

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  closeWaitInFlightHeadsContract,
		states: func(*testing.T) []State { return []State{inFlightHeadsState()} },
		answers: func(*testing.T) map[AnswerID]answerFixture {
			state := inFlightHeadsState()
			issue := withPullRequestFields(state.Issues["HEADS-1"])
			state.Issues[issue.Key] = issue
			return map[AnswerID]answerFixture{
				AnswerState:       {bodies: []any{state}},
				AnswerIssueRecord: {bodies: []any{issue}},
			}
		},
		carry: withInFlightHeads,
	})
}

var inFlightHeadsAt = time.Date(2026, 12, 25, 17, 20, 8, 0, time.UTC)

// inFlightHeadsState is an issue whose close waits for one thing: a head an open pull request of
// the issue still holds. No merge holds it and no reason of a change names it.
func inFlightHeadsState() State {
	since := inFlightHeadsAt
	return State{
		Daemon:    DaemonInfo{Project: "heads", SchemaVersion: 1, Boots: 1, FirstBootAt: inFlightHeadsAt, StartedAt: inFlightHeadsAt},
		Admission: Admission{Cap: 2},
		Issues: map[string]Issue{
			"HEADS-1": {Key: "HEADS-1", Generation: 1, Phase: phase.Verifying, Status: "testing", Tree: "HEADS-1",
				Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{},
				CloseWait: &CloseWaitView{Since: &since, InFlight: inFlightHeadsHeld()}},
		},
	}
}

func inFlightHeadsHeld() []CloseWaitHeadView {
	return []CloseWaitHeadView{
		{Task: "default", Head: "8f0ecfb8a1ee42b3e6378561532842befd2946a3", Since: inFlightHeadsAt},
		{Head: "d093ac43495aed0f012614d6bc6462a6df7a01fc", Since: inFlightHeadsAt},
	}
}

func withInFlightHeads(state State) State {
	issues := maps.Clone(state.Issues)
	keys := slices.Sorted(maps.Keys(issues))
	// Only an issue that already waits carries a head still in flight: giving a close wait to an
	// issue that has none would move what the other bands and strips take, which is not this
	// entry's change.
	for _, key := range keys {
		issue := issues[key]
		if issue.CloseWait == nil {
			continue
		}
		wait := *issue.CloseWait
		wait.InFlight = inFlightHeadsHeld()
		issue.CloseWait = &wait
		issues[key] = issue
		break
	}
	state.Issues = issues
	return state
}
