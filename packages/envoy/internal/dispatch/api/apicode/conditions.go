package apicode

// Condition names one condition a request can be refused for. A v2 route but a row of the
// INFRA-979 tree, which keeps its /api/v1 answers, and a test hook,
// declares a refusal it answers as a Refusal, a (condition, code) pair, so one condition gets
// one code on every route that declares it (dispatch://INFRA-4071/spec R7). Like a Code it is a
// struct with an unexported field, so a string does
// not convert to one.
type Condition struct {
	name string
}

// String is the condition's name, for a test's or a log's message.
func (c Condition) String() string { return c.name }

// Refusal is one refusal a v2 route declares: when Condition holds, the route answers Code.
type Refusal struct {
	Condition Condition
	Code      Code
}

var (
	CloseInputInvalid         = Condition{"verified close body names no request_id UUID or expected_revision"}
	CloseCallerNotPermitted   = Condition{"close request by a caller without the issue's close right for the requested disposition"}
	CloseRevisionMoved        = Condition{"verified close of an issue whose revision moved since its caller read it"}
	CloseChildNotDone         = Condition{"verified close of an issue with a child that is not done"}
	ClosePullRequestStillOpen = Condition{"verified close of an issue with an attributed pull request still open"}
	CloseDeliveryAbsent       = Condition{"verified close of an issue with a planned merge not delivered, or with no protected merge and no approved check"}
	CloseCheckStandsFailed    = Condition{"verified close of an issue with a current check whose fail stands"}
	CloseCheckNotPassed       = Condition{"verified close of an issue with a current check that has no standing pass"}
	CloseDefectRecorded       = Condition{"verified close of an issue with an open defect"}
	CloseAskNotSettled        = Condition{"verified close of an issue with an ask neither answered nor resolved"}
	CloseRequestChanged       = Condition{"verified close whose request_id names another expected_revision or actor"}
)

// The objects a v2 path names, each missing: the path's {key}, {id}, {block_id}, {number} or
// {attempt} names a row Dispatch stores, and that row does not exist. VersionMissing is also the
// version a Define body names (POST /api/v2/definitions's version) that its document does not
// have, which the version routes answer the same way.
var (
	IssueMissing             = Condition{"issue missing"}
	ProjectMissing           = Condition{"project missing"}
	DocumentMissing          = Condition{"document missing"}
	AskMissing               = Condition{"ask missing"}
	CommentMissing           = Condition{"comment missing"}
	MessageMissing           = Condition{"message missing"}
	HandoffMissing           = Condition{"handoff missing"}
	RunReportInputInvalid    = Condition{"run report input invalid"}
	RunReportCallerWrong     = Condition{"caller is not the issue daemon or the launch's worker as required"}
	RunReportAbsent          = Condition{"run, launch binding, or report receipt missing"}
	RunReportDoesNotStand    = Condition{"launch is stale or the receipt state does not permit this write"}
	RunReportPullUnproved    = Condition{"Dispatch cannot confirm the original repository and pull request IDs yet"}
	TaskNeedsFleetUnshared   = Condition{"task needs another issue's work before its deployment confirms compatible serving processes"}
	WorkflowWaitAbsent       = Condition{"this issue does not hold the wait"}
	WorkflowWaitCallerWrong  = Condition{"caller is not the issue's current proven architect"}
	WorkflowWaitChanged      = Condition{"request does not match the recorded wait or its answer"}
	WorkflowWaitNotOnPerson  = Condition{"declared ask is not with a person and holds no matching person answer"}
	BroadcastMissing         = Condition{"broadcast missing"}
	PriorityMissing          = Condition{"priority missing"}
	ResultMissing            = Condition{"result missing"}
	AgentTokenMissing        = Condition{"agent token missing"}
	NearCopyCheckMissing     = Condition{"near-copy check missing"}
	GoingRequestMissing      = Condition{"going request missing"}
	BlockMissing             = Condition{"block missing"}
	VersionMissing           = Condition{"version missing"}
	DeliveryMissing          = Condition{"delivery missing"}
	CredentialRequestMissing = Condition{"credential request missing"}
	CredentialGrantMissing   = Condition{"credential grant missing"}
	MachineLoginMissing      = Condition{"machine login missing"}
	SigninMissing            = Condition{"sign-in missing"}
	PushSubscriptionMissing  = Condition{"push subscription not held by the caller"}
	// ThreadMissing is the {id} of a thread mark (PATCH and GET /api/v2/me/marks/thread/{id})
	// that names no thread's root: no ask, no root comment and no root message.
	ThreadMissing = Condition{"thread missing"}
	// StepMissing is a step record's {id} (PUT /api/v2/issues/{key}/steps/{id}, its /rating and
	// its /experiment) that no record holds, under a write that does not name the run's identity:
	// the first write of a run makes its record, so only a write that cannot make it meets a
	// missing step.
	StepMissing = Condition{"step missing"}
	// ArchitectureSourceMissing is a repository a route names as one of a project's architecture
	// sources (the {owner}/{repo} of DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo},
	// a member of POST /api/v2/projects/{key}/architecture-syncs's repos) that the project has no
	// source from, before the route acts or while it runs.
	ArchitectureSourceMissing = Condition{"architecture source missing"}
	// SearchRecordMissing is the {id} of a search record (POST
	// /api/v2/search-records/{id}/opened-hits) that names no record: no search made it, or the
	// search's record is not stored yet, which a hit opened before that store ends meets.
	SearchRecordMissing = Condition{"search record missing"}
	// SourceMapMissing is the {file} of GET /api/v2/source-maps/{file} that names no source map
	// a build stored: a name that is no chunk's map (`<chunk>.js.map`), or one no build stored.
	SourceMapMissing = Condition{"source map missing"}
	// UnsubscribeRequestMissing is an {event_id} of PUT
	// /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report that is malformed,
	// unknown, of another session, or not an unsubscribe request.
	UnsubscribeRequestMissing = Condition{"unsubscribe request missing"}
)

var (
	PushOriginMissing      = Condition{"push registration has no Origin"}
	PushDisabled           = Condition{"push is off"}
	PushDestinationRefused = Condition{"endpoint does not name an allowed push service"}
	PushDeviceLabelTooLong = Condition{"push device label exceeds its character limit"}
	PushBodyInput          = Condition{"push registration is missing an endpoint or has missing or invalid device keys"}
)

// The conditions of a path value written in no form the object it names takes.
var (
	// SessionIDMalformed is a {session_id} that is no session id: empty, or holding /, ?, #,
	// whitespace, a control character or <>"'`[]| (text.IsSessionID).
	SessionIDMalformed = Condition{"session id malformed"}
	// SessionIDBlank is a {session_id} of a session's conversations that is blank.
	SessionIDBlank          = Condition{"session id blank"}
	InterruptSessionNotUUID = Condition{"interrupt session id is not a uuid"}
	InterruptTurnInvalid    = Condition{"interrupt turn id missing, empty or over its length limit"}
	InterruptUnanswered     = Condition{"session absent, silent or returned an invalid stop answer"}
	InterruptUnavailable    = Condition{"agent stream relay unavailable or control request failed"}
	// RequestKeyMalformed is the {key} of GET /api/v2/request-keys/{key}/received that is no
	// Idempotency-Key: not 1 to IdempotencyKeyMax letters, digits, '.', '_', ':' or '-'.
	RequestKeyMalformed = Condition{"request key malformed"}
)

// The conditions of a request's headers.
var (
	// IfMatchMissing is a write that takes effect only over the state its caller read, sent with
	// no If-Match naming an ETag of that state: none at all, an empty one, or `*`.
	IfMatchMissing = Condition{"If-Match missing"}
)

// The conditions of an earlier page of an agent's conversation.
var (
	HistorySessionNotUUID = Condition{"agent history session id is not a UUID"}
	HistoryCursorInvalid  = Condition{"agent history cursor missing or invalid"}
	HistoryUnanswered     = Condition{"session did not answer with a valid history page, on a page read or on a probe without the probe header"}
	HistoryUnavailable    = Condition{"agent history relay unavailable"}
)

// The conditions of an issue's tree.
var (
	TreeQueryInvalid        = Condition{"invalid issue tree query or continuation"}
	TreeBranchMissing       = Condition{"no visible issue tree branch of that identity"}
	TreeNodeTooLargeForPage = Condition{"first issue tree node exceeds the page bounds"}
)

// The conditions of a project's pod view.
var (
	PodViewNotConfigured = Condition{"pod view project configured without pod locations"}
	PodSeriesUnreadable  = Condition{"pods' series unreadable in Cloud Monitoring"}
)

