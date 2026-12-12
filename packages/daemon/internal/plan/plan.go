// Package plan is the plan the owner of an issue gives Legion: its tasks, the steps of each task,
// the roles those steps name, and the two checks a plan passes before Legion takes it — Validate,
// what Legion cannot carry out in any release, and Supported, what this release does not carry
// out yet. It reads the blocks of one version of the plan document, each task block in its place
// and each need as the task it names (FromBlocks, Places), compares two versions (ChangedTasks),
// judges a later version's change of a running task (RunningChange), and judges whether the one
// that gives a version writes each task it changes (OwnershipRefusals); it holds no store and
// calls nothing.
//
// It imports no package that imports the configuration loader or the workflow, so both the
// configuration loader, which reads a project's default steps with this grammar and these checks,
// and the workflow, which walks the line they make (Line), can import it.
package plan

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Type is the type of work a role does. Legion records it on each step and reads it for the
// return of a failed step's work, the commit a review step is given and the retro, and for
// nothing else.
type Type string

// The types Legion's list starts with; a deployment adds its own in its `role_types`.
const (
	TypeDesign         Type = "design"
	TypePlanning       Type = "planning"
	TypeImplementation Type = "implementation"
	TypeTesting        Type = "testing"
	TypeReview         Type = "review"
)

// Step is one step of a task: the role whose agent does it, the key of that agent, which is
// empty for a fresh agent, and whether it runs together with the step before it.
type Step struct {
	Role, Key string
	// Together says that the step runs together with the step at the place before it, which a
	// plan writes as JoinMark between the two steps' words (`tester+reviewer`): true for each step
	// of a join but its first, false for every other step, the first step of a task among them.
	// Each step of a join keeps its own place, its own role and its own phase (Line), and the join
	// stands at the phase of its first step.
	Together bool
}

// String is the step's own word as a plan writes it: `role`, or `role:key`, never the JoinMark
// that joins it to the step before it (Written gives the plan's words with it).
func (s Step) String() string {
	if s.Key == "" {
		return s.Role
	}
	return s.Role + ":" + s.Key
}

// Agent is who does one step: the owner of the task (Key "owner"), the agent of a key (Key set,
// Task "" and Place 0), or, for a step with no key, an agent of that step alone (Key "", Task and
// Place set). Two steps have one agent exactly when their Agent values are equal, so the steps of
// one key are one agent in any task, and a return to a step with no key finds the agent it had.
type Agent struct {
	Key   string
	Task  string
	Place int
}

// AgentID is an agent in one string, the identity a start names it by and a claim records the
// agent of its session by: `key:<key>` for the agent of a key, and `step:<place>:<task>` for the
// agent of a step with no key, its place first, so no task id can make two agents one string. Two
// agents are one exactly when their AgentIDs are equal. "" names no agent. It is not the agent's
// name (claim.Agent), which is the last part of its claim's token and which two agents of an issue
// can hold in turn.
type AgentID string

// ID is the identity of a (AgentID).
func (a Agent) ID() AgentID {
	if a.Key != "" {
		return AgentID("key:" + a.Key)
	}
	return AgentID("step:" + strconv.Itoa(a.Place) + ":" + a.Task)
}

// Key is the key of the agent id names, and false for the agent of a step with no key and for "",
// which names no agent.
func (id AgentID) Key() (string, bool) {
	key, ok := strings.CutPrefix(string(id), "key:")
	return key, ok && key != ""
}

// StoredAgentName is the name of the agent of a step whose agent key is key and whose stored name
// is stored. A step of the key owner names no agent, since its agent is the issue's own architect,
// whatever architect runs now (record.OwnerClaim), named by the issue's key and no name on the
// issue; every other step holds its stored name.
func StoredAgentName(key string, stored claim.Agent) claim.Agent {
	if (Agent{Key: key}).Owner() {
		return ""
	}
	return stored
}

// AgentOf is the agent of step place (from 1) of task, whose step is s.
func AgentOf(task string, place int, s Step) Agent {
	if s.Key != "" {
		return Agent{Key: s.Key}
	}
	return Agent{Task: task, Place: place}
}

// Owner says whether a is the owner of its task.
func (a Agent) Owner() bool { return a.Key == "owner" }

