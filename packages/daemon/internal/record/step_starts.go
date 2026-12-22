package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// StepPlace is one place of a task where a step runs: the task, the kind of step (step, retro or
// merge) and its place in the task, from 1 for a step and 0 for a retro or a merge, which no plan
// names (workflow's stepOfWalk).
type StepPlace struct {
	Task  string
	Kind  string
	Place int
}

// TaskID identifies a stored task within its issue and generation. Only store reads build one;
// callers keep the identity they read rather than reconstructing it from task text.
type TaskID struct {
	issue      string
	generation uint64
	id         string
}

// Issue is the key of the issue the task belongs to.
func (t TaskID) Issue() string { return t.issue }

// Generation is the generation of the task's plan.
func (t TaskID) Generation() uint64 { return t.generation }

// String is the task's id, as the plan names it.
func (t TaskID) String() string { return t.id }

// zero says whether t names no stored task. Generation 0 is a valid plan generation.
func (t TaskID) zero() bool { return t.issue == "" || t.id == "" }

var errNoTask = errors.New("the task identity names no task: only a read of the store gives one")

// StepRef is one run of a step of an issue, as the store keys its row (store migration
// 20261207052831_step_runs): the issue, the generation the run is of, the task, the kind of step
// and its place (StepPlace), and starts, the place's count of starts at the start that began the
// run, which only rises, so it names one run of its place. Its fields are this package's: only a
// read of the store and insertRun, used by StartRun and OpenUncountedStep, build one.
// The zero StepRef is no run.
type StepRef struct {
	task   TaskID
	kind   string
	place  int
	starts int64
}

// Issue is the key of the issue the run is of.
func (r StepRef) Issue() string { return r.task.issue }

// Generation is the generation of the issue the run is of.
func (r StepRef) Generation() uint64 { return r.task.generation }

// Task is the task the run is of.
func (r StepRef) Task() TaskID { return r.task }

// Kind is the kind of the run's step: step, retro or merge.
func (r StepRef) Kind() string { return r.kind }

// Position is the place of the run's step in its task: from 1 for a step, 0 for a retro or a merge.
func (r StepRef) Position() int { return r.place }

// Starts is the count of starts of the run's place that began the run.
func (r StepRef) Starts() int64 { return r.starts }

// Place is the place of the run's step in its task.
func (r StepRef) Place() StepPlace { return StepPlace{Task: r.task.id, Kind: r.kind, Place: r.place} }

// Notice is the run as an owner-step notice names it (Notice.OwnerStep).
func (r StepRef) Notice() NoticeStep {
	return r.Place().Notice(r.starts)
}

// Notice is the place and start count as an owner-step notice names them, including a place whose
// run has not started yet.
func (p StepPlace) Notice(starts int64) NoticeStep {
	return NoticeStep{Task: p.Task, Kind: p.Kind, Place: p.Place, Starts: starts}
}

// StepRun is where one run of a place of an issue stands in the store.
type StepRun string

const (
	// RunOpen is a run with no end yet: the next end of the step running there is that run's end.
	// A place holds one open run at most (step_starts_open_run).
	RunOpen StepRun = "open"
	// RunEnded is a run that has its end: a later end of that run writes nothing.
	RunEnded StepRun = "ended"
	// RunUncounted is a run that is over, of a place whose run now, where it holds one, started
	// under an earlier release, which counts no start. Only the roll forward of a rollback writes it
	// (store migration 20261117064152_step_starts_roll_forward), for the latest run of each place of
	// an issue that release moved, and the daemon's boot marks it ended and opens the run it stands
	// for at the next count (OpenUncountedStep), so that run's end ends an open run like any other.
	RunUncounted StepRun = "uncounted"
)

// RunEntry is the phase entry a run's start raised (workflow's enter), as the run's row keeps it,
// the one record of a phase worker's entry (run_entries.go): the number, which stays one count for
// each issue and role, one above the highest the role held (RoleEntryRun); the text sent, the
// task with the daemon's decorations of its send; the task composed, or the one a retry of the
// entry gave (GiveRunTask); the phase the start moved the issue from; and whether that move was a
// move back. The run's start moment (Run.StartedAt) is when the entry was raised. A new
// generation's clear empties the two texts and their saved selection, and keeps the rest
// (Store.ClearGeneration). The zero RunEntry is a start that raised no entry: the owner's acceptance, the boot's open of an
// uncounted run whose run before it, of the task's generation, raised none (or, of an earlier
// generation, whose step's phases row holds none: OpenUncountedStep), a promotion's start of a step
// whose worker it does not start, a retro opened after a close.
type RunEntry struct {
	Entry     int64
	Task      string
	Given     string
	GivenPull PullRequestSnapshot `json:"-"`
	From      phase.Phase
	MovedBack bool
}

// AuxiliaryRead stays on the run whose exact input heads the worker was asked to read.
type AuxiliaryRead struct {
	Head   string            `json:"head"`
	Inputs map[string]string `json:"inputs"`
}

// RunPullRequest is the pull request a run names: the own pull request of its branch (Run.Branch),
// by its repository and its number.
type RunPullRequest struct {
	Repo   string
	Number int
}

// MergeTakeMode is how the carrier of the workflow core's take_merge reaches the merge it takes
// (S5, INFRA-3570): MergeTakeEntry, the move of the task into its merge place that the step wrote;
// MergeTakeRelease, the rest of the release of a task held before its retro, into its merge; and
// MergeTakeStanding, a task that already stands at its merge place, its merge run open or not.
type MergeTakeMode string

const (
	MergeTakeEntry    MergeTakeMode = "entry"
	MergeTakeRelease  MergeTakeMode = "release"
	MergeTakeStanding MergeTakeMode = "standing"
)

// MergeTake is the workflow core's take of a merge GitHub already made, as its carrier hands it to the
// engine's one take door (workflow's Engine.TakeMerge): the task, the place it takes at and the
// pull request its run selected (Merge, merged to main), how the carrier reaches it (Mode), and
// whether the core's take is the issue's last (Final: the task stands verifying, every other task
// of its plan done) or ends its task alone. The engine writes that outcome and chooses no other.
type MergeTake struct {
	Task  string
	Place TaskPlace
	Mode  MergeTakeMode
	Merge RunPullRequest
	Final bool
}

// MergeDecision is what the workflow core decided of one task's merge at a merge cause of its
// pull_request event, or of its issue at the issue-final decision (merge_final), as workflow's
// CoreEvents.Merge reads it from the effects of that event: Taken, it took the merge; Held, a hold of
// the issue's close keeps it (tell_close_holds), or keeps an issue none of whose tasks stands at its
// merge out of verifying (merge_waiting); Verified, such an issue entered verifying with no take
// (enter_verifying); Told, it told the owner of an own merge outside the merge place (pr-merged).
// Merge is the pull request the take or the hold names, as the core names it (Effect.Merge), and
// the zero value where it names none: the issue-final decision's.
type MergeDecision struct {
	Taken    bool
	Held     bool
	Verified bool
	Told     bool
	Merge    RunPullRequest
}

// PullRequestSnapshot keeps the selection made when saved task text was composed.
// Known distinguishes a selected row, or a known absence (empty Repo and zero Number),
// from legacy text whose selection was not recorded. It is not a run's mutable identity.
type PullRequestSnapshot struct {
	Known  bool
	Repo   string
	Number int
}

// Names says whether r names the pull request number of repo, the repository compared without
// case, as pullRequestOfRunSQL compares it; a nil r, a run that names none, names nothing.
func (r *RunPullRequest) Names(repo string, number int) bool {
	return r != nil && r.Number == number && strings.EqualFold(r.Repo, repo)
}

// RunPullRequestOf selects the pull request for the run's end record. The pull request the run
// names can change while it is open, so it takes precedence over the saved selection.
func RunPullRequestOf(run Run) *StepPullRequest {
	if own := run.PullRequest; own != nil {
		return (*StepPullRequest)(own)
	}
	if given := run.Entry.GivenPull; given.Known && given.Repo != "" && given.Number > 0 {
		return &StepPullRequest{Repo: given.Repo, Number: given.Number}
	}
	return nil
}

