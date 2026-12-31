package plan

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/blockref"
)

const (
	TaskBlockType = "plan_task"
	RoleBlockType = "plan_role"
)

type Block struct {
	ID, BlockID, Type string
	Attributes        map[string]string
	Text              string
}

func FromBlocks(artifactID, document string, version int, blocks []Block) (Plan, error) {
	p := Plan{ArtifactID: artifactID, Version: version}
	typeOf := map[string]string{}
	parents := map[string]string{}
	var taskBlocks []Block
	var read []Task
	for _, block := range blocks {
		if block.Type != TaskBlockType && block.Type != RoleBlockType {
			continue
		}
		if block.ID == "" {
			return Plan{}, fmt.Errorf("a %s block has no id, so no step of the plan can be named", block.Type)
		}
		if earlier, ok := typeOf[block.ID]; ok {
			return Plan{}, fmt.Errorf("the id %s names a %s block and a %s block, so it names no one block", quoted(block.ID), earlier, block.Type)
		}
		typeOf[block.ID] = block.Type
		if block.Type == RoleBlockType {
			p.Roles = append(p.Roles, PlanRole{
				Name: block.ID, Type: Type(block.Attributes["type"]), Model: block.Attributes["model"], Prompt: block.Text,
			})
			continue
		}
		if !steprecord.TaskIDHolds(block.ID) {
			return Plan{}, fmt.Errorf("the task %s has an id outside the form of a task id, %s, so Dispatch could record none of its steps. "+
				"A task block under another holds the form too, because a later version can move it to the top", quoted(block.ID), steprecord.TaskIDRule)
		}
		parent, err := ParentOf(block.Attributes["parent"], document)
		if err != nil {
			return Plan{}, fmt.Errorf("task block %s: %w", block.ID, err)
		}
		if parent != "" {
			parents[block.ID] = parent
		}
		task, err := taskOf(block)
		if err != nil {
			return Plan{}, err
		}
		taskBlocks, read = append(taskBlocks, block), append(read, task)
	}
	places, err := Places(blocks, parents)
	if err != nil {
		return Plan{}, err
	}
	held := make(map[string]bool, len(blocks))
	for _, block := range blocks {
		held[block.ID] = true
	}
	for i, task := range read {
		block, place := taskBlocks[i], places[task.ID]
		if place.Kind == PlaceElement {
			if task.Authored != nil {
				return Plan{}, fmt.Errorf("detail block %s cannot declare a runnable role", task.ID)
			}
			p.Elements = append(p.Elements, elementOf(block, task, place, parents[block.ID]))
			continue
		}
		if parent := parents[block.ID]; parent != "" && !held[parent] {
			task.MissingParent = parent
		}
		task.PartOf = place.Task
		p.Tasks = append(p.Tasks, task)
	}
	p = resolveNeeds(elementNeeds(p, document), document)
	if err := readTaskAttestations(p, document); err != nil {
		return Plan{}, err
	}
	return p, nil
}

func readTaskAttestations(p Plan, document string) error {
	if !p.TaskForm() {
		return nil
	}
	ids := make(map[string]bool, len(p.Tasks))
	for _, task := range p.Tasks {
		ids[task.ID] = true
	}
	for _, task := range p.Tasks {
		if task.Authored == nil {
			return fmt.Errorf("task %s needs one role in a task-form plan", task.ID)
		}
		attests, unresolved, outside := resolved(task.Authored.Attests, ids, document, issueOf(document))
		if len(unresolved) > 0 || len(outside) > 0 {
			return fmt.Errorf("task %s attests a task outside this plan: %s", task.ID, strings.Join(slices.Concat(unresolved, outside), ", "))
		}
		task.Authored.Attests = attests
	}
	return nil
}

func taskOf(block Block) (Task, error) {
	attributes := block.Attributes
	issueRef, named := attributes["issue"]
	task := Task{ID: block.ID, BlockID: block.BlockID, Owner: attributes["owner"], ParentRef: strings.TrimSpace(attributes["parent"]), IssueRef: issueRef, Text: block.Text}
	if named {
		issue := issueOf(task.IssueRef)
		if issue == "" || task.IssueRef != "dispatch://"+issue {
			return Task{}, fmt.Errorf("task %s: issue %s must be a canonical issue reference, dispatch://<KEY>", block.ID, quoted(task.IssueRef))
		}
	}
	if needs := strings.Fields(attributes["needs"]); len(needs) > 0 {
		task.Needs = needs
	}
	if merges, ok := attributes["merges"]; ok {
		task.Merges, task.DoesNotMerge = merges != "false", merges == "false"
	}
	role, taskForm := attributes["role"]
	if taskForm {
		if role == "" || strings.TrimSpace(attributes["steps"]) != "" || task.Owner != "" {
			return Task{}, fmt.Errorf("task %s needs one role without steps or an owner attribute", task.ID)
		}
		authored := AuthoredTask{
			Role: role, Agent: attributes["agent"], Model: attributes["model"],
			Attests: strings.Fields(attributes["attests"]), PullRequest: attributes["pull_request"],
			MergeOf: attributes["merge_of"],
		}
		if workspace, explicit := attributes["workspace"]; explicit {
			authored.Workspace = &workspace
		}
		if merge, explicit := attributes["merges"]; explicit {
			value, err := strconv.ParseBool(merge)
			if err != nil {
				return Task{}, fmt.Errorf("task %s needs merges to be true or false", task.ID)
			}
			authored.Merge = &value
		}
		task.Authored = &authored
		return task, nil
	}
	if attributes["merge_of"] != "" {
		return Task{}, fmt.Errorf("task %s names merge_of without a task role", block.ID)
	}
	steps, err := ParseSteps(attributes["steps"])
	if err != nil {
		return Task{}, fmt.Errorf("task %s: %w", block.ID, err)
	}
	if len(steps) > 0 {
		task.Steps = steps
	}
	return task, nil
}

