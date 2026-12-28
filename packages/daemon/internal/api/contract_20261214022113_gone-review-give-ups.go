package api

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// 20261214022113 gone-review-give-ups: the intake gives up a review it kept for a pull request the
// daemon did not record yet when GitHub answers the read of its body or of its author's permission
// 404 or 410 at the pull request's recording: the review is gone,
// the recording records the pull request, and the review goes into the intake's give-up records
// whole and replayable under the reason `gone` (record.GiveUpGone). One surface moves: `reason` of
// an open give-up of `GET /legion/v1/state` (`intakeGiveUps.newest.*.reason`) gains `gone`, which
// `LEGION_INTAKE_GIVE_UP_REASONS` names from this entry on. A reader before this entry parses the
// field with a `z.enum` of the five reasons before it and refuses the whole body for a sixth, so a
// caller whose contract (the one it states, else its pod's lowest) is below it is served the state
// without the open give-ups of such a reason in `newest` (withoutUnadmittedGiveUpReasons, this
// entry's value strip). No older reason stands for `gone`, so the record is left out rather than
// rewritten; each consumer's `open` count and `newestSeq` in `consumers` still count it, and the
// operator's and the controller's replay and discard take it by its id or by its consumer and
// sequence as before. `replayed.*.outcome` of the replay's answer is unchanged. No route, no
// request and no other key moves.
const goneReviewGiveUpsContract = 20261214022113

func init() {
	registerEntry(contractEntry{
		id: goneReviewGiveUpsContract, slug: "gone-review-give-ups",
		valueStrips: []valueStrip{{state: withoutUnadmittedGiveUpReasons, dropped: droppedGiveUpReason}},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: "intakeGiveUps.newest.*.reason", values: []EnumeratedValue{
				{Value: string(record.GiveUpGone), Since: goneReviewGiveUpsContract},
			}},
		},
	})
}

const droppedGiveUpReason = "the open give-ups of intakeGiveUps.newest given up for a reason this caller does not admit"

func withoutUnadmittedGiveUpReasons(state State, restore int) (State, bool) {
	arrivals := arrivalsAt("intakeGiveUps.newest.*.reason")
	unadmitted := func(given IntakeGiveUpView) bool { return arrivals.heldBack(string(given.Reason), restore) }
	if !slices.ContainsFunc(state.IntakeGiveUps.Newest, unadmitted) {
		return state, false
	}
	newest := make([]IntakeGiveUpView, 0, len(state.IntakeGiveUps.Newest))
	for _, given := range state.IntakeGiveUps.Newest {
		if !unadmitted(given) {
			newest = append(newest, given)
		}
	}
	state.IntakeGiveUps.Newest = newest
	return state, true
}
