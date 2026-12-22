package api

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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func eligibleControllerProjects(ctx context.Context, q queryer, projects []string) (map[string]bool, error) {
	if len(projects) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select project_key from project_controllers where project_key = any($1) and publication_revision is not null`, projects)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	eligible := make(map[string]bool, len(projects))
	for rows.Next() {
		var project string
		if err := rows.Scan(&project); err != nil {
			return nil, err
		}
		eligible[project] = true
	}
	return eligible, rows.Err()
}

func issueSubtree(ctx context.Context, q queryer, key string) ([]string, error) {
	rows, err := q.Query(ctx, `with recursive subtree(key, depth) as (
		select key, 0 from issues where key = $1
		union all
		select child.key, parent.depth + 1 from subtree parent join issues child on child.parent_key = parent.key
		where parent.depth < $2
	) select distinct key from subtree order by key`, key, refs.IssueDepthCap)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// The deferred priority_members triggers cannot show this transaction's uncommitted graph edits.
func issueServes(ctx context.Context, q queryer, keys []string) (map[string]map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `with recursive subjects as (select unnest($1::text[]) as key), `+issueAdvancesTerms+`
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

func (s *server) priorityMemberProjects(ctx context.Context, q queryer, priorityID string, filled bool) ([]string, error) {
	// The projection retains gone priorities, so both readings need the live-state check.
	statement := `with recursive ` + priorityStoredMemberTerms
	if !filled {
		statement = `with recursive ` + priorityMemberTerms
	}
	rows, err := q.Query(ctx, statement+`
		select distinct i.project_key from members m
		join issues i on i.key = m.key
		join priority_nodes p on p.kind = 'priority' and p.id = m.priority and p.state = 'live'`, []string{priorityID})
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func controllerFeedIssueProjects(ctx context.Context, q queryer, keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `select distinct project_key from issues where key = any($1)`, keys)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type controllerFeed struct {
	eligible map[string]bool
	changes  map[string][]model.ControllerFeedChange
	created  *model.Issue
	written  []model.Event
}

func (f *controllerFeed) add(project string, change model.ControllerFeedChange) {
	if !f.eligible[project] {
		return
	}
	if f.changes == nil {
		f.changes = make(map[string][]model.ControllerFeedChange, len(f.eligible))
	}
	f.changes[project] = append(f.changes[project], change)
}

func (s *server) queueControllerFeed(batch *store.WriteBatch, write model.ControllerFeedWrite, sourceProject string, feed *controllerFeed) error {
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
		// Origin and credential fields can name private paths or sessions outside the destination.
		if sourceProject != project || write.Actor.Project == nil || *write.Actor.Project != project {
			payload.Write.Actor = model.Actor{Kind: write.Actor.Kind, ID: write.Actor.ID, Proven: write.Actor.Proven}
		}
		if err := s.deps.Events.QueueAppend(batch, projectOwner(project).event(model.ControllerFeedEventType, model.ControllerFeedActor, payload), func(e model.Event) {
			feed.written = append(feed.written, e)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) queueControllerFeedAfter(ledger *docs.Ledger, source *model.Event, sourceProject string, feed *controllerFeed) error {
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

func (f *controllerFeed) addLevel(project, key, title, field string, before, after *int) {
	if !f.eligible[project] {
		return
	}
	f.add(project, model.ControllerFeedChange{Kind: "level", Issue: key, Title: title, Field: field, Before: controllerFeedLevel(before), After: controllerFeedLevel(after)})
}

func (f *controllerFeed) addMembership(project, key, title, priority string, joined bool) {
	before, after := "not served", "served"
	if !joined {
		before, after = after, before
	}
	f.add(project, model.ControllerFeedChange{Kind: "membership", Issue: key, Title: title, Priority: priority, Before: &before, After: &after})
}

func (f *controllerFeed) addMembershipChanges(ctx context.Context, q queryer, keys []string, before map[string]map[string]bool) error {
	after, err := issueServes(ctx, q, keys)
	if err != nil {
		return err
	}
	rows, err := q.Query(ctx, `select key, project_key, title from issues where key = any($1) and project_key = any($2) order by key`, keys, slices.Collect(maps.Keys(f.eligible)))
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

func (s *server) lockPriorityFeedProjects(ctx context.Context, tx pgx.Tx, projects []string) (controllerFeed, error) {
	owners := make([]store.Owner, 0, len(projects))
	for _, project := range projects {
		owners = append(owners, store.ProjectOwner(project))
	}
	if err := store.LockOwners(ctx, tx, owners...); err != nil {
		return controllerFeed{}, err
	}
	eligible, err := eligibleControllerProjects(ctx, tx, projects)
	return controllerFeed{eligible: eligible}, err
}

func (s *server) appendPriorityWithFeed(ctx context.Context, tx pgx.Tx, raw model.Event, feed *controllerFeed) (model.Event, error) {
	event, err := s.appendEvent(ctx, tx, raw)
	if err != nil || len(feed.changes) == 0 {
		return event, err
	}
	err = store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		return s.queueControllerFeed(batch, model.ControllerFeedWrite{EventType: event.Type, EventID: event.ID, Actor: event.Actor}, "", feed)
	})
	return event, err
}