// DefaultTask is the id of the one task of an issue whose owner gives no plan, or whose
// experiment's group takes none, which runs the project's default steps.
const DefaultTask = "default"

// Task is one `plan_task` block of a plan that Legion carries out, a task at the top or a part of a
// task (Places), as FromBlocks reads it.
type Task struct {
	// ID is the block's id, which every record of the task's steps names.
	ID string
	// Needs are the tasks this task needs, each by its id, in the order the block writes them:
	// FromBlocks reads each `needs` word, a reference to a block or a word, as the id of the task
	// it names, moves a word that names an element to ElementNeeds, keeps a reference into another
	// issue in OutsideIssue, and keeps any other word that names no task in Unresolved.
	Needs []string
	// ElementNeeds are the `needs` words that name an element of the plan (Plan.Elements), in the
	// block's order, as FromBlocks leaves them. Legion does not carry out an element, so no task
	// waits for one, and Validate refuses each one.
	ElementNeeds []string
	// Unresolved are the `needs` words that name no task of the plan and no element of it, and are
	// no reference into another issue, in the block's order, as FromBlocks leaves them; Validate
	// refuses each one.
	Unresolved []string
	// OutsideIssue are the `needs` words that are `dispatch://` references into an issue other
	// than the plan's, in the block's order, as FromBlocks leaves them: a task needs only tasks of
	// its own plan, and an issue waits for another issue by a link between the two issues.
	// Validate refuses each one.
	OutsideIssue []string
	// PartOf is the task this task is a part of, "" for a task at the top (Places): what Legion
	// carries out. Owner is `owner` as the block writes it, "" when unset.
	PartOf, Owner string
	// ParentRef is who the block's parent is, as the read gave it at the version: before
	// Dispatch serves the tree, the reference its `parent` writes, whole, "" for none. It names a
	// parent of any document, so it tells two parents apart where PartOf is "" for both, such as
	// two requirements. The record stores it with the task (record.PlanTask.ParentRef), and a later
	// version is compared with it (sameParent), so a running task's parent does not change.
	ParentRef string
	// MissingParent is the id the block's `parent` names (ParentOf) where no block of the version
	// holds that id, as FromBlocks leaves it: a block of the plan's document that the version lacks,
	// or a heading's, which the version Dispatch gives holds no id of. The block is then a task at
	// the top, and Validate refuses it.
	MissingParent string
	// Merges is `merges`: true unless the block leaves the attribute out or writes `false`.
	Merges bool
	// Steps are the steps the block names, in order; none where its `steps` has no word or it has
	// no `steps`, and then the task runs the project's default steps (StepsOf).
	Steps []Step
	// Text is the block's text, which says what each step must do and which a later version
	// changes a task by (ChangedTasks).
	Text string
}

// NamesSteps says whether t's block names a step at all.
func (t Task) NamesSteps() bool { return len(t.Steps) > 0 }

// Sinks returns the sorted IDs of tasks that no task needs. A need is a task ID (FromBlocks).
// Use Merging to find which tasks merge. A needed task that says it merges is in Merging but not
// in Sinks. A part that no task needs is in Sinks but not in Merging unless it says it merges.
func Sinks(tasks []Task) []string {
	needed := neededIDs(tasks)
	var sinks []string
	for _, task := range tasks {
		if !needed[task.ID] {
			sinks = append(sinks, task.ID)
		}
	}
	slices.Sort(sinks)
	return sinks
}

// neededIDs returns the set of task IDs that any task needs.
func neededIDs(tasks []Task) map[string]bool {
	needed := map[string]bool{}
	for _, task := range tasks {
		for _, id := range task.Needs {
			needed[id] = true
		}
	}
	return needed
}

// RoleDef is a role a step can name: its name, its type, and, for Legion's own roles of a step,
// the phase it runs as (RunsAs). How a step runs is decided by its role's name alone, so a role
// of the deployment leaves Phase empty and runs as phase.Step.
type RoleDef struct {
	Name  string
	Type  Type
	Phase phase.Phase
}

// Plan is one version of an owner's plan document as Legion reads it.
type Plan struct {
	ArtifactID string
	Version    int
	// Tasks are the document's `plan_task` blocks that Legion carries out, the tasks at the top
	// and the parts, in its order.
	Tasks []Task
	// Elements are the document's `plan_task` blocks that are elements of a task, in its order.
	// They are no tasks: FromBlocks reads them to move a task's `needs` word that names one
	// (elementNeeds), and Validate refuses what one names; nothing else reads them.
	Elements []Element
	// RoleBlocks are the names of the roles the plan defines, one for each `plan_role` block, in
	// the document's order.
	RoleBlocks []string
}

