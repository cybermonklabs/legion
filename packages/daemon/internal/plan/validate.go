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

// RefusalsWithDefaults judges tasks without steps against the steps their project runs.
func RefusalsWithDefaults(p Plan, d Deployment, defaults []Step) []Refusal {
	return append(supportedWithDefaults(p, d, defaults), validateWithDefaults(p, d, defaults)...)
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

// Quoted is word as a reason of a plan's refusal quotes it (quoted), for a reason written outside
// this package, as every reason of a plan quotes the plan's words, within MostQuotedBytes and with
// a URL's credentials removed, so the one rule holds every word a refusal of a plan quotes.
func Quoted(word string) string { return quoted(word) }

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

// recordForm is the end of each refusal of a role's name or a role's type outside the one form
// Dispatch's step record takes for them (claim.IsRoleName).
const recordForm = "is not of the form [a-z][a-z0-9-]* with at most 32 characters: Dispatch's step record takes no other."

// cause is the kind of a cause of a refusal, one for each reason Supported and Validate write.
// reasons bounds each kind apart, so no kind of cause pushes another out of the answer.
type cause int

// The kinds, in the order the checks find them. One gives one reason in a plan at most (no task
// block); the others give one for each item.
const (
	neededMerges cause = iota
	taskOwner
	taskPartOf
	taskIssue
	acceptanceNoKey
	stepKey
	roleTwice
	noImplementer
	readsNoPullRequest
	neededNoPullRequest
	readsBeforeImplementer
	implementationAfter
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
	needsItself
	ownerAndSteps
	invalidAttests
	waitCycle
	undefinedOwner
	causes // how many kinds there are
)

// causeWords is each kind as the reason that counts the rest of it names it.
var causeWords = [causes]string{
	neededMerges:           "tasks another task needs that say merges",
	taskOwner:              "tasks that name owner",
	taskPartOf:             "tasks that are a part of another task",
	taskIssue:              "tasks that bind another issue's workflow",
	acceptanceNoKey:        "steps that name acceptance with no key",
	stepKey:                "steps that name a key this release does not take",
	roleTwice:              "roles a task names at two steps",
	noImplementer:          "tasks with no step implementer that have a step of the type implementation",
	readsNoPullRequest:     "steps that read a pull request in a task with no step implementer that needs no task",
	neededNoPullRequest:    "tasks with no pull request that another task needs",
	readsBeforeImplementer: "steps that read a pull request before their task's step implementer",
	implementationAfter:    "steps of the type implementation after the step implementer",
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
	ownerAndSteps:          "tasks that name both an owner and steps",
	invalidAttests:         "attestation references that name no executable task in this plan",
	waitCycle:              "cycles of task event waits",
	undefinedOwner:         "sub-owner roles that neither the deployment nor the plan defines",
	needsItself:            "sets of tasks that need each other",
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
// plan defines, refused once for each role at the first step of each task that names it; then one
// cycle of each set of tasks that need each other
// (cycles), named by its first task in id order with the chain from that task. A type no list
// holds, and a role with no type or no model, are taken. It refuses no plan for a step the plan
// lacks, and it holds a role's prompt to no bound of its own. The other refusals of a plan no
// release carries out need an attribute or a block that Supported refuses in this release, so the
// release that lifts that refusal adds them here. Its reasons are bounded as reasons bounds each
// kind.
func Validate(p Plan, d Deployment) []Refusal {
	return validateWithDefaults(p, d, DefaultSteps())
}

func validateWithDefaults(p Plan, d Deployment, defaults []Step) []Refusal {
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
			attributes := "steps, owner, merges or issue"
			if slices.Contains(element.Names, "attests") {
				attributes = "steps, owner, merges, issue or attests"
			}
			return fmt.Sprintf("task block %s is an element of task %s: it stands under %s. "+
				"Legion does not carry out an element, so an element names no %s, and %s names %s.",
				element.ID, element.Of, under, attributes, element.ID, wordList(element.Names))
		})
	}
	for _, task := range p.Tasks {
		if task.Owner == "" || task.Owner == string(claim.RoleArchitect) {
			continue
		}
		if _, ok := roles[task.Owner]; !ok {
			found.add(undefinedOwner, task.ID, func() string {
				return fmt.Sprintf("task %s names sub-owner role %s, which neither the deployment nor the plan defines.", task.ID, quoted(task.Owner))
			})
		}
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
					"a task can need only a task of this plan, and an issue waits for another issue by a blocked_by link between the two, which dispatch issue blocker add makes.", task.ID, quoted(word), quoted(issueOf(word)))
			})
		}
		for _, word := range task.AttestsUnresolved {
			found.add(invalidAttests, task.ID, func() string {
				return fmt.Sprintf("task %s attests %s, which names no executable task of this plan.", task.ID, quoted(word))
			})
		}
		for _, word := range task.AttestsOutsideIssue {
			found.add(invalidAttests, task.ID, func() string {
				return fmt.Sprintf("task %s attests %s, which names work outside this issue.", task.ID, quoted(word))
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
	}
	sets := cycles(p.Tasks)
	for _, cycle := range sets {
		found.add(needsItself, cycle[0], func() string {
			return fmt.Sprintf("task %s needs itself: %s.", cycle[0], chainOf(cycle))
		})
	}
	if len(sets) == 0 {
		waitCycleReasons(p, roles, defaults, &found)
	}
	return found.refusals()
}

// numberedRoleRefusals adds to found a refusal for each role the plan defines, in the order of its
// role blocks, whose name is the name Legion gives a second or later agent of another role
// (claim.NumberedAgentRole), of Legion's (claim.Roles), of the deployment's (d, Legion's roles of a
// step among them) or of the plan's own, or a second or later agent of which Legion would name as
// a role of the deployment: an agent of each role would hold one claim token, and so one slot and
// one session. The settings loader refuses such a name among the deployment's own roles (config's
// readRoles), so the deployment's roles alone give no refusal here.
func numberedRoleRefusals(p Plan, d Deployment, found *reasons) {
	if len(p.Roles) == 0 {
		return
	}
	const held = ", so an agent of each role would hold one claim."
	deployment := slices.Sorted(maps.Keys(d.Roles))
	names := make([]claim.Role, 0, len(claim.Roles)+len(deployment)+len(p.Roles))
	names = append(names, claim.Roles...)
	names = append(names, claim.RoleSubOwner)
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

// planAgent is an agent a plan gives: the role it is an agent of, and its name.
type planAgent struct {
	role string
	name claim.Agent
}

// planAgents is the first, role-named slot of each role p defines, in role-block order.
// Pure validation cannot see the lasting names NameAgents reserves. The workflow checks the
// actual effective slots after assigning names with AssignedSlotRefusals.
func planAgents(p Plan) []planAgent {
	agents := make([]planAgent, 0, len(p.Roles))
	for _, role := range p.Roles {
		agents = append(agents, planAgent{role: role.Name, name: claim.Agent(role.Name)})
	}
	return agents
}

// slotReasons checks Kubernetes physical slot names and each supplied agent's slot volumes
// against the operator's pod volumes. Pure Validate supplies the plan roles' first slots;
// the workflow supplies actual effective slots after naming.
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

// ghReasons adds to found, where d's runtime keeps a claim's GitHub directory beside the claim's
// files as `<claim>-gh` (Deployment.GHDirBesideFiles; claim.GHDirSuffix), a refusal for each
// name of the issue that would take the path of another agent's directory, since the claim of the
// role named so writes its own file there and the later of the two to launch fails: each role p
// defines named `<n>-gh` where `<n>` is a built-in claim role, a deployment-defined role or one of
// the supplied agents, in role-block order; then each supplied agent `<n>` where d defines a role
// `<n>-gh`. Built-in step roles that hold no claim, such as acceptance, reserve no directory.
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

// roleReasons adds to found Validate's causes in the roles p defines, in the document's order and,
// for each role, in this order: a name outside the record's form (claim.IsRoleName), a name of a
// role of d or of Legion's (IsLegionName), and a type that is set and outside that form.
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

// modelReasons adds to found Validate's causes in the models of roles, each role a step names as
// RolesOf answers it: each role whose model d does not list (Lists), at the first step of each task
// that names it, in task and step order; then each role p defines that no step names, whose model d
// does not list, in the document's order.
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

// keyStep is one step of a key's agent: its task, its place in the task (from 1), and its role,
// by name and as the plan's roles answer it.
type keyStep struct {
	Task  string
	Place int
	Role  string
	Def   RoleDef
}

// keyMismatch is a step whose key names one agent (AgentOf) with the key's first step, and whose
// role runs on another model than that step's role: one agent runs on one model.
type keyMismatch struct {
	Key         string
	First, Step keyStep
}

// reason is the mismatch in the words Validate refuses it with, each of its two steps named by its
// place and its task, and each word of the plan quoted (quoted).
func (m keyMismatch) reason() string {
	at := func(s keyStep) string { return fmt.Sprintf("step %d of task %s", s.Place, s.Task) }
	return fmt.Sprintf("the key %s names one agent for %s at %s and %s at %s, whose roles run on two models (%s, %s); one agent runs on one model.",
		quoted(m.Key), quoted(m.First.Role), at(m.First), quoted(m.Step.Role), at(m.Step),
		quoted(modelName(m.First.Def.Model)), quoted(modelName(m.Step.Def.Model)))
}

// agentReasons adds Validate's causes in the agents of p's steps in task and step order. It
// refuses each key's first model mismatch once, and each task owner's first step of
// each role on a model other than the owner's default. Undefined roles are refused separately.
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

// modelName is a model as a reason writes it: "" is the default model.
func modelName(model string) string {
	if model == "" {
		return "the default model"
	}
	return model
}

// wordList is words joined as a sentence lists them: "a", "a and b", "a, b and c".
func wordList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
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
// packages/envoy/internal/dispatch/specgraph). So the check takes time linear in the tasks and
// their needs, and a set gives one reason however many cycles run through it, where a search from
// each task of a set would follow each of its needs once for each task, quadratic on a ring of
// tasks, and Dispatch takes an owner's plan of 10,000 of them. Each cycle starts at its set's
// first task, and the cycles are in the order of those tasks' ids. A need is a task id
// (FromBlocks); one that names no task of tasks closes no cycle. A task joins at most one search,
// so the searches follow each need at most once; TestTheCheckOfCyclesTakesTimeLinearInThePlan
// holds the check to its thread's CPU time on a ring of 40,000 tasks.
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
	return found
}

// components numbers the strongly connected components of the graph in which task i needs each
// task of needs[i], by Tarjan's algorithm kept on explicit stacks, so a chain of 10,000 needs
// costs no call stack: component[i] is task i's component, of count in all.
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

// Supported refuses task owners, parts and bindings to another issue's workflow (Task.IssueRef),
// invalid owner keys, repeated roles within a task, missing implementers where a step has the type
// implementation, steps that read a pull request in a task that has none, a task with none that
// another task needs, and steps that read a pull request before their implementer. It also refuses
// an implementation-type step after the implementer, whose agent does that task's retro. Types
// come from RolesOf, including roles the plan defines.
//
// Several tasks and their needs are supported: independent tasks run concurrently, and dependent
// tasks start after their inputs pass their own steps, before attestation. A task with no
// implementation-type step may omit the implementer, and its owner does its retro: Legion opens
// the pull request of one that needs another, and one that needs none has no pull request, so it
// pushes nothing a task that needs it could join. Each task of the top level that no task needs
// merges by itself, and so does a task whose block says `merges`, whether or not another task
// needs it (Merging); a task that needs one starts from its merge (the workflow's needsDone).
//
// Other keys name the agents of their steps (AgentOf). Steps may otherwise appear in any order.
// A task with no steps uses the project's defaults, which pass these same checks.
// Each kind of refusal is bounded by reasons.
func Supported(p Plan, d Deployment) []Refusal {
	return supportedWithDefaults(p, d, DefaultSteps())
}

func supportedWithDefaults(p Plan, d Deployment, defaults []Step) []Refusal {
	var found reasons
	neededBy := map[string][]string{}
	for _, task := range p.Tasks {
		for _, need := range task.Needs {
			neededBy[need] = append(neededBy[need], task.ID)
		}
	}
	roles := RolesOf(p, d)
	for _, task := range p.Tasks {
		taskReasons(task, neededBy[task.ID], roles, &found)
		steps := StepsOf(task, defaults)
		if task.Owner == "" && len(neededBy[task.ID]) > 0 && len(task.Needs) == 0 && !slices.ContainsFunc(steps, func(step Step) bool { return step.Role == "implementer" }) {
			found.yet(neededNoPullRequest, task.ID, func() string {
				return fmt.Sprintf("task %s has no step implementer and needs no task, so it has no pull request, and a task that needs it has no work of it to join.", task.ID)
			})
		}
	}
	return found.refusals()
}

// taskReasons adds Supported's causes in one task to found: its attributes first, then its steps
// (stepReasons), each step's role as roles (RolesOf) answers it. neededBy is each task that needs
// t. A task that says `merges` merges by itself whether or not another task needs it: a task that
// needs it starts from its merge (the workflow's needsDone).
func taskReasons(t Task, neededBy []string, roles map[string]RoleDef, found *reasons) {
	// A task has an owner or steps, never both (R14): the owner's parts are its work, so no step
	// of its own runs. This refusal holds in every release, so it says no "yet".
	if t.Owner != "" && t.NamesSteps() {
		found.add(ownerAndSteps, t.ID, func() string {
			return fmt.Sprintf("task %s names both an owner and steps: a task is a sub-owner's, with parts and no steps of its own, or it runs its own steps.", t.ID)
		})
	} else if t.Owner != "" {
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

// readsPullRequest is each role whose step reads the pull request of its task: the tester and the
// reviewer judge its head, and the owner's acceptance reads the evidence of it. In a task with an
// implementer, that is the pull request the implementer's step opens, and the implementer's move on
// waits for it (the workflow's guard hasOpenOrMergedPR), so such a step before the implementer's
// has no pull request to read, and this release refuses it. A task that needs other tasks and has
// no step of the type implementation gets its pull request from Legion (the daemon's
// openTaskPullRequest), and its steps read that one: their work attests the work of the tasks it
// needs. A task that needs no task and has no implementer has no pull request (needsPullRequest).
// A role of the deployment reports pass or fail and reads no pull request, so it needs no
// implementer before it. The role decides, never the step's type.
var readsPullRequest = map[string]bool{"tester": true, "reviewer": true, "acceptance": true}

// needsPullRequest is each role of readsPullRequest whose step has nothing to judge in a task with
// no pull request: the owner's acceptance there judges the issue against its goal, such as the
// work a root's children land.
var needsPullRequest = map[string]bool{"tester": true, "reviewer": true}

// stepReasons adds Supported's causes in the steps of t to found, in this order: each step that
// names the key owner on a role but acceptance, or acceptance with a key but owner or with none, in
// step order; each role named at two steps, at its first two; no implementer in a task that has a
// step of the type implementation, named by its first such step; in a task with no implementer
// that needs no task, each step whose role needs a pull request (needsPullRequest), in step order;
// each step of a role that reads a pull request before the task's implementer step, in step order,
// named by its word as the plan writes it; and each step after the implementer's whose role defs
// (RolesOf) gives the type implementation, in step order. A task with no implementer has none of
// the last two causes. The owner does the accepting step, so a key on it but owner would name
// another agent.
func stepReasons(t Task, defs map[string]RoleDef, found *reasons) {
	firstAt := map[string]int{}
	var roles []string // each role once, in the order of its first step
	secondAt := map[string]int{}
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
	if implementerAt == 0 {
		// The first step of the type implementation, 0 for none: a task may lack the implementer
		// only where it has none, as record.StoredPlan.Implements and record.OwnersRetro read it,
		// so its owner does its retro.
		implementsAt := slices.IndexFunc(t.Steps, func(step Step) bool { return defs[step.Role].Type == TypeImplementation }) + 1
		if implementsAt > 0 {
			found.yet(noImplementer, t.ID, func() string {
				return fmt.Sprintf("task %s has no step implementer and names %s at step %d, a step of the type implementation: a task with no step implementer has no step of that type in this release.",
					t.ID, quoted(t.Steps[implementsAt-1].Role), implementsAt)
			})
		}
		if len(t.Needs) > 0 {
			return
		}
		for i, step := range t.Steps {
			if needsPullRequest[step.Role] {
				found.yet(readsNoPullRequest, t.ID, func() string {
					return fmt.Sprintf("step %d of task %s names %s, whose step reads a pull request, and task %s has no step implementer and needs no task, so it has no pull request to read.",
						i+1, t.ID, quoted(step.String()), t.ID)
				})
			}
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
		case at > implementerAt && step.Role != "implementer" && defs[step.Role].Type == TypeImplementation:
			found.yet(implementationAfter, t.ID, func() string {
				return fmt.Sprintf("task %s names %s at step %d, a step of the type implementation after the step implementer at step %d, and Legion's retro is done by the implementer in this release.",
					t.ID, quoted(step.Role), at, implementerAt)
			})
		}
	}
}

// waitCycleReasons checks event waits rather than treating every dependency as a wait for a merge:
// an attester must be able to start before the merge that awaits its own report.
func waitCycleReasons(p Plan, roles map[string]RoleDef, defaults []Step, found *reasons) {
	complex := false
	for _, task := range p.Tasks {
		if task.PartOf != "" || task.Merges || task.AttestsSpecified {
			complex = true
			break
		}
	}
	if !complex {
		return
	}
	n := len(p.Tasks)
	at := make(map[string]int, n)
	parts := make([][]int, n)
	merging := make(map[string]bool, n)
	for i, task := range p.Tasks {
		at[task.ID] = i
	}
	for _, id := range Merging(p.Tasks) {
		merging[id] = true
	}
	for i, task := range p.Tasks {
		if parent, ok := at[task.PartOf]; task.PartOf != "" && ok {
			parts[parent] = append(parts[parent], i)
		}
	}
	// For each task: start, last pass, finish, merge, attestation, inherited inputs.
	const kinds = 6
	edges := make([][]int, n*kinds)
	labels := make([]string, n*kinds)
	start, pass, finish, merge, evidence, inputs := 0, n, 2*n, 3*n, 4*n, 5*n
	for i, task := range p.Tasks {
		labels[start+i] = task.ID + " start"
		labels[pass+i] = task.ID + " pass"
		labels[finish+i] = task.ID + " finish"
		labels[merge+i] = task.ID + " merge"
		labels[evidence+i] = task.ID + " attestations"
		labels[inputs+i] = task.ID + " inputs"
	}
	done := func(i int) int {
		if merging[p.Tasks[i].ID] {
			return merge + i
		}
		return finish + i
	}
	for i, task := range p.Tasks {
		steps := StepsOf(task, defaults)
		implements := slices.ContainsFunc(steps, func(step Step) bool { return roles[step.Role].Type == TypeImplementation })
		var attesting []int
		previous := start + i
		for pos, step := range steps {
			node := len(edges)
			edges = append(edges, []int{previous})
			labels = append(labels, fmt.Sprintf("%s step %d", task.ID, pos+1))
			previous = node
			if typ := roles[step.Role].Type; step.Role != "acceptance" && step.Key != "owner" && (typ == TypeTesting || typ == TypeReview) {
				attesting = append(attesting, node)
			}
		}
		edges[pass+i] = append(edges[pass+i], previous)
		edges[finish+i] = append(edges[finish+i], pass+i, evidence+i)
		edges[evidence+i] = append(edges[evidence+i], inputs+i)
		if parent, ok := at[task.PartOf]; task.PartOf != "" && ok {
			edges[start+i] = append(edges[start+i], start+parent)
			edges[inputs+i] = append(edges[inputs+i], inputs+parent)
			edges[pass+parent] = append(edges[pass+parent], done(i))
			edges[evidence+parent] = append(edges[evidence+parent], evidence+i)
		}
		targets := map[string]bool{}
		if len(attesting) > 0 {
			switch {
			case implements:
				targets[task.ID] = true
			case task.AttestsSpecified:
				for _, id := range task.Attests {
					targets[id] = true
				}
			default:
				pending := slices.Clone(task.Needs)
				seen := map[string]bool{}
				for len(pending) > 0 {
					id := pending[len(pending)-1]
					pending = pending[:len(pending)-1]
					if seen[id] {
						continue
					}
					seen[id] = true
					j, ok := at[id]
					if !ok {
						continue
					}
					input := p.Tasks[j]
					if slices.ContainsFunc(StepsOf(input, defaults), func(step Step) bool {
						return roles[step.Role].Type == TypeImplementation
					}) {
						targets[id] = true
					}
					pending = append(pending, input.Needs...)
					for _, child := range parts[j] {
						pending = append(pending, p.Tasks[child].ID)
					}
				}
			}
		}
		for _, id := range slices.Sorted(maps.Keys(targets)) {
			if j, ok := at[id]; ok {
				edges[evidence+j] = append(edges[evidence+j], attesting...)
				if i != j {
					edges[finish+i] = append(edges[finish+i], done(j))
				}
			}
		}
		for _, id := range task.Needs {
			j, ok := at[id]
			if !ok {
				continue
			}
			edges[inputs+i] = append(edges[inputs+i], evidence+j)
			if merging[id] && !targets[id] {
				edges[start+i] = append(edges[start+i], merge+j)
			} else {
				edges[start+i] = append(edges[start+i], pass+j)
			}
			edges[merge+i] = append(edges[merge+i], done(j))
		}
		edges[merge+i] = append(edges[merge+i], finish+i)
	}
	component, count := components(edges)
	first := make([]int, count)
	members := make([]int, count)
	self := make([]bool, count)
	for i := range edges {
		c := component[i]
		if members[c] == 0 || labels[i] < labels[first[c]] {
			first[c] = i
		}
		members[c]++
		self[c] = self[c] || slices.Contains(edges[i], i)
	}
	parent := make([]int, len(edges))
	for i := range parent {
		parent[i] = -1
	}
	for c := range count {
		if members[c] == 1 && !self[c] {
			continue
		}
		path := cycleFrom(edges, component, parent, first[c])
		words := make([]string, 0, min(len(path), MostReasons)+1)
		for _, node := range path[:min(len(path), MostReasons)] {
			words = append(words, labels[node])
		}
		if len(path) > MostReasons {
			words = append(words, fmt.Sprintf("%d more waits", len(path)-MostReasons))
		}
		task := strings.Fields(labels[path[0]])[0]
		found.add(waitCycle, task, func() string {
			return fmt.Sprintf("task %s has a cycle of waits: %s.", task, strings.Join(words, " waits for "))
		})
	}
}
