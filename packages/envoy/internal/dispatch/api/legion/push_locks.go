package legion

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type pushLocksQuery struct {
	Repository string   `query:"repository" required:"true"`
	Ref        []string `query:"ref"`
}

type pushLocksV2 struct {
	Locks []pushLockV2 `json:"locks" nullable:"false"`
}

type pushLockV2 struct {
	Repository    string `json:"repository"`
	Ref           string `json:"ref"`
	Issue         string `json:"issue"`
	Task          string `json:"task"`
	Attempt       string `json:"attempt"`
	Check         string `json:"check"`
	SourceAttempt string `json:"source_attempt"`
	CallerHolds   bool   `json:"caller_holds"`
}

var pushLockIssuesStatement = `
	select distinct f.issue_key
	from workflow_task_ci_failures f
	join issues i on i.key = f.issue_key
	where lower(f.repo) = lower($1) and i.closed_at is null
	  and exists (select from workflow_task_slots s where s.issue_key = f.issue_key and s.attempt = f.fix and s.closed_at is null)
	  and ` + access.ProjectClause("i.project_key", "$2") + `
	order by f.issue_key`

func (s *Server) getPushLocks(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[pushLocksQuery](r)
	owner, name, err := reponame.ParseGitHubRepo(strings.TrimSpace(query.Repository))
	if err != nil {
		core.WriteError(w, r, apicode.InvalidQuery, fmt.Sprintf("repository must be owner/name (got %q)", query.Repository))
		return
	}
	repository := owner + "/" + name
	for _, ref := range query.Ref {
		if !strings.HasPrefix(ref, "refs/") {
			core.WriteError(w, r, apicode.InvalidQuery, fmt.Sprintf("ref must start refs/ (got %q)", ref))
			return
		}
	}
	session := core.WorkflowPeopleSession(caller)
	locks := []pushLockV2{}
	err = s.StoreOf(r.Context()).Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(r.Context(), tx)
		if err != nil {
			return err
		}
		read, err := tx.Query(ctx, pushLockIssuesStatement, repository, access.VisibilityArgument(viewer))
		if err != nil {
			return err
		}
		issues, err := pgx.CollectRows(read, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, issue := range issues {
			workflow, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
			if err != nil {
				return err
			}
			held, err := workflow.PushLocks(ctx, tx, repository)
			if err != nil {
				return err
			}
			for _, lock := range held {
				if len(query.Ref) > 0 && !slices.Contains(query.Ref, lock.Ref) {
					continue
				}
				locks = append(locks, pushLockV2{Repository: lock.Repository, Ref: lock.Ref, Issue: lock.Issue, Task: lock.Task,
					Attempt: lock.Attempt, Check: lock.Check, SourceAttempt: lock.Source,
					CallerHolds: session != "" && session == lock.Session})
			}
		}
		return nil
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	slices.SortStableFunc(locks, func(a, b pushLockV2) int {
		return cmp.Or(strings.Compare(a.Issue, b.Issue), strings.Compare(a.Ref, b.Ref), strings.Compare(a.Attempt, b.Attempt))
	})
	routing.WriteJSON(w, http.StatusOK, pushLocksV2{Locks: locks})
}
