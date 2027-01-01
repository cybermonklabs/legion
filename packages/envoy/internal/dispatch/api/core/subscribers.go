package core

import (
	"cmp"

	"errors"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (s *Server) RequireSeenIssue(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return "", false
	}
	project, ok := s.SubscriberIssueProject(w, r, key)
	if !ok {
		return "", false
	}
	return project, s.requireSeenProject(w, r, caller, project, Errorf(apicode.IssueNotFound, "no issue %s", key))
}

type SeenIssueKey struct{}

type SeenIssueRow struct {
	Key, Project string `json:"-" dispatch:"private"`
}

func (s *Server) SubscriberIssueProject(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	project, _, err := IssueProject(r.Context(), s.Deps.Store.Pool, key)
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the issue's project: %w", err))
		return "", false
	}
	return project, true
}

func (s *Server) PathDocument(w http.ResponseWriter, r *http.Request) (model.Artifact, bool) {
	artifact, err := LoadArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Artifact{}, false
	}
	if refusal := ArtifactDeletedError(artifact); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return model.Artifact{}, false
	}
	return artifact, true
}

func (s *Server) requireSeenProject(w http.ResponseWriter, r *http.Request, caller model.Actor, project string, missing error) bool {
	if project != "" {
		viewer, err := s.ViewerAt(r.Context(), caller)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
		if viewer.Reads(project) {
			return true
		}
	}
	s.WriteHandlerError(w, r, missing)
	return false
}

func SubscriptionOwnerColumn(own Owner) (column string, value any, err error) {
	switch {
	case own.IssueKey != nil:
		return "issue_key", *own.IssueKey, nil
	case own.ArtifactID != nil:
		return "artifact_id", *own.ArtifactID, nil
	default:
		return "", nil, errors.New("subscription removal requires an issue or artifact owner")
	}
}

const listenerUnansweredMessage = "the Envoy listener did not answer"

func (s *Server) WriteEnvoyError(w http.ResponseWriter, r *http.Request, err error) {
	var refilling *envoy.RefillingError
	if errors.As(err, &refilling) {
		WriteEnvoyRefilling(w, r, refilling.RetryAfter)
		return
	}
	if errors.Is(err, envoy.ErrUnavailable) {
		if !accesslog.ClosedByClient(w, err) {
			s.Log().Warn("dispatch: the Envoy listener did not answer",
				append([]any{"operation", RouteName(r.Context()), "code", apicode.EnvoyUnavailable.Name()}, apirefusal.LogFields(err)...)...)
		}
		WriteError(w, r, apicode.EnvoyUnavailable, listenerUnansweredMessage)
		return
	}
	s.WriteHandlerError(w, r, err)
}

const EnvoyRefillingRetryAfter = "5"

func WriteEnvoyRefilling(w http.ResponseWriter, r *http.Request, retryAfter string) {
	w.Header().Set("Retry-After", cmp.Or(retryAfter, EnvoyRefillingRetryAfter))
	WriteError(w, r, apicode.EnvoyRefilling, "The agent list is refilling. Try again in a moment.")
}
