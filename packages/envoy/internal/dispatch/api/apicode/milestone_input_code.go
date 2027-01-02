package apicode

import "net/http"

var (
	MilestoneInput        = v2Only("MILESTONE_INPUT", http.StatusBadRequest, "The milestone input is invalid, for example its ID, name, or plan task keys.")
	MilestoneInputInvalid = shared("milestone input invalid", MilestoneInput)
)
