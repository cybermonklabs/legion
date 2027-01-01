package daemon

import "github.com/sjawhar/legion/daemon/internal/intake"

// judgeReadyHandlers is what workflow.go on main appends to the daemon's handlers for the report delivery_ready: nothing.
func judgeReadyHandlers(*workflowRuntime) []intake.Handler {
	return nil
}
