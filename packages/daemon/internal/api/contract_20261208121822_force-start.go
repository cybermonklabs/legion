package api

// 20261208121822 force-start: POST /legion/v1/issues/{key}/force-start accepts
// only {request_id}, an existing authorized Dispatch request. The daemon reads
// replay before Dispatch or deadline checks, then applies the same target-only
// operation as durable intake. It answers the immutable started/refused result.
// An asserted owner, session, scope, force flag or local grant is not authority.
// Transport failures answer a Failure without inventing an outcome. The Legion
// command invokes dispatch force-start --issue KEY, preserving output and status.
const forceStartContract = 20261208121822

func init() {
	registerEntry(contractEntry{
		id: forceStartContract, slug: "force-start",
		answers:         []Answer{{ID: AnswerForceStart, Routes: []string{"POST /legion/v1/issues/{key}/force-start"}, Since: forceStartContract}},
		identityAnswers: []AnswerID{AnswerForceStart},
		enumeratedFields: []EnumeratedField{{Answer: AnswerForceStart, KeyPath: "state", Values: []EnumeratedValue{
			{Value: "started", Since: forceStartContract},
			{Value: "refused", Since: forceStartContract},
		}}},
	})
}

const AnswerForceStart AnswerID = "force-start"