// The conditions of what the object a request's path names is, where the route serves another.
var (
	// DocumentOfIssue is an issue's document on a route of a project document's comments, asks,
	// events or subscribers, which an issue's are its own.
	DocumentOfIssue = Condition{"document of an issue"}
	// DocumentOfConversation is a file of an agent's conversation on a route of a project
	// document's comments, asks, events or subscribers, which a conversation has none of.
	DocumentOfConversation = Condition{"file of an agent's conversation"}
	// DeletedNotDocument is the delete or the restore of an artifact that is a file or an image, or
	// a file of an agent's conversation: only a document of an issue or a project is deleted.
	DeletedNotDocument = Condition{"delete of an artifact that is no document"}
	// SpecRenamed is the title correction of an issue's spec, whose name is fixed.
	SpecRenamed = Condition{"title correction of the spec"}
	// RenamedNotDocument is the title correction of an artifact that is a file or an image.
	RenamedNotDocument = Condition{"title correction of an artifact that is no document"}
	// NotTheSpec is an approval request that puts the Verification document beside a document
	// that is not its issue's spec.
	NotTheSpec = Condition{"verification beside a document that is not the spec"}
	// NotThePlan is a plan review of a document that is not its issue's plan, or a plan an upload
	// stored as a file or an image.
	NotThePlan = Condition{"plan review of a document that is not the plan"}
	// CommentInAskThread is a comment of an ask's thread on a route of a comment thread's
	// followers, which an ask's thread has none of: the ask's are its own.
	CommentInAskThread = Condition{"comment in an ask's thread"}
	// ThreadWithoutRoot is a comment whose thread reaches no root comment within the replies a
	// walk up the thread reads (threadreach.MaxDepth), on a route of a comment thread's
	// followers, which name a thread by its root.
	ThreadWithoutRoot = Condition{"comment thread without a root"}
)

// The conditions of the state the object a request's path names stands in.
var (
	// MapWalkTooLarge is an issue map walk that reads more descendants than its bound.
	MapWalkTooLarge = Condition{"issue map walk too large"}
	// OwnerIssueClosed is a write a closed issue refuses, into the issue or a row it owns.
	OwnerIssueClosed = Condition{"issue closed"}
	// IssueChecksUnpassed means another kind of non-passing answer makes a close non-retryable.
	IssueChecksUnpassed = Condition{"the issue has a merged pull request and a check of its Verification document does not pass for a reason other than a failed read"}
	// IssueChecksUnread means every non-passing answer is missing because its read failed.
	IssueChecksUnread = Condition{"the issue has a merged pull request and each check of its Verification document that does not pass is one whose read failed"}
	// IssueCloseChecksChanged means the stored inputs moved on every close attempt.
	IssueCloseChecksChanged = Condition{"the stored inputs to the issue's Verification checks changed during every close attempt"}
	// IssueCloseBasisMoves means the request would change which pull requests decide the checks.
	IssueCloseBasisMoves = Condition{"closing the issue and changing the pull requests that decide its Verification checks in the same write"}
	// PostWithdrawn is a write that would put text on a post its author deleted, or under it.
	PostWithdrawn = Condition{"post deleted"}
	// DocumentDeleted is a request that reads or writes a document an earlier build's delete
	// marked, or that writes under the name or the slug such a document holds.
	DocumentDeleted = Condition{"document deleted"}
	// ArtifactTouched is the removal of an issue document that holds writing, a later version, an
	// unsettled edit or anything that names it, or of the spec, a role document or an artifact that
	// is no document.
	ArtifactTouched = Condition{"document touched"}
	// ProjectDocumentRemoved is a project's document on the removal of an untouched issue document.
	ProjectDocumentRemoved = Condition{"removal of a project document"}
	// RestoreWithheld is a restore of a document, which this Dispatch refuses.
	RestoreWithheld = Condition{"restore withheld"}
	// EarlierPageWrite is a write of document text from an earlier page, one that names its build
	// and not the document-delete capability, to a document whose count of deletes is above 0: the
	// page cannot see the delete, so its text can predate it.
	EarlierPageWrite = Condition{"earlier page's text to a deleted document"}
	// DeletedSinceRead is a write of a document's content made at a count of deletes other than
	// the document's, from a caller that is no earlier page: the document was deleted after the
	// caller read it, so the write can carry text the delete took away.
	DeletedSinceRead = Condition{"document deleted since its read"}
	// NoSettledVersion is a review or an approval request of a document that has no settled
	// version yet.
	NoSettledVersion = Condition{"no settled version"}
	// VerificationDocumentMissing is an approval request with include_verification on an issue that
	// has no Verification document.
	VerificationDocumentMissing = Condition{"no verification document"}
	// ApprovalOfPlan is an approval request of an issue's plan, which a plan review approves.
	ApprovalOfPlan = Condition{"approval request of a plan"}
	// ApprovalWaitsOnPerson is a renewed approval request that would rewrite the card of a request
	// that waits on its person.
	ApprovalWaitsOnPerson = Condition{"approval request rewritten while it waits on its person"}
	// SpecFormBroken is an approval request, or an approval, of a document a root of The Spec
	// covers whose text breaks the form of The Spec (refuseSpecForm).
	SpecFormBroken = Condition{"text breaks the form of The Spec"}
	// PersonPodDecision is a person's own decision on an ask, an answer, an approval, a decline, a
	// hand-on to another person or the close of another session's approval request, made under a
	// person's pod's broker token: an agent in that person's pod, which acts for them but is not
	// the person deciding (recordAnswer, recordDecline, handAskOn, recordResolution).
	PersonPodDecision = Condition{"a person's decision on an ask made under a person's pod's token"}
	// DocumentOpenInRoom is the rebuild of a document a room holds open.
	DocumentOpenInRoom = Condition{"document open in a room"}
	// DocumentHistoryLoads is the rebuild of a document whose history loads.
	DocumentHistoryLoads = Condition{"document history loads"}
	// ReviewedVersionMoved is a review naming the version its caller read, where the review would
	// record another.
	ReviewedVersionMoved = Condition{"reviewed version moved"}
	// SessionNotSubscribed is the unsubscription of a session that holds no topic of the owner.
	SessionNotSubscribed = Condition{"session not subscribed"}
	// TopicNotRemovable is the unsubscription of a session that only a broader topic matches.
	TopicNotRemovable = Condition{"topic not removable"}
	// UnsubscribeUnproven is the unsubscription of a session by a credential that neither proves
	// that session nor holds the person scope.
	UnsubscribeUnproven = Condition{"unsubscription by a credential that neither proves the session nor holds the person scope"}
	// UnsubscribeFromEarlierPage is an unsubscription from a page that names its build and not the
	// unsubscribe-request capability: that page would say "unsubscribed" for a request.
	UnsubscribeFromEarlierPage = Condition{"unsubscription from a page that predates requests"}
	// RequestKeyNotReceiving is the caller's key under which this process reads no body
	// (receivingBodies).
	RequestKeyNotReceiving = Condition{"request key receiving no body"}
)

// The conditions of a request body's members.
var (
	// ValuePastBound is a request value longer, or holding more items, than its bound.
	ValuePastBound = Condition{"value past its bound"}
	// SettingValueInvalid is a settings write with a missing or invalid value.
	SettingValueInvalid = Condition{"setting value invalid"}
	// DeliveryRankBodyInvalid is a delivery rank read missing an array, naming a non-key or a key
	// twice, or naming a waiting key that is not a key of its line.
	DeliveryRankBodyInvalid = Condition{"delivery rank body invalid"}
	// BodyHoldsDecisionBlock is a post's body that holds a decision block.
	BodyHoldsDecisionBlock = Condition{"decision block in a body"}
	NoticeRefusalMalformed = Condition{"notice artifact refusal metadata is malformed"}
	NoticeRenderingFailed  = Condition{"notice rendered source still holds a delivering party or decision block"}
	// CommentInvalid is a comment's body or thread members the write refuses: no body, a reply
	// that carries an anchor or a suggestion, a reply_to or an ask_id naming nothing of the owner,
	// a turn that is neither human nor agent, a quote or an occurrence of its reply_to_block's words
	// given outside their form (replyQuoteRefusal).
	CommentInvalid = Condition{"comment input invalid"}
	// MentionInvalid is a comment's mentions, a delivery mode, or a mention target the write
	// refuses, or a mention reply's blank body.
	MentionInvalid = Condition{"mentions invalid"}
	// AskIDShort is a comment's ask_id that is no full ask id.
	AskIDShort = Condition{"ask id not a full id"}
	// AnchorInvalid is an anchor that names no document or neither a quote nor a mark, or a
	// document of another owner.
	AnchorInvalid = Condition{"anchor invalid"}
	// TurnWithoutAsk is a comment's turn on a comment that answers no ask.
	TurnWithoutAsk = Condition{"turn without an ask"}
	// AskKindRefused is an ask's kind that is not question.
	AskKindRefused = Condition{"ask kind refused"}
	// AskInvalid is an ask's question, options or urgency the write refuses.
	AskInvalid = Condition{"ask input invalid"}
	// UploadInvalid is an upload with no name, no file or a content type that does not parse, or
	// a new name or key past its bound.
	UploadInvalid = Condition{"upload invalid"}
	// UploadInputRefused is an upload naming primary, giving content beside a file, giving no
	// content under an existing document's name, or putting a document into a conversation.
	UploadInputRefused = Condition{"upload input refused"}
	// UploadKindMismatch is an upload under the name of an artifact of another kind.
	UploadKindMismatch = Condition{"upload of another kind than its artifact"}
	// RoleDocumentName is a file, or a document with no content, under the name of an issue's
	// plan or Verification document, or a title giving another document one.
	RoleDocumentName = Condition{"name of a role document"}
	// ArtifactNameInvalid is a title that is empty or past its bound.
	ArtifactNameInvalid = Condition{"artifact name invalid"}
	// ArtifactNameHeld is a title another artifact of the owner holds by name or slug.
	ArtifactNameHeld = Condition{"artifact name taken"}
	// SummaryBlank is an approval request's summary given blank.
	SummaryBlank = Condition{"summary blank"}
	// ReviewInvalid is a review's state or version the write refuses.
	ReviewInvalid = Condition{"review input invalid"}
	// ReasonMissing is a request for changes that gives no reason.
	ReasonMissing = Condition{"reason missing"}
	// VersionSummaryBlank is a named version's summary given blank.
	VersionSummaryBlank = Condition{"version summary blank"}
	// EditOpInvalid is an edit op the document service refuses.
	EditOpInvalid = Condition{"edit op invalid"}
	// ReplaceFieldsInvalid is a replace op that names no with or a member a replace does not take.
	ReplaceFieldsInvalid = Condition{"replace op fields invalid"}
	// PreconditionMalformed is a precondition: one naming blocks
	// on an upload, or one on an upload stored as a file.
	PreconditionMalformed = Condition{"precondition malformed"}
	// SuggestionActionInvalid is an accept of an unanchored suggestion, or an accept or a reject of
	// a comment that holds no suggestion.
	SuggestionActionInvalid = Condition{"suggestion action invalid"}
	// MessageInvalid is a message's body given blank, an in_reply_to_block the write refuses, or a
	// quote or an occurrence of that block's words given outside their form (replyQuoteRefusal).
	MessageInvalid = Condition{"message input invalid"}
	// MessageInputRefused is a message's target, delivery mode or in_reply_to the write refuses,
	// or a delivery reply's blank body.
	MessageInputRefused = Condition{"message target or delivery refused"}
	// BroadcastInputInvalid is a broadcast's delivery mode or sessions the write refuses.
	BroadcastInputInvalid = Condition{"broadcast input invalid"}
	// HandoffInputInvalid is a handoff's phase that is no lowercase slug, or a body that is not one
	// JSON object as a string.
	HandoffInputInvalid = Condition{"handoff input invalid"}
	// AgentTokenNameBlank is a personal token's name given blank.
	AgentTokenNameBlank = Condition{"agent token name blank"}
	// AgentTokenExpiryOutOfBounds is a personal token's expires_at given at or before the
	// database's now, or more than 366 days after it.
	AgentTokenExpiryOutOfBounds = Condition{"agent token expiry out of bounds"}
	// TokenScopesInvalid is a personal token's scopes left out of a change of them, or naming a
	// scope the deployment does not know or the caller does not hold.
	TokenScopesInvalid = Condition{"token scopes invalid"}
	// MarkKindUnknown is a mark's kind that is none a mark has.
	MarkKindUnknown = Condition{"mark kind unknown"}
	// MarkStateInvalid is a mark's set or a document mark's read_version the write refuses.
	MarkStateInvalid = Condition{"mark state invalid"}
	// SnoozeInvalid is an ask mark's snoozed_until left out or not in the future.
	SnoozeInvalid = Condition{"snooze invalid"}
	// RoleHoldersInvalid is a role-holder set the write refuses: holders left out,
	// a session that is no session id, a session or a claim named twice, a claim that is no claim
	// token of the issue, works_step with no claim, or a role named twice where the route folds to
	// one session per role.
	RoleHoldersInvalid = Condition{"role holders invalid"}
)

