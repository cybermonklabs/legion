package api

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var pastWaitingOnStatement = `
with listed as (
	select a.id, coalesce(` + inboxsql.AskOwnerProject + `, '') as project
	from public.asks a
	left join public.issues i on i.key = a.issue_key
	left join public.artifacts ar on ar.id = a.artifact_id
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
cross join lateral (` + projectNamedPeopleQuery("scope.named_in", "$2", "null::text[]") + `) person`

func queuePastWaitingOn(ctx context.Context, b *pgx.Batch, ids []string) func(ask *model.Ask, at string) {
	viewer, limited := restrictedPersonViewer(ctx)
	if _, past := asof.CutFrom(ctx); !past || !limited || len(ids) == 0 {
		return func(*model.Ask, string) {}
	}
	projects := make(map[string]string, len(ids))
	named := map[string]map[string]bool{}
	b.Queue(pastWaitingOnStatement, ids, viewer.Person, json.RawMessage(access.VisibilityArgument(viewer))).Query(func(rows pgx.Rows) error {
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
	return func(ask *model.Ask, at string) {
		if ask.WaitingOnPerson != "" && !named[projects[ask.ID]][ask.WaitingOnPerson] {
			leaveOut(ctx, at+"/waiting_on_person")
		}
	}
}

func (s *server) leaveOutPastWaitingOn(ctx context.Context, asks []model.Ask, at func(int) string) error {
	if _, limited := restrictedPersonViewer(ctx); !limited {
		return nil
	}
	var ids []string
	for _, ask := range asks {
		if ask.WaitingOnPerson != "" {
			ids = append(ids, ask.ID)
		}
	}
	var b pgx.Batch
	apply := queuePastWaitingOn(ctx, &b, ids)
	if b.Len() == 0 {
		return nil
	}
	current := asof.WithoutCut(ctx)
	if err := s.deps.Store.Pool.SendBatchInOneTrip(current, &b).Close(); err != nil {
		return err
	}
	for index := range asks {
		apply(&asks[index], at(index))
	}
	return nil
}
