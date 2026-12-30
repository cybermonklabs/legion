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
	GoingAskerNamesNobody = both("GOING_ASKER_NAMES_NOBODY", http.StatusForbidden, "The credential names nobody, such as the deployment's shared token, so the run it asked for would be nobody's to read. Ask under a credential that names a session, a person or a workload.")
	GoingInput            = both("GOING_INPUT", http.StatusBadRequest, "The question or run is invalid: for example its words are blank, context.issue is not an issue key, context.path or context.block is too long, or a run's kind, level or line is not one the route takes.")
	// GoingRequestNotFound is the one answer an answer run's stream gives for every run a caller
	// may not read: a run the record does not hold, an id that is not a uuid, and a run that is
	// somebody else's. One answer for all three is what keeps an id from telling a caller
	// anything it did not already know - whether that run exists, and whether it is anyone's.
	GoingRequestNotFound = both("GOING_REQUEST_NOT_FOUND", http.StatusNotFound, "No answer run of that id is the caller's to read: the run does not exist, the id is not a UUID, or the run is somebody else's. One answer for all three keeps an id from telling a caller anything.")
)

var (
	RunNeedsPersonCredential = v2Only("RUN_NEEDS_PERSON_CREDENTIAL", http.StatusForbidden, "A run starts only under the caller's own sign-in or personal agent token.")
	RunModeUnknown           = v2Only("RUN_MODE_UNKNOWN", http.StatusBadRequest, "A run's mode is neither ask nor auto_review.")
	GoingRunNotEnded         = v2Only("GOING_RUN_NOT_ENDED", http.StatusConflict, "The run has not ended. Wait for it to end, or stop it, before following up or reversing it.")
	GoingRunNotFound         = v2Only("GOING_RUN_NOT_FOUND", http.StatusNotFound, "The run was not found, or is not the caller's.")
	GoingPlanNotFound        = v2Only("GOING_PLAN_NOT_FOUND", http.StatusNotFound, "The run has proposed no plan the caller may read, or none that matches the plan the request names.")
	GoingPlanChanged         = v2Only("GOING_PLAN_CHANGED", http.StatusConflict, "The plan review or reversal no longer stands: for example the plan or the run's state changed, the run's original credential or sign-in no longer permits the review, a reversal's target changed, or the write route refused a reversal. Read the current plan; a refused reversal fails again until what refused it changes.")
	GoingPlanReviewInput     = v2Only("GOING_PLAN_REVIEW_INPUT", http.StatusBadRequest, "The plan review is malformed, its selected rows, edits or targets fail their checks, or a reversal request carries a body.")
	GoingPlanSourceLost      = v2Only("GOING_PLAN_SOURCE_LOST", http.StatusForbidden, "The plan was made from something the caller can no longer see; reject it, or ask again.")
	GoingRunNotLatest        = v2Only("GOING_RUN_NOT_LATEST", http.StatusConflict, "The run the follow-up continues is not the conversation's newest run; continue from the newest.")
	GoingRunQueueFull        = v2Only("GOING_RUN_QUEUE_FULL", http.StatusTooManyRequests, "Too many runs are queued. Wait for one to start, or stop one.")
	GoingRunReadersFull      = v2Only("GOING_RUN_READERS_FULL", http.StatusTooManyRequests, "The run already has as many open streams as the server takes, or the caller already has as many streams open across their runs; close one first.")
	// GoingChangesOff refuses the approval of a plan where nothing in the process carries out a
	// command-bar run: no change planner, since the decision model or the command-bar model is
	// not set, and no worker on the agent socket. The run would stay queued for ever, so the plan
	// waits instead, and its person may still reject it.
	GoingChangesOff = v2Only("GOING_CHANGES_OFF", http.StatusServiceUnavailable, "Nothing on this server carries out the changes of a command-bar run now. The plan keeps waiting: approve it again later, or reject it.")
)
