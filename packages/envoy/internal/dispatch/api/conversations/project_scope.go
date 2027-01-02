package conversations

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *Server) ProjectOfComment(ctx context.Context, q core.Queryer, path core.PathValues) (string, bool, error) {
	return CommentProject(ctx, q, path.PathValue("id"))
}

// CommentOfPrefix is the id of the one comment that viewer sees and whose id starts with prefix, and "" where there is none.
func (s *Server) CommentOfPrefix(ctx context.Context, viewer model.Viewer, prefix string) (string, error) {
	caller, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return "", core.ErrNoAdmittedCaller
	}
	person, session := refs.DirectPostReader(caller)
	return core.WholeID(ctx, s.Database(), "comment", refs.Scope{}, prefix, caller, refs.Viewer{
		Human: person, Session: session, Origins: s.Deps.Origins, Projects: viewer, Documents: true,
	})
}

func CommentProject(ctx context.Context, q core.Queryer, id string) (string, bool, error) {
	id, ok := access.CanonicalID(id)
	if !ok {
		return "", false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts ar on ar.id = c.artifact_id`+askrows.OwnerProjectJoin+`
		where c.id = $1
	`, id))
}