// Deployment is what the deployment gives a plan: the roles a step can name, by name, which are
// Legion's own (BuiltinRoles) and each role the deployment's settings define.
type Deployment struct{ Roles map[string]RoleDef }

// Defines says whether a step of the deployment can name role: one of Legion's own step roles or a
// role its settings define. A role it does not define is one a daemon restarted without, whose
// step no role may start (the workflow's Walk.lostAt) and whose claim no message reaches.
func (d Deployment) Defines(role string) bool {
	_, defined := d.Roles[role]
	return defined
}

// CommitsInPhase reports whether a claim of role commits to the issue's shared working copy in its
// phase. A step whose role is of type review — the reviewer, and any review role the deployment
// defines — commits nothing in its phase, so its phase task adopts no working copy, though it
// works in that checkout as every other role does and its turn still holds another claim's
// adoption. Every other role that works the checkout commits in its phase. The project controller
// works no checkout and commits nothing.
func (d Deployment) CommitsInPhase(role claim.Role) bool {
	if role == claim.RoleController {
		return false
	}
	if def, ok := d.Roles[string(role)]; ok {
		return def.Type != TypeReview
	}
	return role != claim.RoleReviewer
}

// ReviewsRecordedHead selects the review workers, the roles CommitsInPhase reads as committing
// nothing, never the owning architect or project controller: each is told the recorded head and
// base it reviews at launch, its role-init prepares them, and its process is replaced when the
// recorded head moves, as the built-in reviewer's is.
func (d Deployment) ReviewsRecordedHead(role claim.Role) bool {
	return role != claim.RoleArchitect && role != claim.RoleController && !d.CommitsInPhase(role)
}

// Refusal is one reason Legion does not take a plan: the task it names, "" for a cause of the
// whole plan, and the reason as the owner reads it.
type Refusal struct{ Task, Reason string }

// Giver is who gives a version of a plan: "" for the owner of the issue, the architect of its
// tree, else the id of the task whose sub-owner gives it. Each may change only the tasks it writes
// (OwnershipRefusals, WriterOf).
type Giver string

// Element is a `plan_task` block that stands under a task with no sub-owner, or under an element
// (Places). A planner writes it as the guide of the steps after it, and Legion does not carry it
// out, so it names no `steps`, `owner` or `merges` (Validate).
type Element struct {
	// ID is the block's id, Of the task it is an element of, and Under the block it stands
	// directly under: Of, or an element of Of.
	ID, Of, Under string
	// Names are the attributes the block names that only a task carries out, in the order
	// steps, owner, merges.
	Names []string
}

// BuiltinRoles is Legion's own roles of a step, each with its type: the planner, the implementer,
// the tester, the reviewer and acceptance, the owner's reading of the finished work. The
// architect, the merger and the controller are no roles of a step. The answer is a fresh map, so a
// caller that changes it leaves the next caller's answer whole.
func BuiltinRoles() map[string]RoleDef {
	roles := make(map[string]RoleDef, len(builtinRoles))
	for _, role := range builtinRoles {
		roles[role.Name] = role
	}
	return roles
}

// BuiltinRolesInOrder is BuiltinRoles in the order of today's line, the order an architect is told
// them in. The answer is a fresh slice, so a caller that changes it leaves the next caller's answer
// whole.
func BuiltinRolesInOrder() []RoleDef { return slices.Clone(builtinRoles) }

// builtinRoles is BuiltinRoles, listed in the order of today's line (BuiltinRolesInOrder). No
// check reads the order: a task names its steps in any order (Supported).
var builtinRoles = []RoleDef{
	{Name: "planner", Type: TypePlanning, Phase: phase.Planning},
	{Name: "implementer", Type: TypeImplementation, Phase: phase.Implementing},
	{Name: "tester", Type: TypeTesting, Phase: phase.Testing},
	{Name: "reviewer", Type: TypeReview, Phase: phase.Reviewing},
	{Name: "acceptance", Type: TypeReview, Phase: phase.Accepting},
}

