package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/blocks/{block_id}/readiness", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistoryNoted(docsCompactionNote),
		Description: "What a page draws of one block before it places the document, read from one tree of the live " +
			"document with no room and no socket: node, the block as ProseMirror's JSON writes it, with every " +
			"attribute the document holds, server-owned ones such as an ask's invalid and its reason included, " +
			"which GET /api/v1/artifacts/{id}/text takes off; ask, the block's entry of that route's asks member, " +
			"null for a block that is no ask; document, sha256: and the lowercase hex SHA-256 of the JSON of that " +
			"whole tree, server-owned attributes included, one value for one tree; and admission, what the " +
			"document socket admits this request's caller with a page presenting schema_version and " +
			"schema_creatable to now, each read as the socket reads its own query: state writable, read_only " +
			"(a caller that is no person's sign-in, such as a broker-issued token, whose socket never writes; a " +
			"closed issue; or a page the live server processes or the document's elements do not admit), or " +
			"refused with code DOCUMENT_RETIRED " +
			"for a retired document, whose node is still answered. Only refused carries code and otherwise; " +
			"otherwise is writable or read_only by the same issue, fleet, page and document rule with " +
			"retirement lifted. An absent otherwise is unknown, not permission for a question action. The " +
			"room still refuses retirement. The answer grants nothing: the page's socket is admitted when it " +
			"opens. block_id is the block's whole " +
			"id or a unique prefix of 8 characters or more, a hex digit and then hex digits and hyphens alone. " +
			"404 BLOCK_NOT_FOUND for a block the live document does not hold, 400 NOT_DOCUMENT for a file or " +
			"an image, 410 ARTIFACT_DELETED for a deleted document, 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.getArtifactBlockReadinessV2,
		Resource: "readiness", Kind: kindReport,
		Query: blockReadinessV2Query{},
		Shape: routeShape{Status: http.StatusOK, Response: blockReadinessRead{}},
		IDs: &idRoute{
			Kind: "artifact", Blocks: true, NotFound: apicode.ArtifactNotFound, BlockNotFound: apicode.BlockNotFound,
		},
		Refusals: documentRefusals(undeclaredKeyRefusal, documentMissingRefusal, documentDeletedRefusal, blockMissingRefusal, artifactNotDocumentRefusal),
	}
})

// blockReadinessRead is what GET /api/v2/artifacts/{id}/blocks/{block_id}/readiness answers:
// model.BlockReadiness' fields in its own order, its ask the entry the text routes answer
// (displaymodel.TextAskWithTrees), whose answer and chosen labels carry their trees as theirs do
// (shapeTextAsks).
type blockReadinessRead struct {
	Node      model.BlockNode                `json:"node"`
	Ask       *displaymodel.TextAskWithTrees `json:"ask"`
	Document  string                         `json:"document"`
	Admission model.BlockAdmission           `json:"admission"`
}

// blockReadinessV2Query is the schema a page presents on its document socket, as raw text the
// document service reads as the socket reads them, so a value the socket admits read-only is
// answered read_only rather than refused here.
type blockReadinessV2Query struct {
	SchemaVersion   string  `query:"schema_version"`
	SchemaCreatable *string `query:"schema_creatable"`
}

// getArtifactBlockReadinessV2 answers GET /api/v2/artifacts/{id}/blocks/{block_id}/readiness
// (docs.Service.BlockReadiness) to the callers GET /api/v2/artifacts/{id}/blocks/{block_id}
// answers, by the same checks.
func (s *server) getArtifactBlockReadinessV2(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	artifact, err := loadLiveArtifactRowByID(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	query := v2Query[blockReadinessV2Query](r)
	blockID := r.PathValue("block_id")
	readiness, err := s.deps.Docs.BlockReadiness(r.Context(), docs.SocketCaller{Actor: caller}, artifact.ID, blockID, query.SchemaVersion, query.SchemaCreatable)
	if errors.Is(err, pmdoc.ErrTargetNotFound) {
		s.writeHandlerError(w, r, errorf(apicode.BlockNotFound, "the document holds no block %q", blockID))
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read := blockReadinessRead{Node: readiness.Node, Document: readiness.Document, Admission: readiness.Admission}
	if readiness.Ask != nil {
		asks := displaymodel.TextAsksWithTrees([]model.TextAsk{*readiness.Ask})
		reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
		shapeTextAsks(reader, asks)
		reader.resolve()
		read.Ask = &asks[0]
	}
	WriteJSON(w, http.StatusOK, read)
}
