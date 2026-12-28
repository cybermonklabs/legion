package apicode

import (
	"net/http"
)

var (
	// AnchorMissing refuses a browser's mark_id that docs.Service.VerifyMark cannot find.
	// See docs.Service.sweepUnrecordedMarks for when settlement removes unrecorded marks.
	AnchorMissing = both("ANCHOR_MISSING", http.StatusConflict)

	// AnchorOrphaned means the operation needs a mark whose anchored text has been deleted.
	AnchorOrphaned = both("ANCHOR_ORPHANED", http.StatusConflict)
)

var (
	ApprovalWaitsOnHuman = both("APPROVAL_WAITS_ON_HUMAN", http.StatusConflict)
)

var (
	ArtifactAgentOwned = both("ARTIFACT_AGENT_OWNED", http.StatusBadRequest)
	// ArtifactDeleted must carry Cache-Control: no-store because a browser may cache a 410
	// without an explicit cache header.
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
	// missingDocumentAnswer, in api's document_project.go). A graph read whose query names a
	// document answers it the same way, by the access rules of refs. A short id that only such items carry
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
)

var (
	DecisionChanged = both("DECISION_CHANGED", http.StatusConflict)

	// DecisionsAreNodes stays for good, because a client can always try to create a decisions document.
	DecisionsAreNodes = both("DECISIONS_ARE_NODES", http.StatusConflict)
)

var (
	// DocNewerContent can come from a newer build serving the same database during a release. Retry
	// in one minute, a keyed write under a new key, or after a rollback serve a build that knows the
	// element; replacing or rebuilding the document would lose the unknown element. This code wins over
	// [DocSchema] when a known element also has a broken shape, except where the stored tree is
	// refused before it is validated. The repair for [DocSchema] deletes the unknown element.
	DocNewerContent = both("DOC_NEWER_CONTENT", http.StatusConflict)
	// DocServiceUnavailable usually calls for a retry, not the destructive rebuild used for
	// [DocumentUnloadable].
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
	// DocumentUnloadable can often be repaired from the latest saved version, but that discards every
	// later edit; a person decides whether to rebuild.
	DocumentUnloadable = both("DOCUMENT_UNLOADABLE", http.StatusConflict)
)

var (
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
)

var (
	FileMissing = both("FILE_MISSING", http.StatusInternalServerError)
	// FindCrossesSpan protects formatting and links from an edit that would change more than its
	// find names. If find spells a link's markup and removes that link whole, give its current URL
	// and title in find because another writer may have changed them. Replace a bare address whole
	// so its text cannot disagree with its target. Move boundary spaces out of bold or italic spans
	// when Markdown cannot represent the remainder.
	FindCrossesSpan = both("FIND_CROSSES_SPAN", http.StatusBadRequest)
)

var (
	// InsertDoesNotFit may require reading again after the document settles its block IDs:
	// an anchor cannot safely name a block with no ID or an ID shared by two blocks.
	InsertDoesNotFit = both("INSERT_DOES_NOT_FIT", http.StatusBadRequest)
)

var (
	// InvalidAnchor requires a document artifact and exactly one nonempty quote or mark_id.
	// Only the quote form may carry occurrence.
	InvalidAnchor = both("INVALID_ANCHOR", http.StatusBadRequest)
)

var (
	InvalidArtifact = both("INVALID_ARTIFACT", http.StatusBadRequest)
)

var (
	InvalidKeep = both("INVALID_KEEP", http.StatusBadRequest)
)

var (
	// InvalidMarkdown can result from an unescaped pipe inside a table cell's code or link,
	// because Markdown reads it as a cell boundary.
	// If an upload moves an open anchor's only quote into a place that cannot hold its mark,
	// move the text out or resolve the anchor before uploading.
	InvalidMarkdown = both("INVALID_MARKDOWN", http.StatusBadRequest)
)

var (
	// InvalidOp refuses a malformed document edit operation, including an invalid replacement
	// or a pointer with a disallowed target type (on attributes). It also refuses accepting
	// a suggestion that makes the document nest past its bound (on replace_with).
	InvalidOp           = both("INVALID_OP", http.StatusBadRequest)
	InvalidPrecondition = both("INVALID_PRECONDITION", http.StatusBadRequest)
)

var (
	InvalidReview = both("INVALID_REVIEW", http.StatusBadRequest)
)

var (
	InvalidVersion = both("INVALID_VERSION", http.StatusBadRequest)
)

var (
	NotDocument = both("NOT_DOCUMENT", http.StatusBadRequest)
)

var (
	NotPlanDocument = both("NOT_PLAN_DOCUMENT", http.StatusConflict)
)

var (
	NotSpecDocument        = both("NOT_SPEC_DOCUMENT", http.StatusConflict)
	NoVerificationDocument = both("NO_VERIFICATION_DOCUMENT", http.StatusConflict)
	NoVersion              = both("NO_VERSION", http.StatusConflict)
)

var (
	// PauseArmed refuses a test hook's pause that is already armed: a live write's pause at that
	// document and point, or a pause of the task progress worker.
	PauseArmed = both("PAUSE_ARMED", http.StatusConflict)
	// PauseNotArmed refuses a test hook's wait for, or release of, a pause nobody armed.
	PauseNotArmed = both("PAUSE_NOT_ARMED", http.StatusNotFound)
	// PausePointInput refuses a live write pause test hook's point other than after-first-append
	// or after-commit.
	PausePointInput      = both("PAUSE_POINT_INPUT", http.StatusBadRequest)
	PlanApprovedByReview = both("PLAN_APPROVED_BY_REVIEW", http.StatusConflict)
)

