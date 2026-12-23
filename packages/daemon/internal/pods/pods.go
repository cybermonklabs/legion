// Package pods holds what the daemon's two sides of an idle issue pod both name: the view of one
// pod the idle rule decides over, which the store fills and the workflow reads, and the
// vocabulary of a wake. It is a package of its own because those two sides are the store and the
// workflow, and neither may import the other.
package pods

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Wake kinds, the vocabulary of a recorded resume's kind: the eight ways a released pod comes
// back. WakeDelivery is a delivery the daemon already had for a role of the
// pod — a phase start, a task, a backward move, a notice, a phase-ended message, a merge forward's
// message, a production check's look, a slot resume; WakeChecks is a CI settlement on the head of
// the issue's pull request; WakeRoleMessage, WakeAgentMessage and WakeFollowedTopic are what only
// the Envoy listener sees, a message published to a role topic of the pod, one sent to the agent
// subject of a released session and one published on a topic a released session follows;
// WakeBackstop is the stored backstop a release armed; WakePause is the launch a project's pause
// owed a role it stopped, held until the resume (store's PodRecords.TakePodWake); WakeWaitTime is
// the time of a worker's declared wait coming due (workflow's waitDue), whose start carries the
// wait's id (record.SuperviseRequest.WaitID).
//
// They are records rather than the rule's own, because the rule that names a wake (workflow) and
// the store that files it under this word are different packages, and one vocabulary is what
// keeps a wake's resume row and the task it writes saying the same thing.
const (
	WakeDelivery      = "delivery"
	WakeChecks        = "checks"
	WakeRoleMessage   = "role_message"
	WakeAgentMessage  = "agent_message"
	WakeFollowedTopic = "followed_topic"
	WakeBackstop      = "backstop"
	WakePause         = "pause"
	WakeWaitTime      = "wait_time"
)

// RetroWakeWindow is how long after the last retro Legion ran after a close in a tree ended the
// architect of the tree's root still takes the wake of a retro's finding (record.SuperviseRequest.
// RetroWake): the hour the Envoy listener keeps a role message that no live session holds, which is
// roleKeepWindow in packages/envoy/cmd/listener/role_keep.go. That is the listener's main package,
// which nothing imports, so the value is written again here, and it moves with that one. A retro's
// agent publishes its finding to the root architect's role topic and reports a moment later, and
// its report can end the tree's last open retro before the listener's report of the message has
// woken anyone; the message waits for its reader that long, and so does the wake that brings the
// architect back to read it.
const RetroWakeWindow = time.Hour

// builtSQL holds SQL built once at init. The linker's -X cannot set a variable of this defined
// string type (the link fails), so no build flag can change these texts.
type builtSQL string

// retroWakeInterval is RetroWakeWindow as a PostgreSQL interval, built once at init.
var retroWakeInterval = builtSQL(secondsInterval(RetroWakeWindow))

// secondsInterval writes d in seconds as a PostgreSQL interval.
func secondsInterval(d time.Duration) string {
	return "interval '" + strconv.FormatInt(int64(d/time.Second), 10) + " seconds'"
}

// RetroWakeHoldsSQL is the predicate of a tree whose root's architect takes the wake of a retro's
// finding, over root, an SQL expression of the tree root's key, and now, one of the moment it is
// read at: a retro after the close of an issue of the tree is open (run_retros: opened, not ended),
// or one ended no earlier than RetroWakeWindow before now. It holds in a tree past its linger too:
// the end of such a tree's last retro leaves its close until that hour has passed (the workflow's
// closeTreeAfterRetros), so the architect a finding wakes there runs in the lifecycle the retro
// ran in, and the close that comes due then stops it again.
//
// It is the one statement of that rule, and every reader of it embeds this text: the record's read
// (record.Postgres.TreeTakesRetroWake), which the workflow's wake of a root architect, the outbox's
// fence of that wake's start and the send of its task each make, and the store's pod gate, which
// holds the root's pod for the architect so woken (store's retroHoldsPod). The store reads now as
// its own clock (now()); the record's read is given the caller's.
func RetroWakeHoldsSQL(root, now string) string {
	return `exists (select 1 from run_retros rw where rw.tree = ` + root + ` and rw.opened_at is not null
		and (rw.ended_at is null or rw.ended_at >= ` + now + ` - ` + string(retroWakeInterval) + `))`
}

// IdleClaim is one claim of an issue's pod as the idle rule reads it. Every field comes from the
// store and none from a live machine: the claims table, but for the four of its role's record
// (RowEntry, RowCompleted, MergeForwardHeld, MergedInMerging). The activity columns are written
// by the session's activity route alone and are deliberately absent from the claim insert's
// conflict update, so a machine's in-memory claim shows their zero values until the claim is
// read again.
type IdleClaim struct {
	// Token is the claim's token, which names its agent. The rule reads it to tell the worker of a
	// step, as record.FillIdleClaims reads its stored run, from another claim of that role.
	Token claim.Token
	Role  claim.Role
	// WorkTask, WorkRole and WorkPhase identify the work of this claim's open stored run. They
	// are projections for the pod rules, not stored identities or another worker resolver.
	WorkTask       string
	WorkRole       claim.Role
	WorkPhase      phase.Phase
	State          supervise.ClaimState
	PluginContract int
	// HasProcess is whether the claim's row still records a locator, the process its role was
	// last launched as. It is read beside the state because the two can disagree: a claim the
	// supervisor has already marked failed, retired or suspended whose locator is still there is
	// one the teardown's own fence refuses (claimMayRun in internal/store/claims.go, read through
	// issueStopFences in internal/store/issue_suspend.go, which waits rather than acts while any
	// claim of the issue may still hold a process). A rule that could not see it would mark a
	// release whose teardown waits for a process nothing is going to stop, so the pod would stay
	// and the mark would stand.
	HasProcess bool
	// SuspendedBy is the source recorded on the claim's suspension (supervise.Claim.SuspendedBy),
	// "" for a claim that is not suspended: who stopped this role — the operator, the project's
	// controller, the workflow's own close, an idle release. The rule reads it to tell the
	// suspensions no daemon rule may undo, the operator's and the controller's, from every other
	// (IdleClaim.SuspensionHolds).
	SuspendedBy supervise.SuspendSource
	// ServingGeneration and ServingEntry are the run and the phase entry the claim serves, read at
	// the issue's run and phase by the one reading every reader of what a claim owes takes
	// (supervise.Claim.ServingAt, through ReadServing, which the store applies to the claim it
	// reads: store's readIdleView). The run tells a phase worker of the issue's current run from
	// one left over by an older one, and a fresh claim whose first task of the run is not yet
	// delivered serves that task's run and entry. Each is 0 for a claim that serves none.
	ServingGeneration uint64
	ServingEntry      int64
	// RowEntry and RowCompleted are read from the claim's run (record.FillIdleClaims): the run it
	// runs at the issue's generation, else its run whose start came last. They are the entry that
	// run's start raised (record.Run.Entry) and whether the phases row of that run's step records
	// the completion (record.PhaseRow.Completed); an architect's are its phases row's
	// (record.ArchitectRow). They are 0 and false where the claim ran no run.
	RowEntry     int64
	RowCompleted bool
	// WaitStanding is read from this claim's stored run, never written on the claim.
	WaitStanding bool
	// MergeForwardHeld is whether a merge forward of the issue's pull request holds the claim's
	// role at the phase the issue stands in (record.MergeForwardHolds).
	MergeForwardHeld bool
	// MergedInMerging is whether the issue stands in merging with its pull request merged
	// (record.MergedInMerging), which finishes merging. It is the issue's and the same on every
	// claim of the pod.
	//
	// It, MergeForwardHeld, RowEntry and RowCompleted are the record's, read in the view's own
	// transaction (record.FillIdleClaims). With ServingGeneration and ServingEntry they are what the
	// reminder hold asks of a claim that works the open phase: whether it owes that phase
	// (record.PhaseOwed, workflow's IdleRelease).
	MergedInMerging bool
	// LastStartRow is the newest start row the outbox ran against the claim. The release records
	// the highest of the pod's as its mark's started_row, which is what tells a start queued
	// before the boundary and already run from one of the release's own rows.
	LastStartRow int64
	// LastTurnAt is the newest moment a turn of this claim is known to have been under way: the
	// latest of its pending delivery's send acknowledgement and the confirmation of the turn that
	// send started, zero for a claim holding no delivery. A session's report counts only when it
	// was read at or after it (claim.ReadSessionWork).
	LastTurnAt time.Time
	// LastTurnStart is the newest turn the claim's agent started, as the daemon recorded it when
	// the turn's start moved the claim to working (claims.last_turn_start, supervise.Claim's
	// LastTurnStart), and zero for a claim that recorded none. A turn is what can change the
	// workspace, so a turn that started after the idle release declined the pod ends that decline
	// (IdleDecline.Stands).
	LastTurnStart time.Time
	// ActivityAt, ActivityBackground, ActivityKinds and ActivityNextReminderAt are the last
	// activity report of the process the claim runs now (POST /legion/v1/claims/activity): when
	// it read what it was doing, whether it found background work of its own running, what kinds
	// it named, and when the phase reminder armed in it is due. ActivityAt is zero for a session
	// that has reported none, and for a claim whose only report an earlier process of it made:
	// the launch that replaced that process cleared the four columns (store's putClaim clears
	// them on every write that moves the claim's generation). So the release holds no pod on
	// background work a pod replacement killed, or on a reminder that died with the process
	// that armed it.
	ActivityAt             time.Time
	ActivityBackground     bool
	ActivityKinds          []string
	ActivityNextReminderAt time.Time
	// UpdateRound is the update round the claim is in, "" when none is open: the pod round every
	// claim of a drifted pod shares, or the claim's own plugin round (supervise.Claim.UpdateRound,
	// read with supervise.IsPodRound as Claim.InPodRound() reads it).
	UpdateRound string
	// UpdatedAt is when the claim's row was last written: every state the machine persisted and
	// every activity report. The newest UpdatedAt of a pod's claims is when the pod last did
	// anything the daemon recorded, which is what the idle period is measured from.
	UpdatedAt time.Time
}

