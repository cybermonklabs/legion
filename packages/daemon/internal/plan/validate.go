package plan

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// The two checks a plan passes before Legion takes it. Both run on every plan (Refusals), and each
// gives a reason for each cause it finds, up to the bound of its kind, so a plan with two causes
// gets two reasons, and the owner reads every cause at once rather than one for each try. Each
// reason names its task where it has one. One refusal names at most MostReasons causes of each
// kind and counts the rest (reasons), and each reason quotes the plan within a bound of bytes: a
// task id of at most steprecord.TaskIDMax (FromBlocks refuses one outside Dispatch's task form), a
// word of at most MostQuotedBytes (quoted), a list of at most MostReasons ids (listed) and a chain
// of at most MostReasons needs, of two ids each (chainOf).

// Refusals is every reason Legion does not take p: Supported's, what this release does not carry
// out yet, then Validate's, what no release can. Each check bounds its own kinds (reasons), and the
// two share none, so joining their reasons bounds each kind of the refusal. Every caller that takes
// or refuses a plan reads it here: register_plan, the configuration loader's check of a project's
// default steps, and CanMoveBack.
func Refusals(p Plan, d Deployment) []Refusal {
	return append(Supported(p, d), Validate(p, d)...)
}

// MostReasons is the most causes of one kind that one refusal of a plan names; one more reason
// counts the rest of that kind (reasons). It bounds a list and a chain as well: a reason lists at
// most MostReasons task ids and counts the rest (listed), and a cycle's chain names at most
// MostReasons needs, of two ids each (chainOf). The owner fixes what the refusal names and gives
// the plan again, and the next refusal names what is left. Twenty is about one screen of sentences
// of 50 to 170 bytes, a few kilobytes in an answer that writes each reason twice, which a terminal
// and an agent's tool result both hold, and enough causes to show a slip the plan makes at each of
// its items, such as a reference to the blocks of another document in each need or a key on each
// step.
const MostReasons = 20

// MostQuotedBytes is the most bytes of one word of the plan that a reason quotes: a need, a role, a
// key, a step, or a block id outside the task form. Twice the longest task id holds a reference
// to a task of another document (`dispatch://KEY/artifact/<slug>#b-<id>@v2`).
const MostQuotedBytes = 128

// MostKeyBytes is the most bytes of a step's key: the most an agent's name holds (claim's role
// grammar, `[a-z][a-z0-9-]{0,31}`), since a key names the agent of its steps. Validate refuses a
// longer key; its reason quotes the key as every reason quotes a word of the plan (quoted), to
// at most MostQuotedBytes, the other bound.
const MostKeyBytes = 32

// quoted is word as a reason quotes it, with the credentials of every URL it writes removed
// (redact.URLCredentials): what the rule leaves, whole within MostQuotedBytes, else its first
// bytes up to that bound, cut at the start of a character, and a mark that it was cut, with the
// length of what the rule left (redact.Bytes). The rule reads the word whole before the cut,
// because a cut made first can end inside a URL's userinfo, before its "@", where the rule then
// finds no userinfo and the start of a user name or a password stays in the reason, which the
// route writes into `reasons` as it came and into `error` through the same rule (api's
// writeRefusal). A pinned `dispatch://` reference keeps its `@v<N>`: the rule reads it as the pin
// it is, so the owner reads which reference of a block was refused.
func quoted(word string) string {
	kept, cut := redact.Bytes(word, MostQuotedBytes)
	if !cut {
		return kept
	}
	return fmt.Sprintf("%s… (cut from %d bytes)", kept, len(redact.URLCredentials(word)))
}

