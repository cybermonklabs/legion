package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// parseHookInput is the body of POST /api/v1/markdown/_test/parse.
type parseHookInput struct {
	Markdown string `json:"markdown" required:"true"`
}

// parseHookResponse is the answer of POST /api/v1/markdown/_test/parse: the tree pmdoc.Parse
// makes of the markdown, in Node.JSON's shape.
type parseHookResponse struct {
	Doc json.RawMessage `json:"doc"`
}

// parseHook is POST /api/v1/markdown/_test/parse. An upload takes anchor marks and server-owned
// attributes off its parse before it stores anything, so no stored read shows what the parse
// itself made; a browser check reads that here. The text is read with line feeds alone, as an
// upload reads it, so a refusal is the upload's for the same text, a schema refusal named the
// caller's markdown as the upload names it.
func (s *server) parseHook(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input parseHookInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	doc, err := pmdoc.Parse(pmdoc.LineFeeds(input.Markdown))
	var encoded []byte
	if err == nil {
		encoded, err = doc.JSON()
	}
	if err != nil {
		if errors.Is(err, pmdoc.ErrSchema) {
			err = fmt.Errorf("%w: %v", docs.ErrInvalidMarkdown, err)
		}
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, parseHookResponse{Doc: encoded})
}
