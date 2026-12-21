package workflow

// ChildFirstStartPending uses the persisted phase so a replay cannot reopen a start once the
// first step has consumed Admitted. The caller still applies its ordinary scheduling holds.
func ChildFirstStartPending(phase Phase, dispatchStatus string) bool {
	return phase == Admitted && dispatchStatus == "todo"
}
