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

func Refusals(p Plan, d Deployment, roleFiles ...Refusal) []Refusal {
	var files reasons
	for _, file := range roleFiles {
		files.add(roleFile, file.Task, func() string { return file.Reason })
	}
	return slices.Concat(Supported(p, d), Validate(p, d), files.refusals())
}

func DefaultStepRefusals(steps []Step, d Deployment) []Refusal {
	d.DefaultSteps = true
	task := Task{ID: DefaultTask, Steps: steps}
	var sequence, joinKeys reasons
	defaultStepSequence(task, &sequence)
	defaultStepJoinKeys(task, &joinKeys)
	return slices.Concat(sequence.refusals(), Validate(Plan{Tasks: []Task{task}}, d), joinKeys.refusals())
}

const MostReasons = 20

const MostQuotedBytes = 128

const MostKeyBytes = 32

func quoted(word string) string {
	kept, cut := redact.Bytes(word, MostQuotedBytes)
	if !cut {
		return kept
	}
	return fmt.Sprintf("%s… (cut from %d bytes)", kept, len(redact.URLCredentials(word)))
}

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
	taskOwner cause = iota
	taskPartOf
	taskIssue
	acceptanceNoKey
	stepKey
	roleTwice
	noImplementer
	readsBeforeImplementer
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
	roleFile
	causes
)

var causeWords = [causes]string{
	taskOwner:              "tasks that name owner",
	taskPartOf:             "tasks that are a part of another task",
	taskIssue:              "tasks that bind another issue's workflow",
	acceptanceNoKey:        "steps that name acceptance with no key",
	stepKey:                "steps that name a key this release does not take",
	roleTwice:              "roles a task names at two steps",
	noImplementer:          "tasks with no step implementer that need no task or have a step of the type implementation",
	readsBeforeImplementer: "steps that read a pull request before their task's step implementer",
	joinOff:                "joins of steps",
	joinRole:               "joins of a step of a role but the tester and the reviewer",
	noTaskBlock:            "plans with no task block",
	roleName:               "roles the plan defines whose name Dispatch's step record cannot hold",
	roleTaken:              "roles the plan defines whose name Legion defines already",
	roleType:               "roles the plan defines whose type Dispatch's step record cannot hold",
	numberedRole:           "roles the plan defines that share a name with an agent of another role",
	slotName:               "agents of the plan whose names Kubernetes cannot use for a physical slot",
	slotVolume:             "agents of the plan whose slot would collide with an operator volume in the earlier issue-pod layout",
	ghDirectory:            "names that would take the path of another agent's GitHub directory",
	unlistedModel:          "roles whose model the deployment does not list",
	agentModel:             "steps whose role runs on another model than their agent's",
	missingParent:          "task blocks whose parent no typed block of the version holds",
	elementNames:           "elements that name steps, owner, merges or issue",
	elementNeed:            "needs that name an element",
	unresolvedNeed:         "needs that name no task of this plan",
	outsideIssueNeed:       "needs that name another issue",
	undefinedRole:          "roles that neither Legion, the plan nor the repository's .legion/roles defines",
	longKey:                "keys longer than an agent's name",
	joinKey:                "keys that two steps of one join name",
	needsItself:            "sets of tasks that need each other",
	roleFile:               "role files of the issue's repository that define no role",
}

type reasons struct {
	named        []namedReason
	found        [causes]int
	last         [causes]int
	defaultSteps bool
}

func undefinedRoleWords(defaultSteps bool) string {
	if !defaultSteps {
		return "which neither Legion, the plan nor the repository's .legion/roles defines"
	}
	return "which is none of the roles of Legion's a project's default steps may name (" + defaultStepRoleNames() + ")"
}

func defaultStepRoleNames() string {
	names := make([]string, len(builtinRoles))
	for i, role := range builtinRoles {
		names[i] = role.Name
	}
	return strings.Join(names, ", ")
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
			words := causeWords[named.kind]
			if named.kind == undefinedRole && r.defaultSteps {
				words = "roles of no step a project's default steps may name (" + defaultStepRoleNames() + ")"
			}
			refusals = append(refusals, Refusal{Reason: fmt.Sprintf(
				"Legion leaves out %d more of the %s: this answer names the first %d.", left, words, MostReasons)})
		}
	}
	return refusals
}

