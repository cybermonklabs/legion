package plan

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
)

// AttestingStep says whether a step whose role does work of the type typ attests implementation
// work (R24 of the root): a step of the type testing or review, but a step of acceptance and a step
// of the key owner. The owner's acceptance is the sign-off, which starts its task's merge once each
// step that attests the task passed, so it must not wait for itself. It is the one rule of a step
// that attests: the record reads it of a stored step (record.AttestingStep), and Refusals of each
// step a version runs.
func AttestingStep(s Step, typ Type) bool {
	return s.Role != "acceptance" && !(Agent{Key: s.Key}).Owner() && (typ == TypeTesting || typ == TypeReview)
}

// Needing is a plan as the rule of what a step attests reads it (Attested): the tasks a task needs,
// by id, none for a task the plan does not hold; and whether a task implements, has a step of the
// type implementation, false for a task the plan does not hold. The record reads it of its stored
// rows (record.StoredPlan).
type Needing interface {
	NeedsOf(task string) []string
	Implements(task string) bool
}

// ImplementationsReached is the set of tasks that implement that roots resolve to, in one walk with
// one set of the tasks it visited: a root that implements is itself, and one that does not is what
// its own needs resolve to, through each task that does not implement. A root the plan does not
// hold resolves to nothing. The walk keeps its own stack, so a chain of tasks costs no call stack.
// The record reads it of one stored task at a time; Refusals resolves every task of a version at
// once by the same rule (targetsOf).
func ImplementationsReached(p Needing, roots []string) map[string]bool {
	inputs, visited := map[string]bool{}, map[string]bool{}
	stack := slices.Clone(roots)
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if visited[id] {
			continue
		}
		visited[id] = true
		if p.Implements(id) {
			inputs[id] = true
			continue
		}
		stack = append(stack, p.NeedsOf(id)...)
	}
	return inputs
}

// Attested is the tasks that the steps of task that attest (AttestingStep) attest, by id (R24 of
// the root): task itself where it implements, whatever its block names in `attests`; else the tasks
// that implement its needs resolve to (ImplementationsReached), narrowed, where its block names
// `attests`, to those that the tasks it names resolve to, so a named task that implements stands
// for itself and one that does not for what its own needs resolve to. It is the one rule of what a
// step attests: the record reads it of a stored task (record.StoredPlan.AttestedInputs), and
// Refusals reads it of each task of a version, resolved for the whole version at once
// (targets.attested). A task whose block names neither steps nor a sub-owner runs the project's
// default steps, which the configuration loader holds to these same checks (config's
// readDefaultSteps), so it implements and attests itself.
func Attested(p Needing, task string, attests []string) map[string]bool {
	if p.Implements(task) {
		return map[string]bool{task: true}
	}
	inputs := ImplementationsReached(p, p.NeedsOf(task))
	if len(attests) > 0 {
		selected := ImplementationsReached(p, attests)
		maps.DeleteFunc(inputs, func(id string, _ bool) bool { return !selected[id] })
	}
	return inputs
}

// tasksNeeding is a version's tasks as the refusals of R24 read them: the place of each task by
// its id (taskNeeds), and whether each implements, by the types of the steps it runs (runOf).
type tasksNeeding struct {
	at         map[string]int
	implements []bool
}

// targets is what the tasks of a version resolve to, the tasks that implement whose work their
// steps that attest read (Attested), resolved for the whole version at once. Attested walks a
// task's needs through each task with no step of the type implementation (ImplementationsReached),
// and a walk from each task of a chain of such tasks would walk the chain again for each of them,
// quadratic in the chain. So targets resolves each strongly connected component (components) of
// the graph in which a task with no step of the type implementation leads to each task it needs,
// and a task that implements to none (edges), once, in the order Tarjan's algorithm closes them,
// which is each component after every component its tasks lead to (members): a component resolves
// to each task that implements that its tasks need, and to what each other component they need
// resolves to. A set of tasks that need each other, which Validate refuses (cycles), resolves as
// one, the walk's answer for each of them. Each component holds the id of its list (list, -1 for
// none) and the list itself (resolved, sorted by place). A union's operands are the lists its
// tasks' needs resolve to, each read once, and the tasks that implement they need: a union whose
// operands equal an earlier one's takes that one's list, and a union whose longest list holds
// every other operand shares that list, so a list is kept anew only for a set of operands no
// earlier union had and whose union is larger than each list it reads. The lists kept are then
// those of genuinely distinct operand sets; the memory kept is the sum of the lengths of those
// lists and of the keys that name their operands, so unions that differ and each grow, such as a
// chain of tasks each needing one more task that implements, keep a list of each length.
type targets struct {
	needing   tasksNeeding
	edges     [][]int
	component []int
	members   [][]int
	list      []int
	resolved  [][]int
}

