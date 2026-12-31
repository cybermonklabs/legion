package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type owedIssue struct {
	key     string
	ciMarks []int64
}

type checksVersion struct {
	artifact string
	version  int
}

func namesCICheck(check displaymodel.CheckBlock) bool {
	return docs.CarriesCICheck(docs.CheckAttributesOfBlock(check))
}

var checksVersionsQuery = `
	select i.key, coalesce(a.id::text, ''), ` + inboxsql.VerificationInputVersion + `
	from unnest($1::text[]) owed(key) join issues i on i.key = owed.key join projects p on p.key = i.project_key
	left join lateral (select artifacts.id` +
	core.RoleDocumentFrom("artifacts", docs.ArtifactDeletionJoin, "i.key", model.ArtifactRoleVerification) + core.RoleHolderFirst + `) a on true
	left join lateral (` + inboxsql.VerificationApprovalSQL + `) approved on true
	where not exists (select 1 from workflow_task_slots s where s.issue_key = i.key)`

func (c *checkStatesSettler) checksVersions(ctx context.Context, issues []string) (map[string]checksVersion, error) {
	rows, err := c.pool.Query(ctx, checksVersionsQuery, issues)
	if err != nil {
		return nil, fmt.Errorf("read the versions the checks of %d issues stand in: %w", len(issues), err)
	}
	versions := make(map[string]checksVersion, len(issues))
	var issue string
	var at checksVersion
	if _, err := pgx.ForEachRow(rows, []any{&issue, &at.artifact, &at.version}, func() error {
		versions[issue] = at
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the versions the checks of %d issues stand in: %w", len(issues), err)
	}
	return versions, nil
}

func (c *checkStatesSettler) checksOffCI(ctx context.Context, issue string, read checksVersion, checks []displaymodel.CheckBlock) (*checksVersion, error) {
	if slices.ContainsFunc(checks, namesCICheck) {
		return nil, nil
	}
	versions, err := c.checksVersions(ctx, []string{issue})
	if err != nil {
		return nil, err
	}
	if again, held := versions[issue]; !held || again != read {
		return nil, nil
	}
	return &read, nil
}

func (c *checkStatesSettler) dropCIMarks(ctx context.Context, owed []owedIssue) ([]owedIssue, error) {
	var candidates []string
	for _, issue := range owed {
		if _, held := c.offCI[issue.key]; held && issue.ciMarks != nil {
			candidates = append(candidates, issue.key)
		}
	}
	if len(candidates) == 0 {
		return owed, nil
	}
	versions, err := c.checksVersions(ctx, candidates)
	if err != nil {
		return owed, err
	}
	var marks []int64
	left := make([]owedIssue, 0, len(owed))
	for _, issue := range owed {
		at, read := versions[issue.key]
		if !read || at != c.offCI[issue.key] {
			left = append(left, issue)
			continue
		}
		marks = append(marks, issue.ciMarks...)
	}
	if len(marks) == 0 {
		return owed, nil
	}
	if _, err := c.pool.Exec(ctx, `delete from check_states_owed where id = any($1)`, marks); err != nil {
		return owed, fmt.Errorf("delete %d marks of CI facts that no check rests on: %w", len(marks), err)
	}
	slog.Info("dispatch: check states rest on no CI, marks dropped", "issues", len(owed)-len(left), "marks", len(marks))
	return left, nil
}
