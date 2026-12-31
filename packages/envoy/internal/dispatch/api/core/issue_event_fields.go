package core

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

var UnsetIssue = model.Issue{Components: model.IssueComponents{Mode: "inherit"}}

func IssueChangedFields(before, after model.Issue) []string {
	changed := []string{}
	add := func(field string, moved bool) {
		if moved {
			changed = append(changed, field)
		}
	}
	add("title", before.Title != after.Title)
	add("status", before.Status != after.Status)
	add("closed_at", (before.ClosedAt == nil) != (after.ClosedAt == nil))
	add("rank", before.Rank != after.Rank)
	add("priority", !intPointersEqual(before.Priority, after.Priority))
	add("resolved_priority", !intPointersEqual(before.ResolvedPriority, after.ResolvedPriority))
	add("priority_from", !StringPointersEqual(before.PriorityFrom, after.PriorityFrom))
	add("assignee", !StringPointersEqual(before.Assignee, after.Assignee))
	add("parent", !StringPointersEqual(before.Parent, after.Parent))
	add("labels", !slices.Equal(before.Labels, after.Labels))
	add("route", !StringPointersEqual(before.Route, after.Route))
	add("repo", !StringPointersEqual(before.Repo, after.Repo) || !StringPointersEqual(before.ResolvedRepo, after.ResolvedRepo))
	add("due_date", !StringPointersEqual(before.DueDate, after.DueDate))
	add("components", !issueComponentsEqual(before.Components, after.Components))
	add("advances", !slices.Equal(before.Advances, after.Advances))
	add("blocked_by", !slices.Equal(before.BlockedBy, after.BlockedBy))
	add("external_links", !slices.Equal(before.ExternalLinks, after.ExternalLinks))
	return changed
}

func intPointersEqual(left, right *int) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func issueComponentsEqual(left, right model.IssueComponents) bool {
	return left.Mode == right.Mode &&
		slices.Equal(left.IDs, right.IDs) &&
		slices.Equal(left.Unknown, right.Unknown) &&
		StringPointersEqual(left.Reason, right.Reason) &&
		StringPointersEqual(left.InheritedFrom, right.InheritedFrom)
}

func IssueAncestors(ctx context.Context, q Queryer, issue model.Issue) ([]string, error) {
	if issue.Parent == nil {
		return []string{}, nil
	}
	return refs.IssueAncestors(ctx, q, issue.Key)
}

func NewIssueEventPayload(ctx context.Context, tx pgx.Tx, issue model.Issue, changes model.ReferenceChanges, changed []string) (model.IssueEventPayload, error) {
	ancestors, err := IssueAncestors(ctx, tx, issue)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	payload := model.NewIssueEventPayload(issue, changes)
	payload.Changed = changed
	payload.Ancestors = ancestors
	return payload, nil
}

func buildIssueWriteEventPayload(ctx context.Context, tx pgx.Tx, before, after model.Issue, changed []string) (model.IssueEventPayload, error) {
	edges, err := IssueEdgeChanges(ctx, tx, before, after, slices.Contains(changed, "title"))
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	payload, err := NewIssueEventPayload(ctx, tx, after, edges, changed)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	wasLabeled, isLabeled := carriesLegion(before.Labels), carriesLegion(after.Labels)
	switch {
	case wasLabeled && !isLabeled:
		payload.LegionLabelChange = "removed"
	case !wasLabeled && isLabeled:
		payload.LegionLabelChange = "added"
	}
	return payload, nil
}

func (s *Server) queueIssueChangeEvent(
	ledger *docs.Ledger, kind model.EventPayload[model.IssueEventPayload], actor model.Actor, payload model.IssueEventPayload, logins *events.Logins,
) (*model.Event, error) {
	return s.QueueLoggedEvent(ledger, kind.New(IssueOwner(payload.Key).Event(actor), actor, payload), logins, "", "")
}

func (s *Server) queueChildStatusEvent(ledger *docs.Ledger, actor model.Actor, previousStatus string, after model.Issue) (*model.Event, error) {
	return s.QueueEvent(ledger, model.ChildStatus.New(
		IssueOwner(*after.Parent).Event(actor), actor,
		model.ChildStatusEventPayload{ChildKey: after.Key, From: previousStatus, To: after.Status},
	))
}

func IssueEdgeChanges(ctx context.Context, tx pgx.Tx, before, after model.Issue, retitled bool) (model.ReferenceChanges, error) {
	targets := make([]refs.Target, 0, len(before.BlockedBy)+2*len(after.BlockedBy)+1)
	name := func(key string) {
		targets = append(targets, refs.Target{Kind: "issue", ID: key})
	}
	if retitled {
		if after.Parent != nil {
			name(*after.Parent)
		}
		for _, blocker := range after.BlockedBy {
			name(blocker)
		}
	}
	for _, blocker := range before.BlockedBy {
		if !slices.Contains(after.BlockedBy, blocker) {
			name(blocker)
		}
	}
	for _, blocker := range after.BlockedBy {
		if !slices.Contains(before.BlockedBy, blocker) {
			name(blocker)
		}
	}
	return refs.CountedChanges(ctx, tx, targets)
}