// listed is ids as a reason lists them: the first MostReasons, joined by ", ", and past them a
// count of the rest.
func listed(ids []string) string {
	if len(ids) <= MostReasons {
		return strings.Join(ids, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(ids[:MostReasons], ", "), len(ids)-MostReasons)
}

// noTask is the reason a plan with no task block gets. No later release takes such a plan, so it
// is Validate's and does not say "yet".
const noTask = "the plan has no task block, so it gives Legion no work."

// notYet ends each reason of Supported: what a later release carries out.
const notYet = " This release of Legion does not carry it out yet."

// cause is the kind of a cause of a refusal, one for each reason Supported and Validate write.
// reasons bounds each kind apart, so no kind of cause pushes another out of the answer.
type cause int

// The kinds, in the order the checks find them. Some give one reason in a plan at most (its tasks
// that no task needs, its tasks that merge, no task block); the others give one for each item.
const (
	manySinks cause = iota
	manyMerges
	roleBlock
	taskOwner
	taskPartOf
	acceptanceNoKey
	stepKey
	roleTwice
	keyTwoRoles
	noImplementer
	readsBeforeImplementer
	implementationAfter
	noTaskBlock
	numberedRole
	missingParent
	elementNames
	elementNeed
	unresolvedNeed
	outsideIssueNeed
	undefinedRole
	longKey
	needsItself
	subOwnerSteps
	undefinedSubOwner
	partNeed
	partNeedStopsMerge
	agentTaken
	causes // how many kinds there are
)

// causeWords is each kind as the reason that counts the rest of it names it.
var causeWords = [causes]string{
	manySinks:              "plans of more than one task that no task needs",
	manyMerges:             "plans in which more than one task merges",
	roleBlock:              "roles the plan defines",
	taskOwner:              "tasks that name owner",
	taskPartOf:             "tasks that are a part of another task",
	acceptanceNoKey:        "steps that name acceptance with no key",
	stepKey:                "steps that name a key this release does not take",
	roleTwice:              "roles a task names at two steps",
	keyTwoRoles:            "keys a task runs on two roles",
	noImplementer:          "tasks with no step implementer that need no task or have a step of the type implementation",
	readsBeforeImplementer: "steps that read a pull request before their task's step implementer",
	implementationAfter:    "steps of the type implementation after the step implementer",
	noTaskBlock:            "plans with no task block",
	numberedRole:           "roles the plan defines that share a name with an agent of another role",
	missingParent:          "task blocks whose parent no typed block of the version holds",
	elementNames:           "elements that name steps, owner or merges",
	elementNeed:            "needs that name an element",
	unresolvedNeed:         "needs that name no task of this plan",
	outsideIssueNeed:       "needs that name another issue",
	undefinedRole:          "roles that neither the deployment nor the plan defines",
	longKey:                "keys longer than an agent's name",
	needsItself:            "sets of tasks that need each other",
	subOwnerSteps:          "tasks that name both steps and a sub-owner",
	undefinedSubOwner:      "sub-owners whose role neither the deployment nor the plan defines",
	partNeed:               "needs that the rules of parts refuse",
	partNeedStopsMerge:     "needs of a part that make a task of the top level merge no more",
	agentTaken:             "sub-owners whose agent takes the name of another sub-owner's",
}

// reasons is the reasons of one refusal of a plan, as Supported and Validate find them: of each
// kind of cause, the first MostReasons in the order found, and past them one more reason that
// counts the rest of that kind, right after the kind's last reason named. The reasons named keep
// the order the checks find them in. Every cause of either check is added here with its kind, so
// each kind a plan has is named at least once, and a plan whose blocks give a cause for each of
// their items (each `needs` word that names no task, each role nobody defines, each step's key this
// release does not take, each step that reads a pull request before its task's implementer) gets
// a refusal of at most MostReasons + 1 reasons of each kind, however many items it holds: one
// reason for each item answered a 1 MiB attribute in 34 MB (its `needs` words), 44 MB (roles) or
// tens of MB (keyed steps).
type reasons struct {
	named []namedReason
	found [causes]int // the causes of each kind found, named or not
	last  [causes]int // the place in named of each kind's last reason
}

// namedReason is a reason the refusal names, with the kind of its cause.
type namedReason struct {
	Refusal
	kind cause
}

// add is one cause of kind of task, "" for a cause of the whole plan: named while fewer than
// MostReasons of its kind are, counted past them, so reason is called only for a reason named.
func (r *reasons) add(kind cause, task string, reason func() string) {
	r.found[kind]++
	if r.found[kind] > MostReasons {
		return
	}
	r.last[kind] = len(r.named)
	r.named = append(r.named, namedReason{Refusal: Refusal{Task: task, Reason: reason()}, kind: kind})
}

// yet is add of a cause a later release carries out (Supported's): its reason ends notYet.
func (r *reasons) yet(kind cause, task string, reason func() string) {
	r.add(kind, task, func() string { return reason() + notYet })
}

// refusals is the reasons named, in their order, each kind with more than MostReasons followed,
// right after its last reason named, by one reason of the whole plan that counts the rest.
func (r *reasons) refusals() []Refusal {
	if len(r.named) == 0 {
		return nil
	}
	refusals := make([]Refusal, 0, len(r.named)+int(causes))
	for at, named := range r.named {
		refusals = append(refusals, named.Refusal)
		if left := r.found[named.kind] - MostReasons; left > 0 && r.last[named.kind] == at {
			refusals = append(refusals, Refusal{Reason: fmt.Sprintf(
				"Legion leaves out %d more of the %s: this answer names the first %d.", left, causeWords[named.kind], MostReasons)})
		}
	}
	return refusals
}

// Validate is what Legion cannot carry out in any release: a plan with no task; each role the plan
// defines that would share a name with an agent of another role (numberedRoleRefusals), in the
// order of its role blocks; each task block whose `parent` names an id of the plan's document that
// no typed block of the version holds (Task.MissingParent), in the document's order; each element
// that names `steps`, `owner` or `merges` (Element.Names), in the document's order, since Legion
// does not carry out an element; for each task, each `needs` word that names an element
// (Task.ElementNeeds), then each `needs` word that names no task of the plan (Task.Unresolved),
// then each `needs` word that is a reference into another issue (Task.OutsideIssue), naming that
// issue, each in the block's order, as FromBlocks fills them, then, in step order, each step whose
// key is longer than MostKeyBytes and each step that names a role neither d nor the plan's own role
// blocks define, refused once for each role at the first step that names it; then one cycle of each
// set of tasks that need each other (cycles), named by its first task in id order with the chain
// from that task; then the causes of the tasks with a sub-owner, of their parts and of each need of
// a part (partRefusals), which leave each need of those chains to its cycle's reason, so such a
// need gets the cycle's reason alone, and give each other need of a set the reason a rule of parts
// gives it. It refuses no plan for a step the plan lacks. A role block's name is judged here
// although Supported refuses every role block in this release, so that no release takes such a
// name. Supported refuses `owner` and a part in this release, so no plan that partRefusals refuses
// passes register_plan yet; the owner of such a plan reads both causes at once. Its reasons are
// bounded as reasons bounds each kind.
func Validate(p Plan, d Deployment) []Refusal {
	var found reasons
	if len(p.Tasks) == 0 {
		found.add(noTaskBlock, "", func() string { return noTask })
		return found.refusals()
	}
	defined := make(map[string]bool, len(p.RoleBlocks))
	for _, role := range p.RoleBlocks {
		defined[role] = true
	}
	numberedRoleRefusals(p, d, &found)
	for _, task := range p.Tasks {
		if task.MissingParent != "" {
			found.add(missingParent, task.ID, func() string {
				return fmt.Sprintf("task block %s names %s as its parent, which no typed block of version %d of the plan holds. "+
					"Name a typed block of this version in parent, or leave parent out.", task.ID, quoted(task.MissingParent), p.Version)
			})
		}
	}
	elements := make(map[string]Element, len(p.Elements))
	for _, element := range p.Elements {
		elements[element.ID] = element
		if len(element.Names) == 0 {
			continue
		}
		found.add(elementNames, element.ID, func() string {
			under := fmt.Sprintf("%s, which names no sub-owner", element.Under)
			if element.Under != element.Of {
				under = fmt.Sprintf("%s, an element of %s", element.Under, element.Of)
			}
			return fmt.Sprintf("task block %s is an element of task %s: it stands under %s. "+
				"Legion does not carry out an element, so an element names no steps, owner or merges, and %s names %s.",
				element.ID, element.Of, under, element.ID, wordList(element.Names))
		})
	}
	for _, task := range p.Tasks {
		for _, word := range task.ElementNeeds {
			found.add(elementNeed, task.ID, func() string {
				return fmt.Sprintf("task %s needs %s, which is an element of task %s. "+
					"Legion does not carry out an element, so a task cannot need one.", task.ID, quoted(word), elements[neededID(word)].Of)
			})
		}
		for _, word := range task.Unresolved {
			found.add(unresolvedNeed, task.ID, func() string {
				return fmt.Sprintf("task %s needs %s, which names no task of this plan.", task.ID, quoted(word))
			})
		}
		for _, word := range task.OutsideIssue {
			found.add(outsideIssueNeed, task.ID, func() string {
				return fmt.Sprintf("task %s needs %s, which names another issue, %s: "+
					"a task can need only a task of this plan, and an issue waits for another issue by a blocked_by link between the two.", task.ID, quoted(word), quoted(issueOf(word)))
			})
		}
		refused := map[string]bool{}
		for i, step := range task.Steps {
			if len(step.Key) > MostKeyBytes {
				found.add(longKey, task.ID, func() string {
					return fmt.Sprintf("step %d of task %s names the key %s, which is longer than %d bytes, the most a key holds, since a key names the agent of its steps.",
						i+1, task.ID, quoted(step.Key), MostKeyBytes)
				})
			}
			if d.Defines(step.Role) || defined[step.Role] || refused[step.Role] {
				continue
			}
			refused[step.Role] = true
			found.add(undefinedRole, task.ID, func() string {
				return fmt.Sprintf("step %d of task %s names the role %s, which neither the deployment nor the plan defines.", i+1, task.ID, quoted(step.Role))
			})
		}
	}
	sets, onCycle := cycles(p.Tasks)
	for _, cycle := range sets {
		found.add(needsItself, cycle[0], func() string {
			return fmt.Sprintf("task %s needs itself: %s.", cycle[0], chainOf(cycle))
		})
	}
	partRefusals(p.Tasks, sets, onCycle, d, defined, &found)
	return found.refusals()
}

// partRefusals adds to found Validate's causes of the tasks with a sub-owner, of their parts, and
// of each need of a part, in task id order, a task's own causes together, one for each cause:
//   - a task that names both steps and a sub-owner, whose work is its parts;
//   - a task whose sub-owner's role neither d nor the plan's own role blocks (defined) define: a
//     sub-owner is the architect, a role of a step of Legion's (BuiltinRoles, acceptance among
//     them) or a role of the deployment or of the plan, and the merger, which no step names, is
//     none;
//   - for each of its needs, in its block's order, the one reason the rules of parts give it
//     (waits.needReasons): a need of a part of another task, which no task needs; or a need that is
//     done only after the task itself starts, so the task never starts and the tasks above it are
//     never done; else, for a part, a need of a task of the top level that does not say merges and
//     that no task of the top level needs: that task would merge by itself (Sinks), and the part's
//     need makes it merge no more;
//   - a task whose sub-owner's agent takes the name (SubOwnerAgent) of the agent of a task before
//     it in id order: one claim cannot be two sub-owners.
//
// The rules of parts skip each need that the reason of a cycle names: each need of each cycle of
// sets, the cycles that cycles found, each task needing the next and the last the first, which
// that reason names or counts in its chain (chainOf) and refuses. Each other need between two
// tasks of a set (onCycle) that a rule of parts refuses gets that rule's reason, beside the
// cycle's, so a cycle hides no need that the owner must fix too (waits.needReasons).
//
// A part may need its siblings and a task of the top level that does not wait for its own task
// and that says merges or that another task of the top level needs, since that need changes no
// task's merge: Legion carries it out.
//
// A plan in which no task names a sub-owner and no task is a part gives these rules nothing to
// refuse, so partRefusals reads no more of it and builds none of the waits for it (newWaits, whose
// index of the nesting holds O(T log T) entries for T tasks): register_plan runs Validate on every
// plan, before Supported refuses a sub-owner or a part.
func partRefusals(tasks []Task, sets [][]string, onCycle map[waitEdge]bool, d Deployment, defined map[string]bool, found *reasons) {
	if !slices.ContainsFunc(tasks, func(task Task) bool { return task.Owner != "" || task.PartOf != "" }) {
		return
	}
	inChain := map[waitEdge]bool{}
	for _, cycle := range sets {
		for i, task := range cycle {
			inChain[waitEdge{task, cycle[(i+1)%len(cycle)]}] = true
		}
	}
	w := newWaits(tasks)
	refused := w.needReasons(inChain, onCycle)
	neededAtTop := map[string]bool{}
	for _, task := range tasks {
		if task.PartOf == "" {
			for _, need := range task.Needs {
				neededAtTop[need] = true
			}
		}
	}
	named := map[string]string{}
	for _, id := range w.ids {
		task := w.task[id]
		if task.Owner != "" && task.NamesSteps() {
			found.add(subOwnerSteps, id, func() string {
				return fmt.Sprintf("task %s names both steps and the sub-owner %s, and a task with a sub-owner has no steps: its work is its parts.", id, quoted(task.Owner))
			})
		}
		if owner := task.Owner; owner != "" && owner != string(claim.RoleArchitect) && !d.Defines(owner) && !defined[owner] {
			found.add(undefinedSubOwner, id, func() string {
				return fmt.Sprintf("task %s names the sub-owner %s, a role that neither the deployment nor the plan defines.", id, quoted(owner))
			})
		}
		for _, need := range task.Needs {
			edge := waitEdge{id, need}
			if reason, ok := refused[edge]; ok {
				found.add(partNeed, id, reason)
				continue
			}
			needed, known := w.task[need]
			if task.PartOf == "" || inChain[edge] || !known || needed.PartOf != "" || needed.Merges || neededAtTop[need] {
				continue
			}
			found.add(partNeedStopsMerge, id, func() string {
				return fmt.Sprintf("task %s, a part of task %s, needs %s, a task of the top level that does not say merges and that no task of the top level needs: "+
					"%s would merge by itself, and this need makes it merge no more.", id, task.PartOf, need, need)
			})
		}
		if task.Owner == "" {
			continue
		}
		agent := string(SubOwnerAgent(id))
		if first, taken := named[agent]; taken {
			found.add(agentTaken, id, func() string {
				return fmt.Sprintf("task %s names a sub-owner, and its agent takes the name %s, which the agent of the sub-owner of task %s takes too: give one of the two tasks another id.",
					id, agent, first)
			})
			continue
		}
		named[agent] = id
	}
}

// numberedRoleRefusals adds to found a refusal for each role the plan defines, in the order of its
// role blocks, whose name is the name Legion gives a second or later agent of another role
// (claim.NumberedAgentRole), of Legion's (claim.Roles), of the deployment's (d, Legion's roles of a
// step among them) or of the plan's own, or a second or later agent of which Legion would name as
// a role of the deployment, or whose name is the role of a task's sub-owner's claim
// (claim.RoleSubOwner), whose second or later agent Legion would name as the agent of a task's
// sub-owner is named, or starts as that agent is named (IsSubOwnerAgent): an agent of each role
// would hold one claim token, and so one slot and one session. The settings loader refuses such a
// name among the deployment's own roles (config's readRoles, which refuses `sub-owner` among
// Legion's own names), so the deployment's roles alone give no refusal here.
func numberedRoleRefusals(p Plan, d Deployment, found *reasons) {
	if len(p.RoleBlocks) == 0 {
		return
	}
	const held = ", so an agent of each role would hold one claim."
	deployment := slices.Sorted(maps.Keys(d.Roles))
	names := make([]claim.Role, 0, len(claim.Roles)+len(deployment)+len(p.RoleBlocks))
	names = append(names, claim.Roles...)
	for _, name := range deployment {
		names = append(names, claim.Role(name))
	}
	for _, name := range p.RoleBlocks {
		names = append(names, claim.Role(name))
	}
	for _, role := range p.RoleBlocks {
		if role == string(claim.RoleSubOwner) {
			found.add(numberedRole, "", func() string {
				return fmt.Sprintf("the plan defines the role %s, the role of a task's sub-owner's claim, whose second or later agent Legion would name %s2, as the agent of a task's sub-owner is named%s",
					quoted(role), subOwnerPrefix, held)
			})
			continue
		}
		if IsSubOwnerAgent(claim.Agent(role)) {
			found.add(numberedRole, "", func() string {
				return fmt.Sprintf("the plan defines the role %s, which starts with %s as the agent of a task's sub-owner is named%s",
					quoted(role), subOwnerPrefix, held)
			})
			continue
		}
		if of, ok := claim.NumberedAgentRole(role, names); ok {
			found.add(numberedRole, "", func() string {
				return fmt.Sprintf("the plan defines the role %s, the name Legion gives a second or later agent of the role %s%s",
					quoted(role), quoted(string(of)), held)
			})
			continue
		}
		own := []claim.Role{claim.Role(role)}
		for _, name := range deployment {
			if _, ok := claim.NumberedAgentRole(name, own); ok {
				found.add(numberedRole, "", func() string {
					return fmt.Sprintf("the plan defines the role %s, whose second or later agent Legion would name %s, the deployment's role%s",
						quoted(role), name, held)
				})
				break
			}
		}
	}
}

// wordList is words joined as a sentence lists them: "a", "a and b", "a, b and c".
func wordList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// listedWords is words joined as wordList joins them up to MostReasons, and past MostReasons the
// first MostReasons joined by ", " with a count of the rest (listed).
func listedWords(words []string) string {
	if len(words) <= MostReasons {
		return wordList(words)
	}
	return fmt.Sprintf("%s and %d more", strings.Join(words[:MostReasons], ", "), len(words)-MostReasons)
}

// chainOf is a cycle's chain as its reason names it, each task needing the next and the last the
// first: every need of a cycle of at most MostReasons tasks, and of a longer one its first
// MostReasons - 1 needs, a count of the needs between, and the need that closes it. So a chain
// names at most MostReasons needs, of two task ids each.
func chainOf(cycle []string) string {
	link := func(i int) string { return cycle[i] + " needs " + cycle[(i+1)%len(cycle)] }
	chain := make([]string, 0, MostReasons+1)
	for i := range min(len(cycle), MostReasons) - 1 {
		chain = append(chain, link(i))
	}
	if left := len(cycle) - MostReasons; left > 0 {
		word := " more needs"
		if left == 1 {
			word = " more need"
		}
		chain = append(chain, strconv.Itoa(left)+word)
	}
	return strings.Join(append(chain, link(len(cycle)-1)), ", ")
}

// cycles is one cycle of needs for each set of tasks that need each other: each strongly
// connected component of the tasks' needs that holds a cycle, which is one of more than one task
// or one task that needs itself (components, one pass over the tasks and their needs). The cycle
// is the shortest from the set's first task in id order back to that task, found breadth first
// inside the set (cycleFrom), as Dispatch's spec graph names its loops (findLoops in
// packages/envoy/internal/dispatch/specgraph). So the searches take time linear in the tasks and
// their needs, and the sort of the C cycles by their first tasks O(C log C) more, and a set gives
// one reason however many cycles run through it, where a search from each task of a set would
// follow each of its needs once for each task, quadratic on a ring of tasks, and Dispatch takes an
// owner's plan of 10,000 of them. Each cycle starts at its set's first task, and the cycles are in
// the order of those tasks' ids. onCycle is each need that lies on a cycle, from the same pass: a
// need between two tasks of one component, which holds a cycle through each need inside it, a
// task's need of itself among them. The rules of parts leave to a cycle's reason only the needs of
// its chain (partRefusals), and the pass of theirs that refuses any need on a cycle of waits gives
// a need of onCycle no reason, since its set's reason already says that its tasks never start
// (waits.needReasons). A need is a task id (FromBlocks); one that names no task of tasks closes no
// cycle. A task joins at most one search, so the searches follow each need at most once;
// TestTheCheckOfCyclesTakesTimeLinearInThePlan holds the check to its thread's CPU time on a ring
// of 40,000 tasks.
func cycles(tasks []Task) (found [][]string, onCycle map[waitEdge]bool) {
	at := make(map[string]int, len(tasks))
	for i, task := range tasks {
		at[task.ID] = i
	}
	needs := make([][]int, len(tasks))
	for i, task := range tasks {
		for _, id := range task.Needs {
			if needed, ok := at[id]; ok {
				needs[i] = append(needs[i], needed)
			}
		}
	}
	component, count := components(needs)
	onCycle = map[waitEdge]bool{}
	for i, of := range needs {
		for _, needed := range of {
			if component[needed] == component[i] {
				onCycle[waitEdge{tasks[i].ID, tasks[needed].ID}] = true
			}
		}
	}
	// Each component's first task in id order, and whether it holds a cycle.
	first := make([]int, count)
	members := make([]int, count)
	itself := make([]bool, count)
	for i, task := range tasks {
		c := component[i]
		if members[c] == 0 || task.ID < tasks[first[c]].ID {
			first[c] = i
		}
		members[c]++
		itself[c] = itself[c] || slices.Contains(needs[i], i)
	}
	parent := make([]int, len(tasks))
	for i := range parent {
		parent[i] = -1
	}
	for c := range count {
		if members[c] == 1 && !itself[c] {
			continue
		}
		path := cycleFrom(needs, component, parent, first[c])
		cycle := make([]string, len(path))
		for i, task := range path {
			cycle[i] = tasks[task].ID
		}
		found = append(found, cycle)
	}
	slices.SortFunc(found, slices.Compare)
	return found, onCycle
}

// components numbers the strongly connected components of the graph in which node i leads to each
// node of needs[i], a task to each task it needs (cycles), or a moment of a task to each moment it
// waits for (waits.cyclesOfWaits), by Tarjan's algorithm kept on explicit stacks, so a chain of
// 10,000 needs costs no call stack: component[i] is node i's component, of count in all.
func components(needs [][]int) (component []int, count int) {
	const unvisited = -1
	// order is the order each task was first reached in, and low the earliest order reached from
	// it through the tasks still on the stack.
	order := make([]int, len(needs))
	low := make([]int, len(needs))
	onStack := make([]bool, len(needs))
	component = make([]int, len(needs))
	for i := range order {
		order[i] = unvisited
	}
	var stack []int
	// visiting is the path of tasks being visited, each with the index of its next need.
	type visit struct{ task, next int }
	var visiting []visit
	reached := 0
	enter := func(task int) {
		order[task], low[task] = reached, reached
		reached++
		stack = append(stack, task)
		onStack[task] = true
		visiting = append(visiting, visit{task: task})
	}
	for root := range needs {
		if order[root] != unvisited {
			continue
		}
		enter(root)
		for len(visiting) > 0 {
			top := &visiting[len(visiting)-1]
			if top.next < len(needs[top.task]) {
				needed := needs[top.task][top.next]
				top.next++
				switch {
				case order[needed] == unvisited:
					enter(needed)
				case onStack[needed]:
					low[top.task] = min(low[top.task], order[needed])
				}
				continue
			}
			task := top.task
			visiting = visiting[:len(visiting)-1]
			if len(visiting) > 0 {
				caller := visiting[len(visiting)-1].task
				low[caller] = min(low[caller], low[task])
			}
			if low[task] != order[task] {
				continue
			}
			for {
				member := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[member] = false
				component[member] = count
				if member == task {
					break
				}
			}
			count++
		}
	}
	return component, count
}

// cycleFrom is the shortest cycle from task back to task inside its component: the tasks from
// task to the last before it again, each needing the next, found breadth first with each task's
// needs in the order its block writes them. parent holds -1 for each task of the component;
// cycleFrom marks the tasks it reaches there, and no later call reads those marks, since each
// component is searched once.
func cycleFrom(needs [][]int, component, parent []int, task int) (path []int) {
	parent[task] = task
	queue := []int{task}
	for head := 0; head < len(queue); head++ {
		at := queue[head]
		for _, needed := range needs[at] {
			if needed == task {
				path = []int{at}
				for at != task {
					at = parent[at]
					path = append(path, at)
				}
				slices.Reverse(path)
				return path
			}
			if component[needed] == component[task] && parent[needed] < 0 {
				parent[needed] = at
				queue = append(queue, needed)
			}
		}
	}
	// A component of more than one task leads from each of its tasks back to it, and one of one
	// task holds a cycle only when that task needs itself: the search finds that need in its first
	// round, among the task's own needs, whichever place the block writes it at.
	panic(fmt.Sprintf("plan: task %d leads back to itself by no need inside its component", task))
}

// Supported is what this release does not carry out yet: more than one task that no task needs
// (Sinks), more than one task that merges (Merging), a role block, and, for each task, `owner`, a
// task that is a part of another (Places), the key owner on a role but acceptance, acceptance with
// a key but owner or with none, a role named at two steps, a key other than owner whose steps name
// two or more roles, no implementer in a task that needs no task or that has a step of the type
// implementation, each step of a role that reads a
// pull request before its task's implementer step, and each step after the implementer's whose role
// d gives the type implementation, since Legion's retro of a task with an implementer is done by
// the implementer. A plan of several tasks, and a task's `needs`, are taken: each task starts once
// the tasks it needs are done, tasks that do not need each other run at one time, and the work of
// the one task that no task needs merges as the issue's. Any other key on steps of one role is
// taken: it names the agent of its steps (AgentOf). Its steps stand in any other order: the planner
// at any place, the tester, the reviewer and the acceptance in any order after the implementer, a
// role of the deployment of the type implementation before the implementer, and a role of the
// deployment of another type at any place. A task that needs other tasks may have no implementer
// where it has no step of the type implementation at all: its tester, reviewer and acceptance read
// the pull request Legion opens for it (readsPullRequest), and its owner does its retro.
// A task that names no steps runs the project's default steps, which the configuration loader holds
// to these same checks, so none of its step causes apply. Its reasons are bounded as reasons bounds
// each kind.
func Supported(p Plan, d Deployment) []Refusal {
	var found reasons
	if sinks := Sinks(p.Tasks); len(sinks) > 1 {
		found.yet(manySinks, "", func() string {
			return fmt.Sprintf("the plan has %d tasks that no task needs (%s), and this release allows only one such task.", len(sinks), listed(sinks))
		})
	}
	if merging := Merging(p.Tasks); len(merging) > 1 {
		found.yet(manyMerges, "", func() string {
			return fmt.Sprintf("the plan has %d tasks that merge (%s), and this release merges one task of an issue.", len(merging), listed(merging))
		})
	}
	for _, role := range p.RoleBlocks {
		found.yet(roleBlock, "", func() string { return "the plan defines the role " + quoted(role) + "." })
	}
	for _, task := range p.Tasks {
		taskReasons(task, d, &found)
	}
	return found.refusals()
}

// taskReasons adds Supported's causes in one task to found: its attributes first, then its steps
// (stepReasons).
func taskReasons(t Task, d Deployment, found *reasons) {
	if t.Owner != "" {
		found.yet(taskOwner, t.ID, func() string { return fmt.Sprintf("task %s names owner.", t.ID) })
	}
	if t.PartOf != "" {
		found.yet(taskPartOf, t.ID, func() string { return fmt.Sprintf("task %s is a part of task %s.", t.ID, t.PartOf) })
	}
	if t.NamesSteps() {
		stepReasons(t, d, found)
	}
}

// readsPullRequest is each role whose step reads the pull request of its task: the tester and the
// reviewer judge its head, and the owner's acceptance reads the evidence of it. In a task with an
// implementer, that is the pull request the implementer's step opens, and the implementer's move on
// waits for it (the workflow's guard hasOpenOrMergedPR), so such a step before the implementer's
// has no pull request to read, and this release refuses it. A task that needs other tasks and has
// no step of the type implementation gets its pull request from Legion (the daemon's
// openTaskPullRequest), and its steps read that one: their work attests the work of the tasks it
// needs. A task that needs no task and has no implementer attests nothing, and this release
// refuses it (noImplementer), as it refuses a task with no implementer whose step of a role of the
// deployment has the type implementation, for which Legion opens no pull request. A role of
// the deployment reports pass or fail and reads no pull request, so it needs no implementer before
// it. The role decides, never the step's type.
var readsPullRequest = map[string]bool{"tester": true, "reviewer": true, "acceptance": true}

// stepReasons adds Supported's causes in the steps of t to found, in this order: each step that
// names the key owner on a role but acceptance, or acceptance with a key but owner or with none, in
// step order; each role named at two steps, at its first two; each key other than owner whose
// steps name two or more roles, in the order of its first step; no implementer in a task that
// needs no task or that has a step of the type implementation, named by its first such step; each
// step of a role that reads a pull request before the task's implementer step, in step order, named
// by its word as the plan writes it; and each step after the implementer's whose role d gives the
// type implementation, in step order. A task with no implementer that needs other tasks and has no
// step of the type implementation has none of the last three causes: its steps read the pull
// request Legion opens for
// it (readsPullRequest). The owner does the accepting step in this release, so a key on it but
// owner would name an agent Legion does not run it in.
func stepReasons(t Task, d Deployment, found *reasons) {
	type keyRoles struct {
		seen  map[string]bool
		roles []string
		steps []string
	}
	firstAt := map[string]int{}
	var roles []string // each role once, in the order of its first step
	secondAt := map[string]int{}
	byKey := map[string]*keyRoles{}
	var keys []string  // each key other than owner once, in the order of its first step
	implementerAt := 0 // the place of the first step of the implementer, 0 before it
	for i, step := range t.Steps {
		at := i + 1
		switch {
		case step.Role == "acceptance" && step.Key == "":
			found.yet(acceptanceNoKey, t.ID, func() string {
				return fmt.Sprintf("step %d of task %s names acceptance with no key, which asks for a fresh agent of the role acceptance.", at, t.ID)
			})
		// The key owner and the role acceptance go together: either one without the other is refused.
		case step.Key != "" && (step.Key == "owner") != (step.Role == "acceptance"):
			found.yet(stepKey, t.ID, func() string { return fmt.Sprintf("step %d of task %s names the key %s.", at, t.ID, quoted(step.Key)) })
		}
		if step.Key != "" && step.Key != "owner" {
			kr := byKey[step.Key]
			if kr == nil {
				kr = &keyRoles{seen: map[string]bool{}}
				byKey[step.Key] = kr
				keys = append(keys, step.Key)
			}
			if !kr.seen[step.Role] {
				kr.seen[step.Role] = true
				kr.roles = append(kr.roles, step.Role)
				kr.steps = append(kr.steps, strconv.Itoa(at))
			}
		}
		if _, seen := firstAt[step.Role]; !seen {
			firstAt[step.Role] = at
			roles = append(roles, step.Role)
		} else if _, seen := secondAt[step.Role]; !seen {
			secondAt[step.Role] = at
		}
		if implementerAt == 0 && step.Role == "implementer" {
			implementerAt = at
		}
	}
	for _, role := range roles {
		if second, ok := secondAt[role]; ok {
			found.yet(roleTwice, t.ID, func() string {
				return fmt.Sprintf("task %s names the role %s at steps %d and %d.", t.ID, quoted(role), firstAt[role], second)
			})
		}
	}
	for _, key := range keys {
		kr := byKey[key]
		if len(kr.roles) < 2 {
			continue
		}
		found.yet(keyTwoRoles, t.ID, func() string {
			// The reason is the last reader of these role names.
			for i, role := range kr.roles {
				kr.roles[i] = quoted(role)
			}
			return fmt.Sprintf("task %s runs the key %s on the roles %s, at steps %s.",
				t.ID, quoted(key), listedWords(kr.roles), listedWords(kr.steps))
		})
	}
	if implementerAt == 0 {
		// The first step of the type implementation, 0 for none: a task that needs other tasks
		// may lack the implementer only where it has none, as record.StoredPlan.Implements and
		// record.OwnersRetro read it, so Legion opens its pull request and its owner does its retro.
		implementsAt := slices.IndexFunc(t.Steps, func(step Step) bool { return d.Roles[step.Role].Type == TypeImplementation }) + 1
		switch {
		case len(t.Needs) == 0:
			found.yet(noImplementer, t.ID, func() string {
				return fmt.Sprintf("task %s has no step implementer and needs no task, so its steps have no work to read.", t.ID)
			})
		case implementsAt > 0:
			found.yet(noImplementer, t.ID, func() string {
				return fmt.Sprintf("task %s has no step implementer and names %s at step %d, a step of the type implementation: a task with no step implementer has no step of that type in this release.",
					t.ID, quoted(t.Steps[implementsAt-1].Role), implementsAt)
			})
		}
		return
	}
	for i, step := range t.Steps {
		at := i + 1
		switch {
		case at < implementerAt:
			if readsPullRequest[step.Role] {
				found.yet(readsBeforeImplementer, t.ID, func() string {
					word := quoted(step.String())
					return fmt.Sprintf("step %d of task %s names %s, and no step before it names the role implementer, whose pull request %s reads; a role of this deployment that reports pass or fail needs none.",
						at, t.ID, word, word)
				})
			}
		case at > implementerAt && step.Role != "implementer" && d.Roles[step.Role].Type == TypeImplementation:
			found.yet(implementationAfter, t.ID, func() string {
				return fmt.Sprintf("task %s names %s at step %d, a step of the type implementation after the step implementer at step %d, and Legion's retro is done by the implementer in this release.",
					t.ID, quoted(step.Role), at, implementerAt)
			})
		}
	}
}
