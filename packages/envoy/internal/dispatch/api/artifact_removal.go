package api

import (
	"context"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

func (s *server) markedDeleteAllowsCaller(r *http.Request, flag deleteflag.Flag, actor model.Actor, human bool) (*http.Request, bool) {
	if flag.Mode() != "project" {
		return r, flag.Mode() == "on"
	}
	r, seen, resolved, err := s.RequestViewerOf(r)
	if err != nil || !resolved {
		return r, false
	}
	canonicalizeUUIDPath(*core.V2DocumentIDs(), r, r.SetPathValue)
	viewer := refs.Viewer{Human: human, Session: core.RequestSession(r), Origins: s.Deps.Origins, Projects: seen}
	id, allowed, err := s.markedDeleteAdmits(r.Context(), s.Deps.Store.Pool, flag, r.PathValue("id"), actor, viewer)
	if err != nil || !allowed {
		return r, false
	}
	r.SetPathValue("id", id)
	return r, true
}

func (s *server) markedDeleteAdmits(ctx context.Context, q core.Queryer, flag deleteflag.Flag, id string, actor model.Actor, viewer refs.Viewer) (string, bool, error) {
	if flag.Mode() != "project" {
		return id, flag.Mode() == "on", nil
	}
	if access.SeesEveryRow(viewer.Projects) {
		viewer.Projects = *model.ServerViewer
	}
	if mentions.IsIDPrefix(id) {
		whole, err := s.WholeID(ctx, q, "artifact", refs.Scope{}, id, actor.Recorded(), viewer)
		if err != nil || whole == "" {
			return id, false, err
		}
		id = whole
	}
	project, _, err := artifactProject(ctx, q, id)
	if err != nil {
		return id, false, err
	}
	return id, flag.Allows(project) && viewer.Projects.Reads(project), nil
}

func (s *server) deleteArtifactV2(w http.ResponseWriter, r *http.Request) {
	(&documents.Server{Server: s.Server}).DeleteArtifactRequest(w, r, false)
}
