package plan

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
	ID, BlockID, Type string
	Attributes        map[string]string
	Text              string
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
// need is the id of the task it names, so no plan holds a need of a task as a word;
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
			// Every task block holds the task form, an element too: a later version can move an
			// element to the top, where it is a task whose steps Dispatch records by its id, and each
			// id of a task block reaches a reason and a refusal's task as it is written. The error
			// gives no length of its own: quoted's mark gives the length of what the URL rule left of
			// a cut id, and the length of the id as written would give away the length of a credential
			// it holds.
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
	return resolveTaskReferences(elementNeeds(p, document), document), nil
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
	if value, ok := attributes["attests"]; ok {
		task.Attests = strings.Fields(value)
	}
	if merges, ok := attributes["merges"]; ok {
		task.SkipsMerge = merges == "false"
		task.Merges = !task.SkipsMerge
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

// elementOf is task, read from block, as an element of a task (place): under, the block it stands
// directly under, and each attribute it names that only a task carries out, read as taskOf reads
// each one, `steps` with a step, `owner` with a role, `merges` by its presence and `issue` with
// its qualified source.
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

// elementNeeds is p with each task's `needs` words that name an element of p (Plan.Elements)
// moved to Task.ElementNeeds in the block's order, each once. A word names an element where it
// names a block of the plan's document whose id is an element's (idInDocument). A reference to a
// block of another document or another issue names none, whatever its id. Every other word stays
// whole in Task.Needs, in its order, for resolveTaskReferences. Validate refuses each word it moves, since
// Legion does not carry out an element. Each word moved is looked up in a set of the words moved
// already, so the read takes time linear in the words of a block, where a scan of the moved list
// for each word would be quadratic.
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

// resolveTaskReferences resolves each task's needs and attests: each word's id read against document
// (idInDocument), the id of the block after its last "#b-", decoded as Dispatch encodes a block
// id (neededID), or the word itself where it holds no "#b-". So a reference to a block of another
// document or another issue names no task of p, whatever its id, as elementNeeds reads it. The ids
// keep the order the block writes the words in, and a task a block names twice is needed once. A
// reference into an issue other than document's (issueOf) stays in Task.OutsideIssue, and any
// other word that names no task of p in Task.Unresolved, each once however often the block writes
// it, and Validate refuses both. It reads the words elementNeeds left, so a word that names an
// element is never one of them. The `attests` words are read the same way into Task.Attests,
// Task.AttestsUnresolved and Task.AttestsOutsideIssue, and each task Attests names that the task
// does not need, itself included, is kept in Task.AttestsNotNeeded, which Validate refuses too: a
// need supplies the work an attester reads (R24).
func resolveTaskReferences(p Plan, document string) Plan {
	ids := make(map[string]bool, len(p.Tasks))
	for _, task := range p.Tasks {
		ids[task.ID] = true
	}
	issue := issueOf(document)
	tasks := make([]Task, len(p.Tasks))
	for i, task := range p.Tasks {
		task.Needs, task.Unresolved, task.OutsideIssue = resolved(task.Needs, ids, document, issue)
		if task.Attests != nil {
			task.Attests, task.AttestsUnresolved, task.AttestsOutsideIssue = resolved(task.Attests, ids, document, issue)
			if task.Attests == nil {
				task.Attests = []string{}
			}
			needed := make(map[string]bool, len(task.Needs))
			for _, id := range task.Needs {
				needed[id] = true
			}
			for _, id := range task.Attests {
				if !needed[id] {
					task.AttestsNotNeeded = append(task.AttestsNotNeeded, id)
				}
			}
		}
		tasks[i] = task
	}
	p.Tasks = tasks
	return p
}

// idInDocument is the id of the block of document that word names, read as neededID reads it: a
// reference to a block of document (`<document>#b-<id>`, as ParentOf reads a `parent`), or a word
// that is no `dispatch://` reference, the id of a block of the plan's own document. It is "" for a
// reference to anything else: a block of another document or another issue, an ask, a comment or
// a message.
func idInDocument(word, document string) string {
	if strings.HasPrefix(word, "dispatch://") && !strings.HasPrefix(word, document+"#b-") {
		return ""
	}
	return neededID(word)
}

// resolved keeps the task IDs the words name in document, in order and without repeats, and the
// words that name none: a reference into another issue than issue in outside, any other in
// unresolved, each once. The sets keep the work linear in the number of words even for a large
// attribute.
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

// issueOf is the issue a `needs` word names when it is a `dispatch://` reference, as Dispatch reads
// one (parseDispatch in packages/envoy/internal/dispatch/text): the key the reference starts with,
// before its first `/` or `#`, when that key is an issue key. It is "" for a word with no
// `dispatch://`, which names a task or a block of the plan's own document, and for a reference
// that starts with a project's key, `agent` or anything else, which names no issue. It reads the
// plan's document (FromBlocks's document) the same way, for the plan's issue.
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

// pin is the `@v<N>` that pins a reference to version N, as Dispatch reads one.
var pin = regexp.MustCompile(`^v[1-9][0-9]*$`)

// neededID is the id of the task a `needs` word names: the block id after the word's last `#b-`,
// read as Dispatch reads a block reference's fragment (EncodeBlockID and blockID in
// packages/envoy/internal/dispatch/text): an `@` is only ever a pin, which names a version of the
// document and no other block, and the rest is percent-decoded. A word with no `#b-` is the id
// itself. It is "" for a fragment with a malformed pin or an escape that does not decode, an id no
// task has: FromBlocks refuses a block with none.
func neededID(word string) string {
	at := strings.LastIndex(word, "#b-")
	if at < 0 {
		return word
	}
	encoded := word[at+len("#b-"):]
	if unpinned, version, pinned := strings.Cut(encoded, "@"); pinned {
		if !pin.MatchString(version) {
			return ""
		}
		encoded = unpinned
	}
	// url.PathUnescape answers "" with its error, for an escape that does not decode.
	id, _ := url.PathUnescape(encoded)
	return id
}

// TaskChanges describes what a later plan version changes about the tasks of the plan in force.
// Changed is the ids of the tasks next changes against held, in the order of their ids, never nil.
type TaskChanges struct {
	Changed  []string
	present  map[string]bool
	replaced map[string]bool
}

// Removes reports whether the compared version omits a held task or gives its slug to a new one.
// Without a comparison there is no basis for removing any task.
func (c TaskChanges) Removes(held string) bool {
	return c.present != nil && (!c.present[held] || c.Replaces(held))
}

// Replaces reports whether the later version gives the same slug to a new occurrence.
func (c TaskChanges) Replaces(held string) bool { return c.replaced[held] }

// CompareTasks compares next with held. A task changes where its block says anything else (its
// steps, its text, `needs`, `attests`, `owner`, `issue`, `merges`, the block its `parent` names, or
// the task it is a part of, which its `parent` gives), where a step names a role whose block next changes
// (sameRoles), where held has it and next does not, and where next adds it. A change of the prose
// outside the task and role blocks changes no task, and neither does a change of `serves`, which
// says what a task is for and nothing Legion carries out, nor of `size`, the task's authored
// estimate, nor a change of a role block no step names, nor of an element, which is no task
// (Places), nor a pin added to or taken from the same parent (sameParent). It compares the tasks
// as the blocks write them, so a held plan is read from the blocks of the version that was given,
// not from the steps a task runs (a task with no steps runs the project's defaults, and its block
// still names none).
//
// Where both block IDs are known and differ, next's task replaces the held one (Task.Replaces,
// a run that began after held's version) unless keepsHeld says the held task cannot be let go; a
// task that does not replace keeps the held block ID in the plan CompareTasks answers, which is
// next, copied only where an ID changes. A nil keepsHeld keeps no ID and compares them as given.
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

// OwnershipRefusals is why giver may not give next over held: one reason for each task of changed,
// the tasks next changes over held (CompareTasks, which the caller computes once for its own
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
	before, after := tasksByID(held), tasksByID(next)
	var refusals []Refusal
	for _, id := range changed {
		was, now := before[id], after[id]
		var heldWriter, writer Giver
		if was != nil {
			heldWriter = Giver(was.PartOf)
		}
		if now != nil {
			writer = Giver(now.PartOf)
		}
		if was != nil && now != nil && was.Owner != "" && now.Owner != "" &&
			was.IssueRef == "" && now.IssueRef == "" && !now.Replaces(*was, held.Version) {
			other := *now
			other.Steps = was.Steps
			stepsChanged := !slices.Equal(was.Steps, now.Steps)
			if id == string(giver) && sameBlock(*was, other) {
				continue
			}
			if stepsChanged && heldWriter == giver && writer == giver && id != string(giver) {
				refusals = append(refusals, Refusal{Task: id, Reason: fmt.Sprintf("Only the sub-owner of task %s changes its steps.", id)})
				continue
			}
		}
		switch {
		case now == nil && removedWithItsTask(heldWriter, before, after):
		case was != nil && heldWriter != giver:
			refusals = append(refusals, ownershipRefusal(id, heldWriter, giver))
		case now != nil && writer != giver:
			refusals = append(refusals, ownershipRefusal(id, writer, giver))
		}
	}
	return refusals
}

