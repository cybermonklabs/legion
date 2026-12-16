package api

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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

// issueAncestors is an issue event's ancestors and their states: issue's parent chain, parent
// first up to the root, [] for a root, which it answers without a query. The walk is
// refs.IssueAncestorRows, the server's one recursive ancestor query, bounded by parentDepthCap as
// every recursive issue walk is. issue is as loadIssue read it in q, so a nil Parent is a null
// parent_key.
func issueAncestors(ctx context.Context, q queryer, issue model.Issue) ([]string, []model.AncestorState, error) {
	if issue.Parent == nil {
		return []string{}, []model.AncestorState{}, nil
	}
	rows, err := refs.IssueAncestorRows(ctx, q, issue.Key)
	if err != nil {
		return nil, nil, err
	}
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, row.Key)
	}
	return keys, ancestorStates(rows), nil
}

// ancestorStates is the state of each issue of rows, an issue's ancestors parent first: whether
// its status holds the work below it (legion.Held), and whether it carries the legion label as
// Dispatch reads it — on itself, or on the issue above it when that one is of its own project and
// carries it so (legionManagedStatusSQL's walk, which climbs only within a project). The chain is
// read from the root down, so each ancestor's label reads the one above it.
func ancestorStates(rows []refs.IssueAncestorRow) []model.AncestorState {
	states := make([]model.AncestorState, len(rows))
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		labelled := slices.ContainsFunc(row.Labels, func(label string) bool { return strings.EqualFold(label, legion.Label) })
		if !labelled && i+1 < len(rows) && rows[i+1].Project == row.Project {
			labelled = states[i+1].Labelled
		}
		states[i] = model.AncestorState{Key: row.Key, Project: row.Project, Held: legion.Held(row.Status), Labelled: labelled}
	}
	return states
}

// newIssueEventPayload is the payload of an issue.created, issue.updated or issue.closed: the
// issue after the write, what it moved in the reference graph, the fields it changed, and the
// issue's ancestors and their states read in tx. The caller adds thread_logins when the status or
// the assignee moved (api/issue_patch.go, events.IssueLoginsOf).
func newIssueEventPayload(ctx context.Context, tx pgx.Tx, issue model.Issue, changes model.ReferenceChanges, changed []string) (model.IssueEventPayload, error) {
	ancestors, states, err := issueAncestors(ctx, tx, issue)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	payload := model.NewIssueEventPayload(issue, changes)
	payload.Changed = changed
	payload.Ancestors = ancestors
	payload.AncestorStates = states
	return payload, nil
}

// issueEdgeChanges names the issues whose reads an issue write moves through the issue's own
// child_of and blocked_by edges. A retitle (retitled) names its parent and the issues it is blocked
// by: the graph keeps those edges, but the excerpt they show (refs.Edges cuts it from an issue's
// title) moves. Every issue the write added to or removed from blocked_by is named too, since its
// referenced_by_count counts the edge. A create passes unsetIssue as before, which names every
// blocker the new issue holds. CountedChanges names each target once, so a blocker both reasons
// name appears once.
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
	return refs.CountedChanges(ctx, tx, targets)
}
