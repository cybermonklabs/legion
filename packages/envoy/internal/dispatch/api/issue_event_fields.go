package api

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// unsetIssue is the issue an issue.created's changed list is measured from: no field holds a
// value, and its components inherit from nobody (componentsScan.resolve's unassigned attachment).
var unsetIssue = model.Issue{Components: model.IssueComponents{Mode: "inherit"}}

// issueChangedFields is an issue event's changed list: the name of every field whose value differs
// between before and after, in one fixed order. resolved_priority and priority_from move with the
// priority the issue resolves to and the issue it comes from (refs.IssuePriorityTerms), which a
// write of its own priority or a reparent can move, together or either alone. repo moves with the
// issue's own repository or the one it resolves to (a reparent can move the second alone), and
// components with the effective attachment, so an inherited change counts too. closed_at moves
// only with a close or a reopen (whether the issue is closed, not the time), which a status alone
// cannot say: a reader learns from it that the issue's open asks entered or left the Inbox and the
// projects' open-ask counts.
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

// issueAncestors is an issue event's ancestors: issue's parent chain, parent first up to the
// root, [] for a root, which it answers without a query. The walk is refs.IssueAncestors, the
// server's one recursive ancestor query, bounded by parentDepthCap as every recursive issue walk
// is. issue is as loadIssue read it in q, so a nil Parent is a null parent_key.
func issueAncestors(ctx context.Context, q queryer, issue model.Issue) ([]string, error) {
	if issue.Parent == nil {
		return []string{}, nil
	}
	return refs.IssueAncestors(ctx, q, issue.Key)
}

// newIssueEventPayload records the owner's issue read, its reference changes and its ancestors.
// changed compares the owner's reads before and after the write (ownerIssueRead).
// The caller adds thread_logins when the status or assignee changes (events.IssueLoginsOf).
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

// readsAsTheOwner identifies system work and viewers that see every project.
// These readers reuse their existing reads without another statement.
func readsAsTheOwner(ctx context.Context) bool {
	viewer, ok := store.ViewerFrom(ctx)
	return !ok || viewer.SeesEveryProject()
}

// ownerIssueRead answers an issue write's two reads of its own issue, key, inside the request's
// transaction tx: read, as the request's viewer reads it, which the write's answer gives, and
// owned, as the owner reads it, which the write's event records whoever wrote it. The event log
// keeps the owner's read even where the writer does not see the issue's parent, a blocker or the
// issue its priority comes from, and each event feed masks its reader's copy. A caller that read
// key under the viewer already passes that read as known, and only the owner's is read.
//
// Where the request's reads are the owner's (readsAsTheOwner), owned is that same read: known,
// with no statement sent, or else loadIssue's two statements. Any other request reads the owner's
// read in one round trip with the switch to the owner and back (store.QueueAsOwner), and, without
// known, its viewer's read before it in that same round trip (queueIssueRead). So a write that
// reads its issue back after its writes sends one statement for both reads while it holds its
// transaction id, where loadIssue and store.AsOwner sent six (TestXidWindowRouteTable).
func (s *server) ownerIssueRead(ctx context.Context, tx pgx.Tx, key string, known *model.Issue) (read, owned model.Issue, err error) {
	if readsAsTheOwner(ctx) {
		if known != nil {
			return *known, *known, nil
		}
		read, err = s.loadIssue(ctx, tx, key)
		return read, read, err
	}
	reads := &store.WriteBatch{}
	if known != nil {
		read = *known
	} else {
		queueIssueRead(ctx, reads, key, &read)
	}
	store.QueueAsOwner(reads, func(b *store.WriteBatch) {
		queueIssueRead(ctx, b, key, &owned)
	})
	if err = reads.Send(ctx, tx); err != nil {
		return model.Issue{}, model.Issue{}, err
	}
	return read, owned, nil
}

// issueEdgeChanges names the issues whose reads an issue write moves through the issue's own
// child_of and blocked_by edges. A retitle (retitled) names its parent and the issues it is blocked
// by: the graph keeps those edges, but the excerpt they show (refs.Edges cuts it from an issue's
// title) moves. Every issue the write added to or removed from blocked_by is named too, since its
// referenced_by_count counts the edge. A create passes unsetIssue as before, which names every
// blocker the new issue holds. CountedChanges names each target once, so a blocker both reasons
// name appears once.
//
// before and after are the owner's reads (ownerIssueRead), which can name a parent and blockers
// the writer does not see. CountedChanges leaves out each issue that its reader does not see, so
// it counts the targets as the owner (store.AsOwner) in tx, where the request's reads are not the
// owner's (readsAsTheOwner) and there is a target to count.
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
	if len(targets) == 0 || readsAsTheOwner(ctx) {
		return refs.CountedChanges(ctx, tx, targets)
	}
	var changes model.ReferenceChanges
	err := store.AsOwner(ctx, tx, func(tx pgx.Tx) error {
		var err error
		changes, err = refs.CountedChanges(ctx, tx, targets)
		return err
	})
	return changes, err
}
