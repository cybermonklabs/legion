package apicode

import (
	"net/http"
)

var (
	// GoingAskerNamesNobody refuses the POST of a question by a credential that names nobody:
	// the deployment's shared token, which resolves as {}. The stream serves a run to the
	// credential that asked it and to no other, and comparing identities cannot tell two holders
	// of one shared token apart, so such a run would be readable by nobody - the model called,
	// the deployment's paced quota spent, and every reader of it answered 404. It is refused
	// where that is cheap and plain, before anything is recorded.
	GoingAskerNamesNobody = both("GOING_ASKER_NAMES_NOBODY", http.StatusForbidden)
	GoingInput            = both("GOING_INPUT", http.StatusBadRequest)
	// GoingRequestNotFound is the one answer an answer run's stream gives for every run a caller
	// may not read: a run the record does not hold, an id that is not a uuid, and a run that is
	// somebody else's. One answer for all three is what keeps an id from telling a caller
	// anything it did not already know - whether that run exists, and whether it is anyone's.
	GoingRequestNotFound = both("GOING_REQUEST_NOT_FOUND", http.StatusNotFound)
)

var (
	RunNeedsPersonCredential = v2Only("RUN_NEEDS_PERSON_CREDENTIAL", http.StatusForbidden)
	RunModeUnknown           = v2Only("RUN_MODE_UNKNOWN", http.StatusBadRequest)
	GoingRunNotEnded         = v2Only("GOING_RUN_NOT_ENDED", http.StatusConflict)
	GoingRunNotFound         = v2Only("GOING_RUN_NOT_FOUND", http.StatusNotFound)
	GoingPlanNotFound        = v2Only("GOING_PLAN_NOT_FOUND", http.StatusNotFound)
	GoingPlanChanged         = v2Only("GOING_PLAN_CHANGED", http.StatusConflict)
	GoingPlanReviewInput     = v2Only("GOING_PLAN_REVIEW_INPUT", http.StatusBadRequest)
	GoingPlanSourceLost      = v2Only("GOING_PLAN_SOURCE_LOST", http.StatusForbidden)
	GoingRunNotLatest        = v2Only("GOING_RUN_NOT_LATEST", http.StatusConflict)
	GoingRunQueueFull        = v2Only("GOING_RUN_QUEUE_FULL", http.StatusTooManyRequests)
	GoingRunReadersFull      = v2Only("GOING_RUN_READERS_FULL", http.StatusTooManyRequests)
	// GoingChangesOff refuses the approval of a plan where nothing in the process carries out a
	// command-bar run: no change planner, since the decision model or the command-bar model is
	// not set, and no worker on the agent socket. The run would stay queued for ever, so the plan
	// waits instead, and its person may still reject it.
	GoingChangesOff = v2Only("GOING_CHANGES_OFF", http.StatusServiceUnavailable)
)