// The conditions of who the caller is, where the route takes only some callers.
var (
	// ActingSessionMismatch is a request naming, in its body's actor or its session parameter, a
	// session other than the one its credential proved.
	ActingSessionMismatch = Condition{"acting session other than the one the credential proved"}
	// ReplyNotTheRecipient is a delivery reply from a cookie caller, from a session the attempt is
	// not for, or naming neither or both of body and error.
	ReplyNotTheRecipient = Condition{"reply from a caller that may not answer the attempt"}
	// AcceptNotTheRecipient is a delivery accept from a cookie caller or from a session the attempt
	// is not for.
	AcceptNotTheRecipient = Condition{"accept from a caller that may not take the attempt"}
	// HandoffFromCookie is a handoff a cookie caller writes.
	HandoffFromCookie = Condition{"handoff from a cookie caller"}
	// RoleHolderNotTheDaemon is a role-holder set written by any actor but its project's Legion
	// daemon session.
	RoleHolderNotTheDaemon           = Condition{"role holders from another than the project's daemon"}
	NoticeCallerNotDaemon            = Condition{"notice caller is not the proven project daemon"}
	ParentApprovalNotOwningArchitect = Condition{"approval from another than the child's parent architect"}
	ParentApprovalExceedsAuthority   = Condition{"the child design needs a person's approval"}
	// OutageNotYet is an outage write the project's state does not take yet: a join of an item
	// while another item's outage is open, and an end of an item whose join has not opened its
	// issue. Each is answered again by the same write once the other has landed, so its answer
	// releases the request key rather than being kept for a repeat under it.
	OutageNotYet = Condition{"outage write the project's state does not take yet"}
	// OutageIssueWithoutGrant is the opening of a project's outage issue by its proven daemon while
	// issue creation is enforced and the deployment grants that project no outage issue
	// (DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS). It writes nothing and releases the request key, so
	// the same join opens the issue once the grant is on.
	OutageIssueWithoutGrant = Condition{"outage issue opened under issue-create enforcement without the project's outage grant"}
	// ControllerClearNotTheDaemonOrAPerson is a project controller's binding cleared by any
	// credential but its project's Legion daemon's and a person's.
	ControllerClearNotTheDaemonOrAPerson = Condition{"controller clear from another than the project's daemon or a person"}
	// RoleHolderSessionUnproven is a role-holder set written, on a project whose proven-sessions
	// setting is on, by a credential that does not prove the daemon's session.
	RoleHolderSessionUnproven = Condition{"role holders on a credential that does not prove the daemon's session"}
	// IssueCreateWithoutScope is issue creation under enforcement by a credential holding
	// neither person nor issue-create, or holding issue-create but not person and naming a project
	// other than the create's, independent of the actor the request body names.
	IssueCreateWithoutScope = Condition{"issue creation without the person or issue-create scope, or with issue-create bound to another project"}
	// AgentArtifactListWithoutPersonScope is the list of an agent conversation's files and images,
	// the form that names no slug, read by a credential that does not hold the person scope.
	AgentArtifactListWithoutPersonScope = Condition{"agent conversation's file list without the person scope"}
	// PriorityZeroWithoutP0Scope is an issue write, a create or a change, that makes the issue's own
	// priority 0 from a credential that does not hold the p0 scope (refuseP0WithoutScope).
	PriorityZeroWithoutP0Scope = Condition{"issue priority 0 written without the p0 scope"}
	// DeployInputInvalid is a deploy's repository, program, commit or deployed_at that the record
	// does not take, or a list of deploys whose repository is no owner/repo (recordDeploy,
	// currentDeploysIn).
	DeployInputInvalid = Condition{"deploy input invalid"}
	// DeployRecorderRowNotGranted is a deploy-only credential writing outside its assigned rows.
	DeployRecorderRowNotGranted = Condition{"deploy recorder is not granted the requested repository and program"}
	// DeployCommitAbsent is a deploy of a commit GitHub proves its repository does not hold.
	DeployCommitAbsent = Condition{"deploy commit absent from its repository"}
	// DeployOlderThanCurrent is a deploy older than the program's current deploy.
	DeployOlderThanCurrent = Condition{"deploy older than its program's current one"}
	// DirectThreadWithoutSession is a direct conversation read by a credential without the person
	// scope that names no session.
	DirectThreadWithoutSession = Condition{"direct conversation read with no session named"}
	// DirectThreadOfAnotherSession is a direct conversation read as a session it is not addressed
	// to and that has not replied in it.
	DirectThreadOfAnotherSession = Condition{"direct conversation read as a session outside it"}
	// UnsubscribeRequestNotTheSession is a read or report of a session's unsubscribe requests
	// from a person's cookie or from another session.
	UnsubscribeRequestNotTheSession = Condition{"unsubscribe request read or report from a cookie or another session"}
)

// The conditions of the delivery attempt an accept names (PUT
// /api/v2/messages/{id}/deliveries/{attempt}/state).
var (
	AcceptOfIndirectMessage      = Condition{"accept of a message not sent directly to the session"}
	AcceptOfMessageNoPersonWrote = Condition{"accept of a message no person wrote"}
	AcceptOfAgentWrittenMessage  = Condition{"accept of a message an agent wrote for its person"}
	AcceptOfOtherMode            = Condition{"accept of a message sent neither as a Send nor as an Aside"}
	AcceptOfOlderAttempt         = Condition{"accept of an attempt that is not the message's latest"}
	AcceptAfterAccept            = Condition{"accept of a message accepted before"}
	AcceptOfAttemptNoPersonAsked = Condition{"accept of an attempt no person requested"}
	AcceptOfAttemptAnotherAsked  = Condition{"accept of an attempt another than the author requested"}
	AcceptOfFailedAttempt        = Condition{"accept of a failed attempt"}
	AcceptOfStaleAttempt         = Condition{"accept of an attempt older than a minute"}
)

