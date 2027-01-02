package issues

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// MilestoneIssue is the summary of a visible issue grouped in a milestone.
type MilestoneIssue struct {
	Key      string     `json:"key"`
	Title    string     `json:"title"`
	Status   string     `json:"status" closedset:"issue_status"`
	ClosedAt *time.Time `json:"closed_at" required:"true"`
	DueDate  *string    `json:"due_date" required:"true" format:"date"`
}

// MilestoneWaitsInput replaces both lists of a milestone's waits.
type MilestoneWaitsInput struct {
	Milestones []string `json:"milestones" required:"true" nullable:"false"`
	Issues     []string `json:"issues" required:"true" nullable:"false"`
}

// MilestoneWaitsRead names the visible waits and counts the issues left out.
type MilestoneWaitsRead struct {
	workflowstore.MilestoneWaits
	OmittedIssues int `json:"omitted_issues" required:"true"`
}

func milestoneIssueSummaries(ctx context.Context, q store.Queryer, keys map[string]bool) (map[string]MilestoneIssue, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	actor, _, admitted := core.AdmittedCallerIn(ctx)
	viewer, held := core.ViewerFrom(ctx)
	if !admitted || !held {
		return nil, core.ErrNoAdmittedCaller
	}
	rows, err := q.Query(ctx, `select i.key, i.title, i.status, i.closed_at, i.due_date::text
		from issues i where i.key = any($1) and `+refs.VisibleKind("issue", "i.key", "$2")+
		` and `+access.ProjectClause("i.project_key", "$3"), slices.Collect(maps.Keys(keys)), refs.VisibilityArg(actor), access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read visible milestone issues: %w", err)
	}
	byKey := make(map[string]MilestoneIssue, len(keys))
	var issue MilestoneIssue
	_, err = pgx.ForEachRow(rows, []any{&issue.Key, &issue.Title, &issue.Status, &issue.ClosedAt, &issue.DueDate}, func() error {
		byKey[issue.Key] = issue
		return nil
	})
	return byKey, err
}

func milestoneIssueKeys(records []workflowstore.Milestone, changes map[string]*MilestoneInput) map[string]bool {
	keys := map[string]bool{}
	add := func(items []string) {
		for _, key := range items {
			keys[key] = true
		}
	}
	for _, record := range records {
		add(record.Issues)
		add(record.WaitsFor.Issues)
	}
	for _, change := range changes {
		if change == nil {
			continue
		}
		if change.Issues != nil {
			add(*change.Issues)
		}
		if change.WaitsFor != nil {
			add(change.WaitsFor.Issues)
		}
	}
	return keys
}

func visibleMilestoneIssues(keys []string, summaries map[string]MilestoneIssue) []string {
	visible := make([]string, 0, len(keys))
	for _, key := range keys {
		if _, seen := summaries[key]; seen {
			visible = append(visible, key)
		}
	}
	return visible
}

func checkMilestoneIssueNames(keys []string) error {
	for i, key := range keys {
		key = strings.ToUpper(strings.TrimSpace(key))
		if key == "" || strings.ContainsRune(key, 0) {
			return core.Errorf(apicode.MilestoneInput, "give issue keys such as OPS-4")
		}
		keys[i] = key
	}
	return nil
}

func (input *MilestoneInput) checkIssueLinks(parent, id string, assigned map[string]string, summaries map[string]MilestoneIssue) error {
	if input.Issues != nil {
		for _, key := range *input.Issues {
			if _, seen := summaries[key]; !seen {
				return core.IssueNotFoundOf(pgx.ErrNoRows, key)
			}
			switch other := assigned[key]; {
			case key == parent:
				return core.Errorf(apicode.MilestoneInput, "a milestone cannot include its own issue %q", key)
			case other == id:
				return core.Errorf(apicode.MilestoneInput, "issue %q occurs more than once", key)
			case other != "":
				return core.Errorf(apicode.MilestoneIssueConflict, "issue %q is already in milestone %q. First set that milestone's --issue-member list without it. Use --clear-issues if no issues remain", key, other)
			}
			assigned[key] = id
		}
	}
	if input.WaitsFor != nil {
		for _, key := range input.WaitsFor.Issues {
			if _, seen := summaries[key]; !seen {
				return core.IssueNotFoundOf(pgx.ErrNoRows, key)
			}
		}
	}
	return nil
}

