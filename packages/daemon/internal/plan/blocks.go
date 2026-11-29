package plan

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/steprecord"
)

// The two types of block a plan holds. Every other block of the document is its prose.
// RoleBlockType is no type of Dispatch's block schema yet: the release that lets an owner define
// a role adds it there under this name, with the role's name as the block's id.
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
// other block is skipped. document is the document reference before its `#b-`, as ParentOf takes
// it. A `parent` determines where a block stands and can place it under a block of this document
// alone. FromTree instead reads placement from Dispatch's tree. Places classifies each task
// block as a task at the top, a part of a task with that task in its PartOf, or an element of a
// task. An element is kept in Elements for Validate, not in Tasks. Each task keeps its written
// `parent` whole in ParentRef. A task block whose parent is an id that no block of blocks holds
// stands at the top with that id in Task.MissingParent, which Validate refuses. A `needs` word
// that names an element of document moves to Task.ElementNeeds (elementNeeds), and each other
// need is the id of the task it names (resolveNeeds), so no plan holds a need of a task as a word.
// A document with no task block is read as a plan with no task, which Validate refuses. It answers
// an error only for a block it cannot read at all: a task or a role with no id, one id on two such
// blocks, a task block whose id is outside Dispatch's task form (steprecord.TaskIDHolds), whose
// steps Dispatch could never record, whose `parent` is not one reference or names a block of
// document by an id that does not decode (ParentOf), or whose `steps` is outside the grammar
// (ParseSteps), and task blocks whose parents make a cycle (Places); the error names the block,
// its id or word quoted (quoted). blocks is not changed.
func FromBlocks(artifactID, document string, version int, blocks []Block) (Plan, error) {
	held := make(map[string]bool, len(blocks))
	for _, block := range blocks {
		held[block.ID] = true
	}
	return readPlan(Plan{ArtifactID: artifactID, Version: version}, blocks, func(i int) (under, missing string, err error) {
		parent, err := ParentOf(blocks[i].Attributes["parent"], document)
		if parent != "" && !held[parent] {
			missing = parent
		}
		return parent, missing, err
	}, func(word string) string { return idInDocument(word, document) })
}

// BlockAt identifies a block by its document reference or room key and its id within it.
type BlockAt struct{ Document, ID string }

// TreeBlock is one task or role block of the plan of an issue's tree at a version.
type TreeBlock struct {
	Block
	// Document is the block's document reference or room key before the `#b-`.
	Document string
	// Under is the id of the block it stands directly under in Tree.Blocks, or empty when none.
	Under string
	// TupleNeeds are targets of needs relations, in the order Dispatch answers them.
	TupleNeeds []TreeNeed
}

// TreeNeed identifies a tuple target by its store key and, if known, its block address.
type TreeNeed struct {
	At            BlockAt
	Kind, StoreID string
}

// Tree is the plan of an issue's tree at one version.
type Tree struct {
	Blocks []TreeBlock       // Blocks are its plan task and role blocks in the tree's order.
	Held   map[BlockAt]bool  // Held names the plan blocks and the block nodes they stand under.
	Room   map[string]string // Room maps references to room documents to the room key.
}

// FromTree reads a version of the plan from Dispatch's tree. It places blocks by their tree
// parents. It checks a written parent only if it names a block of document, the given plan
// document. The tree must hold that block as a plan block or a node a plan block stands under.
// Written and tuple needs resolve in the tree's document and room namespaces. FromTree otherwise
// reads blocks as FromBlocks does, without changing the input.
func FromTree(artifactID, document string, version int, tree Tree) (Plan, error) {
	blocks := make([]Block, len(tree.Blocks))
	documents := make(map[string]string, len(tree.Blocks))
	hasTupleNeeds := false
	for i, block := range tree.Blocks {
		blocks[i] = block.Block
		documents[block.ID] = block.Document
		hasTupleNeeds = hasTupleNeeds || len(block.TupleNeeds) != 0
	}
	parentDocument := tree.roomDocument(document)
	p, err := readPlan(Plan{ArtifactID: artifactID, Version: version, Tree: true}, blocks, func(i int) (under, missing string, err error) {
		block := tree.Blocks[i]
		id, err := ParentOf(block.Attributes["parent"], document)
		if err != nil {
			return "", "", err
		}
		if id != "" && !tree.Held[BlockAt{Document: parentDocument, ID: id}] {
			missing = id
		}
		return block.Under, missing, nil
	}, func(word string) string {
		at := tree.NeedAt(word, documents)
		if documents[at.ID] != at.Document {
			return ""
		}
		return at.ID
	})
	if err == nil && hasTupleNeeds {
		issue, _, _ := strings.Cut(strings.TrimPrefix(document, "dispatch://"), "/")
		tree.addTupleNeeds(&p, documents, issue)
	}
	return p, err
}

