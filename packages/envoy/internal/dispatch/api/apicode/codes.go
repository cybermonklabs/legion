// Package apicode is the declared list of the codes Dispatch's API refuses a request with.
// The docs site's page of problem types, whose entry the type of a /api/v2 refusal names, gives
// each code /api/v2 answers its meaning (ProblemTypes): its doc comment, from the sentence that
// begins with its Go identifier to the end of that paragraph, then the conditions the /api/v2 rows
// declare for it. The api package's TestEachV2CodeHasAMeaning refuses a code with neither.
//
// A Code is a struct with unexported fields, so no package but this one makes a code, and a string
// literal does not convert to one: the API's error writers take a Code.
// Each code carries the name and status it answers under /api/v2
// and the name and status it answers under /api/v1, which is the literal and the status that site
// wrote before this list existed, but for the four v1 pairs new with it: API_V1_ENDED,
// ORIGIN_REFUSED, QUERY_KEY_UNKNOWN and STATE_INVALID (TestV1CodesAreTheCodesOfC8a44f97 holds the
// v1 pairs to the codes of c8a44f97, to those later merges on main added, and to the exceptions it
// names, v1CodeExceptions). Most codes answer alike in both versions.
//
// Three kinds of code belong to no API version, so InV1 and InV2 are false for each. A server code
// is answered off the API (the sign-in routes, the dashboard, the GitHub proxy, a test hook) under
// one name and one status whatever the version (ServerName, ServerStatus). A frame code is the name
// of a live-socket frame, which has no status (FrameName). A relayed code is the name and status
// another system answered and Dispatch passes on (Relayed): it is made at the call that relays it,
// from text this package never saw, so it is not in All, and a writer judges its shape
// (IsValidCodeShape) before it writes it.
//
// To add a code, declare it in a file of its own named for its name in lower case, as
// signin_failed_code.go declares SigninFailed, with its doc comment and each condition the change
// adds for it. All sorts the codes and the BUILD file lists no file, so the code takes no line
// beside another's. A code /api/v1 answers lists its pair in a file of the api package's
// testdata/v1-codes/, or names it, with why, in one of testdata/v1-code-exceptions/ as
// v1CodeExceptions does; TestV1CodesAreTheCodesOfC8a44f97 names the file. Each code an API version
// answers keeps its rendered bytes in a file of testdata/code-renderings/, which
// TestEachCodeKeepsItsRenderedBytes writes under -updateRefusalGoldens. Two changes that each add a
// code then share no line.
package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The codes both versions answer alike: the name and the status the /api/v1 sites wrote.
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
	// AdvancesInput refuses an `advances` input no relation can be written from, as
	// BlockedByInput refuses a blocker list beside it: more ids than the cap holds, an id no
	// priority row names, a priority whose state is gone, and a relation whose issue does not
	// exist. Each of the four is a 400 naming the key it refuses.
	AdvancesInput = both("ADVANCES_INPUT", http.StatusBadRequest)
	// AdvancesRevision refuses an `advances` write the revision rule does not let through: the
	// one refusal of that field that is not a 400.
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
	// AnchorOrphaned means the operation needs a mark whose anchored text has been deleted.
	AnchorOrphaned = both("ANCHOR_ORPHANED", http.StatusConflict)
	// AnsweredAskKept refuses a document write by a credential with no person scope that would
	// drop or retype the block of an answered ask (docs.ErrAnsweredAskKept).
	AnsweredAskKept      = both("ANSWERED_ASK_KEPT", http.StatusConflict)
	ApprovalWaitsOnHuman = both("APPROVAL_WAITS_ON_HUMAN", http.StatusConflict)
	// ApproverMeOnly refuses a list of credential requests whose approver is anything but the
	// literal `me`: the list reads only the caller's own requests to approve.
	ApproverMeOnly     = both("APPROVER_ME_ONLY", http.StatusBadRequest)
	ArtifactAgentOwned = both("ARTIFACT_AGENT_OWNED", http.StatusBadRequest)
	// ArtifactDeleted refuses a read or a write of a document an earlier build's delete marked, and
	// an upload under its name or its slug. Which routes that reach the document answer it, and what
	// each of the others answers, is deletedDocumentAnswers (api's deleted_document_routes_test.go),
	// which TestEveryRouteKeyedByADocumentHasItsDeletedAnswer holds to the mounted routes. Its body
	// names who deleted the document and when (deleted_at, deleted_by) beside the code and the
	// message, which names the document, who deleted it and when, and says that this Dispatch does
	// not restore documents yet. The answer carries Cache-Control: no-store, since a browser may keep
	// a 410 that carries no cache header. The document websocket's counterpart is
	// DOCUMENT_DELETED_CLOSE_CODE (4410).
	ArtifactDeleted = both("ARTIFACT_DELETED", http.StatusGone)
	// ArtifactInput refuses malformed multipart syntax in an artifact upload, such as a part header
	// with a control character, with the parser's reason (api's artifacts.go and body_drain.go
	// handle body-read failures). A size refusal is [CapExceededTooLarge] (CAP_EXCEEDED in v1,
	// REQUEST_TOO_LARGE in v2); a file part's failed spool to the temporary directory is logged as
	// [InternalError]. It also refuses a Markdown document uploaded to an agent conversation:
	// conversations hold files and images, while a document belongs to an issue or project.
	ArtifactInput        = both("ARTIFACT_INPUT", http.StatusBadRequest)
	ArtifactKindMismatch = both("ARTIFACT_KIND_MISMATCH", http.StatusBadRequest)
	ArtifactLinked       = both("ARTIFACT_LINKED", http.StatusBadRequest)
	ArtifactNameTaken    = both("ARTIFACT_NAME_TAKEN", http.StatusConflict)
	// ArtifactNotFound also answers a caller that cannot see a document's project, as do
	// IssueNotFound and ProjectNotFound for a path that names the document by its issue's or
	// project's key. A route whose path names a document is sightPath on that row, so the sight
	// gate is its one rule and answers such a caller before the project check, the body's decoder,
	// the Idempotency-Key layer or the route reads anything (api's sight.go). The two pairs held
	// until a project is private (sightUntilPrivate), a person's read state of a document and the
	// target of a document mark, are held behind the gate by a check of their own, on the viewer
	// the gate resolved: a route that reads the document by its id runs its handler marked
	// (markedByID), whose read by id gives the 404 of an id no document has, and the other
	// is answered from the caller's own spelling of the path (withinSeenDocument,
	// missingDocumentAnswer). A read whose query or body names a document answers it the same way
	// (hiddenDocumentRefs, all in api's document_project.go). A short id that only such items carry
	// answers as one that names none, and no candidates list names an item of a project the caller
	// cannot see.
	ArtifactNotFound = both("ARTIFACT_NOT_FOUND", http.StatusNotFound)
	// ArtifactNotUntouched refuses the removal of a document that holds something or that
	// something names, of the issue's spec, of a document that plays a role and of an artifact that
	// is no document, saying which (removeArtifact).
	ArtifactNotUntouched = both("ARTIFACT_NOT_UNTOUCHED", http.StatusConflict)
	ArtifactPrimary      = both("ARTIFACT_PRIMARY", http.StatusBadRequest)
	// ArtifactProjectDocument refuses the removal of a project's document, which the removal of
	// an untouched document never takes (removeArtifact).
	ArtifactProjectDocument = both("ARTIFACT_PROJECT_DOCUMENT", http.StatusBadRequest)
	// ArtifactReferenceAmbiguous refuses a document reference of an issue or a project that is no
	// slug and is the filename of several of its documents: the message lists them, to name one by
	// its slug.
	ArtifactReferenceAmbiguous = both("ARTIFACT_REFERENCE_AMBIGUOUS", http.StatusBadRequest)
	ArtifactRoleName           = both("ARTIFACT_ROLE_NAME", http.StatusBadRequest)
	AskAnswerChanged           = both("ASK_ANSWER_CHANGED", http.StatusConflict)
	AskAnswered                = both("ASK_ANSWERED", http.StatusConflict)
	AskApprovalReview          = both("ASK_APPROVAL_REVIEW", http.StatusConflict)
	AskBlockText               = both("ASK_BLOCK_TEXT", http.StatusBadRequest)
	AskEdited                  = both("ASK_EDITED", http.StatusConflict)
	AskIDInput                 = both("ASK_ID_INPUT", http.StatusBadRequest)
	AskKindFixed               = both("ASK_KIND_FIXED", http.StatusConflict)
	AskKindInput               = both("ASK_KIND_INPUT", http.StatusBadRequest)
	AskNotDeclinable           = both("ASK_NOT_DECLINABLE", http.StatusConflict)
	AskNotOpen                 = both("ASK_NOT_OPEN", http.StatusConflict)
	AskResolved                = both("ASK_RESOLVED", http.StatusConflict)
	AskRevisionRequired        = both("ASK_REVISION_REQUIRED", http.StatusBadRequest)
	// AskStateInvalid is a server fault: a transition of an ask whose stored state this build does
	// not know.
	AskStateInvalid    = both("ASK_STATE_INVALID", http.StatusInternalServerError)
	AssigneeNotAllowed = both("ASSIGNEE_NOT_ALLOWED", http.StatusBadRequest)
	// AuthorSessionOrProjectConflict refuses a list of open asks that names both author_session
	// and project: it takes exactly one.
	AuthorSessionOrProjectConflict = both("AUTHOR_SESSION_OR_PROJECT_CONFLICT", http.StatusBadRequest)
	// AuthorSessionOrProjectRequired refuses a list of open asks that names neither
	// author_session nor project: it takes exactly one.
	AuthorSessionOrProjectRequired = both("AUTHOR_SESSION_OR_PROJECT_REQUIRED", http.StatusBadRequest)
	// BlockIndexOwed means a route named a block of a document whose newest version has no
	// recorded block index and whose document_block_versions rows hold no version.
	// A rebuild-refs mark alone does not refuse a current version already recorded in
	// document_indexed_versions. Reconciliation indexes the owed version; no request does.
	//
	// A visible decision or reading can resolve through its non-gone store node while the
	// index is owed (api.owedBlock, refs.OwedBlockNode). A write with no typed-node pass can
	// leave an earlier node standing or a newly added block unstated; a references read also
	// requires that the owed version hold the block's text (api.blockWithText). Every other
	// block refuses, naming the document and owed version, with the reconciliation's period
	// as Retry-After (api.blockIndexOwedRetryAfter), not an indexing deadline.
	//
	// A version pin reads its historical block records, so a pin to an unrecorded owed
	// version is missing until that version is indexed. An invisible document gets the
	// route's missing-block answer. An invisible block of a visible owed document gets
	// this same refusal as an unknown block id, and the route's missing answer once indexed.
	// A block in another issue is missing only where the caller holds it to the route's
	// issue (api.FindNodeUnderIssue and api.owedBlock); references and other cross-issue
	// targets can return this refusal for it.
	//
	// refs.KeepUnchangedVersion owns the last-change rule for text read from the owed
	// version; refs.VersionTexts owns the bounded per-process parse cache. Neither indexes.
	BlockIndexOwed    = both("BLOCK_INDEX_OWED", http.StatusConflict)
	BlockedByInput    = both("BLOCKED_BY_INPUT", http.StatusBadRequest)
	BroadcastEmpty    = both("BROADCAST_EMPTY", http.StatusBadRequest)
	BroadcastInput    = both("BROADCAST_INPUT", http.StatusBadRequest)
	BroadcastNotFound = both("BROADCAST_NOT_FOUND", http.StatusNotFound)
	// BrokerTokenKeyMismatch refuses a DPoP proof signed by a key other than the one bound to the token.
	BrokerTokenKeyMismatch = both("BROKER_TOKEN_KEY_MISMATCH", http.StatusUnauthorized)
	// BrokerTokenNotASession refuses an access token the secrets broker did not associate with a session.
	BrokerTokenNotASession = both("BROKER_TOKEN_NOT_A_SESSION", http.StatusUnauthorized)
	// BrokerTokenNotActive means the secrets broker does not hold the access token as live.
	BrokerTokenNotActive = both("BROKER_TOKEN_NOT_ACTIVE", http.StatusUnauthorized)
	// BrokerTokenProofInvalid refuses a missing or invalid DPoP proof.
	BrokerTokenProofInvalid = both("BROKER_TOKEN_PROOF_INVALID", http.StatusUnauthorized)
	// BrokerTokenRateLimited means too many access tokens were checked from the caller's address.
	// Retry-After tells the caller when to try again.
	BrokerTokenRateLimited = both("BROKER_TOKEN_RATE_LIMITED", http.StatusTooManyRequests)
	// BrokerUnavailable means the broker supplied no token judgment. brokerTokenActor carries
	// a broker-provided wait in Retry-After, rounded up to whole seconds; otherwise none.
	BrokerUnavailable = both("BROKER_UNAVAILABLE", http.StatusServiceUnavailable)
	CheckAmbiguous    = both("CHECK_AMBIGUOUS", http.StatusConflict)
	CheckContended    = both("CHECK_CONTENDED", http.StatusConflict)
	CheckProvedByCI   = both("CHECK_PROVED_BY_CI", http.StatusConflict)
	ClaimContended    = both("CLAIM_CONTENDED", http.StatusConflict)
	// CommentIDInput refuses a comment's {id} in a path that is neither a whole uuid nor a unique
	// prefix of one of 8 characters or more.
	CommentIDInput  = both("COMMENT_ID_INPUT", http.StatusBadRequest)
	CommentNotFound = both("COMMENT_NOT_FOUND", http.StatusNotFound)
	ComponentsInput = both("COMPONENTS_INPUT", http.StatusBadRequest)
	// DatabaseUnavailable is a request to a server that runs without its database, which answers
	// every route that needs it so.
	DatabaseUnavailable = both("DATABASE_UNAVAILABLE", http.StatusServiceUnavailable)
	DecisionBlockInBody = both("DECISION_BLOCK_IN_BODY", http.StatusBadRequest)
	DecisionChanged     = both("DECISION_CHANGED", http.StatusConflict)
	// DecisionsAreNodes refuses an upload or a create of a decisions document on an issue, and a
	// write of new text to an issue's decisions document once it is retired (api's
	// decisionsAreNodes): a decision is a `decision` block of the spec. It stays for good.
	DecisionsAreNodes      = both("DECISIONS_ARE_NODES", http.StatusConflict)
	DeleteContended        = both("DELETE_CONTENDED", http.StatusConflict)
	DeliveryNotConfigured  = both("DELIVERY_NOT_CONFIGURED", http.StatusNotFound)
	DeliverySettingsAccess = both("DELIVERY_SETTINGS_ACCESS", http.StatusConflict)
	DeliverySettingsInput  = both("DELIVERY_SETTINGS_INPUT", http.StatusBadRequest)
	DeployCommitUnknown    = both("DEPLOY_COMMIT_UNKNOWN", http.StatusBadRequest)
	DeployInput            = both("DEPLOY_INPUT", http.StatusBadRequest)
	DeployNotNewest        = both("DEPLOY_NOT_NEWEST", http.StatusConflict)
	DeploysOnlyToken       = both("DEPLOYS_ONLY_TOKEN", http.StatusForbidden)
	// DocNewerContent means the stored tree holds something this build does not know: a node,
	// mark or typed block that the schema does not name, an undeclared typed-block attribute
	// or a value its enum does not list. A newer build may have written it during a release.
	// This refusal takes precedence over [DocSchema] when the tree also holds a known element
	// in a broken shape.
	// Every operation that starts from the tree gets the same message. It names the unknown
	// element, asks the caller to try again in one minute and warns against replacing or
	// rebuilding the document, which would lose the element. An upload or replacement over it
	// is refused without changing the document, and settlement writes no version.
	// The document websocket upgrades and closes with contracts.DocumentNewerContentCloseCode
	// and DocumentNewerContentCloseReason before sync. Hocuspocus reconnects with backoff, so
	// the next connection may reach a build that understands the tree.
	DocNewerContent = both("DOC_NEWER_CONTENT", http.StatusConflict)
	// DocServiceUnavailable means a room or store could not serve the document. Retry it;
	// this is not [DocumentUnloadable] and does not call for a rebuild.
	DocServiceUnavailable = both("DOC_SERVICE_UNAVAILABLE", http.StatusServiceUnavailable)
	// DocumentDeletedSinceRead refuses a write of a document's content made at a count of deletes
	// other than the document's, from any caller but an earlier page, which EarlierPageRefused
	// answers (docs.ErrDocumentDeletedSinceRead). Nothing is written.
	DocumentDeletedSinceRead = both("DOCUMENT_DELETED_SINCE_READ", http.StatusConflict)
	// DocumentLive refuses a rebuild without deleting anything when a room still holds the
	// document, another rebuild is running, or the head moved. See docs.Service.holdRoomForRebuild
	// for room checks and docs.liveRebuildRefusal for the refusal text and advice. A rebuild
	// already in progress is reported without a saved version or repair advice.
	DocumentLive = both("DOCUMENT_LIVE", http.StatusConflict)
	// DocumentLoads refuses a rebuild because the durable history loads. Nothing is deleted.
	// The message names the latest saved version, says Dispatch only rebuilds a history that
	// cannot load, and tells the caller to stop and ask a person what to do. It offers no repair.
	DocumentLoads = both("DOCUMENT_LOADS", http.StatusConflict)
	// DocumentRetired refuses a write of new text to a retired document that is no decisions
	// document (api's documentRetiredRefusal).
	DocumentRetired = both("DOCUMENT_RETIRED", http.StatusConflict)
	// DocumentUnloadable means a document's stored history cannot load, so Dispatch cannot
	// read or open it. Rebuilding from the latest saved version discards every edit after that
	// version (POST /api/v1/artifacts/{id}/rebuild or POST /api/v2/artifacts/{id}/rebuilds).
	// A person decides whether to do it; this is the only refusal for which the dashboard offers
	// a rebuild. A room or store failure remains [DocServiceUnavailable] and can be retried.
	DocumentUnloadable = both("DOCUMENT_UNLOADABLE", http.StatusConflict)
	// DueDateInput refuses a due_date that is neither JSON null nor a calendar date in
	// YYYY-MM-DD form, from 0001-01-01 to 9999-12-31, that formats back to the original string
	// without trimming. This applies to POST /api/v1/issues and /api/v2/issues and PATCH on
	// their /{key} paths. The request writes nothing and appends no event.
	DueDateInput = both("DUE_DATE_INPUT", http.StatusBadRequest)
	// DurationInput refuses the hold-persistence test hook's duration that is not a positive Go
	// duration, such as "300ms".
	DurationInput = both("DURATION_INPUT", http.StatusBadRequest)
	// EarlierPageRefused refuses a write of document text from an earlier page, one that names its
	// build and not the document-delete capability (webcaps), to a document whose count of deletes
	// is above 0 (docs.ErrEarlierPageRefused); the document socket refuses such a page's upgrade
	// with it as plain text. Nothing is written.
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
	// FindCrossesSpan refuses a replace or delete whose find would lose a marked span's
	// formatting or remove a link under a different URL or title. It also refuses cutting
	// a link written as its own text, and splits that leave bold or italic markup on a space.
	// docs.ErrFindCrossesSpan defines the accepted replacement find and the refusal's advice.
	FindCrossesSpan   = both("FIND_CROSSES_SPAN", http.StatusBadRequest)
	FollowerForbidden = both("FOLLOWER_FORBIDDEN", http.StatusForbidden)
	FollowerInput     = both("FOLLOWER_INPUT", http.StatusBadRequest)
	FollowerNotFound  = both("FOLLOWER_NOT_FOUND", http.StatusNotFound)
	ForeignChildOpen  = both("FOREIGN_CHILD_OPEN", http.StatusConflict)
	// FrameInput refuses the agent stream test hook's frame that cannot be read or is not UTF-8
	// text, and a responder body that is not {"responding": bool}.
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
	// HandoffIDInput refuses a handoff id that is no whole uuid: a path's {id}, or one of the ids
	// the read of several handoffs' bodies names.
	HandoffIDInput  = both("HANDOFF_ID_INPUT", http.StatusBadRequest)
	HandoffInput    = both("HANDOFF_INPUT", http.StatusBadRequest)
	HandoffNotFound = both("HANDOFF_NOT_FOUND", http.StatusNotFound)
	// InsertDoesNotFit refuses an insert or move whose destination cannot hold its content
	// at the chosen anchor. docs.ErrInsertDoesNotFit defines the parent rule and alternative anchor.
	InsertDoesNotFit = both("INSERT_DOES_NOT_FIT", http.StatusBadRequest)
	// InternalError is a failure of the server's own, not of the request: a store, a service it
	// calls or its own code failed, or it wrote a refusal its API version does not answer. Its
	// message names no cause, which the server logs.
	//
	// It is not named after the code alone: the leak guard's private-host rule
	// (.github/private-names.toml, private_host_rule) reads a selector of that name followed by a
	// method call as a host under the internal domain, and refuses the push.
	InternalError   = both("INTERNAL", http.StatusInternalServerError)
	InvalidAdvances = both("INVALID_ADVANCES", http.StatusBadRequest)
	// InvalidAnchor requires a document artifact and exactly one nonempty quote or mark_id.
	// Only the quote form may carry occurrence.
	InvalidAnchor   = both("INVALID_ANCHOR", http.StatusBadRequest)
	InvalidAnswer   = both("INVALID_ANSWER", http.StatusBadRequest)
	InvalidArtifact = both("INVALID_ARTIFACT", http.StatusBadRequest)
	InvalidAsk      = both("INVALID_ASK", http.StatusBadRequest)
	// InvalidAskBlock refuses ask content that violates the document's ask-block rules, on
	// a new document or a replacement, including a replacement that repairs [DocSchema].
	InvalidAskBlock = both("INVALID_ASK_BLOCK", http.StatusBadRequest)
	// InvalidAskState refuses an ask list's state that is not all, open or answered.
	InvalidAskState = both("INVALID_ASK_STATE", http.StatusBadRequest)
	// InvalidAskThread refuses an issue's ask list's thread that is neither 1 nor absent.
	InvalidAskThread = both("INVALID_ASK_THREAD", http.StatusBadRequest)
	InvalidAuthor    = both("INVALID_AUTHOR", http.StatusBadRequest)
	InvalidBody      = both("INVALID_BODY", http.StatusBadRequest)
	// InvalidCheckBranches refuses a document write that adds or changes a check's branches
	// attribute to an empty list or one with an invalid entry: a literal Git branch name or
	// <owner>/<repo>:<branch> with a valid GitHub owner and repository name, the repository's
	// name not ending in .git in any letter case, entries separated by whitespace. The error names
	// the block and, if present, the invalid name. This build creates branches, so a write may add
	// or change it in any document. A build at version 18
	// reads branches and creates none: there a write that adds branches to a document that does
	// not already hold it is refused earlier as INVALID_MARKDOWN (an element that build cannot
	// create yet). A markdown round trip without new_document is judged as a replacement over a
	// document that already holds what the text holds.
	InvalidCheckBranches = both("INVALID_CHECK_BRANCHES", http.StatusBadRequest)
	// InvalidCICheck names the block and the first rule its ci_check or ci_repo breaks
	// (docs.CICheckRuleIn, docs.ciRepoRule and docs.introducedCIChecks). To make a check with a
	// recorded result CI-proved, use a new block ID and delete the old block. A check's ci_repo
	// names the repository at whose pull request heads Dispatch reads the check (for a CI-derived
	// check, the repository whose CI runs ci_check) and needs no ci_check, so it derives no CI
	// result on its own. Edits return this code directly, not [InvalidOp]. Browser writes repair
	// CI derivation and repository scope independently (docs.reconcileCICheckBlocks). A write
	// may not give a block a ci_check naming ci-ok (ci-ok, or ci-ok (<why>), contracts.NamesCIOK)
	// that the document before the write did not hold on it (docs.ciCheckRuleCIOK); settlement
	// removes each such ci_check that the document's newest version written before
	// contracts.CIOKEvidenceEnd did not hold, whoever wrote it.
	InvalidCICheck = both("INVALID_CI_CHECK", http.StatusBadRequest)
	// InvalidClosedBefore refuses an issue list's closed_before that is no RFC 3339 time.
	InvalidClosedBefore = both("INVALID_CLOSED_BEFORE", http.StatusBadRequest)
	// InvalidClosedSince refuses an issue list's closed_since that is no RFC 3339 time.
	InvalidClosedSince  = both("INVALID_CLOSED_SINCE", http.StatusBadRequest)
	InvalidClosedWindow = both("INVALID_CLOSED_WINDOW", http.StatusBadRequest)
	// InvalidComment refuses invalid comment input, including a reply_to that cannot identify
	// a comment on the same owner with a valid thread. A reply may target a non-root comment;
	// the server resolves the thread root and separately records the comment it answers.
	// For a reply's quote or occurrence, the message names the field: occurrence requires
	// quote and must be nonnegative; quote requires reply_to_block and must not be empty.
	InvalidComment  = both("INVALID_COMMENT", http.StatusBadRequest)
	InvalidDecision = both("INVALID_DECISION", http.StatusBadRequest)
	InvalidIssue    = both("INVALID_ISSUE", http.StatusBadRequest)
	InvalidIssueRef = both("INVALID_ISSUE_REF", http.StatusBadRequest)
	InvalidJSON     = both("INVALID_JSON", http.StatusBadRequest)
	InterruptInput  = both("INTERRUPT_INPUT", http.StatusBadRequest)
	InvalidKeep     = both("INVALID_KEEP", http.StatusBadRequest)
	// InvalidKeywordsOnly refuses a search's keywords_only that is not one true or false.
	InvalidKeywordsOnly = both("INVALID_KEYWORDS_ONLY", http.StatusBadRequest)
	// InvalidKind refuses a mark whose kind the route does not accept, listing the allowed
	// kinds. The decoder takes kind from the path when declared there, otherwise from
	// the body. See apiRoute.decoded.
	InvalidKind = both("INVALID_KIND", http.StatusBadRequest)
	// InvalidLimit refuses a query limit that is not one integer within the route's bounds
	// and names the bound (apiRoute.decoded).
	InvalidLimit = both("INVALID_LIMIT", http.StatusBadRequest)
	// InvalidMarkdown refuses caller Markdown that Proof cannot represent, such as a table row
	// with text outside its delimiter row's width (an unescaped pipe in code or a link can
	// split a cell). pmdoc.maxNesting counts quotes, lists and list items, typed blocks and
	// footnote definitions; maxTypedNesting also limits typed blocks independently of any
	// intervening blocks; maxInlineNesting limits a textblock's marks. A nesting refusal
	// names the line. A suggestion that fits by itself but makes the resulting document too
	// deeply nested is [InvalidOp] on replace_with, naming the resulting depth. Malformed
	// edit replacements also answer [InvalidOp].
	//
	// Invalid typed-block attributes are refused with their name and value. A block[] value
	// uses canonical block references separated by one space. A new pointer to an existing
	// block of a type its targets do not allow names the source block, attribute, reference,
	// target type and permitted types. POST /edits instead answers [InvalidOp] on attributes
	// for that pointer. A browser edit is not refused for a pointer.
	//
	// An upload is refused when it leaves an open anchor's quote only where its mark cannot
	// go: an ask in a code block, or an open ask, comment or suggestion in the front matter.
	// The message names the anchor, quote and place: move the text or resolve the anchor.
	// A copy in such a place beside the original is accepted and the anchor stays on the
	// original.
	InvalidMarkdown      = both("INVALID_MARKDOWN", http.StatusBadRequest)
	InvalidMessage       = both("INVALID_MESSAGE", http.StatusBadRequest)
	InvalidNumberProject = both("INVALID_NUMBER_PROJECT", http.StatusBadRequest)
	// InvalidOffset refuses a query offset that is not one nonnegative integer (apiRoute.decoded),
	// and an offset above 0 on a list whose rows move between two reads (positionField.Moves),
	// GET /api/v2/agents, whose OpenAPI entry states offset's maximum 0, naming after.
	InvalidOffset = both("INVALID_OFFSET", http.StatusBadRequest)
	// InvalidOp refuses a malformed document edit operation, including an invalid replacement
	// or a pointer with a disallowed target type (on attributes). It also refuses accepting
	// a suggestion that makes the document nest past its bound (on replace_with).
	InvalidOp           = both("INVALID_OP", http.StatusBadRequest)
	InvalidPrecondition = both("INVALID_PRECONDITION", http.StatusBadRequest)
	InvalidPriority     = both("INVALID_PRIORITY", http.StatusBadRequest)
	InvalidProject      = both("INVALID_PROJECT", http.StatusBadRequest)
	// InvalidQuery refuses an unreadable query or an inadmissible query value, naming the
	// key and what it accepts: an allowed enum member or sort field, true or false, an
	// RFC 3339 time, an integer in range, or one value for a key that may not repeat.
	// Decoded routes use [InvalidLimit] and [InvalidOffset] for their pagination bounds.
	// See apiRoute.decoded for which routes use the decoder. Delivery reads in both versions
	// can instead report this code in their handlers:
	// an invalid RFC 3339 from, to or at, or a window that is empty or exceeds
	// api.maxDeliveryWindow, gets this code.
	InvalidQuery      = both("INVALID_QUERY", http.StatusBadRequest)
	InvalidReference  = both("INVALID_REFERENCE", http.StatusBadRequest)
	InvalidRepository = both("INVALID_REPOSITORY", http.StatusBadRequest)
	InvalidResolution = both("INVALID_RESOLUTION", http.StatusBadRequest)
	InvalidReview     = both("INVALID_REVIEW", http.StatusBadRequest)
	InvalidRoleHolder = both("INVALID_ROLE_HOLDER", http.StatusBadRequest)
	// InvalidRouteStatus refuses an issue list's route_status that is not live,
	// holder_unresponsive, no_holder or unknown.
	InvalidRouteStatus = both("INVALID_ROUTE_STATUS", http.StatusBadRequest)
	// InvalidSessionID refuses an empty session_id on an agent artifact route, or one containing
	// /, ?, #, whitespace, a control character or another character that ends a reference
	// in text. No reference could name what the session owns. Nothing is written.
	InvalidSessionID = both("INVALID_SESSION_ID", http.StatusBadRequest)
	// InvalidSince refuses a since that is not one RFC 3339 time on the list of open asks, or no
	// event id on a read of references.
	InvalidSince      = both("INVALID_SINCE", http.StatusBadRequest)
	InvalidState      = both("INVALID_STATE", http.StatusBadRequest)
	InvalidStatus     = both("INVALID_STATUS", http.StatusBadRequest)
	InvalidSuggestion = both("INVALID_SUGGESTION", http.StatusBadRequest)
	// InvalidUpdatedSince refuses an issue list's or a search's updated_since that is no RFC 3339
	// time.
	InvalidUpdatedSince = both("INVALID_UPDATED_SINCE", http.StatusBadRequest)
	InvalidURL          = both("INVALID_URL", http.StatusBadRequest)
	// InvalidUTF8 refuses bytes PostgreSQL cannot store as text in a multipart upload's field,
	// Markdown file or binary file part's Content-Type ("file Content-Type"), or in an API
	// path or query parameter (for example %FF). JSON decoding replaces invalid UTF-8 with
	// U+FFFD rather than giving this code. As with [NULCharacter], the message names the
	// field and its one-based UTF-16 position; it also names the invalid byte. Nothing is written.
	InvalidUTF8    = both("INVALID_UTF8", http.StatusBadRequest)
	InvalidVersion = both("INVALID_VERSION", http.StatusBadRequest)
	IssueChanged   = both("ISSUE_CHANGED", http.StatusConflict)
	IssueClaimed   = both("ISSUE_CLAIMED", http.StatusConflict)
	IssueClosed    = both("ISSUE_CLOSED", http.StatusConflict)
	// IssueChecksNotPassing refuses a close while a merged issue has a check that does not pass.
	IssueChecksNotPassing = both("ISSUE_CHECKS_NOT_PASSING", http.StatusConflict)
	// IssueChecksUnreadable asks the client to retry when failed reads are the only reason to refuse the close.
	IssueChecksUnreadable = both("ISSUE_CHECKS_UNREADABLE", http.StatusServiceUnavailable)
	// IssueChecksChanged asks for a retry when the stored inputs to the close keep changing.
	IssueChecksChanged = both("ISSUE_CHECKS_CHANGED", http.StatusServiceUnavailable)
	// IssueCloseBasisChanged asks the caller to save a change of comparison basis separately.
	IssueCloseBasisChanged = both("ISSUE_CLOSE_BASIS_CHANGED", http.StatusConflict)
	// IssueNotFound also answers a caller that cannot see an issue, as AskNotFound (NotFound under
	// /api/v1) and ThreadNotFound answer one that cannot see an ask: the status, body and headers
	// of a row that does not exist, with nothing written (withinSeenTarget in api's
	// seen_target.go). Each route whose path names an ask by its id is held to it (every route
	// under /api/v1/asks/{id}, /api/v2/asks/{id} and /api/v1/me/asks/{id}, the marks of an ask and
	// of its thread at /api/v2/me/marks/ask/{id} and /api/v2/me/marks/thread/{id}, and
	// PUT /api/v1/me/threads/{id}/read), as is a comment's create on an issue (POST
	// /api/v1/issues/{key}/comments and its /api/v2 path), a reply in an ask's thread among them.
	// Who can see an ask or an issue is the access package's rule of that row
	// (access.ItemOwnerClause, access.IssueProjectClause): an ask by the project of its issue or
	// its document, and an ask on a file of an agent's conversation, which no project owns, by
	// that conversation's session. The check marks the request just inside the prefix layer and
	// runs the route as before; each read of the marked ask or issue by its id or key answers it
	// as one no row has, so every refusal made before that read is the missing one's, and the
	// Idempotency-Key layer records and replays the missing one's 404. A short ask id is held to
	// the same rule: one only such asks carry answers NotFound as a short id no ask has, and one
	// it shares with an ask the caller sees names that ask alone, never ID_AMBIGUOUS (refs'
	// andReads). A body that names the ask answers alike: an ask or a thread item of PATCH
	// /api/v2/me/marks, a reply: row of POST /api/v1/me/inbox/dismiss (a row the caller does not
	// hold), and a Define of an ask (POST /definitions with ask_id), which calls no model. A
	// project-scoped broker token whose person cannot see the project gets [ProjectScope], the
	// answer that token gets for an ask or an issue that does not exist. The lists are not held
	// to this check yet: the Inbox lists (GET /api/v1/me/replies, GET /api/v2/me/threads) still
	// show a person who once wrote in a private ask's thread that thread, with the ask's subject
	// and the first line of each later reply, and GET /api/v2/me/marks still lists that person's
	// marks on the ask and its thread, until row security covers those lists.
	IssueNotFound = both("ISSUE_NOT_FOUND", http.StatusNotFound)
	// IssueCreateScopeRequired refuses an issue create, in either API version, while
	// DISPATCH_ISSUE_CREATE_SCOPE is on, to a credential that holds neither the person scope nor
	// issue-create, or that holds issue-create without person and names a project other than the
	// create's, whatever actor the body names, and the opening of a project's outage issue that
	// DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS does not grant (refuseIssueCreateWithoutScope); its
	// challenge names issue-create. Nothing is written, so the request key is released
	// (storedAnswer).
	IssueCreateScopeRequired = both("ISSUE_CREATE_SCOPE_REQUIRED", http.StatusForbidden)
	JSONContentType          = both("JSON_CONTENT_TYPE", http.StatusUnsupportedMediaType)
	KeyNotReceiving          = both("KEY_NOT_RECEIVING", http.StatusNotFound)
	LabelsInput              = both("LABELS_INPUT", http.StatusBadRequest)
	LegionLabelNotPermitted  = both("LEGION_LABEL_NOT_PERMITTED", http.StatusForbidden)
	LegionNotConfigured      = both("LEGION_NOT_CONFIGURED", http.StatusNotFound)
	LegionSettingInput       = both("LEGION_SETTING_INPUT", http.StatusBadRequest)
	MentionInput             = both("MENTION_INPUT", http.StatusBadRequest)
	// MessageIDInput refuses a message's {id} in a path that is neither a whole uuid nor a unique
	// prefix of one of 8 characters or more.
	MessageIDInput  = both("MESSAGE_ID_INPUT", http.StatusBadRequest)
	MessageInput    = both("MESSAGE_INPUT", http.StatusBadRequest)
	MessageNotFound = both("MESSAGE_NOT_FOUND", http.StatusNotFound)
	// MessageTargetChanged refuses a message's create or Retry whose target changed while its
	// delivery was being recorded. No route answers it: no request sends its delivery, which the
	// relay sends after the request has answered.
	//
	// It stays declared because /api/v1's record of its codes (testdata/v1-codes.txt) holds it.
	MessageTargetChanged = both("MESSAGE_TARGET_CHANGED", http.StatusConflict)
	// NearCopyCheckIDInput refuses a near-copy check's {id} in a path that is no whole uuid.
	NearCopyCheckIDInput  = both("NEAR_COPY_CHECK_ID_INPUT", http.StatusBadRequest)
	NearCopyCheckNotFound = both("NEAR_COPY_CHECK_NOT_FOUND", http.StatusNotFound)
	NeedsInput            = both("NEEDS_INPUT", http.StatusBadRequest)
	// NegativeControlRequired is the 400 returned by a result write or dry run only for a
	// before_merge pass whose negative_control is absent, empty or whitespace alone.
	NegativeControlRequired = both("NEGATIVE_CONTROL_REQUIRED", http.StatusBadRequest)
	NotAnIssueMessage       = both("NOT_AN_ISSUE_MESSAGE", http.StatusConflict)
	NotAnswerer             = both("NOT_ANSWERER", http.StatusForbidden)
	// NotAuthor refuses an edit or deletion of a comment or issue message by anyone other than
	// its author. It also refuses rewording an ask by a caller who is neither its asking
	// session nor a credential with the person scope.
	NotAuthor   = both("NOT_AUTHOR", http.StatusForbidden)
	NotDocument = both("NOT_DOCUMENT", http.StatusBadRequest)
	// NotFound means the requested item was not found, or, in /api/v1, that no route serves
	// the method and path ("no route for …"). /api/v2 uses [NoRoute] for the latter.
	NotFound               = both("NOT_FOUND", http.StatusNotFound)
	NotPlanDocument        = both("NOT_PLAN_DOCUMENT", http.StatusConflict)
	NotRemovable           = both("NOT_REMOVABLE", http.StatusConflict)
	NotSpecDocument        = both("NOT_SPEC_DOCUMENT", http.StatusConflict)
	NoVerificationDocument = both("NO_VERIFICATION_DOCUMENT", http.StatusConflict)
	NoVersion              = both("NO_VERSION", http.StatusConflict)
	// NULCharacter refuses U+0000, which PostgreSQL cannot store in text or jsonb, in
	// a decoded API JSON body's strings (including member names), the fields or Markdown file
	// of a multipart upload, and API path and query parameters. The check does not depend on
	// whether the handler uses the field or member. The message names the location (for
	// example title, options[1].label, file, path parameter session_id or query parameter
	// label), escapes U+0000 in a supplied name as \u0000 and reports a one-based UTF-16
	// position. Nothing is written.
	// Browser edits to the live document use a different path: document reads and saved
	// versions replace U+0000 with U+FFFD, as CommonMark does, including in block IDs, anchor
	// quotes and ask questions and options. Plain quotes, # Title quotes and heading:
	// anchors match the normalized text.
	NULCharacter       = both("NUL_CHARACTER", http.StatusBadRequest)
	OAuthScopeRequired = both("OAUTH_SCOPE_REQUIRED", http.StatusForbidden)
	// OIDCIssuerUnavailable is a Kubernetes service-account token Dispatch could not judge, since
	// it has not yet discovered the token's issuer: the token is not refused, and the caller tries
	// again.
	OIDCIssuerUnavailable = both("OIDC_ISSUER_UNAVAILABLE", http.StatusServiceUnavailable)
	// OIDCTokenInvalid is a Kubernetes service-account token Dispatch verified and refused; the
	// message gives the reason.
	OIDCTokenInvalid = both("OIDC_TOKEN_INVALID", http.StatusUnauthorized)
	// OwnerInvalid refuses a read of comments, asks or anchors that does not name exactly one
	// issue or one document as their owner.
	OwnerInvalid = both("OWNER_INVALID", http.StatusBadRequest)
	// ParentContended is a PATCH whose issue's parent a concurrent reparent moved at every lock
	// attempt. The Legion daemon retries a status write it refuses rather than dropping it
	// (packages/daemon/internal/dispatch/types.go, ParentContended, which PermanentRefusal
	// reads), so the two spellings change together: no mechanism shares a value between the two
	// Go modules.
	ParentContended         = both("PARENT_CONTENDED", http.StatusConflict)
	ParentStatusConflict    = both("PARENT_STATUS_CONFLICT", http.StatusConflict)
	StatusChangeInput       = both("STATUS_CHANGE_INPUT", http.StatusBadRequest)
	StatusWriteInput        = both("STATUS_WRITE_INPUT", http.StatusBadRequest)
	StatusWriteNotPermitted = both("STATUS_WRITE_NOT_PERMITTED", http.StatusForbidden)
	// BrowserSignInRequired refuses a token on an operation restricted to a person signed in at a
	// browser: a confirmed box sign-in's token on any route whose declaration carries
	// CreatesCredential or CreatesCredentialStates (so only a human browser caller looks up or
	// decides a credential request or mints or changes a personal token).
	BrowserSignInRequired    = both("BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden)
	PushOff                  = both("PUSH_OFF", http.StatusNotFound)
	PushEndpointRefused      = both("PUSH_ENDPOINT_REFUSED", http.StatusBadRequest)
	PushSubscriptionNotFound = both("PUSH_SUBSCRIPTION_NOT_FOUND", http.StatusNotFound)
	// PauseArmed refuses a test hook's pause that is already armed: a live write's pause at that
	// document and point, or a pause of the task progress worker.
	PauseArmed = both("PAUSE_ARMED", http.StatusConflict)
	// PauseNotArmed refuses a test hook's wait for, or release of, a pause nobody armed.
	PauseNotArmed = both("PAUSE_NOT_ARMED", http.StatusNotFound)
	// PausePointInput refuses a live write pause test hook's point other than after-first-append
	// or after-commit.
	PausePointInput      = both("PAUSE_POINT_INPUT", http.StatusBadRequest)
	PlanApprovedByReview = both("PLAN_APPROVED_BY_REVIEW", http.StatusConflict)
	// PodViewUnavailable refuses a configured pod view that cannot read its bindings or series.
	PodViewUnavailable = both("POD_VIEW_UNAVAILABLE", http.StatusServiceUnavailable)
	PossibleDuplicate  = both("POSSIBLE_DUPLICATE", http.StatusConflict)
	PostDeleted        = both("POST_DELETED", http.StatusConflict)
	// PreconditionFailed means a write's precondition no longer holds. For
	// PUT /api/v2/comments/{id}/body, another save or block-index pass changed the body ETag
	// after the caller read it. Nothing is written; the message names the current ETag and
	// directs the caller to GET /api/v2/comments/{id}/body again (api.commentBodyMovedRefusal).
	PreconditionFailed = both("PRECONDITION_FAILED", http.StatusConflict)
	// WriteIDTaken refuses a marked status write (POST /api/v2/issues/{key}/status-writes) whose
	// write_id an event already carries, on that issue or another: Dispatch stores a given UUID on
	// at most one event (event_write_ids), so the write writes nothing. The Legion daemon names it
	// too (packages/daemon/internal/dispatch/types.go, WriteIDTaken) and reads the issue's log for
	// the event that carries its UUID, so the two spellings change together: no mechanism shares a
	// value between the two Go modules.
	WriteIDTaken = both("WRITE_ID_TAKEN", http.StatusConflict)
	// PriorityChanged refuses a patch whose expected title or description is not the one the
	// priority stores now: somebody else wrote it after the writer's edit began, and the patch
	// would write over that change unseen (the api package's priorityChangedRefusal).
	PriorityChanged = both("PRIORITY_CHANGED", http.StatusConflict)
	// PriorityExists refuses a create of an id the store already holds, as a project create
	// refuses a key it holds (ProjectExists): a second create would write its own history over
	// the first write's.
	PriorityExists = both("PRIORITY_EXISTS", http.StatusConflict)
	// PriorityInput refuses a body no priority can be written from: a title with nothing in it
	// or one longer than an issue title may be, an id the caller names that is no priority id, a
	// patch that names nothing to write, and a patch whose expected names an attribute the same
	// patch does not write.
	PriorityInput = both("PRIORITY_INPUT", http.StatusBadRequest)
	// PriorityNotFound answers a route addressed to an id no priority row carries: a write of
	// it, and the read of its history.
	PriorityNotFound = both("PRIORITY_NOT_FOUND", http.StatusNotFound)
	ProjectExists    = both("PROJECT_EXISTS", http.StatusConflict)
	ProjectNotFound  = both("PROJECT_NOT_FOUND", http.StatusNotFound)
	// ProjectScope refuses a write the caller's credential does not cover: an object of another
	// project, or one the scope check could not resolve to the caller's own.
	ProjectScope = both("PROJECT_SCOPE", http.StatusForbidden)
	// ProjectScopeDeployment refuses a project-scoped caller a write that belongs to the
	// deployment rather than to any one project.
	ProjectScopeDeployment = both("PROJECT_SCOPE_DEPLOYMENT", http.StatusForbidden)
	// RestrictedMember refuses a restricted member a route that holds rows of projects it may not
	// see and no rule of its own for them, among them every route whose rows are not yet held to
	// what its caller sees (holdToSight, sightUntilPrivate), which admits every full member.
	RestrictedMember = both("RESTRICTED_MEMBER", http.StatusForbidden)
	// ProofStoreUnavailable is Dispatch's own DPoP proof store (dpopreplay.DPoPProofs) failing to
	// record a broker token's proof, or not answering within its bound: the request was never
	// judged and nothing ran, so it is a 503 that asks the caller to come back, and it names the
	// proof store rather than the secrets broker, whose answer about the token was already in
	// hand (brokerTokenActor).
	ProofStoreUnavailable = both("PROOF_STORE_UNAVAILABLE", http.StatusServiceUnavailable)
	// QueuedOnBus is the queued-messages test hook's read on a process that publishes a queued
	// message to NATS, where the stream holds it (#4088).
	QueuedOnBus = both("QUEUED_ON_BUS", http.StatusNotFound)
	// RankContended refuses a board move with nothing applied: one between equal neighbours while
	// a live process of an earlier release serves (boardrank.ProbeOlderRelease), or any move whose
	// placement changed three times under it. The caller can retry.
	RankContended = both("RANK_CONTENDED", http.StatusConflict)
	// RankInput refuses a move to a place the order does not have, which is the code and the
	// wording the issue board's own drag is refused with (the api package's issue_rank.go).
	RankInput         = both("RANK_INPUT", http.StatusBadRequest)
	ReasonRequired    = both("REASON_REQUIRED", http.StatusBadRequest)
	ReferencesTimeout = both("REFERENCES_TIMEOUT", http.StatusServiceUnavailable)
	// ReplaceFields refuses a replace with missing or null with, or with any member other
	// than op, find, with and occurrence, whatever its value. Nothing in the batch is written.
	// An explicit with: "" deletes the match. The refusal names the operation and every
	// offending member, explaining the effect of omitting with when it is missing.
	ReplaceFields  = both("REPLACE_FIELDS", http.StatusBadRequest)
	ReplyForbidden = both("REPLY_FORBIDDEN", http.StatusForbidden)
	// RequestBodyUnreadable refuses a request whose body could not be read to its end.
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
	// ResultIDInput refuses a result's {id} in a path that is no whole uuid.
	ResultIDInput   = both("RESULT_ID_INPUT", http.StatusBadRequest)
	ResultInput     = both("RESULT_INPUT", http.StatusBadRequest)
	ResultNotFound  = both("RESULT_NOT_FOUND", http.StatusNotFound)
	ResultRetracted = both("RESULT_RETRACTED", http.StatusConflict)
	// ResultsOnlyToken refuses a CI job's results token on a route that states neither
	// ResultsScope nor CallerIntrospection (refuseLimitedToken).
	ResultsOnlyToken         = both("RESULTS_ONLY_TOKEN", http.StatusForbidden)
	RetractionForbidden      = both("RETRACTION_FORBIDDEN", http.StatusForbidden)
	RetractionInput          = both("RETRACTION_INPUT", http.StatusBadRequest)
	ReviewVersionMoved       = both("REVIEW_VERSION_MOVED", http.StatusConflict)
	RoleHolderForbidden      = both("ROLE_HOLDER_FORBIDDEN", http.StatusForbidden)
	RoleHolderNotProven      = both("ROLE_HOLDER_NOT_PROVEN", http.StatusForbidden)
	RouteChanged             = both("ROUTE_CHANGED", http.StatusConflict)
	RouteInvalid             = both("ROUTE_INVALID", http.StatusBadRequest)
	RunIDInput               = both("RUN_ID_INPUT", http.StatusBadRequest)
	SearchCoverageFoldBehind = both("SEARCH_COVERAGE_FOLD_BEHIND", http.StatusServiceUnavailable)
	SearchCoverageNotFilled  = both("SEARCH_COVERAGE_NOT_FILLED", http.StatusServiceUnavailable)
	SearchCoverageTimeout    = both("SEARCH_COVERAGE_TIMEOUT", http.StatusServiceUnavailable)
	SearchBusy               = both("SEARCH_BUSY", http.StatusServiceUnavailable)
	// SearchItemsNotFilled refuses a search of the present before its search statements when
	// searchItemsReady finds the search_items fill unfinished or its record missing. The search
	// reads around indexes still being built (prepareSearchOfThePresent). A search at a past
	// time reads none of this table and is never refused with it.
	SearchItemsNotFilled = both("SEARCH_ITEMS_NOT_FILLED", http.StatusServiceUnavailable)
	SearchTimeout        = both("SEARCH_TIMEOUT", http.StatusServiceUnavailable)
	// SessionGroupIDInput refuses a session group's {id} in a path that is no uuid.
	SessionGroupIDInput            = both("SESSION_GROUP_ID_INPUT", http.StatusBadRequest)
	SessionGroupInput              = both("SESSION_GROUP_INPUT", http.StatusBadRequest)
	SessionGroupNameIsSessionTitle = both("SESSION_GROUP_NAME_IS_SESSION_TITLE", http.StatusConflict)
	SessionGroupNameTaken          = both("SESSION_GROUP_NAME_TAKEN", http.StatusConflict)
	SessionIDInput                 = both("SESSION_ID_INPUT", http.StatusBadRequest)
	SessionInGroup                 = both("SESSION_IN_GROUP", http.StatusConflict)
	SessionRequired                = both("SESSION_REQUIRED", http.StatusBadRequest)
	// SessionScope refuses a caller whose credential proved one session a write addressed to
	// another session's own rows.
	SessionScope = both("SESSION_SCOPE", http.StatusForbidden)
	// ShuttingDown refuses a new subscription to Dispatch's event stream on a process that is
	// shutting down.
	ShuttingDown = both("SHUTTING_DOWN", http.StatusServiceUnavailable)
	// SlowWriteCutOff is a write the slow-write test hook delayed whose request ended before the
	// delay did: the handler never ran, nothing is written, and the Idempotency-Key is released.
	SlowWriteCutOff = both("SLOW_WRITE_CUT_OFF", http.StatusServiceUnavailable)
	SnoozeInput     = both("SNOOZE_INPUT", http.StatusBadRequest)
	SourceAccess    = both("SOURCE_ACCESS", http.StatusConflict)
	SourceInput     = both("SOURCE_INPUT", http.StatusBadRequest)
	SourceNotFound  = both("SOURCE_NOT_FOUND", http.StatusNotFound)
	// SpecForm is an approval request or an approval whose document breaks the form of The Spec
	// (spec_form.go), written whole with its findings (writeHandlerError).
	SpecForm           = both("SPEC_FORM", http.StatusConflict)
	StateStale         = both("STATE_STALE", http.StatusConflict)
	StreamUnavailable  = both("STREAM_UNAVAILABLE", http.StatusServiceUnavailable)
	SubscriberNotFound = both("SUBSCRIBER_NOT_FOUND", http.StatusNotFound)
	SummaryInput       = both("SUMMARY_INPUT", http.StatusBadRequest)
	// TableWidth refuses a table-row fragment with text in a cell beyond the target table's
	// width. Blank cells beyond that width are dropped.
	TableWidth = both("TABLE_WIDTH", http.StatusBadRequest)
	// TargetAmbiguous means an anchor or edit quote has several matches with no occurrence.
	// Edit quotes count only matches contained in one textblock, and return candidate ranges
	// and context. A reply_to_block or in_reply_to_block quote instead reports no candidates.
	TargetAmbiguous = both("TARGET_AMBIGUOUS", http.StatusConflict)
	// TargetNotFound means an anchor or edit quote has no match, or a reply's quote does not
	// occur in its reply_to_block or in_reply_to_block or the occurrence is past its last match.
	// The v1 block read also uses this wire name for [BlockNotFound].
	TargetNotFound = both("TARGET_NOT_FOUND", http.StatusNotFound)
	// TargetSpansBlocks refuses an edit quote whose every match crosses textblock boundaries.
	TargetSpansBlocks = both("TARGET_SPANS_BLOCKS", http.StatusBadRequest)
	// TestHookFailed is a test hook that failed: a document test hook's failure, or a call to
	// every process of the server that one of them could not read or answer.
	TestHookFailed = both("TEST_HOOK_FAILED", http.StatusInternalServerError)
	// TestHooksOff refuses a document test hook on a server whose document service runs without
	// its test hooks.
	TestHooksOff = both("TEST_HOOKS_OFF", http.StatusNotFound)
	// NothingToAge refuses the GitHub state test hook's aging of durable GitHub state when no such
	// state matches.
	NothingToAge    = both("NOTHING_TO_AGE", http.StatusNotFound)
	ThreadForbidden = both("THREAD_FORBIDDEN", http.StatusForbidden)
	// ThreadIDInput refuses a thread's {id} in a path that is no whole uuid.
	ThreadIDInput = both("THREAD_ID_INPUT", http.StatusBadRequest)
	// TokenIDInput refuses an agent token's {id} in a path that is no whole uuid.
	TokenIDInput = both("TOKEN_ID_INPUT", http.StatusBadRequest)
	// TokenExpired is a personal agent token used at or after its expiry: its owner mints a new one
	// in Settings.
	TokenExpired = both("TOKEN_EXPIRED", http.StatusUnauthorized)
	// TokenRevoked is a personal agent token that has been revoked.
	TokenRevoked     = both("TOKEN_REVOKED", http.StatusUnauthorized)
	TokenScopesInput = both("TOKEN_SCOPES_INPUT", http.StatusBadRequest)
	// TransactionOutcomeUnknown is a write whose bound of one server transaction ended while its
	// COMMIT ran, so it may stand: a read shows whether it does.
	TransactionOutcomeUnknown = both("TRANSACTION_OUTCOME_UNKNOWN", http.StatusServiceUnavailable)
	// TransactionTimeout is a write whose transaction was stopped at the bound of one server
	// transaction before its COMMIT, so it rolled back and wrote nothing.
	TransactionTimeout = both("TRANSACTION_TIMEOUT", http.StatusServiceUnavailable)
	TurnRequiresAsk    = both("TURN_REQUIRES_ASK", http.StatusBadRequest)
	// Unauthorized is a credential Dispatch does not know: an Authorization header with no bearer
	// token, a bearer that names no token Dispatch holds, a DPoP token to a Dispatch with no
	// secrets broker, or a service-account token outside the one route it may call.
	Unauthorized = both("UNAUTHORIZED", http.StatusUnauthorized)
	UnknownCheck = both("UNKNOWN_CHECK", http.StatusBadRequest)
	// VersionNotFound is a version of a document that it does not have: the 404 of a /api/v2 path
	// that names one, of the form of The Spec's read of a version in either version (spec_form.go),
	// which /api/v1 answers under the same name, and of the version a Define body names
	// (definitions.go) in both.
	VersionNotFound = both("VERSION_NOT_FOUND", http.StatusNotFound)
	// WaitInput refuses the live write pause test hook's wait that is not a positive Go duration,
	// such as "10s".
	WaitInput = both("WAIT_INPUT", http.StatusBadRequest)
	// WebBuildRequired refuses a signed-in page's upgrade to the live socket that names no build
	// in web_build.
	WebBuildRequired = both("WEB_BUILD_REQUIRED", http.StatusBadRequest)
)

