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
)

// The plan of an issue is four tables (store migrations 20261117034837_issue_plans and
// 20261205150814_plan_roles): the versions given for it (issue_plans), the tasks of the plan
// (plan_tasks), each with where it stands and its counts of returns, the steps of each task
// (plan_steps), and the roles the plan defines (plan_roles). Every row is keyed by the issue and
// its generation, and no row names an issues row, because an owner can give a plan before the
// daemon records its issue: such a plan is written at generation 0. An issue that ran before plans
// has no rows, and goes on as it did then. The count of starts of a step is not the plan's: it lives
// in step_starts alone, one row for each run, at the place TaskPlace.StepPlace names. Beside them,
// plan_branches holds each branch name a generation of the issue gave to one of its tasks (store
// migration 20261202072600_task_copies). A later allocation uses it to recognize a previously used
// name. A carried plan copies it, and neither DeleteTasks nor DeletePlan deletes it.
// A task's hold is a column of its row (store migration 20261204000100_task_held), and so are the
// wait of the step at its place and the reason a start of that step that waits for its agent kept
// (store migration 20261204000200_step_wait), and what else that start kept for after the wait
// (store migration 20261204000201_waited_starts). So are the wait of that step for the join of its
// task's needs, whether the join branch merged into the task's branch, and the attempt of the join
// (store migration 20261204062900_join_wait). Whether a step runs together with the step before it
// is a column of the step's row (store migration 20261203062644_plan_step_together).

const (
	// PlanSourceOwner is a version the issue's owner gave (register_plan), at the version of its
	// document.
	PlanSourceOwner = "owner"
	// PlanSourceDefault is the project's default steps as one task, written at the start of the
	// work of a generation no owner's plan reached, or whose experiment's group takes no plan from
	// its owner: version 0, no document and no giver. A later version an owner gives an issue of
	// that group, which changes nothing but the text of its running task default (the workflow's
	// versionRefusal), keeps this source, since the issue still runs the default steps, and names
	// its document, its version and its giver.
	PlanSourceDefault = "default"
)

// TaskState is the state of a task (PlanTask.State). A task whose issue leaves the workflow before
// the task is done is left: it keeps its place, and the reason it was stopped for where it was
// stopped, and nothing starts it again, since a todo opens a new run with rows of its own. A held
// task stands where it stood, for the reason its hold reads (PlanTask.HoldReason), until its
// release writes it running at the same place, or waiting at no act where it stood at no act
// (HoldTask, ReleaseTask), a move writes its state and place (MoveTask), or a stop writes it
// stopped (StopTask), each of which ends the hold: each reader of a running task reads a held task
// as it reads a running task of a held issue.
type TaskState string

// The states of a task, each the word plan_tasks.state stores.
const (
	TaskWaiting TaskState = "waiting"
	TaskRunning TaskState = "running"
	TaskHeld    TaskState = "held"
	// TaskPassed finished its own steps and still waits for attestation.
	TaskPassed  TaskState = "passed"
	TaskDone    TaskState = "done"
	TaskStopped TaskState = "stopped"
	TaskLeft    TaskState = "left"
)

// RunningOrHeld says whether state is running (TaskRunning) or held (TaskHeld): a held task stands
// at its place as a running task of a held issue does, so each reader of a running task reads it as
// one.
func (state TaskState) RunningOrHeld() bool { return state == TaskRunning || state == TaskHeld }

// StepsPassed says that the task finished its own steps, whether or not it is attested.
func (state TaskState) StepsPassed() bool { return state == TaskPassed || state == TaskDone }

// StepWait is what the step at a running task's place waits for before its start is delivered
// (PlanTask.StepWait): nothing, the join of its task's needs, or its agent, which runs a step of
// another task of the issue. A step that waits is no running step (Issue.Running): nothing of it
// has started. A passed task waits for nothing but the verifying of another task
// (StepWaitVerifying), and a running task waits for that verifying in place of its attestation.
type StepWait string

const (
	// StepWaitNone is a step that waits for nothing.
	StepWaitNone StepWait = ""
	// StepWaitJoin is a step that waits for the join of its task's needs, which the task_branch row
	// of its task makes on GitHub and whose end is the fact intake.TaskJoined (WaitForJoin writes
	// it, PlanTask.JoinAttempt names the join waited for).
	StepWaitJoin StepWait = "join"
	// StepWaitAgent is a step that waits for its agent, which runs a step of another task.
	StepWaitAgent StepWait = "agent"
	// StepWaitAttestation releases the step's agent while failed inputs are corrected, or
	// while the task's last pass waits for the run's final attestation barrier.
	StepWaitAttestation StepWait = "attestation"
	// StepWaitVerifying is a passed task, or a running task that waited for its attestation, whose
	// rejoin or return the verifying of another task of its plan holds: nothing re-attests until
	// that verifying ends. The core's releaseVerifying clears the wait of a passed task and
	// restores the attestation wait of a running task so the attestation pass can rejoin it.
	StepWaitVerifying StepWait = "verifying"
)

// The kinds of act a task stands at (TaskPlace.Kind), which are the kinds the count of starts keys
// a place by (StepPlace.Kind) and a step record names: a step of the task, from place 1, and the
// task's retro and its merge, at place 0, which no plan names. Each is the word contracts gives
// the kind of a step record (steprecord). A task at no act has the kind "" at place 0.
const (
	PlaceStep  = steprecord.KindStep
	PlaceRetro = steprecord.KindRetro
	PlaceMerge = steprecord.KindMerge
)

// PlanVersion is one version of the plan of an issue at one generation. The highest version of a
// generation is the plan in force. An owner's version is the version of its document (ArtifactID)
// it gave; a default plan has version 0, no document and no giver, and a later version of it an
// owner gave (PlanSourceDefault) names all three. GivenBy is the claim token of the giver the
// store added last, and GivenAt the time of that giver's first give of the version.
// A give by an owner the version names already, as GivenBy or among EarlierGivers, changes nothing
// (AddPlanGiver), so an earlier giver that gives the version again stays an earlier giver: GivenBy
// is not always the owner that gave the version last, nor GivenAt the time of its last give.
// EarlierGivers is each other owner the store added as a giver of the same version at the same
// generation before GivenBy (store migration 20261124033010_plan_earlier_givers), nil for none: a
// version's givers are a set, and an owner's give of a version in force that names another giver
// adds that owner (AddPlanGiver). A version is its owners' while one of its givers is an architect
// of the issue's tree (GivenByOwner).
//
// Added is the ids of the tasks an owner's version added over the version in force when the
// workflow took it, in the plan's order (workflow's addedTasks): every task of a generation's first
// version, [] for a version that adds none. PutPlan records it (store migration
// 20261204223521_plan_added) and CarryPlan copies it; register_plan reads it back once the fact of
// a give is taken (PlanAdded) and answers it (`plan.added`). The plan reads (Plan, PlansOf,
// PlansInForce, OwnersNewestPlan and FirstStepPlansOf) leave it nil.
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
	// NeedsUnrecorded marks a version stored before intake recorded the needs of a plan's tasks
	// (issue_plans.needs_unrecorded, store migration 20261222060122_plan_needs_recorded): the
	// version in force of its generation at the upgrade with two or more task rows and every needs
	// array empty. No later writer marks a version (PutPlan writes false), and a carry copies the
	// mark (CarryPlan), so the hold of such a plan (HoldPlanSinks) holds it alone.
	NeedsUnrecorded bool
}

// Givers is every owner that gave v, the giver the store added last (GivenBy) first, and none for a
// default plan.
func (v PlanVersion) Givers() []claim.Token {
	if v.GivenBy == "" {
		return v.EarlierGivers
	}
	return slices.Concat([]claim.Token{v.GivenBy}, v.EarlierGivers)
}

// GivenByOwner says whether a giver of version (PlanVersion.Givers) is an architect of issue's tree
// now, as store reads the tree (ArchitectOfTree): the one rule by which a version is its owners'.
// A default plan has no giver and is nobody's. Each reader of an owner's plans judges by it through
// the store its caller hands (GivenByEarlierOwners, OwnersNewestPlan, FirstStepPlansOf), so the
// first step judges the same tree as the route that took the plan.
func GivenByOwner(ctx context.Context, store Store, tx pgx.Tx, version PlanVersion, issue Issue) (bool, error) {
	return givenByOwner(version, issue, func() ([]Issue, error) { return store.TreeIssues(ctx, tx, issue.Tree) })
}

// givenByOwner is the rule of GivenByOwner, with members the records of issue's tree, read only
// where a giver is an architect but not the tree root's (architectOfTree).
func givenByOwner(version PlanVersion, issue Issue, members func() ([]Issue, error)) (bool, error) {
	for _, giver := range version.Givers() {
		owner, err := architectOfTree(giver, issue, members)
		if err != nil || owner {
			return owner, err
		}
	}
	return false, nil
}

// givenOverTree says whether judging the givers of versions as owners of issue (givenByOwner) can
// read issue's tree: a giver of one of them is an architect, but not the tree root's.
func givenOverTree(issue Issue, versions []PlanVersion) (bool, error) {
	reads := false
	for _, version := range versions {
		if _, err := givenByOwner(version, issue, func() ([]Issue, error) { reads = true; return nil, nil }); err != nil {
			return false, err
		}
	}
	return reads, nil
}

// GivenByEarlierOwners says whether version, the plan in force of a generation of issue, is one
// that only earlier owners gave: an owner's version (PlanSourceOwner) of which no giver is an
// architect of issue's tree now (GivenByOwner). Adoption and an orphan's re-admission can change
// the owners without changing the plan's givers. The first-step selection separately checks
// whether passing over that plan would omit work.
func GivenByEarlierOwners(ctx context.Context, store Store, tx pgx.Tx, version PlanVersion, issue Issue) (bool, error) {
	if version.Source != PlanSourceOwner {
		return false, nil
	}
	owners, err := GivenByOwner(ctx, store, tx, version, issue)
	return !owners && err == nil, err
}

// TaskPlace is where a task stands: at a step (PlaceStep, Position from 1), at its retro or its
// merge (Position 0), or at no act (Kind "", Position 0).
type TaskPlace struct {
	Kind     string
	Position int
}

// StepPlace is the place task stands at as the count of starts keys it: the start of the step
// running there inserts a run at the next count (StartRun), and its record's id names it.
func (p TaskPlace) StepPlace(task string) StepPlace {
	return StepPlace{Task: task, Kind: p.Kind, Place: p.Position}
}

// TaskPlace is p's kind and position without its task identity.
func (p StepPlace) TaskPlace() TaskPlace {
	return TaskPlace{Kind: p.Kind, Position: p.Place}
}