func tasksByID(p Plan) map[string]*Task {
	tasks := make(map[string]*Task, len(p.Tasks))
	for i := range p.Tasks {
		task := &p.Tasks[i]
		tasks[task.ID] = task
	}
	return tasks
}

// ownershipRefusal is the reason giver may not change task, whose writer (WriterOf) is writer: it
// names the task and who writes it, and the owner's reason says what the owner can do instead.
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

// Removing an enclosing task removes its parts without transferring their writing authority.
func removedWithItsTask(partOf Giver, before, after map[string]*Task) bool {
	seen := map[string]bool{}
	for above := string(partOf); above != "" && !seen[above]; {
		held := before[above]
		if held == nil {
			return false
		}
		if after[above] == nil {
			return true
		}
		seen[above] = true
		above = held.PartOf
	}
	return false
}

// sameBlock says whether two tasks of one id say the same thing: their needs are compared as the
// tasks they name. Neither side holds a word that names no task: the held plan's needs are read
// from stored rows, which hold task ids, and a later version passed Validate, which refuses each
// such word.
func sameBlock(a, b Task) bool {
	return a.Text == b.Text && sameBesideText(a, b)
}

// Replaces reports a new occurrence of the same slug: t names another block than held, and the
// unbroken run of versions it names began after heldVersion, the version Legion holds. A run that
// began at or before heldVersion is one Legion already took, whatever block ID it holds for it. A
// block ID ends in `@` and the version its run began at (Dispatch's docs.AddVersionTaskIdentities);
// an ID with no such version, or a plan recorded before Dispatch supplied block identities, does
// not prove that an occurrence changed.
func (t Task) Replaces(held Task, heldVersion int) bool {
	if t.ID != held.ID || t.BlockID == "" || held.BlockID == "" || t.BlockID == held.BlockID {
		return false
	}
	at := strings.LastIndex(t.BlockID, "@")
	began, err := strconv.Atoi(t.BlockID[at+1:])
	return at >= 0 && err == nil && began > heldVersion
}

