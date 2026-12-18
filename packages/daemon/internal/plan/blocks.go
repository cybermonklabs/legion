package plan

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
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
	return resolveNeeds(elementNeeds(p, document), document), nil
}

// taskOf is one `plan_task` block as a task, before Places says where it stands. `needs` is its
// words, each kept whole; `parent` and `issue` are kept whole as ParentRef and IssueRef;
// `merges` is read by its presence, and only the word false says the task does not merge.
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
// whole in Task.Needs, in its order, for resolveNeeds. Validate refuses each word it moves, since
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

// resolveNeeds is p with each task's Needs as task ids: each word's id read against document
// (idInDocument), the id of the block after its last "#b-", decoded as Dispatch encodes a block
// id (neededID), or the word itself where it holds no "#b-". So a reference to a block of another
// document or another issue names no task of p, whatever its id, as elementNeeds reads it. The ids
// keep the order the block writes the words in, and a task a block names twice is needed once. A
// reference into an issue other than document's (issueOf) stays in Task.OutsideIssue, and any
// other word that names no task of p in Task.Unresolved, each once however often the block writes
// it, and Validate refuses both. It reads the words elementNeeds left, so a word that names an
// element is never one of them.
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

// resolved is one task's `needs` words as the ids of the tasks of ids they name, read against
// document (idInDocument), the words that name none, and the references into an issue other than
// issue, document's own (issueOf), each kept once in the block's order. Each word is looked up in a
// set of what is kept already, so the read takes time linear in the words, where a scan of the
// kept list for each word would be quadratic in the words of one block, and one `needs` attribute
// within Dispatch's document limit holds hundreds of thousands of words.
// TestEachNeedOfAPlanIsReadInLinearTime holds the read to its thread's CPU time, since no count
// kept here would see a scan. A word is a reference into another issue or it is not, so one set
// holds the words kept in either list.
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
			// It goes with its task, which no part outlives.
		case inHeld && heldWriter != giver:
			refusals = append(refusals, ownershipRefusal(id, heldWriter, giver))
		case inNext && writer != giver:
			refusals = append(refusals, ownershipRefusal(id, writer, giver))
		}
	}
	return refusals
}

