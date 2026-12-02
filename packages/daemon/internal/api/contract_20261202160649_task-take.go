package api

import "github.com/sjawhar/legion/daemon/internal/supervise"

// 20261202160649 task-take: a worker can read its claim's task value with POST
// /legion/v1/claims/task, report the revision it saw with /claims/task-seen (204), and ask
// for the task's text with /claims/take. All three accept the registration secret and
// session, or the launch's boot token, with the generation. Take and seen also carry the
// task number, bucket epoch and revision. Take answers accepted with text, refused with a
// named hold, or dropped. Route refusals carry {code, error} so a worker can distinguish a
// daemon refusal from a proxy outage. A stale take is refused with the stale-plugin hold,
// not the stale-plugin 409; reads and seen reports do not start work.
//
// A role registration that holds a take row can answer with its task value and finished
// number. Older callers see neither key. A turn outcome can report task, providerError
// and held; reports for a numbered pending task can finish it even if the plugin is stale.
// Push claims keep their registration and turn-outcome paths. A shim's optional
// hello2.backlogWhole says that it dropped no frame; absent means it may have dropped one.
//
// State lists unseenTaskValues, the task numbers whose values nobody reported seeing for
// a whole first wait. Callers below this entry see no such key. The two untyped settings
// worker_take_timeout_seconds and worker_turn_start_timeout_seconds give the wait bounds.
// State and issue-record failure causes add never_reconnected, served to older readers as
// never_registered by the existing failure-cause strip. An operator's or controller's stop
// that waits for a take's turn report answers 202 with the claim as it stands.
const taskTakeContract = 20261202160649

const (
	AnswerTask AnswerID = "task"
	AnswerTake AnswerID = "take"
)

var neverReconnected = []EnumeratedValue{{Value: string(supervise.CauseNeverReconnected), Since: taskTakeContract}}

func init() {
	registerEntry(contractEntry{
		id: taskTakeContract, slug: "task-take",
		bands: []stateNarrowing{
			{contract: taskTakeContract, state: withoutUnseenTaskValues, dropped: "unseenTaskValues"},
		},
		answers: []Answer{
			{ID: AnswerTask, Routes: []string{"POST /legion/v1/claims/task"}, Since: taskTakeContract},
			{ID: AnswerTake, Routes: []string{"POST /legion/v1/claims/take"}, Since: taskTakeContract},
		},
		answerRoutes: []answerRoutes{
			{answer: AnswerNoContent, routes: []string{"POST /legion/v1/claims/task-seen"}},
		},
		identityAnswers: []AnswerID{AnswerTask, AnswerTake},
		enumeratedFields: []EnumeratedField{
			{Answer: AnswerState, KeyPath: "unseenTaskValues.*.role", Values: valuesFrom(taskTakeContract, floorRoles...)},
		},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: "issues.*.architect.failure.cause", values: neverReconnected},
			{answer: AnswerState, keyPath: "issues.*.workers.*.claim.failure.cause", values: neverReconnected},
			{answer: AnswerState, keyPath: "issues.*.architect.pendingCause", values: neverReconnected},
			{answer: AnswerState, keyPath: "issues.*.workers.*.claim.pendingCause", values: neverReconnected},
		},
	})
}