// The refusals of an opened hit, POST /api/v1/search-records/{id}/opened-hits and its /api/v2
// path, the hit a person opened from a search's answer in the command bar (the api package's
// search_opened_hits.go). One row serves both versions, so both answer each code alike.
var (
	// SearchRecordNotFound answers an {id} that names no search record: an id no search made, or
	// the id of a search whose record is not stored yet, since a search stores its record only once
	// it has answered. The command bar sends a hit this refuses once more, a second later, under a
	// new Idempotency-Key.
	SearchRecordNotFound = both("SEARCH_RECORD_NOT_FOUND", http.StatusNotFound)
	// SearchRecordNotYours refuses a hit of a search another caller made: the record's caller kind
	// and id are not the caller's, compared as both are stored: cut as the request's access-log
	// line cuts them, and, where the id holds text a column cannot store, with each run of bytes
	// that are not UTF-8, and each U+0000, replaced by U+FFFD before the cut.
	SearchRecordNotYours = both("SEARCH_RECORD_NOT_YOURS", http.StatusForbidden)
	// OpenedHitNotAtRank refuses a hit the search's record does not hold at its rank: no result of
	// the hit's kind and id at its place in the answer's results plus the answer's offset.
	OpenedHitNotAtRank = both("OPENED_HIT_NOT_AT_RANK", http.StatusConflict)
	// SearchRecordsWindowOver24Hours refuses a read of the search records whose window is no window
	// of at most 24 hours: from or to left out, or to more than 24 hours after from, so no read
	// counts or scans more than one day of records.
	SearchRecordsWindowOver24Hours = both("SEARCH_RECORDS_WINDOW_OVER_24_HOURS", http.StatusBadRequest)

	// The refusals writeHandlerError answers from graphstore's write checks: both versions'
	// write paths reach writeHandlerError, so both answer each code alike.
	// AuthorNamesNobody refuses author-only visibility when graphstore.ProvesAuthor cannot
	// distinguish the credential's author, as with the deployment's shared bearer.
	AuthorNamesNobody = both("AUTHOR_NAMES_NOBODY", http.StatusForbidden)
	// InvalidAttributeValue refuses a node state or visibility outside the values the
	// attribute takes. graphstore.InvalidAttributeValueError names the attribute and values.
	InvalidAttributeValue = both("INVALID_ATTRIBUTE_VALUE", http.StatusBadRequest)
	// InvalidPointer refuses a tuple whose ends or target violate graphstore.pointerRules.
	// graphstore.InvalidPointerError names the tuple and its admitted targets.
	InvalidPointer = both("INVALID_POINTER", http.StatusBadRequest)
	// PointerAlreadyAsserted refuses a second lens kind or a move away from pre-mortem.
	// graphstore.PointerAlreadyAssertedError reveals nothing beneath the lens.
	PointerAlreadyAsserted = both("POINTER_ALREADY_ASSERTED", http.StatusConflict)
	// SupertagNotHeld refuses a node of a type the store holds no supertag row of: the message
	// names each type, and nothing of the write is stored.
	SupertagNotHeld = both("SUPERTAG_NOT_HELD", http.StatusConflict)
	// VisibilityNotAdmitted refuses author-only visibility for a kind whose readers do not
	// all bind the author predicate (graphstore.AdmitAuthorOnly and refs.nodeRegistry).
	VisibilityNotAdmitted = both("VISIBILITY_NOT_ADMITTED", http.StatusBadRequest)
	// VisibilityWiderThanParent refuses a project-visible node under or on an author-only
	// node. graphstore.VisibilityWiderThanParentError names both nodes; nothing is written.
	VisibilityWiderThanParent = both("VISIBILITY_WIDER_THAN_PARENT", http.StatusBadRequest)
)

