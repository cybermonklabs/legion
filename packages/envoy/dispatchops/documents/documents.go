// Package documents declares the operations on Dispatch's documents. Package documents of
// internal/dispatch/api holds the handlers (Operations).
package documents

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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

var (
	missing          = apicode.Refusal{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound}
	deleted          = apicode.Refusal{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted}
	valueInvalid     = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
	versionMissing   = apicode.Refusal{Condition: apicode.VersionMissing, Code: apicode.VersionNotFound}
	noSettledVersion = apicode.Refusal{Condition: apicode.NoSettledVersion, Code: apicode.NoVersion}
)

type SpecFormInput struct {
	routing.Chain
	ID      string                `path:"id"`
	Version routing.Optional[int] `query:"version" minimum:"1" maximum:"2147483647" doc:"The number of the version to read, up to the largest that the store holds. Without it, the latest settled version is read."`
}

type SpecFormAnswer struct{ Body displaymodel.SpecFormRead }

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