// PullRequestOfRunIn is the row of prs, each of an issue's pull requests as one read of them gave
// them (Store.TaskPullRequestRows), that named, a run's pull request (Run.PullRequest), names: the
// row PullRequestRowOfRun reads for that run, taken from rows already read. It is nil where named
// is nil, a run that names none, which an ended run of a place keeps for good, or prs holds none
// of it: no reader of a run's pull request ranks the run's branch in its place.
func PullRequestOfRunIn(prs []PullRequest, named *RunPullRequest) *PullRequest {
	if named == nil {
		return nil
	}
	for i := range prs {
		if named.Names(prs[i].Repo, prs[i].Number) {
			return &prs[i]
		}
	}
	return nil
}

// Run is one run of a step of an issue as its row holds it: its StepRef; the claim that runs it,
// never empty; the role that works it (Role); the entry its start raised; the document and the
// version of the plan in force at its generation ("" and 0 for the project's default steps); its
// branch, the task's or the issue's (PlanTask.BranchOf); the own pull request of that branch, the
// one at its start and, while the run is open, the one each write of a pull request of that branch
// leaves there (Postgres.PutPullRequest), nil where none has stood, which an ended run keeps; the
// moment its start wrote, zero where it is unknown (an uncounted run whose role's entry recorded
// none); where it stands (Mark); the record its start wrote (Kept), which the end of a run no step
// of its walk holds writes again (workflow's endOffWalk); what its start read of its agent
// (StartTotals, KeepStartTotals), nil where it kept nothing; whom its owner-step reached
// (OwnerTold, MarkOwnerStepTold); the moment its last owner-step ended, told or not
// (NoticeEndedAt, MarkOwnerStepEnded), zero where none has: the owner's silence runs from the
// latest of its last step, the run's start and that moment (workflow.OwnerSilentSince); and the
// commit its start named (StartCommit), the head of its task's own pull request then, and the
// commit its end named (EndCommit, EndRun), each "" for none, and EndCommit "" until the run ends
// (workflow's startStep and endRun).
//
// Role is the role the run's step runs as, which the run stores (runRoleSQL): its start wrote
// it from the plan rows in force then, by the one rule of the role that works a place (PlaceRole),
// and no write changes it after (StartRun): the merger for a merge, the implementer for a retro,
// the issue's own architect for a step of the key owner (OwnerClaim), the role of the plan step at
// the run's place otherwise, and on the task default of a generation with no plan rows the role of
// its place on today's line (TodaysSteps); "" for a step no plan step named when the store's
// upgrade filled the run (store migration 20261207052831). A later version of the plan that puts
// another role at the run's place, or takes its step off the line, leaves the run its role. It is
// what tells which runs of an issue a role works, and the claim of that
// run is the claim of the agent that works the role's step: a step's agent can be the agent of a
// key, whose claim is the one it started on an earlier step of another role, so neither the role's
// own token nor the claim's role names it.
type Run struct {
	Ref           StepRef
	Claim         claim.Token
	Role          claim.Role
	Entry         RunEntry
	PlanArtifact  string
	PlanVersion   int
	Branch        string
	PullRequest   *RunPullRequest
	StartedAt     time.Time
	Mark          StepRun
	Kept          StepRecord
	StartTotals   *StartTotals
	OwnerTold     OwnerTold
	NoticeEndedAt time.Time
	StartCommit   string
	EndCommit     string
	Wait          *RunWait
	AuxiliaryRead *AuxiliaryRead
}

// ClaimOf is the claim that runs r, and true, where that claim is a claim of project, the project's
// token as claim.NewToken takes it (claim.Token.Project); "" and false otherwise. A run of another
// project's issue on a database the two projects share names that project's claim, which this
// daemon does not run, so taking it would let a request of this daemon rewrite that claim: such a
// caller reads the claim of its own project the role names instead (claim.NewToken).
func (r Run) ClaimOf(project string) (claim.Token, bool) {
	if of, ok := r.Claim.Project(); ok && of == project {
		return r.Claim, true
	}
	return "", false
}

// RunWorker is a selected run's claim where found and that claim belongs to project (ClaimOf);
// otherwise it is the role's own claim. It does not select a run or infer a task from a role.
func RunWorker(project, issue string, role claim.Role, run Run, found bool) (claim.Token, error) {
	if found {
		if token, ours := run.ClaimOf(project); ours {
			return token, nil
		}
	}
	return claim.NewToken(project, issue, role)
}

// RunOfStep is the first of runs that is of issue at the place of step, a running step of issue
// (Issue.Running): of step's task, at the kind and the position of its own place (RunningStep.At,
// TaskPlace.StepPlace), the place where the task stands (RunningStep.Place) for a step that names
// none; and true. A later step of a join stands at the place of the join's first step and runs at
// its own, so it reads its own run, never the run of the join's first step. It is the zero Run and
// false where runs hold none there: a step whose run is not among them, such as a merge GitHub
// made, which no agent runs and the store keeps no run of.
func RunOfStep(runs []Run, issue string, step RunningStep) (Run, bool) {
	at := step.At
	if at == (TaskPlace{}) {
		at = step.Place
	}
	place := at.StepPlace(step.Task)
	for _, run := range runs {
		if run.AuxiliaryRead == nil && run.Ref.Issue() == issue && run.Ref.Place() == place {
			return run, true
		}
	}
	return Run{}, false
}

// RunWorkerAt is the role that works the issue at p: the role of the step whose open run RunAt
// reads, where one is open; else the role of the first of its running steps at p (Running, in task
// id order), of task where task is not "", the step the plan names there, whose run has not started
// yet (the worker a promotion or a transition starts next) or is a merge GitHub made, which no agent
// runs; and where no step runs at p, the architect at admitted, which no step of a plan runs and the
// issue's architect works, and none at any other phase: a role is read from a step the issue runs,
// never from the phase alone.
func (i Issue) RunWorkerAt(runs []Run, task string, p phase.Phase) claim.Role {
	var named claim.Role
	if p == phase.Admitted {
		named = claim.RoleArchitect
	}
	found := false
	for _, step := range i.Running {
		if step.Phase != p || task != "" && step.Task != task {
			continue
		}
		if _, open := RunOfStep(runs, i.Key, step); open {
			return step.Role
		}
		if !found {
			named, found = step.Role, true
		}
	}
	return named
}

// RunAt is the open run among runs of the first running step of the issue at p, of task where task
// is not "", whose run is open: the run whose step RunWorkerAt answers the role of, and true; the
// zero Run and false where no such run is open.
func (i Issue) RunAt(runs []Run, task string, p phase.Phase) (Run, bool) {
	for _, step := range i.Running {
		if step.Phase != p || task != "" && step.Task != task {
			continue
		}
		if run, open := RunOfStep(runs, i.Key, step); open {
			return run, true
		}
	}
	return Run{}, false
}

// RunStart is what a start writes beside its task identity, place and allocated attempt:
// the claim, the moment it started, the entry it raised, and the record built from its StepRef.
// A decided pull request is also the one its task and start commit name; decided nil names none.
// With no decision the store chooses the own pull request of the task's branch.
// The task's generation is the only source of the run's generation.
type RunStart struct {
	Claim     claim.Token
	StartedAt time.Time
	Entry     RunEntry
	Record    func(StepRef) StepRecord

	// PullRequestRead distinguishes a decided nil from a start that leaves the choice to the store.
	PullRequestRead bool
	PullRequest     *PullRequest
	AuxiliaryRead   *AuxiliaryRead
}

// runRoleSQL is the role a run's step runs as, over row, the SQL name of its step_starts row: the
// role the run stores (step_starts.role), which no write changes after the start: the merger
// for a merge, the role named by the retro's step record (or implementer when the record
// names none), the issue's own architect for a step of the key owner
// (the owner's acceptance, OwnerClaim), the role of the
// plan step at the run's place otherwise, and on the task default of a generation with no plan
// rows the role of its place on today's line. A later version of the plan that puts another role
// at the run's place, or takes its step off the line, so leaves the run the role it ran as: the
// claim cannot give it, since the agent of a key on a step of one role can run a step of another.
// It is the empty string for a run no plan step named when that migration filled it.
//
// Every reader of that role embeds this text: the run reads (Run.Role, runRole), the rowRunEntry
// entry read, the run phase and standing read (stepStandsFence), and the step role of an issue
// (stepRoleSQL).
func runRoleSQL(row string) string {
	return row + `.role`
}

// runRole is the role the run's step runs as, of a row of step_starts named by its table's name, as
// the run stores it (runRoleSQL, Run.Role).
var runRole = builtSQL(runRoleSQL("step_starts"))

