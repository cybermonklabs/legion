package api

// 20261224174911 separate-task-merges: register_plan takes independent merging tasks. Each task's merge wait belongs to that task; an issue with multiple merging tasks has no issue-level merge wait.
const separateTaskMergesContract = 20261224174911

func init() {
	registerEntry(contractEntry{id: separateTaskMergesContract, slug: "separate-task-merges"})
}