// Started says whether a task standing at p has started its work: it stands at a step, its retro
// or its merge. A task at no act has not: it waits there for its first step, and a stop keeps it
// there (StopTask keeps the place), so a task stopped at no act is one whose work never ran.
func (p TaskPlace) Started() bool {
	return p != TaskPlace{}
}

// Rank orders the places of one task's line: no act first, then each step by its place, then the
// retro, then the merge. A move back goes to a place of a lower rank, and a step that ran stands
// at a lower rank than the place the task stands at, whatever phase each runs as: every step of a
// role the issue's plan defines runs as step, so only the place tells two of them apart.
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

// nearest folds the places of a role seen in line order into the one nearest the place whose Rank
// is rank: the latest at or before it, else the first after it; ok is false while it has seen
// none. A role can stand at two places of a task, and the one a reader with no run to go by means
// is the one the task stands at or left last, or, before the first, the first: the place of the
// role's row where the task stands.
type nearest struct {
	rank  int
	place TaskPlace
	ok    bool
}

// see folds place, the next in line order, into n.
func (n *nearest) see(place TaskPlace) {
	if !n.ok || place.Rank() <= n.rank {
		n.place, n.ok = place, true
	}
}

// valid says whether p is a place a task can stand at.
func (p TaskPlace) valid() bool {
	switch p.Kind {
	case PlaceStep:
		return p.Position >= 1
	case "", PlaceRetro, PlaceMerge:
		return p.Position == 0
	}
	return false
}

// ReturnCounts are the counts of returns of one task, which an issue with no plan rows keeps on its
// implementer's phases row (PhaseRow's Pass and BackwardMoves, each documented there).
// BackwardMoves is nil where no move back was counted.
type ReturnCounts struct {
	Pass          int
	BackwardMoves map[string]int
}

// PlanTask is one task of a plan. PlanVersion is the version that wrote its text; BlockText, Needs,
// Merges and StepsByDefault are what that version's block says. Dispatch owns the block's part,
// parent and owner. The task row stores its runtime state, counts, branch and join results.
// HoldOriginUnknown preserves a legacy hold whose origin was not recorded.
// The issue alone stores a start held for open children (Issue.ChildrenWait).
// StepWait and StepWaitSince describe a start waiting for its join or its agent, or a passed task,
// or a running one that waited for its attestation, waiting for the verifying of another
// (StepWaitVerifying).
// JoinAttempt fences the result of that join. A move or stop ends the wait, but keeps its attempt.
// WaitedStart stores the work that the waiting start must send when the join or agent is ready,
// or the reason and re-admission a task at no act keeps for its first start (KeepStartAtNoAct).
// JoinReported and JoinReturnTo are what the task keeps of the reports of the steps that run
// together at its place (ReportJoinedStep, RetractJoinedReport, store migration
// 20261203095600_join_reports): the place of each step of that join whose report the join has taken,
// nil for none, and the earliest step a failed report of it named as the one the task returns to,
// 0 for none; a move and a stop of the task clear both.
type PlanTask struct {
	// ID is the task's stored identity, populated by store reads, not by plan writers.
	ID          TaskID
	Issue       string
	Generation  uint64
	Task        string
	PlanVersion int
	BlockText   string
	Needs       []string
	Attests     []string
	Merges      bool
	// StepsByDefault says that the block names no step, so the task's steps (PlanStep) are the
	// default steps it runs (plan.StepsOf), not steps its block names: a later version is compared
	// with the block as it was given, which names none (plan.ChangedTasks).
	StepsByDefault bool
	State          TaskState
	StoppedReason  string
	Place          TaskPlace
	Counts         ReturnCounts
	Branch         string
	// BranchAllocation is nonzero when this task was freshly assigned a previously used ref.
	BranchAllocation int64
	JoinConflicts    []string
	JoinUnmerged     bool
	JoinAttempt      int
	HoldReason       HoldReason
	// HoldOriginUnknown says that the hold of a held or stopped task at no act came from no phase
	// the record knows: a hold an earlier release left with no phase (issues.held_from null), which
	// store migration 20261207052831_step_runs keeps on the task (plan_tasks.hold_origin_unknown)
	// rather than reading into it the admitted its place at no act derives. Such a task stands held
	// from no phase (TaskStanding, Hold.From ""), so its issue stands at held itself (StandsAt). It
	// is false for every other task, a task held from admitted among them, whose origin the record
	// knows. A new reason of the hold keeps it (HoldTask), and so does a stop, which keeps the
	// task's place (StopTask); the end of the hold ends it (ReleaseTask, MoveTask); a carry that
	// carries its run copies it (CarryPlan); a new task, and a copy that starts its plan from its
	// start, holds none. The table holds it to a held or stopped task at no act whose hold is not
	// for its children (plan_tasks_hold_origin_unknown_check).
	HoldOriginUnknown bool
	StepWait          StepWait
	StepWaitSince     *time.Time
	// AgentWaitEffect is plan_tasks.agent_wait_effect: positive where the workflow core owns the
	// step's wait for its agent, zero for a legacy wait. A carry to a new generation does not copy
	// it: the core withdraws the old generation's wait and owns the new one only once it marks it.
	AgentWaitEffect int64
	WaitedStart
	// PassedHead is the last passed implementation SHA, or the last step's read head for a
	// task that does not implement. JoinedHead and JoinedInputs hold trusted ancestry reads.
	PassedHead   string
	JoinedHead   string
	JoinedInputs map[string]string
	JoinReported []int
	JoinReturnTo int
	// EndedUnmerged says that the task was carried into the issue's next change from the run before
	// it, which ended, and that its work did not merge there: its passed head was empty, or its own
	// pull request had not merged as the issue's work (workflow's versionChange, read before the
	// change's clear deletes that run's pull request rows). A join reads such a task as no input
	// once its steps passed (JoinInputs, the daemon's task_branch join): a task that needs it joins
	// only what merged. A carry that carries its run copies it (CarryPlan); a new task, and a copy
	// that starts its plan from its start, holds none. The task's return to its own work, a move to
	// running (MoveTask), ends it: what the task passes from then on is its change's work.
	EndedUnmerged bool
	// VerifyingOver says that the issue's verifying stands over this task, one task of its
	// generation: every entry into verifying writes it (MarkVerifyingOver), the merge's on the task
	// that merged and the end of a next change with no pull request on the change's merging task, so
	// the task still reads as the one the close waits over once a version makes another task the
	// plan's sink. Where rows name none (a release before the name, or an older daemon after its
	// migration), the engine names the task the loader reads as verifying before it writes a version
	// (workflow's planGiven). A carry to a new generation copies no mark (CarryPlan).
	VerifyingOver bool
	// MergerOwedEntry is the entry of the merger's run whose completion the task's taken merge still
	// owes (the workflow core's MergerDebt), 0 for none: each task that merges owes its own, and the
	// completion of one merge clears no other's (SetMergerOwed, which also keeps
	// Issue.MergerCompletionOwed true while any task of the generation owes one). A carry to a new
	// generation copies none (CarryPlan).
	MergerOwedEntry int64
	// StartedBase is the base the task's pull request started on where a version taken while the
	// task worked would give it another (plan_tasks.started_base, KeepStartedBase), "" for none: its
	// implementer's completion is held to it in place of BaseOf's answer (api's handoffPosition). The
	// end of the task's attempt clears it (StopTask, and MoveTask to no act, done or left), so a new
	// attempt takes the plan's base.
	StartedBase string
}

// WaitedStart is what the start of the step at a running task's place keeps on the task's row when
// it waits for its join or its agent (KeepWaitedStart). The later start raises the entry and sends
// that same work. StepWaitFrom and StartMovedBack become RunEntry.From and RunEntry.MovedBack.
// StartReport is the preceding step's report; a legacy report can also hold its pull-request text.
// After a step of a role the issue's plan defines whose verdict and summary the standing names
// (workflow's deploymentReportInStanding), it keeps only that step's commit, and a task composed
// from it reads the verdict and summary in the standing it is composed with.
// StartReason is the start's reason, a move back's or a restart's (store migration
// 20261204000200_step_wait); and StartTask is a task the start tells as written in place of one
// composed, the task the return out of awaiting_children hands its start. StartPull keeps the
// selection composed with that work; its zero value is unknown for legacy work. StartFirst marks
// a task's first start, whose text names no own pull request and whose actual start resolves it.
// It is false for legacy work, whatever phase StepWaitFrom names. Readmission is the
// person's re-admission the start names (SuperviseRequest.Readmission, plan_tasks.start_readmission),
// kept so the start after the wait names it too.
// StartReason and Readmission also keep the next first start of a task waiting at no act
// (KeepStartAtNoAct, workflow's waitAtNoAct and WriteReadyStart): a restart waiting for unfinished
// needs keeps its reason, and a person's todo on a held root keeps that re-admission; the defects a
// return carries for the task stay on their own rows (Defect.CarriedTask), which that start reads
// too. That start reads both before moving the task clears them. Each field is empty, false or nil
// where the start kept none of it, and the zero WaitedStart is the row of every task that kept no
// start since its last move. AgentWaitEffect is positive where the workflow core owns this wait for
// an agent (the id of its await_agent effect): the start writes it to plan_tasks.agent_wait_effect
// so the legacy hand-on fences a core-owned wait (pods.RunningRow.AgentWaitEffect), and the start
// after the wait (SetStepWait to none) clears it. AgentWaitSince is the moment that await_agent
// holds the start from (its AgentWait.Since), which the start writes as the wait's moment
// (step_wait_since) where its move ended the wait the core's save wrote, so the core's next load
// orders its waiters as it decided them. StartFresh says a retry asked the held start to begin its
// claim in a session of its own (the workflow core's Owe.Fresh, plan_tasks.start_fresh): the core
// reads it as its wait's start, and the start after the wait asks for that session. AfterSignOff
// says the start is the merger's start the owner's sign-off was owed (workflow's followsSignOff,
// SuperviseRequest.AfterSignOff, plan_tasks.start_after_sign_off), held while the merger's agent
// does another merge: the start after the wait carries the mark, and a retry's hold of the start
// again carries none.
type WaitedStart struct {
	StepWaitFrom   phase.Phase
	StartReport    string
	StartReason    string
	StartTask      string
	StartPull      PullRequestSnapshot `json:"-"`
	StartFirst     bool                `json:"-"`
	StartMovedBack bool
	StartFresh     bool `json:",omitempty"`
	AfterSignOff   bool `json:",omitempty"`
	Readmission    *Readmission
	// AgentWaitEffect and AgentWaitSince are not read back with the kept start; they write the
	// marker column and the wait's moment alone.
	AgentWaitEffect int64     `json:"-"`
	AgentWaitSince  time.Time `json:"-"`
}

// StartAnswer is what the workflow core made of a start the engine handed it (workflow's
// CoreEvents.Start, internal/corerun/workflowcore's Events.Start).
type StartAnswer int

