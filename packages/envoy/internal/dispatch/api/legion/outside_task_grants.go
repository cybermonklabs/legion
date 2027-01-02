package legion

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type outsideTaskGrants struct {
	Grants []report.OutsideTaskGrant `json:"grants" nullable:"false"`
}

func (s *Server) listOutsideTaskGrants(w http.ResponseWriter, r *http.Request) {
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	grants, err := s.outsideTaskGrantsOf(r.Context(), writer, r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, outsideTaskGrants{Grants: grants})
}

func (s *Server) outsideTaskGrantsOf(ctx context.Context, writer core.IssueWriter, project string) ([]report.OutsideTaskGrant, error) {
	if !writer.ProvesProjectDaemon(project) {
		return nil, legionkit.ErrReportDaemon
	}
	if _, found, err := core.ProjectVisibility(ctx, s.Deps.Store.Pool, project); err != nil {
		return nil, err
	} else if !found {
		return nil, core.ErrProjectNotFound()
	}
	credential := core.ListedCredential(ctx, writer.CallerProject)
	rows, err := s.Deps.Store.Pool.Query(ctx, `
		select a.issue_key, i.last_seq, a.task_key, a.id::text, a.team_run::text, a.task->>'team_issue',
		       p.key, p.visibility = 'private'
		from workflow_task_attempts a
		join workflow_task_slots t on t.issue_key = a.issue_key and t.attempt = a.id and t.task_key = a.task_key
		join issues i on i.key = a.issue_key
		join projects p on p.key = i.project_key
		where a.team_project = $1 and a.task->>'team_issue' <> a.issue_key
		order by a.issue_key, a.task_key`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grants := []report.OutsideTaskGrant{}
	for rows.Next() {
		var grant report.OutsideTaskGrant
		var sourceProject string
		var private bool
		if err := rows.Scan(&grant.Issue, &grant.Revision, &grant.Task, &grant.Attempt, &grant.TeamRun, &grant.TeamIssue,
			&sourceProject, &private); err != nil {
			return nil, err
		}
		if access.CredentialCovers(credential, sourceProject, private) {
			grants = append(grants, grant)
		}
	}
	return grants, rows.Err()
}
