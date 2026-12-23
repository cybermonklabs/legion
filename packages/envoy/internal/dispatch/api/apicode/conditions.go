package apicode

type Condition struct {
	name string
}

func (c Condition) String() string { return c.name }

type Refusal struct {
	Condition Condition
	Code      Code
}

var (
	IssueMissing              = Condition{"issue missing"}
	ProjectMissing            = Condition{"project missing"}
	DocumentMissing           = Condition{"document missing"}
	AskMissing                = Condition{"ask missing"}
	CommentMissing            = Condition{"comment missing"}
	MessageMissing            = Condition{"message missing"}
	HandoffMissing            = Condition{"handoff missing"}
	BroadcastMissing          = Condition{"broadcast missing"}
	PriorityMissing           = Condition{"priority missing"}
	ResultMissing             = Condition{"result missing"}
	AgentTokenMissing         = Condition{"agent token missing"}
	SessionGroupMissing       = Condition{"session group missing"}
	NearCopyCheckMissing      = Condition{"near-copy check missing"}
	GoingRequestMissing       = Condition{"going request missing"}
	BlockMissing              = Condition{"block missing"}
	VersionMissing            = Condition{"version missing"}
	DeliveryMissing           = Condition{"delivery missing"}
	CredentialRequestMissing  = Condition{"credential request missing"}
	CredentialGrantMissing    = Condition{"credential grant missing"}
	MachineLoginMissing       = Condition{"machine login missing"}
	SigninMissing             = Condition{"sign-in missing"}
	ThreadMissing             = Condition{"thread missing"}
	StepMissing               = Condition{"step missing"}
	ArchitectureSourceMissing = Condition{"architecture source missing"}
	DeployRunMissing          = Condition{"deploy run missing"}
	SearchRecordMissing       = Condition{"search record missing"}
	SourceMapMissing          = Condition{"source map missing"}
)

var (
	RunIDMalformed          = Condition{"run id malformed"}
	SessionIDMalformed      = Condition{"session id malformed"}
	SessionIDBlank          = Condition{"session id blank"}
	InterruptSessionNotUUID = Condition{"interrupt session id is not a uuid"}
	InterruptTurnInvalid    = Condition{"interrupt turn id missing, empty or over its length limit"}
	InterruptUnanswered     = Condition{"session absent, silent or returned an invalid stop answer"}
	InterruptUnavailable    = Condition{"agent stream relay unavailable or control request failed"}
)

var (
	IfMatchMissing = Condition{"If-Match missing"}
)

var (
	HistorySessionNotUUID = Condition{"agent history session id is not a UUID"}
	HistoryCursorInvalid  = Condition{"agent history cursor missing or invalid"}
	HistoryUnanswered     = Condition{"session did not answer with a valid history page, on a page read or on a probe without the probe header"}
	HistoryUnavailable    = Condition{"agent history relay unavailable"}
)

var (
	DocumentOfIssue        = Condition{"document of an issue"}
	DocumentOfConversation = Condition{"file of an agent's conversation"}
	DeletedNotDocument     = Condition{"delete of an artifact that is no document"}
	SpecRenamed            = Condition{"title correction of the spec"}
	RenamedNotDocument     = Condition{"title correction of an artifact that is no document"}
	NotTheSpec             = Condition{"verification beside a document that is not the spec"}
	NotThePlan             = Condition{"plan review of a document that is not the plan"}
	CommentInAskThread     = Condition{"comment in an ask's thread"}
	ThreadWithoutRoot      = Condition{"comment thread without a root"}
)