// targetsOf is targets of the tasks needing reads, needs being the place of each task each needs
// (taskNeeds). A component's union reads each list it unites once, whichever of its tasks need it,
// and looks up its operands (unionKey) among the unions before it: an equal set of operands takes
// that union's list with no search or merge; else it shares the longest list where that holds
// each other list and each task that implements its tasks need, which one search of the longest
// for each of theirs says, and else merges them into a list of its own, larger than each.
func targetsOf(needing tasksNeeding, needs [][]int) *targets {
	r := &targets{needing: needing, edges: make([][]int, len(needs))}
	for i := range needs {
		if !needing.implements[i] {
			r.edges[i] = needs[i]
		}
	}
	var count int
	r.component, count = components(r.edges)
	r.members = make([][]int, count)
	for i, c := range r.component {
		r.members[c] = append(r.members[c], i)
	}
	r.list, r.resolved = make([]int, count), make([][]int, count)
	// lists is each list kept, by id; took is, by list id, 1 + the last component that read it
	// among the lists it unites, so each component reads each list once; unions is, by the
	// operands of a union (unionKey), the id of the list it took.
	var lists [][]int
	var took, parents, own, merged []int
	var key []byte
	unions := map[string]int{}
	for c, tasks := range r.members {
		r.list[c] = -1
		parents, own = parents[:0], own[:0]
		for _, i := range tasks {
			for _, k := range r.edges[i] {
				switch d := r.component[k]; {
				case d == c:
				case needing.implements[k]:
					own = append(own, k)
				case r.list[d] >= 0 && took[r.list[d]] != c+1:
					took[r.list[d]] = c + 1
					parents = append(parents, r.list[d])
				}
			}
		}
		if len(parents) == 0 && len(own) == 0 {
			continue
		}
		slices.Sort(parents)
		slices.Sort(own)
		own = slices.Compact(own)
		key = unionKey(key[:0], parents, own)
		if id, ok := unions[string(key)]; ok {
			r.list[c], r.resolved[c] = id, lists[id]
			continue
		}
		longest := -1
		for _, id := range parents {
			if longest < 0 || len(lists[id]) > len(lists[longest]) {
				longest = id
			}
		}
		if longest >= 0 && holdsAll(lists[longest], own) &&
			!slices.ContainsFunc(parents, func(id int) bool { return id != longest && !holdsAll(lists[longest], lists[id]) }) {
			r.list[c] = longest
		} else {
			merged = append(merged[:0], own...)
			for _, id := range parents {
				merged = append(merged, lists[id]...)
			}
			slices.Sort(merged)
			lists, took = append(lists, slices.Clone(slices.Compact(merged))), append(took, 0)
			r.list[c] = len(lists) - 1
		}
		unions[string(key)] = r.list[c]
		r.resolved[c] = lists[r.list[c]]
	}
	return r
}

// unionKey appends to key the operands of one union: the ids of the lists it reads and the tasks
// that implement it holds, each sorted and each once, so two unions of the same operands have one
// key.
func unionKey(key []byte, parents, own []int) []byte {
	for _, id := range parents {
		key = append(strconv.AppendInt(key, int64(id), 10), ',')
	}
	key = append(key, '|')
	for _, task := range own {
		key = append(strconv.AppendInt(key, int64(task), 10), ',')
	}
	return key
}

// holdsAll says whether list, sorted, holds each of tasks, by one search of list for each.
func holdsAll(list, tasks []int) bool {
	return !slices.ContainsFunc(tasks, func(task int) bool {
		_, found := slices.BinarySearch(list, task)
		return !found
	})
}

