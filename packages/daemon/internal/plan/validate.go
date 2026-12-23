package plan

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/blockref"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// Refusals is every reason Legion does not take p whatever the plan in force: Supported's, what
// this release does not carry out yet, then Validate's, what no release can. Each check bounds its
// own kinds (reasons), and the two share none, so joining their reasons bounds each kind of the
// refusal. Every caller that takes or refuses a plan reads it here: register_plan, whose workflow
// then judges attestation (UnattestedSince), the loader's check of default steps, and CanMoveBack.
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

func quoted(word string) string {
	kept, cut := redact.Bytes(word, MostQuotedBytes)
	if !cut {
		return kept
	}
	return fmt.Sprintf("%s… (cut from %d bytes)", kept, len(redact.URLCredentials(word)))
}

// Quoted is word as a reason of a plan's refusal quotes it (quoted), for a reason written outside
// this package, as every reason of a plan quotes the plan's words, within MostQuotedBytes and with
// a URL's credentials removed, so the one rule holds every word a refusal of a plan quotes.
func Quoted(word string) string { return quoted(word) }

func listed(ids []string) string {
	if len(ids) <= MostReasons {
		return strings.Join(ids, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(ids[:MostReasons], ", "), len(ids)-MostReasons)
}

const noTask = "the plan has no task block, so it gives Legion no work."

const notYet = " This release of Legion does not carry it out yet."

const recordForm = "is not of the form [a-z][a-z0-9-]* with at most 32 characters: Dispatch's step record takes no other."

type cause int

const (
	manySinks cause = iota
	manyMerges
	taskOwner
	taskPartOf
	taskIssue
	acceptanceNoKey
	stepKey
	roleTwice
	noImplementer
	readsBeforeImplementer
	implementationAfter
	joinOff
	joinRole
	noTaskBlock
	roleName
	roleTaken
	roleType
	numberedRole
	slotName
	slotVolume
	ghDirectory
	unlistedModel
	agentModel
	missingParent
	elementNames
	elementNeed
	unresolvedNeed
	outsideIssueNeed
	undefinedRole
	longKey
	joinKey
	needsItself
	unattested
	causes
)

var causeWords = [causes]string{
	manySinks:              "plans of more than one task that no task needs",
	manyMerges:             "plans in which more than one task merges",
	taskOwner:              "tasks that name owner",
	taskPartOf:             "tasks that are a part of another task",
	taskIssue:              "tasks that bind another issue's workflow",
	acceptanceNoKey:        "steps that name acceptance with no key",
	stepKey:                "steps that name a key this release does not take",
	roleTwice:              "roles a task names at two steps",
	noImplementer:          "tasks with no step implementer that need no task or have a step of the type implementation",
	readsBeforeImplementer: "steps that read a pull request before their task's step implementer",
	implementationAfter:    "steps of the type implementation after the step implementer",
	joinOff:                "joins of steps",
	joinRole:               "joins of a step of a role but the tester and the reviewer",
	noTaskBlock:            "plans with no task block",
	roleName:               "roles the plan defines whose name Dispatch's step record cannot hold",
	roleTaken:              "roles the plan defines whose name the deployment or Legion defines already",
	roleType:               "roles the plan defines whose type Dispatch's step record cannot hold",
	numberedRole:           "roles the plan defines that share a name with an agent of another role",
	slotName:               "agents of the plan whose names Kubernetes cannot use for a physical slot",
	slotVolume:             "agents of the plan whose slot would hold a volume of the name of an operator's pod volume",
	ghDirectory:            "names that would take the path of another agent's GitHub directory",
	unlistedModel:          "roles whose model the deployment does not list",
	agentModel:             "steps whose role runs on another model than their agent's",
	missingParent:          "task blocks whose parent no typed block of the version holds",
	elementNames:           "elements that name steps, owner, merges or issue",
	elementNeed:            "needs that name an element",
	unresolvedNeed:         "needs that name no task of this plan",
	outsideIssueNeed:       "needs that name another issue",
	undefinedRole:          "roles that neither the deployment nor the plan defines",
	longKey:                "keys longer than an agent's name",
	joinKey:                "keys that two steps of one join name",
	needsItself:            "sets of tasks that need each other",
	unattested:             "tasks with a step of the type implementation that no step attests",
}

type reasons struct {
	named []namedReason
	found [causes]int
	last  [causes]int
}

type namedReason struct {
	Refusal
	kind cause
}

func (r *reasons) add(kind cause, task string, reason func() string) {
	r.found[kind]++
	if r.found[kind] > MostReasons {
		return
	}
	r.last[kind] = len(r.named)
	r.named = append(r.named, namedReason{Refusal: Refusal{Task: task, Reason: reason()}, kind: kind})
}

func (r *reasons) yet(kind cause, task string, reason func() string) {
	r.add(kind, task, func() string { return reason() + notYet })
}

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
// defines whose name or type Dispatch's step record cannot hold, or whose name the deployment or
// Legion holds already (IsLegionName), and each role the plan defines that would share a name with
// an agent of another role (numberedRoleRefusals), in the order of its role blocks; each role whose
// model the deployment does not list, at the first step of each task that names it, or for the
// whole plan where no step names it; each agent (AgentOf) whose steps name roles of two models,
// once, and each role the key owner does at a step of a task whose model is not the
// owner's, at its first such step; each task block whose `parent` names an id of the plan's
// document that no typed block of the version holds (Task.MissingParent), in the document's order;
// each element that names `steps`, `owner`, `merges` or `issue` (Element.Names), in the document's
// order, since Legion does not carry out an element; for each task, each `needs` word that names an
// element (Task.ElementNeeds), then each `needs` word that names no task of the plan
// (Task.Unresolved), then each `needs` word that is a reference into another issue
// (Task.OutsideIssue), naming that issue, each in the block's order, as FromBlocks fills them, then
// each step whose key is longer than MostKeyBytes and each step that names a role neither d nor the
// plan defines, refused once for each role at the first step of each task that names it, then each
// key that two or more steps of one join name (joinKeyReasons); then one cycle of each set of tasks
// that need each other (cycles), named by its first task in id order with the chain from that
// task. A type no list holds, and a role with no type or no model, are taken. It refuses a plan for
// no step the plan lacks: an implementation task that no step attests is the workflow's to judge
// against the plan in force (Unattested, UnattestedSince). It holds a role's prompt to no bound of its own.
// The key of a join is judged here although Supported refuses every public join in this release,
// so that no release takes such a key. The other refusals of a plan no release carries out need an
// attribute or a block that Supported refuses in this release, so the release that lifts that
// refusal adds them here. Its reasons are bounded as reasons bounds each kind.
func Validate(p Plan, d Deployment) []Refusal {
	var found reasons
	if len(p.Tasks) == 0 {
		found.add(noTaskBlock, "", func() string { return noTask })
		return found.refusals()
	}
	roles := RolesOf(p, d)
	roleReasons(p, d, &found)
	numberedRoleRefusals(p, d, &found)
	if d.PodSlots || len(d.PodVolumes) != 0 || d.GHDirBesideFiles {
		agents := planAgents(p)
		slotReasons(agents, d, &found)
		ghReasons(p, d, agents, &found)
	}
	modelReasons(p, d, roles, &found)
	agentReasons(p, roles, &found)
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
				"Legion does not carry out an element, so an element names no steps, owner, merges or issue, and %s names %s.",
				element.ID, element.Of, under, element.ID, wordList(element.Names))
		})
	}
	for _, task := range p.Tasks {
		for _, word := range task.ElementNeeds {
			found.add(elementNeed, task.ID, func() string {
				return fmt.Sprintf("task %s needs %s, which is an element of task %s. "+
					"Legion does not carry out an element, so a task cannot need one.", task.ID, quoted(word), elements[blockref.ID(word)].Of)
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
					"a task can need only a task of this plan, and an issue waits for another issue by a blocked_by link between the two, which dispatch issue blocker add makes.", task.ID, quoted(word), quoted(issueOf(word)))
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
			if _, ok := roles[step.Role]; ok || refused[step.Role] {
				continue
			}
			refused[step.Role] = true
			found.add(undefinedRole, task.ID, func() string {
				return fmt.Sprintf("step %d of task %s names the role %s, which neither the deployment nor the plan defines.", i+1, task.ID, quoted(step.Role))
			})
		}
		joinKeyReasons(task, &found)
	}
	sets := cycles(p.Tasks)
	for _, cycle := range sets {
		found.add(needsItself, cycle[0], func() string {
			return fmt.Sprintf("task %s needs itself: %s.", cycle[0], chainOf(cycle))
		})
	}
	return found.refusals()
}

