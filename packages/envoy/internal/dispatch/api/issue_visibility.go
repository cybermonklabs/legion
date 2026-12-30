package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func issueSummaryKeys(issues []displaymodel.IssueSummary) core.IssueKeyProjection {
	projection := core.IssueKeyProjection{Fields: make([]**string, 0, 3*len(issues)), Lists: make([]*[]string, 0, 2*len(issues))}
	for i := range issues {
		issue := &issues[i]
		projection.Fields = append(projection.Fields, &issue.Parent, &issue.PriorityFrom, &issue.Components.InheritedFrom)
		projection.Lists = append(projection.Lists, &issue.BlockedBy, &issue.Needs)
	}
	return projection
}

const issueKeysSeenQuery = `
		select k.key from unnest($1::text[]) k(key)
		cross join lateral (select from issues i where i.key = k.key offset 0) seen`

type issueKeySight map[string]bool

func (sight issueKeySight) queue(batch *pgx.Batch, projection core.IssueKeyProjection) {
	var asked []string
	ask := func(key string) {
		if _, known := sight[key]; !known {
			sight[key] = false
			asked = append(asked, key)
		}
	}
	for _, field := range projection.Fields {
		if *field != nil {
			ask(**field)
		}
	}
	for _, list := range projection.Lists {
		for _, key := range *list {
			ask(key)
		}
	}
	if len(asked) == 0 {
		return
	}
	batch.Queue(issueKeysSeenQuery, asked).Query(func(rows pgx.Rows) error {
		seen, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, key := range seen {
			sight[key] = true
		}
		return err
	})
}

func (sight issueKeySight) hide(ctx context.Context, read *store.ReadSnapshot, issues []displaymodel.IssueSummary, last bool) error {
	projection, batch := issueSummaryKeys(issues), &pgx.Batch{}
	sight.queue(batch, projection)
	if batch.Len() > 0 || last {
		if err := sendIssueListRead(ctx, read, batch, last); err != nil {
			return err
		}
	}
	projection.Withhold(func(key string) bool { return !sight[key] })
	return nil
}

func projectIssueSummariesAtTheCut(ctx context.Context, q store.Queryer, issues []displaymodel.IssueSummary) error {
	return issueSummaryKeys(issues).Apply(ctx, q, false)
}
