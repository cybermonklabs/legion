// Package documents declares the operations on Dispatch's documents. Package documents of
// internal/dispatch/api holds the handlers (Operations).
package documents

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

// Operations is the module's set.
var Operations = routing.NewSet("documents", routing.Policy{})

var SpecForm = routing.Declare(Operations, routing.Operation[SpecFormInput, SpecFormAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/artifacts/{id}/spec-form",
		Description: "Read the form of The Spec in one version of a document, with no side effect: version=<n>, or the latest settled version. " +
			SpecFormText + "A version= that is no version number is 400 INVALID_INPUT. Without version=, a document with no settled " +
			"version is 409 NO_VERSION. A file or an image is 400 INVALID_INPUT, and an id that names no artifact 404 ARTIFACT_NOT_FOUND.",
	},
	Policy: reads("spec-form", routing.KindReport, missing, deleted, valueInvalid, versionMissing, noSettledVersion),
})

var Rename = routing.Declare(Operations, routing.Operation[RenameInput, ArtifactAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPatch,
		Path:   "/artifacts/{id}",
		Description: "Correct a document's title name. It writes the name alone - the slug, the " +
			"reference key it gives and the role the document plays do not move - appends artifact.renamed, and answers " +
			"the artifact as GET /api/v2/artifacts/{id} reads it. The event records the writer: a session names itself in " +
			"actor where its credential proves none; a person's own credential - a browser cookie, or a personal token " +
			"holding the person scope - is that person and names nothing. A name another of the owner's artifacts holds by name or " +
			"slug is 409 ARTIFACT_NAME_TAKEN, a name whose slug is one of the documents Dispatch makes itself for an " +
			"issue, on an issue's document that is not that one, 400 " +
			"ARTIFACT_ROLE_NAME, the issue's spec 400 ARTIFACT_PRIMARY, an artifact that is no " +
			"document 400 ARTIFACT_KIND_MISMATCH, a name that is empty or too long 400 INVALID_ARTIFACT, a closed issue's " +
			"document 409 ISSUE_CLOSED; 404 ARTIFACT_NOT_FOUND.",
	},
	Policy: writes(routing.CallerSignedIn,
		missing, issueClosed, deleted, ownerBusy,
		apicode.Refusal{Condition: apicode.RoleDocumentName, Code: apicode.ArtifactRoleName},
		apicode.Refusal{Condition: apicode.ArtifactNameHeld, Code: apicode.ArtifactNameTaken},
		apicode.Refusal{Condition: apicode.SpecRenamed, Code: apicode.ArtifactPrimary},
		apicode.Refusal{Condition: apicode.RenamedNotDocument, Code: apicode.ArtifactKindMismatch},
		apicode.Refusal{Condition: apicode.ArtifactNameInvalid, Code: apicode.InvalidArtifact},
		apicode.Refusal{Condition: apicode.IssueDocumentNamedDecisions, Code: apicode.DecisionsAreNodes},
	),
})

