package core

import (
	"context"
	"log/slog"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type IssueKeyProjection struct {
	Fields   []**string          `json:"-" dispatch:"private"`
	Lists    []*[]string         `json:"-" dispatch:"private"`
	Children *[]model.IssueChild `json:"-" dispatch:"private"`
}

func (p *IssueKeyProjection) Issue(issue *model.Issue) {
	p.Fields = append(p.Fields, &issue.Parent, &issue.PriorityFrom)
	p.Lists = append(p.Lists, &issue.BlockedBy, &issue.Needs, &issue.UnmetBlockers)
}

// NameNeedsOnce leaves blocked_by out of an issue that /api/v2 answers, where needs says the same.
func NameNeedsOnce(ctx context.Context, blockedBy *[]string) {
	if ContextAPIVersion(ctx) == ApiV2 {
		*blockedBy = nil
	}
}

// WithholdPriorities empties the strategic priorities of an issue for a limited member: a priority belongs to no project, so no project
// of theirs shows it. The revision goes too, since it would tell that there is a priority.
func WithholdPriorities(ctx context.Context, advances *[]model.IssueAdvance, revision *int64) {
	if _, limited := RestrictedPersonViewer(ctx); limited {
		*advances, *revision = []model.IssueAdvance{}, 0
	}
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

func (p IssueKeyProjection) Apply(ctx context.Context, q store.Queryer, committed bool) error {
	if !ViewerHidesRows(ctx) {
		return nil
	}
	keys := p.Keys()
	if len(keys) == 0 {
		return nil
	}
	hidden, err := HiddenIssueKeys(ctx, q, keys)
	if err != nil && !committed {
		return err
	}
	if err != nil {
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
	if p.Children == nil {
		return
	}
	*p.Children = slices.DeleteFunc(*p.Children, func(child model.IssueChild) bool { return withheld(child.Key) })
	for i := range *p.Children {
		child := &(*p.Children)[i]
		child.Needs = slices.DeleteFunc(child.Needs, withheld)
		child.Blockers = slices.DeleteFunc(child.Blockers, func(blocker model.IssueBlocker) bool { return withheld(blocker.Key) })
	}
}
