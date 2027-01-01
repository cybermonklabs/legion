package daemon

import "github.com/sjawhar/legion/daemon/internal/intake"

// judgeReadyHandlers is what workflow.go appends to the daemon's handlers for the report delivery_ready.
func judgeReadyHandlers(w *workflowRuntime) []intake.Handler {
	return []intake.Handler{deliveryReady{w}}
}
