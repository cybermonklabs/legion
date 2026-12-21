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
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Type is the type of work a role does. Legion records it on each step and reads it for the
// return of a failed step's work, the commit a review step is given and the retro, and, for a
// role a plan or the deployment defines, the App the role acts as (for a plan's role: the
// implement App for implementation, the review App for every other type or none) and the role a
// token_command is told (appauth.LeaseRoleFor), and for nothing else.
type Type string

// The types Legion's list starts with; a deployment adds its own in its `role_types`.
const (
	TypeDesign         Type = "design"
	TypePlanning       Type = "planning"
	TypeImplementation Type = "implementation"
	TypeTesting        Type = "testing"
	TypeReview         Type = "review"
)

// BuiltinTypes is Legion's five types, in the order a refusal lists them. The answer is a fresh
// slice.
func BuiltinTypes() []Type {
	return []Type{TypeDesign, TypePlanning, TypeImplementation, TypeTesting, TypeReview}
}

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
	// ParentRef is who the block's parent is, as the read gave it at the version: the reference its
	// `parent` attribute writes, whole, "" for none. It names a parent of any document, so it tells
	// two parents apart where PartOf is "" for both, such as two requirements. No row stores it:
	// the plan document is its one source, read again at the version in force before a later
	// version's fact (intake.PlanGiven.Held), and a later version is compared with that read
	// (sameParent), so a running task's parent does not change.
	ParentRef string
	// IssueRef is the canonical issue reference a declaration binds to, kept as qualified source
	// information, not a stored execution handle. Supported refuses it until selection is built.
	IssueRef string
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

// RoleDef is a role a step can name: its name, its type, for Legion's own roles of a step the
// phase it runs as (RunsAs), and the model and the harness its agent starts on. How a step runs is
// decided by its role's name alone, so a role of the deployment leaves Phase empty and runs as
// phase.Step.
type RoleDef struct {
	Name  string
	Type  Type
	Phase phase.Phase
	// Model is the model its agent starts with: "" for the deployment's default model.
	Model string
	// Backend is the harness its agent runs on, in the words of runtime.Backend: "omp" or
	// "claude".
	Backend string
}

// PlanRole is one `plan_role` block: the role's name (the block's id), its type, its model (""
// names none, and the role's agent starts on the default model), and its prompt (the block's
// text).
type PlanRole struct {
	Name   string
	Type   Type
	Model  string
	Prompt string
}

// planRoleBackend is the harness of every role a plan defines: a role of a plan runs on Oh My Pi
// (runtime.BackendOmp's word), and no setting changes it. It is also the harness BuiltinRoles
// gives Legion's own roles, which the settings can change (config.Config.Deployment).
const planRoleBackend = "omp"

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
	// Roles are the roles the plan defines, one for each `plan_role` block, in the document's
	// order.
	Roles []PlanRole
}

// Deployment is what the deployment gives a plan: the roles a step can name, by name, which are
// Legion's own (BuiltinRoles) and each role the deployment's settings define
// (config.Config.Deployment), with each role an issue's plan defines where a reader of that issue
// adds them (RolesOf), and the models a role may name. The owner of a task runs on the default
// model, as every role of Legion's does, so a step of the key owner is held to that model
// (agentReasons).
type Deployment struct {
	Roles map[string]RoleDef
	// Models are the raw model names the deployment accepts (Lists), never printed by Listed.
	Models []string
	// ModelsShown is the safe display list from config.Config.ModelsShown, in Models order.
	// Listed prints only this list, never falling back to raw Models when it is omitted.
	ModelsShown []string
	// PodVolumes are the names of the operator's volumes every issue pod carries
	// (runtime.kubernetes.pod.volumes), none under a runtime that builds no pods: a slot of an
	// agent of a plan whose volume takes one of them is refused (slotReasons).
	PodVolumes []string
	// PodSlots says whether agents need Kubernetes-compatible physical slot names, even when
	// the operator supplies no pod volumes. Other runtimes keep the shared role-name grammar.
	PodSlots bool
	// GHDirBesideFiles says whether the runtime keeps a claim's GitHub directory beside the claim's
	// files, named `<claim>-gh` (the tmux runtime's runtime.GHConfigDir), where the claim of a role
	// `<n>-gh` writes its own file at the path of agent `<n>`'s directory (ghReasons).
	GHDirBesideFiles bool
}

