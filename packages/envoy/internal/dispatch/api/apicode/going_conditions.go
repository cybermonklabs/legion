package apicode

var (
	// CapabilityCallInvalid is a capability check whose call the going caller would refuse
	// before it sends anything: a value its tool spec's schema refuses, a call naming more or
	// fewer than one of a set of arguments its tool takes one of, or an argument named in both
	// targets and policy; or a check that names no command, or that names actor in targets, since
	// the acting session is policy.actor alone (POST /api/v2/me/capability-checks).
	CapabilityCallInvalid = Condition{"capability call invalid"}
	GoingRequestMissing   = Condition{"going request missing"}
)

var (
	// GoingProjectOutOfReach is the project a going request asks its question of (POST
	// /api/v2/going-requests) when the request's credential names one project and the named project
	// does not exist, or is a private one the credential does not name, and once a project is private
	// each project that does not exist or that the caller does not see: 404 PROJECT_NOT_FOUND, and the
	// run is recorded nowhere.
	GoingProjectOutOfReach = Condition{"project of a going request that the credential does not reach"}
)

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
	// GoingRunModeUnknown is an unrecognized approval mode on a run start or on the person's setting.
	GoingRunModeUnknown = Condition{"going run mode unknown"}
	// GoingRunMissing names a run that is missing or not the caller's.
	GoingRunMissing = Condition{"going run missing"}
	// GoingPlanMissing names an owned run that has not proposed a plan.
	GoingPlanMissing           = Condition{"going plan missing"}
	GoingPlanReviewMalformed   = Condition{"going plan review malformed"}
	GoingPlanReviewChanged     = Condition{"going plan or authority changed"}
	GoingPlanSourceUnseen      = Condition{"going plan approved after its person lost a source of it"}
	GoingPlanFromEarlierServer = Condition{"going plan approved that an earlier server stored"}
	// GoingReversalFromEarlierServer is an Undo of a run that landed a change before an update of
	// Dispatch in a form the update cannot reverse.
	GoingReversalFromEarlierServer = Condition{"going reversal of a change an earlier server landed in a form this one cannot reverse"}
	GoingPlanSignInRequired        = Condition{"going review or reversal without the person's current sign-in"}
	GoingReversalBeforeEnd         = Condition{"going reversal before the run ends"}
	// GoingRunPredecessorNotLatest is a follow-up naming an older run of its conversation.
	GoingRunPredecessorNotLatest = Condition{"going run predecessor not latest"}
	// GoingRunPredecessorNotEnded is a follow-up whose predecessor has not ended.
	GoingRunPredecessorNotEnded = Condition{"going run predecessor not ended"}
	// GoingRunQueueAtLimit is a start after the person filled their queue.
	GoingRunQueueAtLimit = Condition{"going run queue at limit"}
)