// The codes the contracts package names for its clients, whose names are those constants, so a
// client's code and the server's cannot drift apart.
var (
	KeyReused = both(contracts.IdempotencyKeyReused, http.StatusUnprocessableEntity)
	// KeyInFlight refuses a repeat under an Idempotency-Key whose first request is still running,
	// ended while the repeat's body arrived, or was taken over by another attempt: this one was not
	// run, and the client asks again under the same key.
	KeyInFlight = both(contracts.IdempotencyKeyInFlight, http.StatusConflict)
	// KeyCommitted refuses a repeat under an Idempotency-Key whose first request's write landed and
	// whose answer was lost: Dispatch does not run it again and has no answer to replay.
	KeyCommitted = both(contracts.IdempotencyKeyCommitted, http.StatusConflict)
	// KeyInvalid refuses an Idempotency-Key sent more than once, or one that is not 1 to
	// contracts.IdempotencyKeyMax letters, digits, '.', '_', ':' or '-', bare or in double quotes.
	KeyInvalid = both(contracts.IdempotencyKeyInvalid, http.StatusBadRequest)
	// IDAmbiguous means an ID prefix has several matches and no exact match wins (refs.ResolvePrefix).
	// The caller can supply more of the ID. The response lists matches as refs.Candidate,
	// with first_line omitted for direct messages the caller cannot read (refs.Viewer).
	// See api.server.resolveIDPrefixes for path values and api.server.wholeID for reference queries.
	// Path resolution does not rewrite body IDs or artifact query filters.
	IDAmbiguous = both(contracts.IDAmbiguous, http.StatusConflict)
	// SignInRequired refuses a write by a credential that acts for a service and no person, such
	// as an access token the secrets broker issued to a machine nobody has signed in on: nobody
	// would stand behind the write. `agent-secrets login` on that machine signs a person in.
	SignInRequired = both(contracts.DispatchSignInRequired, http.StatusForbidden)
	// LoginChanged refuses a write whose Dispatch-Login header names a person the request is not
	// signed in as: the page sent the login of whoever pressed the write, and another tab has
	// signed someone else in since. Nothing runs, and the request's Idempotency-Key is untouched.
	LoginChanged = both(contracts.DispatchLoginChanged, http.StatusConflict)
	// ReadOnlyToken is a read-only token's call of a route outside the read class and
	// caller-introspection routes (refuseLimitedToken).
	ReadOnlyToken = both(contracts.DispatchReadOnlyToken, http.StatusForbidden)
	// ApproveOnlyToken is an approve-only token's call outside the approve list and
	// caller-introspection routes (refuseLimitedToken), its send of a state of a route that takes
	// several by state that the list does not give it (gateApproveOnlyStates), or its answer of
	// an ask that is no approval request (approveOnlyAnswerRefusal, gateApproveOnlyAskAnswer).
	ApproveOnlyToken = both(contracts.DispatchApproveOnlyToken, http.StatusForbidden)
	// DelegationOnlyToken is a delegated token's call of a route its delegation does not admit
	// (delegationAdmits, refuseLimitedToken), or its write of a body, anchor, target or delivery
	// outside its operation and project (gateDelegatedWrite, projectScopeRefusal); the message
	// names the reason (delegationRefusal in api/delegation_policy.go).
	DelegationOnlyToken = both(contracts.DispatchDelegationOnlyToken, http.StatusForbidden)
	// PersonPodToken is a decision on a person's ask, an answer, an approval, a decline, a hand-on
	// to another person or the close of another session's approval request, under a token the
	// secrets broker minted for a person's pod (model.Credential.PersonPod): the pod's agent acts
	// for its person, and the decision is that person's own, so nothing is recorded (recordAnswer,
	// recordDecline, handAskOn, recordResolution).
	PersonPodToken = both("PERSON_POD_TOKEN", http.StatusForbidden)
	// AsOfTokenNotServed refuses a read-only token that reads Dispatch as of a past time (a cut) on
	// a route that holds no past answer: the live socket, and a read that holds no history.
	AsOfTokenNotServed = both(contracts.DispatchAsOfTokenNotServed, http.StatusForbidden)
	// AsOfNotServed is an as_of sent to a row that holds no history (asOfGate): a /api/v1 route
	// that does not answer as_of, and a row of the INFRA-979 tree at either path, whose query the
	// decoder does not read. Another /api/v2 row refuses as_of as it refuses any key it does
	// not declare (QueryKeyUnknown).
	AsOfNotServed = both(contracts.DispatchAsOfNotServed, http.StatusBadRequest)
	// CheckStatesUnsettled is a test handoff whose issue still owes, past the handoff's wait, a
	// check state its results changed: nothing is recorded. This build never answers it: its test
	// handoff waits for nothing (recordHandoff), as legion-envoy-v37.0.0's does, so no route of it
	// declares the refusal, and the code stays defined for the release that waits again. The keyed
	// layer stores it under the request's Idempotency-Key on every route, as it stores the other 5xx
	// only of a run that keeps its failure (storedAnswer), so a repeat under that key is answered it
	// again and never writes the handoff after a later settle.
	CheckStatesUnsettled = both(contracts.CheckStatesUnsettled, http.StatusServiceUnavailable)
	// The refusals of a write of a step record (steps.go), which the Legion daemon reads to end a
	// row on.
	StepInput      = both(contracts.StepInputCode, http.StatusBadRequest)
	StepWriter     = both(contracts.StepWriterCode, http.StatusForbidden)
	StepOtherIssue = both(contracts.StepOtherIssueCode, http.StatusConflict)
	// The refusals of a write of a plan (plans.go) beside the step write's STEP_WRITER, which the
	// Legion daemon reads to end a row on.
	PlanInput      = both(contracts.PlanInputCode, http.StatusBadRequest)
	PlanOtherIssue = both(contracts.PlanOtherIssueCode, http.StatusConflict)

	// AnswerNotKept answers a repeat of a keyed write whose first answer could not be kept, with
	// the status that first answer had (request_keys.go): its status is the call's, so
	// writeErrorAt writes it.
	AnswerNotKept = statusFromCall(contracts.IdempotencyAnswerNotKept, "Answer Not Kept")
)

