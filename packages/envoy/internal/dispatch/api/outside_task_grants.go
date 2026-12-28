package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type outsideTaskGrant struct {
	Issue     string `json:"issue"`
	Revision  int64  `json:"revision"`
	Task      string `json:"task"`
	Attempt   string `json:"attempt"`
	TeamRun   string `json:"team_run"`
	TeamIssue string `json:"team_issue"`
}

type outsideTaskGrants struct {
	Grants []outsideTaskGrant `json:"grants" nullable:"false"`
}

func (s *server) listOutsideTaskGrants(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	project := r.PathValue("key")
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	if !writer.provesProjectDaemon(project) {
		s.writeHandlerError(w, r, errReportDaemon)
		return
	}
	_, found, err := projectVisibility(ctx, s.deps.Store.Pool, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !found {
		writeError(w, r, apicode.ProjectNotFound, "project not found")
		return
	}
	credential := listedCredential(ctx, writer.callerProject)
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select a.issue_key, i.last_seq, a.task_key, a.id::text, a.team_run::text, a.task->>'team_issue',
		       p.key, p.visibility = 'private'
		from workflow_task_attempts a
		join workflow_task_slots t on t.issue_key = a.issue_key and t.attempt = a.id and t.task_key = a.task_key
		join issues i on i.key = a.issue_key
		join projects p on p.key = i.project_key
		where a.team_project = $1 and a.task->>'team_issue' <> a.issue_key
		order by a.issue_key, a.task_key`, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	answer := outsideTaskGrants{Grants: []outsideTaskGrant{}}
	for rows.Next() {
		var grant outsideTaskGrant
		var sourceProject string
		var private bool
		if err := rows.Scan(&grant.Issue, &grant.Revision, &grant.Task, &grant.Attempt, &grant.TeamRun, &grant.TeamIssue,
			&sourceProject, &private); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if credential.Sees(sourceProject, private) {
			answer.Grants = append(answer.Grants, grant)
		}
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