// Unattested is each task of p with a step of the type implementation whose work no step attests
// (unattestedTasks), in task order, bounded as reasons bounds each kind, since each implementation
// task has at least one attesting step. Each step has the type its role has among the roles of p
// and d (RolesOf), as for a plan whose steps are all written anew: the configuration loader warns
// of each in a project's default steps, and the workflow refuses each in a first plan.
// UnattestedKept judges a plan whose stored steps the workflow keeps, and UnattestedSince a later
// version against the plan in force.
func Unattested(p Plan, d Deployment) []Refusal { return UnattestedKept(p, d, nil) }

// UnattestedKept is Unattested where each step of a task kept holds has the type kept gives it, the
// type stored with the step, which the engine judges it at (record.AttestingStep), and every other
// step the type its role has. The workflow warns of each in the version in force given again, all
// of whose stored steps it keeps.
func UnattestedKept(p Plan, d Deployment, kept StepTypes) []Refusal {
	var found reasons
	for _, task := range unattestedTasks(p, RolesOf(p, d), kept) {
		task.add(p, &found)
	}
	return found.refusals()
}

func numberedRoleRefusals(p Plan, d Deployment, found *reasons) {
	if len(p.Roles) == 0 {
		return
	}
	const held = ", so an agent of each role would hold one claim."
	deployment := slices.Sorted(maps.Keys(d.Roles))
	names := make([]claim.Role, 0, len(claim.Roles)+len(deployment)+len(p.Roles))
	names = append(names, claim.Roles...)
	for _, name := range deployment {
		names = append(names, claim.Role(name))
	}
	for _, role := range p.Roles {
		names = append(names, claim.Role(role.Name))
	}
	for _, role := range p.Roles {
		if of, ok := claim.NumberedAgentRole(role.Name, names); ok {
			found.add(numberedRole, "", func() string {
				return fmt.Sprintf("the plan defines the role %s, the name Legion gives a second or later agent of the role %s%s",
					quoted(role.Name), quoted(string(of)), held)
			})
			continue
		}
		own := []claim.Role{claim.Role(role.Name)}
		for _, name := range deployment {
			if _, ok := claim.NumberedAgentRole(name, own); ok {
				found.add(numberedRole, "", func() string {
					return fmt.Sprintf("the plan defines the role %s, whose second or later agent Legion would name %s, the deployment's role%s",
						quoted(role.Name), name, held)
				})
				break
			}
		}
	}
}

