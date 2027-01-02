package graph

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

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