// sameBesideText says whether two tasks of one id say the same thing but for their text: the same
// steps, `needs`, `attests`, `owner`, `issue` and `merges`, the same task they are a part of, and the same
// parent (sameParent). It is the one rule of a change that is only text: the change a running task takes
// (RunningChange). Every `needs` word is compared, each where FromBlocks put it: a task it names
// (Needs), an element it names (ElementNeeds), a reference into another issue (OutsideIssue), and
// a word that names none of these (Unresolved). register_plan's Validate refuses a version that
// holds a word of the last three before the workflow compares it, and a held plan, whose needs are
// read from stored rows and whose part, parent and owner alone from the blocks of its version
// (the workflow's heldPlan), holds none, so in Legion the three compare empty with empty; a caller
// of RunningChange on two versions FromBlocks read sees all four.
func sameBesideText(a, b Task) bool {
	return a.PartOf == b.PartOf && sameParent(a.ParentRef, b.ParentRef) && a.IssueRef == b.IssueRef && a.Owner == b.Owner &&
		a.Merges == b.Merges && a.SkipsMerge == b.SkipsMerge &&
		slices.Equal(a.Needs, b.Needs) && slices.Equal(a.ElementNeeds, b.ElementNeeds) &&
		(a.Attests == nil) == (b.Attests == nil) && sameSet(a.Attests, b.Attests) &&
		slices.Equal(a.OutsideIssue, b.OutsideIssue) && slices.Equal(a.Unresolved, b.Unresolved) &&
		slices.Equal(a.AttestsOutsideIssue, b.AttestsOutsideIssue) && slices.Equal(a.AttestsUnresolved, b.AttestsUnresolved) &&
		slices.Equal(a.AttestsNotNeeded, b.AttestsNotNeeded) && slices.Equal(a.Steps, b.Steps)
}

// sameSet says whether a and b hold the same ids, whatever their order: the order of an attests
// list selects nothing, so a reorder changes no task.
func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	held := make(map[string]bool, len(a))
	for _, id := range a {
		held[id] = true
	}
	for _, id := range b {
		if !held[id] {
			return false
		}
	}
	return true
}

// sameParent says whether two parents, each a block's `parent` whole (Task.ParentRef), name one
// block: each is compared without a trailing pin (`@v<N>`, pin), which names a version of the same
// block and no other block. A block that names no parent has "", which equals "" alone.
func sameParent(a, b string) bool {
	return unpinned(a) == unpinned(b)
}

// unpinned is reference without its trailing `@v<N>` (pin), and reference itself where it ends in
// none.
func unpinned(reference string) string {
	if at := strings.LastIndex(reference, "@"); at >= 0 && pin.MatchString(reference[at+1:]) {
		return reference[:at]
	}
	return reference
}

// RunningChange is the refusal of next's change of task, a task of held that runs: nil where next
// keeps the task's block but for its text (sameBesideText) and keeps each role a step of it names
// (sameRoles), which a running task takes, and RunningTaskChanged where next removes it, changes
// any other part of its block that Legion carries out, or changes the type, the model or the prompt
// of a role its steps name. A change of `serves`, or of `size`, the task's authored estimate and
// document metadata rather than task data Legion runs, is no change of the task at all. The
// task's agent works on the steps, and the text says what each step must do: a later text reaches
// the later starts of the task, and leaves the work of the running step as it is.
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

// sameRoles says whether each role a step of t names is the same in both versions: defined by
// neither, or by both with one type, one model and one prompt. CompareTasks and RunningChange ask
// it only of a task whose steps are the same in both versions, so t's steps are the steps of both.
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

// rolesByName is the roles p defines, by name.
func rolesByName(p Plan) map[string]PlanRole {
	roles := make(map[string]PlanRole, len(p.Roles))
	for _, role := range p.Roles {
		roles[role.Name] = role
	}
	return roles
}
