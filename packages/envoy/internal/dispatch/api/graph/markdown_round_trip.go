package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/documents"
	wire "github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"strings"
)

func (s *Server) postMarkdownRoundTrip(w http.ResponseWriter, r *http.Request) {
	var input MarkdownRoundTripInput
	if !s.decodeRoundTrip(w, r, MarkdownRoundTripLimit, ErrMarkdownRoundTripTooLarge, &input) {
		return
	}
	s.AnswerMarkdownRoundTrip(w, r, input)
}

func (s *Server) postFileRoundTrip(w http.ResponseWriter, r *http.Request) {
	var input FileRoundTripInput
	if !s.decodeRoundTrip(w, r, FileRoundTripLimit, ErrFileRoundTripTooLarge, &input) {
		return
	}
	s.AnswerFileRoundTrip(w, r, input)
}

func (s *Server) decodeRoundTrip(w http.ResponseWriter, r *http.Request, limit int64, tooLarge *apicode.Refused, input any) bool {
	body, err := core.ReadJSONBodyAllowingNUL(r, input, limit, tooLarge)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	core.LogUndeclaredMembers(r, input, body)
	return true
}

func textRoundTrip(input MarkdownRoundTripInput) (string, error) {
	if refusal := core.UnstorableText("content", input.Markdown); refusal != nil {
		return "", refusal
	}
	return markdownRoundTrip(input.Markdown, false, input.NewDocument)
}

func markdownRoundTrip[T string | []byte](content T, file, newDocument bool) (string, error) {
	if refusal := documentkit.DocumentTextRefusal(content, file); refusal != nil {
		return "", refusal
	}
	text := string(content)
	rendering := docs.ReplacementRendering
	if newDocument {
		rendering = docs.SeedRendering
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

const MarkdownRoundTripLimit = documents.MarkdownRoundTripLimit

const FileRoundTripLimit = 4*((core.MaxDocumentMarkdownBytes+2)/3) + 1<<10

var (
	ErrMarkdownRoundTripTooLarge = documents.ErrMarkdownRoundTripTooLarge
	ErrFileRoundTripTooLarge     = core.Errorf(apicode.CapExceededTooLarge,
		"request body exceeds %d bytes", FileRoundTripLimit)
)

type MarkdownRoundTripInput struct {
	Markdown    string `json:"markdown" required:"true"`
	NewDocument bool   `json:"new_document,omitempty"`
}

type FileRoundTripInput struct {
	File        []byte `json:"file" required:"true"`
	NewDocument bool   `json:"new_document,omitempty"`
}

type MarkdownRoundTripResponse = wire.MarkdownRoundTripResponse

func (s *Server) AnswerMarkdownRoundTrip(w http.ResponseWriter, r *http.Request, input MarkdownRoundTripInput) {
	stored, err := textRoundTrip(input)
	s.WriteRoundTrip(w, r, stored, err)
}

func (s *Server) AnswerFileRoundTrip(w http.ResponseWriter, r *http.Request, input FileRoundTripInput) {
	stored, err := markdownRoundTrip(input.File, true, input.NewDocument)
	s.WriteRoundTrip(w, r, stored, err)
}

func (s *Server) WriteRoundTrip(w http.ResponseWriter, r *http.Request, stored string, err error) {
	if err != nil {
		s.WriteTextRefusal(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, MarkdownRoundTripResponse{Markdown: stored})
}

const TextRefusalMark = documents.TextRefusalMark

func (s *Server) WriteTextRefusal(w http.ResponseWriter, r *http.Request, refusal error) {
	w.Header().Set(contracts.TextRefusalHeader, TextRefusalMark)
	s.WriteHandlerError(w, r, refusal)
}
