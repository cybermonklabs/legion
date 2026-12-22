package api

// 20261222003251 task-stop-result: stop_task returns a message when no task exists on an issue
// that the tree took in but has not given a plan. Callers before this entry get the empty object.
const taskStopResultContract = 20261222003251

const taskStopAnswerRoute = "POST /legion/v1/tasks/stop"

func init() {
	registerEntry(contractEntry{
		id: taskStopResultContract, slug: "task-stop-result",
		answers:      []Answer{{ID: AnswerTaskStop, Routes: []string{taskStopAnswerRoute}, Since: taskStopResultContract}},
		answerRoutes: []answerRoutes{{answer: AnswerEmptyObject, removeRoutes: []string{taskStopAnswerRoute}}},
	})
}