var (
	MapWalkTooLarge             = Condition{"issue map walk too large"}
	OwnerIssueClosed            = Condition{"issue closed"}
	PostWithdrawn               = Condition{"post deleted"}
	DocumentDeleted             = Condition{"document deleted"}
	ArtifactTouched             = Condition{"document touched"}
	ProjectDocumentRemoved      = Condition{"removal of a project document"}
	RestoreWithheld             = Condition{"restore withheld"}
	NoSettledVersion            = Condition{"no settled version"}
	VerificationDocumentMissing = Condition{"no verification document"}
	ApprovalOfPlan              = Condition{"approval request of a plan"}
	ApprovalWaitsOnPerson       = Condition{"approval request rewritten while it waits on its person"}
	// covers whose text breaks the form of The Spec (refuseSpecForm).
	SpecFormBroken              = Condition{"text breaks the form of The Spec"}
	PersonPodDecision           = Condition{"a person's decision on an ask made under a person's pod's token"}
	DocumentOpenInRoom          = Condition{"document open in a room"}
	DocumentHistoryLoads        = Condition{"document history loads"}
	ReviewedVersionMoved        = Condition{"reviewed version moved"}
	SessionNotSubscribed        = Condition{"session not subscribed"}
	TopicNotRemovable           = Condition{"topic not removable"}
	UnsubscribeOfAnotherSession = Condition{"unsubscription of another session without the person scope"}
)

var (
	ValuePastBound              = Condition{"value past its bound"}
	SettingValueInvalid         = Condition{"setting value invalid"}
	DeliveryRankBodyInvalid     = Condition{"delivery rank body invalid"}
	BodyHoldsDecisionBlock      = Condition{"decision block in a body"}
	CommentInvalid              = Condition{"comment input invalid"}
	MentionInvalid              = Condition{"mentions invalid"}
	AskIDShort                  = Condition{"ask id not a full id"}
	AnchorInvalid               = Condition{"anchor invalid"}
	TurnWithoutAsk              = Condition{"turn without an ask"}
	AskKindRefused              = Condition{"ask kind refused"}
	AskInvalid                  = Condition{"ask input invalid"}
	UploadInvalid               = Condition{"upload invalid"}
	UploadInputRefused          = Condition{"upload input refused"}
	UploadKindMismatch          = Condition{"upload of another kind than its artifact"}
	RoleDocumentName            = Condition{"name of a role document"}
	ArtifactNameInvalid         = Condition{"artifact name invalid"}
	ArtifactNameHeld            = Condition{"artifact name taken"}
	SummaryBlank                = Condition{"summary blank"}
	ReviewInvalid               = Condition{"review input invalid"}
	ReasonMissing               = Condition{"reason missing"}
	VersionSummaryBlank         = Condition{"version summary blank"}
	EditOpInvalid               = Condition{"edit op invalid"}
	ReplaceFieldsInvalid        = Condition{"replace op fields invalid"}
	PreconditionMalformed       = Condition{"precondition malformed"}
	SuggestionActionInvalid     = Condition{"suggestion action invalid"}
	MessageInvalid              = Condition{"message input invalid"}
	MessageInputRefused         = Condition{"message target or delivery refused"}
	BroadcastInputInvalid       = Condition{"broadcast input invalid"}
	HandoffInputInvalid         = Condition{"handoff input invalid"}
	AgentTokenNameBlank         = Condition{"agent token name blank"}
	AgentTokenExpiryOutOfBounds = Condition{"agent token expiry out of bounds"}
	TokenScopesInvalid          = Condition{"token scopes invalid"}
	MarkKindUnknown             = Condition{"mark kind unknown"}
	MarkStateInvalid            = Condition{"mark state invalid"}
	SnoozeInvalid               = Condition{"snooze invalid"}
	RoleHoldersInvalid          = Condition{"role holders invalid"}
)

var (
	ActingSessionMismatch                = Condition{"acting session other than the one the credential proved"}
	ReplyNotTheRecipient                 = Condition{"reply from a caller that may not answer the attempt"}
	AcceptNotTheRecipient                = Condition{"accept from a caller that may not take the attempt"}
	HandoffFromCookie                    = Condition{"handoff from a cookie caller"}
	RoleHolderNotTheDaemon               = Condition{"role holders from another than the project's daemon"}
	OutageNotYet                         = Condition{"outage write the project's state does not take yet"}
	OutageIssueWithoutGrant              = Condition{"outage issue opened under issue-create enforcement without the project's outage grant"}
	ControllerClearNotTheDaemonOrAPerson = Condition{"controller clear from another than the project's daemon or a person"}
	RoleHolderSessionUnproven            = Condition{"role holders on a credential that does not prove the daemon's session"}
	IssueCreateWithoutScope              = Condition{"issue creation without the person or issue-create scope, or with issue-create bound to another project"}
	AgentArtifactListWithoutPersonScope  = Condition{"agent conversation's file list without the person scope"}
	// priority 0 from a credential that does not hold the p0 scope (refuseP0WithoutScope).
	PriorityZeroWithoutP0Scope   = Condition{"issue priority 0 written without the p0 scope"}
	DeployInputInvalid           = Condition{"deploy input invalid"}
	DeployCommitAbsent           = Condition{"deploy commit absent from its repository"}
	DeployOlderThanCurrent       = Condition{"deploy older than its program's current one"}
	DirectThreadWithoutSession   = Condition{"direct conversation read with no session named"}
	DirectThreadOfAnotherSession = Condition{"direct conversation read as a session outside it"}
)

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

