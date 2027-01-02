package apicode

var GoingRequestMissing = shared("going request missing", GoingRequestNotFound)

var (
	// CredentialNamesNobody is a going request from a credential that names nobody, whose run
	// no reader would be served.
	CredentialNamesNobody = Condition{"going credential names nobody"}
	// GoingWordsBlank is a going request whose words are blank.
	GoingWordsBlank = Condition{"going words blank"}
	// GoingStreamsFull is an event stream beyond the per-process limit for a run or its author.
	GoingStreamsFull = Condition{"going streams full"}
	// RunCredentialNotPersonal is a run start under a credential that cannot act for the person.
	RunCredentialNotPersonal = Condition{"run credential is not personal"}
	// GoingRunModeUnknown is an unrecognized mode on a run start.
	GoingRunModeUnknown = Condition{"going run mode unknown"}
	// GoingRunMissing names a run that is missing or not the caller's.
	GoingRunMissing = shared("going run missing", GoingRunNotFound)
	// GoingPlanMissing names an owned run that has not proposed a plan.
	GoingPlanMissing         = shared("going plan missing", GoingPlanNotFound)
	GoingPlanReviewMalformed = Condition{"going plan review malformed"}
	GoingPlanReviewChanged   = Condition{"going plan or authority changed"}
	GoingPlanSignInRequired  = Condition{"going review or reversal without the person's current sign-in"}
	GoingReversalBeforeEnd   = Condition{"going reversal before the run ends"}
	// GoingReversalMetAnotherWrite is a reversal that Postgres ended for another write after it had
	// reversed some of the run's rows, or whose write of one row met others at each of its attempts.
	GoingReversalMetAnotherWrite = Condition{"going reversal that met another write in the database"}
	// GoingRunPredecessorNotLatest is a follow-up naming an older run of its conversation.
	GoingRunPredecessorNotLatest = Condition{"going run predecessor not latest"}
	// GoingRunPredecessorNotEnded is a follow-up whose predecessor has not ended.
	GoingRunPredecessorNotEnded = Condition{"going run predecessor not ended"}
	// GoingRunStopByProjectCredential is a stop of a run by a credential that is tied to a project.
	GoingRunStopByProjectCredential = Condition{"going run stop by a project credential"}
	// GoingRunQueueAtLimit is a start after the person filled their queue.
	GoingRunQueueAtLimit = Condition{"going run queue at limit"}
)
