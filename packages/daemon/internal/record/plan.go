package record

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const (
	PlanSourceOwner   = "owner"
	PlanSourceDefault = "default"
)

type TaskState string

const (
	TaskWaiting TaskState = "waiting"
	TaskRunning TaskState = "running"
	TaskHeld    TaskState = "held"
	TaskPassed  TaskState = "passed"
	TaskDone    TaskState = "done"
	TaskStopped TaskState = "stopped"
	TaskLeft    TaskState = "left"
)

func (state TaskState) RunningOrHeld() bool { return state == TaskRunning || state == TaskHeld }

func (state TaskState) StepsPassed() bool { return state == TaskPassed || state == TaskDone }

type StepWait string

const (
	StepWaitNone        StepWait = ""
	StepWaitJoin        StepWait = "join"
	StepWaitAgent       StepWait = "agent"
	StepWaitAttestation StepWait = "attestation"
	StepWaitVerifying   StepWait = "verifying"
)

const (
	PlaceStep  = steprecord.KindStep
	PlaceRetro = steprecord.KindRetro
	PlaceMerge = steprecord.KindMerge
)

type PlanVersion struct {
	Issue         string
	Generation    uint64
	Version       int
	ArtifactID    string
	Source        string
	GivenBy       claim.Token
	GivenAt       time.Time
	EarlierGivers []claim.Token
	Added         []string
}

func (v PlanVersion) Givers() []claim.Token {
	if v.GivenBy == "" {
		return v.EarlierGivers
	}
	return slices.Concat([]claim.Token{v.GivenBy}, v.EarlierGivers)
}

func GivenByOwner(ctx context.Context, store Store, tx pgx.Tx, version PlanVersion, issue Issue) (bool, error) {
	for _, giver := range version.Givers() {
		owner, err := ArchitectOfTree(ctx, store, tx, giver, issue)
		if err != nil || owner {
			return owner, err
		}
	}
	return false, nil
}

func GivenByEarlierOwners(ctx context.Context, store Store, tx pgx.Tx, version PlanVersion, issue Issue) (bool, error) {
	if version.Source != PlanSourceOwner {
		return false, nil
	}
	owners, err := GivenByOwner(ctx, store, tx, version, issue)
	return !owners && err == nil, err
}

type TaskPlace struct {
	Kind     string
	Position int
}

func (p TaskPlace) StepPlace(task string) StepPlace {
	return StepPlace{Task: task, Kind: p.Kind, Place: p.Position}
}

func (p StepPlace) TaskPlace() TaskPlace {
	return TaskPlace{Kind: p.Kind, Position: p.Place}
}

func (p TaskPlace) Started() bool {
	return p != TaskPlace{}
}

func (p TaskPlace) Rank() int {
	switch p.Kind {
	case PlaceStep:
		return p.Position
	case PlaceRetro:
		return math.MaxInt - 1
	case PlaceMerge:
		return math.MaxInt
	}
	return 0
}

type nearest struct {
	rank  int
	place TaskPlace
	ok    bool
}

func (n *nearest) see(place TaskPlace) {
	if !n.ok || place.Rank() <= n.rank {
		n.place, n.ok = place, true
	}
}

func (p TaskPlace) valid() bool {
	switch p.Kind {
	case PlaceStep:
		return p.Position >= 1
	case "", PlaceRetro, PlaceMerge:
		return p.Position == 0
	}
	return false
}

type ReturnCounts struct {
	Pass          int
	BackwardMoves map[string]int
}

type PlanTask struct {
	ID                TaskID
	Issue             string
	Generation        uint64
	Task              string
	BlockID           string
	PlanVersion       int
	BlockText         string
	Needs             []string
	Merges            bool
	DoesNotMerge      bool
	StepsByDefault    bool
	State             TaskState
	StoppedReason     string
	Place             TaskPlace
	Counts            ReturnCounts
	Branch            string
	JoinConflicts     []string
	JoinUnmerged      bool
	JoinAttempt       int
	HoldReason        HoldReason
	HoldOriginUnknown bool
	StepWait          StepWait
	StepWaitSince     *time.Time
	AgentWaitEffect   int64
	WaitedStart
	PassedHead         string
	JoinedHead         string
	JoinedInputs       map[string]string
	LegacyJoinEvidence string
	JoinReported       []int
	JoinReturnTo       int
	EndedUnmerged      bool
	VerifyingOver      bool
}

type WaitedStart struct {
	StepWaitFrom    phase.Phase
	StartReport     string
	StartReason     string
	StartTask       string
	StartPull       PullRequestSnapshot `json:"-"`
	StartFirst      bool                `json:"-"`
	StartMovedBack  bool
	StartFresh      bool `json:",omitempty"`
	Readmission     *Readmission
	AgentWaitEffect int64     `json:"-"`
	AgentWaitSince  time.Time `json:"-"`
}

type StartAnswer int

const (
	StartNothing StartAnswer = iota
	StartOwed
	StartWaits
)

func (t PlanTask) BranchOf(issueKey string) string {
	if t.Branch == "" {
		return claim.IssueBranch(issueKey)
	}
	return t.Branch
}

func IssueBranches(issueKey string, plan *StoredPlan) []string {
	branches := []string{claim.IssueBranch(issueKey)}
	if plan == nil {
		return branches
	}
	for _, task := range plan.Tasks {
		if branch := task.BranchOf(issueKey); !slices.Contains(branches, branch) {
			branches = append(branches, branch)
		}
	}
	return branches
}

func (t PlanTask) ReadsRun(run Run, position int, entry int64) bool {
	return !t.ID.zero() && !run.Ref.zero() && run.Ref.Task() == t.ID &&
		run.Ref.Place() == t.Place.StepPlace(t.Task) && t.Place.Position == position && run.Entry.Entry == entry
}

type PlanStep struct {
	Issue         string
	Generation    uint64
	Task          string
	Position      int
	Role          string
	Type          plan.Type
	AgentKey      string
	Agent         claim.Agent
	OfAnotherRole bool
	Together      bool
}

type PlanRole struct {
	Issue       string
	Generation  uint64
	Role        string
	PlanVersion int
	Type        plan.Type
	Model       string
	Prompt      string
}

func (r PlanRole) PlanRole() plan.PlanRole {
	return plan.PlanRole{Name: r.Role, Type: r.Type, Model: r.Model, Prompt: r.Prompt}
}

func PlanRoles(roles []PlanRole) []plan.PlanRole {
	if len(roles) == 0 {
		return nil
	}
	read := make([]plan.PlanRole, len(roles))
	for i, role := range roles {
		read[i] = role.PlanRole()
	}
	return read
}

func (s PlanStep) PlanAgent() plan.Agent {
	return plan.AgentOf(s.Task, s.Position, plan.Step{Role: s.Role, Key: s.AgentKey})
}

func (s PlanStep) AgentName() claim.Agent {
	return plan.StoredAgentName(s.AgentKey, s.Agent)
}

func AssignedPlanSlots(steps []PlanStep, claims NameClaims, planned []plan.PlanRole) map[claim.Agent]claim.Role {
	first := map[claim.Agent]int{}
	for i, step := range steps {
		name := step.AgentName()
		if name == "" {
			continue
		}
		if earlier, seen := first[name]; !seen || stepOrder(step, steps[earlier]) < 0 {
			first[name] = i
		}
	}
	slots := map[claim.Agent]claim.Role{}
	for _, step := range steps {
		if step.PlanAgent().Owner() {
			continue
		}
		role := claim.Role(step.Role)
		if name := step.AgentName(); name != "" {
			ownRole := claims[name].Role
			if ownRole == "" {
				ownRole = claim.Role(steps[first[name]].Role)
			}
			if _, seen := slots[name]; !seen && !pods.ClaimNameReserved(name, ownRole) &&
				(plan.IsLegionName(string(ownRole)) || slices.ContainsFunc(planned, func(def plan.PlanRole) bool { return def.Name == string(ownRole) })) {
				slots[name] = ownRole
			}
			step.OfAnotherRole = ownRole != role || pods.ClaimNameReserved(name, role)
		}
		_, name := PlaceAgents(step, true, role)
		if name == "" {
			name = claim.RoleAgentName(role)
		}
		if _, seen := slots[name]; !seen {
			slots[name] = role
		}
	}
	return slots
}

