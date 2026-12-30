package apicode

import (
	"net/http"
)

var (
	// AnchorMissing refuses a browser's mark_id that docs.Service.VerifyMark cannot find.
	// See docs.Service.sweepUnrecordedMarks for when settlement removes unrecorded marks.
	AnchorMissing = both("ANCHOR_MISSING", http.StatusConflict, "The mark_id a browser sent names no mark the document holds.")

	AnchorOrphaned = both("ANCHOR_ORPHANED", http.StatusConflict, "The operation needs a mark whose anchored text has been deleted.")
)

var (
	ApprovalWaitsOnHuman = both("APPROVAL_WAITS_ON_HUMAN", http.StatusConflict, "The approval request already waits on the person, and a different summary or another document would rewrite the card they are reading, so nothing changed. Raise what changed with them first.")
)

var (
	ArtifactAgentOwned = both("ARTIFACT_AGENT_OWNED", http.StatusBadRequest, "The artifact belongs to an agent's conversation, which holds files and images only: it has no comments, asks, events or subscribers.")
	// ArtifactDeleted must carry Cache-Control: no-store because a browser may cache a 410
	// without an explicit cache header.
	ArtifactDeleted = both("ARTIFACT_DELETED", http.StatusGone, "The document was deleted. The answer names who deleted it and when, in deleted_by and deleted_at, and carries Cache-Control: no-store.")

	ArtifactInput        = both("ARTIFACT_INPUT", http.StatusBadRequest, "The input of an artifact write is invalid: for example an upload is neither JSON nor multipart, its multipart syntax is malformed, it sets primary, or it uploads a document to an agent's conversation, which holds files and images only, or a v1 pre-mortem conversion's input is refused.")
	ArtifactKindMismatch = both("ARTIFACT_KIND_MISMATCH", http.StatusBadRequest, "The artifact is not of the kind the request needs: for example an upload is of another kind than the artifact its name names, or a restore, a rename or the delete-mark test hook names an artifact that is not a document of an issue or a project.")
	ArtifactLinked       = both("ARTIFACT_LINKED", http.StatusBadRequest, "The artifact belongs to an issue; reach it through that issue's paths.")
	ArtifactNameTaken    = both("ARTIFACT_NAME_TAKEN", http.StatusConflict, "Another document of this owner already has that name; give it another name.")
	ArtifactNotDeletable = both("ARTIFACT_NOT_DELETABLE", http.StatusConflict, "The document_delete flag allows marked deletion in the document's project, but the document is the issue's spec, plays a role, or waits for the decisions step to move it into the spec, so a fresh delete is refused and leaves the document, its mark and its asks unchanged. The answer names the reason. A retry with the same request key can return the earlier answer after the flag changes.")

	ArtifactNotFound = both("ARTIFACT_NOT_FOUND", http.StatusNotFound, "The document the request names was not found, or the caller cannot see its project.")

	ArtifactNotUntouched = both("ARTIFACT_NOT_UNTOUCHED", http.StatusConflict, "The artifact is not untouched: for example it is no document, it holds something, something names it, a person has read it, it is the issue's spec, or it plays a role. A document is removed only while it holds nothing.")
	ArtifactPrimary      = both("ARTIFACT_PRIMARY", http.StatusBadRequest, "The document is the issue's spec, and the spec's name does not change.")

	ArtifactProjectDocument    = both("ARTIFACT_PROJECT_DOCUMENT", http.StatusBadRequest, "The document belongs to a project, and a project's document is not removed.")
	ArtifactReferenceAmbiguous = both("ARTIFACT_REFERENCE_AMBIGUOUS", http.StatusBadRequest, "The document reference is no slug and is the filename of several documents of the issue or project; the error lists them, so name one by its slug.")
	ArtifactRoleName           = both("ARTIFACT_ROLE_NAME", http.StatusBadRequest, "The name gives the slug of one of the issue's role documents, which this document is not, or names a role document that holds Markdown in another type.")
)

var (
	DecisionChanged = both("DECISION_CHANGED", http.StatusConflict, "The decision changed after the caller read it. Read it again and keep what it says now.")

	// DecisionsAreNodes stays for good, because a client can always try to create a decisions document.
	DecisionsAreNodes = both("DECISIONS_ARE_NODES", http.StatusConflict, "The write names a decisions document of an issue, or writes new text to an issue's retired decisions document. Each decision is a decision block in the issue's spec.")
)

