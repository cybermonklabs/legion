package apicode

import "net/http"

var (
	MilestoneNotFound = v2Only("MILESTONE_NOT_FOUND", http.StatusNotFound, "The issue has no current milestone with that ID.")
	MilestoneMissing  = shared("milestone absent", MilestoneNotFound)
)