// ReadServing sets c's ServingGeneration and ServingEntry to what of, the claim c is read from,
// serves for a role while its issue stands at run generation in phase at (supervise.Claim.ServingAt):
// the role of the run the claim works (WorkRole) where it works one, else its own role.
// The store's idle view reads them so (store's readIdleView), for the reminder hold (workflow's
// IdleRelease), and so does the backstop of a released or pause-stopped worker (internal/daemon's
// getsBackstop).
func (c *IdleClaim) ReadServing(of supervise.Claim, generation uint64, at phase.Phase) {
	role := c.Role
	if c.WorkTask != "" {
		role = c.WorkRole
	}
	c.ServingGeneration, c.ServingEntry = of.ServingAt(generation, at, role)
}

// Live is whether the claim still holds its place in the pod: a failed, retired or already
// suspended claim stays as it is and holds no pod.
func (c IdleClaim) Live() bool {
	switch c.State {
	case supervise.StateFailed, supervise.StateRetired, supervise.StateSuspended:
		return false
	}
	return true
}

// SuspensionHolds is whether a suspension that holds is over this claim's agent: the operator's
// own or the project's controller's, the suspensions no daemon rule undoes, which only a resume
// ends (supervise.SuspendSource.Holds). The hold it decides keeps the name it had before the
// controller's suspension, which holds the pod for the same reason
// (workflow.IdleHoldUnownedSuspensionHolds), since release records carry that hold's key.
//
// The expression is written here rather than called on supervise.Claim because there is no such
// method on supervise.Claim to call: Claim.RuleHolds and Claim.RuleMayResume are where it lives
// today, and neither takes the shape this view needs. RuleHolds's other arm — such a suspension
// held for its agent's turn — is about a claim that is still live, and a live claim
// holds the pod through the rule's own live-claim conjunct, so repeating it here would say
// nothing the rule does not already read. The view carries the two columns and not a
// supervise.Claim (IdleClaim), so the predicate is the view's.
func (c IdleClaim) SuspensionHolds() bool {
	return c.State == supervise.StateSuspended && c.SuspendedBy.Holds()
}

// IdleRoot is the tree root of the issue the idle rule is deciding, read with it.
type IdleRoot struct {
	Phase       phase.Phase
	Status      string
	Generation  uint64
	LingerUntil *time.Time
	// AwaitingPerson is whether the root waits on a person (phase awaiting_person) and Answered
	// whether that person has answered, which leaves the root waiting only for the admission pass
	// that resumes it and restores its row without a free-capacity check.
	AwaitingPerson bool
	Answered       bool
}

// PodWaitingStart is one start that waits for the issue's pod (StartWaitsForPodSQL), as the idle
// view reads it: Role is the role of its step, and Slot the slot its claim runs in
// (claim.Token.Slot), the role's own where its row names no claim. Two agents of one role
// (`implementer-2`, `implementer-3`) are two starts.
type PodWaitingStart struct {
	Role claim.Role
	Slot claim.Agent
}

// StartWaitsForPodPrefix begins the last error the outbox writes to a start row that waits
// because the issue's pod was built before its plan named the role (the outbox's
// roleWaitsForItsPod), and operators read it there. Every daemon reader of the wait tests the
// row's awaits_pod_since column (StartWaitsForPodSQL), never this text.
const StartWaitsForPodPrefix = "the start waits for its issue's pod: "

// StartWaitsForPodSQL is the predicate of a start that waits for the issue's pod, built before the
// deployment defined its role (StartWaitsForPodPrefix), over row, an SQL name of the outbox row: a
// supervise start whose awaits_pod_since is set. record.Store.RetryOutbox sets that column when a
// try of the row ends in a wait for the pod (runtime.ErrAwaitsPodUpdate) and clears it at every
// other end of a try, and every write that resets the row's attempt clears it too, so the column
// alone says the row waits so, from when.
//
// It is the one statement of that rule, and every reader of it embeds this text: the store's idle
// view, for its Waiting and its WaitingStarts, and the release's boundary and teardown
// (store's idleWaitingRow), and the record's read the served state's startWaitsForPod takes
// (record.Postgres.StartsWaitingForPodSince). It lives here because store and record import neither
// each other, and both import this package.
func StartWaitsForPodSQL(row string) string {
	return `(` + row + `.kind = 'supervise' and ` + row + `.payload->>'op' = 'start' and ` + row + `.awaits_pod_since is not null)`
}

