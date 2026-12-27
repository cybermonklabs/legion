package api

// 20261227175403 current-task: `POST /legion/v1/claims/task` takes two more forms
// (`api.ClaimTaskRequest`). `read: true` answers what the claim's agent should be doing
// (`api.ClaimTaskReadResponse`), for every claim and every kind of delivery, in a running turn too,
// and changes nothing. `started`, a delivery id, records that the agent has that task: a repeat
// changes nothing, and an id that is not the claim's current task is refused `409 TASK_NOT_CURRENT`.
// A body names at most one of `forget`, `carried`, `read` and `started`. `POST
// /legion/v1/handoff/complete` takes `deliveryId`, the task that the completion ends. The daemon
// reads every body strictly, so a plugin sends none of the three to a daemon before this entry. Why:
// dispatch://INFRA-8609. The message that wakes an agent names its task and carries no text, so the
// plugin takes the text from the daemon.
const currentTaskContract = 20261227175403

// AnswerClaimTaskRead is the answer of the read form of `POST /legion/v1/claims/task`.
const AnswerClaimTaskRead AnswerID = "claim-task-read"

func init() {
	registerEntry(contractEntry{
		id: currentTaskContract, slug: "current-task",
		answers: []Answer{
			{ID: AnswerClaimTaskRead, Routes: []string{"POST /legion/v1/claims/task"}, Since: currentTaskContract},
		},
		identityAnswers: []AnswerID{AnswerClaimTaskRead},
	})
}