type StoredPlan struct {
	Version          PlanVersion
	Tasks            []PlanTask
	Steps            map[string][]PlanStep
	Roles            []PlanRole
	RetroBesideMerge bool
	TaskAttestations bool
}

func (p *StoredPlan) TaskOf(id string) (PlanTask, bool) {
	if p == nil {
		return PlanTask{}, false
	}
	at := slices.IndexFunc(p.Tasks, func(task PlanTask) bool { return task.Task == id })
	if at < 0 {
		return PlanTask{}, false
	}
	return p.Tasks[at], true
}

func (p *StoredPlan) TaskMerges(id string) bool {
	if p == nil {
		return false
	}
	i := slices.IndexFunc(p.Tasks, func(task PlanTask) bool { return task.Task == id })
	if i < 0 {
		return false
	}
	return p.mergeWalk().merges(p.Tasks[i])
}

// mergeWalk answers the merge rule for one reading of a plan. It keeps each answer it works out, so a
// task that many dependency paths lead to is visited once.
type mergeWalk struct {
	plan       *StoredPlan
	anyWork    bool
	dependents map[string][]PlanTask
	below      map[string]bool
	takers     map[string]bool
	arrived    map[string]bool
}

func (p *StoredPlan) mergeWalk() *mergeWalk {
	w := &mergeWalk{
		plan:       p,
		anyWork:    slices.ContainsFunc(p.Tasks, func(task PlanTask) bool { return p.ProducesWork(task.Task) }),
		dependents: map[string][]PlanTask{},
		below:      map[string]bool{},
		takers:     map[string]bool{},
		arrived:    map[string]bool{},
	}
	for _, task := range p.Tasks {
		for _, need := range task.Needs {
			w.dependents[need] = append(w.dependents[need], task)
		}
	}
	return w
}

// merges reports whether a task takes a merge: its own, by the one merge rule while it can still take
// it, or the merge of work a passed task produced that came to it (handedTo). A task whose steps passed
// with its own merge and no task that needs it keeps that merge, as it always did.
func (w *mergeWalk) merges(task PlanTask) bool {
	return w.takesOwn(task) || w.handedTo(task) || w.passesOn(task) && len(w.dependents[task.Task]) == 0
}

func (w *mergeWalk) owes(task PlanTask) bool {
	works := !w.anyWork || w.plan.ProducesWork(task.Task)
	return holdsItsMerge(task) || plan.TaskMerges(task.Block(), works, w.plan.neededByProducer(task.Task))
}

func (w *mergeWalk) takesOwn(task PlanTask) bool {
	return w.owes(task) && (holdsItsMerge(task) || task.Merges || !task.State.StepsPassed())
}

// passesOn reports whether a task owes its own merge but can no longer take it: its steps passed before
// it reached its merge.
func (w *mergeWalk) passesOn(task PlanTask) bool {
	return w.owes(task) && !w.takesOwn(task)
}

// canTake reports whether a merge that came to a task can stay with it: the task may merge and has not
// passed its steps.
func canTake(task PlanTask) bool {
	return !task.DoesNotMerge && (holdsItsMerge(task) || !task.State.StepsPassed())
}

// takenBelow reports whether a task after this one, by its needs, takes its own merge, which carries
// the work of every task it needs.
func (w *mergeWalk) takenBelow(task PlanTask) bool {
	if taken, seen := w.below[task.Task]; seen {
		return taken
	}
	w.below[task.Task] = false // a need cycle reads as no merge rather than a walk without end
	taken := slices.ContainsFunc(w.dependents[task.Task], func(dependent PlanTask) bool {
		return w.takesOwn(dependent) || w.takenBelow(dependent)
	})
	w.below[task.Task] = taken
	return taken
}

// handsOn reports whether the merge of work goes on from a task to the tasks that need it: the task
// owes a merge it can no longer take and no task after it takes a merge, or a merge came to it that it
// cannot keep or that a task after it can keep.
func (w *mergeWalk) handsOn(task PlanTask) bool {
	return w.passesOn(task) && !w.takenBelow(task) || w.arrives(task) && (!canTake(task) || w.takerBelow(task))
}

func (w *mergeWalk) arrives(task PlanTask) bool {
	if arrived, seen := w.arrived[task.Task]; seen {
		return arrived
	}
	w.arrived[task.Task] = false
	arrived := slices.ContainsFunc(task.Needs, func(id string) bool {
		need, ok := w.plan.TaskOf(id)
		return ok && w.handsOn(need)
	})
	w.arrived[task.Task] = arrived
	return arrived
}

// handedTo reports whether a merge that came to a task stays with it: the task can take it, and no task
// after it can, so the merge comes after every check of the work it carries.
func (w *mergeWalk) handedTo(task PlanTask) bool {
	return canTake(task) && w.arrives(task) && !w.takerBelow(task)
}

// takerBelow reports whether a task after this one, by its needs, could keep a merge that came to it.
// A merge handed on from this task reaches every such task, since a task that cannot keep it hands it on.
func (w *mergeWalk) takerBelow(task PlanTask) bool {
	if taker, seen := w.takers[task.Task]; seen {
		return taker
	}
	w.takers[task.Task] = false
	taker := slices.ContainsFunc(w.dependents[task.Task], func(dependent PlanTask) bool {
		return canTake(dependent) || w.takerBelow(dependent)
	})
	w.takers[task.Task] = taker
	return taker
}

// ProducesWork reports whether a task has work of its own to merge: a step of an
// implementation type, or no step of its own, which takes the default line.
func (p *StoredPlan) ProducesWork(id string) bool {
	steps := p.Steps[id]
	return len(steps) == 0 || implements(steps)
}

func (p *StoredPlan) neededByProducer(id string) bool {
	return slices.ContainsFunc(p.Tasks, func(other PlanTask) bool {
		return other.Task != id && p.ProducesWork(other.Task) && slices.Contains(other.Needs, id)
	})
}

func holdsItsMerge(task PlanTask) bool {
	return task.Place.Kind == PlaceRetro || task.Place.Kind == PlaceMerge
}

func (p *StoredPlan) MergingTasks() []string {
	if p == nil {
		return nil
	}
	walk := p.mergeWalk()
	var merges []string
	for _, task := range p.Tasks {
		if walk.merges(task) {
			merges = append(merges, task.Task)
		}
	}
	slices.Sort(merges)
	return merges
}

func (p *StoredPlan) MergingTask() (string, bool) {
	if tasks := p.MergingTasks(); len(tasks) == 1 {
		return tasks[0], true
	}
	return "", false
}

func (p *StoredPlan) VerifyingTask() (string, bool) {
	named := slices.ContainsFunc(p.Tasks, func(task PlanTask) bool { return task.VerifyingOver })
	merging, one := p.MergingTask()
	for _, over := range []func(PlanTask) bool{
		func(task PlanTask) bool { return task.VerifyingOver },
		func(task PlanTask) bool { return task.Place.Kind == PlaceMerge },
		func(task PlanTask) bool { return !named && one && task.Task == merging },
	} {
		if at := slices.IndexFunc(p.Tasks, func(task PlanTask) bool { return task.State == TaskDone && over(task) }); at >= 0 {
			return p.Tasks[at].Task, true
		}
	}
	return "", false
}

func (p StoredPlan) Implements(id string) bool {
	return implements(p.Steps[id])
}

func implements(steps []PlanStep) bool {
	return slices.ContainsFunc(steps, func(step PlanStep) bool { return step.Type == plan.TypeImplementation })
}

func OwnersRetro(steps []PlanStep) bool {
	return len(steps) > 0 && !implements(steps)
}

func (p StoredPlan) TaskOfBranch(issue Issue, repo, branch string) (string, bool) {
	if branch == "" || !inIssueRepository(issue, repo) {
		return "", false
	}
	for _, task := range p.Tasks {
		if task.Branch == branch {
			return task.Task, true
		}
	}
	if branch != claim.IssueBranch(issue.Key) {
		return "", false
	}
	merging, merges := p.MergingTask()
	var started, takes string
	var starts int
	for _, task := range p.Tasks {
		if task.Branch != "" {
			continue
		}
		if !task.unstarted() {
			started, starts = task.Task, starts+1
		} else if takesIssueBranch(task, merging, merges) {
			takes = task.Task
		}
	}
	switch {
	case starts == 1:
		return started, true
	case starts > 1:
		return "", false
	}
	return takes, takes != ""
}

