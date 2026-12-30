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

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const (
	rewriteRequestedRoute           = "/api/v1/asks/{id}/rewrites"
	instructedRewriteRequestedRoute = "/api/v1/asks/{id}/instructed-rewrites"
)

func (s *server) rewriteAsk(w http.ResponseWriter, r *http.Request) {
	person, ok := s.ActingPerson(w, r)
	if !ok || !core.RequireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	if err := s.plainRewriteBody(r); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.serveAskRewrite(w, r, person, "", rewriteRequestedRoute)
}

func (s *server) rewriteAskWithInstructions(w http.ResponseWriter, r *http.Request) {
	person, ok := s.ActingPerson(w, r)
	if !ok || !core.RequireUUIDPath(w, r, "ask", apicode.AskIDInput) {
		return
	}
	given, err := instructedRewriteBody(r)
	if err == nil {
		given, err = rewriteInstructions(given)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.serveAskRewrite(w, r, person, given, instructedRewriteRequestedRoute)
}

func (s *server) plainRewriteBody(r *http.Request) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, core.MaxJSONRequestBytes))
	if err != nil {
		s.Log().Warn("dispatch: the body of a plain rewrite could not be read",
			append([]any{"operation", core.RouteName(r.Context()), "code", apicode.InvalidJSON.Name()}, apirefusal.LogFields(err)...)...)
		return core.Errorf(apicode.InvalidJSON, "POST /asks/{id}/rewrites takes no body, and this one could not be read")
	}
	if body = bytes.TrimSpace(body); len(body) == 0 {
		return nil
	}
	return core.Errorf(apicode.InvalidJSON, "POST /asks/{id}/rewrites takes no body, and this one holds %s", jsonHeld(body))
}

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

func instructedRewriteBody(r *http.Request) (string, error) {
	input, body := core.V2Body[askRewriteInput](r), core.V2BodyBytes(r)
	if undeclared := core.UndeclaredMembers(&input, body); len(undeclared) > 0 {
		return "", core.Errorf(apicode.InvalidJSON, "POST /asks/{id}/instructed-rewrites takes instructions alone, and this body also holds %s",
			quotedNames(undeclared))
	}
	if input.Instructions == "" {
		var named struct {
			Instructions core.JsonMember `json:"instructions"`
		}
		if json.Unmarshal(body, &named) == nil && named.Instructions.Null {
			return "", core.Errorf(apicode.InvalidJSON,
				"instructions are null: a Rewrite's instructions are a string, and a Rewrite with none sends no body or {}")
		}
	}
	return input.Instructions, nil
}

func quotedNames(names []string) string {
	quoted := make([]string, len(names))
	for index, name := range names {
		quoted[index] = strconv.Quote(name)
	}
	return strings.Join(quoted, ", ")
}

func (s *server) serveAskRewrite(w http.ResponseWriter, r *http.Request, person model.Actor, instructions, route string) {
	if !s.ReadsProjectOf(w, r, s.projectOfAsk, core.Errorf(apicode.NotFound, "no ask has the id %s", r.PathValue("id"))) {
		return
	}
	var base reviewer.Model
	if s.Deps.RewriteDefine != nil {
		base = s.Deps.RewriteDefine.Config.Model
	}
	chosen, err := s.RequestModel(r, base)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	start, project, found, err := s.startAskRewrite(r.Context(), person, r.PathValue("id"), instructions, chosen)
	if found {
		s.recordRewriteRequest(person, project, route)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := askRewriteAnswer{AskID: start.askID, Started: start.started, Rewrite: core.AskRewriteReadOf(start.rewrite)}
	core.ShapeBuilt(core.WantsDisplayTrees(r), func(reader *core.DisplayTreeReader) {
		answer.Rewrite.Register(reader, start.rewrite.Original)
	})
	core.WriteJSON(w, http.StatusAccepted, answer)
}

func rewriteInstructions(given string) (string, error) {
	instructions := strings.TrimSpace(given)
	if count := utf8.RuneCountInString(instructions); count > rewriteInstructionsMax {
		return "", core.Errorf(apicode.RewriteInstructionsTooLong, "%s",
			core.RouteDescriptionNumbers.Sprintf("a Rewrite's instructions hold at most %d characters, and these hold %d", rewriteInstructionsMax, count))
	}
	return lineending.ToLF(instructions), nil
}
