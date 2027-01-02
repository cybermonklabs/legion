package api

// 20261231172129 task-import-pending: `POST /legion/v1/plans/register` answers
// `503 TASK_IMPORT_PENDING` in the existing failure shape, and sends no plan write to Dispatch, while
// the task workflow import of the plan's issue is pending, or, for an issue the daemon has not
// recorded, while the import of the architect's tree is pending. This holds for a task-form plan and
// for a later version of an ordered-step plan document that Dispatch would take as a text edit of the
// owner plan it holds. The refusal names that issue and says to call again. A plan write then left no
// row in the store, so the guard of a rollback past 20261228153458_task_workflow_imports let the
// rollback run while Dispatch held the plan (INFRA-9179). Once the import is done, the route writes
// the plan as before. A failed read of the import answers `500 RECORD_UNAVAILABLE`. No route, key or
// answer shape moves.
const taskImportPendingContract = 20261231172129

func init() {
	registerEntry(contractEntry{id: taskImportPendingContract, slug: "task-import-pending"})
}