func (p *StoredPlan) HoldsBranch(issue Issue, repo, branch string) bool {
	if p == nil {
		return branch == claim.IssueBranch(issue.Key) && inIssueRepository(issue, repo)
	}
	_, ok := p.TaskOfBranch(issue, repo, branch)
	return ok
}

func inIssueRepository(issue Issue, repo string) bool {
	of := issue.GitHubRepo
	if of == "" {
		of = issue.Repo
	}
	return of == "" || strings.EqualFold(repo, of)
}

func takesIssueBranch(task PlanTask, merging string, ok bool) bool {
	return ok && merging == task.Task && len(task.Needs) == 0
}

func (t PlanTask) unstarted() bool {
	return t.State == TaskWaiting || t.State == TaskStopped && !t.Place.Started()
}

var BuiltinDeployment = plan.Deployment{Roles: plan.BuiltinRoles()}

func NamedSteps(steps []PlanStep) []plan.Step {
	named := make([]plan.Step, len(steps))
	for i, step := range steps {
		named[i] = plan.Step{Role: step.Role, Key: step.AgentKey, Together: step.Together}
	}
	return named
}

func (t *PlanTask) Block() plan.Task {
	return plan.Task{
		ID:           t.Task,
		BlockID:      t.BlockID,
		Needs:        t.Needs,
		Merges:       t.Merges,
		DoesNotMerge: t.DoesNotMerge,
		Text:         t.BlockText,
	}
}

func Line(steps []PlanStep, merges bool) []phase.Phase {
	return plan.Line(NamedSteps(steps), merges)
}

func LineSteps(line []phase.Phase) []phase.Phase {
	end := len(line)
	if end > 0 && line[end-1] == phase.Merging {
		end--
	}
	if end > 0 && line[end-1] == phase.Retro {
		end--
	}
	return line[:end]
}

func PhaseAt(line []phase.Phase, place TaskPlace, state TaskState) phase.Phase {
	if state == TaskPassed || state == TaskDone || state == TaskLeft {
		return phase.Done
	}
	switch place.Kind {
	case PlaceRetro:
		return phase.Retro
	case PlaceMerge:
		return phase.Merging
	case PlaceStep:
		if steps := LineSteps(line); place.Position >= 1 && place.Position <= len(steps) {
			return steps[place.Position-1]
		}
		return ""
	}
	return phase.Admitted
}

func PlaceOn(line []phase.Phase, p phase.Phase) (TaskPlace, bool) {
	switch p {
	case phase.Retro:
		return TaskPlace{Kind: PlaceRetro}, true
	case phase.Merging:
		return TaskPlace{Kind: PlaceMerge}, true
	}
	if at := slices.Index(LineSteps(line), p); at >= 0 {
		return TaskPlace{Kind: PlaceStep, Position: at + 1}, true
	}
	return TaskPlace{}, false
}

func StepAt(steps []PlanStep, place TaskPlace) (PlanStep, bool) {
	if place.Kind != PlaceStep || place.Position < 1 || place.Position > len(steps) {
		return PlanStep{}, false
	}
	return steps[place.Position-1], true
}

func StepOfPlace(steps []PlanStep, place TaskPlace) (PlanStep, bool) {
	switch place.Kind {
	case PlaceStep:
		return StepAt(steps, place)
	case PlaceRetro:
		for i := len(steps) - 1; i >= 0; i-- {
			if steps[i].Type == plan.TypeImplementation {
				return steps[i], true
			}
		}
	}
	return PlanStep{}, false
}

func StepRoleAt(steps []PlanStep, place TaskPlace) claim.Role {
	if step, ok := StepAt(steps, place); ok {
		return claim.Role(step.Role)
	}
	return ""
}

func PlaceRoleAt(steps []PlanStep, place TaskPlace) claim.Role {
	step, _ := StepAt(steps, place)
	return PlaceRole(place.Kind, step)
}

func (p *StoredPlan) Running() ([]RunningStep, error) {
	var running []RunningStep
	for _, task := range p.Tasks {
		if !task.State.RunningOrHeld() {
			continue
		}
		role := PlaceRoleAt(p.Steps[task.Task], task.Place)
		if role == "" {
			return nil, fmt.Errorf("task %s of %s runs at %q %d, which no role of this release works", task.Task, task.Issue, task.Place.Kind, task.Place.Position)
		}
		running = append(running, RunningStep{Task: task.Task, Place: task.Place, Role: role})
	}
	return running, nil
}

func (s *Postgres) PutPlan(ctx context.Context, tx pgx.Tx, v PlanVersion, tasks []PlanTask, steps []PlanStep) error {
	describe := fmt.Sprintf("put version %d of the plan of %s at generation %d", v.Version, v.Issue, v.Generation)
	given := make([]string, 0, len(tasks))
	for _, task := range tasks {
		if task.Issue != v.Issue || task.Generation != v.Generation {
			return fmt.Errorf("%s: task %s is of %s at generation %d", describe, task.Task, task.Issue, task.Generation)
		}
		given = append(given, task.Task)
	}
	for _, step := range steps {
		if step.Issue != v.Issue || step.Generation != v.Generation {
			return fmt.Errorf("%s: step %d of task %s is of %s at generation %d", describe, step.Position, step.Task, step.Issue, step.Generation)
		}
		if !slices.Contains(given, step.Task) {
			return fmt.Errorf("%s: step %d names task %s, which the version does not give", describe, step.Position, step.Task)
		}
		if step.Role == string(claim.RoleArchitect) {
			return fmt.Errorf("%s: step %d of task %s names the role %s, which no plan step takes", describe, step.Position, step.Task, step.Role)
		}
	}
	added := v.Added
	if added == nil {
		added = []string{}
	}
	tag, err := tx.Exec(ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at, added)
		values ($1, $2, $3, $4, $5, $6, $7, $8) on conflict (issue, generation, version) do nothing`,
		v.Issue, int64(v.Generation), v.Version, v.Source, v.ArtifactID, string(v.GivenBy), v.GivenAt, added)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: that version is stored already", describe)
	}
	for _, task := range tasks {
		moves, err := encodeBackwardMoves(task.Counts.BackwardMoves)
		if err != nil {
			return fmt.Errorf("%s: task %s: %w", describe, task.Task, err)
		}
		needs := task.Needs
		if needs == nil {
			needs = []string{}
		}
		if _, err := tx.Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, merges, does_not_merge,
			steps_by_default, state, stopped_reason, running_kind, progress, pass, backward_moves, block_id)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, row($13::integer, '{}'::integer[], 0)::retained_progress, $14, $15, $16)
			on conflict (issue, generation, task) do update set plan_version = excluded.plan_version, block_text = excluded.block_text,
			needs = excluded.needs, merges = excluded.merges, does_not_merge = excluded.does_not_merge, steps_by_default = excluded.steps_by_default,
			block_id = coalesce(nullif(excluded.block_id, ''), plan_tasks.block_id)`,
			v.Issue, int64(v.Generation), task.Task, task.PlanVersion, task.BlockText, needs, task.Merges, task.DoesNotMerge,
			task.StepsByDefault, task.State, task.StoppedReason, task.Place.Kind, task.Place.Position,
			task.Counts.Pass, moves, task.BlockID); err != nil {
			return fmt.Errorf("%s: task %s: %w", describe, task.Task, err)
		}
	}
	if slices.ContainsFunc(tasks, func(task PlanTask) bool { return task.BlockID != "" }) {
		if err := s.bindLegacyAttestationBlocks(ctx, tx, v.Issue, v.Generation); err != nil {
			return fmt.Errorf("%s: %w", describe, err)
		}
	}
	if _, err := tx.Exec(ctx, `delete from retained_task_roles where issue = $1 and generation = $2 and task = any($3)`,
		v.Issue, int64(v.Generation), given); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if err := putSteps(ctx, tx, v.Issue, v.Generation, steps); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) PutTaskSteps(ctx context.Context, tx pgx.Tx, task TaskID, steps []PlanStep) error {
	describe := fmt.Sprintf("put the steps of task %s of %s at generation %d", task.id, task.issue, task.generation)
	if task.zero() {
		return fmt.Errorf("%s: %w", describe, errNoTask)
	}
	for _, step := range steps {
		if step.Issue != task.issue || step.Generation != task.generation || step.Task != task.id {
			return fmt.Errorf("%s: step %d is of task %s of %s at generation %d", describe, step.Position, step.Task, step.Issue, step.Generation)
		}
	}
	if _, err := tx.Exec(ctx, `delete from retained_task_roles where issue = $1 and generation = $2 and task = $3`,
		task.issue, int64(task.generation), task.id); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if err := putSteps(ctx, tx, task.issue, task.generation, steps); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	noteRecordWrite(ctx)
	return nil
}