// writersOf is the writer of each task of p (WriterOf), by its id.
func writersOf(p Plan) map[string]Giver {
	writers := make(map[string]Giver, len(p.Tasks))
	for _, task := range p.Tasks {
		writers[task.ID] = Giver(task.PartOf)
	}
	return writers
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

// removedWithItsTask says whether a held task that the next version lacks, a part of the task
// partOf where partOf is not "", is a part of a task the next version lacks too, directly or
// through its tasks: before and after are the writers of the held plan's and of the next
// version's tasks, by id (writersOf). A writer other than the owner is the id of a task.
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

// sameBlock says whether two tasks of one id say the same thing: their needs are compared as the
// tasks they name. Neither side holds a word that names no task: the held plan's needs are read
// from stored rows, which hold task ids, and a later version passed Validate, which refuses each
// such word.
func sameBlock(a, b Task) bool {
	return a.Text == b.Text && sameBesideText(a, b)
}

// sameBesideText says whether two tasks of one id say the same thing but for their text: the same
// steps and the same rest of their block (sameBesideSteps). It is the rule of a change of a task
// that is only text (ChangedTasks).
func sameBesideText(a, b Task) bool {
	return sameBesideSteps(a, b) && slices.Equal(a.Steps, b.Steps)
}

// sameBesideSteps says whether two tasks of one id say the same thing but for their text and their
// steps: the same `needs`, `owner`, `issue` and `merges`, the same task they are a part of, and the
// same parent (sameParent). Every `needs` word is compared, each where FromBlocks put it: a task it
// names (Needs), an element it names (ElementNeeds), a reference into another issue
// (OutsideIssue), and a word that names none of these (Unresolved). register_plan's Validate
// refuses a version that holds a word of the last three before the workflow compares it, and a
// held plan, whose needs are read from stored rows and whose part, parent and owner alone from the
// blocks of its version (the workflow's heldPlan), holds none, so in Legion the three compare empty
// with empty; a caller of RunningChange on two versions FromBlocks read sees all four.
func sameBesideSteps(a, b Task) bool {
	return a.PartOf == b.PartOf && sameParent(a.ParentRef, b.ParentRef) && a.IssueRef == b.IssueRef && a.Owner == b.Owner && a.Merges == b.Merges &&
		slices.Equal(a.Needs, b.Needs) && slices.Equal(a.ElementNeeds, b.ElementNeeds) &&
		slices.Equal(a.OutsideIssue, b.OutsideIssue) && slices.Equal(a.Unresolved, b.Unresolved)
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

// RunningChange is the refusal of next's change of task, a task of held that has started and
// stands at its step at (1 for its first; 0 where it stands at no step, past its steps at its
// retro or its merge): nil where next keeps the rest of the task's block (sameBesideSteps), keeps
// each step before at and each role those steps name (sameRoles), and names at at a role that runs
// as the phase the role held there runs as (RunsAs), and RunningTaskChanged where next removes the
// task or changes any other part of it that Legion carries out. So a later version may change the
// task's text, each of its steps after at, and who runs the next attempt of its step at at, after
// a return: that step's role, its agent and its role's model (design row 2,
// dispatch://INFRA-3570/artifact/design-2026-12-15-md, R16). The attempt that runs is never
// interrupted: its phase stays, the version starts and stops nothing of it, and its completion is
// taken as the attempt it is. A task at no step keeps every step, since each has started. A change
// of `serves`, or of `size`, the task's authored estimate and document metadata rather than task
// data Legion runs, is no change of the task at all (ChangedTasks).
func RunningChange(held, next Plan, task string, at int) *Refusal {
	i := slices.IndexFunc(held.Tasks, func(t Task) bool { return t.ID == task })
	j := slices.IndexFunc(next.Tasks, func(t Task) bool { return t.ID == task })
	if i >= 0 && j >= 0 && sameBesideSteps(held.Tasks[i], next.Tasks[j]) && keepsStarted(held, next, held.Tasks[i], next.Tasks[j], at) {
		return nil
	}
	refusal := RunningTaskChanged(task)
	return &refusal
}

// keepsStarted says whether next's steps of a task, was in held and now in next, keep what the task
// started, standing at its step at (RunningChange): every step before at as it was, with each role
// those steps name the same (sameRoles), and at at a step whose role runs as the role held there
// runs as. At no step (at 0) every step and role stays. Steps next keeps as they were keep what
// started where the roles of the steps before at stay: so a task of the project's default steps,
// whose block names no step in either version, keeps its steps wherever it stands.
func keepsStarted(held, next Plan, was, now Task, at int) bool {
	kept := len(was.Steps)
	if at > 0 {
		kept = min(at-1, kept)
	}
	if slices.Equal(was.Steps, now.Steps) {
		return sameRoles(Task{Steps: was.Steps[:kept]}, rolesByName(held), rolesByName(next))
	}
	if kept > len(now.Steps) || !slices.Equal(was.Steps[:kept], now.Steps[:kept]) ||
		!sameRoles(Task{Steps: was.Steps[:kept]}, rolesByName(held), rolesByName(next)) {
		return false
	}
	if at <= 0 {
		return len(was.Steps) == len(now.Steps)
	}
	return at <= len(was.Steps) && at <= len(now.Steps) && RunsAs(was.Steps[at-1].Role) == RunsAs(now.Steps[at-1].Role)
}

// StepsChange says whether next writes the steps of task anew over held: it names other steps for
// the task, or defines otherwise a role one of its steps names (sameRoles), whose type each stored
// step carries. A task RunningChange takes is written anew where it is so (the workflow's
// givenVersion.reassigned) and keeps its stored steps where it is not.
func StepsChange(held, next Plan, task string) bool {
	i := slices.IndexFunc(held.Tasks, func(t Task) bool { return t.ID == task })
	j := slices.IndexFunc(next.Tasks, func(t Task) bool { return t.ID == task })
	if i < 0 || j < 0 {
		return i != j
	}
	return !slices.Equal(held.Tasks[i].Steps, next.Tasks[j].Steps) || !sameRoles(held.Tasks[i], rolesByName(held), rolesByName(next))
}

// RunningTaskChanged is the reason a later version of the plan is refused when it removes task,
// which is running, or changes more of it than RunningChange takes: it names the task and says that
// it runs, so a later version can change only its text, its steps that have not started and who
// runs its running step's next attempt.
func RunningTaskChanged(task string) Refusal {
	return Refusal{Task: task, Reason: fmt.Sprintf("task %s is running, so a later version can change only its text, its steps that have not started, "+
		"and who runs its running step's next attempt in the same phase.", task)}
}

// sameRoles says whether each role a step of t names is the same in both versions: defined by
// neither, or by both with one type, one model and one prompt. ChangedTasks and RunningChange ask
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