func Validate(p Plan, d Deployment) []Refusal {
	found := reasons{defaultSteps: d.DefaultSteps}
	if len(p.Tasks) == 0 {
		found.add(noTaskBlock, "", func() string { return noTask })
		return found.refusals()
	}
	roles := RolesOf(p, d)
	roleReasons(p, &found)
	numberedRoleRefusals(p, d, &found)
	if d.PodSlots || len(d.PodVolumes) != 0 || d.GHDirBesideFiles {
		agents := planAgents(p, d)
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
	unread := make(map[string]bool, len(d.Unread))
	for _, name := range d.Unread {
		unread[name] = true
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
			if _, ok := roles[step.Role]; ok || refused[step.Role] || unread[step.Role] {
				continue
			}
			refused[step.Role] = true
			found.add(undefinedRole, task.ID, func() string {
				return fmt.Sprintf("step %d of task %s names the role %s, %s.", i+1, task.ID, quoted(step.Role), undefinedRoleWords(d.DefaultSteps))
			})
		}
	}
	sets := cycles(p.Tasks)
	for _, cycle := range sets {
		found.add(needsItself, cycle[0], func() string {
			return fmt.Sprintf("task %s needs itself: %s.", cycle[0], chainOf(cycle))
		})
	}
	return found.refusals()
}

func numberedRoleRefusals(p Plan, d Deployment, found *reasons) {
	own := roleNames(p, d)
	if len(own) == 0 {
		return
	}
	stepRoles := slices.Sorted(maps.Keys(d.Roles))
	names := make([]claim.Role, 0, len(claim.Roles)+len(stepRoles)+len(own))
	names = append(names, claim.Roles...)
	for _, name := range stepRoles {
		names = append(names, claim.Role(name))
	}
	for _, name := range own {
		names = append(names, claim.Role(name))
	}
	numbered := claim.NumberedAgentRoles(own, names)
	for i, name := range own {
		if of, ok := numbered[name]; ok {
			found.add(numberedRole, "", func() string {
				return fmt.Sprintf("%s, the name Legion gives a second or later agent of the role %s, so an agent of each role would hold one claim.",
					planRole(name, i >= len(p.Roles)), quoted(string(of)))
			})
		}
	}
}

func roleNames(p Plan, d Deployment) []string {
	names := make([]string, 0, len(p.Roles)+len(d.Unread))
	for _, role := range p.Roles {
		names = append(names, role.Name)
	}
	return append(names, d.Unread...)
}

func planRole(name string, unread bool) string {
	if unread {
		return "the plan names the role " + quoted(name)
	}
	return "the plan defines the role " + quoted(name)
}

type planAgent struct {
	role string
	name claim.Agent
}

func planAgents(p Plan, d Deployment) []planAgent {
	names := roleNames(p, d)
	agents := make([]planAgent, 0, len(names))
	for _, name := range names {
		agents = append(agents, planAgent{role: name, name: claim.Agent(name)})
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
				return fmt.Sprintf("the role %s has the agent %s, whose slot in the earlier issue-pod layout would hold the volume %s, already named in runtime.kubernetes.pod.volumes; these names remain reserved for the controller and earlier issue pods.",
					quoted(agent.role), quoted(string(agent.name)), quoted(volume))
			})
		}
	}
}

func ghReasons(p Plan, d Deployment, agents []planAgent, found *reasons) {
	if !d.GHDirBesideFiles {
		return
	}
	others := map[string]bool{}
	for _, role := range claim.Roles {
		others[string(role)] = true
	}
	for _, agent := range agents {
		others[string(agent.name)] = true
	}
	for i, name := range roleNames(p, d) {
		if n, ok := strings.CutSuffix(name, claim.GHDirSuffix); ok && others[n] {
			found.add(ghDirectory, "", func() string {
				return fmt.Sprintf("%s, the name of the GitHub directory the tmux runtime keeps for the agent %s beside its files: "+
					"the claim of that role would write its file where the directory is, and the later of the two to launch fails.", planRole(name, i >= len(p.Roles)), quoted(n))
			})
		}
	}
}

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