func putSteps(ctx context.Context, tx pgx.Tx, issue string, generation uint64, steps []PlanStep) error {
	for _, step := range steps {
		if _, err := tx.Exec(ctx, `insert into retained_task_roles (issue, generation, task, member, role, type, agent_key, agent)
			values ($1, $2, $3, row($4::integer, $9::boolean)::retained_member, $5, $6, $7, $8)`,
			issue, int64(generation), step.Task, step.Position, step.Role, step.Type, step.AgentKey, string(step.Agent), step.Together); err != nil {
			return fmt.Errorf("step %d of task %s: %w", step.Position, step.Task, err)
		}
		if name := step.AgentName(); step.AgentKey != "" && name != "" {
			if _, err := tx.Exec(ctx, `insert into plan_key_names (issue, name, agent_key, generation) values ($1, $2, $3, $4)
				on conflict (issue, name) do update set agent_key = excluded.agent_key,
				generation = greatest(plan_key_names.generation, excluded.generation)`, issue, string(name), step.AgentKey, int64(generation)); err != nil {
				return fmt.Errorf("the name %s of key %s: %w", name, step.AgentKey, err)
			}
		}
	}
	return nil
}

func (s *Postgres) TaskRan(ctx context.Context, tx pgx.Tx, task TaskID) (bool, error) {
	if task.zero() {
		return false, fmt.Errorf("read whether a task ran: %w", errNoTask)
	}
	var ran bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from step_starts where issue = $1 and generation = $2 and task = $3)`,
		task.issue, int64(task.generation), task.id).Scan(&ran); err != nil {
		return false, fmt.Errorf("read whether task %s of %s at generation %d ran: %w", task.id, task.issue, task.generation, err)
	}
	return ran, nil
}

func (s *Postgres) PutPlanRoles(ctx context.Context, tx pgx.Tx, issue string, generation uint64, version int, roles []PlanRole) error {
	describe := fmt.Sprintf("put the roles of version %d of the plan of %s at generation %d", version, issue, generation)
	for _, role := range roles {
		if role.Issue != issue || role.Generation != generation || role.PlanVersion != version {
			return fmt.Errorf("%s: role %s is of version %d of %s at generation %d", describe, role.Role, role.PlanVersion, role.Issue, role.Generation)
		}
	}
	if _, err := tx.Exec(ctx, `delete from plan_roles where issue = $1 and generation = $2`, issue, int64(generation)); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	for _, role := range roles {
		if _, err := tx.Exec(ctx, `insert into plan_roles (issue, generation, role, plan_version, type, model, prompt)
			values ($1, $2, $3, $4, $5, $6, $7)`,
			issue, int64(generation), role.Role, version, role.Type, role.Model, role.Prompt); err != nil {
			return fmt.Errorf("%s: role %s: %w", describe, role.Role, err)
		}
	}
	noteRecordWrite(ctx)
	return nil
}

const planRoleColumns = `plan_roles.issue, plan_roles.generation, plan_roles.role, plan_roles.plan_version,
	plan_roles.type, plan_roles.model, plan_roles.prompt`

func scanPlanRole(row pgx.Row) (PlanRole, error) {
	var role PlanRole
	var generation int64
	if err := row.Scan(&role.Issue, &generation, &role.Role, &role.PlanVersion, &role.Type, &role.Model, &role.Prompt); err != nil {
		return PlanRole{}, err
	}
	role.Generation = uint64(generation)
	return role, nil
}

func (s *Postgres) PlanRoleOf(ctx context.Context, tx pgx.Tx, issue, role string) (PlanRole, bool, error) {
	found, err := scanPlanRole(tx.QueryRow(ctx, `select `+planRoleColumns+` from plan_roles
		join issues on issues.key = plan_roles.issue and issues.generation = plan_roles.generation
		where plan_roles.issue = $1 and plan_roles.role = $2`, issue, role))
	if errors.Is(err, pgx.ErrNoRows) {
		return PlanRole{}, false, nil
	}
	if err != nil {
		return PlanRole{}, false, fmt.Errorf("read the role %s of the plan of %s: %w", role, issue, err)
	}
	return found, true, nil
}

func (s *Postgres) PlanRoleDefinitions(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]plan.PlanRole, error) {
	describe := fmt.Sprintf("read the roles of the plan of %s at generation %d", issue, generation)
	rows, err := tx.Query(ctx, `select role, type, model from plan_roles where issue = $1 and generation = $2 order by role`,
		issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	roles, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (plan.PlanRole, error) {
		var role plan.PlanRole
		err := row.Scan(&role.Name, &role.Type, &role.Model)
		return role, err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	if len(roles) == 0 {
		return nil, nil
	}
	return roles, nil
}

const planVersionColumns = `issue, generation, version, source, artifact_id, given_by, given_at, earlier_givers`

const planRetroBesideMerge = `coalesce((select run_retros.retro_beside_merge from run_retros
	where run_retros.issue = issue_plans.issue and run_retros.generation = issue_plans.generation), false)`

const planTaskAttestations = `coalesce((select run_retros.task_attestations from run_retros
	where run_retros.issue = issue_plans.issue and run_retros.generation = issue_plans.generation),
	(select bool_or(carried.carried_task_attestations) from issue_plans carried
		where carried.issue = issue_plans.issue and carried.generation = issue_plans.generation), false)`

func (s *Postgres) AddPlanGiver(ctx context.Context, tx pgx.Tx, issue string, generation uint64, version int, giver claim.Token, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update issue_plans set earlier_givers = earlier_givers || given_by, given_by = $4, given_at = $5
		where issue = $1 and generation = $2 and version = $3 and given_by <> $4 and not ($4 = any(earlier_givers))`,
		issue, int64(generation), version, string(giver), at)
	if err != nil {
		return false, fmt.Errorf("add %s to the givers of version %d of the plan of %s at generation %d: %w", giver, version, issue, generation, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() > 0, nil
}

func (s *Postgres) PlanAdded(ctx context.Context, tx pgx.Tx, issue string, generation uint64, artifactID string, version int) ([]string, error) {
	added := []string{}
	err := tx.QueryRow(ctx, `select added from issue_plans where issue = $1 and generation = $2 and version = $3 and artifact_id = $4`,
		issue, int64(generation), version, artifactID).Scan(&added)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the tasks version %d of the plan of %s at generation %d added: %w", version, issue, generation, err)
	}
	return added, nil
}

func (s *Postgres) TasksAdded(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (map[string]int, error) {
	describe := fmt.Sprintf("read the versions that added the tasks of the plan of %s at generation %d", issue, generation)
	rows, err := tx.Query(ctx, `select task, max(version) from issue_plans, unnest(added) as task
		where issue = $1 and generation = $2 group by task`, issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	added := map[string]int{}
	var task string
	var version int
	if _, err := pgx.ForEachRow(rows, []any{&task, &version}, func() error {
		added[task] = version
		return nil
	}); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return added, nil
}

func (s *Postgres) EarlierPlanTasks(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]PlanTask, error) {
	rows, err := tx.Query(ctx, `select generation, task, branch, needs, state, running_kind, position
		from retained_tasks where issue = $1 and generation > 0 and generation < $2
		and generation >= coalesce((select newest_next_change from issues where key = $1 and newest_next_change <= $2), 0)
		order by generation desc, task collate "C"`, issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("read earlier plan tasks of %s: %w", issue, err)
	}
	tasks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PlanTask, error) {
		var generation int64
		task := PlanTask{Issue: issue}
		err := row.Scan(&generation, &task.Task, &task.Branch, &task.Needs, &task.State, &task.Place.Kind, &task.Place.Position)
		task.Generation = uint64(generation)
		return task, err
	})
	if err != nil {
		return nil, fmt.Errorf("read earlier plan tasks of %s: %w", issue, err)
	}
	return tasks, nil
}