var (
	DocumentPreconditionUnmet = Condition{"document precondition unmet"}
	EditLost                  = Condition{"edit lost to a concurrent change"}
	QuoteAmbiguous            = Condition{"quote ambiguous"}
	RouteMoved                = Condition{"delivery route changed"}
	DeleteRacedSend           = Condition{"send moved under a delete"}
	SuggestionDecided         = Condition{"suggestion already decided"}
	MarkStateMoved            = Condition{"mark state moved"}
	CommentBodyMoved          = Condition{"comment body moved"}
)

var (
	CorrectionOfDirectMessage     = Condition{"correction of a direct message"}
	BroadcastReachesNobody        = Condition{"broadcast reaches no session"}
	ReferenceNodeMissing          = Condition{"reference node missing"}
	ReferencedBlockIndexOwed      = Condition{"referenced block index owed"}
	RefPrefixAmbiguous            = Condition{"reference prefix ambiguous"}
	QuestionSourceWithoutDocument = Condition{"question source on no document"}
	CheckMissing                  = Condition{"check missing"}
	CheckRefAmbiguous             = Condition{"check reference ambiguous"}
	IssueRefAmbiguous             = Condition{"issue reference ambiguous"}
	ResultCommitUnheld            = Condition{"result commit held by no repository"}
	GitHubReadFailed              = Condition{"github read failed"}
	SessionNotFollowing           = Condition{"session not following"}
	TargetMissing                 = Condition{"target missing"}
	AskBlockMissing               = Condition{"ask block missing"}
	AnchorMarkMissing             = Condition{"anchor mark missing"}
	AnchorDocumentMissing         = Condition{"anchor document missing"}
	SuggestionMarkGone            = Condition{"suggestion mark gone"}
)

var (
	MarkdownRefused           = Condition{"markdown refused"}
	AskBlockRefused           = Condition{"ask block refused"}
	CICheckRuleBroken         = Condition{"ci check rule broken"}
	CheckBranchesInvalid      = Condition{"check branches invalid"}
	DocumentPastSizeBound     = Condition{"document past its size bound"}
	AskBlockUnrepresentable   = Condition{"ask block unrepresentable"}
	AcceptRefused             = Condition{"accept refused"}
	QuoteSpansBlocks          = Condition{"quote spans blocks"}
	TableRowsTooWide          = Condition{"table rows too wide"}
	FindCrossesMarkedSpan     = Condition{"find crosses a marked span"}
	InsertParentCannotHold    = Condition{"insert its parent cannot hold"}
	EditPreconditionMalformed = Condition{"edit precondition malformed"}
	ConditionalEditsQueued    = Condition{"conditional edits queued"}
)