// The conditions of a write another write changed the ground under.
var (
	// DocumentPreconditionUnmet is a write's precondition the live document no longer meets, or
	// one on a first upload of a name, which replaces no version.
	DocumentPreconditionUnmet = Condition{"document precondition unmet"}
	// EditLost is an edit, a suggestion's accept, or a reject whose update reinserted kept text,
	// whose text a concurrent change removed before it could be versioned.
	EditLost = Condition{"edit lost to a concurrent change"}
	// QuoteAmbiguous is a quote an edit or an anchor names that the document holds in several
	// places, or a quote a reply names that its block holds more than once, with no occurrence.
	QuoteAmbiguous = Condition{"quote ambiguous"}
	// RouteMoved is a comment whose issue's delivery route changed while it was being written.
	RouteMoved = Condition{"delivery route changed"}
	// DeleteRacedSend is a delete of a post whose pending send its own sender moved while the
	// delete was being written.
	DeleteRacedSend = Condition{"send moved under a delete"}
	// SuggestionDecided is an accept, a reject or a resolve of a suggestion another caller already
	// accepted or rejected.
	SuggestionDecided = Condition{"suggestion already decided"}
	// MarkStateMoved is a mark write under a token or version the mark no longer stands at.
	MarkStateMoved = Condition{"mark state moved"}
	// CommentBodyMoved is a PUT of a comment's body whose If-Match names no ETag of the body the
	// comment holds now: another save, or an index of its blocks, changed it after the editor read it.
	CommentBodyMoved = Condition{"comment body moved"}
	// TransactionPastBound is a write whose transaction was stopped at the bound of one server
	// transaction before its COMMIT, waiting on a lock another writer held or on its own
	// statements, so it rolled back and wrote nothing.
	TransactionPastBound = Condition{"transaction past its bound"}
	// CommitPastBound is a write whose bound of one server transaction ended while its COMMIT ran,
	// so it may stand.
	CommitPastBound = Condition{"commit past its bound"}
)

// The conditions of what a request names that nothing holds, or that names more than one thing.
var (
	// CorrectionOfDirectMessage is an edit or a delete of a message of a conversation with no issue.
	CorrectionOfDirectMessage = Condition{"correction of a direct message"}
	// BroadcastReachesNobody is a broadcast none of whose sessions can take it.
	BroadcastReachesNobody = Condition{"broadcast reaches no session"}
	// ReferenceNodeMissing is a reference read of a node nothing holds.
	ReferenceNodeMissing = Condition{"reference node missing"}
	// ReferencedBlockIndexOwed is a reference read that needs an owed block index, or a pinned
	// result request whose check cannot yet be stamped with its current words.
	ReferencedBlockIndexOwed = Condition{"referenced block index owed"}
	// RefPrefixAmbiguous is a reference's id written short that two items or more carry.
	RefPrefixAmbiguous = Condition{"reference prefix ambiguous"}
	// QuestionSourceWithoutDocument is an ask list's source whose text belongs to no document.
	QuestionSourceWithoutDocument = Condition{"question source on no document"}
	// CheckMissing is a result's check that names no check block of the issue's Verification
	// document or of an ancestor's.
	CheckMissing = Condition{"check missing"}
	// CheckRefAmbiguous is a result's check named by a block id that is not unique among them.
	CheckRefAmbiguous = Condition{"check reference ambiguous"}
	// IssueRefAmbiguous is an issue reference that names more than one issue.
	IssueRefAmbiguous = Condition{"issue reference ambiguous"}
	// ResultCommitUnheld is a result's commit that no repository it may be of holds.
	ResultCommitUnheld = Condition{"result commit held by no repository"}
	// GitHubReadFailed is a read of GitHub that did not answer: a rate limit, a 5xx, a transport
	// failure.
	GitHubReadFailed = Condition{"github read failed"}
	// SessionNotFollowing is the unfollow of an ask by a session that does not follow it.
	SessionNotFollowing = Condition{"session not following"}
	// TargetMissing is a quote, a heading or a block that an edit or an anchor names and the
	// document does not hold, or a quote a reply names that its block does not hold at the
	// occurrence it names.
	TargetMissing = Condition{"target missing"}
	// AskBlockMissing is an answer, a resolution, a decline or a reword of a block ask whose block
	// its document no longer holds, which settlement has not retracted the ask for yet.
	AskBlockMissing = Condition{"ask block missing"}
	// AnchorMarkMissing is an anchor's mark_id that its document does not hold when the wait for
	// it ends.
	AnchorMarkMissing = Condition{"anchor mark missing"}
	// AnchorDocumentMissing is an anchor whose artifact names, by id or slug, no document of the
	// issue the write is on.
	AnchorDocumentMissing = Condition{"anchor document missing"}
	// SuggestionMarkGone is an accept or a reject of a suggestion whose mark is no longer in its
	// document.
	SuggestionMarkGone = Condition{"suggestion mark gone"}
)

// The conditions of what a write puts into a document, or of the document it writes into.
var (
	// MarkdownRefused is markdown a write puts into a document that is no Proof document, that
	// repeats a block id, or that leaves an open anchor's quote nowhere its mark may stand, or a
	// block pointer it introduces that names a block the pointer may not name.
	MarkdownRefused = Condition{"markdown refused"}
	// AskBlockRefused is an ask block a write puts into a document that does not read as an ask,
	// or a write that changes or drops the block of an open ask.
	AskBlockRefused = Condition{"ask block refused"}
	// CICheckRuleBroken is a check block a write puts into a document that carries ci_check and
	// breaks one of the rules of a check CI proves, or that carries ci_repo with a value
	// that is not one GitHub owner/repo. Repository applicability needs no ci_check.
	CICheckRuleBroken = Condition{"ci check rule broken"}
	// CheckBranchesInvalid is a check block a write puts into a document, or changes, whose
	// branches attribute names no branch or a name git does not take as a branch name.
	CheckBranchesInvalid = Condition{"check branches invalid"}
	// DocumentPastSizeBound is a write that would leave a document, its margin or the marks on its
	// text larger than the server stores.
	DocumentPastSizeBound = Condition{"document past its size bound"}
	// AskBlockUnrepresentable is a reword of an ask that its block in the document cannot carry as
	// written.
	AskBlockUnrepresentable = Condition{"ask block unrepresentable"}
	// AcceptRefused is an accept of a suggestion whose replacement the document cannot hold where
	// the suggestion stands.
	AcceptRefused = Condition{"accept refused"}
	// QuoteSpansBlocks is an edit's quote whose match runs past one textblock.
	QuoteSpansBlocks = Condition{"quote spans blocks"}
	// TableRowsTooWide is table rows an edit inserts that hold more cells than the table is wide.
	TableRowsTooWide = Condition{"table rows too wide"}
	// FindCrossesMarkedSpan is an edit's find that crosses a marked span's edge without spelling
	// the span's markup, that would leave a bold or italic span ending or starting on a space beside
	// the written text, or that spells a link with another URL or title where the edit removes the
	// link whole.
	FindCrossesMarkedSpan = Condition{"find crosses a marked span"}
	// InsertParentCannotHold is an edit's insert whose markdown, or a move whose block, the content
	// rule of its anchor's parent, the innermost typed block, list item or blockquote holding the
	// anchor, cannot hold there.
	InsertParentCannotHold = Condition{"insert its parent cannot hold"}
	// EditPreconditionMalformed is an edit's precondition that names neither or both of document
	// and blocks, a block without its id or token or twice, or no token for a block or a quote
	// spanning blocks that its operations resolve.
	EditPreconditionMalformed = Condition{"edit precondition malformed"}
	// ConditionalEditsQueued is a conditional edit while the document's queue of them is full.
	ConditionalEditsQueued = Condition{"conditional edits queued"}
)

