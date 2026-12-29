package api

// 20261222014610 claim-task: INFRA-3570 -- the claim route `POST /legion/v1/claims/task`
// (`api.ClaimTaskRequest`, the claim token, session and secret `claims/owed` carries) answers
// `{"task": string, "deliveryId"?: string}` (`api.ClaimTaskResponse`): the task the claim's agent
// should start now, read from the daemon's record, empty where there is nothing to start, and the
// id of the claim's pending task delivery where the task is that delivery (claimTask, whose doc
// holds the rule). The Legion plugin asks it when its agent is between turns with no task, so the
// plugin, not the daemon, hands the agent a missed task again, within the same attempt. A plugin
// below this entry calls no such route, and nothing else of the claim wire changes;
// `packages/contracts/src/legion-api.ts` mirrors the two bodies as `LegionClaimTaskRequest` and
// `LegionClaimTaskResponse`, and `packages/contracts/fixtures/daemon-api/claim-task.json` is the
// answer's golden. The answer is the row `AnswerClaimTask` this entry adds, which arrives with its
// route at this entry and is the identity at every contract that records it, and the request is a
// row this entry's test file adds to the request gate's table (pluginRequests). The entry also
// adds an optional `carried` to `POST /legion/v1/claims/turn-outcome` (claim.TurnOutcomeRequest):
// the delivery id of an answered task the reported turn carried, whose refused report alone takes
// that task back (supervise's askTakeBack). The daemon reads every body strictly, so a report from
// this contract that carries `carried` is refused by a daemon before it; the boot gate refuses the
// mixed pair.
const claimTaskContract = 20261222014610

// AnswerClaimTask is the answer of `POST /legion/v1/claims/task` (ClaimTaskResponse).
const AnswerClaimTask AnswerID = "claim-task"

func init() {
	registerEntry(contractEntry{
		id: claimTaskContract, slug: "claim-task",
		answers: []Answer{
			{ID: AnswerClaimTask, Routes: []string{"POST /legion/v1/claims/task"}, Since: claimTaskContract},
		},
		identityAnswers: []AnswerID{AnswerClaimTask},
	})
}