const (
	// StartNothing: the core made nothing of the start. Its task no longer stands at that step of
	// the line (the task moved, the step changed, or the task is not running), or the core already
	// holds a wait of that task there, or already owes its start there.
	StartNothing StartAnswer = iota
	// StartOwed: the step's agent is free, and the core owed the start at once (an owe_task whose
	// carrier made it, Engine.StartHandedStep).
	StartOwed
	// StartWaits: the step's agent is busy, and the core holds the start on its one wait for that
	// agent (an await_agent whose carrier kept it, keepAgentWait).
	StartWaits
)

// BranchOf is the GitHub branch task works on, for the task of the issue keyed issueKey: the branch
// its row holds, or the issue's own branch (claim.IssueBranch) where it holds none, which is the
// branch of every task of a release before tasks had branches of their own. Each reader of a task's
// branch reads it here.
func (t PlanTask) BranchOf(issueKey string) string {
	if t.Branch == "" {
		return claim.IssueBranch(issueKey)
	}
	return t.Branch
}

// JoinBranchOf is the join branch of task, for the task of the issue keyed issueKey: its branch
// (BranchOf) with claim.JoinBranchSuffix, the branch the join of its needs is made on where it
// needs several tasks.
func (t PlanTask) JoinBranchOf(issueKey string) string {
	return t.BranchOf(issueKey) + claim.JoinBranchSuffix
}

// IssueBranches is each branch of the issue keyed issueKey that its plan names, once, in order:
// the issue's own branch (claim.IssueBranch), then the branch of each task of plan (BranchOf). A
// nil plan, a generation no plan reached, names the issue's own branch alone. The close of a held
// root reads GitHub on each (api's heldRootRead) and the workflow judges that read against the same
// list (workflow's heldCloseRefusal), so a branch the plan gained since the read is one the close
// has not read.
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

// ReadsRun fences an attestation ancestry read to this stored task's canonical place and run entry.
func (t PlanTask) ReadsRun(run Run, position int, entry int64) bool {
	return !t.ID.zero() && !run.Ref.zero() && run.Ref.Task() == t.ID &&
		run.Ref.Place() == t.Place.StepPlace(t.Task) && t.Place.Position == position && run.Entry.Entry == entry
}

// PlanStep is one step of a task, at its place from 1: the role that runs it, the type of its
// role's work (plan.Type), the agent key the plan names for it ("" for none), the name of its
// agent (Agent; plan.StoredAgentName is the one rule for a step's stored name, which AgentName
// applies) and whether it runs together with the step at the place before it (Together).
type PlanStep struct {
	Issue      string
	Generation uint64
	Task       string
	Position   int
	Role       string
	Type       plan.Type
	AgentKey   string
	// Agent is the stored name NameAgents assigns. The run stores the claim that actually starts.
	Agent claim.Agent
	// OfAnotherRole selects the role's own claim instead of the stored name: this is another
	// role's step (pods.AgentRoleSQL), or the retained name is reserved by another built-in role's
	// claim identity (pods.ClaimNameReserved). Reads compute it; no plan column stores it.
	OfAnotherRole bool
	// Together is plan.Step.Together: the step runs together with the step at the place before
	// it, which the plan joined to it with `+`. A step at place 1 never does (the store's
	// plan_steps_together_check), and a row the release before 20261203062644_plan_step_together
	// wrote holds false, a step that runs after the step before it.
	Together bool
}

// PlanRole stores an issue role from a plan block or a repository role file with the version
// that adopted its definition.
type PlanRole struct {
	Issue       string
	Generation  uint64
	Role        string
	PlanVersion int
	Type        plan.Type
	Model       string
	Prompt      string
}

// PlanRole is the role as the plan package reads a role block (plan.PlanRole): its name, its type,
// its model and its prompt.
func (r PlanRole) PlanRole() plan.PlanRole {
	return plan.PlanRole{Name: r.Role, Type: r.Type, Model: r.Model, Prompt: r.Prompt}
}

// PlanRoles is each of roles as the plan package reads a role block (PlanRole.PlanRole), in
// roles' order, nil for none: the roles of a stored plan as a version of it holds them
// (plan.Plan.Roles).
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

// PlanAgent is the agent of the step (plan.AgentOf): the agent of its key, which every step of that
// key shares in any task, or for a step with no key the agent of that step alone.
func (s PlanStep) PlanAgent() plan.Agent {
	return plan.AgentOf(s.Task, s.Position, plan.Step{Role: s.Role, Key: s.AgentKey})
}

// AgentName is the name of the step's agent, the last part of its claim token: every reader of the
// name reads Agent through it but the store's write of the step (PutPlan), which stores Agent as
// NameAgents gave it. A step of the key owner has none, since its agent is the owner of the issue's
// acceptance, the issue's own architect (OwnerClaim), whose token ends in the architect's role and
// no name of the plan.
func (s PlanStep) AgentName() claim.Agent {
	return plan.StoredAgentName(s.AgentKey, s.Agent)
}

// AssignedPlanSlots uses prospective rows because registration must refuse collisions before
// writing them. The runtime also materializes usable logical names when every step selects another
// claim. Ownership follows pods.AgentRoleSQL; PlaceAgents remains the start's selection rule.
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

// StoredPlan is the plan of an issue at one generation: the version in force, every task ordered by
// its id, the steps of each task by its id, ordered by place, and the roles the plan defines,
// ordered by name. Steps and Roles are never nil.
// RetroBesideMerge is the line the generation's run walks, as its row of run_retros records it
// (RunRetro.RetroBesideMerge), and false for a run with no such row: such a run, and one whose row
// holds false, as migration 20261201090000 wrote on every row it found, walks Line.
type StoredPlan struct {
	Version          PlanVersion
	Tasks            []PlanTask
	Steps            map[string][]PlanStep
	Roles            []PlanRole
	RetroBesideMerge bool
	// TaskAttestations selects the run's completion rules, never a plan version's.
	TaskAttestations bool
}

func (p *StoredPlan) Explicit() bool { return p != nil && p.Version.Source == PlanSourceOwner }

// TaskOf is the task of p whose id is id, and whether p holds one: a nil plan, of a generation with
// no plan rows, holds none.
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

// Sinks is each task of p that no task of p needs (plan.Sinks), in id order: none where p is nil
// or holds no task. Each of them that has work merges by itself (TaskMerges), beside each task that
// says it merges.
func (p *StoredPlan) Sinks() []string {
	if p == nil {
		return nil
	}
	return sinksOf(p.Tasks)
}

func sinksOf(tasks []PlanTask) []string {
	shape := make([]plan.Task, len(tasks))
	for i, row := range tasks {
		shape[i] = plan.Task{ID: row.Task, Needs: row.Needs}
	}
	return plan.Sinks(shape)
}

// VerifyingTask is the task of p the issue's verifying stands over, as the workflow core's loader
// reads it while the issue's close waits (corerun/workflowcore's line.verifiesOver): the done task
// the record names so (PlanTask.VerifyingOver, which every entry into verifying writes), else the
// done task at its merge place, where the merge's move into verifying leaves its task, else, only on
// rows that name no task (a release before the name, or an older daemon after its migration, each
// of which merged one task alone), the plan's one task no task needs where it is done. It answers
// none (false) where no task fits, as where such a daemon's version moved the sink off the done
// tasks, which the loader reads as no task verifying. It is the one rule by which a reader names the
// task a held task waits for: the state's waitsFor of a task that waits for the verifying
// (projection) and the completion refusal of such a task (api's attestationWaitingMessage), never
// the plan's sink, which a version that adds a task needing the task the verifying stands over
// moves. The loader's one other reading, a task whose own pull request merged as the issue's work,
// is of pull request rows that p does not hold.
func (p *StoredPlan) VerifyingTask() (string, bool) {
	named := slices.ContainsFunc(p.Tasks, func(task PlanTask) bool { return task.VerifyingOver })
	sinks := p.Sinks()
	for _, over := range []func(PlanTask) bool{
		func(task PlanTask) bool { return task.VerifyingOver },
		func(task PlanTask) bool { return task.Place.Kind == PlaceMerge },
		func(task PlanTask) bool { return !named && len(sinks) == 1 && task.Task == sinks[0] },
	} {
		if at := slices.IndexFunc(p.Tasks, func(task PlanTask) bool { return task.State == TaskDone && over(task) }); at >= 0 {
			return p.Tasks[at].Task, true
		}
	}
	return "", false
}

// BaseOf returns the base of a task's pull request: the default branch for a task whose join merges
// no need (JoinOf), a task that merges by itself (TaskMerges) and a task with no step of the type
// implementation, the need's branch for a task whose join is made on its own branch at that need's
// head, and the task's join branch (JoinBranchOf) for any other. A task the plan does not hold, or
// a need of the task it does not hold, is an error naming it.
func (p StoredPlan) BaseOf(issue Issue, id string) (string, error) {
	task, ok := p.TaskOf(id)
	if !ok {
		return "", fmt.Errorf("the base of task %s of %s: its plan holds no such task", id, issue.Key)
	}
	join, err := p.JoinOf(issue, task)
	if err != nil {
		return "", err
	}
	switch {
	case len(join.Needs) == 0 || p.TaskMerges(task) || !p.Implements(id):
		return issue.DefaultBranch, nil
	case !join.OnJoinBranch:
		return join.Needs[0].BranchOf(issue.Key), nil
	default:
		return task.JoinBranchOf(issue.Key), nil
	}
}

// Join is how the join of a task's needs is made, the work its first step starts on: Needs, each
// need whose branch it merges, in the order of the task's needs; Merged, each need that merged by
// itself (MergedByItself), whose work the default branch holds; FromDefault, whether it starts at
// the issue's default branch, as it does where it merges no need or a need merged by itself, so the
// task starts from current main, which holds that merge; and OnJoinBranch, whether it is made on
// the task's join branch (JoinBranchOf) rather than its own branch, as it is wherever it merges a
// need into a start that is not that need's head.
type Join struct {
	Needs        []PlanTask
	Merged       []PlanTask
	FromDefault  bool
	OnJoinBranch bool
}

// JoinOf is the join of task, a task of p, as the daemon's task_branch row makes it, its pull
// request's base reads it (BaseOf) and its first step is told it (workflow's startsFrom). A need
// carried from an ended change whose work did not merge (CarriedUnmerged) is no part of it, and a
// need that merged by itself is read on the default branch, never on its own branch, which GitHub
// may have deleted with the merge. A need the plan does not hold is an error naming it.
func (p StoredPlan) JoinOf(issue Issue, task PlanTask) (Join, error) {
	var join Join
	for _, name := range task.Needs {
		need, ok := p.TaskOf(name)
		if !ok {
			return Join{}, fmt.Errorf("the join of task %s of %s: it needs %s, which its plan holds no task of", task.Task, issue.Key, name)
		}
		switch {
		case need.CarriedUnmerged():
		case p.MergedByItself(need):
			join.Merged = append(join.Merged, need)
		default:
			join.Needs = append(join.Needs, need)
		}
	}
	join.FromDefault = len(join.Needs) == 0 || len(join.Merged) > 0
	join.OnJoinBranch = len(join.Needs) > 1 || len(join.Needs) == 1 && join.FromDefault
	return join, nil
}