func (s *Postgres) Plan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*StoredPlan, error) {
	describe := fmt.Sprintf("read the plan of %s at generation %d", issue, generation)
	var besideMerge, attestations bool
	var roles planRolesScan
	version, err := scanPlanVersion(tx.QueryRow(ctx, "select "+planVersionColumns+", "+planRetroBesideMerge+", "+planTaskAttestations+`, defined.*
		from issue_plans cross join (select `+planRoleArrays+` from plan_roles r where r.issue = $1 and r.generation = $2) defined
		where issue = $1 and generation = $2 order by version desc limit 1`, issue, int64(generation)),
		append([]any{&besideMerge, &attestations}, roles.targets()...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	plan := &StoredPlan{Version: version, Steps: map[string][]PlanStep{}, Roles: roles.roles(issue, generation), RetroBesideMerge: besideMerge, TaskAttestations: attestations}
	rows, err := tx.Query(ctx, `select `+planTaskColumns+` from plan_tasks
		where plan_tasks.issue = $1 and plan_tasks.generation = $2 order by plan_tasks.task`, issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	if plan.Tasks, err = scanPlanTasks(rows); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	steps, err := tx.Query(ctx, (`with role_steps as materialized (
		select s.* from retained_roles s where s.issue = $1 and s.generation = $2), `+
		string(planAgentRoles)+` select s.task, `+string(planStepArrays)+` from role_steps s `)+
		(string(planStepRoleJoin)+` group by s.task order by s.task`), issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	defer steps.Close()
	for steps.Next() {
		var task string
		var scan planStepsScan
		if err := steps.Scan(append([]any{&task}, scan.targets()...)...); err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
		scan.addTo(plan.Steps, issue, generation, task)
	}
	if err := steps.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return plan, nil
}

func (s *Postgres) PlanVersionsInUse(ctx context.Context, tx pgx.Tx, keys []string) (map[string]PlanVersion, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select i.key, i.generation, p.version, p.artifact_id, p.source
		from issues i
		cross join lateral (
			select version, artifact_id, source from issue_plans
			where issue = i.key and generation = i.generation order by version desc limit 1
		) p
		where i.key = any($1)`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the current plan versions: %w", err)
	}
	plans := make(map[string]PlanVersion, len(keys))
	var version PlanVersion
	if _, err := pgx.ForEachRow(rows, []any{&version.Issue, &version.Generation, &version.Version, &version.ArtifactID, &version.Source}, func() error {
		plans[version.Issue] = version
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the current plan versions: %w", err)
	}
	return plans, nil
}

func (s *Postgres) PlansOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string]*StoredPlan, error) {
	plans := make(map[string]*StoredPlan, len(issues))
	if len(issues) == 0 {
		return plans, nil
	}
	describe := "read the plan of " + issues[0]
	if len(issues) > 1 {
		describe = fmt.Sprintf("read the plans of %d issues from %s", len(issues), issues[0])
	}
	rows, err := tx.Query(ctx, (`with v as materialized (select distinct on (issue) `+
		planVersionColumns+", "+planRetroBesideMerge+` as retro_beside_merge, `+planTaskAttestations+` as task_attestations
			from issue_plans
			where issue = any($1) and (issue, generation) in (select key, generation from issues where key = any($1))
			order by issue, version desc),
		role_steps as materialized (select s.* from retained_roles s
			join v on v.issue = s.issue and v.generation = s.generation), `)+
		(string(planAgentRoles)+`, task_steps as (select s.issue, s.generation, s.task, `+string(planStepArrays)+`
			from role_steps s `+string(planStepRoleJoin)+`
			group by s.issue, s.generation, s.task) `)+
		(`select v.*, defined.*, `+planTaskColumns+`,
			coalesce(steps.positions, '{}'), coalesce(steps.roles, '{}'), coalesce(steps.types, '{}'),
			coalesce(steps.keys, '{}'), coalesce(steps.agents, '{}'), coalesce(steps.of_another_role, '{}'), coalesce(steps.together, '{}'),
			plan_tasks.task is null as no_task
		from v
		cross join lateral (select min(t.task) task from plan_tasks t where t.issue = v.issue and t.generation = v.generation) earliest
		left join plan_tasks on plan_tasks.issue = v.issue and plan_tasks.generation = v.generation
		left join task_steps steps on steps.issue = plan_tasks.issue and steps.generation = plan_tasks.generation and steps.task = plan_tasks.task
		cross join lateral (select `+planRoleArrays+`
			from plan_roles r where r.issue = v.issue and r.generation = v.generation
			and plan_tasks.task is not distinct from earliest.task) defined
		order by v.issue, plan_tasks.task`), issues)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	defer rows.Close()
	var noTask bool
	var marker []any
	for rows.Next() {
		if marker == nil {
			columns := rows.FieldDescriptions()
			at := slices.IndexFunc(columns, func(column pgconn.FieldDescription) bool { return column.Name == "no_task" })
			if at < 0 {
				return nil, fmt.Errorf("%s: the statement selects no column no_task", describe)
			}
			marker = make([]any, len(columns))
			marker[at] = &noTask
		}
		if err := rows.Scan(marker...); err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
		var version planVersionScan
		var besideMerge, attestations bool
		var roles planRolesScan
		var task planTaskScan
		var steps planStepsScan
		tasks := task.targets()
		if noTask {
			tasks = make([]any, len(tasks))
		}
		if err := rows.Scan(slices.Concat(version.targets(), []any{&besideMerge, &attestations}, roles.targets(), tasks, steps.targets(), []any{nil})...); err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
		read := version.version()
		stored := plans[read.Issue]
		if stored == nil {
			stored = &StoredPlan{Version: read, Steps: map[string][]PlanStep{}, Roles: roles.roles(read.Issue, read.Generation), RetroBesideMerge: besideMerge, TaskAttestations: attestations}
			plans[read.Issue] = stored
		}
		if noTask {
			continue
		}
		planned, err := task.task()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
		stored.Tasks = append(stored.Tasks, planned)
		steps.addTo(stored.Steps, planned.Issue, planned.Generation, planned.Task)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return plans, nil
}

func (s *Postgres) PlanStepsOf(ctx context.Context, tx pgx.Tx, issue string) ([]PlanStep, error) {
	describe := fmt.Sprintf("read every step of the plans of %s", issue)
	rows, err := tx.Query(ctx, `select generation, task, position, role, type, agent_key, agent, together
		from retained_roles where issue = $1 order by generation, task, position`, issue)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	defer rows.Close()
	var steps []PlanStep
	for rows.Next() {
		step := PlanStep{Issue: issue}
		var generation int64
		if err := rows.Scan(&generation, &step.Task, &step.Position, &step.Role, &step.Type, &step.AgentKey, &step.Agent, &step.Together); err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
		step.Generation = uint64(generation)
		steps = append(steps, step)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return steps, nil
}

func (s *Postgres) KeyNames(ctx context.Context, tx pgx.Tx, issue string) ([]KeyName, error) {
	describe := fmt.Sprintf("read the names the keys of %s held", issue)
	rows, err := tx.Query(ctx, `select name, agent_key, generation from plan_key_names where issue = $1 order by name`, issue)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (KeyName, error) {
		var h KeyName
		var generation int64
		err := row.Scan(&h.Name, &h.AgentKey, &generation)
		h.Generation = uint64(generation)
		return h, err
	})
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return held, nil
}

func (s *Postgres) PlanTasksOf(ctx context.Context, tx pgx.Tx, project string) ([]PlanTask, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select `+planTaskColumns+` from plan_tasks
		join issues on issues.key = plan_tasks.issue and issues.generation = plan_tasks.generation
		where issues.project = $1
		order by plan_tasks.issue, plan_tasks.task`, project)
	if err != nil {
		return nil, fmt.Errorf("read the plan tasks of every issue of %s: %w", project, err)
	}
	tasks, err := scanPlanTasks(rows)
	if err != nil {
		return nil, fmt.Errorf("read the plan tasks of every issue of %s: %w", project, err)
	}
	return tasks, nil
}

const planTaskColumns = `plan_tasks.issue, plan_tasks.generation, plan_tasks.task, plan_tasks.plan_version,
	plan_tasks.block_text, plan_tasks.needs, plan_tasks.merges, plan_tasks.does_not_merge,
	plan_tasks.steps_by_default, plan_tasks.state, plan_tasks.stopped_reason, plan_tasks.running_kind, (plan_tasks.progress).position,
	plan_tasks.pass, plan_tasks.backward_moves,
	plan_tasks.branch, plan_tasks.join_conflicts, plan_tasks.hold_reason, plan_tasks.hold_origin_unknown,
	plan_tasks.step_wait, plan_tasks.step_wait_since, plan_tasks.start_reason,
	plan_tasks.step_wait_from, plan_tasks.start_report, plan_tasks.start_task, plan_tasks.start_moved_back, plan_tasks.start_readmission,
	plan_tasks.start_pull_known, plan_tasks.start_pull_repo, plan_tasks.start_pull_number, plan_tasks.start_first,
	plan_tasks.join_unmerged, plan_tasks.join_attempt, plan_tasks.passed_head, plan_tasks.joined_head, plan_tasks.joined_inputs,
	(plan_tasks.progress).join_reported, (plan_tasks.progress).join_return_to, plan_tasks.agent_wait_effect, plan_tasks.block_id,
	plan_tasks.start_fresh, plan_tasks.ended_unmerged, plan_tasks.verifying_over, plan_tasks.legacy_join_evidence`

func scanPlanTasks(rows pgx.Rows) ([]PlanTask, error) {
	defer rows.Close()
	var tasks []PlanTask
	for rows.Next() {
		var scan planTaskScan
		if err := rows.Scan(scan.targets()...); err != nil {
			return nil, err
		}
		task, err := scan.task()
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tasks, nil
}

type planTaskScan struct {
	read             PlanTask
	generation       int64
	moves            []byte
	startReadmission []byte
	inputs           []byte
}

func (s *planTaskScan) targets() []any {
	task := &s.read
	return []any{&task.Issue, &s.generation, &task.Task, &task.PlanVersion, &task.BlockText, &task.Needs,
		&task.Merges, &task.DoesNotMerge, &task.StepsByDefault, &task.State, &task.StoppedReason, &task.Place.Kind, &task.Place.Position,
		&task.Counts.Pass, &s.moves,
		&task.Branch, &task.JoinConflicts, &task.HoldReason, &task.HoldOriginUnknown,
		&task.StepWait, &task.StepWaitSince, &task.StartReason,
		&task.StepWaitFrom, &task.StartReport, &task.StartTask, &task.StartMovedBack, &s.startReadmission,
		&task.StartPull.Known, &task.StartPull.Repo, &task.StartPull.Number, &task.StartFirst,
		&task.JoinUnmerged, &task.JoinAttempt, &task.PassedHead, &task.JoinedHead, &s.inputs,
		&task.JoinReported, &task.JoinReturnTo, &task.AgentWaitEffect, &task.BlockID, &task.StartFresh,
		&task.EndedUnmerged, &task.VerifyingOver, &task.LegacyJoinEvidence}
}

func (s *planTaskScan) task() (PlanTask, error) {
	task := s.read
	task.Generation = uint64(s.generation)
	task.ID = TaskID{issue: task.Issue, generation: task.Generation, id: task.Task}
	if len(task.Needs) == 0 {
		task.Needs = nil
	}
	if len(task.JoinConflicts) == 0 {
		task.JoinConflicts = nil
	}
	if err := json.Unmarshal(s.inputs, &task.JoinedInputs); err != nil {
		return PlanTask{}, fmt.Errorf("read the joined inputs of task %s of %s: %w", task.Task, task.Issue, err)
	}
	if len(task.JoinedInputs) == 0 {
		task.JoinedInputs = nil
	}
	if len(task.JoinReported) == 0 {
		task.JoinReported = nil
	}
	var err error
	if task.Counts.BackwardMoves, err = decodeBackwardMoves(s.moves); err != nil {
		return PlanTask{}, fmt.Errorf("task %s of %s: %w", task.Task, task.Issue, err)
	}
	if task.Readmission, err = readmissionFrom(s.startReadmission); err != nil {
		return PlanTask{}, fmt.Errorf("task %s of %s: %w", task.Task, task.Issue, err)
	}
	return task, nil
}

var planAgentRoles = builtSQL(pods.AgentRolesCTE("role_steps"))

var planStepRoleJoin = builtSQL(pods.AgentRoleJoinSQL("s"))

var planStepArrays = builtSQL(`coalesce(array_agg(s.position order by s.position), '{}') positions,
	coalesce(array_agg(s.role order by s.position), '{}') roles, coalesce(array_agg(s.type order by s.position), '{}') types,
	coalesce(array_agg(s.agent_key order by s.position), '{}') keys, coalesce(array_agg(s.agent order by s.position), '{}') agents,
	coalesce(array_agg(` + pods.OfAnotherRoleSQL("s") + ` order by s.position), '{}') of_another_role,
	coalesce(array_agg(s.together order by s.position), '{}') together`)

type planStepsScan struct {
	positions                  []int
	roles, types, keys, agents []string
	ofAnotherRole              []bool
	together                   []bool
}

func (s *planStepsScan) targets() []any {
	return []any{&s.positions, &s.roles, &s.types, &s.keys, &s.agents, &s.ofAnotherRole, &s.together}
}

func (s *planStepsScan) steps(issue string, generation uint64, task string) []PlanStep {
	steps := make([]PlanStep, len(s.positions))
	for i, position := range s.positions {
		name := plan.StoredAgentName(s.keys[i], claim.Agent(s.agents[i]))
		steps[i] = PlanStep{Issue: issue, Generation: generation, Task: task, Position: position,
			Role: s.roles[i], Type: plan.Type(s.types[i]), AgentKey: s.keys[i], Agent: claim.Agent(s.agents[i]),
			OfAnotherRole: s.ofAnotherRole[i] || pods.ClaimNameReserved(name, claim.Role(s.roles[i])), Together: s.together[i]}
	}
	return steps
}

func (s *planStepsScan) addTo(steps map[string][]PlanStep, issue string, generation uint64, task string) {
	if len(s.positions) != 0 {
		steps[task] = s.steps(issue, generation, task)
	}
}

const inForce = `source = 'owner' and issue = $1
	and version = (select max(version) from issue_plans newest where newest.issue = issue_plans.issue and newest.generation = issue_plans.generation)`

func (s *Postgres) PlansInForce(ctx context.Context, tx pgx.Tx, issue string) ([]PlanVersion, error) {
	rows, err := tx.Query(ctx, "select "+planVersionColumns+` from issue_plans where `+inForce+`
		order by given_at, generation`, issue)
	if err != nil {
		return nil, fmt.Errorf("read the plans in force of %s: %w", issue, err)
	}
	given, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PlanVersion, error) { return scanPlanVersion(row) })
	if err != nil {
		return nil, fmt.Errorf("read the plans in force of %s: %w", issue, err)
	}
	return given, nil
}

func OwnersNewestPlan(ctx context.Context, store Store, tx pgx.Tx, issue Issue) (*StoredPlan, error) {
	given, err := store.PlansInForce(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	for _, version := range slices.Backward(given) {
		owner, err := GivenByOwner(ctx, store, tx, version, issue)
		if err != nil {
			return nil, fmt.Errorf("read the newest plan an owner gave for %s: %w", issue.Key, err)
		}
		if owner {
			return store.Plan(ctx, tx, issue.Key, version.Generation)
		}
	}
	return nil, nil
}

func PlansOfEarlierOwners(ctx context.Context, store Store, tx pgx.Tx, issue Issue) ([]PlanVersion, error) {
	return plansInForceWhere(ctx, store, tx, issue, fmt.Sprintf("read the plans of %s that earlier owners gave", issue.Key), GivenByEarlierOwners)
}

func PlansOfOwners(ctx context.Context, store Store, tx pgx.Tx, issue Issue) ([]PlanVersion, error) {
	return plansInForceWhere(ctx, store, tx, issue, fmt.Sprintf("read the plans of %s that its owners gave", issue.Key), GivenByOwner)
}

func plansInForceWhere(ctx context.Context, store Store, tx pgx.Tx, issue Issue, describe string,
	keep func(context.Context, Store, pgx.Tx, PlanVersion, Issue) (bool, error)) ([]PlanVersion, error) {
	given, err := store.PlansInForce(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	var plans []PlanVersion
	for _, version := range given {
		kept, err := keep(ctx, store, tx, version, issue)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
		if kept {
			plans = append(plans, version)
		}
	}
	return plans, nil
}

func (s *Postgres) CarryPlan(ctx context.Context, tx pgx.Tx, issue string, from, to uint64, carried bool) error {
	describe := fmt.Sprintf("carry the plan of %s from generation %d to %d", issue, from, to)
	if from == to {
		return fmt.Errorf("%s: a generation is not carried onto itself", describe)
	}
	var held, taken bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issue_plans where issue = $1 and generation = $2),
		exists (select 1 from issue_plans where issue = $1 and generation = $3)`, issue, int64(from), int64(to)).Scan(&held, &taken); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if !held {
		return nil
	}
	if taken {
		return fmt.Errorf("%s: generation %d holds a plan already", describe, to)
	}
	tasks := `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, merges, does_not_merge, steps_by_default, state, block_id)
		select issue, $3, task, plan_version, block_text, needs, merges, does_not_merge, steps_by_default, 'waiting', block_id
		from plan_tasks where issue = $1 and generation = $2`
	var names []string
	if carried {
		tasks = `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, merges, does_not_merge,
			steps_by_default, state, stopped_reason, hold_reason, hold_origin_unknown, running_kind, progress, pass,
			backward_moves, branch, join_conflicts,
			step_wait, step_wait_since, start_reason, step_wait_from, start_report, start_task, start_moved_back, start_fresh, start_readmission,
			start_pull_known, start_pull_repo, start_pull_number, start_first,
			join_unmerged, join_attempt, passed_head, joined_head, joined_inputs,
			block_id, ended_unmerged)
			select issue, $3, task, plan_version, block_text, needs, merges, does_not_merge, steps_by_default,
			state, stopped_reason, hold_reason, hold_origin_unknown, running_kind, progress, pass,
			backward_moves, branch, join_conflicts,
			step_wait, step_wait_since, start_reason, step_wait_from, start_report, start_task, start_moved_back, start_fresh, start_readmission,
			start_pull_known, start_pull_repo, start_pull_number, start_first,
			join_unmerged, join_attempt, passed_head, joined_head, joined_inputs,
			block_id, ended_unmerged
			from plan_tasks where issue = $1 and generation = $2`
		names = []string{`insert into plan_branches (issue, generation, branch, one_task)
			select issue, $3, branch, one_task from plan_branches where issue = $1 and generation = $2 on conflict do nothing`}
		names = append(names, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report,
			task_block_id, attester_block_id, step_id)
			select issue, $3, task, attester, position, entry, attempt, source_head, read_head, verdict, report, task_block_id, attester_block_id, step_id
			from task_attestations where issue = $1 and generation = $2`)
		names = append(names, `update plan_tasks set `+endsStepWait+`
			where issue = $1 and generation = $3 and generation <> $2 and step_wait = '`+string(StepWaitAgent)+`'`)
	}
	for _, statement := range append([]string{
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at, earlier_givers, added)
			select issue, $3, version, source, artifact_id, given_by, given_at, earlier_givers, added from issue_plans where issue = $1 and generation = $2`,
		tasks,
		`insert into retained_task_roles (issue, generation, task, member, role, type, agent_key, agent)
			select issue, $3, task, member, role, type, agent_key, agent
			from retained_task_roles where issue = $1 and generation = $2`,
		`insert into plan_roles (issue, generation, role, plan_version, type, model, prompt)
			select issue, $3, role, plan_version, type, model, prompt
			from plan_roles where issue = $1 and generation = $2`,
	}, names...) {
		if _, err := tx.Exec(ctx, statement, issue, int64(from), int64(to)); err != nil {
			return fmt.Errorf("%s: %w", describe, err)
		}
	}
	if carried {
		carriedEvidence, err := s.Attestations(ctx, tx, issue, to)
		if err != nil {
			return fmt.Errorf("%s: %w", describe, err)
		}
		for _, a := range carriedEvidence {
			if err := s.queueAttestationRecord(ctx, tx, a); err != nil {
				return fmt.Errorf("%s: %w", describe, err)
			}
		}
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) MarkEndedUnmerged(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tasks []string) error {
	if len(tasks) == 0 {
		return nil
	}
	describe := fmt.Sprintf("mark the tasks %v of %s at generation %d as carried unmerged from the ended change", tasks, issue, generation)
	rows, err := tx.Query(ctx, `update plan_tasks set ended_unmerged = true
		where issue = $1 and generation = $2 and task = any($3) returning task`, issue, int64(generation), tasks)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	marked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	for _, task := range tasks {
		if !slices.Contains(marked, task) {
			return fmt.Errorf("%s: its plan holds no task %s", describe, task)
		}
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) MarkVerifyingOver(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) error {
	describe := fmt.Sprintf("name task %s of %s at generation %d as the task its verifying stands over", task, issue, generation)
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from plan_tasks where issue = $1 and generation = $2 and task = $3)`,
		issue, int64(generation), task).Scan(&held); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if !held {
		return fmt.Errorf("%s: its plan holds no task %s", describe, task)
	}
	if _, err := tx.Exec(ctx, `update plan_tasks set verifying_over = (task = $3)
		where issue = $1 and generation = $2 and verifying_over <> (task = $3)`, issue, int64(generation), task); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) DeletePlan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	tag, err := tx.Exec(ctx, `delete from issue_plans where issue = $1 and generation = $2`, issue, int64(generation))
	if err != nil {
		return fmt.Errorf("delete the plan of %s at generation %d: %w", issue, generation, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) DeleteTasks(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tasks []string) error {
	describe := fmt.Sprintf("delete tasks %v of the plan of %s at generation %d", tasks, issue, generation)
	rows, err := tx.Query(ctx, `delete from plan_tasks where issue = $1 and generation = $2 and task = any($3)
		and state in ('waiting', 'stopped') returning task`, issue, int64(generation), tasks)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	deleted, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	var kept []string
	for _, task := range tasks {
		if !slices.Contains(deleted, task) && !slices.Contains(kept, task) {
			kept = append(kept, task)
		}
	}
	if len(kept) > 0 {
		return fmt.Errorf("%s: the plan holds no waiting or stopped task %v", describe, kept)
	}
	if len(deleted) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `update defects set carried_by = null, carried_task = ''
		where issue = $1 and carried_by = $2 and kind = '`+string(DefectKindDefect)+`' and carried_task = any($3) and `+openDefect,
		issue, int64(generation), deleted); err != nil {
		return fmt.Errorf("%s: give back the carries of the removed tasks: %w", describe, err)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) MoveTask(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, state TaskState) error {
	describe := fmt.Sprintf("move task %s of %s at generation %d to %s %d, %s", task.id, task.issue, task.generation, place.Kind, place.Position, state)
	if task.zero() {
		return fmt.Errorf("%s: %w", describe, errNoTask)
	}
	switch state {
	case TaskWaiting, TaskRunning, TaskPassed, TaskDone, TaskLeft:
	case TaskStopped:
		return fmt.Errorf("%s: a stop is StopTask's, which records why", describe)
	case TaskHeld:
		return fmt.Errorf("%s: no writer holds a task", describe)
	default:
		return fmt.Errorf("%s: no task has that state", describe)
	}
	if !place.valid() {
		return fmt.Errorf("%s: no task stands at that place", describe)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set running_kind = $4, progress.position = $5, state = $6,
		stopped_reason = case when $6 = 'left' then stopped_reason else '' end, hold_reason = '', hold_origin_unknown = false,
		ended_unmerged = ended_unmerged and $6 <> 'running',
		`+endsStepWait+`, `+endsJoin+`
		where issue = $1 and generation = $2 and task = $3 and state <> 'left'
		and ($4 <> 'step' or exists (select 1 from retained_roles where retained_roles.issue = $1 and retained_roles.generation = $2
			and retained_roles.task = $3 and retained_roles.position = $5))`,
		task.issue, int64(task.generation), task.id, place.Kind, place.Position, state)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is in the workflow, or the task no such step", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) StopTask(ctx context.Context, tx pgx.Tx, task TaskID, reason string) error {
	describe := fmt.Sprintf("stop task %s of %s at generation %d", task.id, task.issue, task.generation)
	if task.zero() {
		return fmt.Errorf("%s: %w", describe, errNoTask)
	}
	if reason == "" {
		return fmt.Errorf("%s: a stop records why", describe)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set state = 'stopped', stopped_reason = $4, hold_reason = '',
		`+endsStepWait+`, `+endsJoin+`
		where issue = $1 and generation = $2 and task = $3 and state not in ('done', 'left')`, task.issue, int64(task.generation), task.id, reason)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is not done and in the workflow", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

const endsStepWait = `step_wait = '', step_wait_since = null, start_reason = '',
	step_wait_from = '', start_report = '', start_task = '', start_moved_back = false, start_fresh = false, start_readmission = null,
	start_pull_known = false, start_pull_repo = '', start_pull_number = 0, start_first = false`

const endsJoin = `progress.join_reported = '{}', progress.join_return_to = 0`

func (s *Postgres) AgentWaiters(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]RunningStep, error) {
	describe := fmt.Sprintf("read the steps of %s at generation %d that wait for their agent", issue, generation)
	var raw []byte
	if err := tx.QueryRow(ctx, string(agentWaitersQuery), issue, int64(generation)).Scan(&raw); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	rows, _, err := pods.DecodeRunning(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	steps := make([]RunningStep, len(rows))
	for i, row := range rows {
		steps[i] = stepOfRow(row)
	}
	return steps, nil
}

func (s *Postgres) IssuesWithAgentWaiters(ctx context.Context, tx pgx.Tx, keys []string) ([]string, error) {
	rows, err := tx.Query(ctx, string(issuesWithAgentWaitersQuery), keys)
	if err != nil {
		return nil, fmt.Errorf("read which of %d issues hold a step that waits for its agent: %w", len(keys), err)
	}
	waited, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which of %d issues hold a step that waits for its agent: %w", len(keys), err)
	}
	return waited, nil
}

func (s *Postgres) IssuesWithJoinWaiters(ctx context.Context, tx pgx.Tx, keys []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select i.key from issues i where i.key = any($1::text[]) and exists (select 1 from plan_tasks t
		where t.issue = i.key and t.generation = i.generation and t.state = $2 and t.step_wait = $3) order by i.key`, keys, string(TaskRunning), string(StepWaitJoin))
	if err != nil {
		return nil, fmt.Errorf("read which of %d issues hold a step that waits for its join: %w", len(keys), err)
	}
	waited, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which of %d issues hold a step that waits for its join: %w", len(keys), err)
	}
	return waited, nil
}

var (
	agentWaitersQuery           = builtSQL("select " + pods.AgentWaitersColumn("$1::text", "$2::bigint"))
	issuesWithAgentWaitersQuery = builtSQL("select i.key from issues i where i.key = any($1::text[]) and json_array_length(" +
		pods.AgentWaitersColumn("i.key", "i.generation") + ") > 0")
)

func (s *Postgres) HasPlan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (bool, error) {
	var has bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issue_plans where issue = $1 and generation = $2)`,
		issue, int64(generation)).Scan(&has); err != nil {
		return false, fmt.Errorf("read whether %s has a plan at generation %d: %w", issue, generation, err)
	}
	return has, nil
}