// The conditions of an issue's write and of the members of an issue's body.
var (
	AdvancesInvalid          = Condition{"advances invalid"}
	AdvancesRevisionMoved    = Condition{"advances revision moved"}
	AssigneeNotSignedIn      = Condition{"assignee nobody signed in as"}
	BlockedByInvalid         = Condition{"blocked_by invalid"}
	NeedsInvalid             = Condition{"needs invalid"}
	ComponentsInvalid        = Condition{"components invalid"}
	DueDateInvalid           = Condition{"due_date invalid"}
	IssueInputInvalid        = Condition{"issue input invalid"}
	PriorityInvalid          = Condition{"priority invalid"}
	LabelsInvalid            = Condition{"labels invalid"}
	ParentInvalid            = Condition{"parent invalid"}
	ParentChainTooDeep       = Condition{"parent chain too deep"}
	IssueRefInvalid          = Condition{"issue reference invalid"}
	ExternalOfAnotherProject = Condition{"external reference linked to another project"}
	TitleNearCopy            = Condition{"title a near copy of another issue's"}
	// IssueProjectOutOfReach is the project a create names (POST /api/v2/issues) when the
	// request's credential names one project and the named project is another: one that does not
	// exist, or a private one the credential does not name, which is refused as a project that does
	// not exist, 404 NOT_FOUND, as POST /api/v1/issues answers it (issue_create.go, projectVisibility).
	IssueProjectOutOfReach = Condition{"project of a new issue that the credential does not reach"}
	// GoingProjectOutOfReach is the project a going request asks its question of (POST
	// /api/v2/going-requests) when the request's credential names one project and the named project
	// does not exist, or is a private one the credential does not name: 404 PROJECT_NOT_FOUND, and
	// the run is recorded nowhere.
	GoingProjectOutOfReach = Condition{"project of a going request that the credential does not reach"}
	ExternalLinkHeld       = Condition{"external link held by another issue"}
	// IssueStatusInvalid is an issue status a patch or a search names that is none of the
	// statuses.
	IssueStatusInvalid         = Condition{"issue status invalid"}
	ExternalURLInvalid         = Condition{"external url invalid"}
	IssueSequenceMoved         = Condition{"issue sequence moved"}
	ParentLockContended        = Condition{"parent lock contended"}
	ParentStatusRuleBroken     = Condition{"parent status would be out of line with child status"}
	StatusChangeOptionsInvalid = Condition{"status change options or fields invalid"}
	// StatusWriterNotPermitted is a write the management rule refuses its writer: in a listed project,
	// a status change of a Legion child, a move of a Legion root to backlog, or a reopen of a closed
	// Legion child; and where the project's proven sessions are on, a move of Legion work to triage,
	// icebox, backlog or done, or a change of its parent, by a writer that is no person or controller,
	// apart from the daemon's status writes, which only the listed-project rule judges, a proven
	// managing architect's backlog of a child of its own in flight (in_progress, testing,
	// needs_review or retro, model.IssueStatusesInFlight), which a listed project and a project with
	// proven sessions on both allow and which a child still waiting in todo is outside, and its
	// move of an issue it manages under another issue of its own tree.
	StatusWriterNotPermitted = Condition{"status or parent write by a writer the management rule does not allow"}
	// LegionLabelRemovalNotPermitted is a removal of the legion label by a writer that is neither a
	// person nor the project's proven controller.
	LegionLabelRemovalNotPermitted = Condition{"legion label removal by a writer that is no person or controller"}
	// StatusWriteInputInvalid is a marked status write's body (POST
	// /api/v2/issues/{key}/status-writes) without status or expected_sequence, or whose write_id
	// is no UUID: the write stores write_id on its own event, so it writes nothing without the
	// three.
	StatusWriteInputInvalid = Condition{"marked status write without status, expected sequence or a uuid write id"}
	// WriteIDCarried is a marked status write whose write_id an event already carries, on that
	// issue or another: the unique key of event_write_ids, which the write's own transaction meets,
	// refuses it, so the transaction writes no event.
	WriteIDCarried = Condition{"marked status write whose uuid an event already carries"}
	// RankInvalid is a rank a write refuses: an issue's rank, or a priority's, naming no neighbour
	// or one it cannot land beside.
	RankInvalid = Condition{"rank invalid"}
	// RankPlacementContended is a board move refused with nothing applied: one between equal
	// neighbours while a process of an earlier release serves, or any move whose placement changed
	// three times under it (apicode.RankContended).
	RankPlacementContended = Condition{"rank placement contended"}
	IssueRouteInvalid      = Condition{"issue route invalid"}
	AdvancesFilterInvalid  = Condition{"advances filter invalid"}
	ClosedWindowInverted   = Condition{"closed window inverted"}
	// ClaimHolderMoved is a claim write whose holder changed twice while it ran.
	ClaimHolderMoved = Condition{"claim holder moved"}
	// IssueHeldByAnother is a claim or a release the caller may not make over the holder.
	IssueHeldByAnother = Condition{"issue held by another"}
	// ForceWithoutPersonScope is a forced claim from a credential that does not hold the person
	// scope.
	ForceWithoutPersonScope = Condition{"forced claim without the person scope"}
	// DecisionTextMoved is a keep of a decision whose text changed since the caller read it.
	DecisionTextMoved = Condition{"decision text moved"}
	// KeepWithoutDigest is a keep of a decision that names no text_sha256.
	KeepWithoutDigest = Condition{"keep without a digest"}
	// ReferencesBudgetSpent is a read of an issue's references that spent its statement budget.
	ReferencesBudgetSpent = Condition{"references read budget spent"}
)

// The conditions of a check result's record and retraction, and of a step's and a plan's write.
var (
	ResultInputInvalid               = Condition{"result input invalid"}
	ResultCountsContradict           = Condition{"result counts contradict its verdict"}
	ResultOfCICheck                  = Condition{"result of a check CI proves"}
	CarrySourceWithoutStandingPass   = Condition{"no standing pass at the earlier commit"}
	CarryCommitsNotOnSamePullRequest = Condition{"commits not on the same open or merged pull request"}
	CarryOfLiveCheck                 = Condition{"carry of a check that reads a live system"}
	// ResultPassWithoutNegativeControl is a pass, of a check of any when, whose negative_control
	// is absent, empty or whitespace alone.
	ResultPassWithoutNegativeControl = Condition{"pass with no negative control"}
	CheckReworded                    = Condition{"check reworded while its result was written"}
	ResultRetractedBefore            = Condition{"result retracted before"}
	RetractionByOther                = Condition{"retraction by a caller the result is not open to"}
	RetractionReasonBlank            = Condition{"retraction reason blank"}
	ResultSupersessionInvalid        = Condition{"supersession input or pair invalid"}
	ResultSupersessionReviewer       = Condition{"supersession without independent reviewer identity"}
	ResultSupersessionAlreadySet     = Condition{"supersession already recorded with different details"}
	StepInputInvalid                 = Condition{"step input invalid"}
	StepOfAnotherIssue               = Condition{"step of another issue"}
	StepWriterNotTheDaemon           = Condition{"step or plan written by another than the project's daemon"}
	PlanInputInvalid                 = Condition{"plan input invalid"}
	PlanOfAnotherIssue               = Condition{"plan of another issue"}
)

// The conditions of an ask's write: its reword, its answer, its decline and resolution, its
// followers.
var (
	AskNotOpenToEdit = Condition{"reword of an ask that is not open"}
	AskKindChange    = Condition{"reword of an approval ask"}
	// AskAnsweredBefore is a resolve or a decline of an ask already answered.
	AskAnsweredBefore = Condition{"ask answered before"}
	// AnsweredFirstByAnother is a first answer to an ask somebody answered first.
	AnsweredFirstByAnother  = Condition{"ask answered first by another"}
	AskResolvedBefore       = Condition{"ask resolved before"}
	AnswerMoved             = Condition{"answer changed since it was read"}
	ApprovalAnsweredBefore  = Condition{"answer change of an approval"}
	QuestionEditedSinceRead = Condition{"question edited since it was read"}
	ApprovalDeclined        = Condition{"decline of an approval request"}
	RevisionMissing         = Condition{"answer naming no revision"}
	AnswerInvalid           = Condition{"answer invalid"}
	ResolutionInvalid       = Condition{"resolution invalid"}
	NotTheAnswerer          = Condition{"answer change by another than the answerer"}
	FollowerSessionBlank    = Condition{"follower session blank"}
	FollowerSessionNotToken = Condition{"trimmed follower session ID is not one literal notification address token"}
	FollowOfAnotherSession  = Condition{"follow of another session without the person scope"}
)

// The conditions of what a search, a going request, a related search and an opened hit name.
var (
	// SearchAuthorInvalid is a search's author filter that is no one actor id.
	SearchAuthorInvalid = Condition{"search author invalid"}
	// NumberProjectMalformed is a search's number_project that is no project key.
	NumberProjectMalformed = Condition{"number project malformed"}
	// SearchCoverageTimedOut is a search coverage whose one statement ran past its bound.
	SearchCoverageTimedOut = Condition{"search coverage timed out"}
	// SearchCoverageCountsBehind is a search coverage asked while more writes wait to be folded
	// into the counts it reads than the read reads.
	SearchCoverageCountsBehind = Condition{"search coverage counts behind"}
	// SearchCoverageOutOfReach is a search coverage asked by a caller that may not read every
	// project: the report counts the items of every project, so it is answered only to a caller
	// that may read them all, and refused as a read nobody holds, 404 NOT_FOUND.
	SearchCoverageOutOfReach = Condition{"search coverage of a caller that may not read every project"}
	// SearchAtCapacity is a search that waited for a meaning slot, found none free, and whose
	// keyword search alone found nothing, so its result is unknown.
	SearchAtCapacity = Condition{"meaning search at capacity"}
	// SearchTimedOut is a search whose keyword or meaning statement ran past its bound.
	SearchTimedOut = Condition{"search timed out"}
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
	GoingRunMissing = Condition{"going run missing"}
	// GoingPlanMissing names an owned run that has not proposed a plan.
	GoingPlanMissing         = Condition{"going plan missing"}
	GoingPlanReviewMalformed = Condition{"going plan review malformed"}
	GoingPlanReviewChanged   = Condition{"going plan or authority changed"}
	GoingPlanSignInRequired  = Condition{"going review or reversal without the person's current sign-in"}
	GoingReversalBeforeEnd   = Condition{"going reversal before the run ends"}
	// GoingRunPredecessorNotLatest is a follow-up naming an older run of its conversation.
	GoingRunPredecessorNotLatest = Condition{"going run predecessor not latest"}
	// GoingRunPredecessorNotEnded is a follow-up whose predecessor has not ended.
	GoingRunPredecessorNotEnded = Condition{"going run predecessor not ended"}
	// GoingRunQueueAtLimit is a start after the person filled their queue.
	GoingRunQueueAtLimit = Condition{"going run queue at limit"}
	// BodyProjectMalformed is a project a request's body names that is no project key: POST
	// /api/v2/going-requests.
	BodyProjectMalformed = Condition{"body project malformed"}
	// ExcludeIssueInvalid is an issue a related search excludes that is no issue key of the
	// project, or a list of them longer than the bound.
	ExcludeIssueInvalid = Condition{"excluded issue invalid"}
	// OpenedHitNotAtItsRank is an opened hit whose search's record holds no result of the hit's
	// kind and id at the hit's rank, its place in the answer's results plus the answer's offset.
	OpenedHitNotAtItsRank = Condition{"opened hit not at its rank"}
	// SearchRecordsWindowOverADay is a read of the search records (GET /api/v2/search-records)
	// whose window is no window of at most 24 hours: from or to left out, or to more than 24 hours
	// after from.
	SearchRecordsWindowOverADay = Condition{"search records window over 24 hours"}
)