// addTupleNeeds appends tuple targets after the written needs of each task without repeating
// a block address. Out-of-plan targets retain their whole store reference for validation.
func (tree Tree) addTupleNeeds(p *Plan, documents map[string]string, issue string) {
	tasks := make(map[string]*Task, len(p.Tasks))
	for i := range p.Tasks {
		task := &p.Tasks[i]
		tasks[task.ID] = task
	}
	elements := make(map[string]bool, len(p.Elements))
	for _, element := range p.Elements {
		elements[element.ID] = true
	}
	for _, block := range tree.Blocks {
		task := tasks[block.ID]
		if task == nil || len(block.TupleNeeds) == 0 {
			continue
		}
		seenBlocks := make(map[BlockAt]bool)
		seenEnds := make(map[[2]string]bool)
		var writtenExternal map[externalNeed]bool
		for _, id := range task.Needs {
			seenBlocks[BlockAt{Document: documents[id], ID: id}] = true
		}
		for _, word := range task.ElementNeeds {
			if at := tree.NeedAt(word, documents); at.ID != "" {
				seenBlocks[at] = true
			}
		}
		for _, word := range task.Unresolved {
			at := tree.NeedAt(word, documents)
			if at.ID != "" {
				seenBlocks[at] = true
			}
			if external, ok := externalWrittenNeed(word, at, issue); ok {
				if writtenExternal == nil {
					writtenExternal = make(map[externalNeed]bool)
				}
				writtenExternal[external] = true
			}
		}
		for _, target := range block.TupleNeeds {
			at := target.At
			end := [2]string{target.Kind, target.StoreID}
			if seenEnds[end] || seenBlocks[at] {
				continue
			}
			if at.ID != "" {
				seenBlocks[at] = true
				if documents[at.ID] == at.Document {
					switch {
					case tasks[at.ID] != nil:
						task.Needs = append(task.Needs, at.ID)
						continue
					case elements[at.ID]:
						task.ElementNeeds = append(task.ElementNeeds, at.ID)
						continue
					}
				}
			} else if len(writtenExternal) != 0 {
				if external, ok := target.externalNeed(issue); ok && writtenExternal[external] {
					continue
				}
			}
			seenEnds[end] = true
			task.Unresolved = append(task.Unresolved, target.Kind+":"+target.StoreID)
		}
	}
}

// externalNeed identifies another issue, or a block of that issue by id without its document slug.
// A foreign block's written document can differ from its store slug, for example plan-md and tree.
type externalNeed struct{ issue, block string }

func externalWrittenNeed(word string, at BlockAt, localIssue string) (externalNeed, bool) {
	ref, ok := strings.CutPrefix(word, "dispatch://")
	if !ok {
		return externalNeed{}, false
	}
	if at.Document == "" {
		return externalNeed{issue: ref}, ref != "" && ref != localIssue && !strings.ContainsAny(ref, "/#")
	}
	doc, ok := strings.CutPrefix(at.Document, "dispatch://")
	if !ok || at.ID == "" {
		return externalNeed{}, false
	}
	issue, path, _ := strings.Cut(doc, "/")
	if issue == "" || issue == localIssue {
		return externalNeed{}, false
	}
	slug, artifact := strings.CutPrefix(path, "artifact/")
	if path != "spec" && path != "tree" && (!artifact || slug == "" || strings.Contains(slug, "/")) {
		return externalNeed{}, false
	}
	return externalNeed{issue: issue, block: at.ID}, true
}

func (target TreeNeed) externalNeed(localIssue string) (externalNeed, bool) {
	switch target.Kind {
	case "issue":
		return externalNeed{issue: target.StoreID}, target.StoreID != "" && target.StoreID != localIssue
	case "block":
		address, block, _ := strings.Cut(target.StoreID, "#")
		issue, slug, _ := strings.Cut(address, "/")
		return externalNeed{issue: issue, block: block}, issue != "" && issue != localIssue && slug != "" && block != ""
	default:
		return externalNeed{}, false
	}
}