// Source is whose definition a role's name takes for one issue (RoleOf).
type Source int

const (
	// SourceNone: nobody defines the name.
	SourceNone Source = iota
	// SourceLegion: the name is one of Legion's own (IsLegionName), which no plan and no
	// deployment redefines.
	SourceLegion
	// SourcePlan: the issue's plan in force defines the role.
	SourcePlan
	// SourceDeployment: the deployment's settings define the role, and the issue's plan does not.
	SourceDeployment
)

// SourceOf is the one rule of whose definition a role's name takes for one issue, which every
// reader of a role asks, through RoleOf or directly where it holds no definition but the fact
// (appauth.AppRoleFor): a name of Legion's own (IsLegionName) is Legion's, whatever a plan or the
// deployment says; else the issue's plan in force, where it defines the role (planned); else the
// deployment, where its settings define the role (deployed); else nobody's. A plan's role is read
// before the deployment's role of its name, so an issue keeps its plan's role when the deployment
// later takes the name, until a version of its plan changes it. Validate refuses a version that
// defines a name the deployment holds already, so the order decides nothing for a version that is
// judged.
func SourceOf(name string, planned, deployed bool) Source {
	switch {
	case IsLegionName(name):
		return SourceLegion
	case planned:
		return SourcePlan
	case deployed:
		return SourceDeployment
	}
	return SourceNone
}

// Overrides is whether the issue's plan in force takes name over the deployment's settings: it
// defines a role of that name (planned) and the name is none of Legion's, which is SourceOf's
// answer where the deployment holds the name too. Such a role takes neither the deployment's role
// of its name nor any setting the deployment keys by its name (its harness in worker_backends, its
// bound in worker_stall_backstop_hours, a hook's roles), so a reader of one of those settings asks
// this first.
func Overrides(name string, planned bool) bool {
	return SourceOf(name, planned, true) == SourcePlan
}

// RoleOf is the definition a role's name takes for one issue, by SourceOf: the role the issue's
// plan in force defines (planned, nil where it defines none), of its type and its model on Oh My
// Pi, and none of the settings the deployment keys by its name; else d's role of that name. For a
// name of Legion's it answers d's definition where d holds one (the five roles of a step), else a
// RoleDef of the name alone (the architect, the merger, the controller). Like a role of the
// deployment, a role of the plan names no phase: its step runs as step (RunsAs).
func RoleOf(name string, planned *PlanRole, d Deployment) (RoleDef, Source) {
	def, deployed := d.Roles[name]
	source := SourceOf(name, planned != nil, deployed)
	switch source {
	case SourceLegion:
		if !deployed {
			def = RoleDef{Name: name}
		}
	case SourcePlan:
		def = RoleDef{Name: name, Type: planned.Type, Model: planned.Model, Backend: planRoleBackend}
	}
	return def, source
}

// RolesOf resolves each plan role once and keeps unchanged deployment definitions as they are.
// Its fresh map is safe for callers to change.
func RolesOf(p Plan, d Deployment) map[string]RoleDef {
	planned := rolesByName(p)
	roles := make(map[string]RoleDef, len(d.Roles)+len(planned))
	maps.Copy(roles, d.Roles)
	for name, role := range planned {
		roles[name], _ = RoleOf(name, &role, d)
	}
	return roles
}

// Defines says whether a step of the deployment can name role: one of Legion's own step roles or a
// role its settings define, or, where a reader adds them (RolesOf), a role an issue's plan defines.
// A role it does not define is one a daemon restarted without, whose step no role may start (the
// workflow's Walk.lostAt) and whose claim no message reaches.
func (d Deployment) Defines(role string) bool {
	_, defined := d.Roles[role]
	return defined
}

// CommitsInPhase reports whether a claim of role commits to the issue's shared working copy in its
// phase, where planned is the role of role's name the plan in force of the claim's issue defines
// (nil where it defines none). The type of the role's definition decides, and the plan's role
// decides over d's role of its name (Overrides), as RoleOf has it decide every other part of the
// role; a name of Legion's is never the plan's. A step whose role is of type review — the
// reviewer, any review role the deployment defines and any review role the issue's plan defines —
// commits nothing in its phase, so its phase task adopts no working copy, though it works in that
// checkout as every other role does and its turn still holds another claim's adoption. Every other
// role that works the checkout commits in its phase: a role of any other type, of the plan or of
// the deployment, and a role nobody defines. The project controller works no checkout and commits
// nothing. RoleCommits is the reading of it for a claim of an issue.
func (d Deployment) CommitsInPhase(role claim.Role, planned *PlanRole) bool {
	if role == claim.RoleController {
		return false
	}
	if Overrides(string(role), planned != nil) {
		return planned.Type != TypeReview
	}
	if def, ok := d.Roles[string(role)]; ok {
		return def.Type != TypeReview
	}
	return role != claim.RoleReviewer
}

