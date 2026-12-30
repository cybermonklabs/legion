package conversations

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
)

func (s *Server) ProjectOfComment(ctx context.Context, q core.Queryer, path core.PathValues) (string, bool, error) {
	return CommentProject(ctx, q, path.PathValue("id"))
}

func CommentProject(ctx context.Context, q core.Queryer, id string) (string, bool, error) {
	id, ok := core.PostgresUUID(id)
	if !ok {
		return "", false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts ar on ar.id = c.artifact_id`+inboxsql.OwnerProjectJoin+`
		where c.id = $1
	`, id))
}
