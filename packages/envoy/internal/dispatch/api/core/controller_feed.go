package core

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func issueSubtree(ctx context.Context, q Queryer, key string) ([]string, error) {
	rows, err := q.Query(ctx, `with recursive subtree(key) as (
		select key from issues where key = $1
		union
		select child.key from subtree parent join issues child on child.parent_key = parent.key
	) select key from subtree order by key`, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func issueServes(ctx context.Context, q Queryer, keys []string) (map[string]map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `with recursive subjects as (select unnest($1::text[]) as key), `+IssueAdvancesTerms+`
		select issue_key, ids || inherited from advances`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	serves := make(map[string]map[string]bool, len(keys))
	for rows.Next() {
		var key string
		var ids []string
		if err := rows.Scan(&key, &ids); err != nil {
			return nil, err
		}
		if len(ids) > 0 {
			set := make(map[string]bool, len(ids))
			for _, id := range ids {
				set[id] = true
			}
			serves[key] = set
		}
	}
	return serves, rows.Err()
}

func controllerFeedIssueProjects(ctx context.Context, q Queryer, keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select distinct project_key from issues where key = any($1)`, keys)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ControllerFeed collects feed changes and the events they write in one transaction.
type ControllerFeed struct {
	changes map[string][]model.ControllerFeedChange
	created *model.Issue
	written []model.Event
}

// Add records a change for the controller of project.
func (f *ControllerFeed) Add(project string, change model.ControllerFeedChange) {
	if f.changes == nil {
		f.changes = make(map[string][]model.ControllerFeedChange)
	}
	f.changes[project] = append(f.changes[project], change)
}

func (s *Server) queueControllerFeed(batch *store.WriteBatch, write model.ControllerFeedWrite, sourceProject string, feed *ControllerFeed) error {
	for _, project := range slices.Sorted(maps.Keys(feed.changes)) {
		changes := feed.changes[project]
		var text strings.Builder
		for i, change := range changes {
			if i != 0 {
				text.WriteByte('\n')
			}
			writeControllerFeedLine(&text, change, feed.created)
		}
		payload := model.ControllerFeedEventPayload{Project: project, Write: write, Changes: changes, Text: text.String()}
		if sourceProject != project || write.Actor.Project == nil || *write.Actor.Project != project {
			payload.Write.Actor = model.Actor{Kind: write.Actor.Kind, ID: write.Actor.ID, Proven: write.Actor.Proven}
		}
		if err := s.Deps.Events.QueueAppend(batch, model.ControllerFeed.New(ProjectOwner(project).Event(model.ControllerFeedActor), model.ControllerFeedActor, payload), func(e model.Event) {
			feed.written = append(feed.written, e)
		}); err != nil {
			return err
		}
	}
	return nil
}

// PublishControllerFeed publishes committed feed events outside the request's write receipt.
func (s *Server) PublishControllerFeed(feed *ControllerFeed) {
	for _, event := range feed.written {
		s.Deps.Events.Publish(event)
	}
}

func (s *Server) queueControllerFeedAfter(ledger *docs.Ledger, source *model.Event, sourceProject string, feed *ControllerFeed) error {
	if len(feed.changes) == 0 {
		return nil
	}
	return ledger.AfterWrites(func(batch *store.WriteBatch) error {
		return s.queueControllerFeed(batch, model.ControllerFeedWrite{EventType: source.Type, EventID: source.ID, Actor: source.Actor}, sourceProject, feed)
	})
}

func writeControllerFeedLine(text *strings.Builder, change model.ControllerFeedChange, created *model.Issue) {
	switch change.Kind {
	case "created":
		fmt.Fprintf(text, "%s %q was created in %s (own priority: %s, resolved priority: %s).",
			change.Issue, change.Title, *change.After, controllerFeedLevelText(controllerFeedLevel(created.Priority)), controllerFeedLevelText(controllerFeedLevel(created.ResolvedPriority)))
	case "closed":
		fmt.Fprintf(text, "%s %q was closed.", change.Issue, change.Title)
	case "level":
		field := "Own priority"
		if change.Field == "resolved_priority" {
			field = "Resolved priority"
		}
		fmt.Fprintf(text, "%s of %s %q changed from %s to %s.", field, change.Issue, change.Title, controllerFeedLevelText(change.Before), controllerFeedLevelText(change.After))
	case "membership":
		if *change.After == "served" {
			fmt.Fprintf(text, "%s %q now serves priority %q.", change.Issue, change.Title, change.Priority)
		} else {
			fmt.Fprintf(text, "%s %q no longer serves priority %q.", change.Issue, change.Title, change.Priority)
		}
	case "priority":
		if change.Field == "deleted" {
			fmt.Fprintf(text, "Priority %q (%q) was deleted.", change.Priority, change.Title)
		} else if change.Field == "rank" {
			fmt.Fprintf(text, "Priority %q (%q) rank changed from %q to %q.", change.Priority, change.Title, *change.Before, *change.After)
		} else {
			fmt.Fprintf(text, "Priority %q %s changed from %q to %q.", change.Priority, change.Field, *change.Before, *change.After)
		}
	}
}

func controllerFeedLevel(level *int) *string {
	if level == nil {
		return nil
	}
	return new(strconv.Itoa(*level))
}

func controllerFeedLevelText(level *string) string {
	if level == nil {
		return "none"
	}
	return "P" + *level
}

func (f *ControllerFeed) addLevel(project, key, title, field string, before, after *int) {
	f.Add(project, model.ControllerFeedChange{Kind: "level", Issue: key, Title: title, Field: field, Before: controllerFeedLevel(before), After: controllerFeedLevel(after)})
}

func (f *ControllerFeed) addMembership(project, key, title, priority string, joined bool) {
	before, after := "not served", "served"
	if !joined {
		before, after = after, before
	}
	f.Add(project, model.ControllerFeedChange{Kind: "membership", Issue: key, Title: title, Priority: priority, Before: &before, After: &after})
}

func (f *ControllerFeed) addMembershipChanges(ctx context.Context, q Queryer, keys []string, before map[string]map[string]bool) error {
	after, err := issueServes(ctx, q, keys)
	if err != nil {
		return err
	}
	rows, err := q.Query(ctx, `select key, project_key, title from issues where key = any($1) order by key`, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key, project, title string
		if err := rows.Scan(&key, &project, &title); err != nil {
			return err
		}
		old, newSet := before[key], after[key]
		var changed []string
		for id := range old {
			if !newSet[id] {
				changed = append(changed, id)
			}
		}
		for id := range newSet {
			if !old[id] {
				changed = append(changed, id)
			}
		}
		slices.Sort(changed)
		for _, id := range changed {
			f.addMembership(project, key, title, id, newSet[id])
		}
	}
	return rows.Err()
}

// LockPriorityFeedProjects locks the project owners of the feed changes before they are written.
func LockPriorityFeedProjects(ctx context.Context, tx pgx.Tx, projects []string) error {
	owners := make([]store.Owner, 0, len(projects))
	for _, project := range projects {
		owners = append(owners, store.ProjectOwner(project))
	}
	return store.LockOwners(ctx, tx, owners...)
}

// AppendPriorityWithFeed appends the priority event and its feed events in the same transaction.
func (s *Server) AppendPriorityWithFeed(ctx context.Context, tx pgx.Tx, raw model.Event, feed *ControllerFeed) (model.Event, error) {
	event, err := s.AppendEvent(ctx, tx, raw)
	if err != nil || !s.Deps.ControllerFeedWrites || len(feed.changes) == 0 {
		return event, err
	}
	err = store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		return s.queueControllerFeed(batch, model.ControllerFeedWrite{EventType: event.Type, EventID: event.ID, Actor: event.Actor}, "", feed)
	})
	return event, err
}
