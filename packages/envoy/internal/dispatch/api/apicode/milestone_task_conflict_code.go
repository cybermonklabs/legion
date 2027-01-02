package apicode

import "net/http"

var (
	MilestoneTaskConflict     = v2Only("MILESTONE_TASK_CONFLICT", http.StatusConflict, "A named task is already in another milestone of the issue.")
	MilestoneTaskAlreadyHeld  = shared("milestone task already assigned", MilestoneTaskConflict)
	MilestoneIssueConflict    = v2Only("MILESTONE_ISSUE_CONFLICT", http.StatusConflict, "A named issue is already in another milestone of the issue.")
	MilestoneIssueAlreadyHeld = shared("milestone issue already assigned", MilestoneIssueConflict)
)