var (
	// DocNewerContent can come from a newer build serving the same database during a release. Retry
	// in one minute, a keyed write under a new key, or after a rollback serve a build that knows the
	// element; replacing or rebuilding the document would lose the unknown element. This code wins over
	// [DocSchema] when a known element also has a broken shape, except where the stored tree is
	// refused before it is validated. The repair for [DocSchema] deletes the unknown element.
	DocNewerContent = both("DOC_NEWER_CONTENT", http.StatusConflict, "The stored document holds an element this build does not know, which a newer build may have written during a release. Retry in a minute; replacing or rebuilding the document would lose the element.")
	// DocServiceUnavailable usually calls for a retry, not the destructive rebuild used for
	// [DocumentUnloadable].
	DocServiceUnavailable = both("DOC_SERVICE_UNAVAILABLE", http.StatusServiceUnavailable, "A room or store could not serve the document. Retry; this does not call for a rebuild.")

	DocumentDeletedSinceRead = both("DOCUMENT_DELETED_SINCE_READ", http.StatusConflict, "The document was deleted, and may have been restored, after the text this change was made on was read, so nothing was written. Read the document again.")

	DocumentLive = both("DOCUMENT_LIVE", http.StatusConflict, "The rebuild deletes nothing: a room still holds the document, another rebuild is running, or the head moved.")

	DocumentLoads = both("DOCUMENT_LOADS", http.StatusConflict, "The document's stored history loads, so it is not rebuilt and nothing is deleted: Dispatch rebuilds only a history that cannot load.")

	DocumentRetired = both("DOCUMENT_RETIRED", http.StatusConflict, "The document was retired and takes no new text; its versions stay readable. Write a document of another name.")
	// DocumentUnloadable can often be repaired from the latest saved version, but that discards every
	// later edit; a person decides whether to rebuild.
	DocumentUnloadable = both("DOCUMENT_UNLOADABLE", http.StatusConflict, "The document's stored history cannot load, so Dispatch cannot read or open it. Rebuilding from the latest saved version discards every later edit, and a person decides whether to do it.")
)

var (
	DurationInput = both("DURATION_INPUT", http.StatusBadRequest, "The hold-persistence test hook's duration is not a positive Go duration, such as 300ms.")

	EarlierPageRefused         = both("EARLIER_PAGE_REFUSED", http.StatusConflict, "The page predates a capability its write needs: for example it writes to a document deleted since from a build before deletion and restoration, or requests an agent's unsubscription from a page that would report the request as completed. Nothing is written. Reload the page and send the write again.")
	EditLostToConcurrentChange = both("EDIT_LOST_TO_CONCURRENT_CHANGE", http.StatusConflict, "The edit lost to a change another writer made at the same time; the answer says what was lost.")
	EditQueueFull              = both("EDIT_QUEUE_FULL", http.StatusTooManyRequests, "The document's queue of conditional edits is full; retry.")
)

var (
	FileMissing = both("FILE_MISSING", http.StatusInternalServerError, "The file's bytes cannot be found in the file store.")
	// FindCrossesSpan protects formatting and links from an edit that would change more than its
	// find names. If find spells a link's markup and removes that link whole, give its current URL
	// and title in find because another writer may have changed them. Replace a bare address whole
	// so its text cannot disagree with its target. Move boundary spaces out of bold or italic spans
	// when Markdown cannot represent the remainder.
	FindCrossesSpan = both("FIND_CROSSES_SPAN", http.StatusBadRequest, "A replace or delete's find would change more than it names: for example it would lose a marked span's formatting, cut part of a link written as its own address, or remove a link whose URL or title differs from what find gives.")
)

var (
	// InsertDoesNotFit may require reading again after the document settles its block IDs:
	// an anchor cannot safely name a block with no ID or an ID shared by two blocks.
	InsertDoesNotFit = both("INSERT_DOES_NOT_FIT", http.StatusBadRequest, "The insert or move's destination cannot hold its content at the chosen anchor.")
)

var (
	InvalidAnchor = both("INVALID_ANCHOR", http.StatusBadRequest, "An anchor is invalid: for example it names no document, names another document than the project document it is written on, or does not name exactly one non-empty quote or mark_id; only a quote may carry occurrence.")
)

var (
	InvalidArtifact = both("INVALID_ARTIFACT", http.StatusBadRequest, "The artifact's name is missing or invalid, its content type cannot be read, or the upload holds no file.")
)

var (
	InvalidKeep = both("INVALID_KEEP", http.StatusBadRequest, "A keep of a decision names no text_sha256, the digest of the decision as it was read.")
)