// attested is Attested of task i, by place, in the plan's order: i itself where it implements;
// else what its component resolves to, narrowed, where attests names tasks, to what they resolve
// to, a named task that implements standing for itself. Each list a word names is read once, and
// of it and the task's own list the shorter is searched for in the longer, so the work is the
// fewer of the two for each list. Where attests names none the answer is r's own list, which the
// caller does not change.
func (r *targets) attested(i int, attests []string) []int {
	if r.needing.implements[i] {
		return []int{i}
	}
	inputs := r.resolved[r.component[i]]
	if len(attests) == 0 {
		return inputs
	}
	var kept []int
	read := map[int]bool{}
	for _, id := range attests {
		a, ok := r.needing.at[id]
		switch {
		case !ok:
		case r.needing.implements[a]:
			if holdsAll(inputs, []int{a}) {
				kept = append(kept, a)
			}
		case r.list[r.component[a]] >= 0 && !read[r.list[r.component[a]]]:
			read[r.list[r.component[a]]] = true
			shorter, longer := r.resolved[r.component[a]], inputs
			if len(longer) < len(shorter) {
				shorter, longer = longer, shorter
			}
			for _, u := range shorter {
				if holdsAll(longer, []int{u}) {
					kept = append(kept, u)
				}
			}
		}
	}
	slices.Sort(kept)
	return slices.Compact(kept)
}

// spread adds to leads, by component of graph (component, members, in the order Tarjan's algorithm
// closes them, components), the bits of each component that a task of it leads to, which that
// order has already given every bit of each component it leads to in turn: so a component holds
// each bit of every component it leads to, directly or through others, in one pass over the tasks
// and their edges. Each bit stands for one task asked about, set first on its own component, so a
// component holds the bit of each task asked about that it holds or leads to.
func spread(graph [][]int, component []int, members [][]int, leads []uint64) {
	for c, tasks := range members {
		for _, i := range tasks {
			for _, k := range graph[i] {
				if d := component[k]; d != c {
					leads[c] |= leads[d]
				}
			}
		}
	}
}

// RunStep is a step as its task runs it, with the type of its role: the type the stored row holds
// where a task keeps its stored steps, and the type the engine's deployment gives its role where a
// version writes the step anew (Standing.Runs).
type RunStep struct {
	Step
	Type Type
}

// runOf is the steps task runs in d, by runs, the steps each task of the version runs as the
// caller stores them (Standing.Runs): its runs there, and else the steps its block names, each
// with the type d gives its role; none for a block that names no steps.
func runOf(task Task, d Deployment, runs map[string][]RunStep) []RunStep {
	if run, ok := runs[task.ID]; ok {
		return run
	}
	run := make([]RunStep, len(task.Steps))
	for k, step := range task.Steps {
		run[k] = RunStep{Step: step, Type: d.Roles[step.Role].Type}
	}
	return run
}

// attestations is a version as the refusals that R24 of the root brings read it, each task by its
// place in the version's tasks: whether it implements (needing), the places of the tasks it needs
// that the version holds (taskNeeds), the steps it runs (runOf), the places from 1 of those steps
// that attest (AttestingStep), what the version's tasks resolve to (targets), the places of the
// tasks those steps attest (targets.attested), in the plan's order, none for a task with no step
// that attests, the keys of its steps of the type implementation, sorted, each once, and whether it
// merges by itself (Merging). A task that runs the project's default steps, where the caller holds
// none of its steps (unheldDefaults), runs no step here: it implements, and has the one place 0
// that attests, for its default steps read as one step that attests that task itself, with no
// key.
type attestations struct {
	tasks              []Task
	needing            tasksNeeding
	needs              [][]int
	runs               [][]RunStep
	attesting          [][]int
	targets            *targets
	attested           [][]int
	implementationKeys [][]string
	merges             []bool
}

