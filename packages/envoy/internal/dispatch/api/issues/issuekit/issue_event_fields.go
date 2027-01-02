package issuekit

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	add("priority_from", !core.StringPointersEqual(before.PriorityFrom, after.PriorityFrom))
	add("assignee", !core.StringPointersEqual(before.Assignee, after.Assignee))
	add("parent", !core.StringPointersEqual(before.Parent, after.Parent))
	add("labels", !slices.Equal(before.Labels, after.Labels))
	add("route", !core.StringPointersEqual(before.Route, after.Route))
	add("repo", !core.StringPointersEqual(before.Repo, after.Repo) || !core.StringPointersEqual(before.ResolvedRepo, after.ResolvedRepo))
	add("due_date", !core.StringPointersEqual(before.DueDate, after.DueDate))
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
		core.StringPointersEqual(left.Reason, right.Reason) &&
		core.StringPointersEqual(left.InheritedFrom, right.InheritedFrom)
}

func IssueAncestors(ctx context.Context, q core.Queryer, issue model.Issue) (refs.Ancestors, error) {
	if issue.Parent == nil {
		return refs.Ancestors{}, nil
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
	payload.Ancestors = ancestors.Every()
	return payload, nil
}

func (s *Server) loadRecordedIssue(ctx context.Context, tx pgx.Tx, seen model.Issue) (recorded model.Issue, err error) {
	if !store.RunsAsRequest(tx) {
		return seen, nil
	}
	err = store.AsOwner(ctx, tx, store.OwnerRecordsIssueWrites, func(tx pgx.Tx) (err error) {
		recorded, err = s.LoadIssue(ctx, tx, seen.Key)
		return err
	})
	return recorded, err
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
	wasLabeled, isLabeled := core.CarriesLegion(before.Labels), core.CarriesLegion(after.Labels)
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
	return s.QueueLoggedEvent(ledger, kind.New(core.IssueOwner(payload.Key).Event(actor), actor, payload), logins, "", "")
}

func (s *Server) queueChildStatusEvent(ledger *docs.Ledger, actor model.Actor, previousStatus string, after model.Issue) (*model.Event, error) {
	return s.queueDerivedEvent(ledger, model.ChildStatus.New(
		core.IssueOwner(*after.Parent).Event(actor), actor,
		model.ChildStatusEventPayload{ChildKey: after.Key, From: previousStatus, To: after.Status},
	))
}

func (s *Server) queueDerivedEvent(ledger *docs.Ledger, derived model.Event) (event *model.Event, err error) {
	err = ledger.QueueAsOwner(store.OwnerDerivesIssueEvents, func() (err error) {
		event, err = s.QueueEvent(ledger, derived)
		return err
	})
	return event, err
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