// stepRoleSQL is the role of the custom step an issue stands at, over key and generation, SQL
// expressions of the issue's key and generation, read from its step-run rows (step_starts). Only
// a run whose stored role runs as phase.Step participates: a built-in step of another task can
// precede it in task id order without replacing the role the issue serves at step.
// It reads the first open custom-step run in task id order, including a held task's open run,
// else the latest run of the custom step a stopped task stands at. A step waiting for its agent
// has no run until its start is delivered. The subquery finds at most one row, and a later plan
// version that changes or removes the step leaves the stored run's role unchanged.
//
// It is the one function of that role, and both its readers embed this text: the issue's own read,
// which computes the role the state route serves (observedStepRoleColumn,
// Issue.ObservedStepRole), and each write of an issue, which records the same function's answer
// in issues.observed_step_role (Postgres.PutStanding), the copy the state events compare before and
// after a write, since a move writes the rows before the issue.
func stepRoleSQL(key, generation string) string {
	return `coalesce((select ` + runRoleSQL("r") + ` from step_starts r
		where r.issue = ` + key + ` and r.generation = ` + generation + ` and r.kind = 'step'
		and (case ` + runRoleSQL("r") + string(stepRolePhasesSQL) + `) = 'step'
		and (r.run = 'open' or exists (select 1 from plan_tasks t where t.issue = r.issue and t.generation = r.generation
			and t.task = r.task and t.state = 'stopped' and t.running_kind = 'step' and t.position = r.place))
		order by r.run = 'open' desc, r.task, r.starts desc limit 1), '')`
}

// stepRolePhasesSQL projects pods.RunPhase's step-role mapping into SQL once, from the same
// built-in role definitions. An unknown, nonempty role runs as step. It maps the role of a run
// (stepRoleSQL, stepStandsFence) and the role word of a plan step (standsAtStepSQL) alike, and for
// a plan step it answers what plan.RunsAs answers: no plan step holds the empty role
// (plan.ParseSteps), nor architect, the role of the owner's acceptance run, which plan.Validate
// refuses as the role of a step.
var stepRolePhasesSQL = builtSQL(func() string {
	cases := " when '' then null when '" + string(claim.RoleArchitect) + "' then '" + string(phase.Accepting) + "'"
	for _, role := range plan.BuiltinRolesInOrder() {
		at, _ := pods.RunPhase("step", claim.Role(role.Name))
		cases += " when '" + role.Name + "' then '" + string(at) + "'"
	}
	return cases + " else '" + string(phase.Step) + "' end"
}())

// standsAtStepSQL is whether the issue of a row of issues named issue stands at step, held from
// step or not (StandsAtOf), computed from the plan rows of its generation and its wait on its open
// children, never from the copy of its phase (issues.phase): the SQL statement of the step half of
// the one function of where an issue stands (workflow's derivedStanding over issuePhaseOfTasks and
// tasksPhaseBesides, with TaskStanding and PhaseAt), so a change of that rule changes both. Each
// task in the state running, held or stopped stands at the phase its place derives: the phase the
// role of its plan step there runs as (plan.RunsAs, stepRolePhasesSQL), retro, merging, or
// admitted at no act. Where a task runs, the issue stands where the running task first by its
// rank in today's order (orderRankSQL) and then by task id stands; the task whose start the wait
// on its open children holds (Issue.WaitHolds) counts as none, and where it is the one running
// task the issue waits in awaiting_children whatever else is held. Where no task runs, the issue is
// held from where the held or stopped task first in that order stands, at its retro where it is
// held for its children. A hold whose origin is unknown (plan_tasks.hold_origin_unknown) needs no
// term of its own: the table holds it to a task at no act (plan_tasks_hold_origin_unknown_check),
// which stands at admitted, ranked 0 as no phase is, and never at step. A generation with no plan
// rows has no task row, and stands at no step. Task ids are compared in the database's own
// collation, as Plan orders the tasks whose order the workflow's rule takes (Plan's
// `order by plan_tasks.task`): that rule compares no two ids itself.
func standsAtStepSQL(issue string) string {
	return (`coalesce((select (w.state = 'running' or not (w.state = 'held'
		and w.hold_reason = '` + string(HoldForChildren) + `')) and w.at = '` + string(phase.Step) + `'
		from (select p.*, bool_or(p.owner) over () as owned from (select t.task, t.state, coalesce(t.hold_reason, '') as hold_reason,
			a.at, coalesce(`) +
		(issue + `.children_wait_start = a.at and ` + issue + `.children_wait_owner = t.task and t.state = 'running', false) as owner
			from plan_tasks t cross join lateral (select case t.running_kind when '` + PlaceRetro + `' then '` + string(phase.Retro) + `'
				when '` + PlaceMerge + `' then '` + string(phase.Merging) + `'
				when '` + PlaceStep + `' then coalesce((select case s.role` + string(stepRolePhasesSQL) + ` from plan_steps s
					where s.issue = t.issue and s.generation = t.generation and s.task = t.task and s.position = t.position), '')
				else '` + string(phase.Admitted) + `' end as at) a`) +
		(` where t.issue = ` + issue + `.key and t.generation = ` + issue + `.generation and t.state in ('running', 'held', 'stopped')) p) w
		where not w.owner and (w.state = 'running' or not w.owned)
		order by w.state <> 'running', ` + orderRankSQL("w.at") + `, w.task limit 1), false)`)
}

// orderRankSQL is the rank of the SQL phase p in today's order (phase.Order) from 1, step ranked as
// implementing, a step of a role the issue's plan defines standing at the place of implementing, and
// 0 for every other phase: the workflow's orderRank, which issuePhaseOfTasks ranks tasks by.
func orderRankSQL(p string) string {
	return `coalesce(array_position(` + string(phaseOrderSQL) + `, case when ` + p + ` = '` + string(phase.Step) + `' then '` +
		string(phase.Implementing) + `' else ` + p + ` end), 0)`
}

// phaseOrderSQL is today's order (phase.Order) as an SQL array of text.
var phaseOrderSQL = builtSQL(func() string {
	order := "array["
	for i, p := range phase.Order {
		if i > 0 {
			order += ", "
		}
		order += "'" + string(p) + "'"
	}
	return order + "]::text[]"
}())

// stepStandsFence is the shared fence of a start or delivery: the actual claim token runs an open
// run of issue at generation in current, and its task is neither held nor stopped. A run belonging
// to the task's current join stands at its lead run's stored role's phase, or its lead plan step's
// phase before that run starts, and ceases to stand when its own report is taken. Other runs keep
// their stored role's phase. issue, generation, token and current are SQL expressions; taskMatches
// is the condition on the run's task that follows them, empty for a reader with no selected task
// (queuedStartStandsSQL writes the queued plan task's, where an empty name keeps legacy starts
// claim-scoped).
func stepStandsFence(issue, generation, token, current, taskMatches string) string {
	runPhase := `case r.kind when 'retro' then 'retro' when 'merge' then 'merging'
		when 'step' then case ` + runRoleSQL("r") + string(stepRolePhasesSQL) + ` else null end`
	leadPhase := `case joined.lead_role` + string(stepRolePhasesSQL)
	return `exists (select 1 from step_starts r
		left join lateral (select coalesce(nullif((select lr.role from step_starts lr
				where lr.issue = t.issue and lr.generation = t.generation and lr.task = t.task
					and lr.kind = 'step' and lr.place = t.position
					and (lr.run = 'open' or t.position = any(t.join_reported))
				order by (lr.run = 'open') desc, lr.starts desc limit 1), ''), lead.role) as lead_role, t.join_reported
			from plan_tasks t
			join plan_steps lead on lead.issue = t.issue and lead.generation = t.generation
				and lead.task = t.task and lead.position = t.position
			where r.auxiliary_read is null and t.issue = r.issue and t.generation = r.generation and t.task = r.task
				and t.running_kind = 'step' and r.kind = 'step' and r.place >= t.position
				and exists (select 1 from plan_steps following where following.issue = t.issue
					and following.generation = t.generation and following.task = t.task
					and following.position = t.position + 1 and following.together)
				and exists (select 1 from plan_steps own where own.issue = t.issue
					and own.generation = t.generation and own.task = t.task and own.position = r.place)
				and not exists (select 1 from plan_steps gap where gap.issue = t.issue
					and gap.generation = t.generation and gap.task = t.task
					and gap.position > t.position and gap.position <= r.place and not gap.together)
		) joined on true
		where r.issue = ` + issue + ` and r.generation = ` + generation + `
		and r.claim = ` + token + ` and r.run = 'open'
		and (case when joined.lead_role is not null then (` + leadPhase + `)
			else (` + runPhase + `) end) = ` + current + taskMatches + `
		and (joined.lead_role is null or not r.place = any(joined.join_reported))
		and not exists (select 1 from plan_tasks t where t.issue = r.issue and t.generation = r.generation
			and t.task = r.task and t.state in ('held', 'stopped')))`
}

