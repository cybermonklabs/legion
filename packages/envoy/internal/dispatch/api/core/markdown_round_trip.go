package core

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func markdownRoundTrip[T string | []byte](content T, file, newDocument bool) (string, error) {
	if refusal := documentTextRefusal(content, file); refusal != nil {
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

const MarkdownRoundTripLimit = 6*MaxDocumentMarkdownBytes + 1<<10

const FileRoundTripLimit = 4*((MaxDocumentMarkdownBytes+2)/3) + 1<<10

var (
	ErrMarkdownRoundTripTooLarge = Errorf(apicode.CapExceededTooLarge,
		"request body exceeds %d bytes", MarkdownRoundTripLimit)
	ErrFileRoundTripTooLarge = Errorf(apicode.CapExceededTooLarge,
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

type MarkdownRoundTripResponse struct {
	Markdown string `json:"markdown"`
}

func (s *Server) AnswerMarkdownRoundTrip(w http.ResponseWriter, r *http.Request, input MarkdownRoundTripInput) {
	if refusal := UnstorableText("content", input.Markdown); refusal != nil {
		s.WriteTextRefusal(w, r, refusal)
		return
	}
	stored, err := markdownRoundTrip(input.Markdown, false, input.NewDocument)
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

const TextRefusalMark = "text"

func (s *Server) WriteTextRefusal(w http.ResponseWriter, r *http.Request, refusal error) {
	w.Header().Set(contracts.TextRefusalHeader, TextRefusalMark)
	s.WriteHandlerError(w, r, refusal)
}
