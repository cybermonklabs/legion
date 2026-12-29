package api

// 20261226052816 task-work-disposition: Native plan registration sends task transfers and archive references to Dispatch so a plan edit can preserve earlier work.
const taskWorkDispositionContract = 20261226052816

func init() {
	registerEntry(contractEntry{id: taskWorkDispositionContract, slug: "task-work-disposition"})
}