// MergedByItself says whether need's own work is on its issue's default branch by its own merge in
// the running change: it merges by itself (TaskMerges), and the take of that merge left it done
// (the workflow core's takeMerge). A task carried from an ended change whose work did not merge
// (EndedUnmerged) did not.
func (p StoredPlan) MergedByItself(need PlanTask) bool {
	return !need.EndedUnmerged && need.State == TaskDone && p.TaskMerges(need)
}

// Implements reports whether the task has a step of type implementation: the step that opens the
// task's pull request. A task with no such step gets its pull request from Legion (the daemon's
// openTaskPullRequest), and its owner does its retro (OwnersRetro).
func (p StoredPlan) Implements(id string) bool {
	return implements(p.Steps[id])
}

// implements is whether steps, one task's, hold a step of the type implementation.
func implements(steps []PlanStep) bool {
	return slices.ContainsFunc(steps, func(step PlanStep) bool { return step.Type == plan.TypeImplementation })
}

// OwnersRetro says whether the task's owner does its retro because no step implements its work.
// Otherwise the last implementation step's agent does the retro.
func OwnersRetro(steps []PlanStep) bool {
	return len(steps) > 0 && !implements(steps)
}

type taskBranchNames struct {
	issue, bare                string
	assigned, legacy, reserved string
	readmitted                 map[string]string
	ambiguous                  bool
}

func (p StoredPlan) taskBranchNames(issue string, readmitted map[string]string) taskBranchNames {
	names := taskBranchNames{issue: issue, bare: claim.IssueBranch(issue), readmitted: readmitted}
	for i := range p.Tasks {
		task := &p.Tasks[i]
		names.observe(task.Task, task.Branch, !task.unstarted())
	}
	return names
}

func (n *taskBranchNames) observe(task, branch string, started bool) {
	if branch != "" {
		if branch == n.bare && n.assigned == "" {
			n.assigned = task
		}
		return
	}
	if started {
		n.ambiguous = n.legacy != ""
		n.legacy = task
	}
	if n.readmitted[task] == n.bare {
		n.reserved = task
	}
}

func (n taskBranchNames) choose(task, assigned string) TaskBranchChoice {
	switch {
	case assigned != "":
		return TaskBranchChoice{Ref: assigned, Kept: true}
	case n.assigned == "" && !n.ambiguous && n.legacy == task:
		return TaskBranchChoice{Ref: n.bare, Kept: true}
	}
	holder := n.assigned
	if holder == "" {
		holder = n.legacy
	}
	if holder == "" {
		holder = n.reserved
	}
	bareTaken := n.ambiguous || holder != "" && holder != task
	if branch := n.readmitted[task]; branch != "" && (branch != n.bare || !bareTaken) {
		return TaskBranchChoice{Ref: branch, Kept: true}
	}
	return TaskBranchChoice{Ref: plan.TaskBranchInPlan(n.issue, task, bareTaken)}
}

// A kept branch belongs to the task before this choice; it wins over a predicted name.
type TaskBranchChoice struct {
	Ref  string
	Kept bool
}

// ProposedTaskBranches predicts branches in the incoming plan, excluding tasks it removes.
func ProposedTaskBranches(ctx context.Context, tx pgx.Tx, issue string, generation uint64, stored *StoredPlan, ids []string) (map[string]TaskBranchChoice, error) {
	readmitted, err := ReadmittedTaskBranches(ctx, tx, issue, generation)
	if err != nil {
		return nil, err
	}
	names := taskBranchNames{issue: issue, bare: claim.IssueBranch(issue), readmitted: readmitted}
	branches := make(map[string]TaskBranchChoice, len(ids))
	for _, id := range ids {
		task, ok := stored.TaskOf(id)
		names.observe(id, task.Branch, ok && !task.unstarted())
		branches[id] = TaskBranchChoice{Ref: task.Branch}
	}
	for id, branch := range branches {
		branches[id] = names.choose(id, branch.Ref)
	}
	return branches, nil
}

// PredictedTaskBranch supplies a name to check; it does not establish ownership of the ref.
func (p StoredPlan) PredictedTaskBranch(issue string, task PlanTask, readmitted map[string]string) string {
	return p.taskBranchNames(issue, readmitted).choose(task.Task, task.Branch).Ref
}

// PullRequestTask resolves only an assigned branch in the issue's repository.
func (p StoredPlan) PullRequestTask(issue Issue, repo, branch string) (string, bool) {
	if !inIssueRepository(issue, repo) {
		return "", false
	}
	return p.AssignedTaskOfBranch(issue.Key, branch)
}

// AssignedTaskOfBranch resolves a written branch or the sole started legacy task on the issue's branch.
func (p StoredPlan) AssignedTaskOfBranch(issue, branch string) (string, bool) {
	if branch == "" {
		return "", false
	}
	for _, task := range p.Tasks {
		if task.Branch == branch {
			return task.Task, true
		}
	}
	var matched string
	if branch == claim.IssueBranch(issue) {
		for _, task := range p.Tasks {
			if task.Branch == "" && !task.unstarted() {
				if matched != "" {
					return "", false
				}
				matched = task.Task
			}
		}
	}
	return matched, matched != ""
}

// HoldsBranch says whether a pull request of repo on branch is one of issue, whose plan at its
// generation p is (nil for an issue with no plan rows there): a task of the plan holds branch in
// repo (PullRequestTask), or, where there is no plan, branch is the issue's own branch in the issue's
// repository. A pull request of another repository than the issue's (inIssueRepository, compared
// without case) is none of the issue's by its branch, whatever the branch's name.
func (p *StoredPlan) HoldsBranch(issue Issue, repo, branch string) bool {
	if p == nil {
		return branch == claim.IssueBranch(issue.Key) && inIssueRepository(issue, repo)
	}
	_, ok := p.PullRequestTask(issue, repo, branch)
	return ok
}

// inIssueRepository says whether a pull request of repo is in the repository of issue, whose
// branches its tasks hold: GitHub's spelling of it (Issue.GitHubRepo), and the record's own
// (Issue.Repo) for a record written before it carried GitHub's spelling, which names the same
// repository, compared without case as every read of a repository name in the record compares it.
// An issue whose record carries neither, one written before it carried its repository at all,
// holds a branch in every repository: nothing yet says otherwise.
func inIssueRepository(issue Issue, repo string) bool {
	of := issue.GitHubRepo
	if of == "" {
		of = issue.Repo
	}
	return of == "" || strings.EqualFold(repo, of)
}

// unstarted says whether t has not started its work: it waits, or a stop took it before its first
// step, at no act (TaskPlace.Started).
func (t PlanTask) unstarted() bool {
	return t.State == TaskWaiting || t.State == TaskStopped && !t.Place.Started()
}

// BuiltinDeployment is the deployment of Legion's own roles of a step alone (plan.BuiltinRoles),
// read once, for a reader that judges or types steps with no deployment of its own to read.
var BuiltinDeployment = plan.Deployment{Roles: plan.BuiltinRoles()}

// NamedSteps is steps as a plan names them (plan.Step), each its role, the key of the agent it
// names and whether it runs together with the step before it: what a task's line is read from
// (Line), what a run's plan node and a started worker's task write (plan.Words, one word for each
// step) and what a later version is compared with (the workflow's heldPlan), so a version that
// gives a join again compares as the version that gave it, and plan.Written prints it so.
func NamedSteps(steps []PlanStep) []plan.Step {
	named := make([]plan.Step, len(steps))
	for i, step := range steps {
		named[i] = plan.Step{Role: step.Role, Key: step.AgentKey, Together: step.Together}
	}
	return named
}

// Block returns what this row stores of the task's block: its id, needs, attests, merges and text. The
// steps are rows of their own (NamedSteps), and the block's part, `parent` and owner are the plan
// document's alone, which no row stores.
func (t *PlanTask) Block() plan.Task {
	return plan.Task{
		ID:      t.Task,
		Needs:   t.Needs,
		Attests: t.Attests,
		Merges:  t.Merges,
		Text:    t.BlockText,
	}
}

// Line is the line of phases a task on steps walks (plan.Line): the phase each step's role runs
// as (plan.RunsAs) in the steps' order, step for a role the issue's plan defines, then the retro and
// the merge where the task merges (merges: it merges by itself, StoredPlan.MergesTask). A run
// whose row of run_retros holds retro_beside_merge false, or that has no such row, walks it to its
// end. The line of the retro beside the merge, the steps then the merge alone, is the workflow's
// (Walk.walkLine), its one reader: no reader here reads it otherwise, since PlaceOn answers the
// retro and the merge before it reads the line, and PhaseAt reads only LineSteps, which answers the
// same steps on every line of one task's steps.
func Line(steps []PlanStep, merges bool) []phase.Phase {
	return plan.Line(NamedSteps(steps), merges)
}

// LineSteps is the part of line (Line) each step runs: all of it but the merge that ends the line
// of a task that merges, and the retro just before it where the line holds one; and all of it for
// the line of a task that does not merge, which ends at its last step. So every line of one task's
// steps answers the same steps. It is the one reading of that shape, for PhaseAt and the
// workflow's walk (Walk.steps).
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

// PhaseAt is the one mapping of where a task stands to a phase: the phase an issue whose one task
// stands at place in state, on line (Line), stands in. It is done for a task that is done or left
// the workflow before it was done (TaskLeft), whatever its place, which is the phase of an issue
// out of the workflow; the phase of the step at place, retro or merging at the task's retro or
// merge; and admitted for a task at no act, which has not started. A task stopped or held keeps
// its place, and the hold overlays this phase (Hold.From). A step place the line does not hold
// derives no phase. StandingOfTask and the workflow's moveTask and putScope derive a task's
// standing from it; the workflow's one writer copies that standing to the issue.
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

// PlaceOn is where a task on line (Line) stands while its issue stands in p, PhaseAt read the
// other way round: the step of the line that runs as p, at its place from 1, or the retro or the
// merge at place 0. A phase the line does not hold has no place.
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

