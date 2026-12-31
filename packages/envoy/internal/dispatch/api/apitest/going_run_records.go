//go:build testhooks

package apitest

// runUsed is going_runs.budget_used, what the page is served as the run's `used`.
type RunUsed struct {
	Calls     int   `json:"calls"`
	WorkingMS int64 `json:"working_ms"`
	Tokens    int   `json:"tokens"`
	ModelMS   int64 `json:"model_ms"`
	PaceMS    int64 `json:"pace_ms"`
	ToolMS    int64 `json:"tool_ms"`
	QueuedMS  int64 `json:"queued_ms"`
}