var Remove = routing.Declare(Operations, routing.Operation[RemoveInput, struct{}]{
	Huma: huma.Operation{
		Method:        http.MethodDelete,
		Path:          "/artifacts/{id}",
		DefaultStatus: http.StatusNoContent,
		Description: "Remove a document of an open issue that is still untouched: made by typing a title and never " +
			"written in (the person scope; any other credential is 403 OAUTH_SCOPE_REQUIRED). The removal is permanent. " +
			"It answers 204, appends artifact.removed on the issue and deletes the artifact row. " +
			"Dispatch keeps the room state row marked removed so a process that missed the removal can read it. " +
			"It creates no restorable delete mark. The document's name takes a new upload and no restore brings it back. " +
			"A document that holds writing or a later version, an edit that has not settled, or a comment, ask, review, approval " +
			"request, check result, read mark or link from anything in Dispatch is 409 ARTIFACT_NOT_UNTOUCHED, saying " +
			"which of those it is; the issue's spec, a document that plays a role and an artifact that is no document " +
			"read the same refusal; a project's document is 400 ARTIFACT_PROJECT_DOCUMENT; a closed issue's 409 " +
			"ISSUE_CLOSED. A document a database holds marked deleted answers 204 and nothing changes. A removal " +
			"stopped at the 5 s bound of one server transaction before its commit, behind another writer, is 503 " +
			"TRANSACTION_TIMEOUT and removed nothing; one whose bound ends while its commit runs is 503 " +
			"TRANSACTION_OUTCOME_UNKNOWN, and a read of the document shows whether it went. Sending either again is " +
			"safe. 404 ARTIFACT_NOT_FOUND.",
	},
	Policy: writes(routing.CallerPerson,
		missing, issueClosed, ownerBusy,
		apicode.Refusal{Condition: apicode.ArtifactTouched, Code: apicode.ArtifactNotUntouched},
		apicode.Refusal{Condition: apicode.ProjectDocumentRemoved, Code: apicode.ArtifactProjectDocument},
		apicode.Refusal{Condition: apicode.TransactionPastBound, Code: apicode.TransactionTimeout},
		apicode.Refusal{Condition: apicode.CommitPastBound, Code: apicode.TransactionOutcomeUnknown},
	),
})

var Changes = routing.Declare(Operations, routing.Operation[ChangesInput, ChangesAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/artifacts/{id}/changes",
		Description: "What changed between two stored versions of one document, version_from=<n>&version_to=<m>: " +
			changesText + " version_from and version_to are both required, each a version number from 1 to " +
			"2147483647 (the largest version number the store holds; another value is 400 INVALID_INPUT), and version_from below " +
			"version_to (400 INVALID_INPUT, also where one of them is missing); a version the document does not have is 404 VERSION_NOT_FOUND, a file or an image 400 INVALID_INPUT, " +
			"and 404 ARTIFACT_NOT_FOUND. Both version numbers are checked for existence first, version_from before " +
			"version_to. Then each version, in that order, must store Markdown: recorded empty Markdown is valid; " +
			"a version that stores a file is 400 INVALID_INPUT naming the version, without a file-store read. " +
			"A version with no Markdown, no bytes and no hash answers as GET of that version does: 500 FILE_MISSING " +
			"with a file store, or 503 FILE_STORE_UNCONFIGURED when no file store is configured. Neither non-Markdown row is compared as empty text. A version " +
			"holding content a newer build wrote, which this build cannot read, is 409 DOC_NEWER_CONTENT, and one " +
			"outside Dispatch's document schema is 409 DOC_SCHEMA.",
	},
	Policy: reads("changes", routing.KindReport,
		missing, deleted, versionMissing, valueInvalid, serviceDown, newerContent, outsideSchema,
		apicode.Refusal{Condition: apicode.FileBytesMissing, Code: apicode.FileMissing},
		apicode.Refusal{Condition: apicode.FileStoreNotConfigured, Code: apicode.FileStoreUnconfigured},
	),
})

var Block = routing.Declare(Operations, routing.Operation[BlockInput, BlockAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/artifacts/{id}/blocks/{block_id}",
		Description: "Where one block stands in the live document: its path from the top-level block down" +
			". block_id is the block's whole id " +
			"or a unique prefix of 8 characters or more, a hex digit and then hex digits and hyphens alone. 404 " +
			"BLOCK_NOT_FOUND for a block the live document does not hold, " +
			"400 INVALID_INPUT for a file or an image, 404 ARTIFACT_NOT_FOUND.",
	},
	Policy: routing.Policy{
		Versions: routing.OnlyV2,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightPath,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Resource: "blocks",
		Kind:     routing.KindItem,
		Key:      "{block_id}",
		IDs:      &routing.IDRoute{Kind: "artifact", Blocks: true, NotFound: apicode.ArtifactNotFound, BlockNotFound: apicode.BlockNotFound},
		Refusals: []apicode.Refusal{
			missing, deleted, valueInvalid, serviceDown, newerContent, outsideSchema,
			{Condition: apicode.BlockMissing, Code: apicode.BlockNotFound},
			{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable},
		},
	},
})