// FirstAdmissionWaitSQL is the shared predicate over an outbox row named outbox for a real
// taskless accepting-role resume that still awaits first admission. startMidPhaseMembers writes
// these resumes with the tree's current re-admission identity. Their shape cannot carry
// needsSlot, which requires a worker task; they wait for the canonical run permit instead.
// Admission grants that permit with the counted row, or without a row under a slotless rule.
// A resume names the accepting phase only where its claim runs the member's open acceptance
// (admit's standingRunPhase); every other role's resume names none, since a start that names a
// phase is held to that run (record.Store.StepStands). So the row's phase is accepting or empty,
// and the member's own phase, read from its record, is what says it stands in accepting.
//
// Only a current, in-workflow resume of the current tree run waits here, and only while the
// tree's lifecycle is open under the workflow (treelifecycle.Lifecycle.OpenUnderWorkflow, keyed
// by claim.ProjectToken of the root's Dispatch project). Old generations, phases, re-admissions,
// closed issues and absent, operator-owned or cleanup-reserved lifecycles remain runnable so the
// ordinary outbox fences can drain them. The owed-start read, outbox claimability and
// idle/backstop readers all embed this predicate. outOfWorkflowParam names the bound text array
// of statuses that take an issue out of the workflow (record.OutOfWorkflowStatuses).
func FirstAdmissionWaitSQL(outOfWorkflowParam string) string {
	return `outbox.kind = 'supervise' and coalesce(outbox.payload->>'op', '') = 'start'
	and coalesce(outbox.payload->>'phase', '') in ('', 'accepting')
	and coalesce(outbox.payload->>'task', '') = '' and coalesce(outbox.payload->>'news', '') <> 'true'
	and exists (select 1 from issues admission_issue join issues admission_root on admission_root.key = admission_issue.tree
		where admission_issue.key = outbox.issue and admission_issue.phase = 'accepting'
			and admission_issue.generation = coalesce((outbox.payload->>'generation')::bigint, 0)
			and admission_issue.status <> all(` + outOfWorkflowParam + `::text[])
			and admission_issue.run_permit_generation is distinct from admission_issue.generation
			and admission_root.tree = admission_root.key and admission_root.readmitted_generation > 0
			and admission_root.phase <> 'done' and admission_root.status <> all(` + outOfWorkflowParam + `::text[])
			and admission_root.linger_until is null
			and admission_root.readmitted_generation = admission_root.generation
			and admission_root.tree_generation = admission_root.generation and not admission_root.members_owed
			and outbox.payload->'readmission'->>'issue' = admission_root.key
			and coalesce((outbox.payload->'readmission'->>'seq')::bigint, 0) = admission_root.readmitted_seq
			and exists (select 1 from tree_lifecycles admission_lifecycle
				where admission_lifecycle.project = regexp_replace(lower(admission_root.project), '[^a-z0-9]', '', 'g')
					and admission_lifecycle.tree = admission_root.key
					and admission_lifecycle.authority = 'workflow' and not admission_lifecycle.cleanup_started))`
}

// RunPhase is the phase of a run's stored kind and role, independent of later plan changes.
// A run no plan step named has no phase. Both the record's Run.Phase and its SQL fence of a run's
// phase (record's stepRolePhasesSQL) use this mapping.
func RunPhase(kind string, role claim.Role) (phase.Phase, bool) {
	switch kind {
	case "retro":
		return phase.Retro, true
	case "merge":
		return phase.Merging, true
	case "step":
		switch role {
		case "":
			return "", false
		case claim.RoleArchitect:
			return phase.Accepting, true
		}
		return plan.RunsAs(string(role)), true
	}
	return "", false
}

// legionStepRoles is Legion's own roles of a step, as an SQL list of literals
// built once at init (builtSQL). Each runs as a phase of its own (plan.RunsAs),
// and a step of any other role runs as step. Each name matches the role grammar,
// so none needs an escape.
var legionStepRoles = builtSQL("'" + strings.Join([]string{string(claim.RolePlanner), string(claim.RoleImplementer),
	string(claim.RoleTester), string(claim.RoleReviewer), "acceptance"}, "', '") + "'")

// StepRoleSQL is the role of the step an issue stands at, over key and generation, SQL
// expressions of the issue's key and of its run's generation: the role of the plan_steps row at
// the place of a task of the run whose place is a step that runs as step (plan_tasks.running_kind
// 'step', its role none of Legion's own roles of a step, legionStepRoles), the first in task id
// order that runs or is held there (a held task stands at its place as the running task of a held
// issue does) and whose start was delivered, else the first that is stopped there, since a stopped
// task keeps its place; and the empty string where the run has no plan rows or no such task
// stands at such a step: no act yet (a task that has not started, or that stopped before its first
// step), a step of one of Legion's own roles, which runs as that role's phase, its retro or its
// merge. So an issue at step records the role of the step of its own scope, the first running
// step at step as the issue's running steps name it (record.Issue.WorkerAt), and never the role
// of another task's step at a phase of Legion's own, which can come before it in task id order. A
// step that waits for its agent (plan_tasks.step_wait) is left out, as the issue's running steps
// leave it out (RunningColumn): nothing of it has started, and the role the state route serves is
// the role of the first running step at step, so a role read from a step that waits would be one
// the route never served. The subquery finds one row at most whatever the plan's count of tasks.
//
// It is the one statement of that rule, and its one reader embeds this text: the value each write
// of an issue records in issues.observed_step_role (record.Postgres.PutIssue). The issue's own
// record reads that stored value back (record.Issue.ObservedStepRole), the step role the state
// route serves and the state events compare, and computes none; its running steps and the idle
// view read each running step of the issue (RunningColumn). No statement of the store judges a
// queued start by it: whether a start is the work of the step the task stands at is
// record.Issue.HoldsQueued's one statement to say, which the workflow asks of the starts
// store.PodRecords.SlotWaitingStarts reads.
func StepRoleSQL(key, generation string) string {
	return `coalesce((select s.role from plan_tasks t join plan_steps s on s.issue = t.issue and s.generation = t.generation
		and s.task = t.task and s.position = t.position
		where t.issue = ` + key + ` and t.generation = ` + generation + ` and t.running_kind = 'step' and s.role not in (` + string(legionStepRoles) + `)
		and (t.state in ('running', 'held') and t.step_wait = '' or t.state = 'stopped') order by t.state = 'stopped', t.task limit 1), '')`
}

// RunningRow is one step of an issue's plan rows as the read of its steps gives it (RunningColumn,
// StoppedColumn, ActsColumn, AgentWaitersColumn): the task, whether it is held (record.TaskHeld),
// the place it stands at (record.TaskPlace's Kind and Position), and a plan step of the task: the
// step at the place for a step, each step the plan joins to it (record.PlanStep.Together) whose
// report the join has not taken (plan_tasks.join_reported), each in a row of its own, and for a
// retro and a merge the task's last step of the type implementation, which runs its retro. That
// step's agent works a step and a retro. A merge is the merger's own, which no plan step names, and
// its row carries the step for the one read of a merge as the retro: a parent held for its children
// before both, which stands at its retro on every line (record.RunningOf). Role, Key, Agent and At
// are that step's role, agent key, agent name and place (record.PlanStep's Role, AgentKey, Agent and
// Position), and OfAnotherRole whether that step is of another role than its agent's own
// (OfAnotherRoleSQL, record.PlanStep.OfAnotherRole), each empty, zero or false where the task has
// no such step: a retro or a merge of a task with no step of the type implementation. Lead is the
// role of the step at the task's place, the first step of a join, whose phase each step of the join
// stands at; Role itself for a step joined to none, and empty for a retro and a merge. It holds the
// rows as the store keeps them and decides nothing: record.RunningOf reads the steps from them.
type RunningRow struct {
	Task          string `json:"task"`
	Held          bool   `json:"held"`
	Kind          string `json:"kind"`
	Position      int    `json:"position"`
	Role          string `json:"role"`
	Key           string `json:"key"`
	Agent         string `json:"agent"`
	At            int    `json:"at"`
	OfAnotherRole bool   `json:"of_another_role"`
	Lead          string `json:"lead"`
	// AgentWaitEffect is plan_tasks.agent_wait_effect: positive where the workflow core owns the
	// task's wait for its agent (the id of its await-agent effect), zero for a legacy wait or none.
	AgentWaitEffect int64 `json:"agent_wait_effect"`
}