// The conditions of what a project, an architecture source and a priority write
// refuses.
var (
	// ProjectInputInvalid is a project's key, name, default assignee, gated steps or default
	// repository the write refuses, or a patch that names none of them.
	ProjectInputInvalid = Condition{"project input invalid"}
	// ProjectKeyHeld is a project's key another project has.
	ProjectKeyHeld = Condition{"project key held"}
	// ProjectHasNoSource is a read or a sync of every architecture source of a project that has
	// none.
	ProjectHasNoSource = Condition{"project has no architecture source"}
	// SourceInputInvalid is a repository that is no owner/name, or a blank branch, an
	// architecture source's route names.
	SourceInputInvalid = Condition{"source input invalid"}
	// SourceUnreadable is a repository, or a branch of it, the GitHub App cannot read: no App
	// key, no installation, no contents read, or no such branch.
	SourceUnreadable = Condition{"source unreadable"}
	// PriorityInputInvalid is a priority's title, id or write that names nothing the write
	// refuses, and an expected naming an attribute the same write does not write.
	PriorityInputInvalid = Condition{"priority input invalid"}
	// PriorityIDHeld is a priority's id the store already holds.
	PriorityIDHeld = Condition{"priority id held"}
	// PriorityWrittenSinceRead is a priority write whose expected title or description is no
	// longer the one the priority stores: somebody wrote it after the writer's edit began.
	PriorityWrittenSinceRead = Condition{"priority written since the edit began"}
)

// The conditions of the GitHub App's repository reads and of the secrets broker's relays.
var (
	// RepositoryPathInvalid is a repository path whose owner or name GitHub does not allow.
	RepositoryPathInvalid = Condition{"repository path invalid"}
	// GitHubAppKeyMissing is a read of GitHub's App on a Dispatch that holds no App key.
	GitHubAppKeyMissing = Condition{"github app key missing"}
	// ForwardMergeQueryInvalid is a forward read without a branch or two immutable commits.
	ForwardMergeQueryInvalid   = Condition{"forward merge query invalid"}
	CIVerificationQueryInvalid = Condition{"ci verification query invalid"}
	CIVerificationNotFound     = Condition{"ci verification context or head not found"}
	// BrokerUnreachable is a credential route's call the secrets broker did not answer.
	BrokerUnreachable = Condition{"secrets broker unreachable"}
	// ServiceAccountTokenUnreadable is a credential route's call that stopped at Dispatch's own
	// ServiceAccount token, which it cannot read.
	ServiceAccountTokenUnreadable = Condition{"service account token unreadable"}
	// BrokerRefusalUndeclared is a credential route's call the secrets broker refused under a
	// code, or at a status, that the call does not declare (brokerCall in the api package).
	BrokerRefusalUndeclared = Condition{"secrets broker refusal undeclared"}
)

// The condition of the routes that read a person's linked GitHub account, which belongs to the
// immutable account a verified browser sign-in named.
var (
	// BrowserPrincipalMissing is a request whose credential names no verified browser principal: a
	// machine credential (a personal or broker-issued token, the shared token), a header identity,
	// or a session cookie no verified sign-in bound a principal to.
	BrowserPrincipalMissing = Condition{"no verified browser principal"}
)

// The conditions of the refusals the secrets broker answers on the routes Dispatch's credential
// routes call. Its
// 404 NOT_FOUND is the condition of the object the route's path names.
var (
	BrokerAccountLacksPower        = Condition{"ACCOUNT_LACKS_POWER relayed from the secrets broker"}
	BrokerAccountNotListed         = Condition{"ACCOUNT_NOT_LISTED relayed from the secrets broker"}
	BrokerAccountTokenExpired      = Condition{"ACCOUNT_TOKEN_EXPIRED relayed from the secrets broker"}
	BrokerAccountTokenInvalid      = Condition{"ACCOUNT_TOKEN_INVALID relayed from the secrets broker"}
	BrokerAccountTokenTooLongLived = Condition{"ACCOUNT_TOKEN_TOO_LONG_LIVED relayed from the secrets broker"}
	BrokerAccountTokensOff         = Condition{"ACCOUNT_TOKENS_OFF relayed from the secrets broker"}
	BrokerApproverAccountInput     = Condition{"APPROVER_ACCOUNT_INPUT relayed from the secrets broker"}
	BrokerApproverIsGroup          = Condition{"APPROVER_IS_GROUP relayed from the secrets broker"}
	BrokerApproverReplaced         = Condition{"APPROVER_REPLACED relayed from the secrets broker"}
	BrokerApproverRequired         = Condition{"APPROVER_REQUIRED relayed from the secrets broker"}
	BrokerBrowserSignInRequired    = Condition{"BROWSER_SIGN_IN_REQUIRED relayed from the secrets broker"}
	BrokerCodeMismatch             = Condition{"CODE_MISMATCH relayed from the secrets broker"}
	BrokerCodeRequired             = Condition{"CODE_REQUIRED relayed from the secrets broker"}
	BrokerCredentialIDInput        = Condition{"CREDENTIAL_ID_INPUT relayed from the secrets broker"}
	BrokerDatabaseUnavailable      = Condition{"DATABASE_UNAVAILABLE relayed from the secrets broker"}
	BrokerDecideOnBrokerPage       = Condition{"DECIDE_ON_BROKER_PAGE relayed from the secrets broker"}
	BrokerDispatchSigninOff        = Condition{"DISPATCH_SIGNIN_OFF relayed from the secrets broker"}
	BrokerGrantIDInput             = Condition{"GRANT_ID_INPUT relayed from the secrets broker"}
	BrokerGrantMoving              = Condition{"GRANT_MOVING relayed from the secrets broker"}
	BrokerInternal                 = Condition{"INTERNAL relayed from the secrets broker"}
	BrokerInvalidDecision          = Condition{"INVALID_DECISION relayed from the secrets broker"}
	BrokerInvalidDismissal         = Condition{"INVALID_DISMISSAL relayed from the secrets broker"}
	BrokerInvalidLookup            = Condition{"INVALID_LOOKUP relayed from the secrets broker"}
	BrokerInvalidRevoke            = Condition{"INVALID_REVOKE relayed from the secrets broker"}
	BrokerIssuerUnavailable        = Condition{"ISSUER_UNAVAILABLE relayed from the secrets broker"}
	BrokerJudgeDecides             = Condition{"JUDGE_DECIDES relayed from the secrets broker"}
	BrokerKeyBindsReadToken        = Condition{"KEY_BINDS_READ_TOKEN relayed from the secrets broker"}
	BrokerKeyHoldsLiveCredential   = Condition{"KEY_HOLDS_LIVE_CREDENTIAL relayed from the secrets broker"}
	BrokerMemberKindUncheckable    = Condition{"MEMBER_KIND_UNCHECKABLE relayed from the secrets broker"}
	BrokerNoSuchCode               = Condition{"NO_SUCH_CODE relayed from the secrets broker"}
	BrokerNotApprover              = Condition{"NOT_APPROVER relayed from the secrets broker"}
	BrokerPersonRequired           = Condition{"PERSON_REQUIRED relayed from the secrets broker"}
	BrokerProjectAccessUnavailable = Condition{"PROJECT_ACCESS_UNAVAILABLE relayed from the secrets broker"}
	BrokerRateLimited              = Condition{"RATE_LIMITED relayed from the secrets broker"}
	BrokerRecordIDInput            = Condition{"RECORD_ID_INPUT relayed from the secrets broker"}
	BrokerRecordPending            = Condition{"RECORD_PENDING relayed from the secrets broker"}
	BrokerRecordTerminal           = Condition{"RECORD_TERMINAL relayed from the secrets broker"}
	BrokerRequestEnded             = Condition{"REQUEST_ENDED relayed from the secrets broker"}
	BrokerRequestTooLarge          = Condition{"REQUEST_TOO_LARGE relayed from the secrets broker"}
	BrokerScopeNotAsked            = Condition{"SCOPE_NOT_ASKED relayed from the secrets broker"}
	BrokerScopeNotConsentable      = Condition{"SCOPE_NOT_CONSENTABLE relayed from the secrets broker"}
	BrokerScopesOnDenial           = Condition{"SCOPES_ON_DENIAL relayed from the secrets broker"}
	BrokerScopesRequired           = Condition{"SCOPES_REQUIRED relayed from the secrets broker"}
	BrokerServiceLogsInWithToken   = Condition{"SERVICE_LOGS_IN_WITH_TOKEN relayed from the secrets broker"}
	BrokerSigninIDInput            = Condition{"SIGNIN_ID_INPUT relayed from the secrets broker"}
	BrokerStateInput               = Condition{"STATE_INPUT relayed from the secrets broker"}
)

