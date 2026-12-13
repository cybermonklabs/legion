package api

// 20261213201505 wake-context: `POST /legion/v1/claims/context` reads and acknowledges an
// idle-release explanation as non-turn context. The request is `api.ContextRequest`
// (`claimToken`, `sessionId`, `secret`, and optional `saved` positive decimal IDs). The answer is
// `api.ContextResponse`, `{contexts: [{id, content, wakeKind, eventId?}]}`, with the authenticated
// claim's unsaved rows in numeric ID order. An ID is the stable outbox ID of the start that
// composed the explanation. Acknowledgement happens only after the host durably journals that
// content, removes only the authenticated claim's matching context rows, and changes no task,
// serving entry, loss notice or outbox work. A duplicate ID is a no-op, and a malformed ID or a
// failed claim, session or secret check changes and discloses nothing. A plugin below this entry
// calls no such route, while a daemon below it answers the route-not-served 404. The context
// stays durable until a supported host saves it, without an active explanatory fallback.
const wakeContextContract = 20261213201505

func init() {
	registerEntry(contractEntry{
		id: wakeContextContract, slug: "wake-context",
		answers: []Answer{
			{ID: AnswerWakeContext, Routes: []string{"POST /legion/v1/claims/context"}, Since: wakeContextContract},
		},
		identityAnswers: []AnswerID{AnswerWakeContext},
	})
}

// AnswerWakeContext is the answer of a claim's durable wake-context read.
const AnswerWakeContext AnswerID = "wake-context"
