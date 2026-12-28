package workflow

// UseOldFlowForRollback keeps the old flow's branches for the task workflow import's rollback
// (daemon/task_workflow_import_rollback.go). That projection applies its task receipts as the old
// daemon would have applied them, so its engine does not run the task workflow. Every other engine
// runs the task workflow.
func (e *Engine) UseOldFlowForRollback() {
	e.taskSynchronize = false
}
