package core

import (
	"context"
	"log/slog"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type IssueKeyProjection struct {
	Fields   []**string          `json:"-" dispatch:"private"`
	Lists    []*[]string         `json:"-" dispatch:"private"`
	Children *[]model.IssueChild `json:"-" dispatch:"private"`
}

func (p *IssueKeyProjection) Issue(issue *model.Issue) {
	p.Fields = append(p.Fields, &issue.Parent, &issue.PriorityFrom, &issue.Components.InheritedFrom)
	p.Lists = append(p.Lists, &issue.BlockedBy, &issue.Needs, &issue.UnmetBlockers)
}

func (p IssueKeyProjection) Keys() []string {
	var keys []string
	for _, field := range p.Fields {
		if *field != nil {
			keys = append(keys, **field)
		}
	}
	for _, list := range p.Lists {
		keys = append(keys, (*list)...)
	}
	if p.Children != nil {
		for _, child := range *p.Children {
			keys = append(keys, child.Key)
			keys = append(keys, child.Needs...)
			for _, blocker := range child.Blockers {
				keys = append(keys, blocker.Key)
			}
		}
	}
	return keys
}

func collectIssueSummary(ctx context.Context, issue *displaymodel.IssueSummary) {
	named := IssueKeyProjection{Fields: []**string{&issue.Parent, &issue.PriorityFrom, &issue.Components.InheritedFrom}, Lists: []*[]string{&issue.BlockedBy, &issue.Needs}}
	CollectIssueKeys(ctx, append(named.Keys(), issue.Key)...)
}

func (p IssueKeyProjection) Apply(ctx context.Context, q store.Queryer, committed bool) error {
	if !ViewerHidesRows(ctx) {
		return nil
	}
	keys := p.Keys()
	if len(keys) == 0 {
		return nil
	}
	hidden, err := HiddenIssueKeys(ctx, q, keys)
	if err == nil && len(hidden) == 0 {
		return nil
	}
	if err != nil {
		if !committed {
			return err
		}
		slog.WarnContext(ctx, "dispatch: omit unverified issue relationships from a write reply", "route", RouteName(ctx), "error", err)
	}
	p.Withhold(func(key string) bool { return err != nil || hidden[key] })
	return nil
}

func (p IssueKeyProjection) Withhold(withheld func(key string) bool) {
	for _, field := range p.Fields {
		if *field != nil && withheld(**field) {
			*field = nil
		}
	}
	for _, list := range p.Lists {
		if slices.ContainsFunc(*list, withheld) {
			*list = slices.DeleteFunc(slices.Clone(*list), withheld)
		}
	}
	if p.Children != nil {
		children := slices.Clone(*p.Children)
		children = slices.DeleteFunc(children, func(child model.IssueChild) bool { return withheld(child.Key) })
		for i := range children {
			child := &children[i]
			child.Needs = slices.DeleteFunc(slices.Clone(child.Needs), withheld)
			child.Blockers = slices.DeleteFunc(slices.Clone(child.Blockers), func(blocker model.IssueBlocker) bool { return withheld(blocker.Key) })
		}
		*p.Children = children
	}
}

func ProjectWrittenIssue(ctx context.Context, q store.Queryer, issue *model.Issue) {
	var projection IssueKeyProjection
	projection.Issue(issue)
	projection.Apply(ctx, q, true)
}
