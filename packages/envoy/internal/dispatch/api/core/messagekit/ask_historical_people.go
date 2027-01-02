package messagekit

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/speckit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var pastWaitingOnStatement = `
with listed as (
	select a.id, coalesce(a.project_key, '') as project
	from ` + askrows.Now(askrows.Judged(askrows.ID, askrows.ProjectKey)) + ` a
	where a.id = any($1::uuid[])
), readable as (
	select '' as project, '' as named_in
	union
	select project, case when ` + access.ProjectClause("project", "$3") + ` then project else '' end
	from listed
)
select l.id::text, l.project, null::text from listed l
union all
select null, scope.project, person.email from readable scope
cross join lateral (` + speckit.ProjectNamedPeopleQuery("scope.named_in", "$2", "null::text[]") + `) person`

func QueueNamesSeen(ctx context.Context, b *pgx.Batch, askIDs []string) func(askID, person string) bool {
	viewer, limited := speckit.RestrictedPersonViewer(ctx)
	if _, past := asof.CutFrom(ctx); !past || !limited {
		return nil
	}
	projects := make(map[string]string, len(askIDs))
	named := map[string]map[string]bool{}
	b.Queue(pastWaitingOnStatement, askIDs, viewer.Person, json.RawMessage(access.VisibilityArgument(viewer))).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var id, email *string
			var project string
			if err := rows.Scan(&id, &project, &email); err != nil {
				return fmt.Errorf("read the current projects of past asks: %w", err)
			}
			if id != nil {
				projects[*id] = project
				continue
			}
			if named[project] == nil {
				named[project] = map[string]bool{}
			}
			named[project][*email] = true
		}
		return rows.Err()
	})
	return func(askID, person string) bool { return named[projects[askID]][person] }
}
