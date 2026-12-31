package api

import "github.com/sjawhar/legion/daemon/internal/intake"

// 20261231011834 replay-reconciled: under native custody the replay of a project issue's given-up
// Dispatch event applies none of the event, since the daemon recovers a missed notification from
// current facts, without replay (spec INFRA-3570 R53). It closes the give-up as reconciled
// (record.IntakeReconciled) and wakes the issue's reconcile, whose read of Dispatch's row takes the
// issue's current facts (intake's GiveUps.reconcile). `POST /legion/v1/intake/replay` gains the
// outcome `reconciled` (intake.ReplayReconciled) in `replayed.*.outcome`. A reader before this entry
// parses the outcome with a `z.enum` of the four words before (LEGION_INTAKE_REPLAY_OUTCOMES of
// `packages/contracts/src/legion-api.ts`) and refuses the whole body for a fifth, so a caller that
// states a contract below this entry is served the answer without its reconciled records
// (withoutReconciledReplays). No word of the four stands for one: none of them says that the replay
// applied nothing and the reconcile reads the issue. A reconciled give-up is closed, so it is not
// left to replay again, and `remaining` counts only the give-ups the selection left open.
const replayReconciledContract = 20261231011834

var replayReconciledOutcome = []EnumeratedValue{{Value: string(intake.ReplayReconciled), Since: replayReconciledContract}}

func init() {
	registerEntry(contractEntry{
		id: replayReconciledContract, slug: "replay-reconciled",
		enumeratedValues: []enumeratedValues{
			{answer: AnswerIntakeReplay, keyPath: "replayed.*.outcome", values: replayReconciledOutcome},
		},
	})
}

// withoutReconciledReplays is the replay answer without its reconciled records, for a caller below
// replayReconciledContract.
func withoutReconciledReplays(replay IntakeReplayResponse) IntakeReplayResponse {
	kept := make([]ReplayedGiveUpView, 0, len(replay.Replayed))
	for _, replayed := range replay.Replayed {
		if replayed.Outcome != intake.ReplayReconciled {
			kept = append(kept, replayed)
		}
	}
	replay.Replayed = kept
	return replay
}
