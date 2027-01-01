package documents

import (
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

var RoutePostV1IssuesKeyArtifacts = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/artifacts",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: fmt.Sprintf("Upload an issue document or file (JSON or multipart). A text/markdown upload is a document; any other is an image only when its bytes are a PNG, JPEG, GIF or WebP, stored under the type its bytes are whatever was declared, and otherwise a file under its declared type. The issue's plan and Verification document are always documents: a file or an image under the name or the slug of one of them (plan.md, verification.md; plan-md, verification-md) is 400 ARTIFACT_ROLE_NAME, and a Markdown upload under such a name where an earlier upload stored a file or an image makes it that document as its next version, its earlier versions still served as the files they are. A name no artifact has yet is 400 INVALID_ARTIFACT when it is over %[1]d bytes, or when the reference key <owner>/<slug> it gives the new artifact is over %[2]d bytes; an upload under an existing artifact's name is never refused for its length. A new version that is not a person's own and leaves out or retypes the block of an answered ask is 409 ANSWERED_ASK_KEPT, as POST /api/v1/artifacts/{id}/edits answers it, and writes no version. An upload under the name or slug of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing. A new document whose name gives the slug of a decisions document is 409 DECISIONS_ARE_NODES, and so is an upload of that name once the issue's decisions document is retired, rather than DOCUMENT_RETIRED: a decision is a `decision` block in the spec. An upload of that name while the issue's decisions document an earlier release stored still stands is that document's next version."+
		"\n\n"+
		"Upload a multipart file or JSON {name, content, summary?, actor?} to create a version.\n\n"+
		"Use Content-Type: application/json for the JSON form. A file with media type text/markdown is a "+
		"document.\n\n"+
		"The image version's mime gives the type detected from its bytes. For example, a JPEG declared "+
		"image/png has mime image/jpeg. An SVG is a file under its declared type.\n\n"+
		"An upload matches an existing issue artifact by name or slug. Uploading as plan-md when the artifact "+
		"is plan.md creates its next version, not a second artifact.\n\n"+
		artifactUploadVersionDescription+
		"An issue has at most one document in each role. The reserved slugs for verification.md and plan.md "+
		"set the verification and plan roles. Later uploads keep the role on the same artifact. The issue read "+
		"gives verification_artifact_id and plan_artifact_id for the documents that exist.\n\n"+
		"The Verification tab uses verification_artifact_id and the Plan tab uses plan_artifact_id.\n\n"+
		"An upload of the name of a decisions document an earlier release stored gives the document no role. "+
		"The issue read's decisions_artifact_id names that document while it stands and is \"\" once it is "+
		"retired, for one release. The refusal of a new decisions document stays: a route keeps a thing it "+
		"stops taking declared and refuses it by name.\n\n"+
		"An older document with a reserved slug but no stored role is readable by its slug. The next upload "+
		"for that artifact sets its role without creating a new artifact.\n\n"+
		"Plan reviews take only the plan document. Approval requests refuse the plan document. Use "+
		"include_verification in POST /api/v1/artifacts/{id}/approval-requests to request approval of the "+
		"Verification document with the spec. GET /api/v1/issues/{key}/results reads the Verification "+
		"document's check blocks.\n\n"+
		"POST /api/v1/artifacts/{id}/plan-reviews takes only the plan. "+
		"POST /api/v1/artifacts/{id}/approval-requests refuses it. Use "+
		"dispatch request-approval --include-verification to set include_verification.\n\n"+
		"An upload that changes the artifact's kind normally gives 400 ARTIFACT_KIND_MISMATCH. The refusal "+
		"names the artifact's slug, name and existing kind. The reserved role document conversion described "+
		"above is an exception.\n\n"+
		"For a new issue artifact, the %[2]d-byte bound on the reference key <owner>/<slug> keeps the address of "+
		"each of its blocks and versions short enough to store. 400 INVALID_ARTIFACT names the bound that the "+
		"name or the reference key is past.\n\n"+
		"An ask block must have one or more paragraphs followed by at most one final bullet list. A new "+
		"version checks the asks it creates or changes. An invalid ask block gives 400 INVALID_ASK_BLOCK. A "+
		"check block that breaks a ci_check or ci_repo rule gives 400 INVALID_CI_CHECK.\n\n"+
		"%s"+
		"If a process holds an open room, Dispatch gives 413 CAP_EXCEEDED with the cause and next step. "+
		"Close the document in all browsers and wait two minutes. An unanswered or refused room question "+
		"returns 409 DOCUMENT_LIVE and writes nothing. Wait two minutes before uploading again. Another "+
		"live build gives 413 CAP_EXCEEDED: wait for deployment to finish. Another rebuild gives 413 "+
		"CAP_EXCEEDED: read the document again before uploading. A room that starts loading after its "+
		"process answered is not covered. Edits a room accepts before its replacement closes do not reach storage.\n\n"+
		"If the configured bucket rejects the file, Dispatch gives 502 FILE_STORE_UNAVAILABLE and writes no "+
		"version.\n\n"+
		"A fresh upload to a closed issue gives 409 ISSUE_CLOSED before dispatch spools the body, with or "+
		"without a key. It does not claim the key. For a repeat that has a stored answer, is still in flight, "+
		"or committed without returning its answer, the key decides the response regardless of issue status. "+
		"A successful upload replay still answers 201 after the issue closes. A malformed Idempotency-Key "+
		"gives 400 KEY_INVALID first.",
		core.MaxNewArtifactNameBytes, documentkit.MaxNewArtifactKeyBytes, ArtifactUploadLimitsDescription,
	) + "\n\n" + core.PlanDocumentWriteText("Writing new Markdown by upload to") +
		" A replay of a successful upload under its Idempotency-Key answers the saved version without these checks." + "\n\n" + core.PointerIndexOwedDescription,
	Recovery: func(s *core.Server) core.RecoveryRoute {
		return core.RecoverableWrite[core.UploadRecovery]{Write: (&Server{Server: s}).uploadArtifact, Replay: Of(s).ReplayUpload(Of(s).ReplayedUploadV1), KeepsAnswer: true}.On(s)
	},
	BodyLimit:          core.UploadBodyLimit,
	RefusesClosedOwner: true,
	Successor:          core.SuccessorIs(http.MethodPost, "/issues/{key}/artifacts"),
	WriteClass:         routing.ScopeProject,
	WritesContent:      true,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: ArtifactUploadResponse{},
		Request: documentkit.JsonArtifactUpload{}, Multipart: true, Advice: displaymodel.WriteAdvice{},
	},
})