// queuedStartClaimSQL is the claim the queued supervise row starts: its explicit claim, else the
// role's own token under the row's project, as SuperviseRequest.ClaimOf resolves it. row is an
// outbox row, whose project column is generated from its issue key's project.
func queuedStartClaimSQL(row string) string {
	return `coalesce(nullif(` + row + `.payload->>'claim', ''),
		'legion-' || lower(` + row + `.project) || '-' || lower(` + row + `.issue) || '-' || coalesce(` + row + `.payload->>'role', ''))`
}

// queuedStartStandsSQL is stepStandsFence for the queued row's selected task and actual claim,
// with its issue's current generation fence. Admission projects the answer beside each owed row
// (OwedStarts), and the slot wait of a backstop asks the same predicate (WaitsForItsSlot) rather
// than comparing aggregate phases.
func queuedStartStandsSQL(row string) string {
	generation := `coalesce((` + row + `.payload->>'generation')::bigint, 0)`
	task := `coalesce(` + row + `.payload->>'planTask', '')`
	return `exists (select 1 from issues current_issue where current_issue.key = ` + row + `.issue
		and current_issue.generation = ` + generation + ` and ` +
		stepStandsFence(row+".issue", generation, queuedStartClaimSQL(row), row+".payload->>'phase'",
			` and (`+task+` = '' or r.task = `+task+`) and (r.auxiliary_read is null or
				r.entry = coalesce((`+row+`.payload->>'entry')::bigint, 0))`) + `)`
}

// runColumns is every column of step_starts in the order scanRun reads them, and the role that
// works the run (runRole) last. Each statement that reads them names the table step_starts with no
// alias, as runRole names it.
var runColumns builtSQL = `issue, generation, task, kind, place, starts, claim, entry, entry_task, given_task, entry_from,
	entry_moved_back, plan_artifact, plan_version, branch, pr_repo, pr_number, started_at, run, record, start_totals,
	start_commit, end_commit, owner_told_launch, owner_told_session, owner_notice_ended_at, declared_wait,
	given_pull_known, given_pull_repo, given_pull_number, auxiliary_read, ` + runRole

// runKey is the condition that names one run's row by its key, on the parameters $1 to $6 (keyArgs).
const runKey = `issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`

// keyArgs is ref's key, the parameters runKey names, followed by extra.
func (r StepRef) keyArgs(extra ...any) []any {
	args := make([]any, 6+len(extra))
	args[0], args[1], args[2] = r.task.issue, int64(r.task.generation), r.task.id
	args[3], args[4], args[5] = r.kind, r.place, r.starts
	copy(args[6:], extra)
	return args
}

// describe names r in an error.
func (r StepRef) describe() string {
	return fmt.Sprintf("run %d of %s %s/%s/%d at generation %d", r.starts, r.task.issue, r.task.id, r.kind, r.place, r.task.generation)
}

// errNoRun is the refusal of a store write or read given a zero reference. Only a store read or
// insertRun builds a reference, so the call reads and writes nothing for one that names no run.
var errNoRun = errors.New("the step reference names no run: only a read of the store gives one")

// zero says whether r names no run: the zero StepRef, one of the zero TaskID, or one of no kind,
// none of which a read of the store builds. Every store write and read that takes a
// StepRef refuses such a one with errNoRun before it reaches the store.
func (r StepRef) zero() bool { return r.task.zero() || r.kind == "" }

// startRefusal is shared by both start paths, before either reaches SQL.
func startRefusal(task TaskID, place TaskPlace, start RunStart) error {
	switch {
	case task.zero():
		return errNoTask
	case place.Kind == "":
		return errors.New("the place names no kind of step")
	case start.Claim == "":
		return errors.New("the start names no claim, and every run names the claim that runs it")
	}
	return nil
}

// StartRun inserts the run a start of place on task begins, at the place's next count of starts
// (the highest the place holds, plus one, across every generation), open, with every column in one
// insert: the claim, the task's generation, the moment and entry start names, the record start builds
// for that run (RunStart.Record) and the commit that record names (Run.StartCommit), with no end
// commit, the version of the plan in force at that generation, the task's branch or the issue's,
// the pull request start decided or, with no decision, the own pull request of that branch
// (ownOnBranch), and the role the run's step runs as (Run.Role).
// It answers the run. A start that names no claim is refused before anything is written: every run
// names the claim that runs it. The lock every fact applies under holds two starts of one place
// apart, and the key, and the one open run of a place (step_starts_open_run), refuse a second
// insert where two race: a start first ends each run of its issue that is over, the open run of its
// own place among them (workflow's settleStart).
func (s *Postgres) StartRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, start RunStart) (Run, error) {
	describe := fmt.Sprintf("start a run of %s %s/%s/%d", task.issue, task.id, place.Kind, place.Position)
	if err := startRefusal(task, place, start); err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	var starts int64
	if err := tx.QueryRow(ctx, `select coalesce(max(starts), 0) + 1 from step_starts where issue = $1 and task = $2 and kind = $3 and place = $4`,
		task.issue, task.id, place.Kind, place.Position).Scan(&starts); err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	return insertRun(ctx, tx, describe, task, place, starts, start, false)
}

// insertRun pairs a store-read task identity with the allocated attempt and inserts its open run
// with what start names (StartRun, OpenUncountedStep), answering the stored row. The run's branch
// is its task's at the task's generation, else the issue's. A caller that decided the own pull
// request of that branch supplies it, including a decided nil, so the text, commit and stored
// identity use one decision. Otherwise ownOnBranch chooses it: a linked one on no task's branch,
// one of another repository and one a later pull request of the branch passes over name no run.
// The start commit is the one the record names, and a new run names no end commit.
func insertRun(ctx context.Context, tx pgx.Tx, describe string, task TaskID, place TaskPlace, starts int64, start RunStart, readLegacyEntry bool) (Run, error) {
	ref := StepRef{task: task, kind: place.Kind, place: place.Position, starts: starts}
	written := start.Record(ref)
	retroRole := ""
	if place.Kind == PlaceRetro {
		retroRole = string(PlaceRole(PlaceRetro, PlanStep{Role: written.Role}))
	}
	if readLegacyEntry {
		entry, err := legacyRowEntry(ctx, tx, task.issue, task.generation, place.StepPlace(task.id), retroRole)
		if err != nil {
			return Run{}, fmt.Errorf("%s: %w", describe, err)
		}
		start.Entry = entry
	}
	kept, err := json.Marshal(written)
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	var at *time.Time
	if !start.StartedAt.IsZero() {
		at = new(start.StartedAt.UTC())
	}
	var branch string
	if err := tx.QueryRow(ctx, `select coalesce(nullif((select task.branch from plan_tasks task
		where task.issue = $1 and task.generation = $2 and task.task = $3), ''), $4)`,
		task.issue, int64(task.generation), task.id, claim.IssueBranch(task.issue)).Scan(&branch); err != nil {
		return Run{}, fmt.Errorf("%s: read the branch of its task: %w", describe, err)
	}
	own := start.PullRequest
	if !start.PullRequestRead {
		if own, err = ownOnBranch(ctx, tx, task.issue, branch, describe, "insertRun"); err != nil {
			return Run{}, err
		}
	}
	var prRepo *string
	var prNumber *int
	if own != nil {
		prRepo, prNumber = &own.Repo, &own.Number
	}
	// Clear the place's obligation in the same statement that opens its next run.
	run, err := scanRun(tx.QueryRow(ctx, `with cleared_sign_off as (
		delete from step_sign_offs where issue = $1 and task = $3 and kind = $4 and place = $5 and $22::jsonb is null)
		insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run,
		record, entry, entry_task, given_task, entry_from, entry_moved_back, plan_artifact, plan_version, branch, pr_repo, pr_number,
		start_commit, end_commit, given_pull_known, given_pull_repo, given_pull_number, auxiliary_read, role)
		select $1::text, $2::bigint, $3::text, $4::text, $5::integer, $6::bigint, $7::text, $8::timestamptz, 'open', $9::jsonb,
			$10::bigint, $11::text, $12::text, $13::text, $14::boolean,
			coalesce(given.artifact_id, ''), coalesce(given.version, 0), $15::text, $16::text, $17::integer,
			$18::text, '', $19::boolean, $20::text, $21::integer, $22::jsonb,
			coalesce(nullif($23::text, ''), step_run_role($1, $2, $3, $4, $5))
		from (select 1) one
		left join lateral (select plan.artifact_id, plan.version from issue_plans plan
			where plan.issue = $1 and plan.generation = $2 order by plan.version desc limit 1) given on true
		returning `+string(runColumns),
		task.issue, int64(task.generation), task.id, place.Kind, place.Position, starts, string(start.Claim), at, kept,
		start.Entry.Entry, storetext.Text(start.Entry.Task), storetext.Text(start.Entry.Given), string(start.Entry.From), start.Entry.MovedBack,
		branch, prRepo, prNumber, textOf(written.StartCommit), start.Entry.GivenPull.Known, start.Entry.GivenPull.Repo, start.Entry.GivenPull.Number,
		start.AuxiliaryRead, retroRole))
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	return run, nil
}

