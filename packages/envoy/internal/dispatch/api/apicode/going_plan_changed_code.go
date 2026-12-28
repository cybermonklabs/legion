package apicode

import "net/http"

// GoingPlanChanged refuses a plan review or reversal when the plan or run state has changed,
// the required credential or sign-in no longer permits it, or a reversal target is unavailable,
// changes during the write or is refused by its write route.
var GoingPlanChanged = v2Only("GOING_PLAN_CHANGED", http.StatusConflict)
