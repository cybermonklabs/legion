package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// displayTreeHookInput is the body of POST /api/v1/markdown/_test/display-tree: a text, and how its
// soft breaks are read, "space" as every body is read or "line" as the dashboard's live view of an
// agent's turn reads one.
type displayTreeHookInput struct {
	Markdown   string `json:"markdown" required:"true"`
	SoftBreaks string `json:"soft_breaks" required:"true"`
}

// displayTreeHookResponse is the answer of POST /api/v1/markdown/_test/display-tree.
type displayTreeHookResponse struct {
	Tree displaymodel.DisplayTree `json:"tree"`
}

// displayTreeHook is POST /api/v1/markdown/_test/display-tree: the display tree the server's engine
// reads a body's text into (pmdoc.DisplayBody), with each soft break read as soft_breaks says
// (pmdoc.DisplayJSONWithSoftBreaks). It stores nothing and reads no record.
func (s *server) displayTreeHook(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input displayTreeHookInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.SoftBreaks != "space" && input.SoftBreaks != "line" {
		writeError(w, r, apicode.InvalidBody, "want {markdown, soft_breaks: space or line}")
		return
	}
	tree, err := pmdoc.DisplayJSONWithSoftBreaks(input.Markdown, pmdoc.DisplayBody, input.SoftBreaks == "line")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, displayTreeHookResponse{Tree: displaymodel.DisplayTree(tree)})
}