// readPlan reads the task and role blocks and places each task block. parent gives the block it
// stands under and the missing parent, if any. resolve supplies the id a needs word names.
func readPlan(p Plan, blocks []Block, parent func(i int) (under, missing string, err error), resolve func(word string) string) (Plan, error) {
	typeOf := map[string]string{}
	parents := map[string]string{}
	var taskBlocks []int
	var read []Task
	for i, block := range blocks {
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
			p.RoleBlocks = append(p.RoleBlocks, block.ID)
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
		under, missing, err := parent(i)
		if err != nil {
			return Plan{}, fmt.Errorf("task block %s: %w", block.ID, err)
		}
		if under != "" {
			parents[block.ID] = under
		}
		task, err := taskOf(block)
		if err != nil {
			return Plan{}, err
		}
		task.MissingParent = missing
		taskBlocks, read = append(taskBlocks, i), append(read, task)
	}
	places, err := Places(blocks, parents)
	if err != nil {
		return Plan{}, err
	}
	for i, task := range read {
		place := places[task.ID]
		if place.Kind == PlaceElement {
			p.Elements = append(p.Elements, elementOf(blocks[taskBlocks[i]], task, place, parents[task.ID]))
			continue
		}
		task.PartOf = place.Task
		p.Tasks = append(p.Tasks, task)
	}
	return resolveNeeds(elementNeeds(p, resolve), resolve), nil
}

