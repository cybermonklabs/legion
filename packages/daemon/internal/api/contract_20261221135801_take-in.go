package api

import "github.com/sjawhar/legion/daemon/internal/record"

// 20261221135801 take-in: an architect can reserve unclaimed work as a child of its live tree.
// The admission hold distinguishes the Dispatch write still pending from a child that awaits a
// selected plan; older callers read both as unclassified.
// TAKE_IN_PENDING refuses an overlapping adoption before Dispatch settles the take-in.
// AWAITING_PLAN refuses a task stop while the adopted issue still has no selected plan.
const takeInContract = 20261221135801

func init() {
	registerEntry(contractEntry{
		id: takeInContract, slug: "take-in",
		answers:         []Answer{{ID: AnswerTakeIn, Routes: []string{"POST /legion/v1/children/take-in"}, Since: takeInContract}},
		identityAnswers: []AnswerID{AnswerTakeIn},
		enumeratedFields: []EnumeratedField{{Answer: AnswerTakeIn, KeyPath: "state", Values: []EnumeratedValue{
			{Value: string(record.TakeInPending), Since: takeInContract},
			{Value: string(record.TakeInRefused), Since: takeInContract},
			{Value: string(record.TakeInTaken), Since: takeInContract},
		}}},
		enumeratedValues: []enumeratedValues{{answer: AnswerState, keyPath: "admission.held.*.reason", values: []EnumeratedValue{
			{Value: string(record.HeldTakingIn), Since: takeInContract},
			{Value: string(record.HeldAwaitingPlan), Since: takeInContract},
		}}},
	})
}
