package api

// 20261225050019 resolved-merge-tasks: recorded plans and blocker evidence can carry the resolved merge tasks so another project's daemon uses the same delivery requirements.
const resolvedMergeTasksContract = 20261225050019

func init() {
	registerEntry(contractEntry{id: resolvedMergeTasksContract, slug: "resolved-merge-tasks"})
}
