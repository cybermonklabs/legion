package api

import (
	"context"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type issueKeyProjection struct {
	fields   []**string
	lists    []*[]string
	children *[]model.IssueChild
}

func (p *issueKeyProjection) issue(issue *model.Issue) {
	p.fields = append(p.fields, &issue.Parent, &issue.PriorityFrom, &issue.Components.InheritedFrom)
	p.lists = append(p.lists, &issue.BlockedBy, &issue.Needs, &issue.UnmetBlockers)
}

func (p issueKeyProjection) apply(ctx context.Context, q store.Queryer, committed bool) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var keys []string
	for _, field := range p.fields {
		if *field != nil {
			keys = append(keys, **field)
		}
	}
	for _, list := range p.lists {
		keys = append(keys, (*list)...)
	}
	if p.children != nil {
		for _, child := range *p.children {
			keys = append(keys, child.Key)
			keys = append(keys, child.Needs...)
			for _, blocker := range child.Blockers {
				keys = append(keys, blocker.Key)
			}
		}
	}
	if len(keys) == 0 {
		return nil
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err == nil && len(hidden) == 0 {
		return nil
	}
	if err != nil {
		if !committed {
			return err
		}
		slog.WarnContext(ctx, "dispatch: omit unverified issue relationships from a write reply", "route", routeName(ctx), "error", err)
	}
	p.withhold(func(key string) bool { return err != nil || hidden[key] })
	return nil
}

func (p issueKeyProjection) withhold(withheld func(key string) bool) {
	for _, field := range p.fields {
		if *field != nil && withheld(**field) {
			*field = nil
		}
	}
	for _, list := range p.lists {
		if slices.ContainsFunc(*list, withheld) {
			*list = slices.DeleteFunc(slices.Clone(*list), withheld)
		}
	}
	if p.children != nil {
		children := slices.Clone(*p.children)
		children = slices.DeleteFunc(children, func(child model.IssueChild) bool { return withheld(child.Key) })
		for i := range children {
			child := &children[i]
			child.Needs = slices.DeleteFunc(slices.Clone(child.Needs), withheld)
			child.Blockers = slices.DeleteFunc(slices.Clone(child.Blockers), func(blocker model.IssueBlocker) bool { return withheld(blocker.Key) })
		}
		*p.children = children
	}
}

func issueSummaryKeys(issues []displaymodel.IssueSummary) issueKeyProjection {
	projection := issueKeyProjection{fields: make([]**string, 0, 3*len(issues)), lists: make([]*[]string, 0, 3*len(issues))}
	for i := range issues {
		issue := &issues[i]
		projection.fields = append(projection.fields, &issue.Parent, &issue.PriorityFrom, &issue.Components.InheritedFrom)
		projection.lists = append(projection.lists, &issue.BlockedBy, &issue.Needs, &issue.UnmetBlockers)
	}
	return projection
}

const issueKeysSeenQuery = `
		select k.key from unnest($1::text[]) k(key)
		cross join lateral (select from issues i where i.key = k.key offset 0) seen`

type issueKeySight map[string]bool

func (sight issueKeySight) queue(batch *pgx.Batch, projection issueKeyProjection) {
	var asked []string
	ask := func(key string) {
		if _, known := sight[key]; !known {
			sight[key] = false
			asked = append(asked, key)
		}
	}
	for _, field := range projection.fields {
		if *field != nil {
			ask(**field)
		}
	}
	for _, list := range projection.lists {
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
	projection.withhold(func(key string) bool { return !sight[key] })
	return nil
}

func projectIssueSummariesAtTheCut(ctx context.Context, q store.Queryer, issues []displaymodel.IssueSummary) error {
	return issueSummaryKeys(issues).apply(ctx, q, false)
}

func projectWrittenIssue(ctx context.Context, q store.Queryer, issue *model.Issue) {
	var projection issueKeyProjection
	projection.issue(issue)
	projection.apply(ctx, q, true)
}

func projectIssueKeyFields(ctx context.Context, q store.Queryer, fields ...**string) {
	issueKeyProjection{fields: fields}.apply(ctx, q, true)
}
