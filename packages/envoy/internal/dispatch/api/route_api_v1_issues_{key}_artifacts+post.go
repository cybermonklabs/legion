package api

import (
	"fmt"
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/artifacts",
	Auth:        authAny,
	Description: fmt.Sprintf("Upload an issue document or file (JSON or multipart). A text/markdown upload is a document; any other is an image only when its bytes are a PNG, JPEG, GIF or WebP, stored under the type its bytes are whatever was declared, and otherwise a file under its declared type. The issue's plan and Verification document are always documents: a file or an image under the name or the slug of one of them (plan.md, verification.md; plan-md, verification-md) is 400 ARTIFACT_ROLE_NAME, and a Markdown upload under such a name where an earlier upload stored a file or an image makes it that document as its next version, its earlier versions still served as the files they are. A name no artifact has yet is 400 INVALID_ARTIFACT when it, or the reference key <owner>/<slug> it gives the new artifact, is over %d bytes; an upload under an existing artifact's name is never refused for its length. A new version that is not a person's own and leaves out or retypes the block of an answered ask is 409 ANSWERED_ASK_KEPT, as POST /api/v1/artifacts/{id}/edits answers it, and writes no version. An upload under the name or slug of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing. A new document whose name gives the slug of a decisions document is 409 DECISIONS_ARE_NODES, and so is an upload of that name once the issue's decisions document is retired, rather than DOCUMENT_RETIRED: a decision is a `decision` block in the spec. An upload of that name while the issue's decisions document an earlier release stored still stands is that document's next version. On an issue Legion runs, an upload of its spec or Verification document, a file under the name verification.md among them, by a session that is no person and no architect of the issue or of an issue above it is 403 DOCUMENT_WRITER_NOT_ARCHITECT. The command bar's in-process caller makes an upload conditional by a condition on the request's context, never a body member: its undo's write back names the document its read found, else 409 DOCUMENT_CHANGED with nothing written (a name no document has is refused the same), beside the token that read returned as the body's precondition, else 409 PRECONDITION_FAILED, and its upload is a create alone - with force too - a name the owner already holds when the upload takes the owner's lock being 409 DOCUMENT_EXISTS with nothing written, unless the write's read before found the document or file of its name, when the upload expects that artifact at the latest version the read found, another version written since (or the artifact gone) being 409 DOCUMENT_CHANGED with nothing written; a write back carrying none of these and no precondition is 500 GOING_CONDITION_MISSING, nothing written. A body naming expect_new, from any client, is answered as one that does not name it. The answer is {artifact, version, previous_version}: previous_version is the number of the newest version the upload wrote its next version over, as the upload found it under the owner's lock (0 for an artifact that held none yet), and null where the upload made the artifact.", maxNewArtifactKeyBytes),
	Handler:     (*server).uploadArtifact,
	Successor:   successorIs(http.MethodPost, "/issues/{key}/artifacts"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: artifactUploadResponse{},
		Request: jsonArtifactUpload{}, Multipart: true, Advice: writeAdvice{},
	},
})