// The conditions of a service Dispatch relies on.
var (
	// EnvoyUnreachable is a route that needs the Envoy listener, on a Dispatch configured with
	// none or whose listener did not answer.
	EnvoyUnreachable = Condition{"envoy listener unavailable"}
	// EnvoyListRefilling is a route that needs the listener's agent list while the listener
	// refills it.
	EnvoyListRefilling = Condition{"envoy listener refilling"}
	// FileStoreDown is a file the file store did not take or did not return.
	FileStoreDown = Condition{"file store unavailable"}
	// FileBytesMissing is a file version whose bytes the file store does not hold.
	FileBytesMissing = Condition{"file bytes missing"}
	// FileStoreNotConfigured is a file version whose bytes are in a file store this server is
	// not configured to read.
	FileStoreNotConfigured = Condition{"file store not configured"}
	// DocumentServiceDown is a document the document service cannot serve now: its room failed,
	// the service is shutting down, or a rebuild holds it.
	DocumentServiceDown = Condition{"document service down"}
	// DocumentHistoryUnloadable is a document whose stored history does not load, the state a
	// rebuild repairs.
	DocumentHistoryUnloadable = Condition{"document history unloadable"}
	// DocumentNewerContent is a document holding an element that a newer build wrote and this
	// build does not know.
	DocumentNewerContent = Condition{"document holds newer content"}
	// DocumentOutsideSchema is a document whose tree is outside the Proof schema.
	DocumentOutsideSchema = Condition{"document outside the schema"}
	// SourceMapReadsAtCapacity is a source map read (GET /api/v2/source-maps/{file}) that took none
	// of the slots of the reads one process runs at once within its wait, or whose read of the
	// store, in a slot, did not end within its bound while its caller still waited.
	SourceMapReadsAtCapacity = Condition{"source map reads at capacity"}
)

// The conditions many v2 routes share (R4, R5 and R7 of dispatch://INFRA-4071/spec).
var (
	// PathUnknown is a path under /api/v2 that no route serves.
	PathUnknown = Condition{"path unknown"}
	// QueryKeyUndeclared is a query key the route does not declare.
	QueryKeyUndeclared = Condition{"query key undeclared"}
	// AsOfUnreadable is an as_of the gate cannot read, one sent more than once, or a cut later than
	// the database's present time (asOfGate), on the one /api/v2 row that answers as_of, GET
	// /api/v2/me/inbox (dispatch://INFRA-1152/artifact/plan-md, decision 18).
	AsOfUnreadable = Condition{"as_of unreadable"}
	// QueryOwnersConflict is a query that names two owners, an issue and a document, where the
	// route reads one (GET /api/v2/me/inbox's issue and artifact).
	QueryOwnersConflict = Condition{"query owners conflict"}
	// LimitOutOfBounds is a limit that is no integer within the route's bound.
	LimitOutOfBounds = Condition{"limit out of bounds"}
	// OffsetOutOfBounds is an offset that is no integer within the route's bound.
	OffsetOutOfBounds = Condition{"offset out of bounds"}
	// PositionMalformed is a position parameter that is not one of the route's position field.
	PositionMalformed = Condition{"position malformed"}
	// ParentLoop is a parent that would make an issue its own ancestor.
	ParentLoop = Condition{"parent loop"}
	// DependencyLoop is a dependency that would make an issue wait on itself.
	DependencyLoop = Condition{"dependency loop"}
	// OpenForeignChild is an acceptance write that asked for the open-child check while a child of
	// another project is open (refuseOpenForeignChildren, #4884).
	OpenForeignChild = Condition{"open foreign child"}
)

// The conditions of what a request names outside its path.
var (
	// QueryVersionMissing is a version a request's query names that the document holds no version
	// of: GET /api/v2/artifacts/{id}/changes's version_from and version_to, each answered as GET
	// /api/v1/artifacts/{id}/changes answers its from and to, since the path names no version.
	QueryVersionMissing = Condition{"query version missing"}
	// QueryVersionStoresFile is a version a request's query names that stores a file's bytes and
	// no Markdown, one a document holds from before a Markdown upload made the file or the image
	// it was that document: GET /api/v2/artifacts/{id}/changes's version_from and version_to,
	// which compare two versions' Markdown.
	QueryVersionStoresFile = Condition{"query version stores a file"}
	// ArtifactNotDocument is an artifact a route reads as a document that is a file or an image.
	ArtifactNotDocument = Condition{"artifact not a document"}
	// QueryProjectMalformed is a project a request's query names that is no project key: the
	// project filter of GET /api/v2/nodes, /search-results and /related-check-stats.
	QueryProjectMalformed = Condition{"query project malformed"}
	// ReferenceQueryInvalid is a reference read that names no reference, names neither or both of
	// to and from, or names one that is no dispatch:// reference: GET /api/v2/references,
	// /reference-targets and /block-links.
	ReferenceQueryInvalid = Condition{"reference query invalid"}
	// ReferenceReadsUnnamed is a read of several records that names no single read: GET
	// /api/v2/reference-reads with no read.
	ReferenceReadsUnnamed = Condition{"reference reads naming no read"}
	// MergeBotDayInvalid is a merge-bot read's day that is no UTC date, YYYY-MM-DD: GET
	// /api/v2/merge-bot/groups and /shadow.
	MergeBotDayInvalid = Condition{"merge bot day invalid"}
	// DesignGateChangesDayInvalid is GET /api/v2/design-gate-changes's day that is missing or no
	// UTC date, YYYY-MM-DD.
	DesignGateChangesDayInvalid = Condition{"design gate changes day invalid"}
	// WorkflowChangesDayInvalid is GET /api/v2/workflow-changes's day that is missing or no UTC
	// date, YYYY-MM-DD.
	WorkflowChangesDayInvalid = Condition{"workflow changes day invalid"}
)

// The conditions of the lists of issues' continuations (GET /api/v2/issues and GET
// /api/v2/projects/{key}/issues).
var (
	// OffsetBesideContinuation is a query that holds the key offset, whatever its value, beside
	// page_token or beside continuation=true.
	OffsetBesideContinuation = Condition{"offset beside a continuation"}
	// PageTokenUnreadable is a page_token that does not decode or whose version is not this
	// server's, that names no continuation, or whose continuation is of another expiry, another
	// route or another project path, or a place that is not above 0 and below the list's total.
	PageTokenUnreadable = Condition{"page token unreadable"}
	// ContinuationExpired is a page_token whose expiry, or whose continuation's expires_at, is at
	// or before the database's now(), whose continuation names a project the caller does not see
	// now, or whose continuation keeps an issue the caller may no longer read.
	ContinuationExpired = Condition{"continuation expired"}
	// ContinuationOfAnotherCaller is a page_token whose continuation another key owner made
	// (requestKeyLogin).
	ContinuationOfAnotherCaller = Condition{"continuation of another caller"}
	// ContinuationOfOtherFilters is a page_token whose continuation's filter digest is not the
	// request's: another filter value, another option moved or include, or one key's values in
	// another order.
	ContinuationOfOtherFilters = Condition{"continuation of other filters"}
)

// The conditions of what the caller's credential covers.
var (
	// DeploymentMemberScoped is a body member that belongs to the deployment rather than to a
	// project, written by a credential scoped to one project through a row whose own class is a
	// project's write: PATCH /api/v2/projects/{key}'s default_repository. A row whose whole write
	// belongs to the deployment is refused the same code in front of its handler, from its class.
	DeploymentMemberScoped = Condition{"deployment member written under a project scope"}
	// CallerProvesNoService is a read only a service may make, from an authenticated caller whose
	// credential its rule does not admit: GET /api/v2/covered-repositories, whose set holds the
	// repositories of private projects. The route's caller rule (callerServiceAlone) decides it
	// in front of every layer that reads the request.
	CallerProvesNoService = Condition{"caller proves no service"}
	// CallerReadsNoProjectRepositories is a read of a project's repositories by an authenticated
	// caller that is no listed reader: GET /api/v2/access/projects/{key}/repositories. The
	// route's caller rule (callerProjectRepositoryReader) decides it in front of every layer that
	// reads the request.
	CallerReadsNoProjectRepositories = Condition{"caller reads no project repositories"}
	// CallerConsumesNoSessionMoves is a move assignment or consume by an authenticated caller
	// that is not a listed session watch.
	CallerConsumesNoSessionMoves = Condition{"caller consumes no session moves"}
	// SessionMoveUnheld is a consume with neither a live reservation nor an assignment for the Sandbox.
	SessionMoveUnheld = Condition{"no live session move or assignment names the Sandbox"}
	// SessionMoveSandboxHeld is an assignment for a Sandbox already reserved or assigned elsewhere.
	SessionMoveSandboxHeld = Condition{"the Sandbox is already reserved or assigned"}
	// SessionMoveOwnerConflict is a move that does not match a recorded owner.
	SessionMoveOwnerConflict = Condition{"the move does not match the session's recorded owner"}
	// SessionMoveSessionMismatch is a consume that expects a different session than the reservation names.
	SessionMoveSessionMismatch = Condition{"the expected session id does not match the reservation"}
	// SessionMoveRegistrationNonPerson is an authenticated registration whose principal is a service.
	SessionMoveRegistrationNonPerson = Condition{"the authenticated registration names a service principal"}
	// SessionMoveRegistrationUnsupported is an authenticated registration that is neither person nor service.
	SessionMoveRegistrationUnsupported = Condition{"the authenticated registration uses an unsupported principal type"}
	// SessionMoveRegistrationUnavailable is a first assignment whose Envoy owner cannot yet be confirmed.
	SessionMoveRegistrationUnavailable = Condition{"Dispatch could not confirm the session's Envoy registration owner"}
	// SessionMoveStale is a report or retry superseded by a more recent assignment.
	SessionMoveStale = Condition{"the current assignment supersedes the report, reservation, or retry"}
	// AdmissionBlocksScoped is the list of every project's admission blocks under a project scope.
	AdmissionBlocksScoped = Condition{"admission blocks requested under a project scope"}
)