// The identity layer's codes, which an authenticated route answers a caller that does not
// resolve with (identity.Refusal): no person, a sign-in issuer that cannot be reached, and any
// other failure of the identity itself.
var (
	// NoIdentity is a request that proves no person: no sign-in cookie or header, a session that
	// has ended, or a person whose membership could not be confirmed.
	NoIdentity = both("NO_IDENTITY", http.StatusUnauthorized)
	// SigninUnavailable is a request whose sign-in needed the sign-in issuer while it could not be
	// reached: the person stays signed in, and the first request after the issuer answers is
	// served.
	SigninUnavailable = both("SIGNIN_UNAVAILABLE", http.StatusServiceUnavailable)
	// IdentityError is any other failure to resolve the person a request comes from, such as a
	// server with no identity service.
	IdentityError = both("IDENTITY_ERROR", http.StatusInternalServerError)
)

// The router's codes, which it writes in front of the routes, /api/v2 and /api/v1 alike.
var (
	// OriginRefused is the cookie-origin guard's 403 for a write a session cookie carries from
	// another origin, which answered no code before /api/v2 (R3.2).
	OriginRefused = both("ORIGIN_REFUSED", http.StatusForbidden)
	// HostMismatch is dev sign-in mode's 421 for a request whose Host is not the dashboard's
	// origin.
	HostMismatch = both("HOST_MISMATCH", http.StatusMisdirectedRequest)
	// ForwardedForInvalid is the 400 the router answers a
	// request from a trusted proxy (DISPATCH_TRUSTED_PROXY_RANGES) whose X-Forwarded-For that proxy
	// could not have written (routes' resolveClientAddress).
	ForwardedForInvalid = both("FORWARDED_FOR_INVALID", http.StatusBadRequest)
)

