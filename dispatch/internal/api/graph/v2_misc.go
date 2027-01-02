package graph

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/graph/graphkit"
	"github.com/cybermonklabs/legion/dispatch/internal/displaymodel"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"

	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
)

type blockLinksV2Query struct {
	core.PageQuery `dispatch:"private"`
	From           string `query:"from"`
	To             string `query:"to"`
}

type blockLinksV2 struct {
	From                       model.GraphNode `json:"from"`
	To                         model.GraphNode `json:"to"`
	core.Page[model.BlockLink] `dispatch:"private"`
}

func (s *Server) getBlockLinksV2(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	caller, err := s.GraphReader(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	query := core.V2Query[blockLinksV2Query](r)
	documents, err := s.blockLinkDocuments(r.Context(), caller, [2]string{query.From, query.To}, apicode.ArtifactNotFound)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	links, err := refs.BlockLinks(r.Context(), s.Deps.Store.Pool, caller.Reader(), documents[0].ID, documents[1].ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, blockLinksV2{From: documents[0], To: documents[1], Page: core.PageOf(links, query.PageQuery)})
}

type referenceTargetsV2Query struct {
	core.PageQuery `dispatch:"private"`
	Ref            []string `query:"ref"`
}

func (s *Server) listReferenceTargetsV2(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[referenceTargetsV2Query](r)
	trees := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	targets, err := graphkit.Of(s.Server).ReferenceTargets(r.Context(), caller, caller.Reader(), query.Ref, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees.Resolve()
	answer := core.PageOf(targets, query.PageQuery)
	if core.AnswerNotModified(w, r, referenceTargetsV2ETag(answer)) {
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func referenceTargetsV2ETag(answer core.Page[displaymodel.ReferenceTarget]) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\ntotal=%d\nlimit=%d\noffset=%d\n", answer.Total, answer.Limit, answer.Offset)
	hashReferenceTargets(hash, answer.Items)
	return `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
}

func (s *Server) postMarkdownRoundTripV2(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[markdownRoundTripV2Input](r)
	if input.File != nil {
		s.AnswerFileRoundTrip(w, r, FileRoundTripInput{File: *input.File, NewDocument: input.NewDocument})
		return
	}
	s.AnswerMarkdownRoundTrip(w, r, MarkdownRoundTripInput{Markdown: *input.Markdown, NewDocument: input.NewDocument})
}

func (s *Server) postFileRoundTripV2(w http.ResponseWriter, r *http.Request) {
	s.AnswerFileRoundTrip(w, r, core.V2Body[FileRoundTripInput](r))
}