func elementOf(block Block, task Task, place Place, under string) Element {
	element := Element{ID: task.ID, Of: place.Task, Under: under, IssueRef: task.IssueRef}
	if task.NamesSteps() {
		element.Names = append(element.Names, "steps")
	}
	if task.Owner != "" {
		element.Names = append(element.Names, "owner")
	}
	if _, merges := block.Attributes["merges"]; merges {
		element.Names = append(element.Names, "merges")
	}
	if task.IssueRef != "" {
		element.Names = append(element.Names, "issue")
	}
	return element
}

func elementNeeds(p Plan, document string) Plan {
	if len(p.Elements) == 0 {
		return p
	}
	elements := make(map[string]bool, len(p.Elements))
	for _, element := range p.Elements {
		elements[element.ID] = true
	}
	tasks := make([]Task, len(p.Tasks))
	for i, task := range p.Tasks {
		words := task.Needs
		task.Needs = nil
		moved := map[string]bool{}
		for _, word := range words {
			switch {
			case !elements[idInDocument(word, document)]:
				task.Needs = append(task.Needs, word)
			case !moved[word]:
				moved[word] = true
				task.ElementNeeds = append(task.ElementNeeds, word)
			}
		}
		tasks[i] = task
	}
	p.Tasks = tasks
	return p
}

func resolveNeeds(p Plan, document string) Plan {
	ids := make(map[string]bool, len(p.Tasks))
	for _, task := range p.Tasks {
		ids[task.ID] = true
	}
	issue := issueOf(document)
	tasks := make([]Task, len(p.Tasks))
	for i, task := range p.Tasks {
		task.Needs, task.Unresolved, task.OutsideIssue = resolved(task.Needs, ids, document, issue)
		tasks[i] = task
	}
	p.Tasks = tasks
	return p
}

func idInDocument(word, document string) string {
	if strings.HasPrefix(word, "dispatch://") && !strings.HasPrefix(word, document+"#b-") {
		return ""
	}
	return blockref.ID(word)
}

func resolved(words []string, ids map[string]bool, document, issue string) (needs, unresolved, outside []string) {
	if len(words) == 0 {
		return nil, nil, nil
	}
	needed, left := map[string]bool{}, map[string]bool{}
	for _, word := range words {
		if other := issueOf(word); other != "" && other != issue {
			if !left[word] {
				left[word] = true
				outside = append(outside, word)
			}
			continue
		}
		id := idInDocument(word, document)
		switch {
		case !ids[id]:
			if !left[word] {
				left[word] = true
				unresolved = append(unresolved, word)
			}
		case !needed[id]:
			needed[id] = true
			needs = append(needs, id)
		}
	}
	return needs, unresolved, outside
}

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

func OwnershipRefusals(held, next Plan, changed []string, giver Giver) []Refusal {
	before, after := writersOf(held), writersOf(next)
	var refusals []Refusal
	for _, id := range changed {
		heldWriter, inHeld := before[id]
		writer, inNext := after[id]
		switch {
		case !inNext && removedWithItsTask(heldWriter, before, after):
		case inHeld && heldWriter != giver:
			refusals = append(refusals, ownershipRefusal(id, heldWriter, giver))
		case inNext && writer != giver:
			refusals = append(refusals, ownershipRefusal(id, writer, giver))
		}
	}
	return refusals
}

func writersOf(p Plan) map[string]Giver {
	writers := make(map[string]Giver, len(p.Tasks))
	for _, task := range p.Tasks {
		writers[task.ID] = Giver(task.PartOf)
	}
	return writers
}

func ownershipRefusal(task string, writer, giver Giver) Refusal {
	if writer == "" {
		return Refusal{Task: task, Reason: fmt.Sprintf("task %s is a task of the top level, and only the owner of the issue changes it. "+
			"The sub-owner of task %s changes only the parts of %s.", task, giver, giver)}
	}
	reason := fmt.Sprintf("task %s is a part of task %s, and only the sub-owner of task %s changes the parts of %s.", task, writer, writer, writer)
	if giver == "" {
		reason += fmt.Sprintf(" Leave the parts of %s to its sub-owner, which writes them, or write this work as tasks of your own, with needs, outside task %s.",
			writer, writer)
	}
	return Refusal{Task: task, Reason: reason}
}

func removedWithItsTask(partOf Giver, before, after map[string]Giver) bool {
	seen := map[string]bool{}
	for above := string(partOf); above != "" && !seen[above]; above = string(before[above]) {
		seen[above] = true
		if _, held := before[above]; !held {
			return false
		}
		if _, kept := after[above]; !kept {
			return true
		}
	}
	return false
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

func RunningChange(held, next Plan, task string) *Refusal {
	at := slices.IndexFunc(held.Tasks, func(t Task) bool { return t.ID == task })
	to := slices.IndexFunc(next.Tasks, func(t Task) bool { return t.ID == task })
	if at >= 0 && to >= 0 {
		a, b := held.Tasks[at], next.Tasks[to]
		a.Merges, a.DoesNotMerge = b.Merges, b.DoesNotMerge
		if sameBesideText(a, b) && sameRoles(b, rolesByName(held), rolesByName(next)) {
			return nil
		}
	}
	refusal := RunningTaskChanged(task)
	return &refusal
}

func RunningTaskChanged(task string) Refusal {
	return Refusal{Task: task, Reason: fmt.Sprintf("task %s is running, so a later version can change only its text or whether it merges separately.", task)}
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