// RunningColumn is the one read of an issue's running steps from its plan rows: an SQL expression
// over key and generation, the SQL of the issue's key and run generation. record's issueColumns
// reads it with every issue, and the idle view and an update round's keep read it with the
// issue's pod (store.readIdleView, PodKeepOf): the store and record
// import neither each other, and both import this package. It is NULL where the run has no plan
// rows (issue_plans holds none at its generation), and otherwise a JSON array of one RunningRow
// for each step of each task of the run in the state running or held whose step does not wait
// (plan_tasks.step_wait is empty: no wait for its join, its agent or its attestation, which says
// nothing of whether its start was delivered; a start the workflow core owes and has not delivered
// yet is read), standing at a step its plan rows hold, at its retro or at its merge, in task id
// order and then in place order: at a step, the step at the task's place and each step the plan
// joins to it, those whose report the join has taken left out (plan_tasks.join_reported). The task
// id order is byte order (COLLATE "C"), whatever the database's collation, the order of the
// workflow core's copy, whose running agents the loader reads from this (the copy's
// RunningSnapshot). A held task stands at its place as the running task of a held issue does, and
// its row says it is held. A step that waits for its agent is in no row, and neither is a task at
// no act, waiting, stopped, done or left, or a task whose every step at its place has reported.
// DecodeRunning reads it.
func RunningColumn(key, generation string) string {
	return stepsColumn(key, generation, `t.state in ('running', 'held') and t.step_wait = ''`, `t.task collate "C"`)
}

// JoinedReviewColumn is the read of the tasks of an issue's run that stand at a join holding a
// step of the role reviewer: an SQL expression over key and generation, as RunningColumn is, which
// record's issueColumns reads with every issue (record.Issue.JoinedReviewTasks). It is the id of
// each task in the state running or held that stands at a step the plan joins a later step to
// (plan_steps.together), where that step or one joined to it is the reviewer's, in task id order,
// and NULL where there is none. It says where the task stands, whether the reviewer's step runs,
// waits for its agent (plan_tasks.step_wait) or has reported (plan_tasks.join_reported):
// RunningColumn holds the step in the first case alone. It does not say the round is open there:
// record.Issue.ReviewRoundOpen decides that, so a held task is listed while its round is closed;
// ReviewRoundStands still counts the round as standing there.
//
// It reads the tasks only where the run stores a join: a plan_steps row at the key and generation
// marked together. A run with none answers NULL without that read, as the read itself would
// answer, so the guard changes no answer. Over a list of issues PostgreSQL runs the guard as one
// hashed subplan, a single scan of plan_steps, as it runs stepsColumn's guard on issue_plans, so
// the read of the tasks and its probes of plan_steps run for the runs that join alone, not once
// for every issue of the list.
func JoinedReviewColumn(key, generation string) string {
	return `case when exists (select 1 from plan_steps p where p.issue = ` + key + ` and p.generation = ` + generation + ` and p.together) then ` +
		`(select array_agg(t.task order by t.task) from plan_tasks t ` +
		`where t.issue = ` + key + ` and t.generation = ` + generation + ` and t.state in ('running', 'held') and t.running_kind = 'step' ` +
		`and exists (select 1 from plan_steps j where j.issue = t.issue and j.generation = t.generation and j.task = t.task ` +
		`and j.position = t.position + 1 and j.together) ` +
		`and exists (select 1 from plan_steps s where s.issue = t.issue and s.generation = t.generation and s.task = t.task ` +
		`and s.role = 'reviewer' and ` + joinedToPlaceSQL + `)) end`
}

// joinedToPlaceSQL holds for s, a step of the task of t, that stands at the task's place or is
// joined to the step there: every step after that place up to s runs together with the step before
// it (plan_steps.together). stepsColumn reads each step of a join by it and JoinedReviewColumn
// finds the reviewer's step among the same steps, so the two reads cannot disagree on which steps
// a join holds. Each read keeps its own filter of whether such a step runs, waits or has reported.
const joinedToPlaceSQL = `(s.position >= t.position and not exists (select 1 from plan_steps g where g.issue = t.issue ` +
	`and g.generation = t.generation and g.task = t.task and g.position > t.position and g.position <= s.position and not g.together))`

// StoppedColumn is RunningColumn's read of the tasks of the run in the state stopped instead:
// the step each stands at, which its stop ended (record.StoppedStep).
func StoppedColumn(key, generation string) string {
	return stepsColumn(key, generation, `t.state = 'stopped'`, `t.task`)
}

// ActsColumn is RunningColumn's read of every task of the run that stands at an act, whatever its
// state and its wait: a step that waits and a stopped one among them (record's TaskActsOf).
func ActsColumn(key, generation string) string {
	return stepsColumn(key, generation, `true`, `t.task`)
}

// AgentWaitersColumn is RunningColumn's read of the tasks of the run in the state running whose
// step waits for its agent (plan_tasks.step_wait is agent) instead, the step that has waited
// longest first: by the moment its wait began (plan_tasks.step_wait_since), then by task id
// (record's AgentWaiters and IssuesWithAgentWaiters).
func AgentWaitersColumn(key, generation string) string {
	return stepsColumn(key, generation, `t.state = 'running' and t.step_wait = 'agent'`, `t.step_wait_since, t.task`)
}

// stepsColumn is the read RunningColumn, StoppedColumn, ActsColumn and AgentWaitersColumn make, of
// the tasks the SQL condition which names, over their alias t, in the SQL order order names and then
// by the place of each step. A step joins the step at the task's place where every step after that
// place up to it runs together with the step before it (plan_steps.together), and the step of a
// retro and of a merge is the task's last of the type implementation.
// Pick the steps before resolving their distinct named agents, so sharing an agent across tasks
// reads its claim once. Join those materialized roles as a set, not a per-step subquery.
// The parenthesized groups keep each concatenation chain short, so the claims walk reads every
// statement that embeds this text within its depth (internal/textcheck/claimwalk's maxDepth, 64).
func stepsColumn(key, generation, which, order string) string {
	return (`case when exists (select 1 from issue_plans p where p.issue = ` + key + ` and p.generation = ` + generation + `) then ` +
		`coalesce((with task_steps as materialized (`) +
		(`select t.issue, t.generation, t.task, t.state, t.running_kind, t.position, t.step_wait_since, t.agent_wait_effect,
			a.role, a.agent_key, a.agent, a.position as at,
			case when t.running_kind = 'step' then coalesce((select l.role from plan_steps l
			where l.issue = t.issue and l.generation = t.generation and l.task = t.task and l.position = t.position), '') else '' end as lead
			from plan_tasks t left join lateral (select s.role, s.agent_key, s.agent, s.position from plan_steps s
			where s.issue = t.issue and s.generation = t.generation and s.task = t.task
			and (t.running_kind = 'step' and ` + joinedToPlaceSQL + ` and not s.position = any(t.join_reported)
			or t.running_kind in ('retro', 'merge') and s.type = 'implementation' `) +
		(`and not exists (select 1 from plan_steps r where r.issue = t.issue and r.generation = t.generation and r.task = t.task
			and r.type = 'implementation' and r.position > s.position))) a on true
			where t.issue = ` + key + ` and t.generation = ` + generation + ` and ` + which +
			` and (t.running_kind in ('retro', 'merge') or t.running_kind = 'step' and a.role is not null)),
			` + AgentRolesCTE("task_steps") + ` `) +
		(`select json_agg(json_build_object('task', t.task, 'held', t.state = 'held', 'kind', t.running_kind,
			'position', t.position, 'role', coalesce(t.role, ''), 'key', coalesce(t.agent_key, ''), 'agent', coalesce(t.agent, ''),
			'at', coalesce(t.at, 0), 'lead', t.lead, 'agent_wait_effect', t.agent_wait_effect, 'of_another_role', coalesce(` + OfAnotherRoleSQL("t") +
			`, false)) order by ` + order + `, t.at)
			from task_steps t ` + AgentRoleJoinSQL("t") + `), '[]') end`)
}

// ClaimNameReserved says whether name is another built-in role's canonical claim identity.
// The exact name matters, not its prefix or the spelling of a numbered agent.
func ClaimNameReserved(name claim.Agent, role claim.Role) bool {
	if name == "" || name == claim.Agent(role) {
		return false
	}
	return slices.Contains(claim.Roles, claim.Role(name))
}