// ReviewsRecordedHead is whether role is a review worker (ReviewWorker) by its answer to
// CommitsInPhase with planned, the role of its name the plan in force of the claim's issue defines.
func (d Deployment) ReviewsRecordedHead(role claim.Role, planned *PlanRole) bool {
	return ReviewWorker(role, d.CommitsInPhase(role, planned))
}

// ReviewWorker selects the review workers by commits, role's answer to CommitsInPhase: the roles
// that commit nothing in their phase, never the owning architect or the project controller. Each
// is told the recorded head and base it reviews at launch, its role-init prepares them, and its
// process is replaced when the recorded head moves, as the built-in reviewer's is.
func ReviewWorker(role claim.Role, commits bool) bool {
	return role != claim.RoleArchitect && role != claim.RoleController && !commits
}

// RoleCommits is CommitsInPhase read for a claim of an issue: whether role commits in its phase on
// issue, with the role of its name the plan in force of issue defines, which decides over the
// deployment's (Deployment.CommitsOf builds it). It serves a reader that holds no read of the
// plan's role: a claim's machine for a launch whose spec carries no answer, which then writes its
// answer into the spec for the runtime, and the daemon's held messages. A reader that
// read the plan's role itself asks CommitsInPhase or ReviewsRecordedHead of that read. A nil
// RoleCommits reads Legion's built-in roles alone, as a Deployment with no roles and no plan does,
// and reads nothing.
type RoleCommits func(ctx context.Context, issue string, role claim.Role) (bool, error)

// CommitsOf is d's RoleCommits over read, the role the plan in force of an issue defines of a
// name and whether it defines one: CommitsInPhase of role with that role of the plan. A nil read
// reads no plan. A read that fails is the error, with no answer.
func (d Deployment) CommitsOf(read func(ctx context.Context, issue string, role claim.Role) (PlanRole, bool, error)) RoleCommits {
	return func(ctx context.Context, issue string, role claim.Role) (bool, error) {
		var planned *PlanRole
		if read != nil {
			defined, found, err := read(ctx, issue, role)
			if err != nil {
				return false, err
			}
			if found {
				planned = &defined
			}
		}
		return d.CommitsInPhase(role, planned), nil
	}
}

// InPhase is c's answer for role on issue (CommitsInPhase); a nil c answers for Legion's built-in
// roles alone and reads nothing.
func (c RoleCommits) InPhase(ctx context.Context, issue string, role claim.Role) (bool, error) {
	if c == nil {
		return Deployment{}.CommitsInPhase(role, nil), nil
	}
	return c(ctx, issue, role)
}

