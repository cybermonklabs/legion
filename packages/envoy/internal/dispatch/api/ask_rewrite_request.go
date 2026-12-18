package api

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// ask_rewrite_request.go serves the requests of a person's Rewrite: POST /asks/{id}/rewrites, a
// Rewrite with no instructions, and POST /asks/{id}/instructed-rewrites, one with the person's
// own, at /api/v1 and /api/v2. Both take their request to one core (serveAskRewrite), which starts
// the run or answers the run that holds the ask (startAskRewrite, ask_rewrite.go) and records the
// request under its route.

// The routes a Rewrite request's writing_check_events row names: a Rewrite's, and one with the
// person's instructions.
const (
	rewriteRequestedRoute           = "/api/v1/asks/{id}/rewrites"
	instructedRewriteRequestedRoute = "/api/v1/asks/{id}/instructed-rewrites"
)

// rewriteAsk is POST /asks/{id}/rewrites, a Rewrite with no instructions. A body that still
// carries instructions is refused by name before the ask is read (askPlainRewriteInput).
func (s *server) rewriteAsk(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok || !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input askPlainRewriteInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	if input.Instructions != nil {
		writeError(w, r, apicode.InvalidJSON,
			"a Rewrite's instructions go to POST /asks/{id}/instructed-rewrites, and POST /asks/{id}/rewrites takes none")
		return
	}
	s.serveAskRewrite(w, r, person, "", rewriteRequestedRoute)
}

// rewriteAskWithInstructions is POST /asks/{id}/instructed-rewrites: its body's instructions,
// more than their bound once trimmed, are refused before the ask is read.
func (s *server) rewriteAskWithInstructions(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok || !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	var input askRewriteInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	instructions, err := rewriteInstructions(input.Instructions)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.serveAskRewrite(w, r, person, instructions, instructedRewriteRequestedRoute)
}

// serveAskRewrite starts person's Rewrite of the path's ask with instructions, "" for none, or
// answers the run that holds it. Every request for an ask that exists is recorded under route,
// whatever came of it, once its transaction has ended.
func (s *server) serveAskRewrite(w http.ResponseWriter, r *http.Request, person model.Actor, instructions, route string) {
	var base reviewer.Model
	if s.deps.RewriteDefine != nil {
		base = s.deps.RewriteDefine.config.Model
	}
	chosen, err := s.requestModel(r, base)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, project, found, err := s.startAskRewrite(r.Context(), person, r.PathValue("id"), instructions, chosen)
	if found {
		s.recordRewriteRequest(person, project, route)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusAccepted, answer)
}

// rewriteInstructions is the instructions a Rewrite's body gave as its run keeps them: trimmed of
// the white space at both ends, with line feeds alone (pmdoc.LineFeeds), "" for none. More than
// rewriteInstructionsMax code points once trimmed is 400 REWRITE_INSTRUCTIONS_TOO_LONG.
func rewriteInstructions(given string) (string, error) {
	instructions := strings.TrimSpace(given)
	if count := utf8.RuneCountInString(instructions); count > rewriteInstructionsMax {
		return "", errorf(apicode.RewriteInstructionsTooLong, "%s",
			routeDescriptionNumbers.Sprintf("a Rewrite's instructions hold at most %d characters, and these hold %d", rewriteInstructionsMax, count))
	}
	return pmdoc.LineFeeds(instructions), nil
}
