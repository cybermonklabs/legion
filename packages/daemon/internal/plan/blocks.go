package plan

import (
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/blockref"
)

func issueOf(word string) string {
	rest, ok := strings.CutPrefix(word, "dispatch://")
	if !ok {
		return ""
	}
	key, _, _ := strings.Cut(rest, "#")
	key, _, _ = strings.Cut(key, "/")
	if !claim.IsIssueKey(key) {
		return ""
	}
	return key
}

type TaskChanges struct {
	Changed  []string
	present  map[string]bool
	replaced map[string]bool
}

func (c TaskChanges) Removes(held string) bool {
	return c.present != nil && (!c.present[held] || c.Replaces(held))
}

func (c TaskChanges) Replaces(held string) bool { return c.replaced[held] }

func CompareTasks(held, next Plan, keepsHeld func(slug string) bool) (Plan, TaskChanges) {
	before := make(map[string]*Task, len(held.Tasks))
	for i := range held.Tasks {
		task := &held.Tasks[i]
		before[task.ID] = task
	}
	heldRoles, nextRoles := rolesByName(held), rolesByName(next)
	after := make(map[string]bool, len(next.Tasks))
	changed := []string{}
	var replaced map[string]bool
	cloned := false
	for i := range next.Tasks {
		task := &next.Tasks[i]
		after[task.ID] = true
		was := before[task.ID]
		replaces := false
		if was != nil && task.BlockID != "" && was.BlockID != "" && task.BlockID != was.BlockID {
			replaces = task.Replaces(*was, held.Version)
			if keepsHeld != nil && (!replaces || keepsHeld(task.ID)) {
				if !cloned {
					next.Tasks = slices.Clone(next.Tasks)
					task = &next.Tasks[i]
					cloned = true
				}
				task.BlockID = was.BlockID
				replaces = false
			}
		}
		if replaces {
			if replaced == nil {
				replaced = make(map[string]bool)
			}
			replaced[task.ID] = true
			changed = append(changed, task.ID)
		} else if was == nil || !sameBlock(*was, *task) || !sameRoles(*task, heldRoles, nextRoles) {
			changed = append(changed, task.ID)
		}
	}
	for _, task := range held.Tasks {
		if !after[task.ID] {
			changed = append(changed, task.ID)
		}
	}
	slices.Sort(changed)
	return next, TaskChanges{Changed: changed, present: after, replaced: replaced}
}

func sameBlock(a, b Task) bool {
	return a.Text == b.Text && sameBesideText(a, b)
}

func (t Task) Replaces(held Task, heldVersion int) bool {
	if t.ID != held.ID || t.BlockID == "" || held.BlockID == "" || t.BlockID == held.BlockID {
		return false
	}
	at := strings.LastIndex(t.BlockID, "@")
	began, err := strconv.Atoi(t.BlockID[at+1:])
	return at >= 0 && err == nil && began > heldVersion
}

func sameBesideText(a, b Task) bool {
	return a.PartOf == b.PartOf && sameParent(a.ParentRef, b.ParentRef) && a.IssueRef == b.IssueRef && a.Owner == b.Owner &&
		a.Merges == b.Merges && a.DoesNotMerge == b.DoesNotMerge &&
		slices.Equal(a.Needs, b.Needs) && slices.Equal(a.ElementNeeds, b.ElementNeeds) &&
		slices.Equal(a.OutsideIssue, b.OutsideIssue) && slices.Equal(a.Unresolved, b.Unresolved) && slices.Equal(a.Steps, b.Steps)
}

func sameParent(a, b string) bool {
	return blockref.Unpinned(a) == blockref.Unpinned(b)
}

func sameRoles(t Task, held, next map[string]PlanRole) bool {
	for _, step := range t.Steps {
		was, inHeld := held[step.Role]
		is, inNext := next[step.Role]
		if inHeld != inNext || was != is {
			return false
		}
	}
	return true
}

func rolesByName(p Plan) map[string]PlanRole {
	roles := make(map[string]PlanRole, len(p.Roles))
	for _, role := range p.Roles {
		roles[role.Name] = role
	}
	return roles
}