// KeepStartTotals keeps totals, what the start of the run ref names read of its agent, on that
// run's row, which the run's end reads (EndRun). It is called in the start's transaction, after
// StartRun, so a run the store does not hold is refused.
func (s *Postgres) KeepStartTotals(ctx context.Context, tx pgx.Tx, ref StepRef, totals StartTotals) error {
	if ref.zero() {
		return fmt.Errorf("keep the start totals of %s: %w", ref.describe(), errNoRun)
	}
	encoded, err := json.Marshal(totals)
	if err != nil {
		return fmt.Errorf("keep the start totals of %s: %w", ref.describe(), err)
	}
	tag, err := tx.Exec(ctx, `update step_starts set start_totals = $7 where `+runKey, ref.keyArgs(encoded)...)
	if err != nil {
		return fmt.Errorf("keep the start totals of %s: %w", ref.describe(), err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("keep the start totals of %s: the store holds no such run", ref.describe())
	}
	return nil
}

// Run reads exactly the stored run ref names, whether open or ended.
func (s *Postgres) Run(ctx context.Context, tx pgx.Tx, ref StepRef) (Run, bool, error) {
	if ref.zero() {
		return Run{}, false, fmt.Errorf("read %s: %w", ref.describe(), errNoRun)
	}
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+` from step_starts where `+runKey, ref.keyArgs()...))
	if err != nil {
		return Run{}, false, fmt.Errorf("read %s: %w", ref.describe(), err)
	}
	return run, found, nil
}

// RunOfNotice resolves an owner-step notice against the issue's current generation.
func (s *Postgres) RunOfNotice(ctx context.Context, tx pgx.Tx, issue string, step NoticeStep) (Run, bool, error) {
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+` from step_starts
		where issue = $1 and generation = (select generation from issues where key = $1)
			and task = $2 and kind = $3 and place = $4 and starts = $5`,
		issue, step.Task, step.Kind, step.Place, step.Starts))
	if err != nil {
		return Run{}, false, fmt.Errorf("read the run of the owner-step of %s %s/%s/%d at attempt %d: %w",
			issue, step.Task, step.Kind, step.Place, step.Starts, err)
	}
	return run, found, nil
}

// LatestRun reads the latest ordinary run of the place, whatever its generation and mark. An extra
// run has its own entry and cannot stand for the task's completion.
func (s *Postgres) LatestRun(ctx context.Context, tx pgx.Tx, issue string, place StepPlace) (Run, bool, error) {
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+` from step_starts
		where issue = $1 and task = $2 and kind = $3 and place = $4 and auxiliary_read is null
		order by starts desc limit 1`, issue, place.Task, place.Kind, place.Place))
	if err != nil {
		return Run{}, false, fmt.Errorf("read the latest run of %s %s/%s/%d: %w", issue, place.Task, place.Kind, place.Place, err)
	}
	return run, found, nil
}

// OpenRuns is every open run of each of issues, by issue, task, kind and place, in one read: what
// the end of a step's run reads of the issues one fact touched (workflow's settleRuns), and every
// other reader of the runs that have no end yet. No issues read nothing.
func (s *Postgres) OpenRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	runs, err := queryRuns(ctx, tx, `select `+string(runColumns)+` from step_starts
		where issue = any($1) and run = 'open' order by issue, task, kind, place, starts`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the open runs of %v: %w", issues, err)
	}
	return runs, nil
}

// Runs is the latest ordinary run of each place of each of issues, by issue, task, kind
// and place, in one read: where the latest run of a place stands (workflow's OpenUncountedRuns),
// and when each place's latest run started (workflow's baselineTold). No issues read nothing.
func (s *Postgres) Runs(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	runs, err := queryRuns(ctx, tx, `select distinct on (issue, task, kind, place) `+string(runColumns)+`
		from step_starts where issue = any($1) and auxiliary_read is null
		order by issue, task, kind, place, starts desc`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the latest runs of %v: %w", issues, err)
	}
	return runs, nil
}

// PlanRunPullRequests is the pull requests the runs of issue's current generation name, and whether
// an owner's plan stands there (PlanSourceOwner). Superseded attempts count: a later attempt naming
// different work does not release a pull request of its plan. A default plan, an owner's later
// version of it included, is the planless one-task workflow, which keeps counting the issue's links.
func (s *Postgres) PlanRunPullRequests(ctx context.Context, tx pgx.Tx, issue string) ([]RunPullRequest, bool, error) {
	rows, err := tx.Query(ctx, `select distinct r.pr_repo, r.pr_number
		from issues i
		left join step_starts r on r.issue = i.key and r.generation = i.generation
			and r.pr_repo is not null and r.pr_number is not null
		where i.key = $1 and exists (
			select 1 from issue_plans p where p.issue = i.key and p.generation = i.generation and p.source = 'owner'
		)`, issue)
	if err != nil {
		return nil, false, fmt.Errorf("read the pull requests named by %s's plan runs: %w", issue, err)
	}
	defer rows.Close()
	var pulls []RunPullRequest
	var planned bool
	for rows.Next() {
		planned = true
		var repo *string
		var number *int
		if err := rows.Scan(&repo, &number); err != nil {
			return nil, false, fmt.Errorf("read a pull request named by %s's plan runs: %w", issue, err)
		}
		if repo != nil && number != nil {
			pulls = append(pulls, RunPullRequest{Repo: *repo, Number: *number})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("read the pull requests named by %s's plan runs: %w", issue, err)
	}
	return pulls, planned, nil
}

// LastRunOfRole is the ordinary run role works now or worked last on task of issue at generation: an open
// run first, of open runs the one whose start came last, else the ended run whose start came
// last. The generation is selected before the run, so a later generation at the same place cannot
// hide it as Runs does.
// The role is the one the run stored at its start, not the role a later plan gives its place.
// An empty task discovers the task only where one task has a run of role at that generation;
// several tasks are refused, naming their runs, rather than guessing which task's worker to use.
// It answers the zero Run and false where role ran nothing at that generation on the named task.
func (s *Postgres) LastRunOfRole(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, role claim.Role) (Run, bool, error) {
	runs, err := queryRuns(ctx, tx, `select distinct on (task) `+string(runColumns)+` from step_starts
		where issue = $1 and generation = $2 and ($3 = '' or task = $3) and `+string(runRole)+` = $4 and auxiliary_read is null
		order by task, run = 'open' desc, started_at desc nulls last, starts desc, kind, place limit 2`,
		issue, int64(generation), task, string(role))
	switch {
	case err != nil:
		return Run{}, false, fmt.Errorf("read the last run of %s's %s at generation %d on task %q: %w", issue, role, generation, task, err)
	case len(runs) == 0:
		return Run{}, false, nil
	case len(runs) > 1:
		return Run{}, false, fmt.Errorf("read the last run of %s's %s at generation %d: the %s has runs of two tasks (%s and %s), so name the task",
			issue, role, generation, role, runs[0].Ref.describe(), runs[1].Ref.describe())
	}
	return runs[0], true, nil
}

// RunOfClaim is the run of issue at generation, the issue's generation, that token runs, and true:
// its open run there, and where it runs none open there, its latest run there, whose start wrote
// the latest moment, a run whose start wrote none coming after every one that wrote one. It is the
// zero Run and false where token runs no run at generation. A fact a claim reports names the claim
// and not its run, and its task is the task of that run: a report while the run is open, and a late
// report, after the run's end, of the run that ended (its task's step moved on, or a stop ended
// it). A run of an earlier generation is no work of the issue as it stands, even one the store
// still holds open, so it neither hides the claim's run at generation nor stands for one where the
// claim ran none. A claim that runs two open runs at generation, a keyed agent of two tasks,
// answers the one whose start came last.
//
// A run token runs is one that names token (Run.Claim): a start runs its step on the claim the
// plan's agent of that step works under (StepRunClaim, PlaceAgents), a second agent of a
// role on its own numbered claim and a keyed agent of another role on that role's own claim, so
// the claim a run stores is the claim that reports it. A plan step's agent name is no claim: a
// keyed agent of the implementer named on a tester step runs that step on the tester's claim.
func (s *Postgres) RunOfClaim(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token) (Run, bool, error) {
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+` from step_starts
		where issue = $1 and generation = $3 and claim = $2
		order by run = 'open' desc, started_at desc nulls last, starts desc, task, kind, place limit 1`,
		issue, string(token), int64(generation)))
	if err != nil {
		return Run{}, false, fmt.Errorf("read the run of %s that %s runs: %w", issue, token, err)
	}
	return run, found, nil
}