// ReviewsRecordedHead is whether role is a review worker on issue (ReviewWorker over InPhase). A
// read that fails is the error, with false.
func (c RoleCommits) ReviewsRecordedHead(ctx context.Context, issue string, role claim.Role) (bool, error) {
	commits, err := c.InPhase(ctx, issue, role)
	if err != nil {
		return false, err
	}
	return ReviewWorker(role, commits), nil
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
// out, so it names no `steps`, `owner`, `merges` or `issue` (Validate).
type Element struct {
	// ID is the block's id, Of the task it is an element of, and Under the block it stands
	// directly under: Of, or an element of Of.
	ID, Of, Under string
	// IssueRef keeps the source even when a non-executable element names it; Validate refuses it.
	IssueRef string
	// Names are the attributes the block names that only a task carries out, in the order
	// steps, owner, merges, issue.
	Names []string
}

// BuiltinRoles is Legion's own roles of a step, each with its type: the planner, the implementer,
// the tester, the reviewer and acceptance, the owner's reading of the finished work. Each runs on
// Oh My Pi, the harness of a role the settings put on no other (config.Config.Deployment gives
// each the harness `worker_backends` names). The architect, the merger and the controller are no
// roles of a step. The answer is a fresh map, so a caller that changes it leaves the next caller's
// answer whole.
func BuiltinRoles() map[string]RoleDef {
	roles := make(map[string]RoleDef, len(builtinRoles))
	for _, role := range builtinRoles {
		roles[role.Name] = role
	}
	return roles
}

// BuiltinRoleNames is the names of BuiltinRoles in byte order. The answer is the caller's own.
func BuiltinRoleNames() []string {
	names := make([]string, 0, len(builtinRoles))
	for _, role := range builtinRoles {
		names = append(names, role.Name)
	}
	slices.Sort(names)
	return names
}

// BuiltinRolesInOrder is BuiltinRoles in the order of today's line, the order an architect is told
// them in. The answer is a fresh slice, so a caller that changes it leaves the next caller's answer
// whole. It copies with append, not slices.Clone: the daemon's claim-read inventory runs it inside
// pods' step-role SQL and runs no call outside the daemon's own packages (textcheck/claimwalk).
func BuiltinRolesInOrder() []RoleDef {
	return append(make([]RoleDef, 0, len(builtinRoles)), builtinRoles...)
}

// builtinRoles is BuiltinRoles, listed in the order of today's line (BuiltinRolesInOrder). No
// check reads the order: a task names its steps in any order (Supported).
var builtinRoles = []RoleDef{
	{Name: "planner", Type: TypePlanning, Phase: phase.Planning, Backend: planRoleBackend},
	{Name: "implementer", Type: TypeImplementation, Phase: phase.Implementing, Backend: planRoleBackend},
	{Name: "tester", Type: TypeTesting, Phase: phase.Testing, Backend: planRoleBackend},
	{Name: "reviewer", Type: TypeReview, Phase: phase.Reviewing, Backend: planRoleBackend},
	{Name: "acceptance", Type: TypeReview, Phase: phase.Accepting, Backend: planRoleBackend},
}

// IsLegionName is whether name is a name Legion holds already, which no role of a plan and no role
// of the deployment takes: one of legionNames, the names LegionNames lists. It reads that one list,
// built from the lists LegionNames reads, so a name Legion adds to any of them is a name of
// Legion's from that release on. `owner` is none: it is the key of a task's owner, and a step's
// role and its key are two words, so a role named owner collides with nothing.
func IsLegionName(name string) bool {
	return slices.Contains(legionNames, name)
}

// legionNames is LegionNames' answer, built once, which IsLegionName reads.
var legionNames = LegionNames()

// LegionNames is every name Legion holds already (IsLegionName), in this order: a role of a claim
// (claim.Roles: the architect, the merger and the four roles of a step that are claims), the
// controller's role (claim.RoleController), the role of a task's sub-owner (claim.RoleSubOwner),
// each role of BuiltinRoles that is no role of a claim (acceptance), then each name an issue pod
// uses for itself (claim.PodNames), which no claim can be on. The configuration loader refuses
// each of them under `roles` (config's readRoles), and Validate refuses each as the name of a role
// of a plan. The answer is a fresh slice.
func LegionNames() []string {
	var names []string
	for _, role := range append(slices.Clone(claim.Roles), claim.RoleController, claim.RoleSubOwner) {
		names = append(names, string(role))
	}
	for _, def := range builtinRoles {
		if !slices.Contains(names, def.Name) {
			names = append(names, def.Name)
		}
	}
	for _, role := range claim.PodNames {
		names = append(names, string(role))
	}
	return names
}

// RunsAs is the phase a step of role runs as: each of Legion's five roles of a step the phase
// builtinRoles gives it, and any other name the phase step, as a step of a role the deployment or
// the plan defines runs, where the role that works the step is the one the plan names for it. It
// reads the role's name and nothing else, never its type or whether a deployment or a plan defines
// it (Defines): a role of the deployment or of the plan whose type is review still runs as step.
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
// the grammar takes it so Supported can check it against the role.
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

// DefaultStepWords is `default_steps` for a project that names none, as the file would write it:
// today's line up to the owner's acceptance, the tester and the reviewer running together on one
// head. With the retro and the merge Legion runs after them, that is today's seven phases
// (phase.Order). It is the one definition of the default steps: the configuration reads it for a
// project that names none (config's RunsByDefault), and the record the roles of the task default
// of a run with no plan rows (record.TodaysSteps), which walks them one after the other.
var DefaultStepWords = []string{"planner", "implementer", "tester+reviewer", "acceptance:owner"}

// defaultSteps is DefaultStepWords read as steps, once.
var defaultSteps = func() []Step {
	steps, err := ParseSteps(strings.Join(DefaultStepWords, " "))
	if err != nil {
		panic("plan: the default steps are outside the plan's grammar: " + err.Error())
	}
	return steps
}()

// DefaultSteps is DefaultStepWords as steps. The answer is the caller's own.
func DefaultSteps() []Step {
	return slices.Clone(defaultSteps)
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
// moves back from a phase of its line to any phase before it (workflow's backwardRows); or from
// and to are the phase of one step that returns to itself, which counts its return as that pair
// (phase.SameStepPhases). The set is read off those two checks, over every order of every choice
// of Legion's five roles and two roles of a deployment, each as the steps of a task that needs no
// task and of one that needs another, so a later release whose checks take another line moves the
// set with them. A join is no other line: the steps of one walk the phases they walk unjoined
// (Line), so the joins Supported takes add no pair, and the set reads the steps unjoined. A step of
// a role the deployment defines runs as step wherever it stands, whatever its name, so two such
// roles of the type testing, which may stand before the implementer or after it, stand for every
// role a deployment defines, and make the pairs of step, step-step among them.
//
// A step that reports a fail with no step of the type implementation before it runs again at its
// own place (workflow's returnOf, the core's returnPlace): a step of a role the deployment defines,
// and the tester and the reviewer of a task that needs another and runs no implementer, which
// read the pull request Legion opens for it (readsPullRequest). Such a task's steps attest the
// tasks it needs, and an attester's fail sends a needed task whose last step is its implementation
// step back to that step, from itself: implementing-implementing.
//
// In this release it holds 44 of the 60 pairs of phase.MovePairs. The other 16 are a move back of
// no line: each step phase, step among them, to retro or to merging, and retro to merging, since
// the retro and the merge end every line that holds them; and implementing to testing, reviewing
// or accepting, since every tester, reviewer and acceptance step comes after the implementer's
// (stepReasons). The configuration loader takes a hook's moves from this set alone (config's
// readHookMoves), so no hook names a move that never fires, and refuses each other pair with the
// reason MoveBackRefusal gives.
func CanMoveBack(from, to phase.Phase) bool {
	return movesBack()[phase.Pair(from, to)]
}

// MoveBackRefusal explains a pair no accepted task makes as a move back.
func MoveBackRefusal(from, to phase.Phase) string {
	if CanMoveBack(from, to) {
		return ""
	}
	return "retro and merging end every line, and every tester, reviewer and acceptance step comes after the implementer's"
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
	// take adds the moves of a task whose steps Refusals takes: each move back of its line, which
	// ends with the retro and the merge as the line of the task no task needs does (a task another
	// task needs walks the same line without them), and each step that reports a fail with no step
	// of the type implementation before it, which returns to itself.
	take := func(steps []Step) {
		line := Line(steps, true)
		for at, from := range line {
			for _, to := range line[:at] {
				found[phase.Pair(from, to)] = true
			}
		}
		for at, step := range steps {
			runs := RunsAs(step.Role)
			if !reportsFail[runs] || slices.ContainsFunc(steps[:at], func(before Step) bool { return d.Roles[before.Role].Type == TypeImplementation }) {
				continue
			}
			found[phase.Pair(runs, runs)] = true
		}
	}
	var choose func(steps []Step)
	choose = func(steps []Step) {
		if len(steps) > 0 {
			if len(Refusals(Plan{Tasks: []Task{{ID: DefaultTask, Steps: steps}}}, d)) == 0 {
				take(steps)
			}
			needs := Plan{Tasks: []Task{{ID: "a", Steps: []Step{{Role: "implementer"}}}, {ID: DefaultTask, Needs: []string{"a"}, Steps: steps}}}
			if len(Refusals(needs, d)) == 0 {
				take(steps)
				if slices.ContainsFunc(steps, func(step Step) bool { return readsPullRequest[step.Role] }) {
					found[phase.Pair(phase.Implementing, phase.Implementing)] = true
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

// reportsFail is each phase whose step reports pass or fail and so can send its work back: the
// tester's, the reviewer's, and a step of a role the deployment defines (readsPullRequest's doc).
var reportsFail = map[phase.Phase]bool{phase.Testing: true, phase.Reviewing: true, phase.Step: true}
