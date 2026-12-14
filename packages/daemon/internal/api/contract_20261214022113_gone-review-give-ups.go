package api

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// 20261214022113 gone-review-give-ups: the intake gives up a review it kept for a pull request the
// daemon did not record yet when GitHub answers the read of its body or of its author's permission
// 404 or 410 at the pull request's recording (dispatch://INFRA-9065, task U1): the review is gone,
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

// droppedGiveUpReason is what this entry's row of valueStrips names as dropped. It is named rather
// than written in the row because the test that reads the mixed pod's body names the row by it
// (shaped_answers_test.go). It names what the row takes by the table's rule rather than by today's
// word, so the line stays true of a reason the table declares later.
const droppedGiveUpReason = "the open give-ups of intakeGiveUps.newest given up for a reason this caller does not admit"

// withoutUnadmittedGiveUpReasons is the state whose `intakeGiveUps.newest` lists no open give-up
// whose reason restore's reader does not admit. It follows the declared table (answers.go's
// intakeGiveUpReasons, with the values entries add to its row) and takes any reason the table holds
// back from restore (fieldArrivals.heldBack says which and why): today the `gone` of
// goneReviewGiveUpsContract, whose value strip this is, and tomorrow any reason the table gives a
// later arrival. The record is dropped rather than rewritten, as withoutUnadmittedStrandedStates
// drops a claim: no older reason is true of it. `consumers` stays as it stands, since its counts
// are of every open give-up whatever its reason, and every reader that knows the key takes them.
//
// A state that lists no such record is returned as it is, with no copy made. Otherwise the list is
// copied, so the state the source answered is left as it was, and it stays non-nil when every
// record goes: `newest` is never null on the wire (IntakeGiveUpsView.MarshalJSON). It reports
// whether it took a record, which is what the log line of this strip is written from (tookOff).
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
