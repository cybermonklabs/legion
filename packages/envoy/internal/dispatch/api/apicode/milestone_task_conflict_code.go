package apicode

import "net/http"

var (
	MilestoneTaskConflict    = v2Only("MILESTONE_TASK_CONFLICT", http.StatusConflict, "A named task is already in another milestone of the issue.")
	MilestoneTaskAlreadyHeld = Condition{"milestone task already assigned"}
)
