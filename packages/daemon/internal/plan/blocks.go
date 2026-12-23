package plan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/blockref"
)

// The two types of block a plan holds. Every other block of the document is its prose.
// RoleBlockType is Dispatch's role block: its id is the role's name, its `type` and `model`
// attributes are the role's type and model, and its text is the role's prompt.
const (
	TaskBlockType = "plan_task"
	RoleBlockType = "plan_role"
)

// Block is one block of a version of the plan document, as Dispatch gives it: its id, its type,
// its attributes as its opening line writes them, and its text. Dispatch gives a version's typed
// blocks alone, since only a typed block keeps its id from one read of the version to the next.
type Block struct {
	ID, Type   string
	Attributes map[string]string
	Text       string
}

// FromBlocks reads one version of the plan document from its blocks: each `plan_task` block is a
// task and each `plan_role` block a role the plan defines, in the document's order, and every
// other block is skipped. document is the plan's document as a reference to one of its blocks
// names it, as ParentOf takes it: the parent of each task block, the id of the block of this
// document it stands directly under, is read from its `parent` against it, once, into one map that
// Places, MissingParent and elementOf read. So a `parent` puts a block under a block of this
// document alone. Places says where each task block stands: a task at the top, a part of a task,
// which is a task of the plan with that task in its PartOf, or an element of a task, which is no
// task of the plan and is kept in Elements for Validate. Each task keeps who its parent is, its
// `parent` whole, in ParentRef. A task block whose parent is an id that no block of blocks holds
// stands at the top with that id in Task.MissingParent, which Validate refuses. A `needs` word
// that names an element of document moves to Task.ElementNeeds (elementNeeds), and each other
// need is the id of the task it names (resolveNeeds), so no plan holds a need of a task as a word;
// a reference into another issue than document's names none and moves to Task.OutsideIssue.
// A document with no task block is read as a plan with no task, which Validate refuses. It answers
// an error only for a block it cannot read at all: a task or a role with no id, one id on two such
// blocks, a task block whose id is outside Dispatch's task form (steprecord.TaskIDHolds), whose
// steps Dispatch could never record, whose `parent` is not one reference or names a block of
// document by an id that does not decode (ParentOf), or whose `steps` is outside the grammar
// (ParseSteps), and task blocks whose parents make a cycle (Places); the error names the block,
// its id or word quoted (quoted). blocks is not changed.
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
			p.Elements = append(p.Elements, elementOf(block, task, place, parents[block.ID]))
			continue
		}
		if parent := parents[block.ID]; parent != "" && !held[parent] {
			task.MissingParent = parent
		}
		task.PartOf = place.Task
		p.Tasks = append(p.Tasks, task)
	}
	return resolveNeeds(elementNeeds(p, document), document), nil
}