// taskOf is one `plan_task` block as a task, before Places says where it stands. `needs` is its
// words, each kept whole; `parent` is kept whole as ParentRef; `merges` is read by its presence,
// and only the word false says the task does not merge.
func taskOf(block Block) (Task, error) {
	attributes := block.Attributes
	task := Task{ID: block.ID, Owner: attributes["owner"], ParentRef: strings.TrimSpace(attributes["parent"]), Text: block.Text}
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
// each one, `steps` with a step, `owner` with a role and `merges` by its presence.
func elementOf(block Block, task Task, place Place, under string) Element {
	element := Element{ID: task.ID, Of: place.Task, Under: under}
	if task.NamesSteps() {
		element.Names = append(element.Names, "steps")
	}
	if task.Owner != "" {
		element.Names = append(element.Names, "owner")
	}
	if _, merges := block.Attributes["merges"]; merges {
		element.Names = append(element.Names, "merges")
	}
	return element
}

// elementNeeds is p with each task's `needs` words that name an element of p (Plan.Elements)
// moved to Task.ElementNeeds in the block's order, each once. A word names an element where it
// resolves to an element's id. Every other word stays whole in Task.Needs, in its order, for
// resolveNeeds. Validate refuses each word it moves because Legion does not carry out an element.
// A set of moved words keeps the read linear in the words of a block, where a scan of the moved
// list for each word would be quadratic.
func elementNeeds(p Plan, resolve func(string) string) Plan {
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
			case !elements[resolve(word)]:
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

// resolveNeeds is p with each task's Needs as task ids, as resolve reads each word's id. The ids
// keep the order the block writes the words in, and a task a block names twice is needed once. A
// word that names no task of p stays in Task.Unresolved, once however often the block writes it,
// and Validate refuses it. It reads the words elementNeeds left, so a word that names an element
// is never one of them.
func resolveNeeds(p Plan, resolve func(string) string) Plan {
	ids := make(map[string]bool, len(p.Tasks))
	for _, task := range p.Tasks {
		ids[task.ID] = true
	}
	tasks := make([]Task, len(p.Tasks))
	for i, task := range p.Tasks {
		task.Needs, task.Unresolved = resolved(task.Needs, ids, resolve)
		tasks[i] = task
	}
	p.Tasks = tasks
	return p
}

// idInDocument gives the id of the block of document that word names.
// A Dispatch reference must name that document. Other words name an id in it.
func idInDocument(word, document string) string {
	ref, id := splitBlockWord(word)
	if strings.HasPrefix(word, "dispatch://") && (ref == "" || ref != document) {
		return ""
	}
	return id
}

// resolved is one task's `needs` words as the ids of the tasks of ids they name, as resolve reads
// them, and the words that name none, each kept once in the block's order. It looks up each
// word in a set of what is kept already, so the read takes time linear in the words,
// where a scan of the kept list for each word would be quadratic in the words of one block, and
// one `needs` attribute within Dispatch's document limit holds hundreds of thousands of words.
// TestEachNeedOfAPlanIsReadInLinearTime holds the read to its thread's CPU time, since no count
// kept here would see a scan.
func resolved(words []string, ids map[string]bool, resolve func(string) string) (needs, unresolved []string) {
	if len(words) == 0 {
		return nil, nil
	}
	needed, left := map[string]bool{}, map[string]bool{}
	for _, word := range words {
		id := resolve(word)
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
	return needs, unresolved
}

// pin is the `@v<N>` that pins a reference to version N, as Dispatch reads one.
var pin = regexp.MustCompile(`^v[1-9][0-9]*$`)

// splitBlockWord reads the document before the first `#b-` and the id after the last.
// Without a fragment, the word is a bare id. A malformed final fragment gives an empty id.
func splitBlockWord(word string) (document, id string) {
	document, fragment, ok := strings.Cut(word, "#b-")
	if !ok {
		return "", word
	}
	if at := strings.LastIndex(fragment, "#b-"); at >= 0 {
		fragment = fragment[at+len("#b-"):]
	}
	return document, fragmentID(fragment)
}

// neededID gives the id of an already resolved needs word, for element diagnostics.
func neededID(word string) string {
	_, id := splitBlockWord(word)
	return id
}

// NeedAt reads the block a needs word names. A Dispatch reference can name a document or room
// block. Other words use the document or room of the plan block with that id, if any.
func (tree Tree) NeedAt(word string, documents map[string]string) BlockAt {
	document, id := splitBlockWord(word)
	if !strings.HasPrefix(word, "dispatch://") {
		return BlockAt{Document: documents[id], ID: id}
	}
	if document == "" {
		return BlockAt{}
	}
	return BlockAt{Document: tree.roomDocument(document), ID: id}
}

func (tree Tree) roomDocument(document string) string {
	if room := tree.Room[document]; room != "" {
		return room
	}
	return document
}

// fragmentID decodes the id following a reference's `#b-` and checks any version pin.
func fragmentID(encoded string) string {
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
// task whose block says anything else (its steps, its text, `needs`, `owner`, `merges`, the block
// its `parent` names, or the task it is a part of, which its `parent` gives), each task held has and
// next does not, and each task next adds. A change of the prose outside the task blocks changes no
// task, and neither does a change of `serves`, which says what a task is for and nothing Legion
// carries out, nor a change of an element, which is no task (Places), nor a pin added to or taken
// from the same parent (sameParent). The answer is never nil.
//
// It compares the tasks as the blocks write them, so a held plan is read from the blocks of the
// version that was given, not from the steps a task runs (a task with no steps runs the project's
// defaults, and its block still names none).
func ChangedTasks(held, next Plan) []string {
	before := make(map[string]Task, len(held.Tasks))
	for _, task := range held.Tasks {
		before[task.ID] = task
	}
	after := make(map[string]bool, len(next.Tasks))
	changed := []string{}
	for _, task := range next.Tasks {
		after[task.ID] = true
		if was, ok := before[task.ID]; !ok || !sameBlock(was, task) {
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

// sameBlock says whether two tasks of one id say the same thing: their needs are compared as the
// tasks they name. Neither side holds a word that names no task: the held plan is read from stored
// rows, and a later version passed Validate, which refuses each such word.
func sameBlock(a, b Task) bool {
	return a.Text == b.Text && sameBesideText(a, b)
}

// sameBesideText says whether two tasks of one id say the same thing but for their text: the same
// steps, `needs`, `owner` and `merges`, the same task they are a part of, and the same parent
// (sameParent). It is the one rule of a change that is only text: the change a running task takes
// (RunningChange). Every `needs` word is compared, each where FromBlocks put it: a task it names
// (Needs), an element it names (ElementNeeds), and a word that names neither (Unresolved).
// register_plan's Validate refuses a version that holds a word of the last two before the workflow
// compares it, and a held plan, read from stored rows, holds neither, so in Legion the two compare
// empty with empty; a caller of RunningChange on two versions FromBlocks read sees all three.
func sameBesideText(a, b Task) bool {
	return a.PartOf == b.PartOf && sameParent(a.ParentRef, b.ParentRef) && a.Owner == b.Owner && a.Merges == b.Merges &&
		slices.Equal(a.Needs, b.Needs) && slices.Equal(a.ElementNeeds, b.ElementNeeds) &&
		slices.Equal(a.Unresolved, b.Unresolved) && slices.Equal(a.Steps, b.Steps)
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
// keeps the task's block but for its text (sameBesideText), which a running task takes, and
// RunningTaskChanged where next removes it or changes any other part of its block. A change of
// `serves` is no change of the task at all (ChangedTasks). The task's agent works on the steps,
// and the text says what each step must do: a later text reaches the later starts of the task, and
// leaves the work of the running step as it is.
func RunningChange(held, next Plan, task string) *Refusal {
	at := slices.IndexFunc(held.Tasks, func(t Task) bool { return t.ID == task })
	to := slices.IndexFunc(next.Tasks, func(t Task) bool { return t.ID == task })
	if at >= 0 && to >= 0 && sameBesideText(held.Tasks[at], next.Tasks[to]) {
		return nil
	}
	refusal := RunningTaskChanged(task)
	return &refusal
}

// RunningTaskChanged is the reason a later version of the plan is refused when it removes task,
// which is running, or changes more of it than its text (RunningChange): it names the task, says
// that it runs, and says that the owner stops it first.
func RunningTaskChanged(task string) Refusal {
	return Refusal{Task: task, Reason: fmt.Sprintf("task %s is running, so a later version can change only its text. "+
		"Stop it with stop_task before you change any other part of it or remove it.", task)}
}
