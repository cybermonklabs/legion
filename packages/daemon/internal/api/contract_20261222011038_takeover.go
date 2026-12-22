package api

import "github.com/sjawhar/legion/daemon/internal/record"

// 20261222011038 takeover: take-in can transfer management without moving the running workflow.
// An existing workflow can keep its parent; an unplanned issue needs one (TAKE_IN_PARENT_REQUIRED).
// A live manager acknowledges the exact terms before transfer; other callers cannot acknowledge
// on its behalf (TAKEOVER_NOT_MANAGER). The first eligible architect to send a matching take-in
// reserves the operation. The take-in answer's kind distinguishes adoption from takeover.
// The acknowledgement warns an architect whose own claim ends when the handover settles.
const takeoverContract = 20261222011038

func init() {
	registerEntry(contractEntry{
		id:   takeoverContract,
		slug: "takeover",
		answers: []Answer{{
			ID: AnswerAcknowledgeTakeover, Routes: []string{"POST /legion/v1/children/acknowledge-takeover"}, Since: takeoverContract,
		}},
		identityAnswers: []AnswerID{AnswerAcknowledgeTakeover},
		enumeratedFields: []EnumeratedField{
			{Answer: AnswerAcknowledgeTakeover, KeyPath: "state", Values: []EnumeratedValue{
				{Value: acknowledgementRecorded, Since: takeoverContract},
				{Value: string(record.TakeInPending), Since: takeoverContract},
				{Value: string(record.TakeInRefused), Since: takeoverContract},
				{Value: string(record.TakeInTaken), Since: takeoverContract},
			}},
			{Answer: AnswerTakeIn, KeyPath: "kind", Values: []EnumeratedValue{
				{Value: string(record.TakeInKindTakeIn), Since: takeoverContract},
				{Value: string(record.TakeInKindTakeover), Since: takeoverContract},
			}},
		},
	})
}
