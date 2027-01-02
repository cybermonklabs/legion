// Package documents declares the operations on Dispatch's documents. Package documents of
// internal/dispatch/api holds the handlers (Operations).
package documents

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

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
	Policy: routing.Policy{
		Versions: routing.OnlyV2,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightPath,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		Resource: "spec-form",
		Kind:     routing.KindReport,
		IDs:      &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
		Refusals: []apicode.Refusal{missing, deleted, valueInvalid, versionMissing, noSettledVersion},
	},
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
