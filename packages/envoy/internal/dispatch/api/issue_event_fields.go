package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var unsetIssue = model.Issue{Components: model.IssueComponents{Mode: "inherit"}}

func issueChangedFields(before, after model.Issue) []string {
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
	add("priority_from", !stringPointersEqual(before.PriorityFrom, after.PriorityFrom))
	add("assignee", !stringPointersEqual(before.Assignee, after.Assignee))
	add("parent", !stringPointersEqual(before.Parent, after.Parent))
	add("labels", !slices.Equal(before.Labels, after.Labels))
	add("route", !stringPointersEqual(before.Route, after.Route))
	add("repo", !stringPointersEqual(before.Repo, after.Repo) || !stringPointersEqual(before.ResolvedRepo, after.ResolvedRepo))
	add("due_date", !stringPointersEqual(before.DueDate, after.DueDate))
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
		stringPointersEqual(left.Reason, right.Reason) &&
		stringPointersEqual(left.InheritedFrom, right.InheritedFrom)
}

func issueAncestors(ctx context.Context, q store.Queryer, issue model.Issue) ([]string, error) {
	if issue.Parent == nil {
		return []string{}, nil
	}
	var ancestors []string
	err := store.AsOwnerIn(ctx, q, store.OwnerRecordsIssueWrites, func(owner store.Queryer) error {
		var err error
		ancestors, err = refs.IssueAncestors(ctx, owner, issue.Key)
		return err
	})
	return ancestors, err
}

func newIssueEventPayload(ctx context.Context, tx pgx.Tx, issue model.Issue, changes model.ReferenceChanges, changed []string) (model.IssueEventPayload, error) {
	ancestors, err := issueAncestors(ctx, tx, issue)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	payload := model.NewIssueEventPayload(issue, changes)
	payload.Changed = changed
	payload.Ancestors = ancestors
	return payload, nil
}

func buildIssueWriteEventPayload(ctx context.Context, tx pgx.Tx, before, after model.Issue, changed []string) (model.IssueEventPayload, error) {
	var edges model.ReferenceChanges
	err := store.AsOwnerIn(ctx, tx, store.OwnerRecordsIssueWrites, func(owner store.Queryer) error {
		var err error
		edges, err = issueEdgeChanges(ctx, owner, before, after, slices.Contains(changed, "title"))
		return err
	})
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	return newIssueEventPayload(ctx, tx, after, edges, changed)
}

func (s *server) queueIssueChangeEvent(ledger *docs.Ledger, kind string, actor model.Actor, payload model.IssueEventPayload, logins *events.Logins) (*model.Event, error) {
	return s.queueLoggedEvent(ledger, issueOwner(payload.Key).event(kind, actor, payload), logins, "", "")
}

func (s *server) queueChildStatusEvent(ledger *docs.Ledger, actor model.Actor, previousStatus string, after model.Issue) (*model.Event, error) {
	return s.queueEvent(ledger, issueOwner(*after.Parent).event(contracts.DispatchChildStatus, actor, map[string]any{
		contracts.DispatchChildKeyField: after.Key, "from": previousStatus, "to": after.Status,
	}))
}

func issueEdgeChanges(ctx context.Context, q store.Queryer, before, after model.Issue, retitled bool) (model.ReferenceChanges, error) {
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
	return refs.CountedChanges(ctx, q, targets)
}