// AgentRoleSQL is the own role of a named agent identified by issue, generation and agent.
// Its claim's recorded role decides after that claim exists. Before then, its first step in the
// current plan supplies the role, by task id byte for byte (collate "C") and then place: the one
// order record.NameAgents names new agents in. AgentRolesSQL applies this expression only after
// deduplicating the agents a read needs. A stored run's worker remains its own recorded claim,
// independent of later plan changes.
// The parenthesized groups here and in AgentRolesSQL, AgentRoleJoinSQL and OfAnotherRoleSQL keep
// each concatenation chain short, so the claims walk reads every statement that embeds them within
// its depth (internal/textcheck/claimwalk's maxDepth, 64).
func AgentRoleSQL(step string) string {
	token := (`'legion-' || (select regexp_replace(lower(agent_issue.project), '[^a-z0-9]', '', 'g') from issues agent_issue ` +
		`where agent_issue.key = ` + step + `.issue) || '-' || lower(` + step + `.issue) || '-' || `) + step + `.agent`
	return (`coalesce((select nullif(agent_claim.role, '') from claims agent_claim where agent_claim.token = ` + token + `), `) +
		(`(select agent_step.role from plan_steps agent_step where agent_step.issue = ` + step + `.issue ` +
			`and agent_step.generation = ` + step + `.generation and agent_step.agent = ` + step + `.agent ` +
			`and agent_step.agent_key <> 'owner' order by agent_step.task collate "C", agent_step.position limit 1))`)
}

// AgentRolesSQL reads one own role for each distinct named agent of the bounded steps relation.
// AgentRolesCTE materializes it before a join to the steps, so a claim's token is probed once even
// when several steps share the name. Owner and unnamed migrated steps name no agent.
func AgentRolesSQL(steps string) string {
	return (`select agent.issue, agent.generation, agent.agent, ` + AgentRoleSQL("agent") + ` as role `) +
		(`from (select distinct issue, generation, agent from ` + steps + ` where agent <> '' and agent_key <> 'owner') agent`)
}

// AgentRolesCTE declares agent_roles, the materialized AgentRolesSQL of the bounded steps
// relation, for a statement that joins it to each of those steps by AgentRoleJoinSQL.
func AgentRolesCTE(steps string) string {
	return `agent_roles as materialized (` + AgentRolesSQL(steps) + `)`
}

// AgentRoleJoinSQL joins the plan step alias step to its agent's row of agent_roles
// (AgentRolesCTE) as agent_role, by issue, generation and agent. That relation holds one row for
// each distinct named agent, so the join repeats no step; OfAnotherRoleSQL reads its role.
func AgentRoleJoinSQL(step string) string {
	return (`left join agent_roles agent_role on agent_role.issue = ` + step + `.issue`) +
		(` and agent_role.generation = ` + step + `.generation and agent_role.agent = ` + step + `.agent`)
}

// OfAnotherRoleSQL compares the plan step alias step with its agent's own role, agent_role.role,
// which AgentRoleJoinSQL joins. Owner and unnamed migrated steps have no named issue agent. After
// a run starts, readers take the worker from that run's stored claim.
func OfAnotherRoleSQL(step string) string {
	return (`(` + step + `.agent <> '' and ` + step + `.agent_key <> 'owner' and `) +
		(step + `.role <> agent_role.role)`)
}

// DecodeRunning reads what RunningColumn, StoppedColumn and ActsColumn answer: planned is false
// for NULL, a run with no plan rows, and rows is the array otherwise, in its order.
func DecodeRunning(raw []byte) (rows []RunningRow, planned bool, err error) {
	if raw == nil {
		return nil, false, nil
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, false, fmt.Errorf("decode the plan rows %s: %w", raw, err)
	}
	for i := range rows {
		row := &rows[i]
		row.OfAnotherRole = row.OfAnotherRole ||
			ClaimNameReserved(plan.StoredAgentName(row.Key, claim.Agent(row.Agent)), claim.Role(row.Role))
	}
	return rows, true, nil
}

// StepStanding is where an issue stands for its steps as a read of its pod gives it (IdleView,
// store.PodKeepOf): its phase, the phase its hold is from ("" where it is not held), and the read
// of its running steps (RunningColumn): Planned says the issue's run has plan rows, and Running
// holds one row for each task of them whose step runs. record.IssueStanding reads the issue from
// it, and record.RunningOf the steps, the issue's open steps among them, whose roles at step no
// phase names. The read carries no hold reason, so the steps of a held parent read its merge row
// as the merger's, where the issue's own read gives a parent held for its children its retro.
type StepStanding struct {
	Phase    phase.Phase
	HeldFrom phase.Phase
	Planned  bool
	Running  []RunningRow
}

