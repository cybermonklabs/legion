package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type outsideTaskGrants struct {
	Grants []report.OutsideTaskGrant `json:"grants" nullable:"false"`
}

func (s *Server) listOutsideTaskGrants(w http.ResponseWriter, r *http.Request) {
	if grants, ok := s.ReadOutsideTaskGrants(w, r); ok {
		routing.WriteJSON(w, http.StatusOK, outsideTaskGrants{Grants: grants})
	}
}

// ReadOutsideTaskGrants reads the grants of the request's project for its proven daemon, and writes the refusal where it answers false.
func (s *Server) ReadOutsideTaskGrants(w http.ResponseWriter, r *http.Request) ([]report.OutsideTaskGrant, bool) {
	ctx := r.Context()
	project := r.PathValue("key")
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return nil, false
	}
	if !writer.ProvesProjectDaemon(project) {
		s.WriteHandlerError(w, r, legionkit.ErrReportDaemon)
		return nil, false
	}
	_, found, err := core.ProjectVisibility(ctx, s.Deps.Store.Pool, project)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if !found {
		core.WriteError(w, r, apicode.ProjectNotFound, "project not found")
		return nil, false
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
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	defer rows.Close()
	grants := []report.OutsideTaskGrant{}
	for rows.Next() {
		var grant report.OutsideTaskGrant
		var sourceProject string
		var private bool
		if err := rows.Scan(&grant.Issue, &grant.Revision, &grant.Task, &grant.Attempt, &grant.TeamRun, &grant.TeamIssue,
			&sourceProject, &private); err != nil {
			s.WriteHandlerError(w, r, err)
			return nil, false
		}
		if access.CredentialCovers(credential, sourceProject, private) {
			grants = append(grants, grant)
		}
	}
	if err := rows.Err(); err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	return grants, true
}