type planAgent struct {
	role string
	name claim.Agent
}

func planAgents(p Plan) []planAgent {
	agents := make([]planAgent, 0, len(p.Roles))
	for _, role := range p.Roles {
		agents = append(agents, planAgent{role: role.Name, name: claim.Agent(role.Name)})
	}
	return agents
}

func slotReasons(agents []planAgent, d Deployment, found *reasons) {
	if !d.PodSlots && len(d.PodVolumes) == 0 {
		return
	}
	for _, agent := range agents {
		if d.PodSlots && !claim.IsPodSlot(agent.name) {
			found.add(slotName, "", func() string {
				return fmt.Sprintf("the role %s has the agent %s, whose name Kubernetes cannot use for a physical slot: its volume names and annotation keys must end in a letter or digit.",
					quoted(agent.role), quoted(string(agent.name)))
			})
		}
		for _, prefix := range claim.SlotVolumePrefixes {
			volume := claim.SlotVolume(prefix, agent.name)
			if !slices.Contains(d.PodVolumes, volume) {
				continue
			}
			found.add(slotVolume, "", func() string {
				return fmt.Sprintf("the role %s has the agent %s, whose slot would hold the volume %s, the name of a volume of the operator's pods "+
					"(runtime.kubernetes.pod.volumes); Kubernetes refuses a pod with two volumes of one name.",
					quoted(agent.role), quoted(string(agent.name)), quoted(volume))
			})
		}
	}
}

