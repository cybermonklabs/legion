package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type checksVersion struct {
	artifact string
	version  int
	approved int
	edit     string
}

func namesCICheck(check displaymodel.CheckBlock) bool {
	return docs.CarriesCICheck(docs.CheckAttributesOfBlock(check))
}

const verificationInput = inboxsql.VerificationInputVersion + `, coalesce(approved.version, 0),
	case when approved.version is null then coalesce((
		select u.version::text || ':' || u.xmin::text from doc_updates u
		where u.artifact_id = a.id order by u.version desc limit 1), '') else '' end`

var checksVersionsQuery = `
	select i.key, coalesce(a.id::text, ''), ` + verificationInput + `
	from unnest($1::text[]) owed(key) join issues i on i.key = owed.key join projects p on p.key = i.project_key
	left join lateral (select artifacts.id` +
	documentkit.RoleDocumentFrom("artifacts", docs.ArtifactDeletionJoin, "i.key", model.ArtifactRoleVerification) + documentkit.RoleHolderFirst + `) a on true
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
	if _, err := pgx.ForEachRow(rows, []any{&issue, &at.artifact, &at.version, &at.approved, &at.edit}, func() error {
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
	if read.artifact == "" || read.approved != 0 {
		return &read, nil
	}
	if read.version == 0 {
		return nil, nil
	}
	stored, err := checkkit.ApprovedCheckBlocks(ctx, c.pool, c.docs.Codec(), read.artifact, read.version, "", nil)
	if err != nil {
		if failed := doctext.Unanswered(ctx, err); failed != nil {
			return nil, failed
		}
		slog.Warn("dispatch: read whether an issue's checks rest on CI; its next CI fact settles it", "issue", issue, "error", err)
		return nil, nil
	}
	if slices.ContainsFunc(stored, func(check displaymodel.CheckBlock) bool {
		return check.When == docs.CheckWhenBeforeMerge && namesCICheck(check)
	}) {
		return nil, nil
	}
	return &read, nil
}

func (c *checkStatesSettler) dropCIMarks(ctx context.Context) error {
	if len(c.offCI) == 0 {
		return nil
	}
	rows, err := c.pool.Query(ctx, `
		select issue_key, array_agg(id) from check_states_owed
		where due_at <= now() group by issue_key having bool_and(ci)`)
	if err != nil {
		return fmt.Errorf("read the issues that CI facts alone owe: %w", err)
	}
	owed := map[string][]int64{}
	var issue string
	var marks []int64
	if _, err := pgx.ForEachRow(rows, []any{&issue, &marks}, func() error {
		if _, held := c.offCI[issue]; held {
			owed[issue] = marks
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the issues that CI facts alone owe: %w", err)
	}
	if len(owed) == 0 {
		return nil
	}
	versions, err := c.checksVersions(ctx, slices.Collect(maps.Keys(owed)))
	if err != nil {
		return err
	}
	var drop []int64
	issues := 0
	for issue, at := range versions {
		if at == c.offCI[issue] {
			drop = append(drop, owed[issue]...)
			issues++
		}
	}
	if len(drop) == 0 {
		return nil
	}
	dropped, err := c.pool.Exec(ctx, deleteCheckStateMarks, drop)
	if err != nil {
		return fmt.Errorf("delete %d marks of CI facts that no check rests on: %w", len(drop), err)
	}
	slog.Info("dispatch: check states rest on no CI, marks dropped", "issues", issues, "marks", dropped.RowsAffected())
	return nil
}