// RunsAs is the phase a step of role runs as: each of Legion's five roles of a step the phase
// builtinRoles gives it, and any other name the phase step, as a step of a role the deployment
// defines runs, where the role that works the step is the one the plan names for it. It reads the
// role's name and nothing else, never its type or whether a deployment defines it (Defines): a
// role of the deployment whose type is review still runs as step.
func RunsAs(role string) phase.Phase {
	for _, builtin := range builtinRoles {
		if builtin.Name == role {
			return builtin.Phase
		}
	}
	return phase.Step
}

// nameWord is the grammar of a role and of a key.
var nameWord = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// JoinMark is what a plan writes between the words of two steps that run together
// (Step.Together), with no white space around it: `tester+reviewer`.
const JoinMark = "+"

// StepWords is word, one word of a plan's `steps` or one entry of a project's `default_steps`,
// cut into the words of the steps it names: at each JoinMark, so `tester+reviewer` is tester and
// reviewer, the second of which runs together with the first, and a word with no JoinMark is its
// one step. It is the one cut of a join, which ParseSteps and the configuration loader both read;
// it checks no word, since each reader holds each step's word to a grammar of its own.
func StepWords(word string) []string {
	return strings.Split(word, JoinMark)
}

// ParseSteps reads the words of a `steps` attribute: each word is one step, `role` or `role:key`,
// or two or more steps joined by JoinMark (StepWords), with no white space around it, which run
// together (Step.Together); a role and a key each match [a-z][a-z0-9-]*, with white space between
// two words. Text of no word is no step. The key `owner` is reserved for the owner of the task:
// the grammar takes it, and Supported says which keys, and which joins, this release carries out.
// The grammar bounds no length: Validate refuses a key longer than MostKeyBytes, the most an
// agent's name holds. A word with a JoinMark that does not stand between two steps (`tester+`,
// `+reviewer`, `tester++reviewer`) is refused, as a word outside the grammar of a step is.
func ParseSteps(text string) ([]Step, error) {
	words := strings.Fields(text)
	steps := make([]Step, 0, len(words)+strings.Count(text, JoinMark))
	for _, word := range words {
		for at, part := range StepWords(word) {
			role, key, keyed := strings.Cut(part, ":")
			if nameWord.MatchString(role) && (!keyed || nameWord.MatchString(key)) {
				steps = append(steps, Step{Role: role, Key: key, Together: at > 0})
				continue
			}
			if strings.Contains(word, JoinMark) {
				return nil, fmt.Errorf("the steps %q are no steps joined by %s: each is a role or a role:key, where each matches [a-z][a-z0-9-]*", quoted(word), JoinMark)
			}
			return nil, fmt.Errorf("the step %q is neither a role nor a role:key, where each matches [a-z][a-z0-9-]*", quoted(word))
		}
	}
	return steps, nil
}

// StepsOf is the steps task t runs: its own when its block names any, the project's defaults
// when it names neither steps nor a sub-owner, and none for the task of a sub-owner, whose
// work is its parts. The answer is t's or defaults' own slice, which the caller does not change.
func StepsOf(t Task, defaults []Step) []Step {
	if t.NamesSteps() {
		return t.Steps
	}
	if t.Owner == "" {
		return defaults
	}
	return nil
}

// WriterOf is the writer of task in p, who alone changes it: "" for a task of the top level,
// which the owner of the issue writes, else its PartOf, the task whose sub-owner writes it. A
// task p does not hold answers "".
func (p Plan) WriterOf(task string) Giver {
	if at := slices.IndexFunc(p.Tasks, func(t Task) bool { return t.ID == task }); at >= 0 {
		return Giver(p.Tasks[at].PartOf)
	}
	return ""
}

// Line is the phases a task walks: the phase each step runs as (RunsAs), in the steps' order, so
// step for a role the deployment defines, then Legion's own retro and merge where the task
// merges, which no plan names. Each step of a join has its phase too, so `tester+reviewer` is
// testing then reviewing on the line, and no phase stands for the join: it stands at the phase of
// its first step. The work of an issue merges once, at the end of the one task no task needs
// (Sinks), so that task alone has a retro and a merge, and a task another task needs is done at
// its last step.
func Line(steps []Step, merges bool) []phase.Phase {
	line := make([]phase.Phase, 0, len(steps)+2)
	for _, step := range steps {
		line = append(line, RunsAs(step.Role))
	}
	if !merges {
		return line
	}
	return append(line, phase.Retro, phase.Merging)
}