// The codes of a person's Rewrite and Define (the api package's ask_rewrite.go, definitions.go and
// reader_words.go) and of the test model hook (test_model.go). Each of their routes is a row served
// at /api/v1 and /api/v2 by one declaration, so each code answers alike in both versions.
var (
	// RewriteNoModel and DefineNoModel answer a Rewrite and a Define on a deployment that sets no
	// model group for them (DISPATCH_REWRITE_DEFINE_MODEL_*).
	RewriteNoModel = both("REWRITE_NO_MODEL", http.StatusServiceUnavailable)
	DefineNoModel  = both("DEFINE_NO_MODEL", http.StatusServiceUnavailable)
	// RewriteInstructionsTooLong refuses a Rewrite whose instructions pass their bound, before a
	// run starts.
	RewriteInstructionsTooLong = both("REWRITE_INSTRUCTIONS_TOO_LONG", http.StatusBadRequest)
	// DefinitionInput refuses a Define no definition can be made of: no words, too many or too
	// long selections, neither or both of an ask and a document, a document with no words, or a
	// version with an ask that is no decision block's.
	DefinitionInput = both("DEFINITION_INPUT", http.StatusBadRequest)
	// DefinitionNotFound is a definition's {id} that names none of the caller's own definitions:
	// another person's answers it too, so an id tells nobody whose it is.
	DefinitionNotFound = both("DEFINITION_NOT_FOUND", http.StatusNotFound)
	// DefinitionAnswerLate is the asking session's answer to a definition's side question after
	// the side question's wait ended.
	DefinitionAnswerLate = both("DEFINITION_ANSWER_LATE", http.StatusConflict)
	// ReaderWordsForbidden refuses a person who reads another person's recorded words.
	ReaderWordsForbidden = both("READER_WORDS_FORBIDDEN", http.StatusForbidden)
	// TestModelRefused refuses a request whose Dispatch-Test-Model header names a test model, on
	// a server without its test hooks or naming one DISPATCH_TEST_MODELS does not list.
	TestModelRefused = both("TEST_MODEL_REFUSED", http.StatusBadRequest)
)

