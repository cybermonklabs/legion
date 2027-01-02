package issues

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// MilestoneWaitDetail gives the current visible target of one milestone wait.
type MilestoneWaitDetail struct {
	Ref           string     `json:"ref" description:"The bare milestone ID on this issue, or KEY/id on another issue."`
	IssueKey      string     `json:"issue_key"`
	IssueTitle    string     `json:"issue_title"`
	IssueStatus   string     `json:"issue_status" closedset:"issue_status"`
	IssueClosedAt *time.Time `json:"issue_closed_at" required:"true"`
	ID            string     `json:"id"`
	Name          *string    `json:"name" required:"true"`
	Missing       bool       `json:"missing" required:"true" description:"The issue is visible and the milestone has been removed."`
	DoneAt        *time.Time `json:"done_at" required:"true"`
	Status        *string    `json:"status" required:"true" enum:"not_started,under_way,blocked"`
	ExpectedAt    *time.Time `json:"expected_at" required:"true"`
	DueDate       *string    `json:"due_date" required:"true" format:"date"`
}

func splitMilestoneWait(owner, ref string) (string, string) {
	if issue, id, qualified := strings.Cut(ref, "/"); qualified {
		return issue, id
	}
	return owner, ref
}

func normalizeMilestoneWaits(owner string, refs []string) error {
	seen := make(map[string]bool, len(refs))
	for i, ref := range refs {
		issue, id := splitMilestoneWait(owner, strings.TrimSpace(ref))
		issue = strings.ToUpper(issue)
		if !text.IsIssueKey(issue) || len(id) > 128 || !milestoneIDForm.MatchString(id) {
			return core.Errorf(apicode.MilestoneInput, "give a milestone ID or an issue key and milestone ID such as OPS-4/first-eval")
		}
		ref = id
		if issue != owner {
			ref = issue + "/" + id
		}
		if seen[ref] {
			return core.Errorf(apicode.MilestoneInput, "waits_for milestone %q occurs more than once", ref)
		}
		seen[ref], refs[i] = true, ref
	}
	return nil
}

func milestoneWaitRefs(records []workflowstore.Milestone, changes map[string]*MilestoneInput) map[string]bool {
	refs := map[string]bool{}
	for _, record := range records {
		for _, ref := range record.WaitsFor.Milestones {
			refs[ref] = true
		}
	}
	for _, change := range changes {
		if change != nil && change.WaitsFor != nil {
			for _, ref := range change.WaitsFor.Milestones {
				refs[ref] = true
			}
		}
	}
	return refs
}

func milestoneWaitTargets(ctx context.Context, q store.Queryer, refs []string) (map[string]workflowstore.MilestoneWaitTarget, error) {
	actor, _, admitted := core.AdmittedCallerIn(ctx)
	if !admitted {
		return nil, core.ErrNoAdmittedCaller
	}
	return workflowstore.VisibleMilestoneWaitTargets(ctx, q, refs, actor)
}

func visibleMilestoneWaits(owner string, refs []string, summaries milestoneSummaries) ([]string, []MilestoneWaitDetail) {
	visible := make([]string, 0, len(refs))
	details := make([]MilestoneWaitDetail, 0, len(refs))
	for _, ref := range refs {
		issue, id := splitMilestoneWait(owner, ref)
		target, seen := summaries.waitTargets[ref]
		if issue == owner {
			local, seesOwner := summaries.issues[owner]
			target = workflowstore.MilestoneWaitTarget{
				IssueKey: owner, IssueTitle: local.Title, IssueStatus: local.Status, IssueClosedAt: local.ClosedAt,
				Milestone: summaries.local[id],
			}
			seen = seesOwner
		}
		if !seen {
			continue
		}
		detail := MilestoneWaitDetail{
			Ref: ref, IssueKey: issue, IssueTitle: target.IssueTitle, IssueStatus: target.IssueStatus,
			IssueClosedAt: target.IssueClosedAt, ID: id, Missing: target.Milestone == nil,
		}
		if record := target.Milestone; record != nil {
			detail.Name, detail.DoneAt, detail.Status = &record.Name, record.DoneAt, record.Status
			detail.ExpectedAt, detail.DueDate = record.ExpectedAt, record.DueDate
		}
		visible = append(visible, ref)
		details = append(details, detail)
	}
	return visible, details
}

