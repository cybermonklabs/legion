package legion

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/statetoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) getLegionSetting(w http.ResponseWriter, r *http.Request) {
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	settings, err := legion.GetSettings(r.Context(), s.Deps.Store.Pool, project)
	if err != nil {
		if errors.Is(err, legion.ErrNoSettings) {
			routing.WriteJSON(w, http.StatusOK, nil)
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, settings)
}

type putLegionSettingInput struct {
	StateURL string       `json:"state_url" required:"true"`
	Actor    *model.Actor `json:"actor"`
}

func (s *Server) putLegionSetting(w http.ResponseWriter, r *http.Request) {
	var input putLegionSettingInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	stateURL, refusal := legionStateURL(input.StateURL)
	if refusal != "" {
		core.WriteError(w, r, apicode.LegionSettingInput, refusal)
		return
	}
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	settings, err := legion.PutSettings(r.Context(), s.Deps.Store.Pool, project, stateURL, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := legion.NotifyRead(r.Context(), s.Deps.Store.Pool, project); err != nil {
		slog.Warn("dispatch: announce a Legion setting write", "project", project, "error", err)
	}
	routing.WriteJSON(w, http.StatusOK, settings)
}

func (s *Server) DeleteLegionSetting(w http.ResponseWriter, r *http.Request) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	sessionBound := !human && core.CredentialProvesSession(caller)
	legacyBody := legacyDaemonDeleteBody(r, caller, human)
	var input core.ActorInput
	if !human && !sessionBound && !s.DecodeOptionalJSON(w, r, &input) {
		return
	}
	actor, err := s.RecordedActor(r, caller, human, input.Actor)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	if legacyBody {
		slog.Warn("dispatch: ignored legacy daemon DELETE body", "caller", actor.ID, "caller_kind", actor.Kind, "project", r.PathValue("key"), "content_length", r.ContentLength)
	}
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	deleted, err := legion.DeleteSettings(r.Context(), s.Deps.Store.Pool, project)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !deleted {
		core.WriteError(w, r, apicode.NotFound, "this project has no Legion daemon configured")
		return
	}
	if err := legion.NotifyRead(r.Context(), s.Deps.Store.Pool, project); err != nil {
		slog.Warn("dispatch: announce a Legion setting removal", "project", project, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func legacyDaemonDeleteBody(r *http.Request, caller model.Actor, human bool) bool {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return false
	}
	if human {
		if r.ContentLength > 0 {
			return true
		}
		var first [1]byte
		n, err := io.ReadFull(r.Body, first[:])
		return n > 0 || (err != nil && !errors.Is(err, io.EOF))
	}
	if !core.CredentialProvesSession(caller) {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, core.MaxJSONRequestBytes+1))
	if err != nil || len(body) > int(core.MaxJSONRequestBytes) {
		return true
	}
	if len(body) == 0 {
		return false
	}
	var supplied core.ActorInput
	return json.Unmarshal(body, &supplied) != nil || supplied.Actor == nil || !supplied.Actor.SameAs(caller)
}

func (s *Server) legionProject(w http.ResponseWriter, r *http.Request) (string, bool) {
	project := strings.TrimSpace(r.PathValue("key"))
	if !core.ProjectKeyPattern.MatchString(project) {
		core.WriteError(w, r, apicode.InvalidProject, core.ProjectKeyProblem("project", project))
		return "", false
	}
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, project); err != nil {
		s.WriteHandlerError(w, r, err)
		return "", false
	}
	return project, true
}

func legionStateURL(raw string) (string, string) {
	stateURL, refusal := statetoken.StateURL(raw)
	if refusal != "" {
		return "", "state_url " + refusal
	}
	return stateURL, ""
}