// RunOfEntry resolves the run a claim's entry reports, even after that claim starts another run:
// the run of issue at generation that names token and role whose start raised entry, the latest
// start of such runs first. Entry numbers count per issue and role, so a keyed claim can hold the
// same entry in several roles.
func (s *Postgres) RunOfEntry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token, role claim.Role, entry int64) (Run, bool, error) {
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+` from step_starts
		where issue = $1 and generation = $3 and claim = $2 and role = $5 and entry = $4
		order by started_at desc nulls last, starts desc, task, kind, place limit 1`,
		issue, string(token), int64(generation), entry, string(role)))
	if err != nil {
		return Run{}, false, fmt.Errorf("read the run of %s at generation %d that %s reports at entry %d: %w", issue, generation, token, entry, err)
	}
	return run, found, nil
}

// Phase is the phase of the run's stored role and place, independent of later plan changes: the
// phase of that run's place on its task's line, read from the role the run stores (Run.Role,
// pods.RunPhase): retro at a retro, merging at a merge, and at a step the phase its role runs as
// (plan.RunsAs, as PhaseAt reads it on the task's Line): planning, implementing, testing,
// reviewing, accepting at the key owner's acceptance, and step at a step of a role the issue's plan
// defines. A run keeps the role it started as, so a run whose place a later version of the plan
// gave another role, or whose step it took off the task's line, is of the phase it ran as. It is
// "" and false for a run of a step no plan step named when the store's upgrade filled it (store
// migration 20261207052831), whose role is "". It is the shared rule of the phase a completion is
// of: the workflow's reportedRun, the completion route and the claimed record each read it on the
// run they resolved (RunOfClaim, RunOfEntry).
func (r Run) Phase() (phase.Phase, bool) { return pods.RunPhase(r.Ref.kind, r.Role) }

// StepStands says whether token runs an open run of issue at generation whose standing phase is at
// and whose task is not held or stopped. A run at a join stands at the lead step's phase while its
// own report remains untaken; another run's phase is the phase of its stored role (Run.Phase).
// A run with no plan rows has no task row to hold. It is the shared check of whether a delivery or
// a start queued for at, on generation, is still the work of its claim: the supervisor drops a
// delivery, and refuses a start's launch, that it answers false for (supervise.Deps.StepStands,
// the daemon's workflowRuntime.stepStands), and the outbox finishes a start row it answers false
// for without acting. It reads the runs and the task rows, never the copy of the issue's phase.
func (s *Postgres) StepStands(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token, at phase.Phase) (bool, error) {
	var stands bool
	if err := tx.QueryRow(ctx, string(stepStandsSQL), issue, int64(generation), string(token), string(at)).Scan(&stands); err != nil {
		return false, fmt.Errorf("read whether %s runs a step of %s at %s at generation %d: %w", token, issue, at, generation, err)
	}
	return stands, nil
}

// stepStandsSQL reads the same task/run fence that admission and the slot wait apply to queued
// starts (queuedStartStandsSQL), without a selected plan task for a claim's delivery.
var stepStandsSQL = builtSQL(`select ` + stepStandsFence("$1", "$2", "$3", "$4", ""))

// WaitsForItsSlot reports whether issue owes a worker a current start that waits for its admission
// slot while no slot of the issue stands (startWaitsForSlot, outboxInOrder's rule). The outbox
// holds such a start back until the slot comes, so a backstop must not wake the worker while the
// admission cap says the issue may not run.
//
// Only a start whose selected task and actual claim still have an open run at its phase and
// current generation counts (queuedStartStandsSQL), as admission's finishFencedStarts reads it
// (OwedStarts). A stale row stays in the outbox until admission finishes it, which a pause defers
// and a dead lane's lease delays; such a row brings no worker back and must not silence the
// backstop. This shared fence leaves the other refusals to their callers. The backstop's wake
// refuses a left issue or a lingering tree itself (the workflow's wakeReleased reads
// InWorkflowNotLingering), and a retired claim is never the released claim the backstop wakes.
func (s *Postgres) WaitsForItsSlot(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	var waits bool
	if err := tx.QueryRow(ctx, string(waitsForSlotSQL), issue).Scan(&waits); err != nil {
		return false, fmt.Errorf("read whether %s waits for its admission slot: %w", issue, err)
	}
	return waits, nil
}

var waitsForSlotSQL = builtSQL(`select exists (select 1 from outbox where issue = $1
	and outbox.kind = '` + string(OutboxKindSupervise) + `' and ` + startWaitsForSlot + `
	and ` + queuedStartStandsSQL("outbox") + `)`)

// queryRuns is every run query answers on args, each read by scanRun.
// Callers add their read's context only on failure.
func queryRuns(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]Run, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Run, error) { return scanRun(row) })
}

// MarkSignedOff records the obligation of task's acceptance place, in the sign-off's transaction,
// with at, the moment of the fact that applies the sign-off on the engine's clock: the moment the
// acceptance step's work, the sign-off, completed (SignOffsOf, step_sign_offs.signed_at). An
// obligation needs no run: an earlier release may have counted no start of that acceptance. Its
// own row keeps it without creating a run or changing any historical run. A sign-off the place
// already holds of the same generation keeps its first moment, so a replay of the sign-off moves
// no time; one of another generation takes at. It keeps its issue among the writes of ctx
// (noteIssueWrite), so the fact that applies the sign-off settles the issue (workflow's
// SettleFact), as every writer of an input of a run's end does.
func (s *Postgres) MarkSignedOff(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, at time.Time) error {
	if task.zero() {
		return fmt.Errorf("mark a sign-off: %w", errNoTask)
	}
	if _, err := tx.Exec(ctx, `insert into step_sign_offs (issue, task, kind, place, generation, unproved, signed_at)
		values ($1, $2, $3, $4, $5, null, $6)
		on conflict (issue, task, kind, place) do update set generation = excluded.generation, unproved = null,
			signed_at = case when step_sign_offs.generation = excluded.generation then step_sign_offs.signed_at
				else excluded.signed_at end`,
		task.issue, task.id, place.Kind, place.Position, int64(task.generation), at.UTC()); err != nil {
		return fmt.Errorf("mark the sign-off of %s %s/%s/%d: %w", task.issue, task.id, place.Kind, place.Position, err)
	}
	noteIssueWrite(ctx, task.issue)
	return nil
}

// SignOff is a sign-off issue's record holds (MarkSignedOff): the task and the acceptance place it
// is of, the generation it was made at, and the moment it was made.
type SignOff struct {
	Task       string
	Place      TaskPlace
	Generation uint64
	SignedAt   time.Time
}

// SignOffsOf is each sign-off the record holds of issue, whatever its generation and whether a
// backfill proved it (SignOffTaken.Unproved), in the order of task, kind and place: what the
// workflow core's adapter reads as the owner's acceptance completed.
func SignOffsOf(ctx context.Context, tx pgx.Tx, issue string) ([]SignOff, error) {
	rows, err := tx.Query(ctx, `select task, kind, place, generation, signed_at from step_sign_offs
		where issue = $1 order by task, kind, place`, issue)
	if err != nil {
		return nil, fmt.Errorf("read the sign-offs of %s: %w", issue, err)
	}
	signOffs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SignOff, error) {
		var (
			signOff    SignOff
			generation int64
		)
		err := row.Scan(&signOff.Task, &signOff.Place.Kind, &signOff.Place.Position, &generation, &signOff.SignedAt)
		signOff.Generation, signOff.SignedAt = uint64(generation), signOff.SignedAt.UTC()
		return signOff, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the sign-offs of %s: %w", issue, err)
	}
	return signOffs, nil
}

