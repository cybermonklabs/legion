package api

// 20261225060054 take-task: POST /legion/v1/tasks/take lets the current architect
// take one original task for its own team. The answer identifies the source
// issue, canonical task key and Dispatch attempt. Existing answers keep their shape.
const takeTaskContract = 20261225060054

func init() {
	registerEntry(contractEntry{
		id: takeTaskContract, slug: "take-task",
		answers:         []Answer{{ID: AnswerTaskTake, Routes: []string{"POST " + taskTakePath}, Since: takeTaskContract}},
		identityAnswers: []AnswerID{AnswerTaskTake},
	})
}