// StepAt is the row of steps, a task's steps by place from 1, at place, and whether place is a
// step steps hold: the retro, the merge and no act, which no plan names, hold none, and nor does a
// step place past the task's steps. StepRoleAt reads the role the plan names there from it, and
// the workflow's stepOfWalk the role and the type a step record names.
func StepAt(steps []PlanStep, place TaskPlace) (PlanStep, bool) {
	if place.Kind != PlaceStep || place.Position < 1 || place.Position > len(steps) {
		return PlanStep{}, false
	}
	return steps[place.Position-1], true
}

// StepOfPlace is the plan step whose agent works place of a task whose steps by place from 1 are
// steps, and whether steps hold one: the step at the place of a step (StepAt), and for the retro the
// task's last step of the type implementation, which runs it. The merge and no act hold none, and
// nor does the retro of a task with no step of the type implementation, which its owner does
// (OwnersRetro). It is the rule the read of an issue's running steps states in SQL
// (pods.RunningColumn), so a change of the rule changes both.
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

// StepRoleAt is the role the plan names for the step at place (StepAt), and none where steps hold
// no step there.
func StepRoleAt(steps []PlanStep, place TaskPlace) claim.Role {
	if step, ok := StepAt(steps, place); ok {
		return claim.Role(step.Role)
	}
	return ""
}

// PlaceRoleAt is the role that works place on steps, including the retro, merge and key owner's
// acceptance (PlaceRole). A place with no role returns "".
func PlaceRoleAt(steps []PlanStep, place TaskPlace) claim.Role {
	step, _ := StepOfPlace(steps, place)
	return PlaceRole(place.Kind, step)
}

// Running is each running task of p (TaskRunning), each held task among them (TaskHeld), and where
// it stands, in the order of p's tasks, which is the order of their ids; nil where no task runs. A
// held task is read as a running one (TaskState.RunningOrHeld). Each RunningStep holds the task,
// its place and the role that works its act, by the rule an issue's own read of its running steps
// reads (PlaceRole, as stepOfRow reads it for RunningOf), over the plan step at the task's place
// (StepAt). register_plan's answer names those three, the agent an owner tells of a decision for
// the act that runs now, since the task's text carries the decision to every later start of the
// task, and the agent already at work reads no new start. A running task at no act, or at a step
// its steps do not hold, is an error: no plan this release takes writes one, and no answer names a
// running task with no role.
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

// PutPlan stores version v of the plan of v.Issue at v.Generation, with the tasks it gives and the
// steps of those tasks, and records which tasks v added. Invalid identities, a step of role
// architect and duplicate versions are refused before writing. Existing tasks keep their runtime
// state, including unknown-origin holds. Each step stores the name NameAgents assigned, and
// KeyNames retains its key's identity.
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
		// plan.Validate refuses this role before any caller gets here. The check is kept at the
		// writer because stepRolePhasesSQL reads architect, the role of the owner's acceptance
		// run, as accepting where plan.RunsAs reads it as step, and plan_steps_role_check holds a
		// role only to its grammar.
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
		if _, err := tx.Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, attests, merges,
			steps_by_default, state, stopped_reason, running_kind, position, pass, backward_moves)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
			on conflict (issue, generation, task) do update set plan_version = excluded.plan_version, block_text = excluded.block_text,
			needs = excluded.needs, attests = excluded.attests, merges = excluded.merges, steps_by_default = excluded.steps_by_default`,
			v.Issue, int64(v.Generation), task.Task, task.PlanVersion, task.BlockText, needs, task.Attests, task.Merges,
			task.StepsByDefault, task.State, task.StoppedReason, task.Place.Kind, task.Place.Position,
			task.Counts.Pass, moves); err != nil {
			return fmt.Errorf("%s: task %s: %w", describe, task.Task, err)
		}
	}
	if _, err := tx.Exec(ctx, `delete from plan_steps where issue = $1 and generation = $2 and task = any($3)`,
		v.Issue, int64(v.Generation), given); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	for _, step := range steps {
		if _, err := tx.Exec(ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent, together)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			v.Issue, int64(v.Generation), step.Task, step.Position, step.Role, step.Type, step.AgentKey, string(step.Agent), step.Together); err != nil {
			return fmt.Errorf("%s: step %d of task %s: %w", describe, step.Position, step.Task, err)
		}
		// The name a key's agent holds is kept in the lasting record too (KeyNames), with the
		// latest generation that gave it: this write deletes the task's earlier rows, and the first
		// step of a run deletes an earlier owner's plan, but the name stays that key's.
		if name := step.AgentName(); step.AgentKey != "" && name != "" {
			if _, err := tx.Exec(ctx, `insert into plan_key_names (issue, name, agent_key, generation) values ($1, $2, $3, $4)
				on conflict (issue, name) do update set agent_key = excluded.agent_key,
				generation = greatest(plan_key_names.generation, excluded.generation)`, v.Issue, string(name), step.AgentKey, int64(v.Generation)); err != nil {
				return fmt.Errorf("%s: the name %s of key %s: %w", describe, name, step.AgentKey, err)
			}
		}
	}
	noteRecordWrite(ctx)
	return nil
}

// PutPlanRoles writes roles, the roles version of the plan of issue at generation defines, over
// every role that generation holds, so a role an earlier version defined and this one does not is
// gone, and nil leaves the generation with none. A role of another issue, generation or version is
// refused before anything is written, so the transaction stays usable. For a nonempty list, a
// version the issue's plans do not hold is refused by the foreign key on issue_plans.
// An empty list only deletes the generation's roles and needs no version row.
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

// planRoleColumns are the columns of a plan_roles row, named by their table so a read joined to
// another table names no column twice, in the order scanPlanRole reads them.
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

// PlanRoleOf is the role named role that the plan of issue defines at the issue's current
// generation, and false, with no error, where that plan defines none of that name or the daemon
// records no issue of that key: what a launch of a role of a plan reads.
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

// PlanRoleDefinitions reads the plan's role names, types and models without loading its tasks,
// steps or prompts.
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

const planVersionColumns = `issue, generation, version, source, artifact_id, given_by, given_at, earlier_givers, needs_unrecorded`

// planRetroBesideMerge is the run's line, which Plan and PlansOf both read, so they cannot drift.
const planRetroBesideMerge = `coalesce((select run_retros.retro_beside_merge from run_retros
	where run_retros.issue = issue_plans.issue and run_retros.generation = issue_plans.generation), false)`

// planTaskAttestations is the run's completion rules, which Plan and PlansOf both read: its row's,
// else, for a run with no row yet, the rules a next change carried onto its plan from the run before
// (CarryRunRules, issue_plans.carried_task_attestations), else none.
const planTaskAttestations = `coalesce((select run_retros.task_attestations from run_retros
	where run_retros.issue = issue_plans.issue and run_retros.generation = issue_plans.generation),
	(select bool_or(carried.carried_task_attestations) from issue_plans carried
		where carried.issue = issue_plans.issue and carried.generation = issue_plans.generation), false)`

// AddPlanGiver adds giver to the givers of version of the plan of issue at generation
// (PlanVersion.EarlierGivers): the giver it named moves to the end of the earlier givers, and
// giver, at at, becomes GivenBy, which a release before this column reads as the one giver. It
// answers whether it changed the row: a giver the version names already, as GivenBy or among the
// earlier givers, changes nothing, so an earlier giver never becomes GivenBy again; and so does a
// version the store does not hold. A change keeps the mark of a write to a plan's rows
// (noteRowsWritten), which admission reads (RecordsWritten).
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

// PlanAdded is the tasks version of the document artifactID of the plan of issue at generation
// recorded it added (PlanVersion.Added), in the plan's order: what register_plan answered when the
// workflow took that version, read back after any give of it, the version in force given again
// among them. It is [] where the version added none, where it was taken before its write recorded
// what it added (store migration 20261204223521_plan_added), and where the store holds no such
// version: for example, a version the first step passed over.
func (s *Postgres) PlanAdded(ctx context.Context, tx pgx.Tx, issue string, generation uint64, artifactID string, version int) ([]string, error) {
	added := []string{}
	err := tx.QueryRow(ctx, `select added from issue_plans where issue = $1 and generation = $2 and version = $3 and artifact_id = $4`,
		issue, int64(generation), version, artifactID).Scan(&added)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("read the tasks version %d of the plan of %s at generation %d added: %w", version, issue, generation, err)
	}
	return added, nil
}

// TasksAdded is, for each task id a version of the plan of issue at generation added
// (PlanVersion.Added), the highest such version: an id a version removed and a later version gave
// again names a new task, whose rows and runs start at that later version. An id no recorded
// version added, every id of a version taken before its write recorded what it added (store
// migration 20261204223521_plan_added), is not in it.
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

// EarlierPlanTasks reads branch ownership before generation, newest plan first. As in branch
// assignment, work from before the newest next change belongs to a merge, not to this run.
func (s *Postgres) EarlierPlanTasks(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]PlanTask, error) {
	rows, err := tx.Query(ctx, `select generation, task, branch, needs, state, running_kind, position
		from plan_tasks where issue = $1 and generation > 0 and generation < $2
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