func (s *Postgres) ReturnCounts(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (ReturnCounts, error) {
	describe := fmt.Sprintf("read the counts of returns of task %s of %s at generation %d", task, issue, generation)
	has, err := s.HasPlan(ctx, tx, issue, generation)
	if err != nil {
		return ReturnCounts{}, err
	}
	if !has {
		rows, err := s.Phases(ctx, tx, issue)
		if err != nil {
			return ReturnCounts{}, fmt.Errorf("%s: %w", describe, err)
		}
		return ImplementerCounts(rows), nil
	}
	var counts ReturnCounts
	var moves []byte
	err = tx.QueryRow(ctx, `select pass, backward_moves from plan_tasks
		where issue = $1 and generation = $2 and task = $3`, issue, int64(generation), task).
		Scan(&counts.Pass, &moves)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReturnCounts{}, fmt.Errorf("%s: the plan holds no such task", describe)
	}
	if err != nil {
		return ReturnCounts{}, fmt.Errorf("%s: %w", describe, err)
	}
	if counts.BackwardMoves, err = decodeBackwardMoves(moves); err != nil {
		return ReturnCounts{}, fmt.Errorf("%s: %w", describe, err)
	}
	return counts, nil
}

func ImplementerCounts(rows []PhaseRow) ReturnCounts {
	row := RoleRowOfNoStep(rows, claim.RoleImplementer)
	return ReturnCounts{Pass: row.Pass, BackwardMoves: row.BackwardMoves}
}

