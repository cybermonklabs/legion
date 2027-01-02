package api

// 20270102144755 plan-waits-for-root-import: `POST /legion/v1/plans/register` answers
// `503 TASK_IMPORT_PENDING` while the task workflow import of the architect's tree is pending also
// for an issue that the daemon records, such as a child that ran and was then moved to triage or
// icebox; entry 20261231172129 refused such a plan only for an issue that the daemon had not recorded.
// The guard of a rollback past 20261228153458_task_workflow_imports counts no issue in triage or
// icebox and counts the tree's root only once its import is done, so it let the rollback run while
// Dispatch held such a child's plan (INFRA-9179). No route, key or answer shape moves.
const planWaitsForRootImportContract = 20270102144755

func init() {
	registerEntry(contractEntry{id: planWaitsForRootImportContract, slug: "plan-waits-for-root-import"})
}