const artifactUploadVersionDescription = "An upload that replaces a document names the version it replaces: " +
	"precondition {document} holds the token GET /api/v1/artifacts/{id}/text answers, and multipart takes the same " +
	"JSON in the precondition field. A replacement that names none is 400 PRECONDITION_REQUIRED and writes nothing, " +
	"and a token the document no longer carries is 409 PRECONDITION_FAILED. A document outside the Proof schema " +
	"has no token, so the upload that repairs it names none.\n\n"

var ArtifactUploadLimitsDescription = core.RouteDescriptionNumbers.Sprintf(
	"An upload gives 413 CAP_EXCEEDED above %d MiB for Markdown or %d MiB for a file. It also refuses more "+
		"than %d weighted Markdown elements and reports the line that exceeds the bound. A replacement "+
		"above the stored Markdown byte or element limit is refused if it also grows that measure. Formatting "+
		"above %[4]d items in one update gives 413 CAP_EXCEEDED and names the item count.\n\n"+
		"ygo can decode up to %[4]d items in an update. A live document retains items deleted by prior "+
		"versions, so repeated uploads can reach the limit even with small text. When the replacement would "+
		"exceed it and no process may hold its room, Dispatch replaces the stored history with a single "+
		"update. It keeps saved versions, block IDs, anchors and margin records.\n\n",
	pmdoc.MaxDocumentBytes>>20, core.MaxArtifactBlobSize>>20, pmdoc.MaxDocumentElements, docs.MaxUpdateItems(),
)
