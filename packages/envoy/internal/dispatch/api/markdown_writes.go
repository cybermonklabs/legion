package api

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// markdownWriteInput is a client-built document tree. The production decoder validates its
// nodes, marks, attributes, content rules and depth before the shared serializer reads it.
type markdownWriteInput struct {
	Doc json.RawMessage `json:"doc" required:"true"`
}

func (s *server) postMarkdownWrite(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	input := v2Body[markdownWriteInput](r)
	doc, err := pmdoc.FromJSON(input.Doc)
	if err != nil {
		writeError(w, r, apicode.InvalidMarkdown, err.Error())
		return
	}
	markdown, err := pmdoc.Render(doc)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, markdownRoundTripResponse{Markdown: markdown})
}
