package daemon

// ewjWireReads wires the outbox as workflow_supervision_attach.go does at 334b2a50: the start of an architect that
// lifts its stop asks for a read of the issue.
func ewjWireReads(runner *outbox, w *workflowRuntime) {
	runner.readIssueAgain = w.readIssueAgain
}