// IdleView is one issue's pod as the idle rule reads it, in one read per issue: every claim of
// the pod, whether any queued outbox row is addressed to one of its roles, the issue's own place
// in the workflow (StepStanding) and its tree root's. Found is false for an issue the record does
// not hold under the daemon's own project, which is no pod of the workflow's to release: a record
// another project's daemon keeps of the issue on a shared database is not this daemon's
// (store.readIdleView).
//
// It is a record type rather than a store type because the rule that reads it is the workflow's
// (workflow.IdleRelease) and the store is what fills it, so neither of the two imports the other
// for it.
type IdleView struct {
	Issue string
	// Project is the project token the view was read under (claim.ProjectToken), which the claims
	// of the pod are spelled with.
	Project string
	Tree    string
	Found   bool
	StepStanding
	Status      string
	Generation  uint64
	LingerUntil *time.Time
	Root        IdleRoot
	Claims      []IdleClaim
	// Waiting is whether a task, notice, message or start of the issue waits for delivery to a
	// role of its pod. A start queued for news of the approved design alone is not counted, and
	// neither is a worker start that waits for an admission slot its issue does not hold: each
	// wakes the claim a release suspends when it runs. Nor is a kept role message (a row the daemon
	// publishes with keep and no source session) whose claim is no claim this pod answers (store's
	// heldMessageForNoClaimThisPodAnswers, which says which claim each such row is for): for a cap
	// prompt the claim the row names, and for a hook prompt or a phase-ended message the claim the
	// row names, else its role's own (record.ClaimOrOwn), as the daemon's executor delivers it.
	// Such a claim comes back only by a start or a resume, the operator's or the controller's,
	// which brings a pod of its own (store's idleWaitingRow). A start that waits for the pod, built
	// before its role (StartWaitsForPodSQL), is no such delivery either: the pod cannot run it, so
	// it is counted in WaitingStarts instead. The rule reads only whether there is one, so the store
	// reads only that.
	Waiting bool
	// WaitingStarts are the starts that wait for the issue's pod, each role and slot once, in the
	// order their rows were queued (PodWaitingStart): built before the issue's plan named the role
	// or without their claim's slot (an outbox start row StartWaitsForPodSQL holds). Only the pod's
	// update round or its release lets them start. The release of a pod no claim owns reads them for
	// its notice of a held wait, which names what the pod lacks of each start, its role or its slot,
	// as the runtime reads the pod, and names no one cause of a start the runtime reads no lack of
	// (internal/daemon's unownedPodWaiters).
	WaitingStarts []PodWaitingStart
	// HeldFor is the reason of the pod's running hold streak (store's pod_holds), "" for none.
	HeldFor string
	// RoleStopQueued is whether a supervise row that stops a role of the issue still waits in
	// the outbox: a close's suspend, issue_close or tree_close, or an idle release's role stop.
	// IssueSuspendQueued is whether the issue's issue_suspend row does, the act of a close that
	// deletes its Sandbox, its pod and its disk. CheckLookOpen reads the open look from the
	// production-check record, not a queued look-bound row: that row can outlive a pending
	// report. An active look holds the pod of an issue that waits in verifying, and that of an
	// issue out of the workflow or in a lingering tree (workflow.IdleRelease, LeftPodClose). It
	// holds nothing of the pod of an issue that works a change again, whether a new run or its
	// next change while the check stays open. Between looks an open check can keep a pod
	// eligible for ordinary release after the issue has left the workflow.
	RoleStopQueued     bool
	IssueSuspendQueued bool
	CheckLookOpen      bool
	// Releasing is whether a release of this pod is already marked in progress, which no second
	// release starts behind.
	Releasing bool
	// WorkspaceCheckQueued is whether a workspace check of the issue still waits in the outbox
	// (record.IssueWorkspaceCheck): an idle release's first act, or the read the close of a pod
	// whose issue left the workflow makes before it stops any live role. The close's rule reads it
	// (workflow.LeftPodClose), so that it queues no second read while the first is on the lane.
	WorkspaceCheckQueued bool
	// Declined is the idle release the daemon last declined for this issue, and the zero
	// IdleDecline where none stands: the release's check read the workspace and found work that no
	// branch or tag on origin holds, or could not read the workspace
	// (store's idle_release_declines). The rules keep the pod under that reason while the decline
	// stands (IdleDecline.Stands, HoldsUnpushedWork), so a pass neither marks a release nor asks
	// the pod again while nothing it reads has changed.
	Declined IdleDecline
	// PodUID is the uid of the pod the runtime holds for the issue now, and "" where the runtime
	// cannot say. The store does not hold it: the daemon's pass reads it from the runtime
	// (runtime.IssuePodReader) and sets it on the view before a rule reads the view, so that a
	// decline taken in another pod ends (IdleDecline.Stands): that pod's disk, and the work the
	// decline names, went with it.
	PodUID string
	// KeptVolume is whether the issue's Sandbox keeps a volume the issue's next pod mounts
	// (runtime.IssueVolumeReader): a release of a pod no claim owns keeps that Sandbox and its
	// volume, so it deletes no disk, reads none, and is held by no decline whose read failed
	// (workflow.UnownedPodRelease). The store does not hold it either: the daemon's pass reads it
	// from the runtime and sets it on the view, and only where the rule's decision without it turns
	// on it (workflow.IdleDecision.TurnsOnKeptVolume). The close of a left pod never sets it, since
	// a close deletes the Sandbox with any volume it holds.
	KeptVolume bool
	// Paused is whether the daemon's project is paused (a project_pauses row of that project
	// stands open), read by the project's token whatever project the issue's key names (store's
	// readOpenPauseByToken says why). A paused project's pods stay: the pause starts no release
	// (decision 12 of dispatch://INFRA-3759).
	Paused bool
	// PauseHeld is whether a pause's hold stands on the pod (project_pause_pod_holds): a pod whose
	// roles a pause stopped, kept with its disk. The hold ends when the resume finds a role of the
	// pod live, when a role of it becomes ready, or when something takes the pod, the release of
	// an unused held pod after the resume included (store.PausePodHoldEnd).
	PauseHeld bool
	// PauseUnused is whether nothing a pause left still needs the held pod, as the store's
	// unusedPausePod reads it (the predicate the update round's read of the hold shares). It says
	// nothing of the disk: the release of such a pod reads a pod-owned disk first
	// (workflow.UnownedPodRelease). The store leaves it false where roles of PauseRolesOnly still
	// need the pod; a reader that asks the runtime sets it where the issue's live pod was built
	// without every one of those roles (runtime.IssuePodRoles).
	PauseUnused bool
	// PauseRolesOnly is, where a hold stands over a pod that is not yet unused (PauseHeld and not
	// PauseUnused), no pause of the project stands, no held outbox row is queued, and no claim
	// records a process, each role that still needs the pod — by a claim that may run without a
	// recorded process or a launch a pause still owes — in role order; nil otherwise. Where the
	// issue's live pod lacks every role in it (runtime.IssuePodRoles.PodLacks), the hold reads
	// as unused while PauseHeld stays true for the all-heads read.
	PauseRolesOnly []claim.Role
	// PauseStops is what the stops of the project's pauses that stopped a role of the issue say of
	// its pods (PauseStopCovers): the store fills it from the rows of project_pause_stops that
	// ended `stopped`, of any pause, ended or open (store's readIdleView), and the daemon's release
	// passes add the stops the issue's claims' machines owe the store (supervise.ClaimView.OwedStops)
	// before a rule reads the view. A pod a stop covers is removed only after a read of every head
	// of its disk finds nothing that origin lacks, however many roles of it have run since the stop.
	PauseStops PauseStopPods
	// Holding is whether a hold streak of this pod is running (store's pod_holds). The rule
	// never reads it: it is here because the daemon's pass needs it to know whether it has a
	// streak to end, and the view is the one read of the pod that pass already makes.
	Holding bool
	// RetroHolds is whether a retro Legion runs after a close is open for the issue, or, where the
	// issue is its tree's root, whether the tree takes the wake of a retro's finding
	// (RetroWakeHoldsSQL: a retro of the tree open, or the last one ended within
	// RetroWakeWindow): the retro's agent, and for a root the architect a finding wakes, hold the
	// pod, so the pod gate treats the issue as the workflow's to run while it stands
	// (Standing.RetroHolds), and the idle release, not a close, stops the architect once its turn
	// ends. The store's idle view fills it.
	RetroHolds bool
	// CheckOpen keeps an issue's pod eligible for ordinary release while a production check
	// remains open. It does not reopen the issue, and it makes no claim of the issue wakeable
	// (Standing.CheckOpen). Where it alone keeps the pod eligible, a suspension the operator or the
	// controller holds over any claim of the pod still keeps the pod (workflow.IdleRelease).
	CheckOpen bool
}

// IsRoot is whether the issue is its tree's root, the one issue a root's own wait on a person
// holds: the children of a root that waits on a person are released like any other issue.
func (v IdleView) IsRoot() bool { return v.Issue == v.Tree }

// PauseStopCovers is whether a stop of a pause covers the issue's live pod (PauseStops,
// PauseStopPods.Covers). It is false where the runtime could not say which pod the issue has
// (PodUID ""), since a stop covers a pod and no pod is named.
func (v IdleView) PauseStopCovers() bool { return v.PauseStops.Covers(v.PodUID) }

// PauseStopPods is what the stops of a project's pauses that stopped roles of one issue say of the
// issue's pods: the pods those stops stopped a role in, and whether a stop names no pod yet. A
// stop covers the pod it names until that pod goes. It is a record type for the reason IdleView
// is: the store reads it, the daemon adds what the claims' machines owe the store, and the rules
// that read it are the daemon's.
type PauseStopPods struct {
	// Pods are the uids of the pods the stops name, each once, sorted.
	Pods []string
	// Unbound is whether a stop names no pod yet: a stop row written before the store kept a
	// stop's pod, or one whose pod was not known, that the daemon has not yet bound to the issue's
	// live pod (store.Store.BindPauseStopPods), or a stop a claim's machine owes the store whose
	// pod the machine could not name (supervise.PauseStop.PodUID ""). Such a stop covers whatever
	// pod the issue has.
	Unbound bool
}

// With adds pod once in sorted order, or marks the stops Unbound when pod is unknown (""). It never
// writes p's array, which a caller may still hold: the insert is into the pods clipped to their
// length, which leaves it no spare capacity to write in place.
func (p PauseStopPods) With(pod string) PauseStopPods {
	if pod == "" {
		p.Unbound = true
	} else if at, found := slices.BinarySearch(p.Pods, pod); !found {
		p.Pods = slices.Insert(slices.Clip(p.Pods), at, pod)
	}
	return p
}

// Merge adds every pod covered by other and keeps Unbound from either set of stops.
func (p PauseStopPods) Merge(other PauseStopPods) PauseStopPods {
	for _, pod := range other.Pods {
		p = p.With(pod)
	}
	p.Unbound = p.Unbound || other.Unbound
	return p
}

