package graph

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/internal/contracts"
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

const MarkdownRoundTripLimit = 6*core.MaxDocumentMarkdownBytes + 1<<10

const FileRoundTripLimit = 4*((core.MaxDocumentMarkdownBytes+2)/3) + 1<<10

var (
	ErrMarkdownRoundTripTooLarge = core.Errorf(apicode.CapExceededTooLarge,
		"request body exceeds %d bytes", MarkdownRoundTripLimit)
	ErrFileRoundTripTooLarge = core.Errorf(apicode.CapExceededTooLarge,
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

type markdownRoundTripV2Input struct {
	Markdown    *string `json:"markdown" description:"The text that an inline upload sends as its content. The body names this or file."`
	File        *[]byte `json:"file" description:"The bytes of a file that an upload sends as its file part. The body names this or markdown."`
	NewDocument bool    `json:"new_document,omitempty"`
}

var _ routing.JSONBodyValidator = (*markdownRoundTripV2Input)(nil)

func (input *markdownRoundTripV2Input) ValidateJSONBody([]byte) error {
	switch {
	case input.Markdown == nil && input.File == nil:
		return core.InputErrorf("markdown", apicode.InvalidInput, "the body names neither markdown nor file: send one of the two, an empty one for an empty text")
	case input.Markdown != nil && input.File != nil:
		return core.InputErrorf("file", apicode.InvalidInput, "the body names both markdown and file: send only one of the two")
	}
	return nil
}

type MarkdownRoundTripResponse struct {
	Markdown string `json:"markdown"`
}

func (s *Server) AnswerMarkdownRoundTrip(w http.ResponseWriter, r *http.Request, input MarkdownRoundTripInput) {
	if refusal := core.UnstorableText("content", input.Markdown); refusal != nil {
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
