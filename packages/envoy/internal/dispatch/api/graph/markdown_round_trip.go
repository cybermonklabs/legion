package graph

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *Server) postMarkdownRoundTrip(w http.ResponseWriter, r *http.Request) {
	var input core.MarkdownRoundTripInput
	if !s.decodeRoundTrip(w, r, core.MarkdownRoundTripLimit, core.ErrMarkdownRoundTripTooLarge, &input) {
		return
	}
	s.AnswerMarkdownRoundTrip(w, r, input)
}

func (s *Server) postFileRoundTrip(w http.ResponseWriter, r *http.Request) {
	var input core.FileRoundTripInput
	if !s.decodeRoundTrip(w, r, core.FileRoundTripLimit, core.ErrFileRoundTripTooLarge, &input) {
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