// attestationsOf is p as its refusals of R24 read it in d (attestations), each task running the
// steps runs holds for it (runOf). It resolves what each task's steps attest once for the whole
// version (targetsOf).
func attestationsOf(p Plan, d Deployment, runs map[string][]RunStep) *attestations {
	at, needs := taskNeeds(p.Tasks)
	x := &attestations{
		tasks:              p.Tasks,
		needs:              needs,
		runs:               make([][]RunStep, len(p.Tasks)),
		attesting:          make([][]int, len(p.Tasks)),
		attested:           make([][]int, len(p.Tasks)),
		implementationKeys: make([][]string, len(p.Tasks)),
		merges:             make([]bool, len(p.Tasks)),
	}
	implements := make([]bool, len(p.Tasks))
	for i, task := range p.Tasks {
		x.runs[i] = runOf(task, d, runs)
		implements[i] = x.unheldDefaults(i) || slices.ContainsFunc(x.runs[i], func(s RunStep) bool { return s.Type == TypeImplementation })
	}
	x.needing = tasksNeeding{at: at, implements: implements}
	for _, id := range Merging(p.Tasks) {
		x.merges[at[id]] = true
	}
	x.targets = targetsOf(x.needing, needs)
	for i, task := range p.Tasks {
		if x.unheldDefaults(i) {
			x.attesting[i] = []int{0}
		}
		for k, step := range x.runs[i] {
			if AttestingStep(step.Step, step.Type) {
				x.attesting[i] = append(x.attesting[i], k+1)
			}
			if step.Type == TypeImplementation && step.Key != "" {
				x.implementationKeys[i] = append(x.implementationKeys[i], step.Key)
			}
		}
		slices.Sort(x.implementationKeys[i])
		x.implementationKeys[i] = slices.Compact(x.implementationKeys[i])
		if len(x.attesting[i]) > 0 {
			x.attested[i] = x.targets.attested(i, task.Attests)
		}
	}
	return x
}

// unheldDefaults says whether task i of x runs the project's default steps where the caller holds
// none of its steps (attestationsOf): it runs no step x holds, and names no sub-owner, whose task
// runs no steps.
func (x *attestations) unheldDefaults(i int) bool {
	return len(x.runs[i]) == 0 && x.tasks[i].Owner == ""
}

// attests says whether the steps of task t attest task u, each by its place.
func (x *attestations) attests(t, u int) bool {
	_, found := slices.BinarySearch(x.attested[t], u)
	return found
}

// stepWord is step place, from 1, of task t as a reason names it: `step <place> of task <id>,
// <step>,`, the step quoted as the plan writes it.
func (x *attestations) stepWord(t, place int) string {
	return fmt.Sprintf("step %d of task %s, %s,", place, x.tasks[t].ID, quoted(x.runs[t][place-1].String()))
}

// attestationRefusals is each reason of the refusals that R24 of the root brings, of p given where s
// says, in d, and of the refusal of waits that form a cycle, each kind bounded as reasons bounds it:
// each `attests` task that its task does not reach through its needs (attestsReasons), each
// implementation task that no step attests (unattestedReasons), each step that attests work whose
// implementation step names its key (attesterKeyReasons), each step that attests a task that
// merges by itself while its task needs a task that waits for that merge (mergeWaitReasons), each
// step a later version adds that attests a task that is done (doneAttestedReasons), and each set of
// events that wait for each other (waitCycleReasons). Each task runs the steps s.Runs holds for it,
// the ones the caller stores (runOf), and the reach of `attests` reads the types of those steps.
// The third group of an experiment is outside the refusals R24 brings and the waits it brings
// (R4), so for s.OwnerAlone the reach of `attests`, which keeps a word Legion would never read, and
// the cycle, of the waits without those R24 brings, are judged alone. Each rule is one call here.
func attestationRefusals(p Plan, d Deployment, s Standing) []Refusal {
	var found reasons
	x := attestationsOf(p, d, s.Runs)
	attestsReasons(x, &found)
	if !s.OwnerAlone {
		unattestedReasons(x, &found)
		attesterKeyReasons(x, &found)
		mergeWaitReasons(x, &found)
		doneAttestedReasons(x, p.Version, s, &found)
	}
	waitCycleReasons(x, s.OwnerAlone, &found)
	return found.refusals()
}

