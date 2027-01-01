package daemon

// ewjWireReads wires the outbox as workflow_supervision_attach.go does at 91afcd54: there is nothing to wire.
func ewjWireReads(*outbox, *workflowRuntime) {}