// SignOffTaken is what the move into merging found on the acceptance's place (TakeSignOff).
type SignOffTaken struct {
	// Owed is a sign-off of the move's generation: the merger's start it owes carries the mark.
	Owed bool
	// Unproved is the reason the records prove neither that an earlier release's sign-off of that
	// generation was still owed nor that a move into merging used it (store migration
	// 20261206053940_sign_off_wake), and "" for none. Such a start carries no mark.
	Unproved string
}

// TakeSignOff clears what place holds of a sign-off and answers what it held of generation. The
// read locks the row and the clear runs in the same statement, so two moves cannot both take it,
// and the caller's rollback leaves it. A sign-off of another generation is cleared and answers
// the zero SignOffTaken.
func (s *Postgres) TakeSignOff(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (SignOffTaken, error) {
	if task.zero() {
		return SignOffTaken{}, fmt.Errorf("take a sign-off: %w", errNoTask)
	}
	var (
		was      int64
		unproved *string
	)
	err := tx.QueryRow(ctx, `delete from step_sign_offs
		where issue = $1 and task = $2 and kind = $3 and place = $4 returning generation, unproved`,
		task.issue, task.id, place.Kind, place.Position).Scan(&was, &unproved)
	if errors.Is(err, pgx.ErrNoRows) {
		return SignOffTaken{}, nil
	}
	if err != nil {
		return SignOffTaken{}, fmt.Errorf("take the sign-off of %s %s/%s/%d: %w", task.issue, task.id, place.Kind, place.Position, err)
	}
	switch {
	case was != int64(task.generation):
		return SignOffTaken{}, nil
	case unproved != nil:
		return SignOffTaken{Unproved: *unproved}, nil
	}
	return SignOffTaken{Owed: true}, nil
}

// UnprovedSignOffs is how many issues of project stand at their generation on a sign-off the
// backfill could prove neither owed nor used (SignOffTaken.Unproved), and are not done: a finished
// issue's run owes no merger start.
func (s *Postgres) UnprovedSignOffs(ctx context.Context, tx pgx.Tx, project string) (int64, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return 0, err
	}
	var count int64
	if err := tx.QueryRow(ctx, `select count(*) from step_sign_offs s join issues i on i.key = s.issue
		where i.project = $1 and i.phase <> 'done' and s.unproved is not null
			and s.generation = i.generation`, project).Scan(&count); err != nil {
		return 0, fmt.Errorf("count the unproved sign-offs of %s: %w", project, err)
	}
	return count, nil
}

// OwnerTold is whom the owner-step of a step's run reached (MarkOwnerStepTold): the session the
// listener forwarded it to, and the launch generation of the owner's claim where that claim ran in
// that session when the outbox read it, 0 where it did not (the daemon's ownerToldMark). The zero
// OwnerTold reached nobody. Whether the owner's claim as it is ready now holds what the mark
// reached is the workflow's toldThisSession.
type OwnerTold struct {
	Launch  uint64
	Session string
}

// MarkOwnerStepTold records that the owner-step of the run step names reached told, for the
// publish the listener took (the daemon's ownerStepTold, which says what told names). It writes no
// end of that notice: the finish of its row writes that (MarkOwnerStepEnded). It writes only while
// that run is open, so a notice of a run that ended marks nothing. A published row is deleted, so
// this is the one record that a session holds the notice, which the owner's catch-up at a launch
// reads (workflow's claimReady, Run.OwnerTold).
func (s *Postgres) MarkOwnerStepTold(ctx context.Context, tx pgx.Tx, ref StepRef, told OwnerTold) error {
	if ref.zero() {
		return fmt.Errorf("record the owner-step of %s told: %w", ref.describe(), errNoRun)
	}
	if _, err := tx.Exec(ctx, `update step_starts set owner_told_launch = $7, owner_told_session = $8
		where `+runKey+` and run = 'open'`, ref.keyArgs(int64(told.Launch), storetext.Text(told.Session))...); err != nil {
		return fmt.Errorf("record the owner-step of %s told: %w", ref.describe(), err)
	}
	return nil
}

// MarkOwnerStepEnded records at as the moment the owner-step of the run step names ended: the
// outbox finished its row, told or not, and writes this in the transaction of that finish, where
// the finish's delete removed the row under the outbox's lease (the daemon's finishOwnerStep). It is
// bound to that run as MarkOwnerStepTold is: it writes only while that run is open, so the late end
// of a notice of an earlier run leaves the moment of the run open now as it is. The owner's
// silence runs from the latest of its last step, the run's start and this moment
// (Run.NoticeEndedAt), so a notice that reached no turn opens a silence of its own.
func (s *Postgres) MarkOwnerStepEnded(ctx context.Context, tx pgx.Tx, ref StepRef, at time.Time) error {
	if ref.zero() {
		return fmt.Errorf("record the end of the owner-step of %s: %w", ref.describe(), errNoRun)
	}
	if _, err := tx.Exec(ctx, `update step_starts set owner_notice_ended_at = $7
		where `+runKey+` and run = 'open'`, ref.keyArgs(at.UTC())...); err != nil {
		return fmt.Errorf("record the end of the owner-step of %s: %w", ref.describe(), err)
	}
	return nil
}

// ForgetOwnerStepTold clears whom the owner-step of the run step names reached (MarkOwnerStepTold),
// bound to that run as that write is, and leaves the moment its notice ended as it is: the
// workflow's forgetOwnerTold, at a failure of the owner's claim, so the next launch is told again.
func (s *Postgres) ForgetOwnerStepTold(ctx context.Context, tx pgx.Tx, ref StepRef) error {
	if ref.zero() {
		return fmt.Errorf("forget whom the owner-step of %s reached: %w", ref.describe(), errNoRun)
	}
	if _, err := tx.Exec(ctx, `update step_starts set owner_told_launch = 0, owner_told_session = ''
		where `+runKey+` and run = 'open'`, ref.keyArgs()...); err != nil {
		return fmt.Errorf("forget whom the owner-step of %s reached: %w", ref.describe(), err)
	}
	return nil
}

// StepEntry is one run of a step of an issue: the place it runs at and the count of starts of that
// place that began it (StepRef.Starts). The zero StepEntry is no run the record counts.
type StepEntry struct {
	Place  StepPlace
	Starts int64
}

// OpenStep is the run of a step of issue at generation, of task where task is not "", that has no
// end yet whose start wrote the latest moment, a run whose start wrote none coming after every one
// that wrote one. A start of a step is such a start: it first ends each run of the issue that is
// over (workflow's startStep), then writes the moment now. An issue can have several runs open at
// once, of several places and of several tasks, since the fact's settle ends each run when its own
// end rule holds (workflow's settleRuns), and each task of a plan runs its own step. A run the
// daemon's boot opened for a step that started under an earlier release (OpenUncountedStep) is open
// as any other, and is answered with the count it was opened at: 0 where the place had no run. It is
// the zero StepEntry where no run is open. An architect's request about the step a task stands in
// names the run its route read here, and the fact reads that run's task again at the same generation
// and refuses the request where another run of that task stands under the fact lock (sign_off,
// request_backward_move), so a start of another task's step between the two reads refuses nothing.
func (s *Postgres) OpenStep(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (StepEntry, error) {
	var entry StepEntry
	err := tx.QueryRow(ctx, `select task, kind, place, starts from step_starts
		where issue = $1 and generation = $2 and ($3 = '' or task = $3) and run = 'open'
		order by started_at desc nulls last, task, kind, place limit 1`, issue, int64(generation), task).
		Scan(&entry.Place.Task, &entry.Place.Kind, &entry.Place.Place, &entry.Starts)
	if errors.Is(err, pgx.ErrNoRows) {
		return StepEntry{}, nil
	}
	if err != nil {
		return StepEntry{}, fmt.Errorf("read the open step of %s at generation %d on task %q: %w", issue, generation, task, err)
	}
	return entry, nil
}

// EndRun is the end of the run ref names, in the transaction that writes that run's end, at
// endCommit, the commit the end names ("" for none). An open run it marks ended with that commit,
// and answers that run, marked, and true. It marks nothing otherwise, and answers false: the run's
// end was written already, since the settle of an earlier fact ended it, and the commit that end
// named stands. The update locks the row, so two transactions that end one run at one time end it
// once: the second finds no open run once the first commits.
func (s *Postgres) EndRun(ctx context.Context, tx pgx.Tx, ref StepRef, endCommit string) (Run, bool, error) {
	if ref.zero() {
		return Run{}, false, fmt.Errorf("end %s: %w", ref.describe(), errNoRun)
	}
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `update step_starts set run = 'ended', end_commit = $7 where `+runKey+` and run = 'open'
		returning `+string(runColumns), ref.keyArgs(endCommit)...))
	if err != nil {
		return Run{}, false, fmt.Errorf("end %s: %w", ref.describe(), err)
	}
	return run, found, nil
}

