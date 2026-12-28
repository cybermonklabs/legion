package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var (
	AcceptAlreadyAccepted      = both("ACCEPT_ALREADY_ACCEPTED", http.StatusConflict)
	AcceptFailed               = both("ACCEPT_FAILED", http.StatusConflict)
	AcceptForbidden            = both("ACCEPT_FORBIDDEN", http.StatusForbidden)
	AcceptNotAsideOrSteer      = both("ACCEPT_NOT_ASIDE_OR_STEER", http.StatusConflict)
	AcceptNotDirect            = both("ACCEPT_NOT_DIRECT", http.StatusConflict)
	AcceptNotRequestedByAuthor = both("ACCEPT_NOT_REQUESTED_BY_AUTHOR", http.StatusConflict)
	AcceptNotRequestedByPerson = both("ACCEPT_NOT_REQUESTED_BY_PERSON", http.StatusConflict)
	AcceptNotWrittenByPerson   = both("ACCEPT_NOT_WRITTEN_BY_PERSON", http.StatusConflict)
	AcceptStale                = both("ACCEPT_STALE", http.StatusConflict)
	AcceptSuperseded           = both("ACCEPT_SUPERSEDED", http.StatusConflict)
	AcceptWrittenByAgent       = both("ACCEPT_WRITTEN_BY_AGENT", http.StatusConflict)
	ActorKind                  = both("ACTOR_KIND", http.StatusBadRequest)
	ActorSessionMismatch       = both("ACTOR_SESSION_MISMATCH", http.StatusForbidden)

	AdvancesInput = both("ADVANCES_INPUT", http.StatusBadRequest)

	AdvancesRevision                   = both("ADVANCES_REVISION", http.StatusConflict)
	AgentHistoryNoAnswer               = both("AGENT_HISTORY_NO_ANSWER", http.StatusConflict)
	AgentNoAnswer                      = both("AGENT_NO_ANSWER", http.StatusConflict)
	AgentSecretsAccountTokenUnreadable = both("AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE", http.StatusInternalServerError)
	AgentSecretsUnavailable            = both("AGENT_SECRETS_UNAVAILABLE", http.StatusServiceUnavailable)
	AgentTokenInput                    = both("AGENT_TOKEN_INPUT", http.StatusBadRequest)
	AlreadyActioned                    = both("ALREADY_ACTIONED", http.StatusConflict)
	AmbiguousIssueRef                  = both("AMBIGUOUS_ISSUE_REF", http.StatusBadRequest)
	// AnchorMissing refuses a browser's mark_id that docs.Service.VerifyMark cannot find.
	// See docs.Service.sweepUnrecordedMarks for when settlement removes unrecorded marks.
	AnchorMissing = both("ANCHOR_MISSING", http.StatusConflict)

	AnchorOrphaned = both("ANCHOR_ORPHANED", http.StatusConflict)

	AnsweredAskKept      = both("ANSWERED_ASK_KEPT", http.StatusConflict)
	ApprovalWaitsOnHuman = both("APPROVAL_WAITS_ON_HUMAN", http.StatusConflict)
	ApproverMeOnly       = both("APPROVER_ME_ONLY", http.StatusBadRequest)
	ArtifactAgentOwned   = both("ARTIFACT_AGENT_OWNED", http.StatusBadRequest)
	// ArtifactDeleted must carry Cache-Control: no-store because a browser may cache a 410
	// without an explicit cache header.
	ArtifactDeleted = both("ARTIFACT_DELETED", http.StatusGone)

	ArtifactInput        = both("ARTIFACT_INPUT", http.StatusBadRequest)
	ArtifactKindMismatch = both("ARTIFACT_KIND_MISMATCH", http.StatusBadRequest)
	ArtifactLinked       = both("ARTIFACT_LINKED", http.StatusBadRequest)
	ArtifactNameTaken    = both("ARTIFACT_NAME_TAKEN", http.StatusConflict)

	ArtifactNotFound = both("ARTIFACT_NOT_FOUND", http.StatusNotFound)

	ArtifactNotUntouched = both("ARTIFACT_NOT_UNTOUCHED", http.StatusConflict)
	ArtifactPrimary      = both("ARTIFACT_PRIMARY", http.StatusBadRequest)

	ArtifactProjectDocument        = both("ARTIFACT_PROJECT_DOCUMENT", http.StatusBadRequest)
	ArtifactReferenceAmbiguous     = both("ARTIFACT_REFERENCE_AMBIGUOUS", http.StatusBadRequest)
	ArtifactRoleName               = both("ARTIFACT_ROLE_NAME", http.StatusBadRequest)
	AskAnswerChanged               = both("ASK_ANSWER_CHANGED", http.StatusConflict)
	AskAnswered                    = both("ASK_ANSWERED", http.StatusConflict)
	AskApprovalReview              = both("ASK_APPROVAL_REVIEW", http.StatusConflict)
	AskBlockText                   = both("ASK_BLOCK_TEXT", http.StatusBadRequest)
	AskEdited                      = both("ASK_EDITED", http.StatusConflict)
	AskIDInput                     = both("ASK_ID_INPUT", http.StatusBadRequest)
	AskKindFixed                   = both("ASK_KIND_FIXED", http.StatusConflict)
	AskKindInput                   = both("ASK_KIND_INPUT", http.StatusBadRequest)
	AskNotDeclinable               = both("ASK_NOT_DECLINABLE", http.StatusConflict)
	AskNotOpen                     = both("ASK_NOT_OPEN", http.StatusConflict)
	AskResolved                    = both("ASK_RESOLVED", http.StatusConflict)
	AskRevisionRequired            = both("ASK_REVISION_REQUIRED", http.StatusBadRequest)
	AskStateInvalid                = both("ASK_STATE_INVALID", http.StatusInternalServerError)
	AssigneeNotAllowed             = both("ASSIGNEE_NOT_ALLOWED", http.StatusBadRequest)
	AuthorSessionOrProjectConflict = both("AUTHOR_SESSION_OR_PROJECT_CONFLICT", http.StatusBadRequest)
	AuthorSessionOrProjectRequired = both("AUTHOR_SESSION_OR_PROJECT_REQUIRED", http.StatusBadRequest)
	// BlockIndexOwed's Retry-After is the reconciliation period, not an indexing deadline.
	// Retry a keyed refusal as a new request under a new key; the old key replays its refusal.
	BlockIndexOwed    = both("BLOCK_INDEX_OWED", http.StatusConflict)
	BlockedByInput    = both("BLOCKED_BY_INPUT", http.StatusBadRequest)
	BroadcastEmpty    = both("BROADCAST_EMPTY", http.StatusBadRequest)
	BroadcastInput    = both("BROADCAST_INPUT", http.StatusBadRequest)
	BroadcastNotFound = both("BROADCAST_NOT_FOUND", http.StatusNotFound)

	BrokerTokenKeyMismatch = both("BROKER_TOKEN_KEY_MISMATCH", http.StatusUnauthorized)
	BrokerTokenNotASession = both("BROKER_TOKEN_NOT_A_SESSION", http.StatusUnauthorized)

	BrokerTokenNotActive = both("BROKER_TOKEN_NOT_ACTIVE", http.StatusUnauthorized)

	BrokerTokenProofInvalid = both("BROKER_TOKEN_PROOF_INVALID", http.StatusUnauthorized)
	// BrokerTokenRateLimited asks the caller to wait for Retry-After before trying again.
	BrokerTokenRateLimited = both("BROKER_TOKEN_RATE_LIMITED", http.StatusTooManyRequests)

	BrokerUnavailable           = both("BROKER_UNAVAILABLE", http.StatusServiceUnavailable)
	CheckAmbiguous              = both("CHECK_AMBIGUOUS", http.StatusConflict)
	CheckContended              = both("CHECK_CONTENDED", http.StatusConflict)
	CarrySourceHasNoPass        = both("CARRY_SOURCE_HAS_NO_PASS", http.StatusConflict)
	CarrySourceNotInPullRequest = both("CARRY_SOURCE_NOT_IN_PULL_REQUEST", http.StatusConflict)
	CheckCannotBeCarried        = both("CHECK_CANNOT_BE_CARRIED", http.StatusConflict)
	CheckProvedByCI             = both("CHECK_PROVED_BY_CI", http.StatusConflict)
	ClaimContended              = both("CLAIM_CONTENDED", http.StatusConflict)
	CommentIDInput              = both("COMMENT_ID_INPUT", http.StatusBadRequest)
	CommentNotFound             = both("COMMENT_NOT_FOUND", http.StatusNotFound)
	ComponentsInput             = both("COMPONENTS_INPUT", http.StatusBadRequest)
	DatabaseUnavailable         = both("DATABASE_UNAVAILABLE", http.StatusServiceUnavailable)
	DecisionBlockInBody         = both("DECISION_BLOCK_IN_BODY", http.StatusBadRequest)
	DecisionChanged             = both("DECISION_CHANGED", http.StatusConflict)

	DecisionsAreNodes      = both("DECISIONS_ARE_NODES", http.StatusConflict)
	DeleteContended        = both("DELETE_CONTENDED", http.StatusConflict)
	DeliveryNotConfigured  = both("DELIVERY_NOT_CONFIGURED", http.StatusNotFound)
	DeliverySettingsAccess = both("DELIVERY_SETTINGS_ACCESS", http.StatusConflict)
	DeliverySettingsInput  = both("DELIVERY_SETTINGS_INPUT", http.StatusBadRequest)
	DeployCommitUnknown    = both("DEPLOY_COMMIT_UNKNOWN", http.StatusBadRequest)
	DeployInput            = both("DEPLOY_INPUT", http.StatusBadRequest)
	DeployNotNewest        = both("DEPLOY_NOT_NEWEST", http.StatusConflict)
	DeploysOnlyToken       = both("DEPLOYS_ONLY_TOKEN", http.StatusForbidden)
	// DocNewerContent can come from a newer build serving the same database during a release. Retry
	// in one minute, a keyed write under a new key, or after a rollback serve a build that knows the
	// element; replacing or rebuilding the document would lose the unknown element. A document that
	// also holds a known element in a broken shape can answer [DocSchema] instead, whose repair
	// deletes the unknown element.
	DocNewerContent = both("DOC_NEWER_CONTENT", http.StatusConflict)
	// DocServiceUnavailable usually calls for a retry, not the destructive rebuild used for
	// [DocumentUnloadable].
	DocServiceUnavailable = both("DOC_SERVICE_UNAVAILABLE", http.StatusServiceUnavailable)

	DocumentDeletedSinceRead = both("DOCUMENT_DELETED_SINCE_READ", http.StatusConflict)

	DocumentLive = both("DOCUMENT_LIVE", http.StatusConflict)

	DocumentLoads = both("DOCUMENT_LOADS", http.StatusConflict)

	DocumentRetired = both("DOCUMENT_RETIRED", http.StatusConflict)
	// DocumentUnloadable can often be repaired from the latest saved version, but that discards every
	// later edit; a person decides whether to rebuild.
	DocumentUnloadable = both("DOCUMENT_UNLOADABLE", http.StatusConflict)

	DueDateInput  = both("DUE_DATE_INPUT", http.StatusBadRequest)
	DurationInput = both("DURATION_INPUT", http.StatusBadRequest)

	EarlierPageRefused         = both("EARLIER_PAGE_REFUSED", http.StatusConflict)
	EditLostToConcurrentChange = both("EDIT_LOST_TO_CONCURRENT_CHANGE", http.StatusConflict)
	EditQueueFull              = both("EDIT_QUEUE_FULL", http.StatusTooManyRequests)
	EnvoyRefilling             = both("ENVOY_REFILLING", http.StatusServiceUnavailable)
	EnvoyUnavailable           = both("ENVOY_UNAVAILABLE", http.StatusServiceUnavailable)
	EnvoyUnsubscribeFailed     = both("ENVOY_UNSUBSCRIBE_FAILED", http.StatusBadGateway)
	ExcludeIssueInput          = both("EXCLUDE_ISSUE_INPUT", http.StatusBadRequest)
	ExternalLinkTaken          = both("EXTERNAL_LINK_TAKEN", http.StatusConflict)
	ExternalProjectMismatch    = both("EXTERNAL_PROJECT_MISMATCH", http.StatusBadRequest)
	FeatureOff                 = both("FEATURE_OFF", http.StatusNotFound)
	FileMissing                = both("FILE_MISSING", http.StatusInternalServerError)
	// FindCrossesSpan protects formatting and links from an edit that would change more than its
	// find names. If find spells a link's markup and removes that link whole, give its current URL
	// and title in find because another writer may have changed them. Replace a bare address whole
	// so its text cannot disagree with its target. Move boundary spaces out of bold or italic spans
	// when Markdown cannot represent the remainder.
	FindCrossesSpan       = both("FIND_CROSSES_SPAN", http.StatusBadRequest)
	FollowerForbidden     = both("FOLLOWER_FORBIDDEN", http.StatusForbidden)
	FollowerInput         = both("FOLLOWER_INPUT", http.StatusBadRequest)
	FollowerNotFound      = both("FOLLOWER_NOT_FOUND", http.StatusNotFound)
	ForeignChildOpen      = both("FOREIGN_CHILD_OPEN", http.StatusConflict)
	FrameInput            = both("FRAME_INPUT", http.StatusBadRequest)
	GitHubAppUnconfigured = both("GITHUB_APP_UNCONFIGURED", http.StatusServiceUnavailable)
	GitHubUnreadable      = both("GITHUB_UNREADABLE", http.StatusBadGateway)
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
	HandoffForbidden     = both("HANDOFF_FORBIDDEN", http.StatusForbidden)
	HandoffIDInput       = both("HANDOFF_ID_INPUT", http.StatusBadRequest)
	HandoffInput         = both("HANDOFF_INPUT", http.StatusBadRequest)
	HandoffNotFound      = both("HANDOFF_NOT_FOUND", http.StatusNotFound)
	// InsertDoesNotFit may require reading again after the document settles its block IDs:
	// an anchor cannot safely name a block with no ID or an ID shared by two blocks.
	InsertDoesNotFit = both("INSERT_DOES_NOT_FIT", http.StatusBadRequest)
	// InternalError avoids a selector named Internal: the leak guard's private-host rule
	// (.github/private-names.toml, private_host_rule) reads that selector followed by a method
	// call as a host under the internal domain and refuses the push.
	InternalError   = both("INTERNAL", http.StatusInternalServerError)
	InvalidAdvances = both("INVALID_ADVANCES", http.StatusBadRequest)
	InvalidAnchor   = both("INVALID_ANCHOR", http.StatusBadRequest)
	InvalidAnswer   = both("INVALID_ANSWER", http.StatusBadRequest)
	InvalidArtifact = both("INVALID_ARTIFACT", http.StatusBadRequest)
	InvalidAsk      = both("INVALID_ASK", http.StatusBadRequest)

	InvalidAskBlock  = both("INVALID_ASK_BLOCK", http.StatusBadRequest)
	InvalidAskState  = both("INVALID_ASK_STATE", http.StatusBadRequest)
	InvalidAskThread = both("INVALID_ASK_THREAD", http.StatusBadRequest)
	InvalidAuthor    = both("INVALID_AUTHOR", http.StatusBadRequest)
	InvalidBody      = both("INVALID_BODY", http.StatusBadRequest)

	InvalidCheckBranches = both("INVALID_CHECK_BRANCHES", http.StatusBadRequest)
	// InvalidCICheck caused by a recorded result other than ci_absent needs a new block ID:
	// the result belongs to the old check, so delete the old block.
	InvalidCICheck      = both("INVALID_CI_CHECK", http.StatusBadRequest)
	InvalidClosedBefore = both("INVALID_CLOSED_BEFORE", http.StatusBadRequest)
	InvalidClosedSince  = both("INVALID_CLOSED_SINCE", http.StatusBadRequest)
	InvalidClosedWindow = both("INVALID_CLOSED_WINDOW", http.StatusBadRequest)
	InvalidComment      = both("INVALID_COMMENT", http.StatusBadRequest)
	InvalidDecision     = both("INVALID_DECISION", http.StatusBadRequest)
	InvalidIssue        = both("INVALID_ISSUE", http.StatusBadRequest)
	InvalidIssueRef     = both("INVALID_ISSUE_REF", http.StatusBadRequest)
	InvalidJSON         = both("INVALID_JSON", http.StatusBadRequest)
	InterruptInput      = both("INTERRUPT_INPUT", http.StatusBadRequest)
	InvalidKeep         = both("INVALID_KEEP", http.StatusBadRequest)
	InvalidKeywordsOnly = both("INVALID_KEYWORDS_ONLY", http.StatusBadRequest)

	InvalidKind = both("INVALID_KIND", http.StatusBadRequest)

	InvalidLimit = both("INVALID_LIMIT", http.StatusBadRequest)
	// InvalidMarkdown can result from an unescaped pipe inside a table cell's code or link,
	// because Markdown reads it as a cell boundary.
	// If an upload moves an open anchor's only quote into a place that cannot hold its mark,
	// move the text out or resolve the anchor before uploading.
	InvalidMarkdown      = both("INVALID_MARKDOWN", http.StatusBadRequest)
	InvalidMessage       = both("INVALID_MESSAGE", http.StatusBadRequest)
	InvalidNumberProject = both("INVALID_NUMBER_PROJECT", http.StatusBadRequest)

	InvalidOffset = both("INVALID_OFFSET", http.StatusBadRequest)

	InvalidOp           = both("INVALID_OP", http.StatusBadRequest)
	InvalidPrecondition = both("INVALID_PRECONDITION", http.StatusBadRequest)
	InvalidPriority     = both("INVALID_PRIORITY", http.StatusBadRequest)
	InvalidProject      = both("INVALID_PROJECT", http.StatusBadRequest)

	InvalidQuery       = both("INVALID_QUERY", http.StatusBadRequest)
	InvalidReference   = both("INVALID_REFERENCE", http.StatusBadRequest)
	InvalidRepository  = both("INVALID_REPOSITORY", http.StatusBadRequest)
	InvalidResolution  = both("INVALID_RESOLUTION", http.StatusBadRequest)
	InvalidReview      = both("INVALID_REVIEW", http.StatusBadRequest)
	InvalidRoleHolder  = both("INVALID_ROLE_HOLDER", http.StatusBadRequest)
	InvalidRouteStatus = both("INVALID_ROUTE_STATUS", http.StatusBadRequest)
	// InvalidSessionID prevents an agent artifact owner that no reference could name.
	InvalidSessionID    = both("INVALID_SESSION_ID", http.StatusBadRequest)
	InvalidSince        = both("INVALID_SINCE", http.StatusBadRequest)
	InvalidState        = both("INVALID_STATE", http.StatusBadRequest)
	InvalidStatus       = both("INVALID_STATUS", http.StatusBadRequest)
	InvalidSuggestion   = both("INVALID_SUGGESTION", http.StatusBadRequest)
	InvalidUpdatedSince = both("INVALID_UPDATED_SINCE", http.StatusBadRequest)
	InvalidURL          = both("INVALID_URL", http.StatusBadRequest)
	// InvalidUTF8 protects PostgreSQL text, which cannot store invalid UTF-8.
	// JSON decoding replaces invalid UTF-8 with U+FFFD instead.
	InvalidUTF8    = both("INVALID_UTF8", http.StatusBadRequest)
	InvalidVersion = both("INVALID_VERSION", http.StatusBadRequest)
	IssueChanged   = both("ISSUE_CHANGED", http.StatusConflict)
	IssueClaimed   = both("ISSUE_CLAIMED", http.StatusConflict)
	IssueClosed    = both("ISSUE_CLOSED", http.StatusConflict)

	IssueChecksNotPassing = both("ISSUE_CHECKS_NOT_PASSING", http.StatusConflict)
	// IssueChecksUnreadable asks the client to retry when failed reads are the only reason to refuse the close.
	IssueChecksUnreadable = both("ISSUE_CHECKS_UNREADABLE", http.StatusServiceUnavailable)
	// IssueChecksChanged asks for a retry when the stored inputs to the close keep changing.
	IssueChecksChanged = both("ISSUE_CHECKS_CHANGED", http.StatusServiceUnavailable)
	// IssueCloseBasisChanged asks the caller to save a change of comparison basis separately.
	IssueCloseBasisChanged = both("ISSUE_CLOSE_BASIS_CHANGED", http.StatusConflict)

	IssueNotFound = both("ISSUE_NOT_FOUND", http.StatusNotFound)

	IssueCreateScopeRequired = both("ISSUE_CREATE_SCOPE_REQUIRED", http.StatusForbidden)
	JSONContentType          = both("JSON_CONTENT_TYPE", http.StatusUnsupportedMediaType)
	KeyNotReceiving          = both("KEY_NOT_RECEIVING", http.StatusNotFound)
	LabelsInput              = both("LABELS_INPUT", http.StatusBadRequest)
	LegionLabelNotPermitted  = both("LEGION_LABEL_NOT_PERMITTED", http.StatusForbidden)
	LegionNotConfigured      = both("LEGION_NOT_CONFIGURED", http.StatusNotFound)
	LegionSettingInput       = both("LEGION_SETTING_INPUT", http.StatusBadRequest)
	MentionInput             = both("MENTION_INPUT", http.StatusBadRequest)
	MessageIDInput           = both("MESSAGE_ID_INPUT", http.StatusBadRequest)
	MessageInput             = both("MESSAGE_INPUT", http.StatusBadRequest)
	MessageNotFound          = both("MESSAGE_NOT_FOUND", http.StatusNotFound)
	MessageTargetChanged     = both("MESSAGE_TARGET_CHANGED", http.StatusConflict)
	NearCopyCheckIDInput     = both("NEAR_COPY_CHECK_ID_INPUT", http.StatusBadRequest)
	NearCopyCheckNotFound    = both("NEAR_COPY_CHECK_NOT_FOUND", http.StatusNotFound)
	NeedsInput               = both("NEEDS_INPUT", http.StatusBadRequest)

	NegativeControlRequired = both("NEGATIVE_CONTROL_REQUIRED", http.StatusBadRequest)
	NotAnIssueMessage       = both("NOT_AN_ISSUE_MESSAGE", http.StatusConflict)
	NotAnswerer             = both("NOT_ANSWERER", http.StatusForbidden)

	NotAuthor   = both("NOT_AUTHOR", http.StatusForbidden)
	NotDocument = both("NOT_DOCUMENT", http.StatusBadRequest)

	NotFound               = both("NOT_FOUND", http.StatusNotFound)
	NotPlanDocument        = both("NOT_PLAN_DOCUMENT", http.StatusConflict)
	NotRemovable           = both("NOT_REMOVABLE", http.StatusConflict)
	NotSpecDocument        = both("NOT_SPEC_DOCUMENT", http.StatusConflict)
	NoVerificationDocument = both("NO_VERIFICATION_DOCUMENT", http.StatusConflict)
	NoVersion              = both("NO_VERSION", http.StatusConflict)
	// NULCharacter protects PostgreSQL text and jsonb, which cannot store U+0000.
	// In a live document's text, reads and saved versions replace it with U+FFFD, as CommonMark does.
	NULCharacter          = both("NUL_CHARACTER", http.StatusBadRequest)
	OAuthScopeRequired    = both("OAUTH_SCOPE_REQUIRED", http.StatusForbidden)
	OIDCIssuerUnavailable = both("OIDC_ISSUER_UNAVAILABLE", http.StatusServiceUnavailable)
	OIDCTokenInvalid      = both("OIDC_TOKEN_INVALID", http.StatusUnauthorized)
	OwnerInvalid          = both("OWNER_INVALID", http.StatusBadRequest)
	// ParentContended refuses a write to an issue whose parent, or an issue above or below it,
	// changed at every lock attempt. The Legion daemon retries a status write it refuses rather
	// than dropping it (packages/daemon/internal/dispatch/types.go, ParentContended, which
	// PermanentRefusal reads), so the two spellings change together: each Go module holds its own.
	ParentContended         = both("PARENT_CONTENDED", http.StatusConflict)
	ParentStatusConflict    = both("PARENT_STATUS_CONFLICT", http.StatusConflict)
	StatusChangeInput       = both("STATUS_CHANGE_INPUT", http.StatusBadRequest)
	StatusWriteInput        = both("STATUS_WRITE_INPUT", http.StatusBadRequest)
	StatusWriteNotPermitted = both("STATUS_WRITE_NOT_PERMITTED", http.StatusForbidden)

	BrowserSignInRequired    = both("BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden)
	PushOff                  = both("PUSH_OFF", http.StatusNotFound)
	PushEndpointRefused      = both("PUSH_ENDPOINT_REFUSED", http.StatusBadRequest)
	PushSubscriptionNotFound = both("PUSH_SUBSCRIPTION_NOT_FOUND", http.StatusNotFound)
	PauseArmed               = both("PAUSE_ARMED", http.StatusConflict)
	PauseNotArmed            = both("PAUSE_NOT_ARMED", http.StatusNotFound)
	PausePointInput          = both("PAUSE_POINT_INPUT", http.StatusBadRequest)
	PlanApprovedByReview     = both("PLAN_APPROVED_BY_REVIEW", http.StatusConflict)

	PodViewUnavailable = both("POD_VIEW_UNAVAILABLE", http.StatusServiceUnavailable)
	PossibleDuplicate  = both("POSSIBLE_DUPLICATE", http.StatusConflict)
	PostDeleted        = both("POST_DELETED", http.StatusConflict)
	// PreconditionFailed on a comment body requires a fresh GET /api/v2/comments/{id}/body
	// before saving again, so a stale editor does not overwrite another save.
	PreconditionFailed = both("PRECONDITION_FAILED", http.StatusConflict)
	// WriteIDTaken refuses a marked status write (POST /api/v2/issues/{key}/status-writes) whose
	// write_id an event already carries, on that issue or another: Dispatch stores a given UUID on
	// at most one event (event_write_ids), so the write writes nothing. The Legion daemon names it
	// too (packages/daemon/internal/dispatch/types.go, WriteIDTaken) and reads the issue's log for
	// the event that carries its UUID, so the two spellings change together: each Go module holds
	// its own.
	WriteIDTaken = both("WRITE_ID_TAKEN", http.StatusConflict)
	// PriorityChanged refuses a patch whose expected title or description is not the one the
	// priority stores now: somebody else wrote it after the writer's edit began, and the patch
	// would write over that change unseen (the api package's priorityChangedRefusal).
	PriorityChanged = both("PRIORITY_CHANGED", http.StatusConflict)
	// PriorityExists refuses a create of an id the store already holds, as a project create
	// refuses a key it holds (ProjectExists): a second create would write its own history over
	// the first write's.
	PriorityExists = both("PRIORITY_EXISTS", http.StatusConflict)

	PriorityInput = both("PRIORITY_INPUT", http.StatusBadRequest)

	PriorityNotFound = both("PRIORITY_NOT_FOUND", http.StatusNotFound)
	ProjectExists    = both("PROJECT_EXISTS", http.StatusConflict)
	ProjectNotFound  = both("PROJECT_NOT_FOUND", http.StatusNotFound)

	ProjectScope = both("PROJECT_SCOPE", http.StatusForbidden)

	ProjectScopeDeployment = both("PROJECT_SCOPE_DEPLOYMENT", http.StatusForbidden)

	RestrictedMember = both("RESTRICTED_MEMBER", http.StatusForbidden)
	// ProofStoreUnavailable is Dispatch's own DPoP proof store (dpopreplay.DPoPProofs) failing to
	// record a broker token's proof, or not answering within its bound: the request was never
	// judged and nothing ran, so it is a 503 that asks the caller to come back, and it names the
	// proof store rather than the secrets broker, whose answer about the token was already in
	// hand (brokerTokenActor).
	ProofStoreUnavailable = both("PROOF_STORE_UNAVAILABLE", http.StatusServiceUnavailable)

	QueuedOnBus = both("QUEUED_ON_BUS", http.StatusNotFound)
	// RankContended refuses a board move with nothing applied: one between equal neighbours while
	// a live process of an earlier release serves (boardrank.ProbeOlderRelease), or any move whose
	// placement changed three times under it. The caller can retry.
	RankContended = both("RANK_CONTENDED", http.StatusConflict)

	RankInput         = both("RANK_INPUT", http.StatusBadRequest)
	ReasonRequired    = both("REASON_REQUIRED", http.StatusBadRequest)
	ReferencesTimeout = both("REFERENCES_TIMEOUT", http.StatusServiceUnavailable)
	// ReplaceFields requires an explicit with, since omitting it would silently delete the
	// matched text; with: "" deletes it deliberately.
	ReplaceFields         = both("REPLACE_FIELDS", http.StatusBadRequest)
	ReplyForbidden        = both("REPLY_FORBIDDEN", http.StatusForbidden)
	RequestBodyUnreadable = both("REQUEST_BODY_UNREADABLE", http.StatusBadRequest)
	RequestTooLarge       = both("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge)
	TreeNodeTooLarge      = v2Only("TREE_NODE_TOO_LARGE", http.StatusRequestEntityTooLarge)
	// RestoreNotAvailable refuses every restore of a document, of a deleted one and of a live one
	// alike, with nothing written, while the restore is withheld: a page of the release before the
	// delete mark still holding edits typed before a delete would send them into the restored
	// document (restoreArtifact).
	RestoreNotAvailable = both("RESTORE_NOT_AVAILABLE", http.StatusConflict)
	ResultCommitUnknown = both("RESULT_COMMIT_UNKNOWN", http.StatusBadRequest)
	ResultContradicts   = both("RESULT_CONTRADICTS", http.StatusBadRequest)
	ResultIDInput       = both("RESULT_ID_INPUT", http.StatusBadRequest)
	ResultInput         = both("RESULT_INPUT", http.StatusBadRequest)
	ResultNotFound      = both("RESULT_NOT_FOUND", http.StatusNotFound)
	ResultRetracted     = both("RESULT_RETRACTED", http.StatusConflict)

	ResultsOnlyToken         = both("RESULTS_ONLY_TOKEN", http.StatusForbidden)
	RetractionForbidden      = both("RETRACTION_FORBIDDEN", http.StatusForbidden)
	RetractionInput          = both("RETRACTION_INPUT", http.StatusBadRequest)
	ReviewVersionMoved       = both("REVIEW_VERSION_MOVED", http.StatusConflict)
	RoleHolderForbidden      = both("ROLE_HOLDER_FORBIDDEN", http.StatusForbidden)
	RoleHolderNotProven      = both("ROLE_HOLDER_NOT_PROVEN", http.StatusForbidden)
	RouteChanged             = both("ROUTE_CHANGED", http.StatusConflict)
	RouteInvalid             = both("ROUTE_INVALID", http.StatusBadRequest)
	SearchCoverageFoldBehind = both("SEARCH_COVERAGE_FOLD_BEHIND", http.StatusServiceUnavailable)
	SearchCoverageTimeout    = both("SEARCH_COVERAGE_TIMEOUT", http.StatusServiceUnavailable)
	SearchBusy               = both("SEARCH_BUSY", http.StatusServiceUnavailable)
	SearchTimeout            = both("SEARCH_TIMEOUT", http.StatusServiceUnavailable)
	SessionIDInput           = both("SESSION_ID_INPUT", http.StatusBadRequest)
	SessionRequired          = both("SESSION_REQUIRED", http.StatusBadRequest)

	SessionScope    = both("SESSION_SCOPE", http.StatusForbidden)
	ShuttingDown    = both("SHUTTING_DOWN", http.StatusServiceUnavailable)
	SlowWriteCutOff = both("SLOW_WRITE_CUT_OFF", http.StatusServiceUnavailable)
	SnoozeInput     = both("SNOOZE_INPUT", http.StatusBadRequest)
	SourceAccess    = both("SOURCE_ACCESS", http.StatusConflict)
	SourceInput     = both("SOURCE_INPUT", http.StatusBadRequest)
	SourceNotFound  = both("SOURCE_NOT_FOUND", http.StatusNotFound)

	SpecForm           = both("SPEC_FORM", http.StatusConflict)
	StateStale         = both("STATE_STALE", http.StatusConflict)
	StreamUnavailable  = both("STREAM_UNAVAILABLE", http.StatusServiceUnavailable)
	SubscriberNotFound = both("SUBSCRIBER_NOT_FOUND", http.StatusNotFound)
	SummaryInput       = both("SUMMARY_INPUT", http.StatusBadRequest)

	TableWidth = both("TABLE_WIDTH", http.StatusBadRequest)
	// TargetAmbiguous omits candidate ranges for a reply quote because a position inside one
	// block gives the reply's writer no useful address.
	TargetAmbiguous = both("TARGET_AMBIGUOUS", http.StatusConflict)

	TargetNotFound = both("TARGET_NOT_FOUND", http.StatusNotFound)

	TargetSpansBlocks = both("TARGET_SPANS_BLOCKS", http.StatusBadRequest)
	TestHookFailed    = both("TEST_HOOK_FAILED", http.StatusInternalServerError)
	TestHooksOff      = both("TEST_HOOKS_OFF", http.StatusNotFound)
	NothingToAge      = both("NOTHING_TO_AGE", http.StatusNotFound)
	ThreadForbidden   = both("THREAD_FORBIDDEN", http.StatusForbidden)
	ThreadIDInput     = both("THREAD_ID_INPUT", http.StatusBadRequest)
	TokenIDInput      = both("TOKEN_ID_INPUT", http.StatusBadRequest)
	TokenExpired      = both("TOKEN_EXPIRED", http.StatusUnauthorized)
	TokenRevoked      = both("TOKEN_REVOKED", http.StatusUnauthorized)
	TokenScopesInput  = both("TOKEN_SCOPES_INPUT", http.StatusBadRequest)
	// TransactionOutcomeUnknown is a write whose bound of one server transaction ended while its
	// COMMIT ran, so it may stand: a read shows whether it does.
	TransactionOutcomeUnknown = both("TRANSACTION_OUTCOME_UNKNOWN", http.StatusServiceUnavailable)

	TransactionTimeout = both("TRANSACTION_TIMEOUT", http.StatusServiceUnavailable)
	TurnRequiresAsk    = both("TURN_REQUIRES_ASK", http.StatusBadRequest)
	Unauthorized       = both("UNAUTHORIZED", http.StatusUnauthorized)
	UnknownCheck       = both("UNKNOWN_CHECK", http.StatusBadRequest)

	VersionNotFound  = both("VERSION_NOT_FOUND", http.StatusNotFound)
	WaitInput        = both("WAIT_INPUT", http.StatusBadRequest)
	WebBuildRequired = both("WEB_BUILD_REQUIRED", http.StatusBadRequest)
)

var (
	// SearchRecordNotFound can precede the search record's commit; retry the opened hit once
	// after a second with a new Idempotency-Key.
	SearchRecordNotFound = both("SEARCH_RECORD_NOT_FOUND", http.StatusNotFound)
	SearchRecordNotYours = both("SEARCH_RECORD_NOT_YOURS", http.StatusForbidden)

	OpenedHitNotAtRank = both("OPENED_HIT_NOT_AT_RANK", http.StatusConflict)

	SearchRecordsWindowOver24Hours = both("SEARCH_RECORDS_WINDOW_OVER_24_HOURS", http.StatusBadRequest)

	// AuthorNamesNobody rejects a shared bearer for author-only content because two holders
	// of that credential cannot be distinguished.
	AuthorNamesNobody = both("AUTHOR_NAMES_NOBODY", http.StatusForbidden)

	InvalidAttributeValue = both("INVALID_ATTRIBUTE_VALUE", http.StatusBadRequest)

	InvalidPointer = both("INVALID_POINTER", http.StatusBadRequest)
	// PointerAlreadyAsserted must reveal nothing beneath a lens the caller may not see.
	PointerAlreadyAsserted = both("POINTER_ALREADY_ASSERTED", http.StatusConflict)
	SupertagNotHeld        = both("SUPERTAG_NOT_HELD", http.StatusConflict)
	// VisibilityNotAdmitted keeps author-only nodes out of kinds whose readers do not all
	// enforce the author predicate.
	VisibilityNotAdmitted = both("VISIBILITY_NOT_ADMITTED", http.StatusBadRequest)

	VisibilityWiderThanParent = both("VISIBILITY_WIDER_THAN_PARENT", http.StatusBadRequest)
)

var (
	KeyReused    = both(contracts.IdempotencyKeyReused, http.StatusUnprocessableEntity)
	KeyInFlight  = both(contracts.IdempotencyKeyInFlight, http.StatusConflict)
	KeyCommitted = both(contracts.IdempotencyKeyCommitted, http.StatusConflict)
	KeyInvalid   = both(contracts.IdempotencyKeyInvalid, http.StatusBadRequest)
	// A request-body ID whose producer holds the complete ID needs no prefix expansion.
	IDAmbiguous    = both(contracts.IDAmbiguous, http.StatusConflict)
	SignInRequired = both(contracts.DispatchSignInRequired, http.StatusForbidden)
	LoginChanged   = both(contracts.DispatchLoginChanged, http.StatusConflict)

	ReadOnlyToken = both(contracts.DispatchReadOnlyToken, http.StatusForbidden)
	// ApproveOnlyToken is checked before keyed replay so a limited token cannot receive the
	// stored answer of a request that it may not make itself.
	ApproveOnlyToken = both(contracts.DispatchApproveOnlyToken, http.StatusForbidden)

	DelegationOnlyToken = both(contracts.DispatchDelegationOnlyToken, http.StatusForbidden)
	// PersonPodToken is a decision on a person's ask, an answer, an approval, a decline, a hand-on
	// to another person or the close of another session's approval request, under a token the
	// secrets broker minted for a person's pod (model.Credential.PersonPod): the pod's agent acts
	// for its person, and the decision is that person's own, so nothing is recorded (recordAnswer,
	// recordDecline, handAskOn, recordResolution).
	PersonPodToken     = both("PERSON_POD_TOKEN", http.StatusForbidden)
	AsOfTokenNotServed = both(contracts.DispatchAsOfTokenNotServed, http.StatusForbidden)

	// AsOfNotServed refuses an as_of sent to a row that holds no history (asOfGate), or a
	// parameter that a read at a cut cannot answer (refuseParameterAtCut). A row whose query the decoder reads refuses as_of, unless it declares it,
	// as it refuses any key it does not declare (QueryKeyUnknown).
	AsOfNotServed = both(contracts.DispatchAsOfNotServed, http.StatusBadRequest)
	// CheckStatesUnsettled is a verdict that a release whose test handoff waits for check states
	// stores; no handler of this build makes it, but a replay of a stored one answers it. It is no
	// outage: use a new key to retry while the old key is retained, since replay cannot write a
	// handoff after a later settle.
	CheckStatesUnsettled = both(contracts.CheckStatesUnsettled, http.StatusServiceUnavailable)

	StepInput      = both(contracts.StepInputCode, http.StatusBadRequest)
	StepWriter     = both(contracts.StepWriterCode, http.StatusForbidden)
	StepOtherIssue = both(contracts.StepOtherIssueCode, http.StatusConflict)
	PlanInput      = both(contracts.PlanInputCode, http.StatusBadRequest)
	PlanOtherIssue = both(contracts.PlanOtherIssueCode, http.StatusConflict)

	AnswerNotKept = statusFromCall(contracts.IdempotencyAnswerNotKept)
)

var (
	NoIdentity        = both("NO_IDENTITY", http.StatusUnauthorized)
	SigninUnavailable = both("SIGNIN_UNAVAILABLE", http.StatusServiceUnavailable)
	IdentityError     = both("IDENTITY_ERROR", http.StatusInternalServerError)
)

var (
	OriginRefused = both("ORIGIN_REFUSED", http.StatusForbidden)

	HostMismatch = both("HOST_MISMATCH", http.StatusMisdirectedRequest)

	ForwardedForInvalid = both("FORWARDED_FOR_INVALID", http.StatusBadRequest)
)

var (
	RewriteNoModel = both("REWRITE_NO_MODEL", http.StatusServiceUnavailable)
	DefineNoModel  = both("DEFINE_NO_MODEL", http.StatusServiceUnavailable)

	RewriteInstructionsTooLong = both("REWRITE_INSTRUCTIONS_TOO_LONG", http.StatusBadRequest)

	DefinitionInput = both("DEFINITION_INPUT", http.StatusBadRequest)
	// DefinitionNotFound means that the definition asked for is none of the caller's that they can
	// still see: another person's answers it too, so an id tells nobody whose it is.
	DefinitionNotFound = both("DEFINITION_NOT_FOUND", http.StatusNotFound)

	DefinitionAnswerLate = both("DEFINITION_ANSWER_LATE", http.StatusConflict)
	ReaderWordsForbidden = both("READER_WORDS_FORBIDDEN", http.StatusForbidden)

	TestModelRefused = both("TEST_MODEL_REFUSED", http.StatusBadRequest)
)

var (
	ProjectAccessInput = both("PROJECT_ACCESS_INPUT", http.StatusBadRequest)

	ProjectOwnerRequired = both("PROJECT_OWNER_REQUIRED", http.StatusForbidden)

	OwnerNotAllowed = both("OWNER_NOT_ALLOWED", http.StatusBadRequest)

	AccessListFull = both("ACCESS_LIST_FULL", http.StatusConflict)

	// MachineLoginApprovalInFlight can refuse a removal from an access list while another removal or
	// restriction of the same person runs: try the removal again under a new Idempotency-Key.
	MachineLoginApprovalInFlight = both("MACHINE_LOGIN_APPROVAL_IN_FLIGHT", http.StatusConflict)

	AdminRequired = both("ADMIN_REQUIRED", http.StatusForbidden)

	MemberInput = both("MEMBER_INPUT", http.StatusBadRequest)

	MemberNotFound = both("MEMBER_NOT_FOUND", http.StatusNotFound)
	// MemberOwns refuses making a person restricted while they own a project or an access group,
	// since only a full member owns one.
	MemberOwns = both("MEMBER_OWNS", http.StatusConflict)

	AccessAccountRequired = both("ACCESS_ACCOUNT_REQUIRED", http.StatusForbidden)
	PrivacyStoreRequired  = both("PRIVACY_STORE_REQUIRED", http.StatusForbidden)
	PrivacyRevisionStale  = both("PRIVACY_REVISION_STALE", http.StatusConflict)

	TokenProjectsInput = both("TOKEN_PROJECTS_INPUT", http.StatusBadRequest)

	ProjectsRequired = both("PROJECTS_REQUIRED", http.StatusBadRequest)

	PrivateSwitchUnavailable = both("PRIVATE_SWITCH_UNAVAILABLE", http.StatusConflict)

	RestrictedMemberUnavailable = both("RESTRICTED_MEMBER_UNAVAILABLE", http.StatusConflict)
)

var (
	CapExceeded = both("CAP_EXCEEDED", http.StatusBadRequest)

	CapExceededTooLarge = renamed("CAP_EXCEEDED", http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")

	FileStoreUnavailable = both("FILE_STORE_UNAVAILABLE", http.StatusBadGateway)

	FileStoreUnconfigured = renamed("FILE_STORE_UNAVAILABLE", http.StatusServiceUnavailable, "FILE_STORE_UNCONFIGURED")

	// DocSchema can often be repaired by uploading Markdown under the same document name. An upload
	// that omits an open ask's block is refused; one that Dispatch takes discards everything the Markdown omits and
	// detaches every open comment and suggestion, even from text it keeps, so a person decides whether
	// to replace the document.
	DocSchema = both("DOC_SCHEMA", http.StatusConflict)

	// DocSchemaInternal is no reason to replace the document.
	DocSchemaInternal = renamed("DOC_SCHEMA", http.StatusInternalServerError, "INTERNAL")

	ParentInput = both("PARENT_INPUT", http.StatusBadRequest)
	ParentCycle = renamed("PARENT_INPUT", http.StatusConflict, "ISSUE_CYCLE")

	ParentTooDeep = renamed("PARENT_INPUT", http.StatusConflict, "PARENT_TOO_DEEP")

	DependencyCycle = renamed("DEPENDENCY_CYCLE", http.StatusConflict, "ISSUE_CYCLE")

	BlockNotFound = renamed("TARGET_NOT_FOUND", http.StatusNotFound, "BLOCK_NOT_FOUND")

	AskClosed = renamed("ASK_CLOSED", http.StatusConflict, "ASK_ANSWERED")
)

var (
	QueryKeyUnknown = both("QUERY_KEY_UNKNOWN", http.StatusBadRequest)

	StateInvalid = both("STATE_INVALID", http.StatusBadRequest)
)

var (
	MapTooLarge = both("MAP_TOO_LARGE", http.StatusUnprocessableEntity)

	StepNotFound = both("STEP_NOT_FOUND", http.StatusNotFound)

	ServiceCallerRequired = both("SERVICE_CALLER_REQUIRED", http.StatusForbidden)
)

var (
	NoRoute = v2Only("NO_ROUTE", http.StatusNotFound)

	PositionInvalid           = v2Only("POSITION_INVALID", http.StatusBadRequest)
	ParentApprovalNeedsPerson = v2Only("PARENT_APPROVAL_NEEDS_PERSON", http.StatusConflict)
	ParentApproverRequired    = v2Only("PARENT_APPROVER_REQUIRED", http.StatusForbidden)

	PreconditionRequired = v2Only("PRECONDITION_REQUIRED", http.StatusBadRequest)

	ProjectRepositoryReaderRequired = v2Only("PROJECT_REPOSITORY_READER_REQUIRED", http.StatusForbidden)

	SessionMoveConsumerRequired = v2Only("SESSION_MOVE_CONSUMER_REQUIRED", http.StatusForbidden)

	SessionMoveNonPerson = v2Only("SESSION_MOVE_NON_PERSON", http.StatusForbidden)

	SessionMoveNotFound = v2Only("SESSION_MOVE_NOT_FOUND", http.StatusNotFound)

	RunReportInput     = v2Only("RUN_REPORT_INPUT", http.StatusBadRequest)
	RunReportForbidden = v2Only("RUN_REPORT_FORBIDDEN", http.StatusForbidden)
	RunReportMissing   = v2Only("RUN_REPORT_NOT_FOUND", http.StatusNotFound)
	RunReportConflict  = v2Only("RUN_REPORT_CONFLICT", http.StatusConflict)

	RunNeedsPersonCredential = v2Only("RUN_NEEDS_PERSON_CREDENTIAL", http.StatusForbidden)
	RunModeUnknown           = v2Only("RUN_MODE_UNKNOWN", http.StatusBadRequest)
	GoingRunNotEnded         = v2Only("GOING_RUN_NOT_ENDED", http.StatusConflict)
	GoingRunNotFound         = v2Only("GOING_RUN_NOT_FOUND", http.StatusNotFound)
	GoingPlanNotFound        = v2Only("GOING_PLAN_NOT_FOUND", http.StatusNotFound)
	GoingPlanChanged         = v2Only("GOING_PLAN_CHANGED", http.StatusConflict)
	GoingPlanReviewInput     = v2Only("GOING_PLAN_REVIEW_INPUT", http.StatusBadRequest)
	GoingRunNotLatest        = v2Only("GOING_RUN_NOT_LATEST", http.StatusConflict)
	GoingRunQueueFull        = v2Only("GOING_RUN_QUEUE_FULL", http.StatusTooManyRequests)
	GoingRunReadersFull      = v2Only("GOING_RUN_READERS_FULL", http.StatusTooManyRequests)

	AskNotFound               = v2Only("ASK_NOT_FOUND", http.StatusNotFound)
	AgentTokenNotFound        = v2Only("AGENT_TOKEN_NOT_FOUND", http.StatusNotFound)
	DeliveryNotFound          = v2Only("DELIVERY_NOT_FOUND", http.StatusNotFound)
	CredentialRequestNotFound = v2Only("CREDENTIAL_REQUEST_NOT_FOUND", http.StatusNotFound)
	CredentialGrantNotFound   = v2Only("CREDENTIAL_GRANT_NOT_FOUND", http.StatusNotFound)
	MachineLoginNotFound      = v2Only("MACHINE_LOGIN_NOT_FOUND", http.StatusNotFound)
	SigninNotFound            = v2Only("SIGNIN_NOT_FOUND", http.StatusNotFound)

	ThreadNotFound = v2Only("THREAD_NOT_FOUND", http.StatusNotFound)

	SourceMapNotFound = v2Only("SOURCE_MAP_NOT_FOUND", http.StatusNotFound)

	SourceMapsBusy = v2Only("SOURCE_MAPS_BUSY", http.StatusServiceUnavailable)

	// The refusals of the lists of issues' continuations (GET /api/v2/issues and GET
	// /api/v2/projects/{key}/issues): a later page read by its
	// page_token, and an offset beside it or beside a first page's continuation=true.
	//
	// PageTokenInvalid is a page_token that does not decode, names no continuation, names another
	// route or project path, or names a place outside its list.
	PageTokenInvalid = v2Only("PAGE_TOKEN_INVALID", http.StatusBadRequest)
	// PageTokenFilters is a page_token another filter set made: the request's filters or its
	// option moved are not those its first page read the list with.
	PageTokenFilters = v2Only("PAGE_TOKEN_FILTERS", http.StatusBadRequest)
	// PageTokenCaller is a page_token another caller made: another key owner's continuation.
	PageTokenCaller = v2Only("PAGE_TOKEN_CALLER", http.StatusBadRequest)
	// PageTokenOffset is a query that holds the key offset, whatever its value, beside page_token
	// or beside continuation=true: the token's place is the page's offset.
	PageTokenOffset = v2Only("PAGE_TOKEN_OFFSET", http.StatusBadRequest)
	// PageTokenExpired is a page_token whose list is past its expiry, 15 minutes after its first
	// page, whether or not the server still holds it, whose first page's reader saw a project the
	// caller does not see now, or whose list holds an issue the caller may no longer read: the list
	// is gone for the caller, as a 410 says, and the reader starts again from the first page.
	PageTokenExpired = v2Only("PAGE_TOKEN_EXPIRED", http.StatusGone)

	// OutageNotReady is an outage write (POST /api/v2/projects/{key}/legion-outages) the
	// project's state does not take yet: a join of an item while another item's outage is open,
	// and an end of an item whose join has not opened its issue. The same write lands once the
	// other has: it is a 503 so the request key is released (storedStatus), and the daemon's
	// repeat under the key of the effect that raised it runs the write again rather than being
	// answered this refusal from the key for as long as the key is kept.
	OutageNotReady = v2Only("OUTAGE_NOT_READY", http.StatusServiceUnavailable)
)

var (
	// AgentSecretsRefusalUndeclared is a refusal the broker answered a call with under a code, or
	// at a status, that the call does not declare: a code a broker newer than this Dispatch added
	// or renamed, or an answer that names no code, such as a gateway's page in front of the
	// broker. /api/v2 answers no code its document does not list, so it cannot pass the code on,
	// nor the status, which a client would read with that status's meaning for an answer Dispatch
	// did not understand. 502 is what a gateway answers for an upstream answer it cannot vouch for,
	// which this is, and the message names the broker's status, code and message.
	AgentSecretsRefusalUndeclared = v2Only("AGENT_SECRETS_REFUSAL_UNDECLARED", http.StatusBadGateway)

	ApproverAccountInput     = v2Only("APPROVER_ACCOUNT_INPUT", http.StatusBadRequest)
	ApproverIsGroup          = v2Only("APPROVER_IS_GROUP", http.StatusBadRequest)
	ApproverReplaced         = v2Only("APPROVER_REPLACED", http.StatusForbidden)
	ApproverRequired         = v2Only("APPROVER_REQUIRED", http.StatusBadRequest)
	CodeMismatch             = v2Only("CODE_MISMATCH", http.StatusForbidden)
	CodeRequired             = v2Only("CODE_REQUIRED", http.StatusBadRequest)
	CredentialIDInput        = v2Only("CREDENTIAL_ID_INPUT", http.StatusBadRequest)
	DecideOnBrokerPage       = v2Only("DECIDE_ON_BROKER_PAGE", http.StatusForbidden)
	DispatchSigninOff        = v2Only("DISPATCH_SIGNIN_OFF", http.StatusBadRequest)
	GrantIDInput             = v2Only("GRANT_ID_INPUT", http.StatusBadRequest)
	GrantMoving              = v2Only("GRANT_MOVING", http.StatusConflict)
	InvalidDismissal         = v2Only("INVALID_DISMISSAL", http.StatusBadRequest)
	InvalidLookup            = v2Only("INVALID_LOOKUP", http.StatusBadRequest)
	InvalidRevoke            = v2Only("INVALID_REVOKE", http.StatusBadRequest)
	JudgeDecides             = v2Only("JUDGE_DECIDES", http.StatusForbidden)
	KeyBindsReadToken        = v2Only("KEY_BINDS_READ_TOKEN", http.StatusConflict)
	KeyHoldsLiveCredential   = v2Only("KEY_HOLDS_LIVE_CREDENTIAL", http.StatusConflict)
	MemberKindUncheckable    = v2Only("MEMBER_KIND_UNCHECKABLE", http.StatusServiceUnavailable)
	NoSuchCode               = v2Only("NO_SUCH_CODE", http.StatusNotFound)
	NotApprover              = v2Only("NOT_APPROVER", http.StatusForbidden)
	PersonRequired           = v2Only("PERSON_REQUIRED", http.StatusBadRequest)
	ProjectAccessUnavailable = v2Only("PROJECT_ACCESS_UNAVAILABLE", http.StatusServiceUnavailable)
	RecordIDInput            = v2Only("RECORD_ID_INPUT", http.StatusBadRequest)
	RecordPending            = v2Only("RECORD_PENDING", http.StatusConflict)
	RecordTerminal           = v2Only("RECORD_TERMINAL", http.StatusConflict)
	RequestEnded             = v2Only("REQUEST_ENDED", http.StatusServiceUnavailable)
	ScopeNotAsked            = v2Only("SCOPE_NOT_ASKED", http.StatusBadRequest)
	ScopeNotConsentable      = v2Only("SCOPE_NOT_CONSENTABLE", http.StatusBadRequest)
	ScopesOnDenial           = v2Only("SCOPES_ON_DENIAL", http.StatusBadRequest)
	ScopesRequired           = v2Only("SCOPES_REQUIRED", http.StatusBadRequest)
	ServiceLogsInWithToken   = v2Only("SERVICE_LOGS_IN_WITH_TOKEN", http.StatusBadRequest)
	SigninIDInput            = v2Only("SIGNIN_ID_INPUT", http.StatusBadRequest)
	StateInput               = v2Only("STATE_INPUT", http.StatusBadRequest)

	// AccountLacksPower is the broker's 403 to Dispatch's account, listed in its
	// BROKER_API_ACCOUNTS without the power the route needs. It is answered 502: the broker
	// Dispatch relays to refused Dispatch itself, as the deployment configures the two, which
	// nothing the caller sends changes; a 403 would tell the caller its own credential may not.
	AccountLacksPower = v2Only("ACCOUNT_LACKS_POWER", http.StatusBadGateway)
	// AccountNotListed is the broker's 403 to a sound token naming an account, Dispatch's own, that
	// its BROKER_API_ACCOUNTS does not list or lists for another issuer. It is answered 502 for the
	// reason AccountLacksPower is: the broker refused Dispatch's configuration, not the caller.
	AccountNotListed = v2Only("ACCOUNT_NOT_LISTED", http.StatusBadGateway)
	// AccountTokenExpired is the broker's 401 to Dispatch's own ServiceAccount token, expired. It
	// is answered 502: the token that failed is the one Dispatch presented upstream, and a 401
	// would send the caller to renew a credential of its own that never failed.
	AccountTokenExpired = v2Only("ACCOUNT_TOKEN_EXPIRED", http.StatusBadGateway)
	// AccountTokenInvalid is the broker's 401 to Dispatch's own ServiceAccount token, which does
	// not verify or names no issuer the broker trusts. It is answered 502 for the reason
	// AccountTokenExpired is.
	AccountTokenInvalid = v2Only("ACCOUNT_TOKEN_INVALID", http.StatusBadGateway)
	// AccountTokenTooLongLived is the broker's 401 to Dispatch's own ServiceAccount token, which
	// names no issue time or lives longer than the broker's hour from it. It is answered 502 for
	// the reason AccountTokenExpired is.
	AccountTokenTooLongLived = v2Only("ACCOUNT_TOKEN_TOO_LONG_LIVED", http.StatusBadGateway)
	// AccountTokensOff is the broker's 401 when it trusts no token issuer for its API callers, so
	// no token of Dispatch's authenticates. It is answered 502 for the reason AccountLacksPower
	// is: the broker's configuration refused Dispatch, and a 401 would blame the caller's
	// credential.
	AccountTokensOff = v2Only("ACCOUNT_TOKENS_OFF", http.StatusBadGateway)
	// IssuerUnavailable is an outage that the broker asks to be waited out: a 502 would carry
	// no Retry-After.
	IssuerUnavailable = v2Only("ISSUER_UNAVAILABLE", http.StatusServiceUnavailable)
	// RateLimited is the broker's 429 to Dispatch's calls, whose requests, those of the callers
	// of Dispatch together, spent the broker's bucket for the address they come from, which the
	// broker spends before it verifies any token. It is answered 503 with the broker's Retry-After
	// where the broker sent one: the service Dispatch relies on cannot take the call for now, and
	// a 429 would tell the caller that it, one of Dispatch's many callers, sent too many.
	RateLimited = v2Only("RATE_LIMITED", http.StatusServiceUnavailable)
)

var (
	APIV1Ended = v1Only("API_V1_ENDED", http.StatusGone)

	// ArtifactTextNotFound is the by-id text read (GET /api/v1/artifacts/{id}/text) of a document
	// Dispatch does not hold. It is not ARTIFACT_NOT_FOUND because a page of the release before the
	// delete mark deletes every edit its browser kept of a document whose text read answers that
	// code, and those edits may be the only copy of what a person typed.
	ArtifactTextNotFound = v1Only("ARTIFACT_TEXT_NOT_FOUND", http.StatusNotFound)

	InvalidAsOf         = both(contracts.DispatchInvalidAsOf, http.StatusBadRequest)
	AsOfSearchNotFilled = v1Only(contracts.DispatchAsOfSearchNotFilled, http.StatusConflict)

	ResultsScopeRequired = v1Only("RESULTS_SCOPE_REQUIRED", http.StatusForbidden)

	CommitNotTheRuns = v1Only("COMMIT_NOT_THE_RUNS", http.StatusForbidden)

	RepositoryNotTheProjects = v1Only("REPOSITORY_NOT_THE_PROJECTS", http.StatusForbidden)

	CheckRunNotTheRuns = v1Only("CHECK_RUN_NOT_THE_RUNS", http.StatusForbidden)

	CheckRunNotShown = v1Only("CHECK_RUN_NOT_SHOWN", http.StatusForbidden)
	SpecFilesRefused = v1Only("SPEC_FILES_REFUSED", http.StatusConflict)

	CheckNotInFiles = v1Only("CHECK_NOT_IN_FILES", http.StatusConflict)

	CheckNotThisJobs = v1Only("CHECK_NOT_THIS_JOBS", http.StatusConflict)
	WorkflowNotShown = v1Only("WORKFLOW_NOT_SHOWN", http.StatusConflict)
	// CheckRunUnreadable, FilesUnreadable and WorkflowUnreadable leave the result unjudged; the job
	// can write it again, once the GitHub App can read the repository.
	CheckRunUnreadable = v1Only("CHECK_RUN_UNREADABLE", http.StatusServiceUnavailable)
	FilesUnreadable    = v1Only("FILES_UNREADABLE", http.StatusServiceUnavailable)
	WorkflowUnreadable = v1Only("WORKFLOW_UNREADABLE", http.StatusServiceUnavailable)

	// No route answers RunNotThePairs or the seven codes after it: a refused run is a record
	// (spec_check_run_reads.reason_code).
	RunNotThePairs = v1Only("RUN_NOT_THE_PAIRS", http.StatusForbidden)

	CallNotMains = v1Only("CALL_NOT_MAINS", http.StatusForbidden)

	CallerShapeRefused = v1Only("CALLER_SHAPE_REFUSED", http.StatusForbidden)

	ArtifactMissing = v1Only("ARTIFACT_MISSING", http.StatusConflict)

	ArtifactNotTheRuns = v1Only("ARTIFACT_NOT_THE_RUNS", http.StatusConflict)

	ArtifactExpired = v1Only("ARTIFACT_EXPIRED", http.StatusConflict)

	ArtifactNotItsDigest = v1Only("ARTIFACT_NOT_ITS_DIGEST", http.StatusConflict)
	ArtifactShapeRefused = v1Only("ARTIFACT_SHAPE_REFUSED", http.StatusConflict)

	AskThread = both("ASK_THREAD", http.StatusConflict)

	ThreadRootless = renamed("INVALID_COMMENT", http.StatusConflict, "THREAD_ROOTLESS")

	DocSocketCredentialRefused = v1Only("DOC_SOCKET_CREDENTIAL_REFUSED", http.StatusUnauthorized)

	AskHoldsState        = v1Only("ASK_HOLDS_STATE", http.StatusConflict)
	ConstraintInput      = v1Only("CONSTRAINT_INPUT", http.StatusBadRequest)
	FindingInput         = v1Only("FINDING_INPUT", http.StatusBadRequest)
	LensInput            = both("LENS_INPUT", http.StatusBadRequest)
	LensKindRequired     = both("LENS_KIND_REQUIRED", http.StatusBadRequest)
	NodeGone             = both("NODE_GONE", http.StatusConflict)
	NodeNotProposed      = v1Only("NODE_NOT_PROPOSED", http.StatusConflict)
	NodeStateNotWritable = v1Only("NODE_STATE_NOT_WRITABLE", http.StatusConflict)
	PointerInput         = v1Only("POINTER_INPUT", http.StatusBadRequest)
	RiskInput            = v1Only("RISK_INPUT", http.StatusBadRequest)
	SettleNotPermitted   = v1Only("SETTLE_NOT_PERMITTED", http.StatusForbidden)
	StateNotPermitted    = v1Only("STATE_NOT_PERMITTED", http.StatusForbidden)

	AnswerNotFound = v1Only("ANSWER_NOT_FOUND", http.StatusConflict)
	// AnswerNotCurrent refuses a mark on an answer the ask no longer holds: a person agrees with
	// the answer that stands, and a changed answer is the mark of their disagreement.
	AnswerNotCurrent = v1Only("ANSWER_NOT_CURRENT", http.StatusConflict)

	// AnswersCursorStale requires reading the whole list again to obtain a current cursor.
	AnswersCursorStale = v1Only("ANSWERS_CURSOR_STALE", http.StatusConflict)
)