var (
	ReasonRequired = both("REASON_REQUIRED", http.StatusBadRequest)
)

var (
	// ReplaceFields requires an explicit with, since omitting it would silently delete the
	// matched text; with: "" deletes it deliberately.
	ReplaceFields = both("REPLACE_FIELDS", http.StatusBadRequest)
)

var (
	// RestoreNotAvailable refuses every restore of a document, of a deleted one and of a live one
	// alike, with nothing written, while the restore is withheld: a page of the release before the
	// delete mark still holding edits typed before a delete would send them into the restored
	// document (restoreArtifact).
	RestoreNotAvailable = both("RESTORE_NOT_AVAILABLE", http.StatusConflict)
)

var (
	ReviewVersionMoved = both("REVIEW_VERSION_MOVED", http.StatusConflict)
)

var (
	// SpecForm is an approval request or an approval whose document breaks the form of The Spec
	// (spec_form.go), written whole with its findings (writeHandlerError).
	SpecForm = both("SPEC_FORM", http.StatusConflict)
)

var (
	SummaryInput = both("SUMMARY_INPUT", http.StatusBadRequest)

	// TableWidth refuses a table-row fragment with text in a cell beyond the target table's
	// width. Blank cells beyond that width are dropped.
	TableWidth = both("TABLE_WIDTH", http.StatusBadRequest)
	// TargetAmbiguous omits candidate ranges for a reply quote because a position inside one
	// block gives the reply's writer no useful address.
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
	// its test hooks, and a write of the safe delete's switches on a server that holds none.
	TestHooksOff = both("TEST_HOOKS_OFF", http.StatusNotFound)
)

var (
	// VersionNotFound is a version of a document that it does not have: the 404 of a /api/v2 path
	// that names one, of the form of The Spec's read of a version in either version (spec_form.go),
	// which /api/v1 answers under the same name, and of the version a Define body names
	// (definitions.go) in both.
	VersionNotFound = both("VERSION_NOT_FOUND", http.StatusNotFound)
	// WaitInput refuses the live write pause test hook's wait that is not a positive Go duration,
	// such as "10s".
	WaitInput = both("WAIT_INPUT", http.StatusBadRequest)
)

var (
	DefineNoModel = both("DEFINE_NO_MODEL", http.StatusServiceUnavailable)
)

var (
	// DefinitionInput refuses a Define no definition can be made of: no words, too many or too
	// long selections, neither or both of an ask and a document, a document with no words, or a
	// version with an ask that is no decision block's.
	DefinitionInput = both("DEFINITION_INPUT", http.StatusBadRequest)
	// DefinitionNotFound means that the definition asked for is none of the caller's that they can
	// still see: another person's answers it too, so an id tells nobody whose it is.
	DefinitionNotFound = both("DEFINITION_NOT_FOUND", http.StatusNotFound)

	// DefinitionAnswerLate is the asking session's answer to a definition's side question after
	// the side question's wait ended.
	DefinitionAnswerLate = both("DEFINITION_ANSWER_LATE", http.StatusConflict)
)

var (
	// FileStoreUnavailable is a file store that failed the read or the write asked of it.
	FileStoreUnavailable = both("FILE_STORE_UNAVAILABLE", http.StatusBadGateway)

	// FileStoreUnconfigured is a file whose bytes are in a store this server is not configured to
	// read, which /api/v1 answered under the failing store's code at 503.
	FileStoreUnconfigured = renamed("FILE_STORE_UNAVAILABLE", http.StatusServiceUnavailable, "FILE_STORE_UNCONFIGURED")

	// DocSchema can often be repaired by uploading Markdown under the same document name. An upload
	// that omits an open ask's block is refused; one that Dispatch takes discards everything the Markdown omits and
	// detaches every open comment and suggestion, even from text it keeps, so a person decides whether
	// to replace the document.
	DocSchema = both("DOC_SCHEMA", http.StatusConflict)

	// DocSchemaInternal is no reason to replace the document.
	DocSchemaInternal = renamed("DOC_SCHEMA", http.StatusInternalServerError, "INTERNAL")
)

var (
	// BlockNotFound is a {block_id} the path's document does not hold, including on
	// GET /api/v1/artifacts/{id}/blocks/{block_id} and its /api/v2 counterpart. The route's
	// ID declaration names this refusal. /api/v1 uses the same name as [TargetNotFound];
	// /api/v2 names the object in the path.
	BlockNotFound = renamed("TARGET_NOT_FOUND", http.StatusNotFound, "BLOCK_NOT_FOUND")
)

var (
	// ArtifactTextNotFound is the by-id text read (GET /api/v1/artifacts/{id}/text) of a document
	// Dispatch does not hold. It is not ARTIFACT_NOT_FOUND because a page of the release before the
	// delete mark deletes every edit its browser kept of a document whose text read answers that
	// code, and those edits may be the only copy of what a person typed.
	ArtifactTextNotFound = v1Only("ARTIFACT_TEXT_NOT_FOUND", http.StatusNotFound)
)

var (
	DocSocketCredentialRefused = v1Only("DOC_SOCKET_CREDENTIAL_REFUSED", http.StatusUnauthorized)
)