// CanMoveBack says whether from-to is a move back a task this release takes can make: to stands
// before from on the Line of some task that Supported and Validate take (Refusals), since a task
// moves back from a phase of its line to any phase before it (workflow's backwardRows). The set is
// read off those two checks, over every order of every choice of Legion's five roles and two roles
// of a deployment, so a later release whose checks take another line moves the set with them.
// A join is no other line: the steps of one walk the phases they walk unjoined (Line), so the
// joins Supported takes add no pair, and the set reads the steps unjoined. A step of a role the
// deployment defines runs as step wherever it stands, whatever its name, so two such roles of the
// type testing, which may stand before the implementer or after it, stand for every role a
// deployment defines, and make the pairs of step, step-step among them. In this release it holds
// 41 of the 57 pairs of phase.MovePairs. The other 16 are a move back of no line: each step phase,
// step among them, to retro or to merging, and retro to merging, since the retro and the merge end
// every line that holds them; and implementing to testing, reviewing or accepting, since every
// tester, reviewer and acceptance step comes after the implementer's (stepReasons). The
// configuration loader takes a hook's moves from this set alone (config's
// readHookMoves), so no hook names a move that never fires, and refuses each other pair with the
// reason MoveBackRefusal gives.
func CanMoveBack(from, to phase.Phase) bool {
	return movesBack()[phase.Pair(from, to)]
}

// MoveBackRefusal is why from-to, a pair of phase.MovePairs, is no move back CanMoveBack takes, and
// "" for a pair it takes. A pair of step is refused for its step while the set holds no pair of
// step (movesBackOfStep), which is while no task this release takes holds a step that runs as
// step; every other pair the set refuses is a move back of no line. The words stand here, beside
// the set, so a release whose checks move the set moves them with it; the configuration loader
// prints them when it refuses a hook that names the pair (config's readHookMoves).
func MoveBackRefusal(from, to phase.Phase) string {
	switch {
	case CanMoveBack(from, to):
		return ""
	case (from == phase.Step || to == phase.Step) && !movesBackOfStep():
		return "step is the phase a role the deployment defines runs as, and no task of this release holds a step of such a role"
	}
	return "retro and merging end every line, and every tester, reviewer and acceptance step comes after the implementer's"
}

// movesBackOfStep says whether CanMoveBack's set holds a pair of step: whether some task this
// release takes holds a step that runs as step, since the line of such a task puts that step
// before its retro, and the move from the retro back to it is in the set.
func movesBackOfStep() bool {
	for _, p := range phase.Order {
		if CanMoveBack(phase.Step, p) || CanMoveBack(p, phase.Step) {
			return true
		}
	}
	return false
}

// movesBack is CanMoveBack's set, each pair written "<from>-<to>" (phase.Pair), built at its
// first read.
var movesBack = sync.OnceValue(func() map[string]bool {
	roles := slices.Clone(builtinRoles)
	for _, name := range []string{"deployment-a", "deployment-b"} {
		roles = append(roles, RoleDef{Name: name, Type: TypeTesting})
	}
	d := Deployment{Roles: map[string]RoleDef{}}
	for _, role := range roles {
		d.Roles[role.Name] = role
	}
	found := map[string]bool{}
	var choose func(steps []Step)
	choose = func(steps []Step) {
		p := Plan{Tasks: []Task{{ID: DefaultTask, Steps: steps}}}
		if len(steps) > 0 && len(Refusals(p, d)) == 0 {
			// The plan's one task is the one no task needs, so it merges, and its line ends with
			// the retro and the merge; a task another task needs walks the same line without them.
			line := Line(steps, true)
			for at, from := range line {
				for _, to := range line[:at] {
					found[phase.Pair(from, to)] = true
				}
			}
		}
		for _, role := range roles {
			if slices.ContainsFunc(steps, func(step Step) bool { return step.Role == role.Name }) {
				continue
			}
			step := Step{Role: role.Name}
			if role.Name == "acceptance" {
				step.Key = "owner" // Supported takes acceptance with this key alone
			}
			choose(append(slices.Clone(steps), step))
		}
	}
	choose(nil)
	return found
})
