package core

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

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

func (s *Server) OwnerIssueRead(ctx context.Context, q store.Queryer, issue model.Issue) (model.Issue, error) {
	if !ViewerHidesRows(ctx) {
		return issue, nil
	}
	var recorded model.Issue
	err := store.AsOwnerIn(ctx, q, store.OwnerRecordsIssueWrites, func(q store.Queryer) error {
		var err error
		recorded, err = s.LoadIssue(ctx, q, issue.Key)
		return err
	})
	recorded.LastSeq = issue.LastSeq
	return recorded, err
}

func (s *Server) queueIssueChangeEvent(
	ledger *docs.Ledger, kind model.EventPayload[model.IssueEventPayload], actor model.Actor, payload model.IssueEventPayload, logins *events.Logins,
) (*model.Event, error) {
	return s.QueueLoggedEvent(ledger, kind.New(IssueOwner(payload.Key).Event("", actor, nil), actor, payload), logins, "", "")
}

func (s *Server) queueChildStatusEvent(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, previousStatus string, after model.Issue) (*model.Event, error) {
	return s.queueDerivedIssueEvent(ctx, tx, ledger, model.ChildStatus.New(
		IssueOwner(*after.Parent).Event("", actor, nil), actor,
		model.ChildStatusEventPayload{ChildKey: after.Key, From: previousStatus, To: after.Status},
	))
}

func (s *Server) queueDerivedIssueEvent(ctx context.Context, q store.Queryer, ledger *docs.Ledger, event model.Event) (*model.Event, error) {
	visible := false
	if payload, ok := event.Payload.(model.IssueEventPayload); ok {
		visible = ProjectSeen(ctx)(payload.Project)
	} else {
		seen, err := SeenIssueKeys(ctx, q, []string{*event.IssueKey})
		if err != nil {
			return nil, err
		}
		visible = len(seen) != 0
	}
	appended, err := s.queueOwnerEvent(ledger, event)
	if err != nil || !visible {
		return nil, err
	}
	return appended, nil
}

func (s *Server) queueOwnerEvent(ledger *docs.Ledger, event model.Event) (*model.Event, error) {
	appended := new(model.Event)
	err := ledger.Queue(func(b *store.WriteBatch) error {
		var err error
		store.QueueAsOwner(b, store.OwnerDerivesIssueEvents, func(b *store.WriteBatch) {
			err = s.Deps.Events.QueueAppend(b, event, func(written model.Event) { *appended = written })
		})
		return err
	})
	return appended, err
}

func ReadEligibilityNotices(ctx context.Context, q store.Queryer, blockers []string) ([]model.Event, error) {
	var notices []model.Event
	err := store.AsOwnerIn(ctx, q, store.OwnerDerivesIssueEvents, func(q store.Queryer) error {
		var err error
		notices, err = events.IssueEligibilityNotices(ctx, q, blockers, issueEligibilityActor)
		return err
	})
	return notices, err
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
	var changes model.ReferenceChanges
	err := store.AsOwnerIn(ctx, tx, store.OwnerRecordsIssueWrites, func(q store.Queryer) error {
		var err error
		changes, err = refs.CountedChanges(ctx, q, targets)
		return err
	})
	return changes, err
}

func AdmittedIssueWriteProject(ctx context.Context) string {
	lazy, carried := ctx.Value(RequestViewerKey{}).(*LazyViewer)
	if !carried || lazy.hold.Load() == nil {
		return ""
	}
	if listed := lazy.listed.Load(); listed != nil {
		return *listed
	}
	return ""
}

func admittedIssueStatus(ctx context.Context, q Queryer, key string) (string, bool, error) {
	return IssueStatus(WithAdmittedReads(ctx), key, PooledOwnerRead(q))
}

func (s *Server) QueueEligibilityNotices(ctx context.Context, q store.Queryer, ledger *docs.Ledger, notices []model.Event) ([]*model.Event, error) {
	keys := make([]string, len(notices))
	for i, notice := range notices {
		keys[i] = *notice.IssueKey
	}
	seen, err := SeenIssues(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	var visible []*model.Event
	for i, notice := range notices {
		event, err := s.queueOwnerEvent(ledger, notice)
		if err != nil {
			return nil, err
		}
		if seen[keys[i]] {
			visible = append(visible, event)
		}
	}
	return visible, nil
}
