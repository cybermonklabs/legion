package api

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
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

// rewriteAsk is POST /asks/{id}/rewrites, a Rewrite with no instructions. It takes no body, and one
// that holds anything is refused before the ask is read (plainRewriteBody).
func (s *server) rewriteAsk(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok || !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	if !s.controlAskExists(w, r) {
		return
	}
	if err := plainRewriteBody(r); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.serveAskRewrite(w, r, person, "", rewriteRequestedRoute)
}

// rewriteAskWithInstructions is POST /asks/{id}/instructed-rewrites: a body it cannot read, and
// instructions more than their bound once trimmed, are refused before the ask is read
// (instructedRewriteBody, rewriteInstructions).
func (s *server) rewriteAskWithInstructions(w http.ResponseWriter, r *http.Request) {
	person, ok := s.actingPerson(w, r)
	if !ok || !requireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	if !s.controlAskExists(w, r) {
		return
	}
	given, err := instructedRewriteBody(r)
	if err == nil {
		given, err = rewriteInstructions(given)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.serveAskRewrite(w, r, person, given, instructedRewriteRequestedRoute)
}

// controlAskExists is a CONTROL mutation, never merged: the ask's existence read before the body,
// blind to the caller's visibility, the order that would tell a private ask from a missing one.
func (s *server) controlAskExists(w http.ResponseWriter, r *http.Request) bool {
	var exists bool
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `select exists(select 1 from asks where id = $1::uuid)`, r.PathValue("id")).Scan(&exists); err != nil || !exists {
		writeError(w, r, apicode.NotFound, "no ask has this id")
		return false
	}
	return true
}

// plainRewriteBody refuses the body of POST /asks/{id}/rewrites, which takes none, unless it is
// empty or white space alone: the page of every release sends its Rewrite with no body. A body that
// holds anything else, an empty object among them, is 400 INVALID_JSON naming what it holds, and,
// where that is instructions, the route they go to: a route that ignored the body would start a
// Rewrite that read nothing of it and answer 202. It reads at most maxJSONRequestBytes of it.
func plainRewriteBody(r *http.Request) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxJSONRequestBytes))
	if err != nil {
		return errorf(apicode.InvalidJSON, "POST /asks/{id}/rewrites takes no body, and this one cannot be read: %v", err)
	}
	if body = bytes.TrimSpace(body); len(body) == 0 {
		return nil
	}
	return errorf(apicode.InvalidJSON, "POST /asks/{id}/rewrites takes no body, and this one holds %s", jsonHeld(body))
}

// jsonHeld names what a JSON body holds, for a refusal of it: an object's members, quoted and
// sorted, followed by the route a Rewrite's instructions go to where they are among them (matched
// as encoding/json matches a member, ignoring case); an empty object; another JSON value by its
// kind; or bytes that are no JSON.
func jsonHeld(body []byte) string {
	var value any
	if json.Unmarshal(body, &value) != nil {
		return "bytes that are not JSON"
	}
	switch value := value.(type) {
	case map[string]any:
		if len(value) == 0 {
			return "an empty JSON object"
		}
		names := slices.Sorted(maps.Keys(value))
		held := "the member " + quotedNames(names)
		if len(names) > 1 {
			held = "the members " + quotedNames(names)
		}
		if slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, "instructions") }) {
			held += ": a Rewrite's instructions go to POST /asks/{id}/instructed-rewrites"
		}
		return held
	case []any:
		return "a JSON array"
	case string:
		return "a JSON string"
	case float64:
		return "a JSON number"
	case bool:
		return "a JSON boolean"
	}
	return "JSON null"
}

// instructedRewriteBody is the instructions the body of POST /asks/{id}/instructed-rewrites gives,
// "" where the request carries no body or the body gives none ({}). Unlike decodeJSON, which ignores
// a member its type does not declare (cmd/dispatch/README.md, "Two builds at once"), it refuses one,
// 400 INVALID_JSON naming it, and instructions of null: a misspelled "instruction", or instructions
// a client left unset, would otherwise start a Rewrite that read none and answer 202, the drop with
// no error the route was made to end.
func instructedRewriteBody(r *http.Request) (string, error) {
	if r.ContentLength == 0 {
		return "", nil
	}
	var input askRewriteInput
	body, err := readJSONBody(r, &input, maxJSONRequestBytes, errJSONTooLarge)
	if err != nil {
		return "", err
	}
	if undeclared := undeclaredMembers(&input, body); len(undeclared) > 0 {
		return "", errorf(apicode.InvalidJSON, "POST /asks/{id}/instructed-rewrites takes instructions alone, and this body also holds %s",
			quotedNames(undeclared))
	}
	if input.Instructions == "" {
		// A string member decodes null as nothing at all, so whether the body named instructions
		// null is read from the body itself, and only where the decode left none.
		var named struct {
			Instructions jsonMember `json:"instructions"`
		}
		if json.Unmarshal(body, &named) == nil && named.Instructions.null {
			return "", errorf(apicode.InvalidJSON,
				"instructions are null: a Rewrite's instructions are a string, and a Rewrite with none sends no body or {}")
		}
	}
	return input.Instructions, nil
}

// quotedNames is names, each quoted as Go quotes a string, joined by commas.
func quotedNames(names []string) string {
	quoted := make([]string, len(names))
	for index, name := range names {
		quoted[index] = strconv.Quote(name)
	}
	return strings.Join(quoted, ", ")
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
