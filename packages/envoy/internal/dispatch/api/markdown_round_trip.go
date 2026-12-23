package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func markdownRoundTrip[T string | []byte](content T, file, newDocument bool, replacement, seed func(markdown string) (string, error)) (string, error) {
	if refusal := documentTextRefusal(content, file); refusal != nil {
		return "", refusal
	}
	text := string(content)
	rendering := replacement
	if newDocument {
		rendering = seed
	}
	stored, err := rendering(text)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(text) == "" {
		return "", nil
	}
	return stored, nil
}

const (
	markdownRoundTripPattern = "/api/v1/markdown/round-trip"
	markdownRoundTripRoute   = http.MethodPost + " " + markdownRoundTripPattern
	fileRoundTripPattern     = "/api/v1/markdown/file-round-trip"
	fileRoundTripRoute       = http.MethodPost + " " + fileRoundTripPattern
)

const markdownRoundTripLimit = 6*maxDocumentMarkdownBytes + 1<<10

const fileRoundTripLimit = 4*((maxDocumentMarkdownBytes+2)/3) + 1<<10

var (
	errMarkdownRoundTripTooLarge = errorf(apicode.CapExceededTooLarge,
		"request body exceeds %d bytes", markdownRoundTripLimit)
	errFileRoundTripTooLarge = errorf(apicode.CapExceededTooLarge,
		"request body exceeds %d bytes", fileRoundTripLimit)
)

type markdownRoundTripInput struct {
	Markdown    string `json:"markdown" required:"true"`
	NewDocument bool   `json:"new_document,omitempty"`
}

type fileRoundTripInput struct {
	File        []byte `json:"file" required:"true"`
	NewDocument bool   `json:"new_document,omitempty"`
}

type markdownRoundTripResponse struct {
	Markdown string `json:"markdown"`
}

func (s *server) postMarkdownRoundTrip(w http.ResponseWriter, r *http.Request) {
	var input markdownRoundTripInput
	if !s.decodeRoundTrip(w, r, markdownRoundTripPattern, &input) {
		return
	}
	s.answerMarkdownRoundTrip(w, r, input)
}

func (s *server) postFileRoundTrip(w http.ResponseWriter, r *http.Request) {
	var input fileRoundTripInput
	if !s.decodeRoundTrip(w, r, fileRoundTripPattern, &input) {
		return
	}
	s.answerFileRoundTrip(w, r, input)
}

func (s *server) answerMarkdownRoundTrip(w http.ResponseWriter, r *http.Request, input markdownRoundTripInput) {
	if refusal := unstorableText("content", input.Markdown); refusal != nil {
		s.writeTextRefusal(w, r, refusal)
		return
	}
	stored, err := markdownRoundTrip(input.Markdown, false, input.NewDocument, s.replacementRendering(r), s.seedRendering(r))
	s.writeRoundTrip(w, r, stored, err)
}

func (s *server) answerFileRoundTrip(w http.ResponseWriter, r *http.Request, input fileRoundTripInput) {
	stored, err := markdownRoundTrip(input.File, true, input.NewDocument, s.replacementRendering(r), s.seedRendering(r))
	s.writeRoundTrip(w, r, stored, err)
}

func (s *server) seedRendering(r *http.Request) func(markdown string) (string, error) {
	return func(markdown string) (string, error) {
		return s.deps.Docs.SeedRendering(r.Context(), markdown)
	}
}

func (s *server) replacementRendering(r *http.Request) func(markdown string) (string, error) {
	return func(markdown string) (string, error) {
		return s.deps.Docs.ReplacementRendering(r.Context(), markdown)
	}
}

func (s *server) decodeRoundTrip(w http.ResponseWriter, r *http.Request, pattern string, input any) bool {
	if !s.requireAuthenticated(w, r) {
		return false
	}
	limit, tooLarge := routeBody(http.MethodPost, pattern)
	body, err := readJSONBodyAllowingNUL(r, input, limit, tooLarge)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	logUndeclaredMembers(r, input, body)
	return true
}

func (s *server) writeRoundTrip(w http.ResponseWriter, r *http.Request, stored string, err error) {
	if err != nil {
		s.writeTextRefusal(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, markdownRoundTripResponse{Markdown: stored})
}

const textRefusalMark = "text"

func (s *server) writeTextRefusal(w http.ResponseWriter, r *http.Request, refusal error) {
	w.Header().Set(contracts.TextRefusalHeader, textRefusalMark)
	s.writeHandlerError(w, r, refusal)
}