// OpenUncountedStep opens, at the daemon's boot, the run at place on issue that no start of this
// release counted, as a start opens a run (insertRun), with what start names: at the count 0 for a
// place with no run, a step that started under the release before this one deployed, and at the
// count after the latest run's where that run reads RunUncounted, a step an earlier release started
// after a rollback, which it marks ended first, so the record of the run that row counted keeps its
// own id. The run it opens stands for that one, so where start names no entry it keeps the entry
// that run holds when that run is of the task's generation, which the store's upgrade filled from
// the phases row that stands for its step (store migration 20261207052831): the entry the earlier
// release raised is the one its worker stands on. A run of an earlier generation holds no entry of
// the task's (that fill gave it 0), and a place with no run has no run to keep one from, so there
// the run takes the entry facts of that row, as that upgrade's fill takes them for a run of the
// task's generation it finds (legacyRowEntry): the release before raised its worker's entry on that
// row, and every reader of this release reads it from the run. An entry start names is the run's
// in every case. No start read the run's agent, so the run keeps no start totals, and no owner-step
// of it has reached anybody. The run's end is then the end of an open run (EndRun), under the id of that
// count, and the next start of the place counts one more. It queues nothing. It answers false, and
// writes nothing, where the place's latest run is open or ended: a start of this release counted
// that run, or a boot before this one opened it. A start that names no claim is refused, as
// StartRun refuses it. A zero task identity or a place with no kind is refused before any SQL.
func (s *Postgres) OpenUncountedStep(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, start RunStart) (bool, error) {
	describe := fmt.Sprintf("open the uncounted step of %s %s/%s/%d", task.issue, task.id, place.Kind, place.Position)
	if err := startRefusal(task, place, start); err != nil {
		return false, fmt.Errorf("%s: %w", describe, err)
	}
	latest := StepRef{task: task, kind: place.Kind, place: place.Position}
	var mark StepRun
	var generation int64
	var kept RunEntry
	err := tx.QueryRow(ctx, `select generation, starts, run, entry, entry_task, given_task, entry_from, entry_moved_back,
		given_pull_known, given_pull_repo, given_pull_number
		from step_starts where issue = $1 and task = $2 and kind = $3 and place = $4 order by starts desc limit 1 for update`,
		task.issue, task.id, place.Kind, place.Position).Scan(&generation, &latest.starts, &mark,
		&kept.Entry, &kept.Task, &kept.Given, &kept.From, &kept.MovedBack,
		&kept.GivenPull.Known, &kept.GivenPull.Repo, &kept.GivenPull.Number)
	starts := int64(0)
	readLegacyEntry := false
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		readLegacyEntry = start.Entry == (RunEntry{})
	case err != nil:
		return false, fmt.Errorf("%s: %w", describe, err)
	case mark != RunUncounted:
		return false, nil
	default:
		latest.task.generation = uint64(generation)
		if _, err := tx.Exec(ctx, `update step_starts set run = 'ended' where `+runKey, latest.keyArgs()...); err != nil {
			return false, fmt.Errorf("%s: end %s: %w", describe, latest.describe(), err)
		}
		starts = latest.starts + 1
		switch {
		case start.Entry != (RunEntry{}):
		case latest.task.generation == task.generation:
			start.Entry = kept
		default:
			readLegacyEntry = true
		}
	}
	if _, err := insertRun(ctx, tx, describe, task, place, starts, start, readLegacyEntry); err != nil {
		return false, err
	}
	return true, nil
}

// legacyRowEntry is the entry facts the release before this one raised for the step at place on
// issue, on the phases row it read the step's worker's entry from: the row of that step, of the
// role the new run records. A retro supplies its prepared label; other places use step_run_role.
// If there is no row for the step, read the role's row of no step, which stood for the step's row
// (RoleRowAt's rule at that release, Store.MovePhaseToStep); the zero RunEntry where that row holds
// no entry or there is no such row. It reads the columns store migration 20261207052831's fill
// copies onto each run of the current generation it finds, from the same row by the same rule, so a
// run the boot opens for a place with no run, or after an uncounted run of an earlier generation
// (OpenUncountedStep), holds what the release before's worker stood on. No write of this release
// changes a worker's entry columns (Postgres.PutPhase), so what it reads is what that release wrote.
func legacyRowEntry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, place StepPlace, retroRole string) (RunEntry, error) {
	var entry RunEntry
	err := tx.QueryRow(ctx, `select p.entry, p.entry_task, coalesce(p.entry_given_task, ''), coalesce(p.entry_from, ''), p.entry_moved_back
		from phases p
		where p.issue = $1 and p.role = coalesce(nullif($6::text, ''), step_run_role($1, $2, $3, $4, $5))
			and (p.step_task = $3 and p.step_place = $5 or p.step_task = '' and p.step_place = 0)
		order by p.step_task = '' limit 1`,
		issue, int64(generation), place.Task, place.Kind, place.Place, retroRole).Scan(&entry.Entry, &entry.Task, &entry.Given, &entry.From, &entry.MovedBack)
	if errors.Is(err, pgx.ErrNoRows) {
		return RunEntry{}, nil
	}
	if err != nil {
		return RunEntry{}, fmt.Errorf("read the entry the release before raised on the row of %s %s/%s/%d: %w",
			issue, place.Task, place.Kind, place.Place, err)
	}
	if entry.Entry <= 0 {
		return RunEntry{}, nil
	}
	return entry, nil
}

// scanOptionalRun maps a missing row to the zero run and false without adding caller context.
func scanOptionalRun(row pgx.Row) (Run, bool, error) {
	run, err := scanRun(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, err
	}
	return run, true, nil
}

// scanRun reads one row of runColumns.
func scanRun(row pgx.Row) (Run, error) {
	var run Run
	var generation, launch int64
	var repo *string
	var number *int
	var at, ended *time.Time
	var kept, totals, waiting []byte
	if err := row.Scan(&run.Ref.task.issue, &generation, &run.Ref.task.id, &run.Ref.kind, &run.Ref.place, &run.Ref.starts, &run.Claim,
		&run.Entry.Entry, &run.Entry.Task, &run.Entry.Given, &run.Entry.From, &run.Entry.MovedBack, &run.PlanArtifact, &run.PlanVersion,
		&run.Branch, &repo, &number, &at, &run.Mark, &kept, &totals, &run.StartCommit, &run.EndCommit, &launch, &run.OwnerTold.Session, &ended,
		&waiting, &run.Entry.GivenPull.Known, &run.Entry.GivenPull.Repo, &run.Entry.GivenPull.Number, &run.AuxiliaryRead, &run.Role); err != nil {
		return Run{}, err
	}
	run.Ref.task.generation = uint64(generation)
	run.OwnerTold.Launch = uint64(launch)
	if repo != nil && number != nil {
		run.PullRequest = &RunPullRequest{Repo: *repo, Number: *number}
	}
	if at != nil {
		run.StartedAt = at.UTC()
	}
	if ended != nil {
		run.NoticeEndedAt = ended.UTC()
	}
	if kept != nil {
		if err := json.Unmarshal(kept, &run.Kept); err != nil {
			return Run{}, fmt.Errorf("read the kept start of %s: %w", run.Ref.describe(), err)
		}
	}
	if totals != nil {
		run.StartTotals = new(StartTotals)
		if err := json.Unmarshal(totals, run.StartTotals); err != nil {
			return Run{}, fmt.Errorf("read the start totals of %s: %w", run.Ref.describe(), err)
		}
	}
	if waiting != nil {
		run.Wait = new(RunWait)
		if err := json.Unmarshal(waiting, run.Wait); err != nil {
			return Run{}, fmt.Errorf("read the declared wait of %s: %w", run.Ref.describe(), err)
		}
	}
	return run, nil
}
