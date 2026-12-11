package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/artifacts",
	Auth:    authAny,
	Description: fmt.Sprintf("Upload an issue document or file (JSON or multipart). A text/markdown upload is a document; any other is an image only when its bytes are a PNG, JPEG, GIF or WebP, stored under the type its bytes are whatever was declared, and otherwise a file under its declared type. The issue's plan and Verification document are always documents: a file or an image under the name or the slug of one of them (plan.md, verification.md; plan-md, verification-md) is 400 ARTIFACT_ROLE_NAME, and a Markdown upload under such a name where an earlier upload stored a file or an image makes it that document as its next version, its earlier versions still served as the files they are. A name no artifact has yet is 400 INVALID_ARTIFACT when it, or the reference key <owner>/<slug> it gives the new artifact, is over %d bytes; an upload under an existing artifact's name is never refused for its length. A new version that is not a person's own and leaves out or retypes the block of an answered ask is 409 ANSWERED_ASK_KEPT, as POST /api/v1/artifacts/{id}/edits answers it, and writes no version. An upload under the name or slug of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing. A new document whose name gives the slug of a decisions document is 409 DECISIONS_ARE_NODES, and so is an upload of that name once the issue's decisions document is retired, rather than DOCUMENT_RETIRED: a decision is a `decision` block in the spec. An upload of that name while the issue's decisions document an earlier release stored still stands is that document's next version. On an issue Legion runs, an upload of its spec or Verification document, a file under the name verification.md among them, by a session that is no person and no architect of the issue or of an issue above it is 403 DOCUMENT_WRITER_NOT_ARCHITECT. The command bar's in-process caller makes an upload conditional by a condition on the request's context, never a body member: its undo's write back names the document its read found, else 409 DOCUMENT_CHANGED with nothing written (a name no document has is refused the same), beside the token that read returned as the body's precondition, else 409 PRECONDITION_FAILED, and its upload is a create alone - with force too - a name the owner already holds when the upload takes the owner's lock being 409 DOCUMENT_EXISTS with nothing written, unless the write's read before found the document or file of its name, when the upload expects that artifact at the latest version the read found, another version written since (or the artifact gone) being 409 DOCUMENT_CHANGED with nothing written; a write back carrying none of these and no precondition is 500 GOING_CONDITION_MISSING, nothing written. A body naming expect_new, from any client, is answered as one that does not name it. The answer is {artifact, version, previous_version}: previous_version is the number of the newest version the upload wrote its next version over, as the upload found it under the owner's lock (0 for an artifact that held none yet), and null where the upload made the artifact."+
		"\n\n"+
		"Upload a multipart file or JSON {name, content, summary?, actor?} to create a version.\n\n"+
		"Use Content-Type: application/json for the JSON form. A file with media type text/markdown is a "+
		"document.\n\n"+
		"The image version's mime gives the type detected from its bytes. For example, a JPEG declared "+
		"image/png has mime image/jpeg. An SVG is a file under its declared type.\n\n"+
		"An upload matches an existing issue artifact by name or slug. Uploading as plan-md when the artifact "+
		"is plan.md creates its next version, not a second artifact.\n\n"+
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
		"For a new issue artifact, the %[1]d-byte bound protects the B-tree entry for the reference key. 400 "+
		"INVALID_ARTIFACT names the bound whether the name or the resulting <owner>/<slug> is too long.\n\n"+
		"An ask block must have one or more paragraphs followed by at most one final bullet list. A new "+
		"version checks the asks it creates or changes. An invalid ask block gives 400 INVALID_ASK_BLOCK. A "+
		"check block that breaks a ci_check or ci_repo rule gives 400 INVALID_CI_CHECK.\n\n"+
		"%s"+
		"If a process may hold an open room, Dispatch instead gives 413 CAP_EXCEEDED and gives the cause and "+
		"next step. Close the document in all browsers and wait two minutes if a room is open. Wait two "+
		"minutes if a live process did not answer or could not be asked. Wait for deployment to finish if "+
		"another build is live. Read the document again before uploading if another rebuild is in progress. A "+
		"room that starts loading after its process answered is not covered. A stale listener can hide a live "+
		"process from the count. Edits a room accepts before its replacement close do not reach storage.\n\n"+
		"If the configured bucket rejects the file, Dispatch gives 502 FILE_STORE_UNAVAILABLE and writes no "+
		"version.\n\n"+
		"A fresh upload to a closed issue gives 409 ISSUE_CLOSED before dispatch spools the body, with or "+
		"without a key. It does not claim the key. For a repeat that has a stored answer, is still in flight, "+
		"or committed without returning its answer, the key decides the response regardless of issue status. "+
		"A successful upload replay still answers 201 after the issue closes. A malformed Idempotency-Key "+
		"gives 400 KEY_INVALID first.",
		maxNewArtifactKeyBytes, artifactUploadLimitsDescription,
	),
	Handler:    (*server).uploadArtifact,
	Successor:  successorIs(http.MethodPost, "/issues/{key}/artifacts"),
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: artifactUploadResponse{},
		Request: jsonArtifactUpload{}, Multipart: true, Advice: writeAdvice{},
	},
})

var artifactUploadLimitsDescription = routeDescriptionNumbers.Sprintf(
	"An upload gives 413 CAP_EXCEEDED above %d MiB for Markdown or %d MiB for a file. It also refuses more "+
		"than %d weighted Markdown elements and reports the line that exceeds the bound. A replacement "+
		"above the stored Markdown byte or element limit is refused if it also grows that measure. Formatting "+
		"above %[4]d items in one update gives 413 CAP_EXCEEDED and names the item count.\n\n"+
		"ygo can decode up to %[4]d items in an update. A live document retains items deleted by prior "+
		"versions, so repeated uploads can reach the limit even with small text. When the replacement would "+
		"exceed it and no process may hold its room, Dispatch replaces the stored history with a single "+
		"update. It keeps saved versions, block IDs, anchors and margin records.\n\n",
	pmdoc.MaxDocumentBytes>>20, maxArtifactBlobSize>>20, pmdoc.MaxDocumentElements, docs.MaxUpdateItems(),
)