func taskOf(block Block) (Task, error) {
	attributes := block.Attributes
	issueRef, named := attributes["issue"]
	task := Task{ID: block.ID, Owner: attributes["owner"], ParentRef: strings.TrimSpace(attributes["parent"]), IssueRef: issueRef, Text: block.Text}
	if named {
		issue := issueOf(task.IssueRef)
		if issue == "" || task.IssueRef != "dispatch://"+issue {
			return Task{}, fmt.Errorf("task %s: issue %s must be a canonical issue reference, dispatch://<KEY>", block.ID, quoted(task.IssueRef))
		}
	}
	if needs := strings.Fields(attributes["needs"]); len(needs) > 0 {
		task.Needs = needs
	}
	if merges, ok := attributes["merges"]; ok && merges != "false" {
		task.Merges = true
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

// ChangedTasks is the ids of the tasks next changes against held, in the order of their ids: each
// task whose block says anything else (its steps, its text, `needs`, `owner`, `issue`, `merges`, the
// block its `parent` names, or the task it is a part of, which its `parent` gives), each task with a
// step that names a role whose block next changes (sameRoles), each task held has and next does
// not, and each task next adds. A change of the prose outside the task and role blocks changes no
// task, and neither does a change of `serves`, which says what a task is for and nothing Legion
// carries out, nor of `size`, the task's authored estimate, which is document metadata and no task
// data Legion runs, nor a change of a role block no step names, nor a change of an element, which
// is no task (Places), nor a pin added to or taken from the same parent (sameParent). The answer is never nil.
//
// It compares the tasks as the blocks write them, so a held plan is read from the blocks of the
// version that was given, not from the steps a task runs (a task with no steps runs the project's
// defaults, and its block still names none).
func ChangedTasks(held, next Plan) []string {
	before := make(map[string]Task, len(held.Tasks))
	for _, task := range held.Tasks {
		before[task.ID] = task
	}
	heldRoles, nextRoles := rolesByName(held), rolesByName(next)
	after := make(map[string]bool, len(next.Tasks))
	changed := []string{}
	for _, task := range next.Tasks {
		after[task.ID] = true
		if was, ok := before[task.ID]; !ok || !sameBlock(was, task) || !sameRoles(task, heldRoles, nextRoles) {
			changed = append(changed, task.ID)
		}
	}
	for _, task := range held.Tasks {
		if !after[task.ID] {
			changed = append(changed, task.ID)
		}
	}
	slices.Sort(changed)
	return changed
}

// OwnershipRefusals is why giver may not give next over held: one reason for each task of changed,
// the tasks next changes over held (ChangedTasks, which the caller computes once for its own
// rules too), whose writer (WriterOf) is not giver, in held where held has the task or in next
// where next has it, in the order of the ids, and none when giver writes each. The owner of the
// issue writes the tasks of the top level, and the sub-owner of a task writes its parts, so a
// change of a part's text alone is the sub-owner's, as any change of the part is. Each reason
// names the task and its writer: a part, of a part among them, is its own task's sub-owner's, and
// a task of the top level the owner's. The owner's reason also says what the owner can do instead.
// A first version is compared with an empty held plan, so the owner's first version that writes a
// part is refused as a later one is. A task that next removes together with the task it is a part
// of, directly or through its tasks, is no change of that task's parts but goes with it, since a
// part cannot outlive its task, so it is refused nothing.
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

func sameBesideText(a, b Task) bool {
	return a.PartOf == b.PartOf && sameParent(a.ParentRef, b.ParentRef) && a.IssueRef == b.IssueRef && a.Owner == b.Owner && a.Merges == b.Merges &&
		slices.Equal(a.Needs, b.Needs) && slices.Equal(a.ElementNeeds, b.ElementNeeds) &&
		slices.Equal(a.OutsideIssue, b.OutsideIssue) && slices.Equal(a.Unresolved, b.Unresolved) && slices.Equal(a.Steps, b.Steps)
}

func sameParent(a, b string) bool {
	return blockref.Unpinned(a) == blockref.Unpinned(b)
}

// RunningChange is the refusal of next's change of task, a task of held that runs: nil where next
// keeps the task's block but for its text (sameBesideText) and keeps each role a step of it names
// (sameRoles), which a running task takes, and RunningTaskChanged where next removes it, changes
// any other part of its block that Legion carries out, or changes the type, the model or the prompt
// of a role its steps name. A change of `serves`, or of `size`, the task's authored estimate and
// document metadata rather than task data Legion runs, is no change of the task at all
// (ChangedTasks). The task's agent works on the steps, and the text says what each step must do: a
// later text reaches the later starts of the task, and leaves the work of the running step as it is.
func RunningChange(held, next Plan, task string) *Refusal {
	at := slices.IndexFunc(held.Tasks, func(t Task) bool { return t.ID == task })
	to := slices.IndexFunc(next.Tasks, func(t Task) bool { return t.ID == task })
	if at >= 0 && to >= 0 && sameBesideText(held.Tasks[at], next.Tasks[to]) &&
		sameRoles(next.Tasks[to], rolesByName(held), rolesByName(next)) {
		return nil
	}
	refusal := RunningTaskChanged(task)
	return &refusal
}

// RunningTaskChanged is the reason a later version of the plan is refused when it removes task,
// which is running, or changes more of it than its text (RunningChange): it names the task and says
// that it runs, so a later version can change only its text.
func RunningTaskChanged(task string) Refusal {
	return Refusal{Task: task, Reason: fmt.Sprintf("task %s is running, so a later version can change only its text.", task)}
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
