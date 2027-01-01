package apicode

var (
	DocumentMissing = Condition{"document missing"}
)

var (
	BlockMissing   = Condition{"block missing"}
	VersionMissing = Condition{"version missing"}
)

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
)

var (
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
	// DeletedSinceRead is a write of a document's content made at a count of deletes below the
	// document's, from a caller that is no earlier page: the document was deleted after the caller
	// read it, so the write can carry text the delete took away. A count above the document's is
	// DeleteCountAboveDocument.
	DeletedSinceRead = Condition{"document deleted since its read"}
	// NoSettledVersion is a review, an approval request or a spec-form read of a document that has
	// no settled version yet.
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
)

var (
	// DocumentOpenInRoom is a rebuild whose document may be held open by a room.
	DocumentOpenInRoom = Condition{"document open in a room"}
	// DocumentHistoryLoads is the rebuild of a document whose history loads.
	DocumentHistoryLoads = Condition{"document history loads"}
	// ReviewedVersionMoved is a review naming the version its caller read, where the review would
	// record another.
	ReviewedVersionMoved = Condition{"reviewed version moved"}
)

var (
	// AnchorInvalid is an anchor that names no document or neither a quote nor a mark, a document
	// of another owner, or a quote of text where its mark cannot stand.
	AnchorInvalid = Condition{"anchor invalid"}
)

var (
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
	// UploadVersionMissing is an upload that replaces a document Dispatch can read and names no
	// version of it: it sends no precondition.
	UploadVersionMissing = Condition{"upload version missing"}
)

var (
	// DocumentPreconditionUnmet is a write's precondition the live document no longer meets, or
	// one on a first upload of a name, which replaces no version.
	DocumentPreconditionUnmet = Condition{"document precondition unmet"}
	// ReadVersionPassed is a block edit that names a version of the document other than the one
	// its live text stands at, or that names any version while its live text has not settled into
	// one.
	ReadVersionPassed = Condition{"read version passed"}
	// TextLeftEmpty is a block edit after which the document would hold no text.
	TextLeftEmpty = Condition{"text left empty"}
	// AskBlockInBlockEdit is an ask block in the markdown of a block edit, which would open an ask
	// to people.
	AskBlockInBlockEdit = Condition{"ask block in a block edit"}
	// EditLost is an edit, a suggestion's accept, or a reject whose update reinserted kept text,
	// whose text a concurrent change removed before it could be versioned.
	EditLost = Condition{"edit lost to a concurrent change"}
	// QuoteAmbiguous is a quote an edit or an anchor names that the document holds in several
	// places, or a quote a reply names that its block holds more than once, with no occurrence.
	QuoteAmbiguous = Condition{"quote ambiguous"}
)

var (
	// TargetMissing is a quote, a heading or a block that an edit or an anchor names and the
	// document does not hold, or a quote a reply names that its block does not hold at the
	// occurrence it names.
	TargetMissing = Condition{"target missing"}
)

var (
	// AnchorMarkMissing is an anchor's mark_id that its document does not hold when the wait for
	// it ends.
	AnchorMarkMissing = Condition{"anchor mark missing"}
	// AnchorDocumentMissing is an anchor whose artifact names, by id or slug, no document of the
	// issue the write is on, or the stored anchor of a comment whose document has no row left.
	AnchorDocumentMissing = Condition{"anchor document missing"}
	AnchorBlockChanged    = Condition{"anchor block range no longer holds its quote"}
)

var (
	// MarkdownRefused is markdown a write puts into a document that is no Proof document, that
	// repeats a block id, or that leaves an open anchor's quote nowhere its mark may stand, or a
	// block pointer it introduces that names a block the pointer may not name.
	MarkdownRefused = Condition{"markdown refused"}
)

var (
	// DocumentPastSizeBound is a write that would leave a document, its margin or the marks on its
	// text larger than the server stores.
	DocumentPastSizeBound = Condition{"document past its size bound"}
)

var (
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
)

var (
	// DecisionTextMoved is a keep of a decision whose text changed since the caller read it.
	DecisionTextMoved = Condition{"decision text moved"}
	// KeepWithoutDigest is a keep of a decision that names no text_sha256.
	KeepWithoutDigest = Condition{"keep without a digest"}
)

var (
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
)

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
)

var (
	DefineModelUnconfigured = Condition{"model group of Define unconfigured"}
)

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
)
