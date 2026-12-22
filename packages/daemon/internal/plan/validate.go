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

// Refusals is every reason Legion does not take p whatever the plan in force: Supported's, what
// this release does not carry out yet, then Validate's, what no release can, then roleFiles, one
// reason for each role file of the issue's repository that defines no role (register_plan's read
// of them). Each check bounds its own kinds (reasons), and the three share none, so joining their
// reasons bounds each kind of the refusal. The configuration loader's check of a project's default
// steps and CanMoveBack read it here; register_plan uses RegistrationRefusals, because it can also
// read the steps held by a previous version, and its workflow then judges attestation
// (UnattestedSince) and each qualified need against the composition.
func Refusals(p Plan, d Deployment, roleFiles ...Refusal) []Refusal {
	return slices.Concat(Supported(p, d), Validate(p, d), roleFileRefusals(roleFiles))
}

// RegistrationRefusals is Refusals for register_plan, which also passes roleFiles. It leaves wait
// validation of executable plans to selection, where the exact stored steps are known. An
// unsupported plan will never reach selection, so diagnose its waits here as well.
func RegistrationRefusals(p Plan, d Deployment, roleFiles ...Refusal) []Refusal {
	unsupported := Supported(p, d)
	return slices.Concat(unsupported, validate(p, d, len(unsupported) != 0), roleFileRefusals(roleFiles))
}