var (
	AdvancesInvalid                = Condition{"advances invalid"}
	AdvancesRevisionMoved          = Condition{"advances revision moved"}
	AssigneeNotSignedIn            = Condition{"assignee nobody signed in as"}
	BlockedByInvalid               = Condition{"blocked_by invalid"}
	NeedsInvalid                   = Condition{"needs invalid"}
	ComponentsInvalid              = Condition{"components invalid"}
	DueDateInvalid                 = Condition{"due_date invalid"}
	IssueInputInvalid              = Condition{"issue input invalid"}
	PriorityInvalid                = Condition{"priority invalid"}
	LabelsInvalid                  = Condition{"labels invalid"}
	ParentInvalid                  = Condition{"parent invalid"}
	ParentChainTooDeep             = Condition{"parent chain too deep"}
	IssueRefInvalid                = Condition{"issue reference invalid"}
	ExternalOfAnotherProject       = Condition{"external reference linked to another project"}
	TitleNearCopy                  = Condition{"title a near copy of another issue's"}
	IssueProjectOutOfReach         = Condition{"project of a new issue that the credential does not reach"}
	GoingProjectOutOfReach         = Condition{"project of a going request that the credential does not reach"}
	ExternalLinkHeld               = Condition{"external link held by another issue"}
	IssueStatusInvalid             = Condition{"issue status invalid"}
	ExternalURLInvalid             = Condition{"external url invalid"}
	IssueSequenceMoved             = Condition{"issue sequence moved"}
	ParentLockContended            = Condition{"parent lock contended"}
	ParentStatusRuleBroken         = Condition{"parent status would be out of line with child status"}
	StatusChangeOptionsInvalid     = Condition{"status change options or fields invalid"}
	StatusWriterNotPermitted       = Condition{"status write by a writer the child status rule does not allow"}
	LegionLabelRemovalNotPermitted = Condition{"legion label removal by a writer that is no person or controller"}
	StatusWriteInputInvalid        = Condition{"marked status write without status, expected sequence or a uuid write id"}
	WriteIDCarried                 = Condition{"marked status write whose uuid an event already carries"}
	RankInvalid                    = Condition{"rank invalid"}
	RankPlacementContended         = Condition{"rank placement contended"}
	IssueRouteInvalid              = Condition{"issue route invalid"}
	AdvancesFilterInvalid          = Condition{"advances filter invalid"}
	ClosedWindowInverted           = Condition{"closed window inverted"}
	ClaimHolderMoved               = Condition{"claim holder moved"}
	IssueHeldByAnother             = Condition{"issue held by another"}
	ForceWithoutPersonScope        = Condition{"forced claim without the person scope"}
	DecisionTextMoved              = Condition{"decision text moved"}
	KeepWithoutDigest              = Condition{"keep without a digest"}
	ReferencesBudgetSpent          = Condition{"references read budget spent"}
)

var (
	ResultInputInvalid               = Condition{"result input invalid"}
	ResultCountsContradict           = Condition{"result counts contradict its verdict"}
	ResultOfCICheck                  = Condition{"result of a check CI proves"}
	ResultPassWithoutNegativeControl = Condition{"pass of a before_merge check with no negative control"}
	CheckReworded                    = Condition{"check reworded while its result was written"}
	ResultRetractedBefore            = Condition{"result retracted before"}
	RetractionByOther                = Condition{"retraction by a caller the result is not open to"}
	RetractionReasonBlank            = Condition{"retraction reason blank"}
	StepInputInvalid                 = Condition{"step input invalid"}
	StepOfAnotherIssue               = Condition{"step of another issue"}
	StepWriterNotTheDaemon           = Condition{"step or plan written by another than the project's daemon"}
	PlanInputInvalid                 = Condition{"plan input invalid"}
	PlanOfAnotherIssue               = Condition{"plan of another issue"}
)