func ghReasons(p Plan, d Deployment, agents []planAgent, found *reasons) {
	if !d.GHDirBesideFiles {
		return
	}
	const fails = ": the claim of that role would write its file where the directory is, and the later of the two to launch fails."
	others := map[string]bool{}
	for _, role := range claim.Roles {
		others[string(role)] = true
	}
	for name := range d.Roles {
		if !IsLegionName(name) {
			others[name] = true
		}
	}
	for _, agent := range agents {
		others[string(agent.name)] = true
	}
	for _, role := range p.Roles {
		if n, ok := strings.CutSuffix(role.Name, claim.GHDirSuffix); ok && others[n] {
			found.add(ghDirectory, "", func() string {
				return fmt.Sprintf("the plan defines the role %s, the name of the GitHub directory the tmux runtime keeps for the agent %s beside its files%s",
					quoted(role.Name), quoted(n), fails)
			})
		}
	}
	for _, agent := range agents {
		taken := string(agent.name) + claim.GHDirSuffix
		if _, ok := d.Roles[taken]; ok {
			found.add(ghDirectory, "", func() string {
				return fmt.Sprintf("the role %s has the agent %s, whose GitHub directory the tmux runtime keeps beside its files as %s, the name of the deployment's role %s%s",
					quoted(agent.role), quoted(string(agent.name)), quoted(taken), quoted(taken), fails)
			})
		}
	}
}

// AssignedSlotRefusals checks the effective non-owner claim slots after the workflow has named
// steps and preserved kept tasks' names. It uses the same collision rules as pure Validate,
// including numbered agents of Legion roles that only the issue's history can reveal.
func AssignedSlotRefusals(p Plan, d Deployment, slots map[claim.Agent]claim.Role) []Refusal {
	agents := make([]planAgent, 0, len(slots))
	for name, role := range slots {
		agents = append(agents, planAgent{role: string(role), name: name})
	}
	slices.SortFunc(agents, func(a, b planAgent) int { return strings.Compare(string(a.name), string(b.name)) })
	var found reasons
	slotReasons(agents, d, &found)
	ghReasons(p, d, agents, &found)
	return found.refusals()
}

func roleReasons(p Plan, d Deployment, found *reasons) {
	for _, role := range p.Roles {
		if !claim.IsRoleName(role.Name) {
			found.add(roleName, "", func() string {
				return fmt.Sprintf("the plan defines the role %s, whose name %s", quoted(role.Name), recordForm)
			})
		}
		if d.Defines(role.Name) || IsLegionName(role.Name) {
			found.add(roleTaken, "", func() string {
				return fmt.Sprintf("the plan defines the role %s, which the deployment or Legion defines already; a role of a plan takes a name of its own.",
					quoted(role.Name))
			})
		}
		if role.Type != "" && !claim.IsRoleName(string(role.Type)) {
			found.add(roleType, "", func() string {
				return fmt.Sprintf("the plan defines the role %s with the type %s, which %s", quoted(role.Name), quoted(string(role.Type)), recordForm)
			})
		}
	}
}

// Lists says whether d lists model: "" is the default model, which every deployment runs, and any
// other model is listed where d's models name it. It is the one rule of a listed model, which
// register_plan judges a plan by (modelReasons) and the workflow judges a step of the plan in force
// by once the settings change under it.
func (d Deployment) Lists(model string) bool {
	return model == "" || slices.Contains(d.Models, model)
}

// Listed is the deployment's already-safe display list as a refusal or task-stop reason writes it.
func (d Deployment) Listed() string {
	if len(d.ModelsShown) == 0 {
		return "it lists none"
	}
	return "it lists " + strings.Join(d.ModelsShown, ", ")
}

func modelReasons(p Plan, d Deployment, roles map[string]RoleDef, found *reasons) {
	named := map[string]bool{}
	for _, task := range p.Tasks {
		refused := map[string]bool{}
		for i, step := range task.Steps {
			named[step.Role] = true
			role, ok := roles[step.Role]
			if !ok || d.Lists(role.Model) || refused[step.Role] {
				continue
			}
			refused[step.Role] = true
			found.add(unlistedModel, task.ID, func() string {
				return fmt.Sprintf("step %d of task %s names the role %s, whose model %s the deployment does not list; %s.",
					i+1, task.ID, quoted(step.Role), quoted(role.Model), d.Listed())
			})
		}
	}
	for _, role := range p.Roles {
		if named[role.Name] || d.Lists(role.Model) {
			continue
		}
		found.add(unlistedModel, "", func() string {
			return fmt.Sprintf("the plan defines the role %s with the model %s, which the deployment does not list; %s.",
				quoted(role.Name), quoted(role.Model), d.Listed())
		})
	}
}

type keyStep struct {
	Task  string
	Place int
	Role  string
	Def   RoleDef
}