func roleReasons(p Plan, found *reasons) {
	for _, role := range p.Roles {
		if !claim.IsRoleName(role.Name) {
			found.add(roleName, "", func() string {
				return fmt.Sprintf("the plan defines the role %s, whose name %s", quoted(role.Name), recordForm)
			})
		}
		if IsLegionName(role.Name) {
			found.add(roleTaken, "", func() string {
				return fmt.Sprintf("the plan defines the role %s, which Legion defines already; a role of a plan takes a name of its own.",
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

func (d Deployment) Lists(model string) bool {
	return model == "" || slices.Contains(d.Models, model)
}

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

func Supported(p Plan, _ Deployment) []Refusal {
	var found reasons
	tasks := slices.Clone(p.Tasks)
	slices.SortFunc(tasks, func(a, b Task) int { return strings.Compare(a.ID, b.ID) })
	for _, task := range tasks {
		taskReasons(task, &found)
	}
	return found.refusals()
}

func taskReasons(t Task, found *reasons) {
	if t.Owner != "" {
		found.yet(taskOwner, t.ID, func() string { return fmt.Sprintf("task %s names owner.", t.ID) })
	}
	if t.PartOf != "" {
		found.yet(taskPartOf, t.ID, func() string { return fmt.Sprintf("task %s is a part of task %s.", t.ID, t.PartOf) })
	}
	if t.IssueRef != "" {
		found.add(taskIssue, t.ID, func() string {
			return fmt.Sprintf("task %s binds workflow %s, and a task that binds a workflow names one role, not steps: give task %s one role in place of its steps, and name its prerequisites in needs.",
				t.ID, quoted(t.IssueRef), t.ID)
		})
	}
}

func defaultStepSequence(t Task, found *reasons) {
	first := make(map[string]int)
	var roles []string
	second := make(map[string]int)
	for i, step := range t.Steps {
		at := i + 1
		switch {
		case step.Role == "acceptance" && step.Key == "":
			found.yet(acceptanceNoKey, t.ID, func() string {
				return fmt.Sprintf("step %d of task %s names acceptance with no key, which asks for a fresh agent of the role acceptance.", at, t.ID)
			})
		case step.Key != "" && (step.Key == "owner") != (step.Role == "acceptance"):
			found.yet(stepKey, t.ID, func() string { return fmt.Sprintf("step %d of task %s names the key %s.", at, t.ID, quoted(step.Key)) })
		}
		if first[step.Role] == 0 {
			first[step.Role] = at
			roles = append(roles, step.Role)
		} else if second[step.Role] == 0 {
			second[step.Role] = at
		}
	}
	for _, role := range roles {
		if at := second[role]; at > 0 {
			found.yet(roleTwice, t.ID, func() string {
				return fmt.Sprintf("task %s names the role %s at steps %d and %d.", t.ID, quoted(role), first[role], at)
			})
		}
	}
	if implementer := first["implementer"]; implementer == 0 {
		found.yet(noImplementer, t.ID, func() string {
			return fmt.Sprintf("task %s has no step implementer and needs no task, so its steps have no work to read.", t.ID)
		})
	} else {
		for i, step := range t.Steps[:implementer-1] {
			switch step.Role {
			case "tester", "reviewer", "acceptance":
				found.yet(readsBeforeImplementer, t.ID, func() string {
					word := quoted(step.String())
					return fmt.Sprintf("step %d of task %s names %s, and no step before it names the role implementer, whose pull request %s reads; a role of the issue's plan that reports pass or fail needs none.",
						i+1, t.ID, word, word)
				})
			}
		}
	}
	for _, j := range joins(t.Steps) {
		found.yet(joinOff, t.ID, func() string {
			return fmt.Sprintf("task %s runs the steps %s together, at steps %d to %d.", t.ID, quoted(j.word()), j.at, j.last())
		})
		if slices.ContainsFunc(j.steps, func(step Step) bool { return step.Role != "tester" && step.Role != "reviewer" }) {
			found.yet(joinRole, t.ID, func() string {
				return fmt.Sprintf("task %s runs the steps %s together, at steps %d to %d, and this release runs together the steps of the tester and the reviewer alone.",
					t.ID, quoted(j.word()), j.at, j.last())
			})
		}
	}
}

func defaultStepJoinKeys(task Task, found *reasons) {
	for _, j := range joins(task.Steps) {
		counts := make(map[string]int)
		var duplicateKeys []string
		for _, step := range j.steps {
			if step.Key != "" {
				counts[step.Key]++
				if counts[step.Key] == 2 {
					duplicateKeys = append(duplicateKeys, step.Key)
				}
			}
		}
		for _, key := range duplicateKeys {
			found.add(joinKey, task.ID, func() string {
				return fmt.Sprintf("task %s runs the steps %s together, and %d of them name the key %s: the steps of one key are one agent, which does one step at a time.",
					task.ID, quoted(j.word()), counts[key], quoted(key))
			})
		}
	}
}
