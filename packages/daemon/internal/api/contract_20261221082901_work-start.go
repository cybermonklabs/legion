package api

import "github.com/sjawhar/legion/daemon/internal/record"

// 20261221082901 work-start: the issue's architect reports its design complete through
// POST /legion/v1/handoff/complete with designComplete, a summary and a report.
// A first worker waits for that issue's report. Implementation also waits for any
// required approval of the design its task cites. A retry cannot replace the report
// or start the worker twice.
// `admission.held` names a missing design report as `design_report`; readers below this
// entry receive `design_gate` instead.
//
// The entry raises the floor to itself (DaemonAPIFloor). Older pod images ship a plugin that
// cannot report designComplete; the daemon replaces those pods so their architects can report.
//
// The route refuses `DESIGN_COMPLETE_FALSE` or `DESIGN_COMPLETION_FIELDS` (400) for a false
// marker or worker fields, and `DESIGN_OWNER_REQUIRED` (403) for another claim. It refuses
// `DESIGN_COMPLETION_STALE`, `DESIGN_COMPLETION_NOT_ADMITTED` or `DESIGN_COMPLETION_LINGERING`
// (409) for an earlier run, an issue past its first start or outside the workflow, or a
// lingering tree. A report sent while the issue waits on a person is recorded and starts nothing
// until the start condition holds. `HANDOFF_RETRY_CHANGED` (409) also applies to a design
// completion retried with a changed report.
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