func milestoneWaitsUntil(details []MilestoneWaitDetail) *time.Time {
	var latest *time.Time
	for _, wait := range details {
		if wait.Missing || wait.DoneAt != nil || wait.IssueClosedAt != nil || wait.IssueStatus == "done" || wait.ExpectedAt == nil {
			continue
		}
		if latest == nil || wait.ExpectedAt.After(*latest) {
			latest = wait.ExpectedAt
		}
	}
	return latest
}

func replaceMilestoneWaits(owner string, before, replacement []string, targets map[string]workflowstore.MilestoneWaitTarget) []string {
	visible := make(map[string]bool, len(before))
	for _, ref := range before {
		issue, _ := splitMilestoneWait(owner, ref)
		if _, seen := targets[ref]; issue == owner || seen {
			visible[ref] = true
		}
	}
	return replaceVisibleMilestoneLinks(before, replacement, visible)
}

func checkMilestoneWaitGraph(ctx context.Context, tx pgx.Tx, owner string, records []workflowstore.Milestone, changes map[string]*MilestoneInput, summaries milestoneSummaries) (map[string][]string, error) {
	before := make(map[string][]string, len(records))
	graph := make(map[string][]string, len(records))
	for _, record := range records {
		before[record.ID], graph[record.ID] = record.WaitsFor.Milestones, record.WaitsFor.Milestones
	}
	removed := false
	for id, change := range changes {
		if change == nil {
			delete(graph, id)
			removed = true
		} else if _, exists := graph[id]; !exists {
			graph[id] = nil
		}
	}
	ordered := slices.Sorted(maps.Keys(graph))
	edited := make([]string, 0, len(changes))
	for _, id := range ordered {
		change := changes[id]
		if change == nil || change.WaitsFor == nil {
			if removed {
				graph[id] = slices.DeleteFunc(slices.Clone(graph[id]), func(ref string) bool {
					issue, target := splitMilestoneWait(owner, ref)
					_, exists := graph[target]
					return issue == owner && !exists
				})
			}
			continue
		}
		for _, ref := range change.WaitsFor.Milestones {
			issue, target := splitMilestoneWait(owner, ref)
			if issue == owner {
				if _, exists := graph[target]; !exists {
					return nil, core.Errorf(apicode.MilestoneInput, "milestone %q waits for %q, which this issue has no milestone for after the write", id, target)
				}
				continue
			}
			held, visible := summaries.waitTargets[ref]
			if !visible {
				return nil, core.IssueNotFoundOf(pgx.ErrNoRows, issue)
			}
			if held.Milestone == nil && !slices.Contains(before[id], ref) {
				return nil, core.Errorf(apicode.MilestoneInput, "milestone %q waits for %q, which does not name an existing milestone", id, ref)
			}
		}
		graph[id] = replaceMilestoneWaits(owner, before[id], change.WaitsFor.Milestones, summaries.waitTargets)
		edited = append(edited, id)
	}
	walk := milestoneWaitWalk{owner: owner, local: graph, targets: maps.Clone(summaries.waitTargets)}
	if err := walk.loadGraph(ctx, tx, edited); err != nil {
		return nil, err
	}
	for _, id := range edited {
		if err := walk.rejectCycle(ctx, tx, id); err != nil {
			return nil, err
		}
	}
	return graph, nil
}

type milestoneWaitWalk struct {
	owner   string
	local   map[string][]string
	targets map[string]workflowstore.MilestoneWaitTarget
}