type keyMismatch struct {
	Key         string
	First, Step keyStep
}

func (m keyMismatch) reason() string {
	at := func(s keyStep) string { return fmt.Sprintf("step %d of task %s", s.Place, s.Task) }
	return fmt.Sprintf("the key %s names one agent for %s at %s and %s at %s, whose roles run on two models (%s, %s); one agent runs on one model.",
		quoted(m.Key), quoted(m.First.Role), at(m.First), quoted(m.Step.Role), at(m.Step),
		quoted(modelName(m.First.Def.Model)), quoted(modelName(m.Step.Def.Model)))
}

func agentReasons(p Plan, roles map[string]RoleDef, found *reasons) {
	first := map[string]keyStep{}
	refused := map[string]bool{}
	for _, task := range p.Tasks {
		ownersRefused := map[string]bool{}
		for i, step := range task.Steps {
			role, ok := roles[step.Role]
			switch {
			case !ok:
			case AgentOf(task.ID, i+1, step).Owner():
				if role.Model == "" || ownersRefused[step.Role] {
					continue
				}
				ownersRefused[step.Role] = true
				found.add(agentModel, task.ID, func() string {
					return fmt.Sprintf("step %d of task %s names %s, whose model %s is not the owner's (%s); the owner runs on its own model.",
						i+1, task.ID, quoted(step.String()), quoted(role.Model), modelName(""))
				})
			case step.Key != "":
				at := keyStep{Task: task.ID, Place: i + 1, Role: step.Role, Def: role}
				was, seen := first[step.Key]
				if !seen {
					first[step.Key] = at
					continue
				}
				if refused[step.Key] || role.Model == was.Def.Model {
					continue
				}
				refused[step.Key] = true
				mismatch := keyMismatch{Key: step.Key, First: was, Step: at}
				found.add(agentModel, task.ID, mismatch.reason)
			}
		}
	}
}

func modelName(model string) string {
	if model == "" {
		return "the default model"
	}
	return model
}

func wordList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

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

func cycles(tasks []Task) (found [][]string) {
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
	return found
}

func components(needs [][]int) (component []int, count int) {
	const unvisited = -1
	order := make([]int, len(needs))
	low := make([]int, len(needs))
	onStack := make([]bool, len(needs))
	component = make([]int, len(needs))
	for i := range order {
		order[i] = unvisited
	}
	var stack []int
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
	panic(fmt.Sprintf("plan: task %d leads back to itself by no need inside its component", task))
}

// Supported refuses multiple sinks (Sinks), multiple merging tasks (Merging), task owners, parts
// and bindings to another issue's workflow (Task.IssueRef), invalid owner keys, repeated roles
// within a task, missing implementers and steps that read a pull request before their
// implementer. It also refuses an implementation-type step after the implementer, whose agent
// does that task's retro, and every public join of steps (Step.Together), with another reason for
// a join that holds a role outside runsTogether. Types come from RolesOf, including roles the
// plan defines.
//
// Several tasks and their needs are supported: independent tasks run concurrently, and dependent
// tasks start after their inputs pass their own steps, before attestation. A dependent task with
// no implementation-type step may omit the implementer: Legion opens its pull request and its
// owner does its retro. The one sink's work merges as the issue's.
//
// Other keys name the agents of their steps (AgentOf). Unjoined steps may otherwise appear in any
// order. A task with no steps uses the project's defaults, which pass these same checks.
// Each kind of refusal is bounded by reasons.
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
	roles := RolesOf(p, d)
	for _, task := range p.Tasks {
		taskReasons(task, roles, &found)
	}
	return found.refusals()
}

func taskReasons(t Task, roles map[string]RoleDef, found *reasons) {
	if t.Owner != "" {
		found.yet(taskOwner, t.ID, func() string { return fmt.Sprintf("task %s names owner.", t.ID) })
	}
	if t.PartOf != "" {
		found.yet(taskPartOf, t.ID, func() string { return fmt.Sprintf("task %s is a part of task %s.", t.ID, t.PartOf) })
	}
	if t.IssueRef != "" {
		found.yet(taskIssue, t.ID, func() string { return fmt.Sprintf("task %s binds workflow %s.", t.ID, quoted(t.IssueRef)) })
	}
	if t.NamesSteps() {
		stepReasons(t, roles, found)
	}
}
