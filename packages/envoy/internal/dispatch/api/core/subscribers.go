package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) RequireSeenIssue(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	project, err := s.SeenIssueProject(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return project, err == nil
}

// SeenIssueProject reads the project of an issue that the request's caller may read. Each other issue is not found.
func (s *Server) SeenIssueProject(ctx context.Context, key string) (string, error) {
	caller, _, ok := AdmittedCallerIn(ctx)
	if !ok {
		return "", ErrNoAdmittedCaller
	}
	project, err := s.issueProjectOf(ctx, key)
	if err != nil {
		return "", err
	}
	if project != "" {
		viewer, err := s.ViewerAt(ctx, caller)
		if err != nil {
			return "", err
		}
		if viewer.Reads(project) {
			return project, nil
		}
	}
	return "", Errorf(apicode.IssueNotFound, "no issue %s", key)
}

type SeenIssueKey struct{}

type SeenIssueRow struct {
	Key, Project string `json:"-" dispatch:"private"`
}

func (s *Server) SubscriberIssueProject(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	project, err := s.issueProjectOf(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return project, err == nil
}

func (s *Server) issueProjectOf(ctx context.Context, key string) (string, error) {
	project, _, err := IssueProject(ctx, s.StoreOf(ctx).Pool, key)
	if err != nil {
		return "", fmt.Errorf("read the issue's project: %w", err)
	}
	return project, nil
}

func (s *Server) PathDocument(w http.ResponseWriter, r *http.Request) (model.Artifact, bool) {
	artifact, err := s.StandingDocument(r.Context(), r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return artifact, err == nil
}

// StandingDocument reads the document id, and refuses one that is deleted.
func (s *Server) StandingDocument(ctx context.Context, id string) (model.Artifact, error) {
	artifact, err := LoadArtifactRowByID(ctx, s.StoreOf(ctx).Pool, id)
	if err != nil {
		return model.Artifact{}, err
	}
	if refusal := ArtifactDeletedError(artifact); refusal != nil {
		return model.Artifact{}, refusal
	}
	return artifact, nil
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