var Rebuild = routing.Declare(Operations, routing.Operation[RebuildInput, RebuildAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/artifacts/{id}/rebuilds",
		Description: "Rebuild a document history ygo cannot load (the person scope) {markdown?}: the history is replaced " +
			"by one seed update from the markdown given, which writes a version and appends artifact.version where it " +
			"differs from the latest saved version; else from the stored updates, with every edit that Dispatch could add " +
			"to the text, where they still give a document that Dispatch can read and store; else from the latest saved " +
			"version, and later edits are gone. Answers 200 the report {head, removed_checkpoints, removed_snapshots, " +
			"removed_updates, source, source_version, validation_error}; source is stored_updates, saved_version or " +
			"markdown. A document rebuilt from its stored edits gets its version at its next settlement, so source_version " +
			"names the latest version saved before the rebuild. A document that a room holds open, unless only an agent's " +
			"edit keeps it open, or that a process of another build may hold during a deploy, is 409 DOCUMENT_LIVE; an element that only a newer build knows is 409 " +
			"DOC_NEWER_CONTENT until a build that knows it serves again; a saved version outside Dispatch's document schema " +
			"is 409 DOC_SCHEMA where no markdown is given; one whose history loads 409 DOCUMENT_LOADS, markdown given to a closed issue's " +
			"document 409 ISSUE_CLOSED, a file or an image 400 NOT_DOCUMENT; 404 ARTIFACT_NOT_FOUND.",
	},
	Body: routing.BodyForm{WritesContent: true},
	Policy: rebuilds(
		missing, issueClosed, deleted, ownerBusy, serviceDown, newerContent, outsideSchema,
		apicode.Refusal{Condition: apicode.ArtifactNotDocument, Code: apicode.NotDocument},
		apicode.Refusal{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		apicode.Refusal{Condition: apicode.DocumentOpenInRoom, Code: apicode.DocumentLive},
		apicode.Refusal{Condition: apicode.DocumentHistoryLoads, Code: apicode.DocumentLoads},
		apicode.Refusal{Condition: apicode.EarlierPageWrite, Code: apicode.EarlierPageRefused},
		apicode.Refusal{Condition: apicode.DeletedSinceRead, Code: apicode.DocumentDeletedSinceRead},
		apicode.Refusal{Condition: apicode.DeleteCountAboveDocument, Code: apicode.DeleteCountNotRead},
		apicode.Refusal{Condition: apicode.PlanDocumentWriterNotHolder, Code: apicode.RunReportForbidden},
		apicode.Refusal{Condition: apicode.PlanDocumentGrantStale, Code: apicode.RunReportConflict},
		apicode.Refusal{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
		apicode.Refusal{Condition: apicode.MarkdownRefused, Code: apicode.InvalidMarkdown},
		apicode.Refusal{Condition: apicode.AskBlockRefused, Code: apicode.InvalidAskBlock},
		apicode.Refusal{Condition: apicode.CICheckRuleBroken, Code: apicode.InvalidCICheck},
		apicode.Refusal{Condition: apicode.CheckBranchesInvalid, Code: apicode.InvalidCheckBranches},
		apicode.Refusal{Condition: apicode.BodyTooLarge, Code: apicode.CapExceededTooLarge},
		apicode.Refusal{Condition: apicode.RetiredDocumentWritten, Code: apicode.DocumentRetired},
		apicode.Refusal{Condition: apicode.RetiredDecisionsDocumentWritten, Code: apicode.DecisionsAreNodes},
	),
})

func reads(resource string, kind routing.ResourceKind, refusals ...apicode.Refusal) routing.Policy {
	return routing.Policy{
		Versions: routing.OnlyV2,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightPath,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Resource: resource,
		Kind:     kind,
		IDs:      &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
		Refusals: refusals,
	}
}

func rebuilds(refusals ...apicode.Refusal) routing.Policy {
	policy := writes(routing.CallerPerson, refusals...)
	policy.Resource, policy.Kind, policy.Key = "rebuilds", routing.KindCollection, ""
	return policy
}

func writes(caller routing.CallerKind, refusals ...apicode.Refusal) routing.Policy {
	return routing.Policy{
		Versions: routing.OnlyV2,
		Caller:   routing.Caller{Kind: caller},
		Sight:    routing.SightPath,
		Scope:    routing.ScopeProject,
		Resource: "artifacts",
		Kind:     routing.KindItem,
		Key:      "{id}",
		IDs:      &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
		Refusals: append(refusals, valueInvalid),
	}
}

var (
	missing          = apicode.Refusal{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound}
	deleted          = apicode.Refusal{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted}
	issueClosed      = apicode.Refusal{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed}
	ownerBusy        = apicode.Refusal{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull}
	valueInvalid     = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
	versionMissing   = apicode.Refusal{Condition: apicode.VersionMissing, Code: apicode.VersionNotFound}
	noSettledVersion = apicode.Refusal{Condition: apicode.NoSettledVersion, Code: apicode.NoVersion}
	serviceDown      = apicode.Refusal{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable}
	newerContent     = apicode.Refusal{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent}
	outsideSchema    = apicode.Refusal{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema}
)

type SpecFormInput struct {
	routing.Chain
	ID      string                `path:"id"`
	Version routing.Optional[int] `query:"version" minimum:"1" maximum:"2147483647" doc:"The number of the version to read, up to the largest that the store holds. Without it, the latest settled version is read."`
}

type SpecFormAnswer struct{ Body specform.SpecFormRead }

type RenameInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body RenameArtifactInput
}

