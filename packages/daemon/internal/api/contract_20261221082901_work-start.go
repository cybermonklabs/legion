package api

// 20261221082901 work-start: the issue's architect reports its design complete through
// POST /legion/v1/handoff/complete with designComplete, a summary and a report.
// The first accepted report starts the work. A retry cannot replace the report or start again.
const workStartContract = 20261221082901

func init() {
	registerEntry(contractEntry{id: workStartContract, slug: "work-start"})
}