// Plan reads the highest version, its tasks, steps and roles at generation, or nil with no rows.
// The version statement also reads the run's line, attestation rules and ordered role arrays.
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
	if plan.Tasks, err = s.PlanTasksAt(ctx, tx, issue, generation); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	// role_steps reads the generation's steps from plan_steps once, materialized for agent_roles
	// and the aggregation by task both. The parenthesized groups keep the text within the claims
	// walk's depth (internal/textcheck/claimwalk's maxDepth, 64).
	steps, err := tx.Query(ctx, (`with role_steps as materialized (
		select s.* from plan_steps s where s.issue = $1 and s.generation = $2), `+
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

// PlanTasksAt reads task rows without loading the plan's steps or role prompts.
func (s *Postgres) PlanTasksAt(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]PlanTask, error) {
	rows, err := tx.Query(ctx, `select `+planTaskColumns+` from plan_tasks
		where plan_tasks.issue = $1 and plan_tasks.generation = $2 order by plan_tasks.task`, issue, int64(generation))
	if err != nil {
		return nil, err
	}
	return scanPlanTasks(rows)
}

// PlansOf is the plan of each of issues at the issue's own generation (the issues row's), by issue,
// as Plan answers it — its highest version, every task and every step, no task for a version whose
// plan holds none, and the line the run walks (StoredPlan.RetroBesideMerge), read from the run's
// row of run_retros as Plan reads it — in one statement whatever the number of issues, for a caller
// that must read the plans of many issues and may make no read for each (admit's phaseWorkers and
// readSlotHolders). An issue with no plan rows at its generation has no entry. No issues reads
// nothing: the query is not made. An error names how many issues the read was of and the first of
// them.
func (s *Postgres) PlansOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string]*StoredPlan, error) {
	plans := make(map[string]*StoredPlan, len(issues))
	if len(issues) == 0 {
		return plans, nil
	}
	describe := "read the plan of " + issues[0]
	if len(issues) > 1 {
		describe = fmt.Sprintf("read the plans of %d issues from %s", len(issues), issues[0])
	}
	// Each issue's first row carries its roles once, even when the version has no task.
	// Later task rows carry empty role arrays, so no prompt is sent repeatedly.
	// The materialized steps share each agent-role lookup between tasks.
	rows, err := tx.Query(ctx, (`with v as materialized (select distinct on (issue) `+
		planVersionColumns+", "+planRetroBesideMerge+` as retro_beside_merge, `+planTaskAttestations+` as task_attestations
			from issue_plans
			where issue = any($1) and (issue, generation) in (select key, generation from issues where key = any($1))
			order by issue, version desc),
		role_steps as materialized (select s.* from plan_steps s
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
	// no_task is found by its name, on the first row, so a column added or moved before it moves
	// nothing it is read from. Each row's marker is read first, alone: the row of a version that
	// holds no task has every task column null, so it is read for its version and its marker alone
	// (pgx skips a column scanned into nil).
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
		// The marker, read above, is scanned into nothing here.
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

// PlanStepsOf is every plan_steps row of issue, of every generation, each with the name of its agent,
// ordered by generation, task and place: what NameAgents reads as earlier before a version's steps
// are written (PutPlan deletes the steps of each task it gives), so a step keeps the name an earlier
// version or generation gave it.
func (s *Postgres) PlanStepsOf(ctx context.Context, tx pgx.Tx, issue string) ([]PlanStep, error) {
	describe := fmt.Sprintf("read every step of the plans of %s", issue)
	rows, err := tx.Query(ctx, `select generation, task, position, role, type, agent_key, agent, together
		from plan_steps where issue = $1 order by generation, task, position`, issue)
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

// KeyNames is every name a key's agent held on issue, by name (plan_key_names): the lasting record
// PutPlan writes for each step of a key, which no deletion of a plan removes. No code removes a
// row: the table names no issues row (a plan can be given before its issue is recorded), and a
// name a key held stays that key's for as long as the issue does, since the name's claim would
// record that key's session across the issue's generations. NameAgents reserves each name it
// answers for its key, beside the names the issue's plan_steps rows hold.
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

// PlanTasksOf is every task of the plan of each issue of the Dispatch project at the issue's
// current generation, ordered by issue and then task, in one read: the tasks a generation holds
// are the tasks of its plan in force (PutPlan, DeleteTasks). An issue with no plan rows at its
// generation has none, whether it ran before plans or its rows are of an earlier generation, a run
// that is over. As Assignments does, the read is joined to the issue records of project, since the
// database is shared by every project's daemon. The state's projection reads it once for every
// issue it serves.
func (s *Postgres) PlanTasksOf(ctx context.Context, tx pgx.Tx, project string) ([]PlanTask, error) {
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

// planTaskColumns is the columns of a plan_tasks row, named by their table so a read joined to
// another table names no column twice, in the order scanPlanTasks reads them.
const planTaskColumns = `plan_tasks.issue, plan_tasks.generation, plan_tasks.task, plan_tasks.plan_version,
	plan_tasks.block_text, plan_tasks.needs, plan_tasks.attests, plan_tasks.merges,
	plan_tasks.steps_by_default, plan_tasks.state, plan_tasks.stopped_reason, plan_tasks.running_kind, plan_tasks.position,
	plan_tasks.pass, plan_tasks.backward_moves,
	plan_tasks.branch, plan_tasks.branch_allocation, plan_tasks.join_conflicts, plan_tasks.hold_reason, plan_tasks.hold_origin_unknown,
	plan_tasks.step_wait, plan_tasks.step_wait_since, plan_tasks.start_reason,
	plan_tasks.step_wait_from, plan_tasks.start_report, plan_tasks.start_task, plan_tasks.start_moved_back, plan_tasks.start_readmission,
	plan_tasks.start_pull_known, plan_tasks.start_pull_repo, plan_tasks.start_pull_number, plan_tasks.start_first,
	plan_tasks.join_unmerged, plan_tasks.join_attempt, plan_tasks.passed_head, plan_tasks.joined_head, plan_tasks.joined_inputs,
	plan_tasks.join_reported, plan_tasks.join_return_to, plan_tasks.agent_wait_effect, plan_tasks.start_fresh,
	plan_tasks.ended_unmerged, plan_tasks.verifying_over, plan_tasks.merger_owed_entry, plan_tasks.start_after_sign_off,
	plan_tasks.started_base`

// scanPlanTasks reads every row of a query of planTaskColumns and closes rows.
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

// planTaskScan reads planTaskColumns and supplies the stored task identity.
type planTaskScan struct {
	read             PlanTask
	generation       int64
	moves            []byte
	startReadmission []byte
	inputs           []byte
}

func (s *planTaskScan) targets() []any {
	task := &s.read
	return []any{&task.Issue, &s.generation, &task.Task, &task.PlanVersion, &task.BlockText, &task.Needs, &task.Attests,
		&task.Merges, &task.StepsByDefault, &task.State, &task.StoppedReason, &task.Place.Kind, &task.Place.Position,
		&task.Counts.Pass, &s.moves,
		&task.Branch, &task.BranchAllocation, &task.JoinConflicts, &task.HoldReason, &task.HoldOriginUnknown,
		&task.StepWait, &task.StepWaitSince, &task.StartReason,
		&task.StepWaitFrom, &task.StartReport, &task.StartTask, &task.StartMovedBack, &s.startReadmission,
		&task.StartPull.Known, &task.StartPull.Repo, &task.StartPull.Number, &task.StartFirst,
		&task.JoinUnmerged, &task.JoinAttempt, &task.PassedHead, &task.JoinedHead, &s.inputs,
		&task.JoinReported, &task.JoinReturnTo, &task.AgentWaitEffect, &task.StartFresh, &task.EndedUnmerged, &task.VerifyingOver,
		&task.MergerOwedEntry, &task.AfterSignOff, &task.StartedBase}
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

// planAgentRoles declares agent_roles over role_steps (pods.AgentRolesCTE): the own role of each
// distinct named agent of the statement's steps, resolved once before any task's aggregation.
var planAgentRoles = builtSQL(pods.AgentRolesCTE("role_steps"))

// planStepRoleJoin joins each step s of role_steps to its agent's one row of agent_roles
// (pods.AgentRoleJoinSQL), whose role planStepArrays compares the step's role with.
var planStepRoleJoin = builtSQL(pods.AgentRoleJoinSQL("s"))

// planStepArrays supplies the columns planStepsScan reads, ordered by step position: each step's
// own columns, whether it is of another role than its agent's own (pods.OfAnotherRoleSQL), over
// the role planStepRoleJoin joins, and whether it runs together with the step before it
// (plan_steps.together).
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

// addTo adds to steps, under task, the steps the row read of task of issue at generation, in place
// order. A task of no step adds nothing, so it gets no entry.
func (s *planStepsScan) addTo(steps map[string][]PlanStep, issue string, generation uint64, task string) {
	if len(s.positions) != 0 {
		steps[task] = s.steps(issue, generation, task)
	}
}

// inForce selects each owner's version that is the plan in force of its generation: the highest
// version there. Its reader names the issues.
const inForce = `source = 'owner'
	and version = (select max(version) from issue_plans newest where newest.issue = issue_plans.issue and newest.generation = issue_plans.generation)`

// PlansInForce is each owner's version of the plan of issue that is the plan in force of its
// generation, generation 0 among them, which holds a plan given before the daemon recorded the
// issue, and each copy a carry wrote to a later generation (CarryPlan) among them, in the order
// they were given (PlanVersion.GivenAt, the first give of the giver the store added last), and of
// two given at one moment the earlier generation's first. A default plan is nobody's, so none is
// among them. It judges no giver: FirstStepPlansOf and OwnersNewestPlan judge
// each version through the store their caller hands (GivenByOwner).
func (s *Postgres) PlansInForce(ctx context.Context, tx pgx.Tx, issue string) ([]PlanVersion, error) {
	rows, err := tx.Query(ctx, "select "+planVersionColumns+` from issue_plans where issue = $1 and `+inForce+`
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

// PlansInForceOf is PlansInForce for each of issues, by issue key, in one statement whatever the
// number of issues. An issue with no owner's plan in force has no entry, and no issues reads
// nothing.
func (s *Postgres) PlansInForceOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]PlanVersion, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, "select "+planVersionColumns+` from issue_plans where issue = any($1) and `+inForce+`
		order by issue, given_at, generation`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the plans in force of %d issues: %w", len(issues), err)
	}
	given, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PlanVersion, error) { return scanPlanVersion(row) })
	if err != nil {
		return nil, fmt.Errorf("read the plans in force of %d issues: %w", len(issues), err)
	}
	byIssue := make(map[string][]PlanVersion)
	for _, version := range given {
		byIssue[version.Issue] = append(byIssue[version.Issue], version)
	}
	return byIssue, nil
}