// attestsReasons adds to found each task an `attests` word names (Task.Attests) that its task does
// not reach through its needs, directly or through tasks with no step of the type implementation,
// in the plan's order and each block's: its steps read the work of the tasks it needs alone, so
// such a word would be stored and never read. Whether a task implements reads the types of the
// steps it runs (runOf), the ones the write stores, so the reach is judged where those types are
// known: never before the fact, and never on a version that changes only the text of tasks that
// run, whose blocks, `attests` among them, equal those of the plan in force but for their text
// (sameBesideText), so the plan in force's reach was judged when it was taken; and no plan stored before
// this release holds `attests`. A task that implements its own work may name attests too: its
// steps attest that task itself whatever it names (Attested), as the record reads a stored task.
//
// Each task's needs are marked once, which answers a word that names a need. A word that names a
// task that implements, of a task that does not, is in the list the task resolves to (targets).
// Every other word is asked of a pass over the components of the walk's graph (spread), one for
// each 64 tasks asked about, one bit each: a task reaches the task asked about where a component
// it needs holds its bit. So the work is linear in the tasks, their needs and the words, and in one
// more pass over the tasks and their needs for each 64 tasks asked about, with memory linear in
// the plan.
func attestsReasons(x *attestations, found *reasons) {
	r := x.targets
	type asked struct{ task, word, target int }
	reached := make([][]bool, len(x.tasks))
	var queries []asked
	var askedOf []int
	ordinal := map[int]int{}
	needed := make([]int, len(x.tasks)) // 1 + the last task whose needs marked each task
	for i, task := range x.tasks {
		if len(task.Attests) == 0 {
			continue
		}
		reached[i] = make([]bool, len(task.Attests))
		for _, k := range x.needs[i] {
			needed[k] = i + 1
		}
		for w, id := range task.Attests {
			a, ok := x.needing.at[id]
			switch {
			case !ok:
			case needed[a] == i+1:
				reached[i][w] = true
			case x.needing.implements[a] && !x.needing.implements[i]:
				_, reached[i][w] = slices.BinarySearch(r.resolved[r.component[i]], a)
			default:
				if _, ok := ordinal[a]; !ok {
					ordinal[a] = len(askedOf)
					askedOf = append(askedOf, a)
				}
				queries = append(queries, asked{task: i, word: w, target: a})
			}
		}
	}
	if len(queries) > 0 {
		// byPass is the queries of each pass, in the order of their tasks.
		byPass := make([][]asked, (len(askedOf)+63)/64)
		for _, q := range queries {
			pass := ordinal[q.target] / 64
			byPass[pass] = append(byPass[pass], q)
		}
		leads := make([]uint64, len(r.members))
		for pass, batch := range byPass {
			clear(leads)
			for j, a := range askedOf[64*pass : min(64*pass+64, len(askedOf))] {
				leads[r.component[a]] |= 1 << j
			}
			spread(r.edges, r.component, r.members, leads)
			task, after := -1, uint64(0)
			for _, q := range batch {
				if q.task != task {
					task, after = q.task, 0
					for _, k := range x.needs[task] {
						after |= leads[r.component[k]]
					}
				}
				reached[q.task][q.word] = after&(1<<(ordinal[q.target]%64)) != 0
			}
		}
	}
	for i, task := range x.tasks {
		for w, id := range task.Attests {
			if reached[i][w] {
				continue
			}
			found.add(unreachedAttest, task.ID, func() string {
				return fmt.Sprintf("task %s attests task %s, which it does not need, directly or through tasks with no step of the type implementation, "+
					"so its steps read none of that work.", task.ID, id)
			})
		}
	}
}

// unattestedReasons adds to found each task of x that implements and that no step attests, in the
// plan's order: each implementation task needs a step that attests it (R24 of the root), a step of
// its own or of a task that needs it.
func unattestedReasons(x *attestations, found *reasons) {
	attested := make([]bool, len(x.tasks))
	for _, tasks := range x.attested {
		for _, u := range tasks {
			attested[u] = true
		}
	}
	for i, task := range x.tasks {
		if !x.needing.implements[i] || attested[i] {
			continue
		}
		found.add(unattestedTask, task.ID, func() string {
			return fmt.Sprintf("task %s has a step of the type implementation, and no step of the plan attests it: "+
				"each implementation task needs a step of the type testing or review that attests it, in its own steps or in a task that needs it.", task.ID)
		})
	}
}