// The conditions of who wrote what a request's path names.
var (
	// NotTheAuthor is a write only the author of the post or the ask the path names may make,
	// from a caller that is not that author: the edit and the delete of a comment and of an issue
	// message (PATCH and DELETE /api/v2/comments/{id} and /api/v2/messages/{id}), another
	// session's reword of an ask (PATCH /api/v2/asks/{id}), and another session's resolve or
	// retraction of an approval request, from a credential without the person scope (POST
	// /api/v1/asks/{id}/resolve, and PUT /api/v2/asks/{id}/state with resolved or retracted).
	// Whether the caller wrote the post or the ask is read from its row, so the handler decides
	// it, after the row is found.
	NotTheAuthor = Condition{"caller not the author"}
	// SearchRecordOfAnotherCaller is an opened hit of a search another caller made (POST
	// /api/v2/search-records/{id}/opened-hits): the record's caller kind and id, as the search's
	// access-log line named them, are not those of the caller that reports the hit.
	SearchRecordOfAnotherCaller = Condition{"search record of another caller"}
)

// The conditions of who may see a node a write makes.
var (
	// VisibilityNotAdmittedForKind is a write that names a visibility the kind of node it writes
	// does not take: `author` on a comment (POST /api/v2/issues/{key}/comments and
	// /api/v2/artifacts/{id}/comments), since not every read of a comment binds the visibility
	// predicate.
	VisibilityNotAdmittedForKind = Condition{"visibility not admitted for the kind"}
	// AuthorProvedByNobody is a write that keeps a node for its author, from a credential that
	// proves no author: the deployment's shared agent bearer.
	AuthorProvedByNobody = Condition{"author proved by nobody"}
)

// The conditions of what a deployment configures.
var (
	// BrokerUnconfigured is a request to a route that relays to the secrets broker, on a Dispatch
	// configured with none (DISPATCH_AGENT_SECRETS_URL unset).
	BrokerUnconfigured = Condition{"secrets broker unconfigured"}
	// MergeBotUnconfigured is a request to a merge-bot read, GET /api/v2/merge-bot/groups or
	// /shadow, on a Dispatch that holds no merge bot records (api.Deps.MergeBot nil).
	MergeBotUnconfigured = Condition{"merge bot unconfigured"}
	// MergeBotRepositoryUnserved is a shadow read of a repository outside this process's merge window.
	MergeBotRepositoryUnserved = Condition{"merge bot repository unserved"}
	// RewriteModelUnconfigured and DefineModelUnconfigured are a person's Rewrite and Define on a
	// Dispatch that sets no model group for them (DISPATCH_REWRITE_DEFINE_MODEL_* unset): one
	// condition for each route, since a Rewrite answers it RewriteNoModel and a Define DefineNoModel.
	RewriteModelUnconfigured = Condition{"model group of Rewrite unconfigured"}
	DefineModelUnconfigured  = Condition{"model group of Define unconfigured"}
	// TestModelUnserved is a request whose Dispatch-Test-Model header names a test model, on a
	// Dispatch that runs without its test hooks or that lists no test model of that name
	// (DISPATCH_TEST_MODELS).
	TestModelUnserved = Condition{"test model not served"}
)

// The conditions of a person's Rewrite.
var (
	// RewriteInstructionsOverBound is a Rewrite whose instructions hold more characters than their
	// bound, counted as code points once the white space at both ends is trimmed.
	RewriteInstructionsOverBound = Condition{"rewrite instructions over their bound"}
	// RewriteBodyGiven is a Rewrite with no instructions, POST /asks/{id}/rewrites, sent a body that
	// holds anything: the route takes none.
	RewriteBodyGiven = Condition{"rewrite body given"}
)

// The conditions of a person's Define and of the words a person asked about.
var (
	// DefinitionInvalid is a Define body no definition can be made of: no words, too many
	// selections or one too long, neither or both of an ask and a document, an id of neither, a
	// document that holds no words of an issue or a project, or a version with an ask that is no
	// decision block's.
	DefinitionInvalid = Condition{"definition input invalid"}
	// DefinitionMissing is a definition's {id} (GET /api/v2/definitions/{id}) that names none of
	// the caller's own definitions: another person's reads as none.
	DefinitionMissing = Condition{"definition missing"}
	// DefinedAskMissing and DefinedDocumentMissing are the ask or the document a Define body
	// names (ask_id, document) that Dispatch does not hold.
	DefinedAskMissing      = Condition{"ask of a definition missing"}
	DefinedDocumentMissing = Condition{"document of a definition missing"}
	// ReaderUnnamed is a read of a reader's words that names no reader (GET /api/v2/words with
	// no reader).
	ReaderUnnamed = Condition{"reader unnamed"}
	// ReaderWordsOfAnotherPerson is a person signed in at a browser who reads the recorded words
	// of another person.
	ReaderWordsOfAnotherPerson = Condition{"reader words of another person"}
	// RecoveryOfALaterBuild is a repeat of a keyed message write or broadcast whose recovery point
	// names a post a later build wrote with no message side.
	RecoveryOfALaterBuild = Condition{"recovery point of a later build"}
	// PostOfALaterBuild is a session's take or answer of a direct post that a later build wrote as
	// a comment with no issue and no document, which this build holds as no message.
	PostOfALaterBuild = Condition{"direct post of a later build"}
)

// The conditions of who may see a project and who changes that: a project's access record, the
// deployment's members, the secrets broker's access answers, and the projects a personal token
// lists.
var (
	// AccessInputInvalid is an access write naming neither an owner nor a visibility, a visibility
	// that is neither public nor private, or a person by no email.
	AccessInputInvalid = Condition{"project access input invalid"}
	// AccessNotOwned is an access write by a caller who is neither an administrator nor the
	// project's owner, each a full member.
	AccessNotOwned = Condition{"project access written by neither its owner nor an administrator"}
	// AccessOwnerNotAllowed is a transfer to an owner who is no full member who has signed in.
	AccessOwnerNotAllowed = Condition{"new project owner no full member"}
	// DefaultAssigneeNotOwner is a project create, of a key no project holds, whose default assignee,
	// who becomes its owner, is no full member who has signed in: a login nobody has signed in with
	// and a restricted member's are one condition, whose one answer does not tell them apart (GET
	// /api/v1/users, which lists everyone who has signed in, does).
	DefaultAssigneeNotOwner = Condition{"default assignee no full member who has signed in"}
	// AccessListAtCapacity is a person added to an access list that names its most already.
	AccessListAtCapacity = Condition{"project access list full"}
	// MachineApprovalPending is a removal that owes a person's machine logins a revocation while an
	// approval of theirs is being relayed to the secrets broker.
	MachineApprovalPending = Condition{"machine login approval in flight during an access removal"}
	// AdminMissing is a member route called by a person who is no administrator.
	AdminMissing = Condition{"caller no administrator"}
	// MemberInputInvalid is a member write naming a person by no email, or a kind that is neither
	// full nor restricted.
	MemberInputInvalid = Condition{"member input invalid"}
	// MemberUnknown is a member write naming an email nobody has signed in with.
	MemberUnknown = Condition{"member nobody signed in as"}
	// MemberStillOwns is a person made restricted while they own a project or an access group.
	MemberStillOwns = Condition{"member still owns a project or a group"}
	// AccessAccountMissing is an access answer read by a caller that is no verified service
	// account DISPATCH_ACCESS_ACCOUNTS names.
	AccessAccountMissing   = Condition{"caller no access account"}
	PrivacyStoreMissing    = Condition{"caller is not a listed privacy store or does not represent the named store"}
	PrivacyRevisionNotOpen = Condition{"revision is not the project's open privacy preparation"}
	// AccessPersonMissing is a read of a person's access answer that names no person.
	AccessPersonMissing = Condition{"access answer names no person"}
	// TokenProjectsInvalid is a personal token's list of projects past its bound, naming a project
	// the minting credential does not see, or on a read-only token.
	TokenProjectsInvalid = Condition{"token projects invalid"}
	// TokenProjectsMissing is a restricted member's personal token that lists no project.
	TokenProjectsMissing = Condition{"restricted member's token lists no project"}
	// PrivateSwitchOff is a switch of a project to private, refused in every release before E6b's.
	PrivateSwitchOff = Condition{"switch to private not available"}
	// RestrictedMemberOff is a person made a restricted member, refused in every release before
	// E6b's.
	RestrictedMemberOff = Condition{"restricted member not available"}
)

// Conditions specific to the lens write and its whole-chain read.
var (
	LensInputInvalid        = Condition{"lens input invalid"}
	LensKindMissing         = Condition{"lens kind missing"}
	LensPointerInvalid      = Condition{"lens pointer invalid"}
	LensPointerAlreadyHeld  = Condition{"lens pointer already held"}
	LensTargetGone          = Condition{"lens target gone"}
	LensVisibilityWider     = Condition{"lens visibility wider than parent"}
	LensVisibilityInvalid   = Condition{"lens visibility invalid"}
	LensReadSelectorInvalid = Condition{"lens read selector invalid"}
)