func (s *Postgres) PutReturnCounts(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, c ReturnCounts) error {
	describe := fmt.Sprintf("put the counts of returns of task %s of %s at generation %d", task, issue, generation)
	has, err := s.HasPlan(ctx, tx, issue, generation)
	if err != nil {
		return err
	}
	if !has {
		rows, err := s.Phases(ctx, tx, issue)
		if err != nil {
			return fmt.Errorf("%s: %w", describe, err)
		}
		row := RoleRowOfNoStep(rows, claim.RoleImplementer)
		row.Issue, row.Role = issue, claim.RoleImplementer
		row.Pass, row.BackwardMoves = c.Pass, c.BackwardMoves
		return s.PutPhase(ctx, tx, row)
	}
	moves, err := encodeBackwardMoves(c.BackwardMoves)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set pass = $4, backward_moves = $5
		where issue = $1 and generation = $2 and task = $3`,
		issue, int64(generation), task, c.Pass, moves)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

func scanPlanVersion(row scanner, extra ...any) (PlanVersion, error) {
	var scan planVersionScan
	if err := row.Scan(append(scan.targets(), extra...)...); err != nil {
		return PlanVersion{}, err
	}
	return scan.version(), nil
}

type planVersionScan struct {
	read       PlanVersion
	generation int64
	givenBy    string
	earlier    []string
}

func (s *planVersionScan) targets() []any {
	return []any{&s.read.Issue, &s.generation, &s.read.Version, &s.read.Source, &s.read.ArtifactID, &s.givenBy, &s.read.GivenAt, &s.earlier}
}

func (s *planVersionScan) version() PlanVersion {
	version := s.read
	version.Generation, version.GivenBy, version.GivenAt = uint64(s.generation), claim.Token(s.givenBy), version.GivenAt.UTC()
	for _, giver := range s.earlier {
		version.EarlierGivers = append(version.EarlierGivers, claim.Token(giver))
	}
	return version
}

func encodeBackwardMoves(moves map[string]int) ([]byte, error) {
	if len(moves) == 0 {
		return []byte("{}"), nil
	}
	encoded, err := json.Marshal(moves)
	if err != nil {
		return nil, fmt.Errorf("encode the backward move counts: %w", err)
	}
	return encoded, nil
}

func decodeBackwardMoves(raw []byte) (map[string]int, error) {
	if bytes.Equal(raw, []byte("{}")) {
		return nil, nil
	}
	moves := map[string]int{}
	if err := json.Unmarshal(raw, &moves); err != nil {
		return nil, fmt.Errorf("decode the backward move counts: %w", err)
	}
	if len(moves) == 0 {
		return nil, nil
	}
	return moves, nil
}

const planRoleArrays = `coalesce(array_agg(r.role order by r.role), '{}') role_names,
	coalesce(array_agg(r.plan_version order by r.role), '{}') role_versions,
	coalesce(array_agg(r.type order by r.role), '{}') role_types,
	coalesce(array_agg(r.model order by r.role), '{}') role_models,
	coalesce(array_agg(r.prompt order by r.role), '{}') role_prompts`

type planRolesScan struct {
	names, types, models, prompts []string
	versions                      []int
}

func (s *planRolesScan) targets() []any {
	return []any{&s.names, &s.versions, &s.types, &s.models, &s.prompts}
}

func (s *planRolesScan) roles(issue string, generation uint64) []PlanRole {
	roles := make([]PlanRole, len(s.names))
	for i, name := range s.names {
		roles[i] = PlanRole{Issue: issue, Generation: generation, Role: name, PlanVersion: s.versions[i],
			Type: plan.Type(s.types[i]), Model: s.models[i], Prompt: s.prompts[i]}
	}
	return roles
}