// roleFileRefusals is one reason for each of roleFiles, bounded as its own kind (reasons).
func roleFileRefusals(roleFiles []Refusal) []Refusal {
	var files reasons
	for _, file := range roleFiles {
		files.add(roleFile, file.Task, func() string { return file.Reason })
	}
	return files.refusals()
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

// The kinds, in the order the checks find them. Some give one reason in a plan at most (no task
// block); the others give one for each item.
const (
	taskOwner cause = iota
	taskPartOf
	taskIssue
	acceptanceNoKey
	stepKey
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
	undefinedRole
	longKey
	joinKey
	needsItself
	waitsAttester
	waitsCycle
	qualifiedNoBlock
	qualifiedOtherProject
	qualifiedOutsideComposition
	qualifiedNoIssueRecord
	qualifiedNoSelectedPlan
	qualifiedMissingTask
	qualifiedWrongDocument
	neededTaskRemoved
	unattested
	roleFile
	causes // how many kinds there are
)

// causeWords is each kind as the reason that counts the rest of it names it.
var causeWords = [causes]string{
	taskOwner:                   "tasks that name owner",
	taskPartOf:                  "tasks that are a part of another task",
	taskIssue:                   "tasks that bind another issue's workflow",
	acceptanceNoKey:             "steps that name acceptance with no key",
	stepKey:                     "steps that name a key this release does not take",
	noImplementer:               "tasks with no step implementer that need no task or have a step of the type implementation",
	readsBeforeImplementer:      "testing or review steps before the last implementation step",
	joinOff:                     "joins of steps",
	joinRole:                    "joins of a step of a role but the tester and the reviewer",
	noTaskBlock:                 "plans with no task block",
	roleName:                    "roles the plan defines whose name Dispatch's step record cannot hold",
	roleTaken:                   "roles the plan defines whose name Legion defines already",
	roleType:                    "roles the plan defines whose type Dispatch's step record cannot hold",
	numberedRole:                "roles the plan defines that share a name with an agent of another role",
	slotName:                    "agents of the plan whose names Kubernetes cannot use for a physical slot",
	slotVolume:                  "agents of the plan whose slot would hold a volume of the name of an operator's pod volume",
	ghDirectory:                 "names that would take the path of another agent's GitHub directory",
	unlistedModel:               "roles whose model the deployment does not list",
	agentModel:                  "steps whose role runs on another model than their agent's",
	missingParent:               "task blocks whose parent no typed block of the version holds",
	elementNames:                "elements that name steps, owner, merges or issue",
	elementNeed:                 "needs that name an element",
	unresolvedNeed:              "needs that name no task of this plan",
	undefinedRole:               "roles that neither Legion, the plan nor the repository's .legion/roles defines",
	longKey:                     "keys longer than an agent's name",
	joinKey:                     "keys that two steps of one join name",
	needsItself:                 "sets of tasks that need each other",
	waitsAttester:               "attesting steps that need a waiter on the merge they attest",
	waitsCycle:                  "cycles of plan waits",
	qualifiedNoBlock:            "qualified needs that name no block",
	qualifiedOtherProject:       "qualified needs served by another project's daemon",
	qualifiedOutsideComposition: "qualified needs outside the composition",
	qualifiedNoIssueRecord:      "qualified needs the daemon has no issue record for",
	qualifiedNoSelectedPlan:     "qualified needs of issues with no selected plan",
	qualifiedMissingTask:        "qualified needs of tasks missing from a selected plan",
	qualifiedWrongDocument:      "qualified needs of a document other than the selected plan",
	neededTaskRemoved:           "removals or replacements of tasks still needed by other issues",
	unattested:                  "tasks with a step of the type implementation that no step attests",
	roleFile:                    "role files of the issue's repository that define no role",
}

// A cause has its own limit so a frequent problem cannot hide a different one.
type reasons struct {
	named []namedReason
	found [causes]int // the causes of each kind found, named or not
	last  [causes]int // the place in named of each kind's last reason
	// defaultSteps is Deployment.DefaultSteps of the plan judged, which words the count of the
	// roles nobody defines (undefinedRoleWords).
	defaultSteps bool
}

// undefinedRoleWords is where a role a step names could come from, as a refusal of one nobody
// defines says it: Legion, the plan or the repository's role files for a plan an owner gives, and
// Legion's step roles alone for a project's default steps (Deployment.DefaultSteps).
func undefinedRoleWords(defaultSteps bool) string {
	if !defaultSteps {
		return "which neither Legion, the plan nor the repository's .legion/roles defines"
	}
	return "which is none of the roles of Legion's a project's default steps may name (" + defaultStepRoleNames() + ")"
}

// defaultStepRoleNames is Legion's roles of a step, the roles a project's default steps may name,
// as a refusal lists them, comma-separated.
func defaultStepRoleNames() string {
	names := make([]string, len(builtinRoles))
	for i, role := range builtinRoles {
		names[i] = role.Name
	}
	return strings.Join(names, ", ")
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

// QualifiedFault identifies why a qualified need did not resolve against the composition.
type QualifiedFault cause

const (
	// QualifiedNoBlock means the word names no block.
	QualifiedNoBlock QualifiedFault = QualifiedFault(qualifiedNoBlock)
	// QualifiedOtherProject means the referenced issue is served by another project's daemon.
	QualifiedOtherProject QualifiedFault = QualifiedFault(qualifiedOtherProject)
	// QualifiedOutsideComposition means the referenced issue is in a different tree.
	QualifiedOutsideComposition QualifiedFault = QualifiedFault(qualifiedOutsideComposition)
	// QualifiedNoIssueRecord means this daemon has no record for the referenced issue.
	QualifiedNoIssueRecord QualifiedFault = QualifiedFault(qualifiedNoIssueRecord)
	// QualifiedNoSelectedPlan means the referenced issue has not selected a plan.
	QualifiedNoSelectedPlan QualifiedFault = QualifiedFault(qualifiedNoSelectedPlan)
	// QualifiedMissingTask means the selected plan has no executable task with the referenced ID.
	QualifiedMissingTask QualifiedFault = QualifiedFault(qualifiedMissingTask)
	// QualifiedWrongDocument means the word refers to a document other than the selected plan.
	QualifiedWrongDocument QualifiedFault = QualifiedFault(qualifiedWrongDocument)
)

// QualifiedProblem records the consuming task and the endpoint the workflow could not resolve.
type QualifiedProblem struct {
	Task                    string
	SubjectRoot, TargetRoot string // Unknown roots are empty.
	Need                    QualifiedNeed
	Fault                   QualifiedFault
	PlanVersion             int    // For QualifiedMissingTask.
	PlanDocument            string // For QualifiedWrongDocument.
}

// QualifiedRefusals reports the first MostReasons problems of each fault and counts the rest.
func QualifiedRefusals(problems []QualifiedProblem) []Refusal {
	var found reasons
	for _, problem := range problems {
		found.add(cause(problem.Fault), problem.Task, problem.reason)
	}
	return found.refusals()
}

func (p QualifiedProblem) reason() string {
	const needs = "task %s needs %q: "
	word, issue := quoted(p.Need.Word), quoted(p.Need.Issue)
	switch p.Fault {
	case QualifiedNoBlock:
		return fmt.Sprintf(needs+"the reference into %s names no block.", p.Task, word, issue)
	case QualifiedOtherProject:
		return fmt.Sprintf(needs+"%s runs under the daemon of project %s.", p.Task, word, issue, quoted(claim.ProjectOfKey(p.Need.Issue)))
	case QualifiedOutsideComposition, QualifiedNoIssueRecord:
		var reason strings.Builder
		fmt.Fprintf(&reason, needs, p.Task, word)
		if p.Fault == QualifiedNoIssueRecord {
			reason.WriteString("this daemon holds no record of ")
			reason.WriteString(issue)
		} else {
			reason.WriteString(issue)
			reason.WriteString(" is outside this issue's composition")
		}
		if p.SubjectRoot != "" {
			fmt.Fprintf(&reason, ". This issue's tree is rooted at %s", quoted(p.SubjectRoot))
		}
		if p.TargetRoot != "" {
			fmt.Fprintf(&reason, ". The tree of %s is rooted at %s", issue, quoted(p.TargetRoot))
		}
		reason.WriteByte('.')
		return reason.String()
	case QualifiedNoSelectedPlan:
		return fmt.Sprintf(needs+"%s has no selected plan.", p.Task, word, issue)
	case QualifiedMissingTask:
		return fmt.Sprintf(needs+"version %d of the selected plan of %s has no task %s. "+
			"A planner element is not an executable task. A missing task is no work.", p.Task, word, p.PlanVersion, issue, quoted(p.Need.Task))
	case QualifiedWrongDocument:
		return fmt.Sprintf(needs+"the word does not name the selected plan document of %s, %q.", p.Task, word, issue, quoted(p.PlanDocument))
	default:
		panic("plan: unknown qualified fault")
	}
}

// NeededTaskRemoval records a removed or replaced task and its unfinished consumer in another issue.
type NeededTaskRemoval struct{ Issue, Task, NeederIssue, NeederTask string }

// NeededTaskRemovedRefusals reports up to MostReasons rejected removals or replacements and counts the rest.
func NeededTaskRemovedRefusals(removals []NeededTaskRemoval) []Refusal {
	var found reasons
	for _, removal := range removals {
		found.add(neededTaskRemoved, removal.Task, func() string {
			return fmt.Sprintf("this version removes or replaces task %s of %s, which task %s of %s still needs. That task is not done.",
				removal.Task, removal.Issue, removal.NeederTask, removal.NeederIssue)
		})
	}
	return found.refusals()
}

// Validate is what Legion cannot carry out in any release: a plan with no task; each role the plan
// defines whose name or type Dispatch's step record cannot hold, or whose name Legion holds already
// (IsLegionName), and each role the plan defines that would share a name with an agent of another
// role (numberedRoleRefusals), in the order of its role blocks; each role whose
// model the deployment does not list, at the first step of each task that names it, or for the
// whole plan where no step names it; each agent (AgentOf) whose steps name roles of two models,
// once, and each role the key owner does at a step of a task whose model is not the
// owner's, at its first such step; each task block whose `parent` names an id of the plan's
// document that no typed block of the version holds (Task.MissingParent), in the document's order;
// each element that names `steps`, `owner`, `merges` or `issue` (Element.Names), in the document's
// order, since Legion does not carry out an element; for each task, each `needs` word that names an
// element (Task.ElementNeeds), then each unresolved local need (Task.Unresolved), then each step
// whose key is longer than MostKeyBytes and each step that names a role neither d nor the
// plan defines, refused once for each role at the first step of each task that names it, then each
// key that two or more steps of one join name (joinKeyReasons); then one cycle of each set of tasks
// that need each other (cycles), named by its first task in id order with the chain from that
// task. If ordinary needs pass, it also refuses cycles among the events those needs order
// (waitReasons). Qualified needs are resolved by the workflow against the composition, not by
// Validate. A type of that form, whatever word it is, and a role with no type or no model, are
// taken. It refuses a plan for no step the plan lacks: an implementation task that no step attests
// is the workflow's to judge against the plan in force (Unattested, UnattestedSince). It holds a
// role's prompt to no bound of its own. The key of a join is judged here although Supported
// refuses every public join in this release, so that no release takes such a key. The other
// refusals of a plan no release carries out need an attribute or a block that Supported refuses in
// this release, so the release that lifts that refusal adds them here. Its reasons are bounded as
// reasons bounds each kind.
func Validate(p Plan, d Deployment) []Refusal {
	return validate(p, d, true)
}

func validate(p Plan, d Deployment, checkWaits bool) []Refusal {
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
					"Legion does not carry out an element, so a task cannot need one.", task.ID, quoted(word), elements[neededID(word)].Of)
			})
		}
		for _, word := range task.Unresolved {
			found.add(unresolvedNeed, task.ID, func() string {
				return fmt.Sprintf("task %s needs %s, which names no task of this plan.", task.ID, quoted(word))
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
		joinKeyReasons(task, &found)
	}
	needs := indexedNeeds(p.Tasks)
	sets := cycles(p.Tasks, needs)
	for _, cycle := range sets {
		found.add(needsItself, cycle[0], func() string {
			return fmt.Sprintf("task %s needs itself: %s.", cycle[0], chainOf(cycle))
		})
	}
	if checkWaits && len(sets) == 0 && found.found[elementNeed] == 0 && found.found[unresolvedNeed] == 0 &&
		found.found[undefinedRole] == 0 {
		waitReasons(p.Tasks, needs, func(task Task) []WaitStep {
			steps := StepsOf(task, defaultSteps)
			resolved := make([]WaitStep, len(steps))
			for i, step := range steps {
				resolved[i] = WaitStep{Step: step, Type: roles[step.Role].Type}
			}
			return resolved
		}, &found)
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

// numberedRoleRefusals adds to found a refusal for each role the plan defines or names unread
// (roleNames), in that order, whose name is the name Legion gives a second or later agent of
// another role (claim.NumberedAgentRoles, one pass over the names): of Legion's (claim.Roles, and
// d's roles of a step) or of the plan's own. An agent of each role would hold one claim token, and
// so one slot and one session.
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

// roleNames is the name of each role p defines, in the order of its role blocks, then each role d
// has not read yet (Deployment.Unread), in the order the steps name them: the roles whose names the
// checks of a name judge. A name at a place of len(p.Roles) or later is one not read yet.
func roleNames(p Plan, d Deployment) []string {
	names := make([]string, 0, len(p.Roles)+len(d.Unread))
	for _, role := range p.Roles {
		names = append(names, role.Name)
	}
	return append(names, d.Unread...)
}

// planRole is how a reason names the role name: one the plan defines, or, where unread, one a step
// names that the plan has not read yet (roleNames), for which no reason claims a definition.
func planRole(name string, unread bool) string {
	if unread {
		return "the plan names the role " + quoted(name)
	}
	return "the plan defines the role " + quoted(name)
}

// planAgent is an agent a plan gives: the role it is an agent of, and its name.
type planAgent struct {
	role string
	name claim.Agent
}

// planAgents is the first, role-named slot of each role p defines or names unread (roleNames).
// Pure validation cannot see the lasting names NameAgents reserves. The workflow checks the
// actual effective slots after assigning names with AssignedSlotRefusals.
func planAgents(p Plan, d Deployment) []planAgent {
	names := roleNames(p, d)
	agents := make([]planAgent, 0, len(names))
	for _, name := range names {
		agents = append(agents, planAgent{role: name, name: claim.Agent(name)})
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
// files as `<claim>-gh` (Deployment.GHDirBesideFiles; claim.GHDirSuffix), a refusal for each role
// p defines named `<n>-gh` where `<n>` is a built-in claim role or one of the supplied agents, in
// role-block order, since the claim of the role named so writes its own file at the path of `<n>`'s
// directory and the later of the two to launch fails. Built-in step roles that hold no claim, such
// as acceptance, reserve no directory.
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
// for each role, in this order: a name outside the record's form (claim.IsRoleName), a name of
// Legion's (IsLegionName), and a type that is set and outside that form. A type is a label: any
// word of that form is taken.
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
// each role on a model other than the owner's default. A step of a role roles lacks is passed over:
// an undefined role is refused separately, and a role not read yet (Deployment.Unread) has a model
// no one knows, so a key's steps of known roles are compared among themselves.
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

func indexedNeeds(tasks []Task) [][]int {
	index := make(map[string]int, len(tasks))
	for i, task := range tasks {
		index[task.ID] = i
	}
	needs := make([][]int, len(tasks))
	for i, task := range tasks {
		for _, id := range task.Needs {
			if needed, ok := index[id]; ok {
				needs[i] = append(needs[i], needed)
			}
		}
	}
	return needs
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
func cycles(tasks []Task, needs [][]int) (found [][]string) {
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
// invalid owner keys, repeated roles within a task, missing implementers and steps that read a pull
// request before their implementer. It also refuses an implementation-type step after the
// implementer, whose agent does that task's retro, and every public join of steps (Step.Together),
// with another reason for a join that holds a role outside runsTogether. Types come from RolesOf,
// including roles the plan defines.
//
// Several tasks and their needs are supported: independent tasks run concurrently, and dependent
// tasks start after their inputs pass their own steps, before attestation. A dependent task with
// no implementation-type step may omit the implementer: Legion opens its pull request and its
// owner does its retro. Each task that merges by itself (Merging) merges as its own pull request,
// however many such tasks the plan holds.
//
// Other keys name the agents of their steps (AgentOf). Unjoined steps may otherwise appear in any
// order. A task with no steps uses the project's defaults, which pass these same checks.
// Each kind of refusal is bounded by reasons.
func Supported(p Plan, d Deployment) []Refusal {
	var found reasons
	roles := RolesOf(p, d)
	for _, task := range p.Tasks {
		taskReasons(task, roles, &found)
	}
	return found.refusals()
}

// taskReasons adds Supported's causes in one task to found: its attributes first, then its steps
// (stepReasons), each step's role as roles (RolesOf) answers it.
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