// The codes of who may see a project and who changes that: a project's access (the api package's
// project_access.go), the members (members.go), the secrets broker's access answers
// (access_answer.go), and the list of projects a personal token's mint gives it (tokenProjects).
// Each of their routes is a row served at /api/v1 and /api/v2 by one declaration, and the
// token's mint answers alike at both, so each code answers alike in both versions.
var (
	// ProjectAccessInput refuses an access write that names neither an owner nor a visibility, a
	// visibility that is neither public nor private, or a person by no email.
	ProjectAccessInput = both("PROJECT_ACCESS_INPUT", http.StatusBadRequest)
	// ProjectOwnerRequired refuses an access write by a caller who sees the project and is neither
	// an administrator (DISPATCH_ADMINS) nor its owner while a full member.
	ProjectOwnerRequired = both("PROJECT_OWNER_REQUIRED", http.StatusForbidden)
	// OwnerNotAllowed refuses a transfer to a new owner who is no full member who has signed in.
	OwnerNotAllowed = both("OWNER_NOT_ALLOWED", http.StatusBadRequest)
	// AccessListFull refuses a person added to an access list that names its most already.
	AccessListFull = both("ACCESS_LIST_FULL", http.StatusConflict)
	// MachineLoginApprovalInFlight refuses a removal from an access list that owes the person's
	// machine logins a revocation while an approval of theirs is being relayed to the secrets
	// broker (store.ErrMachineLoginApprovalInFlight); the removal is tried again.
	MachineLoginApprovalInFlight = both("MACHINE_LOGIN_APPROVAL_IN_FLIGHT", http.StatusConflict)
	// AdminRequired refuses a member route to a caller who acts for no administrator.
	AdminRequired = both("ADMIN_REQUIRED", http.StatusForbidden)
	// MemberInput refuses a member write naming a person by no email, or a kind that is neither
	// full nor restricted.
	MemberInput = both("MEMBER_INPUT", http.StatusBadRequest)
	// MemberNotFound is a member write naming an email nobody has signed in with.
	MemberNotFound = both("MEMBER_NOT_FOUND", http.StatusNotFound)
	// MemberOwns refuses making a person restricted while they own a project or an access group,
	// since only a full member owns one.
	MemberOwns = both("MEMBER_OWNS", http.StatusConflict)
	// AccessAccountRequired refuses an access answer to a caller that is no verified service
	// account DISPATCH_ACCESS_ACCOUNTS names.
	AccessAccountRequired = both("ACCESS_ACCOUNT_REQUIRED", http.StatusForbidden)
	PrivacyStoreRequired  = both("PRIVACY_STORE_REQUIRED", http.StatusForbidden)
	PrivacyRevisionStale  = both("PRIVACY_REVISION_STALE", http.StatusConflict)
	// TokenProjectsInput refuses a personal token's list of projects: more than the most a token
	// lists, a project the minting credential does not see or no project holds, or a list on a
	// read-only token.
	TokenProjectsInput = both("TOKEN_PROJECTS_INPUT", http.StatusBadRequest)
	// ProjectsRequired refuses a restricted member's personal token that lists no project.
	ProjectsRequired = both("PROJECTS_REQUIRED", http.StatusBadRequest)
	// PrivateSwitchUnavailable refuses every switch of a project to private, which no release
	// before E6b's makes.
	PrivateSwitchUnavailable = both("PRIVATE_SWITCH_UNAVAILABLE", http.StatusConflict)
	// RestrictedMemberUnavailable refuses every making of a person into a restricted member, which
	// no release before E6b's makes.
	RestrictedMemberUnavailable = both("RESTRICTED_MEMBER_UNAVAILABLE", http.StatusConflict)
)