// attesterKeyReasons adds to found each step that attests a task while it names the key of an
// implementation step of that task (R24 and R26 of the root), in the plan's order and each task's
// step order: the agent of that key made the work the step would attest. Each such step is refused,
// whatever other step attests the task. The keys a task's steps that attest name are read once for
// the task, sorted, and for each task they attest the fewer of those keys and that task's keys
// (attestations.implementationKeys) are each searched for in the other, so the work is linear in
// the tasks each task attests and, for each, the fewer of the two sets of keys.
func attesterKeyReasons(x *attestations, found *reasons) {
	var named []string
	for t, task := range x.tasks {
		named = named[:0]
		for _, place := range x.attesting[t] {
			if place > 0 && x.runs[t][place-1].Key != "" {
				named = append(named, x.runs[t][place-1].Key)
			}
		}
		if len(named) == 0 {
			continue
		}
		slices.Sort(named)
		named = slices.Compact(named)
		// made is, by key, the tasks the steps of t attest whose implementation step names it.
		made := map[string][]string{}
		for _, u := range x.attested[t] {
			fewer, more := named, x.implementationKeys[u]
			if len(more) < len(fewer) {
				fewer, more = more, fewer
			}
			for _, key := range fewer {
				if _, ok := slices.BinarySearch(more, key); ok {
					made[key] = append(made[key], x.tasks[u].ID)
				}
			}
		}
		for _, place := range x.attesting[t] {
			if place == 0 {
				continue
			}
			key := x.runs[t][place-1].Key
			if key == "" || len(made[key]) == 0 {
				continue
			}
			found.add(attesterKey, task.ID, func() string {
				return fmt.Sprintf("%s attests %s, whose implementation step names the same key %s: "+
					"an agent attests no work that it made, so the step needs another key, or none for a fresh agent.", x.stepWord(t, place), tasksNamed(made[key]), quoted(key))
			})
		}
	}
}

// tasksNamed is ids as a reason names them: `task <id>` for one, and `tasks <ids>` listed for more.
func tasksNamed(ids []string) string {
	if len(ids) == 1 {
		return "task " + ids[0]
	}
	return "tasks " + listed(ids)
}

// mergeWaitReasons adds to found each step that attests a task m that merges by itself while its
// own task needs, directly or through other tasks, a task whose start waits for m's merge: one that
// needs m and does not attest it (R14 of the root). The merge of m waits for m's finish, which
// waits for that step, which waits for its task's start, so the step waits for the merge. Its
// reasons are in the plan's order of m, then of the task that attests m, then of its steps.
//
// Each m that another task attests and some task waits for asks which tasks lead, through their
// needs, to a task that waits for it. One pass over the strongly connected components of the needs
// (components, spread) answers that for 64 such m at once, one bit of a word for each: a component
// leads to the waits of each m that one of its tasks waits for or that a component it needs leads
// to, and a task needs a task that waits where its component holds a cycle and leads to the wait,
// or where a component it needs leads to it. So the work is one pass over the tasks and their
// needs for each 64 such m, and one search from a task that attests m for each reason named
// (waiterOf), where a search back from the tasks that wait for each m would walk the tasks that
// need them again for each m.
func mergeWaitReasons(x *attestations, found *reasons) {
	attestedBy := make([][]int, len(x.tasks))
	for t, tasks := range x.attested {
		for _, u := range tasks {
			if u != t && x.merges[u] {
				attestedBy[u] = append(attestedBy[u], t)
			}
		}
	}
	// waits is, by m, each task whose start waits for the merge of m.
	waits := make([][]int, len(x.tasks))
	for w, needs := range x.needs {
		for _, m := range needs {
			if m != w && len(attestedBy[m]) > 0 && !x.attests(w, m) {
				waits[m] = append(waits[m], w)
			}
		}
	}
	var waited []int
	for m := range x.tasks {
		if len(waits[m]) > 0 {
			waited = append(waited, m)
		}
	}
	if len(waited) == 0 {
		return
	}
	component, count := components(x.needs)
	members := make([][]int, count)
	cyclic := make([]bool, count)
	for i, c := range component {
		members[c] = append(members[c], i)
		cyclic[c] = cyclic[c] || len(members[c]) > 1 || slices.Contains(x.needs[i], i)
	}
	// leads is, by component, a bit for each m of the pass that a task of it waits for or that a
	// component it needs leads to; after, by task, one for each m whose wait the task needs.
	leads, after := make([]uint64, count), make([]uint64, len(x.tasks))
	for start := 0; start < len(waited); start += 64 {
		pass := waited[start:min(start+64, len(waited))]
		clear(leads)
		for j, m := range pass {
			for _, w := range waits[m] {
				leads[component[w]] |= 1 << j
			}
		}
		spread(x.needs, component, members, leads)
		for t := range x.tasks {
			after[t] = 0
			if cyclic[component[t]] {
				after[t] = leads[component[t]]
				continue
			}
			for _, k := range x.needs[t] {
				after[t] |= leads[component[k]]
			}
		}
		for j, m := range pass {
			for _, t := range attestedBy[m] {
				if after[t]&(1<<j) == 0 {
					continue
				}
				for _, place := range x.attesting[t] {
					found.add(mergeWait, x.tasks[t].ID, func() string {
						return fmt.Sprintf("%s attests task %s, which merges by itself, and task %s needs task %s, directly or through other tasks, whose start waits for that merge: "+
							"the merge waits for this step, and this step for the merge.", x.stepWord(t, place), x.tasks[m].ID, x.tasks[t].ID, x.tasks[waiterOf(x, waits[m], t)].ID)
					})
				}
			}
		}
	}
}

