package api

import "github.com/sjawhar/legion/daemon/internal/record"

// 20261221082901 work-start: the issue's architect reports its design complete through
// POST /legion/v1/handoff/complete with designComplete, a summary and a report.
// A first worker waits for that issue's report. Implementation also waits for any
// required approval of the design its task cites. A retry cannot replace the report
// or start the worker twice.
// `admission.held` names a missing design report as `design_report`; readers below this
// entry receive `design_gate` instead.
const workStartContract = 20261221082901

func init() {
	registerEntry(contractEntry{
		id: workStartContract, slug: "work-start",
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: "admission.held.*.reason", values: []EnumeratedValue{
				{Value: string(record.HeldDesignReport), Since: workStartContract},
			}},
		},
	})
}