// The codes /api/v1 wrote at two statuses, or for two conditions /api/v2 tells apart: a
// constant with the v1 name and status its sites wrote, and a v2 name of its own.
var (
	// CapExceeded is a field, a block or a count past its cap (capExceededError,
	// countExceededError, blockBoundError).
	CapExceeded = both("CAP_EXCEEDED", http.StatusBadRequest)
	// CapExceededTooLarge is a body, an upload or a document past its size bound, which /api/v1
	// answered with the field cap's code at 413. /api/v2 answers it as it answers a JSON body past
	// its bound (RequestTooLarge).
	CapExceededTooLarge = renamed("CAP_EXCEEDED", http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")

	// FileStoreUnavailable is a file store that failed the read or the write asked of it.
	FileStoreUnavailable = both("FILE_STORE_UNAVAILABLE", http.StatusBadGateway)
	// FileStoreUnconfigured is a file whose bytes are in a store this server is not configured to
	// read, which /api/v1 answered under the failing store's code at 503.
	FileStoreUnconfigured = renamed("FILE_STORE_UNAVAILABLE", http.StatusServiceUnavailable, "FILE_STORE_UNCONFIGURED")

	// DocSchema means the stored tree is outside the Proof schema, for example past
	// pmdoc.MaxTreeDepth or the node or mark attribute nesting limits (maxNodeAttrNesting and
	// maxMarkAttrNesting). Settlement writes no version. Operations starting from the stored
	// tree, including text and block reads, edits and named versions, get the same refusal;
	// a tree the request itself made is a server fault ([DocSchemaInternal]).
	// The message explains that replacing the document with Markdown under the same name
	// discards everything the Markdown omits and a person decides whether to do it. The
	// upload must preserve every open ask block and satisfy the same ask-content rules as a
	// new document ([InvalidAskBlock]).
	// The document websocket upgrades and closes with contracts.DocumentSchemaCloseCode
	// and DocumentSchemaCloseReason before sync, so the editor never receives a tree it
	// might normalize and write back.
	DocSchema = both("DOC_SCHEMA", http.StatusConflict)
	// DocSchemaInternal is a tree outside the Proof schema that the request itself produced,
	// not a stored tree ([DocSchema]). This is a server fault: /api/v1 answers DOC_SCHEMA
	// at 500 and /api/v2 answers INTERNAL.
	DocSchemaInternal = renamed("DOC_SCHEMA", http.StatusInternalServerError, "INTERNAL")

	// ParentInput is a parent the request names that cannot be the issue's parent: a value that is
	// no issue key or is blank, the issue itself, or an issue that does not exist, which is also
	// how an issue of a private project answers a credential that names another project.
	ParentInput = both("PARENT_INPUT", http.StatusBadRequest)
	// ParentCycle is a parent that would make the issue its own ancestor (validateIssueParent).
	// /api/v2 answers a loop through parents and a loop through dependencies with one code (R7).
	ParentCycle = renamed("PARENT_INPUT", http.StatusConflict, "ISSUE_CYCLE")
	// ParentTooDeep is a parent that would put an issue more links below its root than the cap
	// (refuseParentTooDeep), which /api/v1 answered under the parent loop's code.
	ParentTooDeep = renamed("PARENT_INPUT", http.StatusConflict, "PARENT_TOO_DEEP")
	// DependencyCycle is a blocked_by or parent link that would make an issue wait on itself, or
	// a dependency graph deeper than the walk that looks for one (assertNoWaitPath).
	DependencyCycle = renamed("DEPENDENCY_CYCLE", http.StatusConflict, "ISSUE_CYCLE")

	// BlockNotFound is a {block_id} the path's document does not hold, including on
	// GET /api/v1/artifacts/{id}/blocks/{block_id} and its /api/v2 counterpart. The route's
	// ID declaration names this refusal. /api/v1 uses the same name as [TargetNotFound];
	// /api/v2 names the object in the path.
	BlockNotFound = renamed("TARGET_NOT_FOUND", http.StatusNotFound, "BLOCK_NOT_FOUND")

	// SessionGroupNotFound is a session group's {id} that names no group, and a group gone before
	// the write that read it could make it (delivery.ErrSessionGroupNotFound). /api/v1 answers
	// as it answers a row nothing holds (NOT_FOUND); /api/v2 names the group, the object its
	// path names (dispatch://INFRA-4071/spec R7).
	SessionGroupNotFound = renamed("NOT_FOUND", http.StatusNotFound, "SESSION_GROUP_NOT_FOUND")

	// DeployRunNotFound is a deploy run's {id} (GET /api/v2/deploy-runs/{id}) that names no run of
	// the deployment's deploy repository Dispatch holds. /api/v1 answers it as it answers a row
	// nothing holds (NOT_FOUND); /api/v2 names the run, the object its path names
	// (dispatch://INFRA-4071/spec R7).
	DeployRunNotFound = renamed("NOT_FOUND", http.StatusNotFound, "DEPLOY_RUN_NOT_FOUND")

	// AskClosed is a first answer to an ask somebody has already answered (transitionAskTx),
	// which /api/v1 answered under a code of its own. /api/v2 answers it as it answers another
	// transition of an answered ask (AskAnswered), so one condition takes one code there (R7).
	AskClosed = renamed("ASK_CLOSED", http.StatusConflict, "ASK_ANSWERED")
)

// The decoder's codes that no route of c8a44f97 answered (decode_v2.go). /api/v1 answers them
// at the /api/v1 path of a row served in both versions that the decoder reads
// (apiRoute.decoded), which it reads as it reads the row's /api/v2
// path (R2 of dispatch://INFRA-4071/spec: a new row is served in both versions by one
// declaration); another /api/v1 route ignores a key it does not read, as it always did.
var (
	// QueryKeyUnknown refuses a query key a decoded route does not declare, before its
	// handler reads or writes anything. The body has code, error, key (the offending key)
	// and declared (every accepted key, including session, sorted). See apiRoute.decoded.
	QueryKeyUnknown = both("QUERY_KEY_UNKNOWN", http.StatusBadRequest)
	// StateInvalid refuses an absent or unrecognized state in a body keyed by state,
	// such as PUT to a /state route. The decoder lists the accepted states. See apiRoute.decoded.
	StateInvalid = both("STATE_INVALID", http.StatusBadRequest)
)

// The refusals of a row served in both versions that no route of c8a44f97 answered. /api/v1
// answers each at that row's /api/v1 path as /api/v2 answers it at the row's /api/v2 path (a new
// row is served in both versions by one declaration), while every route of the /api/v1 table
// keeps the answer it gave.
var (
	MapTooLarge = both("MAP_TOO_LARGE", http.StatusUnprocessableEntity)
	// StepNotFound is a step record's {id} that no record holds, under a write that does not
	// name the run's identity and so cannot make one (StepMissing). The step, rating and
	// experiment routes of the /api/v1 table answer that write 400 STEP_INPUT; the commits row,
	// PUT /issues/{key}/steps/{id}/commit-set, answers it 404 STEP_NOT_FOUND at both its paths.
	StepNotFound = both("STEP_NOT_FOUND", http.StatusNotFound)
	// ServiceCallerRequired refuses a read that only a service may make to an authenticated caller
	// whose credential its rule does not admit: GET /api/v2/covered-repositories and its /api/v1
	// path, whose set holds the repositories of private projects, by the api package's
	// provesServiceAlone (covered_repositories.go); and GET /api/v2/projects/{key}/exclusion-roster,
	// which only the read-only broker service configured for the project reads.
	ServiceCallerRequired = both("SERVICE_CALLER_REQUIRED", http.StatusForbidden)
)

// The codes only /api/v2 answers.
var (
	// NoRoute means no /api/v2 route serves the method and path. The response hints
	// "GET /api/v2 lists every route". /api/v1 answers [NotFound] in this case.
	NoRoute = v2Only("NO_ROUTE", http.StatusNotFound)
	// PositionInvalid refuses a log's after beyond its last written position, or an after or
	// before that does not match the format of the log's position field. /api/v2 alone uses
	// this code and the message names the parameter and position field.
	PositionInvalid           = v2Only("POSITION_INVALID", http.StatusBadRequest)
	ParentApprovalNeedsPerson = v2Only("PARENT_APPROVAL_NEEDS_PERSON", http.StatusConflict)
	ParentApproverRequired    = v2Only("PARENT_APPROVER_REQUIRED", http.StatusForbidden)
	// PreconditionRequired is a write that takes effect only over the state its caller read, and
	// whose If-Match names no ETag of that state: PUT /api/v2/comments/{id}/body sent with none, or
	// with `*` (the api package's ifMatchMissingRefusal).
	PreconditionRequired = v2Only("PRECONDITION_REQUIRED", http.StatusBadRequest)
	// ProjectRepositoryReaderRequired refuses GET /api/v2/access/projects/{key}/repositories, a
	// row served at /api/v2 alone whose answer names a private project's repositories, to an
	// authenticated caller other than a verified service-account token whose subject
	// DISPATCH_PROJECT_REPOSITORY_READERS lists. The rule is the api package's
	// listsServiceAccount (project_repositories.go).
	ProjectRepositoryReaderRequired = v2Only("PROJECT_REPOSITORY_READER_REQUIRED", http.StatusForbidden)
	// SessionMoveConsumerRequired refuses POST /api/v2/session-moves/consume and /assign
	// to an authenticated caller other than a verified service account in DISPATCH_SESSION_MOVE_CONSUMERS.
	// The session watch uses both routes to retain a session's id on its Sandbox.
	SessionMoveConsumerRequired = v2Only("SESSION_MOVE_CONSUMER_REQUIRED", http.StatusForbidden)
	// SessionMoveNonPerson refuses a move whose confirmed registration names a service, not a person.
	SessionMoveNonPerson = v2Only("SESSION_MOVE_NON_PERSON", http.StatusForbidden)
	// SessionMoveNotFound is a consume of a Sandbox uid no reservation holds unconsumed and
	// unexpired: none was made for it, it expired, or it was consumed already, once being all a
	// reservation serves.
	SessionMoveNotFound = v2Only("SESSION_MOVE_NOT_FOUND", http.StatusNotFound)

	RunNeedsPersonCredential = v2Only("RUN_NEEDS_PERSON_CREDENTIAL", http.StatusForbidden)
	RunModeUnknown           = v2Only("RUN_MODE_UNKNOWN", http.StatusBadRequest)
	GoingRunNotEnded         = v2Only("GOING_RUN_NOT_ENDED", http.StatusConflict)
	GoingRunNotFound         = v2Only("GOING_RUN_NOT_FOUND", http.StatusNotFound)
	GoingPlanNotFound        = v2Only("GOING_PLAN_NOT_FOUND", http.StatusNotFound)
	GoingRunNotLatest        = v2Only("GOING_RUN_NOT_LATEST", http.StatusConflict)
	GoingRunQueueFull        = v2Only("GOING_RUN_QUEUE_FULL", http.StatusTooManyRequests)
	GoingRunReadersFull      = v2Only("GOING_RUN_READERS_FULL", http.StatusTooManyRequests)

	// The objects a v2 path names that have no not-found code of their own under /api/v1, each
	// the 404 of a path whose object does not exist (dispatch://INFRA-4071/spec R7). The broker's
	// ids answer the broker's own 404 as one of these. AskNotFound also answers an ask its caller
	// cannot see ([IssueNotFound] says which routes and how).
	AskNotFound               = v2Only("ASK_NOT_FOUND", http.StatusNotFound)
	AgentTokenNotFound        = v2Only("AGENT_TOKEN_NOT_FOUND", http.StatusNotFound)
	DeliveryNotFound          = v2Only("DELIVERY_NOT_FOUND", http.StatusNotFound)
	CredentialRequestNotFound = v2Only("CREDENTIAL_REQUEST_NOT_FOUND", http.StatusNotFound)
	CredentialGrantNotFound   = v2Only("CREDENTIAL_GRANT_NOT_FOUND", http.StatusNotFound)
	MachineLoginNotFound      = v2Only("MACHINE_LOGIN_NOT_FOUND", http.StatusNotFound)
	SigninNotFound            = v2Only("SIGNIN_NOT_FOUND", http.StatusNotFound)
	// ThreadNotFound is a thread mark's {id} that names no ask, root comment or root message
	// (ThreadMissing): /api/v1 wrote nothing for such an id and answered 204. It also answers the
	// thread of an ask its caller cannot see ([IssueNotFound]).
	ThreadNotFound = v2Only("THREAD_NOT_FOUND", http.StatusNotFound)
	// SourceMapNotFound is a {file} of GET /api/v2/source-maps/{file} that names no source map a
	// build stored: a name that is no chunk's map (`<chunk>.js.map`), or one no build stored.
	SourceMapNotFound = v2Only("SOURCE_MAP_NOT_FOUND", http.StatusNotFound)
	// SourceMapsBusy is a source map read (GET /api/v2/source-maps/{file}) that took none of the
	// slots of the reads one process runs at once within its wait, or whose read of the store, in a
	// slot, did not end within its bound while its caller still waited. It carries Retry-After.
	SourceMapsBusy = v2Only("SOURCE_MAPS_BUSY", http.StatusServiceUnavailable)
	// OutageNotReady is an outage write (POST /api/v2/projects/{key}/legion-outages) the
	// project's state does not take yet: a join of an item while another item's outage is open,
	// and an end of an item whose join has not opened its issue. The same write lands once the
	// other has: it is a 503 so the request key is released (storedStatus), and the daemon's
	// repeat under the key of the effect that raised it runs the write again rather than being
	// answered this refusal from the key for as long as the key is kept.
	OutageNotReady = v2Only("OUTAGE_NOT_READY", http.StatusServiceUnavailable)
)

// The codes of the secrets broker's refusals on the routes Dispatch's /api/v2 credential routes
// call (brokerCall in the api package), which /api/v2 answers with Dispatch's fixed message for
// the code and the members its refusal carries, under the name its error writer gives the code
// (relayBrokerRefusalV2 and apirefusal). /api/v1 names none of
// them: it answers the broker's status and code, among them, with the same fixed message.
var (
	// AgentSecretsRefusalUndeclared is a refusal the broker answered a call with under a code, or
	// at a status, that the call does not declare: a code a broker newer than this Dispatch added
	// or renamed, or an answer that names no code, such as a gateway's page in front of the
	// broker. /api/v2 answers no code its document does not list, so it cannot pass the code on,
	// nor the status, which a client would read with that status's meaning for an answer Dispatch
	// did not understand. 502 is what a gateway answers for an upstream answer it cannot vouch for,
	// which this is, and the message names the broker's status and code, and none of its words.
	AgentSecretsRefusalUndeclared = v2Only("AGENT_SECRETS_REFUSAL_UNDECLARED", http.StatusBadGateway)

	// The broker's own codes, each under the broker's name and at the broker's status. Its
	// INTERNAL, REQUEST_TOO_LARGE and INVALID_DECISION are answered as InternalError,
	// RequestTooLarge and InvalidDecision, which carry that name and status already, and its 404
	// NOT_FOUND as the not-found code of the object the route's path names.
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
	// AccountNotListed is the broker's 403 to a sound token naming an account its
	// BROKER_API_ACCOUNTS does not list, Dispatch's own. It is answered 502 for the reason
	// AccountLacksPower is: the broker refused Dispatch's configuration, not the caller.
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
	// IssuerUnavailable is the broker's 503 to Dispatch's call when it could not check Dispatch's
	// own ServiceAccount token because the key set of the token's issuer could not be read: no
	// refusal of the token, which may be sound, but an outage the broker asks to be waited out.
	// It is answered at the broker's 503 with the broker's Retry-After, the spacing of its reads
	// of that set, where AccountTokenInvalid is answered 502: nothing is wrong that a deployment
	// must fix, the call succeeds once the broker reads the set again, and a 502 would carry no
	// wait, so the caller would ask again sooner than the broker asked
	// (dispatch://INFRA-6421/spec R2).
	IssuerUnavailable = v2Only("ISSUER_UNAVAILABLE", http.StatusServiceUnavailable)
	// RateLimited is the broker's 429 to Dispatch's calls, whose requests, those of the callers
	// of Dispatch together, spent the broker's bucket for the address they come from, which the
	// broker spends before it verifies any token. It is answered 503 with the broker's Retry-After
	// where the broker sent one: the service Dispatch relies on cannot take the call for now, and
	// a 429 would tell the caller that it, one of Dispatch's many callers, sent too many.
	RateLimited = v2Only("RATE_LIMITED", http.StatusServiceUnavailable)
)

// The codes only /api/v1 answers.
var (
	// APIV1Ended refuses a path under /api/v1 once DISPATCH_API_V1_END takes effect (R3.4).
	// The response's hint is "GET /api/v2".
	APIV1Ended = v1Only("API_V1_ENDED", http.StatusGone)

	// ArtifactTextNotFound is the by-id text read (GET /api/v1/artifacts/{id}/text) of a document
	// Dispatch does not hold. It is not ARTIFACT_NOT_FOUND because a page of the release before the
	// delete mark deletes every edit its browser kept of a document whose text read answers that
	// code, and those edits may be the only copy of what a person typed.
	ArtifactTextNotFound = v1Only("ARTIFACT_TEXT_NOT_FOUND", http.StatusNotFound)

	// The refusals of a read at a past time that answers as_of: every such /api/v1 route, and the
	// one /api/v2 row that answers it, GET /api/v2/me/inbox (dispatch://INFRA-1152/artifact/plan-md,
	// decision 18); the rest of /api/v2 stands at main's freeze (dispatch://INFRA-4071/spec R2).
	// InvalidAsOf is an as_of the gate cannot read, one sent more than once, or a cut later than
	// the database's present time (asOfGate); AsOfSearchNotFilled is a search at a cut that the
	// keyword table's fill has not reached (writeSearchNotFilled).
	InvalidAsOf         = both(contracts.DispatchInvalidAsOf, http.StatusBadRequest)
	AsOfSearchNotFilled = v1Only(contracts.DispatchAsOfSearchNotFilled, http.StatusConflict)

	// The refusals of POST /api/v1/projects/{key}/results, a CI job's write of the result of a
	// check of the spec files (spec_results.go): a route a merge on main added after /api/v2's
	// freeze, which awaits its /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so only
	// /api/v1 answers them until that route lands. Its body's refusal is the issue results
	// write's own RESULT_INPUT (ResultInput).
	//
	// ResultsScopeRequired refuses a credential but a CI job's results token.
	ResultsScopeRequired = v1Only("RESULTS_SCOPE_REQUIRED", http.StatusForbidden)
	// CommitNotTheRuns refuses a result for another commit than the one the token's run tested.
	CommitNotTheRuns = v1Only("COMMIT_NOT_THE_RUNS", http.StatusForbidden)
	// RepositoryNotTheProjects refuses a run of a repository that is not the project's default
	// repository.
	RepositoryNotTheProjects = v1Only("REPOSITORY_NOT_THE_PROJECTS", http.StatusForbidden)
	// CheckRunNotTheRuns refuses a token whose check run GitHub names for another commit.
	CheckRunNotTheRuns = v1Only("CHECK_RUN_NOT_THE_RUNS", http.StatusForbidden)
	// CheckRunNotShown refuses a token whose check run GitHub refuses Dispatch for good, with its
	// 403 or 404: the App cannot see the run, or no such run exists, so the run is not proven.
	CheckRunNotShown = v1Only("CHECK_RUN_NOT_SHOWN", http.StatusForbidden)
	// SpecFilesRefused refuses a result at a commit whose spec files the graph logic refuses
	// (specgraph.Judge): such files hold no check to write a result for.
	SpecFilesRefused = v1Only("SPEC_FILES_REFUSED", http.StatusConflict)
	// CheckNotInFiles refuses a check the spec files at the run's commit do not hold.
	CheckNotInFiles = v1Only("CHECK_NOT_IN_FILES", http.StatusConflict)
	// CheckNotThisJobs refuses a check whose test part names another job than the run's.
	CheckNotThisJobs = v1Only("CHECK_NOT_THIS_JOBS", http.StatusConflict)
	// WorkflowNotShown refuses a check run whose job only the workflow file the run's job ran says,
	// where GitHub refuses Dispatch that file for good, with its 403 or 404.
	WorkflowNotShown = v1Only("WORKFLOW_NOT_SHOWN", http.StatusConflict)
	// CheckRunUnreadable, FilesUnreadable and WorkflowUnreadable are GitHub not answering the
	// read of the check run, the spec files or the workflow file: the result was not judged, and
	// the job writes it again.
	CheckRunUnreadable = v1Only("CHECK_RUN_UNREADABLE", http.StatusServiceUnavailable)
	FilesUnreadable    = v1Only("FILES_UNREADABLE", http.StatusServiceUnavailable)
	WorkflowUnreadable = v1Only("WORKFLOW_UNREADABLE", http.StatusServiceUnavailable)

	// The refusals Dispatch's own read of a CI-results run records (delivery.CIResults.Read, which
	// keeps the code in spec_check_run_reads.reason_code with words that name what GitHub's record
	// of the run showed), beside the codes above whose condition the read holds a run to as the
	// results route holds a token's run: REPOSITORY_NOT_THE_PROJECTS, CHECK_RUN_NOT_THE_RUNS,
	// SPEC_FILES_REFUSED, CHECK_NOT_IN_FILES and CHECK_NOT_THIS_JOBS. No route answers these: a
	// refused run is a record, and the read answers no request. Each is declared as a /api/v1 code
	// beside its kin, at the status the results route answers a refusal of that kind with: 403 for
	// a run whose results Dispatch does not take, as COMMIT_NOT_THE_RUNS is, and 409 for a job's
	// artifact that is not the report the job uploaded, as CHECK_NOT_IN_FILES is.
	//
	// RunNotThePairs refuses a run whose path, event and branch are neither of the two pairs whose
	// runs Dispatch records: a push run of .github/workflows/ci-results-push.yaml, and a scheduled
	// run of .github/workflows/ci-results.yaml on main.
	RunNotThePairs = v1Only("RUN_NOT_THE_PAIRS", http.StatusForbidden)
	// CallNotMains refuses a push run whose referenced workflows name no call of its repository's
	// .github/workflows/ci-results.yaml at refs/heads/main, at a commit.
	CallNotMains = v1Only("CALL_NOT_MAINS", http.StatusForbidden)
	// CallerShapeRefused refuses a push run whose .github/workflows/ci-results-push.yaml at the
	// run's commit does not have the shape delivery's callerShape documents.
	CallerShapeRefused = v1Only("CALLER_SHAPE_REFUSED", http.StatusForbidden)
	// ArtifactMissing refuses a run whose reporting job has no artifact
	// spec-report--<job id>--<attempt>.
	ArtifactMissing = v1Only("ARTIFACT_MISSING", http.StatusConflict)
	// ArtifactNotTheRuns refuses a run whose listed artifact of a job's report GitHub names as an
	// artifact of another run.
	ArtifactNotTheRuns = v1Only("ARTIFACT_NOT_THE_RUNS", http.StatusConflict)
	// ArtifactExpired refuses a run whose artifact of a job's report GitHub lists as expired, or
	// answers as gone.
	ArtifactExpired = v1Only("ARTIFACT_EXPIRED", http.StatusConflict)
	// ArtifactNotItsDigest refuses a run whose artifact of a job's report has bytes that are not its
	// sha256 digest, or a digest that is no sha256.
	ArtifactNotItsDigest = v1Only("ARTIFACT_NOT_ITS_DIGEST", http.StatusConflict)
	// ArtifactShapeRefused refuses a run whose artifact of a job's report is not a zip of the one
	// file report.jsonl within the bound, a go test -json report.
	ArtifactShapeRefused = v1Only("ARTIFACT_SHAPE_REFUSED", http.StatusConflict)

	// The refusals of a comment thread's followers routes (thread_followers.go): the follow and
	// the leave, PUT and DELETE /api/v1/comments/{id}/followers/{session_id}, which await their
	// /api/v2 routes (testdata/v1-awaiting-v2-routes.txt), and the list, GET
	// /comments/{id}/followers, which both versions serve.
	//
	// AskThread refuses a comment in an ask's thread, which is the ask's to follow and whose
	// followers the ask's routes list.
	AskThread = both("ASK_THREAD", http.StatusConflict)
	// ThreadRootless refuses a comment whose thread reaches no root comment within the replies the
	// outbox walks up (threadreach.MaxDepth), which /api/v1 answers under the comment's code at
	// 409 and /api/v2 under its own.
	ThreadRootless = renamed("INVALID_COMMENT", http.StatusConflict, "THREAD_ROOTLESS")

	// DocSocketCredentialRefused refuses a shared bearer or Kubernetes service-account token
	// at GET /ws/doc/{room}. A sign-in sent beside either does not change that answer.
	// This mount beside the API route table uses the /api/v1 refusal format (requestAPIVersion).
	DocSocketCredentialRefused = v1Only("DOC_SOCKET_CREDENTIAL_REFUSED", http.StatusUnauthorized)

	// The refusals of the reasoning and node-state /api/v1 routes (#4193), which await their
	// /api/v2 routes (testdata/v1-awaiting-v2-routes.txt), so only /api/v1 answers them until
	// those routes land.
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

	// The refusals of PUT /api/v1/asks/{id}/agreement, a person's agree mark on one answer
	// (answer_agreements.go): a route a merge on main added after /api/v2's freeze, which awaits
	// its /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so only /api/v1 answers them until
	// that route lands.
	//
	// AnswerNotFound refuses an answer_event_id that names none of the ask's answers.
	AnswerNotFound = v1Only("ANSWER_NOT_FOUND", http.StatusConflict)
	// AnswerNotCurrent refuses a mark on an answer the ask no longer holds: a person agrees with
	// the answer that stands, and a changed answer is the mark of their disagreement.
	AnswerNotCurrent = v1Only("ANSWER_NOT_CURRENT", http.StatusConflict)

	// AnswersCursorStale refuses a read of a session's answers after a cursor the event log no
	// longer holds (sessionanswers.ErrCursorStale): its event is gone or the id names another
	// event, as it does once the log is reset, or the log's events after it reach back past the
	// oldest window an answers read renders. The caller reads the whole list again, which answers
	// a cursor of its own. The ?after= read is one a merge on main added after /api/v2's freeze.
	AnswersCursorStale = v1Only("ANSWERS_CURSOR_STALE", http.StatusConflict)
)