// waiterOf is the first task of waits, the tasks whose start waits for one merge, that a search
// breadth first through the needs of t finds, which mergeWaitReasons found t needs, directly or
// through other tasks: the task the reason names.
func waiterOf(x *attestations, waits []int, t int) int {
	waiting := make(map[int]bool, len(waits))
	for _, w := range waits {
		waiting[w] = true
	}
	seen := make(map[int]bool)
	queue := slices.Clone(x.needs[t])
	for head := 0; head < len(queue); head++ {
		at := queue[head]
		if seen[at] {
			continue
		}
		seen[at] = true
		if waiting[at] {
			return at
		}
		queue = append(queue, x.needs[at]...)
	}
	panic(fmt.Sprintf("plan: task %d needs no task whose start waits for the merge it attests", t))
}

// doneAttestedReasons adds to found each step that version, a later version of the plan in force
// s.Held, adds and that attests a task of s.Done (R16 and R24 of the root), in the plan's order and
// each task's step order. A step is added by count: of a task s.Held does not hold, every step; of
// one it holds, the j-th step of a role where that task ran fewer than j steps of that role there,
// each task of s.Held running the steps s.HeldRuns holds for it, else those its block names. So a
// version that gives a task that ran `reviewer` the steps `reviewer reviewer` adds the second. A
// done task takes no new attestation. A task that runs the default steps where the caller holds
// none attests that task alone, and a done task takes no change. The done tasks, the steps each
// task adds and the done tasks each task's steps attest are each read once.
func doneAttestedReasons(x *attestations, version int, s Standing, found *reasons) {
	if s.Held == nil || len(s.Done) == 0 {
		return
	}
	done := make(map[string]bool, len(s.Done))
	for _, id := range s.Done {
		done[id] = true
	}
	held := make(map[string]Task, len(s.Held.Tasks))
	for _, task := range s.Held.Tasks {
		held[task.ID] = task
	}
	for t, task := range x.tasks {
		was, kept := held[task.ID]
		// added is, by step place - 1, whether the version adds the step to a task s.Held holds,
		// and doneOf the done tasks the steps of t attest, each read at t's first step that attests.
		var added []bool
		var doneOf []string
		read := false
		for _, place := range x.attesting[t] {
			if place == 0 {
				continue
			}
			if !read {
				read = true
				if kept {
					ran := map[string]int{}
					if steps, ok := s.HeldRuns[task.ID]; ok {
						for _, step := range steps {
							ran[step.Role]++
						}
					} else {
						for _, step := range was.Steps {
							ran[step.Role]++
						}
					}
					added = make([]bool, len(x.runs[t]))
					for k, step := range x.runs[t] {
						ran[step.Role]--
						added[k] = ran[step.Role] < 0
					}
				}
				for _, u := range x.attested[t] {
					if done[x.tasks[u].ID] {
						doneOf = append(doneOf, x.tasks[u].ID)
					}
				}
			}
			if kept && !added[place-1] || len(doneOf) == 0 {
				continue
			}
			found.add(attestsDone, task.ID, func() string {
				which := ", which is done"
				if len(doneOf) > 1 {
					which = ", which are done"
				}
				return fmt.Sprintf("%s which version %d adds, attests %s%s: a step that a later version adds attests no task that is done.",
					x.stepWord(t, place), version, tasksNamed(doneOf), which)
			})
		}
	}
}