func (input *MilestoneInput) applyIssueLinks(record *workflowstore.Milestone, summaries map[string]MilestoneIssue) []string {
	var dropped []string
	if input.Issues != nil {
		for _, key := range visibleMilestoneIssues(record.Issues, summaries) {
			if !slices.Contains(*input.Issues, key) {
				dropped = append(dropped, key)
			}
		}
		record.Issues = *input.Issues
	}
	if input.WaitsFor != nil {
		record.WaitsFor = workflowstore.MilestoneWaits(*input.WaitsFor)
	}
	return dropped
}

func milestoneWaitGraph(records []workflowstore.Milestone) map[string][]string {
	graph := make(map[string][]string, len(records))
	for _, record := range records {
		graph[record.ID] = record.WaitsFor.Milestones
	}
	return graph
}

func checkMilestoneWaitGraph(records []workflowstore.Milestone, changes map[string]*MilestoneInput) (map[string][]string, error) {
	before := milestoneWaitGraph(records)
	graph := maps.Clone(before)
	for id, change := range changes {
		switch {
		case change == nil:
			delete(graph, id)
		default:
			if _, exists := graph[id]; !exists {
				graph[id] = nil
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(changes)) {
		change := changes[id]
		if change == nil || change.WaitsFor == nil {
			continue
		}
		targets := make([]string, 0, len(change.WaitsFor.Milestones))
		for _, target := range change.WaitsFor.Milestones {
			if _, alive := graph[target]; alive {
				targets = append(targets, target)
			} else if !slices.Contains(before[id], target) {
				return nil, core.Errorf(apicode.MilestoneInput, "milestone %q waits for %q, which this issue has no milestone for after the write", id, target)
			}
		}
		change.WaitsFor.Milestones, graph[id] = targets, targets
	}
	pending := map[string]int{}
	done := map[string]bool{}
	var path []string
	var visit func(string) error
	visit = func(id string) error {
		if done[id] {
			return nil
		}
		if at, visiting := pending[id]; visiting {
			cycle := append(slices.Clone(path[at:]), id)
			return core.Errorf(apicode.DependencyCycle, "milestones would wait in a circle: %s", strings.Join(cycle, " -> "))
		}
		pending[id] = len(path)
		path = append(path, id)
		for _, next := range graph[id] {
			if _, exists := graph[next]; !exists {
				continue
			}
			if err := visit(next); err != nil {
				return err
			}
		}
		path = path[:len(path)-1]
		delete(pending, id)
		done[id] = true
		return nil
	}
	for _, id := range slices.Sorted(maps.Keys(graph)) {
		if err := visit(id); err != nil {
			return nil, err
		}
	}
	return graph, nil
}

func (input *MilestoneInput) checkWaitInput(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	if input.WaitsFor == nil || input.WaitsFor.Milestones == nil || input.WaitsFor.Issues == nil {
		return core.Errorf(apicode.MilestoneInput, "waits_for must give both arrays, milestones and issues")
	}
	if unknown := core.UndeclaredMembers(input.WaitsFor, raw); len(unknown) > 0 {
		return core.Errorf(apicode.MilestoneInput, "unknown waits_for fields: %s", strings.Join(unknown, ", "))
	}
	if err := checkMilestoneIssueNames(input.WaitsFor.Issues); err != nil {
		return err
	}
	for i, key := range input.WaitsFor.Issues {
		if slices.Contains(input.WaitsFor.Issues[:i], key) {
			return core.Errorf(apicode.MilestoneInput, "waits_for issue %q occurs more than once", key)
		}
	}
	for i, id := range input.WaitsFor.Milestones {
		if id == "" || slices.Contains(input.WaitsFor.Milestones[:i], id) {
			return core.Errorf(apicode.MilestoneInput, "waits_for milestones must give distinct milestone IDs")
		}
	}
	return nil
}