var (
	AskNotOpenToEdit        = Condition{"reword of an ask that is not open"}
	AskKindChange           = Condition{"reword of an approval ask"}
	AskAnsweredBefore       = Condition{"ask answered before"}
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

var (
	SearchAuthorInvalid          = Condition{"search author invalid"}
	NumberProjectMalformed       = Condition{"number project malformed"}
	SearchCoverageTimedOut       = Condition{"search coverage timed out"}
	SearchCoverageCountsUnfilled = Condition{"search coverage counts unfilled"}
	SearchCoverageCountsBehind   = Condition{"search coverage counts behind"}
	SearchCoverageOutOfReach     = Condition{"search coverage of a caller that may not read every project"}
	SearchAtCapacity             = Condition{"meaning search at capacity"}
	SearchItemsUnfilled          = Condition{"search items unfilled"}
	SearchTimedOut               = Condition{"search timed out"}
	CredentialNamesNobody        = Condition{"going credential names nobody"}
	GoingWordsBlank              = Condition{"going words blank"}
	GoingStreamsFull             = Condition{"going streams full"}
	RunCredentialNotPersonal     = Condition{"run credential is not personal"}
	GoingRunModeUnknown          = Condition{"going run mode unknown"}
	GoingRunMissing              = Condition{"going run missing"}
	GoingPlanMissing             = Condition{"going plan missing"}
	GoingRunPredecessorNotLatest = Condition{"going run predecessor not latest"}
	GoingRunPredecessorNotEnded  = Condition{"going run predecessor not ended"}
	GoingRunQueueAtLimit         = Condition{"going run queue at limit"}
	BodyProjectMalformed         = Condition{"body project malformed"}
	ExcludeIssueInvalid          = Condition{"excluded issue invalid"}
	OpenedHitNotAtItsRank        = Condition{"opened hit not at its rank"}
	SearchRecordsWindowOverADay  = Condition{"search records window over 24 hours"}
)

var (
	SessionGroupInvalid      = Condition{"session group invalid"}
	SessionAlreadyGrouped    = Condition{"session already grouped"}
	SessionGroupNameHeld     = Condition{"session group name held"}
	SessionGroupNameTitled   = Condition{"session group name is a session title"}
	ProjectInputInvalid      = Condition{"project input invalid"}
	ProjectKeyHeld           = Condition{"project key held"}
	ProjectHasNoSource       = Condition{"project has no architecture source"}
	SourceInputInvalid       = Condition{"source input invalid"}
	SourceUnreadable         = Condition{"source unreadable"}
	PriorityInputInvalid     = Condition{"priority input invalid"}
	PriorityIDHeld           = Condition{"priority id held"}
	PriorityWrittenSinceRead = Condition{"priority written since the edit began"}
)

var (
	RepositoryPathInvalid         = Condition{"repository path invalid"}
	GitHubAppKeyMissing           = Condition{"github app key missing"}
	ForwardMergeQueryInvalid      = Condition{"forward merge query invalid"}
	CIVerificationQueryInvalid    = Condition{"ci verification query invalid"}
	CIVerificationNotFound        = Condition{"ci verification context or head not found"}
	BrokerUnreachable             = Condition{"secrets broker unreachable"}
	ServiceAccountTokenUnreadable = Condition{"service account token unreadable"}
	BrokerRefusalUndeclared       = Condition{"secrets broker refusal undeclared"}
)

var (
	BrowserPrincipalMissing = Condition{"no verified browser principal"}
)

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

var (
	EnvoyUnreachable          = Condition{"envoy listener unavailable"}
	EnvoyListRefilling        = Condition{"envoy listener refilling"}
	EnvoyUnsubscribeRefused   = Condition{"envoy unsubscribe failed"}
	FileStoreDown             = Condition{"file store unavailable"}
	FileBytesMissing          = Condition{"file bytes missing"}
	FileStoreNotConfigured    = Condition{"file store not configured"}
	DocumentServiceDown       = Condition{"document service down"}
	DocumentHistoryUnloadable = Condition{"document history unloadable"}
	DocumentNewerContent      = Condition{"document holds newer content"}
	DocumentOutsideSchema     = Condition{"document outside the schema"}
	SourceMapReadsAtCapacity  = Condition{"source map reads at capacity"}
)

var (
	PathUnknown         = Condition{"path unknown"}
	QueryKeyUndeclared  = Condition{"query key undeclared"}
	AsOfUnreadable      = Condition{"as_of unreadable"}
	QueryOwnersConflict = Condition{"query owners conflict"}
	LimitOutOfBounds    = Condition{"limit out of bounds"}
	OffsetOutOfBounds   = Condition{"offset out of bounds"}
	PositionMalformed   = Condition{"position malformed"}
	ParentLoop          = Condition{"parent loop"}
	DependencyLoop      = Condition{"dependency loop"}
	// another project is open (refuseOpenForeignChildren, #4884).
	OpenForeignChild = Condition{"open foreign child"}
)

var (
	QueryVersionMissing          = Condition{"query version missing"}
	QueryVersionStoresFile       = Condition{"query version stores a file"}
	ArtifactNotDocument          = Condition{"artifact not a document"}
	QueryProjectMalformed        = Condition{"query project malformed"}
	ReferenceQueryInvalid        = Condition{"reference query invalid"}
	ReferenceReadsUnnamed        = Condition{"reference reads naming no read"}
	MergeBotDayInvalid           = Condition{"merge bot day invalid"}
	DesignGateChangesDayInvalid  = Condition{"design gate changes day invalid"}
	WorkflowChangesDayInvalid    = Condition{"workflow changes day invalid"}
	ProjectTelemetryQueryInvalid = Condition{"project telemetry query invalid"}
)

var (
	DeploymentMemberScoped             = Condition{"deployment member written under a project scope"}
	CallerProvesNoService              = Condition{"caller proves no service"}
	CallerReadsNoProjectRepositories   = Condition{"caller reads no project repositories"}
	CallerConsumesNoSessionMoves       = Condition{"caller consumes no session moves"}
	SessionMoveUnheld                  = Condition{"no live session move or assignment names the Sandbox"}
	SessionMoveSandboxHeld             = Condition{"the Sandbox is already reserved or assigned"}
	SessionMoveOwnerConflict           = Condition{"the move does not match the session's recorded owner"}
	SessionMoveSessionMismatch         = Condition{"the expected session id does not match the reservation"}
	SessionMoveRegistrationNonPerson   = Condition{"the authenticated registration names a service principal"}
	SessionMoveRegistrationUnsupported = Condition{"the authenticated registration uses an unsupported principal type"}
	SessionMoveRegistrationUnavailable = Condition{"Dispatch could not confirm the session's Envoy registration owner"}
	SessionMoveStale                   = Condition{"the current assignment supersedes the report, reservation, or retry"}
	AdmissionBlocksScoped              = Condition{"admission blocks requested under a project scope"}
)

var (
	NotTheAuthor                = Condition{"caller not the author"}
	SearchRecordOfAnotherCaller = Condition{"search record of another caller"}
)

var (
	VisibilityNotAdmittedForKind = Condition{"visibility not admitted for the kind"}
	AuthorProvedByNobody         = Condition{"author proved by nobody"}
)

var (
	BrokerUnconfigured         = Condition{"secrets broker unconfigured"}
	DeliveryUnconfigured       = Condition{"delivery settings unconfigured"}
	MergeBotUnconfigured       = Condition{"merge bot unconfigured"}
	MergeBotRepositoryUnserved = Condition{"merge bot repository unserved"}
	RewriteModelUnconfigured   = Condition{"model group of Rewrite unconfigured"}
	DefineModelUnconfigured    = Condition{"model group of Define unconfigured"}
	TestModelUnserved          = Condition{"test model not served"}
)

var (
	DefinitionInvalid          = Condition{"definition input invalid"}
	DefinitionMissing          = Condition{"definition missing"}
	DefinedAskMissing          = Condition{"ask of a definition missing"}
	DefinedDocumentMissing     = Condition{"document of a definition missing"}
	ReaderUnnamed              = Condition{"reader unnamed"}
	ReaderWordsOfAnotherPerson = Condition{"reader words of another person"}
)

var (
	AccessInputInvalid      = Condition{"project access input invalid"}
	AccessNotOwned          = Condition{"project access written by neither its owner nor an administrator"}
	AccessOwnerNotAllowed   = Condition{"new project owner no full member"}
	DefaultAssigneeNotOwner = Condition{"default assignee no full member who has signed in"}
	AccessListAtCapacity    = Condition{"project access list full"}
	MachineApprovalPending  = Condition{"machine login approval in flight during an access removal"}
	AdminMissing            = Condition{"caller no administrator"}
	MemberInputInvalid      = Condition{"member input invalid"}
	MemberUnknown           = Condition{"member nobody signed in as"}
	MemberStillOwns         = Condition{"member still owns a project or a group"}
	AccessAccountMissing    = Condition{"caller no access account"}
	AccessPersonMissing     = Condition{"access answer names no person"}
	TokenProjectsInvalid    = Condition{"token projects invalid"}
	TokenProjectsMissing    = Condition{"restricted member's token lists no project"}
	PrivateSwitchOff        = Condition{"switch to private not available"}
	RestrictedMemberOff     = Condition{"restricted member not available"}
)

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