var (
	// InvalidMarkdown can result from an unescaped pipe inside a table cell's code or link,
	// because Markdown reads it as a cell boundary.
	// If an upload moves an open anchor's only quote into a place that cannot hold its mark,
	// move the text out or resolve the anchor before uploading.
	InvalidMarkdown = both("INVALID_MARKDOWN", http.StatusBadRequest, "The Markdown holds something a Dispatch document cannot represent, such as a table row wider than its delimiter row or nesting past its limit, or a typed block's attribute points at a block it may not point at.")
)

var (
	InvalidOp           = both("INVALID_OP", http.StatusBadRequest, "A document edit operation is malformed, such as an invalid replacement or a pointer to a target type it does not take, or a suggestion is refused, for example because accepting or rejecting it would leave a document Dispatch cannot hold or that reads back otherwise, or accepting it would cut part of a link written as its own address.")
	InvalidPrecondition = both("INVALID_PRECONDITION", http.StatusBadRequest, "An edit's or an upload's precondition is malformed or cannot guard the edit: for example an edit's block precondition leaves out a block an operation names or finds its text in, or names no block that can guard an operation, which then needs the document token.")
)

var (
	InvalidReview = both("INVALID_REVIEW", http.StatusBadRequest, "A review names a version that is not 1 or more, or not a settled version of the plan, or a state other than approved or changes_requested.")
)

var (
	InvalidVersion = both("INVALID_VERSION", http.StatusBadRequest, "A version number is out of range, from is not below to, or a named version has no summary.")
)

var (
	NotDocument = both("NOT_DOCUMENT", http.StatusBadRequest, "The artifact is not a document, or the version named stores a file rather than Markdown.")
)

var (
	NotPlanDocument = both("NOT_PLAN_DOCUMENT", http.StatusConflict, "A plan review approves only an issue's plan document, plan.md, as a document; this artifact is not that, or is a file.")
)

var (
	NotSpecDocument        = both("NOT_SPEC_DOCUMENT", http.StatusConflict, "include_verification asks for the issue's spec and its Verification document together, and this document is not the issue's spec.")
	NoVerificationDocument = both("NO_VERIFICATION_DOCUMENT", http.StatusConflict, "The issue has no Verification document to approve beside its spec. Write verification.md first, or request approval of the spec alone.")
	NoVersion              = both("NO_VERSION", http.StatusConflict, "The document has no settled version yet to review, approve or read.")
)

var (
	PauseArmed           = both("PAUSE_ARMED", http.StatusConflict, "A test hook's pause is already armed: a live write's, a document socket's or a content write's pause at that document and point, or the task progress worker's pause.")
	PauseNotArmed        = both("PAUSE_NOT_ARMED", http.StatusNotFound, "A test hook waits for or releases a pause nobody armed.")
	PausePointInput      = both("PAUSE_POINT_INPUT", http.StatusBadRequest, "A pause test hook names a point the pause does not have; the error lists the points it has.")
	PlanApprovedByReview = both("PLAN_APPROVED_BY_REVIEW", http.StatusConflict, "A plan is approved by its plan review, not by a person's approval request.")
)

var (
	ReasonRequired = both("REASON_REQUIRED", http.StatusBadRequest, "Requesting changes needs a reason.")
)

var (
	// ReplaceFields requires an explicit with, since omitting it would silently delete the
	// matched text; with: "" deletes it deliberately.
	ReplaceFields = both("REPLACE_FIELDS", http.StatusBadRequest, "A replace operation has a missing or null with, or a member other than op, find, with and occurrence, so nothing in the batch is written. A with of empty text deletes the match on purpose.")
)

var (
	// RestoreNotAvailable refuses a fresh restore of a document, of a deleted one and of a live one
	// alike, where the document_delete flag in the file that DISPATCH_DOCUMENT_DELETE_FILE names
	// does not allow delete and restore for the document's project (restoreArtifact). The refusal
	// leaves the document, its mark and its asks unchanged. A retry with the same request key can
	// return the earlier answer after the flag changes (storedAnswer, replayAnswer).
	RestoreNotAvailable = both("RESTORE_NOT_AVAILABLE", http.StatusConflict, "The document_delete flag, which Dispatch reads from the file DISPATCH_DOCUMENT_DELETE_FILE names, does not allow delete and restore in the document's project, so a fresh restore of the document, deleted or live, is refused and leaves the document, its mark and its asks unchanged. The answer names the flag and the project. A retry with the same request key can return the earlier answer after the flag changes.")
)