// OwnersNewestPlan is the newest plan in force that an owner of issue gave, of any generation
// (Store.PlansInForce), generation 0 among them, which holds a plan given before the daemon
// recorded the issue: the latest given of which a giver is an architect of the issue's tree now,
// as store reads the tree (GivenByOwner), and of two given at one moment the later generation's.
// nil where no owner gave a plan that is in force. The versions are read, and their rows closed,
// before each giver is judged, since a transaction runs one statement at a time.
func OwnersNewestPlan(ctx context.Context, store Store, tx pgx.Tx, issue Issue) (*StoredPlan, error) {
	given, err := store.PlansInForce(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	version, err := newestOwnerPlanVersion(given, func(version PlanVersion) (bool, error) {
		return GivenByOwner(ctx, store, tx, version, issue)
	})
	if err != nil {
		return nil, fmt.Errorf("read the newest plan an owner gave for %s: %w", issue.Key, err)
	}
	if version.Source == "" {
		return nil, nil
	}
	return store.Plan(ctx, tx, issue.Key, version.Generation)
}

func newestOwnerPlanVersion(inForce []PlanVersion, ownersGave func(PlanVersion) (bool, error)) (PlanVersion, error) {
	for _, version := range slices.Backward(inForce) {
		owner, err := ownersGave(version)
		if err != nil {
			return PlanVersion{}, err
		}
		if owner {
			return version, nil
		}
	}
	return PlanVersion{}, nil
}

// FirstPlanVersion selects a stored version for the first step from the current
// generation's newest version and the plans in force in giving order. A zero
// result means the step must write the project's default plan.
// The workflow's planFirstStep and the admission pass's children-first read (readChildWaits) both
// ask it, so the plan admission judges a first start by is the plan that start takes.
func FirstPlanVersion(issue Issue, usesDefault bool, current PlanVersion, inForce []PlanVersion,
	ownersGave func(PlanVersion) (bool, error),
) (PlanVersion, error) {
	// A hand-over's carried default keeps its steps, even in a default group.
	if current.Source == PlanSourceDefault {
		return current, nil
	}
	if usesDefault {
		return PlanVersion{}, nil
	}
	if current.Source == PlanSourceOwner {
		owner, err := ownersGave(current)
		if err != nil {
			return PlanVersion{}, err
		}
		if owner {
			return current, nil
		}
	}
	if OnNextChange(issue) {
		// The earlier plan describes the work that already merged.
		return PlanVersion{}, nil
	}
	return newestOwnerPlanVersion(inForce, ownersGave)
}

// FirstPlanOf reads one issue's inputs to FirstPlanVersion. The version rows
// must be closed before GivenByOwner can read the tree on the same transaction.
func FirstPlanOf(ctx context.Context, store Store, tx pgx.Tx, issue Issue, usesDefault bool) (PlanVersion, error) {
	current, inForce, err := firstPlanInputs(ctx, store, tx, issue.Key)
	if err != nil {
		return PlanVersion{}, err
	}
	return FirstPlanVersion(issue, usesDefault, current, inForce, func(version PlanVersion) (bool, error) {
		return GivenByOwner(ctx, store, tx, version, issue)
	})
}

// FirstStepPlans holds the selected version and the two groups of plans the
// workflow may pass over, each in the order the plans were given.
type FirstStepPlans struct {
	Selected      PlanVersion
	Owners        []PlanVersion
	EarlierOwners []PlanVersion
}

// FirstStepPlansOf classifies each in-force version once so selection, deletion
// and notices use the same ownership facts.
func FirstStepPlansOf(ctx context.Context, store Store, tx pgx.Tx, issue Issue, usesDefault bool) (FirstStepPlans, error) {
	current, inForce, err := firstPlanInputs(ctx, store, tx, issue.Key)
	if err != nil {
		return FirstStepPlans{}, err
	}
	plans := FirstStepPlans{Owners: inForce[:0]}
	for _, version := range inForce {
		owner, err := GivenByOwner(ctx, store, tx, version, issue)
		if err != nil {
			return FirstStepPlans{}, fmt.Errorf("judge the giver of %s's plan at generation %d: %w", issue.Key, version.Generation, err)
		}
		if owner {
			plans.Owners = append(plans.Owners, version)
			continue
		}
		plans.EarlierOwners = append(plans.EarlierOwners, version)
		// The plan in force represents the entire generation the workflow deletes.
		if version.Generation == current.Generation {
			current = PlanVersion{}
		}
	}
	plans.Selected, err = FirstPlanVersion(issue, usesDefault, current, plans.Owners,
		func(PlanVersion) (bool, error) { return true, nil })
	return plans, err
}

func firstPlanInputs(ctx context.Context, store Store, tx pgx.Tx, issue string) (PlanVersion, []PlanVersion, error) {
	current, err := store.CurrentPlanVersions(ctx, tx, []string{issue})
	if err != nil {
		return PlanVersion{}, nil, err
	}
	inForce, err := store.PlansInForce(ctx, tx, issue)
	if err != nil {
		return PlanVersion{}, nil, err
	}
	return current[issue], inForce, nil
}

// PlansOfEarlierOwners is each plan in force of issue (Store.PlansInForce) that only earlier owners
// gave, as store reads the issue's tree (GivenByEarlierOwners), in the order they were given: the
// plans the issue's first step passes over. The architect of the tree's root and each
// sub-architect of the tree are owners, so no plan one of them gave is among them.
func PlansOfEarlierOwners(ctx context.Context, store Store, tx pgx.Tx, issue Issue) ([]PlanVersion, error) {
	return plansInForceWhere(ctx, store, tx, issue, fmt.Sprintf("read the plans of %s that earlier owners gave", issue.Key), GivenByEarlierOwners)
}

// PlansOfOwners is each plan in force of issue (Store.PlansInForce) of which a giver is an
// architect of the issue's tree now, as store reads the tree (GivenByOwner), in the order they
// were given: every plan an owner gave that a first step could take, generation 0 and each copy a
// carry wrote among them.
func PlansOfOwners(ctx context.Context, store Store, tx pgx.Tx, issue Issue) ([]PlanVersion, error) {
	return plansInForceWhere(ctx, store, tx, issue, fmt.Sprintf("read the plans of %s that its owners gave", issue.Key), GivenByOwner)
}

// plansInForceWhere is each plan in force of issue (Store.PlansInForce) that keep keeps, judged
// through store, in the order they were given; describe names the read in an error. The versions
// are read, and their rows closed, before keep judges any, since a transaction runs one statement
// at a time.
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

// CarryPlan copies the plan of issue at generation from to generation to: every version with its
// givers, added-task records, tasks, steps and defined roles. A carried run keeps its places,
// holds, counts, branches, joins, the base each task started on (PlanTask.StartedBase) and the start
// a step waiting for its join keeps; a step's wait for
// its agent is the workflow core's, of the generation that opened it, and is not carried, and
// neither is the task an earlier generation's verifying stood over (PlanTask.VerifyingOver): the new
// generation's own entry into verifying names its own. The issue retains its own wait for children.
// Without carried, tasks wait at no act with cleared runtime state.
// Runs retain their own start counts, and KeyNames remains the issue's across generations.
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
	tasks := `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, attests, merges, steps_by_default, state, readded_refs)
		select issue, $3, task, plan_version, block_text, needs, attests, merges, steps_by_default, 'waiting',
			case when $2 = 0 then readded_refs end
		from plan_tasks where issue = $1 and generation = $2`
	var names []string
	if carried {
		tasks = `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, attests, merges,
			steps_by_default, state, stopped_reason, hold_reason, hold_origin_unknown, running_kind, position, pass,
			backward_moves, branch, branch_allocation, join_conflicts,
			step_wait, step_wait_since, start_reason, step_wait_from, start_report, start_task, start_moved_back, start_fresh, start_readmission,
			start_pull_known, start_pull_repo, start_pull_number, start_first,
			join_unmerged, join_attempt, passed_head, joined_head, joined_inputs,
			join_reported, join_return_to, ended_unmerged, started_base, readded_refs)
			select issue, $3, task, plan_version, block_text, needs, attests, merges, steps_by_default,
			state, stopped_reason, hold_reason, hold_origin_unknown, running_kind, position, pass,
			backward_moves, branch, branch_allocation, join_conflicts,
			step_wait, step_wait_since, start_reason, step_wait_from, start_report, start_task, start_moved_back, start_fresh, start_readmission,
			start_pull_known, start_pull_repo, start_pull_number, start_first,
			join_unmerged, join_attempt, passed_head, joined_head, joined_inputs,
			join_reported, join_return_to, ended_unmerged, started_base, readded_refs
			from plan_tasks where issue = $1 and generation = $2`
		names = []string{`insert into plan_branches (issue, generation, branch)
			select issue, $3, branch from plan_branches where issue = $1 and generation = $2 on conflict do nothing`}
		names = append(names, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report)
			select issue, $3, task, attester, position, entry, attempt, source_head, read_head, verdict, report
			from task_attestations where issue = $1 and generation = $2`)
		// A wait for an agent is the workflow core's, and its start obligation is of the generation
		// that opened it: the carried row keeps no such wait, nor the start it kept, and the new
		// generation's start is handed to the core again. A join's wait is carried.
		names = append(names, `update plan_tasks set `+endsStepWait+`
			where issue = $1 and generation = $3 and generation <> $2 and step_wait = '`+string(StepWaitAgent)+`'`)
	}
	for _, statement := range append([]string{
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at, earlier_givers, added, needs_unrecorded)
			select issue, $3, version, source, artifact_id, given_by, given_at, earlier_givers, added, needs_unrecorded
			from issue_plans where issue = $1 and generation = $2`,
		tasks,
		`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent, together)
			select issue, $3, task, position, role, type, agent_key, agent, together
			from plan_steps where issue = $1 and generation = $2`,
		`insert into plan_roles (issue, generation, role, plan_version, type, model, prompt)
			select issue, $3, role, plan_version, type, model, prompt
			from plan_roles where issue = $1 and generation = $2`,
	}, names...) {
		if _, err := tx.Exec(ctx, statement, issue, int64(from), int64(to)); err != nil {
			return fmt.Errorf("%s: %w", describe, err)
		}
	}
	if carried {
		// Each carried attestation is a row of the new generation, which Dispatch keys by its
		// generation: its write is queued as each write of the row is (PutAttestation).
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

// MarkEndedUnmerged marks each of tasks of the plan of issue at generation as carried from an ended
// change whose work did not merge (PlanTask.EndedUnmerged). A task the plan does not hold is
// refused, naming it, and a list of none writes nothing.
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

// MarkVerifyingOver names task of the plan of issue at generation as the one task the issue's
// verifying stands over (PlanTask.VerifyingOver), and every other task of that generation as not.
// A task the plan does not hold is refused, naming it, and nothing is written.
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

// KeepStartedBase writes base as the base task's pull request started on (PlanTask.StartedBase)
// where the task keeps none yet, so the first base it started on stands through later versions; it
// writes nothing where it keeps one. A task the plan does not hold is refused, naming it.
func (s *Postgres) KeepStartedBase(ctx context.Context, tx pgx.Tx, task TaskID, base string) error {
	describe := fmt.Sprintf("keep %s as the base task %s of %s at generation %d started on", base, task.id, task.issue, task.generation)
	if task.zero() {
		return fmt.Errorf("%s: %w", describe, errNoTask)
	}
	var held bool
	if err := tx.QueryRow(ctx, `with kept as (update plan_tasks set started_base = $4
		where issue = $1 and generation = $2 and task = $3 and started_base = '' returning 1)
		select exists (select 1 from plan_tasks where issue = $1 and generation = $2 and task = $3)`,
		task.issue, int64(task.generation), task.id, base).Scan(&held); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if !held {
		return fmt.Errorf("%s: its plan holds no such task", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

// DeletePlan deletes the plan of issue at generation, every row of it in each of the four tables
// (the tasks, the steps and the roles go with their versions, on delete cascade).
func (s *Postgres) DeletePlan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	tag, err := tx.Exec(ctx, `delete from issue_plans where issue = $1 and generation = $2`, issue, int64(generation))
	if err != nil {
		return fmt.Errorf("delete the plan of %s at generation %d: %w", issue, generation, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// DeleteTasks deletes each of tasks from the plan of issue at generation, with its steps: what a
// later version that removes a task writes. Only a waiting or a stopped task is removed, since a
// later version changes nothing that runs or ran; a name that is neither, or that the plan does not
// hold, is refused, naming it.
//
// It also gives back the carry of each open reported defect the generation carries for a removed
// task (Defect.CarriedTask, workflow's carryReturn): carried_by and carried_task are cleared, so
// the defect is a reason of the generation again, which the next return carries. On an open next
// change, the change's next judge joins it to that change where the change has not passed its last
// step and no return carried it before (workflow's joinReasons, D7): the change carries it with no
// task, the owning architect is told, and the change's merge marks it merged. Otherwise only a
// return tells its work about such a defect, so a task the version adds beside the others, whose
// start names none of it, does not resolve it at the merge: where no return carries it, the merge
// leaves it open, and the change after the merge carries it. A carry that names no task, a next
// change's or a check's among them, is never given back.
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

// MoveTask writes where task stands in the plan of issue at generation, and its state: the one
// write of the walk's moveTask. A stop is StopTask's, which records why, and a hold HoldTask's, so
// the states stopped and held are refused here. A move takes a stop's reason away, but a move to
// left (TaskLeft): a stopped task whose issue leaves the workflow keeps why it was stopped, the one
// record of why it was not done. A move ends a hold's reason, since only a held task holds one, and
// whether a hold's origin is unknown (HoldOriginUnknown), since the move ends the hold of a held or
// stopped task and names the place the task stands at, and the wait of the step it stood at
// (StepWait), whose start it no longer waits to deliver, with what that start kept for after the
// wait (WaitedStart): the start that follows the move writes its own where its step waits. A place
// no task can stand at, a step the task does not have, a task the plan does not hold and a task that
// left the workflow, which nothing moves again, are refused. A move to running is the task's return
// to its own work, which ends its mark as carried unmerged from an ended change (EndedUnmerged): what
// it passes from then on is its change's work.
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
		return fmt.Errorf("%s: a hold is HoldTask's, which records why", describe)
	default:
		return fmt.Errorf("%s: no task has that state", describe)
	}
	if !place.valid() {
		return fmt.Errorf("%s: no task stands at that place", describe)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set running_kind = $4, position = $5, state = $6,
		stopped_reason = case when $6 = 'left' then stopped_reason else '' end, hold_reason = '', hold_origin_unknown = false,
		ended_unmerged = ended_unmerged and $6 <> 'running',
		started_base = case when $4 = '' or $6 in ('done', 'left') then '' else started_base end,
		`+endsStepWait+`, `+endsJoin+`
		where issue = $1 and generation = $2 and task = $3 and state <> 'left'
		and ($4 <> 'step' or exists (select 1 from plan_steps where plan_steps.issue = $1 and plan_steps.generation = $2
			and plan_steps.task = $3 and plan_steps.position = $5))`,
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

// StopTask writes task of the plan of issue at generation stopped for reason, at the place it
// stands, which a later start of the task reads. A stop of a held task ends its hold, and with it
// the hold's reason, and a stop ends the wait of the step at its place (StepWait), with what its
// start kept for after the wait (WaitedStart): a stopped task's step waits for nothing, and its
// restart is a start of its own. A stop keeps the task's place, and with it whether the origin of
// its hold is unknown (HoldOriginUnknown): a held task at no act whose hold came from no phase the
// record knows stands, stopped, held from no phase for its stop. A stop without its reason, of a
// task that is done or left the workflow, or of a task the plan does not hold, is refused.
func (s *Postgres) StopTask(ctx context.Context, tx pgx.Tx, task TaskID, reason string) error {
	describe := fmt.Sprintf("stop task %s of %s at generation %d", task.id, task.issue, task.generation)
	if task.zero() {
		return fmt.Errorf("%s: %w", describe, errNoTask)
	}
	if reason == "" {
		return fmt.Errorf("%s: a stop records why", describe)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set state = 'stopped', stopped_reason = $4, hold_reason = '', started_base = '',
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

// endsStepWait is the assignments of an update of plan_tasks that end the wait of the step at a
// task's place (StepWait) and what its start kept for after the wait (WaitedStart): the one list a
// move (MoveTask) and a stop (StopTask) each write, so a later column of the wait is cleared in one
// place. It leaves join_attempt, which counts the joins the task's step waited for and so only ever
// grows (WaitForJoin): the task_branch row of a join that a stop replaced is told from the join
// that came after it by it.
const endsStepWait = `step_wait = '', step_wait_since = null, start_reason = '',
	step_wait_from = '', start_report = '', start_task = '', start_moved_back = false, start_fresh = false, start_after_sign_off = false, start_readmission = null,
	start_pull_known = false, start_pull_repo = '', start_pull_number = 0, start_first = false`

// endsJoin is the assignments of an update of plan_tasks that end what a task keeps of the reports
// of the join at its place (JoinReported, JoinReturnTo): a move takes the task to a place whose
// steps report afresh, and a stop ends the join's run, so a move (MoveTask) and a stop (StopTask)
// each write it beside endsStepWait.
const endsJoin = `join_reported = '{}', join_return_to = 0`

// AgentWaiters is each step of the plan of issue at generation whose task is running and whose
// step waits for its agent (StepWaitAgent), as a running step is read (pods.AgentWaitersColumn,
// stepOfRow), the one that has waited longest first: by the moment its wait began
// (PlanTask.StepWaitSince), then by task id. A task that is not running has no step that waits,
// whatever its row still holds, and a run with no plan rows has none.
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

// IssuesWithAgentWaiters is each of keys whose issue's run, at the issue's generation, holds a
// step that waits for its agent (AgentWaiters answers one), in one query for all of keys; an issue
// the record does not hold holds none.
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

// IssuesWithJoinWaiters is each of keys whose issue's run, at the issue's generation, holds a
// running task whose step waits for the join of its task's needs (StepWaitJoin), in one query for
// all of keys, in key order; an issue the record does not hold holds none.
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

// agentWaitersQuery is the read AgentWaiters makes, over the issue's key and generation, and
// issuesWithAgentWaitersQuery the read IssuesWithAgentWaiters makes of the same column, over an
// array of keys, each at its issue's generation.
var (
	agentWaitersQuery           = builtSQL("select " + pods.AgentWaitersColumn("$1::text", "$2::bigint"))
	issuesWithAgentWaitersQuery = builtSQL("select i.key from issues i where i.key = any($1::text[]) and json_array_length(" +
		pods.AgentWaitersColumn("i.key", "i.generation") + ") > 0")
)

// HasPlan says whether issue has plan rows at generation.
func (s *Postgres) HasPlan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (bool, error) {
	var has bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issue_plans where issue = $1 and generation = $2)`,
		issue, int64(generation)).Scan(&has); err != nil {
		return false, fmt.Errorf("read whether %s has a plan at generation %d: %w", issue, generation, err)
	}
	return has, nil
}

func (s *Postgres) CurrentPlanVersions(ctx context.Context, tx pgx.Tx, issues []string) (map[string]PlanVersion, error) {
	rows, err := tx.Query(ctx, `select p.* from issues i
		cross join lateral (select `+planVersionColumns+` from issue_plans
			where issue = i.key and generation = i.generation order by version desc limit 1) p
		where i.key = any($1)`, issues)
	if err != nil {
		return nil, fmt.Errorf("read current plan versions: %w", err)
	}
	defer rows.Close()
	var versions map[string]PlanVersion
	for rows.Next() {
		version, err := scanPlanVersion(rows)
		if err != nil {
			return nil, fmt.Errorf("read current plan versions: %w", err)
		}
		if versions == nil {
			versions = make(map[string]PlanVersion)
		}
		versions[version.Issue] = version
	}
	return versions, rows.Err()
}

// ReturnCounts is the counts of returns of task: on the task, for an issue with plan rows at
// generation, where a task the plan does not hold is refused; for an issue with none, on its
// implementer's phases row (ImplementerCounts).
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

// ImplementerCounts is the counts of returns of an issue with no plan rows, on its implementer's
// phases row among rows, where they lived before plans: the row of no step, the one row such an
// issue keeps for each role (StepRowOf, RoleRowAt's RowNow); the zero counts where rows hold no
// such row. An issue with plan rows keeps them on its task instead (PlanTask.Counts).
func ImplementerCounts(rows []PhaseRow) ReturnCounts {
	row := RoleRowOfNoStep(rows, claim.RoleImplementer)
	return ReturnCounts{Pass: row.Pass, BackwardMoves: row.BackwardMoves}
}

// PutReturnCounts writes the counts of returns of task where ReturnCounts reads them, and nothing
// else: the task's other columns, or every other column of the implementer's phases row, which it
// reads and writes back whole (a row the record does not hold yet is written for the implementer
// with the counts alone).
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

// scanPlanVersion reads one issue_plans row of planVersionColumns, then into extra each column the
// query selects after them.
func scanPlanVersion(row scanner, extra ...any) (PlanVersion, error) {
	var scan planVersionScan
	if err := row.Scan(append(scan.targets(), extra...)...); err != nil {
		return PlanVersion{}, err
	}
	return scan.version(), nil
}

// planVersionScan is the scan of the planVersionColumns of one row: targets is where each column
// goes, in their order, and version the version they read once the row is scanned.
type planVersionScan struct {
	read       PlanVersion
	generation int64
	givenBy    string
	earlier    []string
}

func (s *planVersionScan) targets() []any {
	return []any{&s.read.Issue, &s.generation, &s.read.Version, &s.read.Source, &s.read.ArtifactID, &s.givenBy, &s.read.GivenAt, &s.earlier,
		&s.read.NeedsUnrecorded}
}

func (s *planVersionScan) version() PlanVersion {
	version := s.read
	version.Generation, version.GivenBy, version.GivenAt = uint64(s.generation), claim.Token(s.givenBy), version.GivenAt.UTC()
	for _, giver := range s.earlier {
		version.EarlierGivers = append(version.EarlierGivers, claim.Token(giver))
	}
	return version
}

// encodeBackwardMoves is the jsonb a column of backward move counts holds: the empty object for no
// move counted, as PutPhase writes it.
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

// decodeBackwardMoves reads such a column back: nil for the empty object, as scanPhase reads it.
// The empty object is what nearly every row holds, and this decode runs on every phase row of
// every state read, so those bytes answer the nil map without a decode of their own. Any other
// bytes, a null among them, still go through json.Unmarshal and still answer its error.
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

// planRoleArrays is one generation's role columns, each ordered by role name.
const planRoleArrays = `coalesce(array_agg(r.role order by r.role), '{}') role_names,
	coalesce(array_agg(r.plan_version order by r.role), '{}') role_versions,
	coalesce(array_agg(r.type order by r.role), '{}') role_types,
	coalesce(array_agg(r.model order by r.role), '{}') role_models,
	coalesce(array_agg(r.prompt order by r.role), '{}') role_prompts`

// planRolesScan reads the ordered arrays shared by Plan and PlansOf.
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