// Covers is whether a stop covers pod: pod names a pod, and a stop names it, or a stop names none
// yet (Unbound).
func (p PauseStopPods) Covers(pod string) bool {
	return pod != "" && (p.Unbound || slices.Contains(p.Pods, pod))
}

// Standing is where one issue stands in the plain fields the pod gate reads: its phase, its
// Dispatch status, whether it lingers after a close, whether a retro after its close holds its
// pod, and whether a production check of it is still open.
type Standing struct {
	Phase   phase.Phase
	Status  string
	Lingers bool
	// RetroHolds is whether a retro Legion runs after the issue's close holds its pod
	// (IdleView.RetroHolds): it leaves InWorkflow as it is, and InWorkflowNotLingering reads it to
	// say the pod is still a retro's.
	RetroHolds bool
	// CheckOpen is whether a production check of the issue is still open (IdleView.CheckOpen). Where
	// the issue waits in verifying or has left the workflow, InWorkflowNotLingering reads it to say
	// the pod is still eligible for release. That is the pod's eligibility, not a claim's: a wake
	// after the issue's close reaches only the check's own worker between looks
	// (workflow.CheckWakeOf).
	CheckOpen bool
}

// Standing is the issue's own standing, and RootStanding its tree root's.
func (v IdleView) Standing() Standing {
	return Standing{Phase: v.Phase, Status: v.Status, Lingers: v.LingerUntil != nil, RetroHolds: v.RetroHolds, CheckOpen: v.CheckOpen}
}

func (v IdleView) RootStanding() Standing {
	return Standing{Phase: v.Root.Phase, Status: v.Root.Status, Lingers: v.Root.LingerUntil != nil}
}

// InWorkflow is whether one issue's status and phase alone are still the workflow's: it carries
// no status that takes an issue out of the workflow (outOfWorkflow, which is
// record.OutOfWorkflow — this package sits below record, so the rule is passed in rather than
// restated) and its phase is short of done. A linger is not read here: admission and
// awaiting-person add it beside this call themselves, the production check and the tree-close
// wait leave it out, and the pod gate adds it in InWorkflowNotLingering.
//
// It is the one statement of that rule in the daemon: workflow.InWorkflow is this call, which
// is what admission, the linger, the production check and awaiting-person read, and
// InWorkflowNotLingering is this call and the linger, which is what every path that acts on an
// idle or released pod reads. A new terminal phase added here moves all of them together, where
// two copies of the rule would have let the release gate and admission disagree about one issue.
func (s Standing) InWorkflow(outOfWorkflow func(status string) bool) bool {
	return !outOfWorkflow(s.Status) && s.Phase != phase.Done
}

// InWorkflowNotLingering is whether an issue and its tree root are both still the workflow's to
// run: neither is out of the workflow by status or phase (InWorkflow), and neither lingers after
// its close. An open production check or a retro after a close also keeps the pod eligible for
// release. Wakes after a close separately check whether the particular claim serves that work.
//
// It is the one gate every path that acts on an idle or released pod reads — the idle rule, a
// wake applied inside a fact, a wake the outbox takes for a delivery it holds, and the store's
// own authorization of a release's teardown — because a pod whose tree has stopped being the
// workflow's is a close's to stop, never a release's to take or a wake's to bring back, unless an
// open production check or a retro after the close still uses it. Such a pod is a release's to
// take, and a wake brings back only the claim that serves that work: the check's worker between
// looks (workflow.CheckWakeOf), or a claim the retro uses (workflow.RetroWakeOf). The store is
// one of the four and sits below workflow, so the rule lives here, where both reach it.
func InWorkflowNotLingering(issue, root Standing, outOfWorkflow func(status string) bool) bool {
	check := issue.CheckOpen && (issue.Phase == phase.Verifying || !issue.InWorkflow(outOfWorkflow))
	return check || issue.RetroHolds || issue.live(outOfWorkflow) && root.live(outOfWorkflow)
}

// live is one issue's half of InWorkflowNotLingering.
func (s Standing) live(outOfWorkflow func(status string) bool) bool {
	return s.InWorkflow(outOfWorkflow) && !s.Lingers
}

// QuietSince is when anything of the pod was last recorded — the newest claim write of any of its
// claims, state and activity report alike — and false while the pod has no claim at all.
func (v IdleView) QuietSince() (time.Time, bool) {
	var newest time.Time
	for _, c := range v.Claims {
		if c.UpdatedAt.After(newest) {
			newest = c.UpdatedAt
		}
	}
	return newest, !newest.IsZero()
}

// NewestTurnStart is the newest turn start of the pod's claims (IdleClaim.LastTurnStart), zero
// where none has had a turn. It is the one moment the idle rules weigh a later turn against: a
// release's mark records it (store's issue_releases.turn_start), and a left pod's close carries it
// in its workspace check and its stops (record.IssueWorkspaceCheck.TurnStart). A claim whose turn
// started after it is the pod given work since, which cancels the release and holds the close.
func (v IdleView) NewestTurnStart() time.Time {
	var newest time.Time
	for _, c := range v.Claims {
		if c.LastTurnStart.After(newest) {
			newest = c.LastTurnStart
		}
	}
	return newest
}

// The three reasons the idle release's check declines a release (store's idle_release_declines,
// internal/daemon's checkIssueWorkspace): the workspace holds work that no branch or tag on origin
// holds; the check could not read the workspace and so cannot say that it holds none; or no path
// of the pod can read the workspace at all (runtime.ErrNoWorkspaceReader), so no later read of the
// same pod can say either.
const (
	DeclineUnpushedWork      = "unpushed_work"
	DeclineWorkspaceUnread   = "workspace_unread"
	DeclineWorkspaceNoReader = "workspace_no_reader"
)

// DeclineUnreadRetry is how long a decline whose check could not read the workspace stands with
// no turn and no start of a role. A failed read can have a cause that clears by itself (a role's
// connection that was down, a git lock a later command clears), so such a pod is asked again after
// an hour rather than held until a role acts; unpushed work does not go away by itself, so a
// decline for it waits for the role. A pod no path can read (DeclineWorkspaceNoReader) is not
// asked again on a timer either: the same read of the same pod gets the same answer, so that
// decline waits for a role to act or for a person's confirmation (IdleDecline.Confirmed).
const DeclineUnreadRetry = time.Hour

// ReleaseConfirmation is a person's confirmation that the workspace of a pod no path can read may
// go (store's workspace_release_confirmations), as the idle view reads it: the record's ID, the pod
// it is for, and the fence it was taken at, the newest start row of the issue's claims
// (StartedRow) and their newest turn start (TurnStart, zero where no claim had a turn). The zero
// ReleaseConfirmation is none.
type ReleaseConfirmation struct {
	ID         int64
	PodUID     string
	StartedRow int64
	TurnStart  time.Time
}

// Holds is whether the confirmation lets an act over pod go on with claims as they stand now: it
// is a confirmation of that very pod, and no claim was started (a start row above StartedRow) or
// started a turn (a turn start after TurnStart) since the person gave it. A start or a turn can
// change the workspace, so a person who confirmed before it did not see what it left. It is the
// one predicate of a confirmation's fence, read by the idle rules (IdleDecline.Confirmed) and by
// the store at an act's decision (store.Store.PodReleaseConfirmationNow). Beside it, a decline on
// record that names work refuses every confirmation, since a person's word never deletes work a
// read found, and the act's own fences still apply.
func (c ReleaseConfirmation) Holds(pod string, claims []IdleClaim) bool {
	if c.ID == 0 || c.PodUID == "" || c.PodUID != pod {
		return false
	}
	for _, held := range claims {
		if held.LastStartRow > c.StartedRow || held.LastTurnStart.After(c.TurnStart) {
			return false
		}
	}
	return true
}

