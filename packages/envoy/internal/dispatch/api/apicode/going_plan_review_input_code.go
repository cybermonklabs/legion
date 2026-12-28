package apicode

import "net/http"

// GoingPlanReviewInput refuses a malformed plan review, a review whose selected rows, edits or
// targets fail validation or authorization, or a reversal request that carries a body.
var GoingPlanReviewInput = v2Only("GOING_PLAN_REVIEW_INPUT", http.StatusBadRequest)
