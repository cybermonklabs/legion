package api

import (
	"context"
	"errors"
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

func issueAncestors(ctx context.Context, q queryer, issue model.Issue) ([]string, error) {
	if issue.Parent == nil {
		return []string{}, nil
	}
	return refs.IssueAncestors(ctx, q, issue.Key)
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
	edges, err := issueEdgeChanges(ctx, tx, before, after, slices.Contains(changed, "title"))
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	payload, err := newIssueEventPayload(ctx, tx, after, edges, changed)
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

func (s *server) ownerIssueRead(ctx context.Context, q store.Queryer, issue model.Issue) (model.Issue, error) {
	if !viewerHidesRows(ctx) {
		return issue, nil
	}
	var recorded model.Issue
	err := store.AsOwnerIn(ctx, q, store.OwnerRecordsIssueWrites, func(q store.Queryer) error {
		var err error
		recorded, err = s.loadIssue(ctx, q, issue.Key)
		return err
	})
	recorded.LastSeq = issue.LastSeq
	return recorded, err
}

func (s *server) queueIssueChangeEvent(ledger *docs.Ledger, kind string, actor model.Actor, payload model.IssueEventPayload, logins *events.Logins) (*model.Event, error) {
	return s.queueLoggedEvent(ledger, issueOwner(payload.Key).event(kind, actor, payload), logins, "", "")
}

func (s *server) queueChildStatusEvent(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, previousStatus string, after model.Issue) (*model.Event, error) {
	return s.queueDerivedIssueEvent(ctx, tx, ledger, issueOwner(*after.Parent).event(contracts.DispatchChildStatus, actor, map[string]any{
		contracts.DispatchChildKeyField: after.Key, "from": previousStatus, "to": after.Status,
	}))
}

func (s *server) queueDerivedIssueEvent(ctx context.Context, q store.Queryer, ledger *docs.Ledger, event model.Event) (*model.Event, error) {
	visible := false
	if payload, ok := event.Payload.(model.IssueEventPayload); ok {
		visible = projectSeen(ctx)(payload.Project)
	} else {
		seen, err := seenIssueKeys(ctx, q, []string{*event.IssueKey})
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

func (s *server) queueOwnerEvent(ledger *docs.Ledger, event model.Event) (*model.Event, error) {
	appended := new(model.Event)
	err := ledger.Queue(func(b *store.WriteBatch) error {
		var err error
		store.QueueAsOwner(b, store.OwnerDerivesIssueEvents, func(b *store.WriteBatch) {
			err = s.deps.Events.QueueAppend(b, event, func(written model.Event) { *appended = written })
		})
		return err
	})
	return appended, err
}

func readEligibilityNotices(ctx context.Context, q store.Queryer, blockers []string) ([]model.Event, error) {
	var notices []model.Event
	err := store.AsOwnerIn(ctx, q, store.OwnerDerivesIssueEvents, func(q store.Queryer) error {
		var err error
		notices, err = events.IssueEligibilityNotices(ctx, q, blockers, issueEligibilityActor)
		return err
	})
	return notices, err
}

func issueEdgeChanges(ctx context.Context, tx pgx.Tx, before, after model.Issue, retitled bool) (model.ReferenceChanges, error) {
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

func admittedIssueWriteProject(ctx context.Context) string {
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if !carried || lazy.hold.Load() == nil {
		return ""
	}
	if listed := lazy.listed.Load(); listed != nil {
		return *listed
	}
	return ""
}

func admittedIssueStatus(ctx context.Context, q queryer, key string) (string, bool, error) {
	status, open, err := issueStatus(ctx, key, pooledOwnerRead(q))
	if !errors.Is(err, pgx.ErrNoRows) || hidesIssue(ctx, key) {
		return status, open, err
	}
	listed := admittedIssueWriteProject(ctx)
	if listed == "" {
		return status, open, err
	}
	err = store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select status, closed_at is null from issues where key = $1 and project_key = $2`, key, listed).
			Scan(&status, &open)
	})
	return status, open, err
}

func (s *server) queueEligibilityNotices(ctx context.Context, q store.Queryer, ledger *docs.Ledger, notices []model.Event) ([]*model.Event, error) {
	keys := make([]string, len(notices))
	for i, notice := range notices {
		keys[i] = *notice.IssueKey
	}
	seen, err := seenIssues(ctx, q, keys)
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