var (
	ReviewVersionMoved = both("REVIEW_VERSION_MOVED", http.StatusConflict, "The review would record another version of the document than the one the caller read. Read that version and review it.")
)

var SpecForm = both("SPEC_FORM", http.StatusConflict, "The document of an approval request or an approval breaks the form of The Spec; the answer lists the findings.")

var (
	SummaryInput = both("SUMMARY_INPUT", http.StatusBadRequest, "The approval request's summary is blank. Say what the person is approving, or omit it.")

	TableWidth = both("TABLE_WIDTH", http.StatusBadRequest, "A table-row fragment has text in a cell beyond the target table's width; blank cells beyond that width are dropped.")
	// TargetAmbiguous omits candidate ranges for a reply quote because a position inside one
	// block gives the reply's writer no useful address.
	TargetAmbiguous = both("TARGET_AMBIGUOUS", http.StatusConflict, "An anchor, edit or reply quote matches several places and names no occurrence. An edit's answer lists the candidate ranges; a reply's names none.")

	TargetNotFound = both("TARGET_NOT_FOUND", http.StatusNotFound, "A target the request names is not there: for example a quote, heading or block that an edit or anchor names is not in the document, a reply's quote is not in its block or its occurrence is past the last match, or a block ask's block is no longer in its document.")

	TargetSpansBlocks = both("TARGET_SPANS_BLOCKS", http.StatusBadRequest, "Every match of an edit quote crosses the boundary between blocks of text.")
	TestHookFailed    = both("TEST_HOOK_FAILED", http.StatusInternalServerError, "A test hook failed: a document test hook's failure, or a call to every process of the server that one of them could not read or answer.")
	TestHooksOff      = both("TEST_HOOKS_OFF", http.StatusNotFound, "The server's document service runs without its test hooks, or the server holds no switches of the safe delete.")
)

var (
	VersionNotFound = both("VERSION_NOT_FOUND", http.StatusNotFound, "The document has no version of the number the request names.")
	WaitInput       = both("WAIT_INPUT", http.StatusBadRequest, "A pause test hook's wait is not a positive Go duration, such as 10s.")
)

var (
	DefineNoModel = both("DEFINE_NO_MODEL", http.StatusServiceUnavailable, "This deployment sets no model group for Rewrite and Define, so it does not define words.")
)

var (
	DefinitionInput = both("DEFINITION_INPUT", http.StatusBadRequest, "No definition can be made of the Define: for example it names no words, too many or too long selections, neither or both of an ask and a document, an ask or document id that is not a UUID, a version outside 1 to 2147483647, a file, an image or an agent conversation's upload, or a version with an ask that is no decision block's.")
	// DefinitionNotFound means that the definition asked for is none of the caller's that they can
	// still see: another person's answers it too, so an id tells nobody whose it is.
	DefinitionNotFound = both("DEFINITION_NOT_FOUND", http.StatusNotFound, "The caller has no definition with that id. Another person's definition answers the same, so an id tells nobody whose it is.")

	DefinitionAnswerLate = both("DEFINITION_ANSWER_LATE", http.StatusConflict, "The asking session answered a definition's side question after the side question's wait ended.")
)

var (
	FileStoreUnavailable = both("FILE_STORE_UNAVAILABLE", http.StatusBadGateway, "The file store failed the read or the write asked of it.")

	FileStoreUnconfigured = renamed("FILE_STORE_UNAVAILABLE", http.StatusServiceUnavailable, "FILE_STORE_UNCONFIGURED", "The file's bytes are in a store this server is not configured to read.")

	// DocSchema can often be repaired by uploading Markdown under the same document name. An upload
	// that omits an open ask's block is refused; one that Dispatch takes discards everything the Markdown omits and
	// detaches every open comment and suggestion, even from text it keeps, so a person decides whether
	// to replace the document.
	DocSchema = both("DOC_SCHEMA", http.StatusConflict, "The stored document is outside Dispatch's document schema. Uploading Markdown under the same name can repair it, but that discards everything the Markdown omits and detaches every open comment and suggestion, so a person decides.")

	// DocSchemaInternal is no reason to replace the document.
	DocSchemaInternal = renamed("DOC_SCHEMA", http.StatusInternalServerError, "INTERNAL", "A document tree the request itself produced is outside the document schema: a server fault, and no reason to replace the document.")
)

var (
	BlockNotFound = renamed("TARGET_NOT_FOUND", http.StatusNotFound, "BLOCK_NOT_FOUND", "The document holds no block, or no decision, with the id the request names.")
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