type RenameArtifactInput struct {
	Name  string       `json:"name" required:"true"`
	Actor *model.Actor `json:"actor,omitempty"`
}

type RemoveInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body *resource.ActorInput
}

type ArtifactAnswer struct{ Body displaymodel.ArtifactV2 }

type ChangesInput struct {
	routing.Chain
	ID          string                `path:"id"`
	VersionFrom routing.Optional[int] `query:"version_from" minimum:"1" maximum:"2147483647" doc:"The number of the earlier version. The comparison needs it."`
	VersionTo   routing.Optional[int] `query:"version_to" minimum:"1" maximum:"2147483647" doc:"The number of the later version. The comparison needs it."`
}

type ChangesAnswer struct{ Body wire.ArtifactChanges }

type BlockInput struct {
	routing.Chain
	ID      string `path:"id"`
	BlockID string `path:"block_id"`
}

type BlockAnswer struct{ Body model.BlockPath }

type RebuildInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body RebuildArtifactInput
}

type RebuildArtifactInput struct {
	Markdown    *string `json:"markdown"`
	DeleteCount *int64  `json:"delete_count" description:"The document's count of deletes (the delete_count its text read answers) the supplied markdown was made at; absent is 0. Supplied markdown is refused 409 DOCUMENT_DELETED_SINCE_READ when made at a count below the document's, and 400 DELETE_COUNT_NOT_READ when it names a count above it, which no read printed. From a page of an earlier build, either is refused 409 EARLIER_PAGE_REFUSED. No refusal stores anything. A rebuild with no markdown stores no caller's text and is not judged by it."`
}

type RebuildAnswer struct{ Body wire.ArtifactRebuildReport }

