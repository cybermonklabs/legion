package api

// 20261130090804 stall-stopped: a root architect reports that its stall watch stopped short of the
// step that would free a stuck tool call. `POST /legion/v1/stall/stopped` takes
// `api.StallStoppedRequest` (`grantId`; `toolCallId` and `tool`, the call; `stop`, one of
// `evidence-unwritten`, `exit-count-unreadable`, `exit-count-unwritable` and `exit-cap`; and
// `exits`, for `exit-cap` alone) and answers the empty object every fact route answers
// (AnswerEmptyObject). It queues one controller notice of kind `stall-stopped` on the architect's
// own issue (record.StallStoppedNotice), an alert, whose text the daemon writes from those fields;
// the outbox delivers it to the daemon's alert topic where the route has one. Without a topic,
// the alert is logged as undelivered and reaches no controller. The same stop of the same call
// reported again queues nothing and is answered the same. It takes an architect's
// grant alone (`403 ARCHITECT_REQUIRED`) whose claim is an architect of its own issue's tree now
// (`403 ISSUE_OUTSIDE_TREE`, `404 ISSUE_NOT_FOUND`), a known stop (`400 INVALID_STALL_STOP`), and
// a call id and tool name, each 1 to 128 characters from `[A-Za-z0-9_.:-]`; a call id may also
// contain `|` (`400 INVALID_STALL_CALL`). Why:
// the root architect's notice that its ladder stopped short reached the controller as an agent's
// Envoy message, which the controller's inbound filter drops, so it reached nobody. A plugin below
// this entry calls no such route, and a daemon below it answers the route with the catch-all
// `404`. No other route, request, key or value moves.
const stallStoppedContract = 20261130090804

func init() {
	registerEntry(contractEntry{
		id: stallStoppedContract, slug: "stall-stopped",
		answerRoutes: []answerRoutes{{answer: AnswerEmptyObject, routes: []string{"POST /legion/v1/stall/stopped"}}},
	})
}
