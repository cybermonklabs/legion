package api

import (
	"context"
	"log/slog"
	"slices"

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
	p.lists = append(p.lists, &issue.BlockedBy, &issue.Needs)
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
	withheld := func(key string) bool { return err != nil || hidden[key] }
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
	return nil
}

func visibleIssueKeyColumn(key, viewerParam string) string {
	return "case when not " + issueKeyHiddenSQL(key, viewerParam) + " then " + key + " end"
}

func projectIssueSummaries(ctx context.Context, q store.Queryer, issues []displaymodel.IssueSummary) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var projection issueKeyProjection
	for i := range issues {
		issue := &issues[i]
		projection.fields = append(projection.fields, &issue.Parent, &issue.PriorityFrom, &issue.Components.InheritedFrom)
		projection.lists = append(projection.lists, &issue.BlockedBy, &issue.Needs)
	}
	return projection.apply(ctx, q, false)
}

// unreadPriorities are the members of an issue that name priorities, as a limited member reads them: a priority belongs
// to no project.
var unreadPriorities = map[string]string{"advances": `[]`, "advances_revision": `0`}

func hidesPriorities(ctx context.Context) bool {
	viewer, held := viewerFrom(ctx)
	return held && !viewer.Open
}

func projectWrittenIssue(ctx context.Context, q store.Queryer, issue *model.Issue) {
	if hidesPriorities(ctx) {
		issue.Advances, issue.AdvancesRevision = []model.IssueAdvance{}, 0
	}
	var projection issueKeyProjection
	projection.issue(issue)
	projection.apply(ctx, q, true)
}

func projectIssueKeyFields(ctx context.Context, q store.Queryer, fields ...**string) {
	issueKeyProjection{fields: fields}.apply(ctx, q, true)
}
