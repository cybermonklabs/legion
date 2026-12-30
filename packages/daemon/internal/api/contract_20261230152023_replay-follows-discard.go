package api

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// 20261230152023 replay-follows-discard: `POST /legion/v1/intake/replay` answers a new outcome,
// `discarded`. The listener stores one wake report on more than one subject, so one wake can have a
// give-up under two of the daemon's consumers. A replay of a consumer's give-ups follows the discard
// of the wake's other give-up: it applies nothing and closes the record as discarded. A replay by a
// record's id still applies the wake. The outcome closes its record, as `applied`, `already applied`
// and `no fact` do. A caller below this entry is served `no fact` in its place, the word it reads for
// a record that closed with nothing applied, since its reader refuses a whole answer that holds an
// outcome it does not know.
const replayFollowsDiscardContract = 20261230152023

func init() {
	registerEntry(contractEntry{
		id: replayFollowsDiscardContract, slug: "replay-follows-discard",
		enumeratedValues: []enumeratedValues{
			{answer: AnswerIntakeReplay, keyPath: "replayed.*.outcome", values: valuesFrom(replayFollowsDiscardContract, intake.ReplayDiscarded)},
		},
	})
}

func withoutDiscardedOutcome(replay IntakeReplayResponse) IntakeReplayResponse {
	replay.Replayed = slices.Clone(replay.Replayed)
	for i := range replay.Replayed {
		if replayed := &replay.Replayed[i]; replayed.Outcome == intake.ReplayDiscarded {
			replayed.Outcome = intake.ReplayNoFact
		}
	}
	return replay
}