// IdleDecline is the idle release the daemon last declined for an issue, as the idle view reads it.
// At is when the check first found the work the decline names, by the daemon's clock, and the
// moment the role was told; CheckedAt is when a check last read the workspace, or tried to. Each is
// the moment the read began, so a turn that starts while the read runs is a turn after it. Reason
// is one of the three above. StartedRow is the newest start row of the issue's claims at the last
// check, and PodUID the pod the last check read, "" where the runtime could not say. Work is
// whether the last read that could read the workspace found work that origin does not hold: a read
// that failed, or that found no path of the same pod that can read it, keeps what the read before
// it found (store's recordDecline). Confirmation is the
// newest confirmation a person gave for the release of PodUID (store's
// workspace_release_confirmations), the zero ReleaseConfirmation where none stands; it counts only
// for a decline of a pod no path can read (Confirmed). The zero IdleDecline is no decline.
//
// A check that reads the same work again through the same role (the same working-copy commit, the
// same count of commits and the same change) keeps At and tells nobody (store's
// DeclineIssueRelease): the role was told at At, and telling it again would start another turn for
// nothing.
//
// ControllerTold is whether the row is the project's controller's, which told the controller of
// the pod the row names: its role is the controller, and the pod the row told of is that pod, or
// one the runtime could not name (store's recordDecline, which queues the controller's
// update-stalled notice in the transaction that writes such a row). Every other decline told the
// controller nothing, the silent keep of a read of every head (internal/daemon's
// silentKeptDecline), which told nobody, among them.
type IdleDecline struct {
	At             time.Time
	CheckedAt      time.Time
	Reason         string
	StartedRow     int64
	PodUID         string
	Work           bool
	ControllerTold bool
	Confirmation   ReleaseConfirmation
}

// Stands is whether the decline still holds the pod at now, so that the pass marks no release,
// writes no outbox row, asks no shim and sends no message. It ends at the first of five facts the
// pass reads without asking the pod anything:
//
//   - a live claim of the issue started a turn after the last check: a role changes its
//     workspace only in a turn, so only after one can a read find anything other than what the
//     last check found. The one turn the decline's own message starts ends the decline once, and
//     the read it allows finds the same work, which keeps the decline's moment and sends no
//     second message, so no message starts the next turn;
//   - a claim's process was started again after the last check (a start row above StartedRow);
//   - the runtime holds another pod for the issue than the one the last check read (podMoved):
//     the disk the check read went with that pod, and with it the work the decline names;
//   - for a read that failed, DeclineUnreadRetry has passed since the last check;
//   - for a pod no path can read, a person's confirmation that its workspace may go holds
//     (Confirmed): the next pass marks the act again, and the act's check finds the confirmation.
//
// No time ends a decline of a pod no path can read: the same read of the same pod gets the same
// answer, so the pod waits for a role to act, another pod or a confirmation.
func (d IdleDecline) Stands(v IdleView, now time.Time) bool {
	if d.At.IsZero() || d.podMoved(v) || d.RetryDue(now) || d.Confirmed(v) {
		return false
	}
	for _, c := range v.Claims {
		// A start ends the decline whatever the claim is now; a turn ends it only where its claim
		// is live.
		if d.StartedSince(c.LastStartRow) || c.Live() && d.TurnedSince(c.LastTurnStart) {
			return false
		}
	}
	return true
}

// HoldsUnpushedWork is whether the decline says the disk of the pod that stands now holds work
// that no branch or tag on origin holds: the last read that could read the workspace found such
// work, the pod is the one that read was made in, and no claim of the issue was started or ran a
// turn since that read. The release of a pod no claim owns and the close of a left pod with no live
// claim read it (workflow.UnownedPodRelease, LeftPodClose): such a pod runs no role to read
// through, so the decline on record is the one word the daemon has of its disk. A read that failed
// says nothing of the disk, so it ends nothing, and neither does a read that found no path of the
// pod that can read it: its decline keeps the work an earlier read of the same pod found (store's
// recordDecline), and holds the pod for that work as unowned_unpushed_work, so no person's
// confirmation deletes it (Confirmed).
//
// A start of a claim's process after the last read (a start row above StartedRow), or a turn of a
// claim that started after it, ends the hold, in whichever pod it ran: the process can have pushed
// the work, or made more (the Legion reviewer's point 2 on R6 of #5285). Ending it
// deletes nothing unread: both callers then have the pod's launcher read the disk before any
// delete (workflow.IdleDecision.Read), and a read that finds the same work writes the decline again
// at its own moment, so each start or turn costs one read.
func (d IdleDecline) HoldsUnpushedWork(v IdleView) bool {
	if d.At.IsZero() || !(d.Work || d.Reason == DeclineUnpushedWork) || d.podMoved(v) {
		return false
	}
	for _, c := range v.Claims {
		if d.StartedSince(c.LastStartRow) || d.TurnedSince(c.LastTurnStart) {
			return false
		}
	}
	return true
}

// StartedSince is whether a claim whose newest start row is startRow had its process started again
// after the decline's last check (a start row above StartedRow). It and TurnedSince are the two
// tests of a claim that ends a decline, which the idle rules read (Stands, HoldsUnpushedWork).
func (d IdleDecline) StartedSince(startRow int64) bool { return startRow > d.StartedRow }

// TurnedSince is whether a claim whose newest turn started at turnStart started that turn after the
// decline's last check (StartedSince).
func (d IdleDecline) TurnedSince(turnStart time.Time) bool { return turnStart.After(d.Checked()) }

// CheckedSince is whether the decline's last check began at at or after it, read against the
// moment the oldest start or claim that waits on the pod began to wait: a decline checked before
// every such wait began was read for nothing that waits now, so it holds back no update round for
// them. A check at the very moment the wait began is read as one made for it.
func (d IdleDecline) CheckedSince(at time.Time) bool { return !d.Checked().Before(at) }

// RetryDue is whether the decline is of a read that failed (DeclineWorkspaceUnread) and
// DeclineUnreadRetry has passed at now since its last check (Stands). A decline of a pod no path
// can read (DeclineWorkspaceNoReader) is never due: the same read gets the same answer.
func (d IdleDecline) RetryDue(now time.Time) bool {
	return d.Reason == DeclineWorkspaceUnread && !now.Before(d.Checked().Add(DeclineUnreadRetry))
}

// Confirmed is whether the decline is of a pod no path can read (DeclineWorkspaceNoReader), names
// no work an earlier read of the pod found (Work), and a person's confirmation that its workspace
// may go holds over the pod the view stands on: the confirmation is of the pod the decline's read
// named, which is the pod the runtime holds now, and no claim of the issue was started or started a
// turn since it was given (ReleaseConfirmation.Holds). A decline that names work is held for that
// work (HoldsUnpushedWork) whatever a person said, and the store refuses a confirmation of it
// (store.Store.ConfirmPodRelease). A view whose pod the runtime could not name confirms nothing: an
// act over a pod it cannot name may delete another pod's disk.
func (d IdleDecline) Confirmed(v IdleView) bool {
	return d.Reason == DeclineWorkspaceNoReader && !d.Work && d.PodUID != "" && v.PodUID == d.PodUID &&
		d.Confirmation.Holds(d.PodUID, v.Claims)
}

// podMoved is whether the runtime holds another pod for the issue than the one the decline's last
// check read. Where either uid is unknown it is not: holding the pod keeps the work, and a pass
// that cannot tell must not delete a disk a decline says holds work.
func (d IdleDecline) podMoved(v IdleView) bool {
	return d.PodUID != "" && v.PodUID != "" && d.PodUID != v.PodUID
}

// Checked is the moment of the decline's last check, which is its first moment where no later
// check has read the same work: a turn that ends the decline starts after it (TurnedSince), and
// the retry of a read that failed is due DeclineUnreadRetry after it (RetryDue).
func (d IdleDecline) Checked() time.Time {
	if d.CheckedAt.Before(d.At) {
		return d.At
	}
	return d.CheckedAt
}