// SpecFormText says what each member of a SpecFormRead holds.
const SpecFormText = "The answer names the scope, the root, the part the document plays, the count of each kind of text and the findings: findings holds at most 500 of them, and findings_total counts them all. finding_lines are the lines that list those findings, as dispatch spec-form prints them: a head that counts the texts that break the form when Dispatch refuses the approval, then one line for each finding, as the refusal of an approval request writes it, then a line that says how many it lists when it lists fewer than findings_total. It also names the list of terms of the root. The scope is covered, list, no_root, root, outside or not_spec. It lists the findings of a document out of scope too. refuses_approval says if Dispatch refuses an approval request or an approval of that version. A version that the document does not have is 404 VERSION_NOT_FOUND." +
	" The response fields are artifact_id, name, version, in_scope, scope, plays, root, texts, findings, " +
	"findings_total, finding_lines, terms, unread and refuses_approval. The scope is covered for a " +
	"descendant issue's spec or Verification document, or list for the root's terms.md. Only these two " +
	"are in_scope. no_root means that no root is configured. root means another document of the root " +
	"issue. outside means the document has no issue or has no named root. not_spec means the document is " +
	"under a root but plays neither role. The plays field is spec, verification or the empty string. The " +
	"root field names the nearest configured root or is null if there is none, or if the caller may not " +
	"read its issue. For a limited member the person rule checks only their own name, the project's " +
	"owner, and people who have written or acted there. Email addresses are checked without a " +
	"person lookup. What a caller is told is also held to what they may read: terms and unread entries " +
	"of an issue they may not read are left out, and a finding " +
	"that names the document of such an issue no longer names that document or its issue, and says that " +
	"a document the caller may not read is the cause. The refuses_approval field " +
	"is true only if the document is in scope and has a finding. Dispatch checks the document even if no " +
	"root is configured. It stops the check when the client cancels the request. Each term entry contains " +
	"term, definition, document, version and issue. Dispatch sorts the list by term and returns an empty " +
	"list when the document has no root. unread lists each approved version under the root that Dispatch " +
	"could not read while it made the term list. This can include a version of the document this route " +
	"checks. An unreadable latest approved version supplies no terms. An unreadable older approved " +
	"version affects only the order of competing definitions from readable latest versions. "

const changesText = "both versions read " +
	"from their stored markdown with every ask block cut out, so the block index's deferred pass is never waited for. " +
	"Exactly one of three holds: decision_only, true when the two stored texts differ and cut to the same text; " +
	"unchanged, true when the two differ in nothing any section or block holds (the stored texts are the same, or the " +
	"cut texts name nothing and are not decision-only); or sections and blocks name at least one item. sections and " +
	"blocks are empty when decision_only or unchanged is true. sections is each top-level unit whose text differs, " +
	"that moved, or that one version alone holds: a `##` section by heading and occurrence (the heading's text as a " +
	"heading anchor reads it, without markdown's syntax and with a line break in it as a line feed; 0 for the first " +
	"section of that heading, so a `##` heading with no words counts from occurrence 1), and a run of the text outside " +
	"every `##` section (the title and what stands above the first `##`, or what follows a `#` heading up to the next " +
	"`##`) under heading \"\" and occurrence 0 with its place: place before_first_section, or place after_section " +
	"with after_heading and after_occurrence naming the `##` section directly before the run, in the later version for " +
	"a changed, added or moved run and in the earlier for a removed one. A `#` or `##` heading that holds a line " +
	"break, which is stored in setext form with no `#`, cuts the document as any heading of its level does. blocks is " +
	"each typed block but an ask whose text or any attribute differs, by id and type. Each unit and block is marked " +
	"changed, added or removed, and a unit whose text is the same is marked moved when its place among the " +
	"document's top-level units is another: it stands outside one longest common subsequence of the two versions' " +
	"orders of the units both hold, and of several that long the one kept holds the later version's earliest units, " +
	"so of two units that swapped places the later version's second is moved. Both versions hold a run when both hold " +
	"its text at the same place, and then, among the runs left in each version, the n-th run of one text in each is " +
	"one run in both, so adding or removing one copy of a repeated run moves no other copy's match; a run the other " +
	"version does not hold pairs with that version's unpaired run at the same place and is marked changed, and a run " +
	"left unpaired is added or removed. A block is never marked moved. Each list holds the later version's items in " +
	"its document order, a moved unit where the later version holds it, then what only the earlier holds, in its " +
	"order."