func (walk *milestoneWaitWalk) loadGraph(ctx context.Context, q store.Queryer, roots []string) error {
	var frontier []string
	seen := map[string]bool{}
	enqueue := func(ref string) {
		if !seen[ref] {
			seen[ref] = true
			frontier = append(frontier, ref)
		}
	}
	for _, id := range roots {
		enqueue(walk.owner + "/" + id)
	}
	for len(frontier) > 0 {
		layer := frontier
		frontier = nil
		if err := walk.load(ctx, q, layer); err != nil {
			return err
		}
		for _, ref := range layer {
			issue, waits := walk.waitsFrom(ref)
			for _, wait := range waits {
				targetIssue, targetID := splitMilestoneWait(issue, wait)
				enqueue(targetIssue + "/" + targetID)
			}
		}
	}
	return nil
}

func (walk *milestoneWaitWalk) waitsFrom(ref string) (string, []string) {
	issue, id := splitMilestoneWait(walk.owner, ref)
	if issue == walk.owner {
		return issue, walk.local[id]
	}
	if target := walk.targets[ref].Milestone; target != nil {
		return issue, target.WaitsFor.Milestones
	}
	return issue, nil
}

func (walk *milestoneWaitWalk) rejectCycle(ctx context.Context, q store.Queryer, id string) error {
	hidden := map[string]bool{}
	for {
		path := walk.cycle(id, hidden)
		if len(path) == 0 {
			return nil
		}
		keys := make(map[string]bool, len(path))
		for _, ref := range path {
			issue, _ := splitMilestoneWait(walk.owner, ref)
			keys[issue] = true
		}
		visible, err := milestoneIssueSummaries(ctx, q, keys, nil)
		if err != nil {
			return err
		}
		if _, seesOwner := visible[walk.owner]; !seesOwner {
			return core.IssueNotFoundOf(pgx.ErrNoRows, walk.owner)
		}
		if len(visible) == len(keys) {
			if len(keys) > 1 {
				core.DropKeyedAnswer(ctx)
			}
			return core.Errorf(apicode.DependencyCycle, "milestones would wait in a circle: %s", strings.Join(path, " -> "))
		}
		for issue := range keys {
			if _, sees := visible[issue]; !sees {
				hidden[issue] = true
			}
		}
	}
}

func (walk *milestoneWaitWalk) cycle(id string, hidden map[string]bool) []string {
	goal := walk.owner + "/" + id
	var frontier []string
	previous := map[string]string{}
	enqueue := func(owner, ref, from string) {
		issue, id := splitMilestoneWait(owner, ref)
		if hidden[issue] {
			return
		}
		next := issue + "/" + id
		if _, seen := previous[next]; !seen {
			previous[next] = from
			frontier = append(frontier, next)
		}
	}
	for _, ref := range walk.local[id] {
		enqueue(walk.owner, ref, "")
	}
	for len(frontier) > 0 {
		if _, found := previous[goal]; found {
			path := []string{goal}
			for node := previous[goal]; node != ""; node = previous[node] {
				path = append(path, node)
			}
			slices.Reverse(path)
			return append([]string{goal}, path...)
		}
		layer := frontier
		frontier = nil
		for _, ref := range layer {
			issue, waits := walk.waitsFrom(ref)
			for _, wait := range waits {
				enqueue(issue, wait, ref)
			}
		}
	}
	return nil
}

func (walk *milestoneWaitWalk) load(ctx context.Context, q store.Queryer, refs []string) error {
	var missing []string
	for _, ref := range refs {
		issue, _ := splitMilestoneWait(walk.owner, ref)
		if _, read := walk.targets[ref]; issue != walk.owner && !read {
			walk.targets[ref] = workflowstore.MilestoneWaitTarget{}
			missing = append(missing, ref)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	targets, err := milestoneWaitTargets(ctx, q, missing)
	maps.Copy(walk.targets, targets)
	return err
}
