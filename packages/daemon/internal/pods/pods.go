// Package pods holds what the daemon's two sides of an idle issue pod both name: the view of one
// pod the idle rule decides over, which the store fills and the workflow reads, and the
// vocabulary of a wake. It is a package of its own because those two sides are the store and the
// workflow, and neither may import the other.
package pods

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Wake kinds, the vocabulary of a recorded resume's kind: the seven ways a released pod comes
// back. WakeDelivery is a delivery the daemon already had for a role of the
// pod — a phase start, a task, a backward move, a notice, a phase-ended message, a merge forward's
// message, a production check's look, a slot resume; WakeChecks is a CI settlement on the head of
// the issue's pull request; WakeRoleMessage, WakeAgentMessage and WakeFollowedTopic are what only
// the Envoy listener sees, a message published to a role topic of the pod, one sent to the agent
// subject of a released session and one published on a topic a released session follows;
// WakeBackstop is the stored backstop a release armed; WakePause is the launch a project's pause
// owed a role it stopped, held until the resume (store's PodRecords.TakePodWake).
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
)

// RetroWakeWindow is how long after a retro Legion ran after a close ended the architect of the
// issue's gate root still takes the wake of a retro's finding (record.SuperviseRequest.
// RetroWake): the hour the Envoy listener keeps a role message that no live session holds, which is
// roleKeepWindow in packages/envoy/cmd/listener/role_keep.go. That is the listener's main package,
// which nothing imports, so the value is written again here, and it moves with that one. A retro's
// agent publishes its finding to the gate root architect's role topic and reports a moment later,
// and its report can end the retro before the listener's report of the message has woken anyone;
// the message waits for its reader that long, and so does the wake that brings the architect back
// to read it.
const RetroWakeWindow = time.Hour

// retroWakeInterval is RetroWakeWindow as a PostgreSQL interval.
var retroWakeInterval = "interval '" + strconv.FormatInt(int64(RetroWakeWindow/time.Second), 10) + " seconds'"

// RetroWakeSQL selects, over now, an SQL expression of the moment it is read at, every retro after
// a close that holds the architect of its issue's gate root to the wake of a retro's finding: one
// open (run_retros: opened, not ended), or one that ended no earlier than RetroWakeWindow before
// now. Each row is the retro's issue (issue) and the moment that hold ends (wake_until):
// RetroWakeWindow after the retro's end, or after its bound while it is open, the latest it can
// end.
//
// Which gate root an issue answers to is read on the Dispatch chain (record.Chains.StateTree), and
// no select reads the chain, so this names the issues and each reader asks the chain of them: the
// record's read (record.Postgres.RetroWakes), which the workflow's TakesRetroWake reads for the
// wake of a gate root's architect, the outbox's fence of that wake's start, the send of its task
// and the issue's own cleanup, and the store's pod gate, which holds the gate root's pod for the
// architect so woken (store's retroWakeRoots and takesRetroWake). It is the one statement of which
// retros hold that wake, and every reader embeds this text. The store reads now as its own clock
// (now()); the record's read is given the caller's.
func RetroWakeSQL(now string) string {
	return `select rw.issue, coalesce(rw.ended_at, rw.bound_at) + ` + retroWakeInterval + ` as wake_until
		from run_retros rw where rw.opened_at is not null
		and (rw.ended_at is null or rw.ended_at >= ` + now + ` - ` + retroWakeInterval + `)`
}

// IdleClaim is one claim of an issue's pod as the idle rule reads it. Every field comes from the
// store and none from a live machine: the claims table, but for the four of its role's record
// (RowEntry, RowCompleted, MergeForwardHeld, MergedInMerging). The activity columns are written
// by the session's activity route alone and are deliberately absent from the claim insert's
// conflict update, so a machine's in-memory claim shows their zero values until the claim is
// read again.
type IdleClaim struct {
	// Token is the claim's token, which names its agent. The rule reads it to tell the worker of a
	// role's step, the claim record.WorkerClaim gives the role over IdleView.Phases, from another
	// claim of that role.
	Token          claim.Token
	Role           claim.Role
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
	// RowEntry and RowCompleted are the claim's role's phases row: the entry it stands on and
	// whether it records the role's completion (record.PhaseRow.Entry, record.PhaseRow.Completed),
	// 0 and false where the role has no row.
	RowEntry     int64
	RowCompleted bool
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
// serves while its issue stands at run generation in phase at (supervise.Claim.ServingAt): the
// run and the entry the owed answer reads too. The store's idle view reads them so
// (store's readIdleView), for the reminder hold (workflow's IdleRelease), and so does the backstop
// of a released or pause-stopped worker (internal/daemon's getsBackstop).
func (c *IdleClaim) ReadServing(of supervise.Claim, generation uint64, at phase.Phase) {
	c.ServingGeneration, c.ServingEntry = of.ServingAt(generation, at)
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

// IdlePhase is one role's phases row as the idle view reads it: the claim the row names and the
// task of the plan's step the row runs, "" for none (record.PhaseRow.Claim and StepTask).
type IdlePhase struct {
	Claim    claim.Token
	StepTask string
}

// StartWaitsForPodPrefix begins the last error the outbox writes to a start row that waits
// because the issue's pod was built before the deployment defined its role (the outbox's
// roleWaitsForItsPod), or because it is a start on a task's own branch and a daemon whose shim
// cannot adopt that branch made the pod (taskBranchWaitsForItsPod), and operators read it there.
const StartWaitsForPodPrefix = "the start waits for its issue's pod: "

// StartWaitsForPodSQL is the predicate of a start that waits for the issue's pod, built before the
// deployment defined its role or, for a start on a task's own branch, by a daemon whose shim cannot
// adopt that branch (StartWaitsForPodPrefix), over row, an SQL name of the outbox row: a supervise
// start whose awaits_pod_since is set. record.Store.RetryOutbox sets that column when a try of
// the row ends in a wait for the pod (runtime.ErrAwaitsPodUpdate) and clears it at every other
// end of a try, and every write that resets the row's attempt clears it too, so the column alone
// says the row waits so, from when.
//
// It is the one statement of that rule, and every reader of it embeds this text: the store's idle
// view, for its Waiting and its StartsWaitingForPod, and the release's boundary and teardown
// (store's idleWaitingRow), and the record's read the served state's startWaitsForPod takes
// (record.Postgres.StartsWaitingForPod). It lives here because store and record import neither
// each other, and both import this package.
func StartWaitsForPodSQL(row string) string {
	return `(` + row + `.kind = 'supervise' and ` + row + `.payload->>'op' = 'start' and ` + row + `.awaits_pod_since is not null)`
}

// StepRoleSQL is the role of the step an issue's task stands at, over key and generation, SQL
// expressions of the issue's key and of its run's generation: the role of the plan_steps row at
// the place of a task of the run whose place is a step (plan_tasks.running_kind 'step'), the first
// in task id order that runs or is held there (a held task stands at its place as the running task
// of a held issue does) and whose start was delivered, else the first that is stopped there, since
// a stopped task keeps its place; and the empty string where the run has no plan rows or no such
// task stands at a step: no act yet (a task that has not started, or that stopped before its first
// step), its retro or its merge. A step that waits for its agent (plan_tasks.step_wait) is left
// out, as the issue's running steps leave it out (RunningColumn): nothing of it has started, and
// the role the state route serves is the role of the first running step at step, so a role read
// from a step that waits would be one the route never served. The subquery finds one row at most
// whatever the plan's count of tasks.
//
// It is the one statement of that rule, and its one reader embeds this text: the value each write
// of an issue records in issues.observed_step_role (record.Postgres.PutIssue). The issue's own
// record reads that stored value back (record.Issue.ObservedStepRole), the step role the state
// route serves and the state events compare, and computes none; its running steps and the idle
// view read each running step of the issue (RunningColumn).
func StepRoleSQL(key, generation string) string {
	return `coalesce((select s.role from plan_tasks t join plan_steps s on s.issue = t.issue and s.generation = t.generation
		and s.task = t.task and s.position = t.position
		where t.issue = ` + key + ` and t.generation = ` + generation + ` and t.running_kind = 'step'
		and (t.state in ('running', 'held') and t.step_wait = '' or t.state = 'stopped') order by t.state = 'stopped', t.task limit 1), '')`
}

// RunningRow is one task of an issue's plan rows as the read of its steps gives it (RunningColumn,
// StoppedColumn, AgentWaitersColumn): the task, whether it is held (record.TaskHeld), the place it
// stands at (record.TaskPlace's Kind and Position), and one plan step of the task: the step at the
// place for a step, and for a retro and a merge the task's last step of the type implementation,
// which runs its retro. That step's agent works a step and a retro. A merge is the merger's own,
// which no plan step names, and its row carries the step for the one read of a merge as the retro:
// a parent held for its children before both, which stands at its retro on every line
// (record.RunningOf). Role, Key, Agent and At are that step's role, agent key, agent name and place
// (record.PlanStep's Role, AgentKey, Agent and Position), each empty or zero where the task has no
// such step: a retro or a merge of a task with no step of the type implementation. It holds the
// rows as the store keeps them and decides nothing: record.RunningOf reads the steps from them.
type RunningRow struct {
	Task     string `json:"task"`
	Held     bool   `json:"held"`
	Kind     string `json:"kind"`
	Position int    `json:"position"`
	Role     string `json:"role"`
	Key      string `json:"key"`
	Agent    string `json:"agent"`
	At       int    `json:"at"`
}

// RunningColumn is the one read of an issue's running steps from its plan rows: an SQL expression
// over key and generation, the SQL of the issue's key and run generation. record's issueColumns
// reads it with every issue, and the idle view and an update round's keep read it with the
// issue's pod (store.readIdleView, PodKeepOf): the store and record
// import neither each other, and both import this package. It is NULL where the run has no plan
// rows (issue_plans holds none at its generation), and otherwise a JSON array of one RunningRow
// for each task of the run in the state running or held whose step's start was delivered
// (plan_tasks.step_wait is empty), standing at a step its plan rows hold, at its retro or at its
// merge, in task id order: a held task stands at its place as the running task of a held issue
// does, and its row says it is held. A step that waits for its agent is in no row, and neither is
// a task at no act, waiting, stopped, done or left. DecodeRunning reads it.
func RunningColumn(key, generation string) string {
	return stepsColumn(key, generation, `t.state in ('running', 'held') and t.step_wait = ''`, `t.task`)
}

// StoppedColumn is RunningColumn's read of the tasks of the run in the state stopped instead:
// the step each stands at, which its stop ended (record.StoppedStep).
func StoppedColumn(key, generation string) string {
	return stepsColumn(key, generation, `t.state = 'stopped'`, `t.task`)
}

// AgentWaitersColumn is RunningColumn's read of the tasks of the run in the state running whose
// step waits for its agent (plan_tasks.step_wait is agent) instead, the step that has waited
// longest first: by the moment its wait began (plan_tasks.step_wait_since), then by task id
// (record's AgentWaiters and IssuesWithAgentWaiters).
func AgentWaitersColumn(key, generation string) string {
	return stepsColumn(key, generation, `t.state = 'running' and t.step_wait = 'agent'`, `t.step_wait_since, t.task`)
}

// stepsColumn is the read RunningColumn, StoppedColumn and AgentWaitersColumn make, of the tasks
// the SQL condition which names, over their alias t, in the SQL order order names.
func stepsColumn(key, generation, which, order string) string {
	return `case when exists (select 1 from issue_plans p where p.issue = ` + key + ` and p.generation = ` + generation + `) then ` +
		`coalesce((select json_agg(json_build_object('task', t.task, 'held', t.state = 'held', 'kind', t.running_kind, ` +
		`'position', t.position, 'role', coalesce(a.role, ''), 'key', coalesce(a.agent_key, ''), 'agent', coalesce(a.agent, ''), ` +
		`'at', coalesce(a.position, 0)) order by ` + order + `) ` +
		`from plan_tasks t left join lateral (select s.role, s.agent_key, s.agent, s.position from plan_steps s ` +
		`where s.issue = t.issue and s.generation = t.generation and s.task = t.task ` +
		`and (t.running_kind = 'step' and s.position = t.position or t.running_kind in ('retro', 'merge') and s.type = 'implementation') ` +
		`order by s.position desc limit 1) a on true ` +
		`where t.issue = ` + key + ` and t.generation = ` + generation + ` and ` + which + ` ` +
		`and (t.running_kind in ('retro', 'merge') or t.running_kind = 'step' and a.role is not null)), '[]') end`
}

// DecodeRunning reads what RunningColumn and StoppedColumn answer: planned is false for NULL, a
// run with no plan rows, and rows is the array otherwise, in its order.
func DecodeRunning(raw []byte) (rows []RunningRow, planned bool, err error) {
	if raw == nil {
		return nil, false, nil
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, false, fmt.Errorf("decode the plan rows %s: %w", raw, err)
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
// the pod, whether any queued outbox row is addressed to one of its roles, and the issue's own
// place in the workflow (StepStanding). R20 of dispatch://INFRA-3320 reads the issue's own
// status, whatever stands above it. A record held by another project on a shared database is
// not this daemon's to release (Found is false).
//
// Tree and TreeGeneration are carried only for rollback readers of IssueWorkspaceCheck and
// IssueRelease. Where the stored root is absent, TreeGeneration is the issue's own generation.
// No idle decision in this release reads them.
//
// It is a record type rather than a store type because the rule that reads it is the workflow's
// (workflow.IdleRelease) and the store is what fills it, so neither of the two imports the other
// for it.
type IdleView struct {
	Issue string
	// Project is the project token the view was read under (claim.ProjectToken), which the claims
	// of the pod are spelled with.
	Project        string
	Tree           string
	TreeGeneration uint64
	Found          bool
	StepStanding
	Status     string
	Generation uint64
	// AwaitingPerson and Answered refer to the issue itself. An answered issue waits only for
	// the admission pass that resumes it on the slot it holds.
	AwaitingPerson bool
	Answered       bool
	Claims         []IdleClaim
	// Phases is each role's phases row of the issue as the record holds it, keyed by the row's
	// role: the claim the row names and the task of the plan's step it runs, nil where the issue
	// has none. The worker of a role's step is read through record.WorkerClaim with Project:
	// two claims can hold one role, and only one works the role's step. This package sits below
	// record, so the view carries the row's fields rather than the rule.
	Phases map[claim.Role]IdlePhase
	// Waiting is whether a task, notice, message or start of the issue waits for delivery to a
	// role of its pod. A start queued for news of the approved design alone is not counted, and
	// neither is a worker start that waits for an admission slot its issue does not hold: each
	// wakes the claim a release suspends when it runs. Nor is a kept role message (a row the daemon
	// publishes with keep and no source session) whose claim is no claim this pod answers (store's
	// heldMessageForNoClaimThisPodAnswers, which says which claim each such row is for): such a
	// claim comes back only by a start or a resume, the operator's or the controller's, which
	// brings a pod of its own (store's idleWaitingRow). A start that waits for the pod, built before
	// its role or unable to adopt its task's branch (StartWaitsForPodSQL), is no such delivery
	// either: the pod cannot run it, so it is counted in StartsWaitingForPod instead. The rule reads
	// only whether there is one, so the store reads only that.
	Waiting bool
	// StartsWaitingForPod are the roles, distinct and in the order their rows were queued, whose
	// start waits for the issue's pod, built before the deployment defined them or, for a start on
	// a task's own branch, by a daemon whose shim cannot adopt that branch (an outbox start row
	// StartWaitsForPodSQL holds): only the pod's update round or its release lets them start.
	StartsWaitingForPod []claim.Role
	// HeldFor is the reason of the pod's running hold streak (store's pod_holds), "" for none.
	HeldFor string
	// RoleStopQueued is whether a supervise row that stops a role of the issue still waits in
	// the outbox: a close's suspend, issue_close or tree_close, or an idle release's role stop.
	// IssueSuspendQueued is whether the issue's issue_suspend row does, the act of a close that
	// deletes its Sandbox, its pod and its disk. CheckLookOpen is whether a look of the issue's
	// production check is open: its bound row (record.CheckLook) still waits, and the look's end
	// stops the checking role and deletes the Sandbox. The rule for the pod of an issue the
	// workflow has taken out reads the three (workflow.LeftPodClose): each says a close of that
	// pod is still under way or still to come, so the rule leaves the pod to it rather than
	// stopping it a second time. The idle rule reads CheckLookOpen too, and hands that rule a pod
	// that only RetroHolds keeps the workflow's while the look is open (workflow.IdleRelease).
	RoleStopQueued     bool
	IssueSuspendQueued bool
	CheckLookOpen      bool
	// OperatorHolds is whether the operator holds the issue's own lifecycle (issue_lifecycles,
	// treelifecycle.Lifecycle.HeldByOperator): its claims and its pod are the operator's, so the
	// issue's departure queued nothing of them (the workflow's leave), and the operator's own close
	// is the one to stop them. CleanupStarted is whether the issue's own lifecycle cleanup has
	// started (issue_lifecycles.cleanup_started), which deletes the issue's Sandbox itself, so a
	// close's suspension finishes there without acting (store's issueStopFences). Only the rule
	// for the pod of an issue the workflow has taken out reads the two (workflow.LeftPodClose):
	// each is a close of that pod other than the departure's, so the rule leaves the pod to it.
	OperatorHolds  bool
	CleanupStarted bool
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
	// branch or tag on origin holds on a working copy or a local bookmark, or could not read it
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
	// Holding is whether a hold streak of this pod is running (store's pod_holds). The rule
	// never reads it: it is here because the daemon's pass needs it to know whether it has a
	// streak to end, and the view is the one read of the pod that pass already makes.
	Holding bool
	// RetroHolds is whether a retro Legion runs after a close holds the issue's pod: a retro after
	// the issue's own close is open, whose agent works in the pod, or the issue is the gate root,
	// on the Dispatch chain, of an issue whose retro after a close is open or ended within
	// RetroWakeWindow (RetroWakeSQL), whose finding wakes the issue's architect in the pod. The pod
	// gate treats the issue as the workflow's to run while it stands (Standing.Live), and the idle
	// release, not a close, stops such a role once its turn ends. The store's idle view fills it.
	RetroHolds bool
}

// Standing is where one issue stands in the plain fields the pod gate reads: its phase, its
// Dispatch status, and whether a retro after a close holds its pod.
type Standing struct {
	Phase  phase.Phase
	Status string
	// RetroHolds is whether a retro Legion runs after a close holds the issue's pod
	// (IdleView.RetroHolds): it leaves InWorkflow as it is, and Live reads it to say the pod is
	// still the workflow's.
	RetroHolds bool
}

// Standing is the issue's own standing.
func (v IdleView) Standing() Standing {
	return Standing{Phase: v.Phase, Status: v.Status, RetroHolds: v.RetroHolds}
}

// InWorkflow is whether one issue's status and phase alone are still the workflow's: it carries
// no status that takes an issue out of the workflow (outOfWorkflow, which is
// record.OutOfWorkflow — this package sits below record, so the rule is passed in rather than
// restated) and its phase is short of done. For every status Dispatch has, it answers as
// record.InLegionsWork answers of a record, which states the rule by the statuses in work. It reads
// the issue's own standing and nothing above it (R20 of dispatch://INFRA-3320), and a new terminal
// phase added here moves every reader together.
func (s Standing) InWorkflow(outOfWorkflow func(status string) bool) bool {
	return !outOfWorkflow(s.Status) && s.Phase != phase.Done
}

// Live is whether the issue's pod is still the workflow's to run: the issue is in the workflow by
// its own standing (InWorkflow), or a retro after a close holds its pod (Standing.RetroHolds),
// which runs after the close, whatever the issue stands at.
//
// It is the one gate every path that acts on an idle or released pod reads — the idle rule and the
// store's own authorization of a release's teardown and of a cancel's resumes — because a pod
// whose work has stopped being the workflow's is a stop's to end, never a release's to take. A wake
// reads InWorkflow, and the retro's hold of the one claim it wakes (the workflow's RetroWakeOf),
// since the retro holds the pod for its agent and its gate root's architect alone.
func (s Standing) Live(outOfWorkflow func(status string) bool) bool {
	return s.RetroHolds || s.InWorkflow(outOfWorkflow)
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

// The two reasons the idle release's check declines a release (store's idle_release_declines,
// internal/daemon's checkIssueWorkspace): the workspace holds work that no branch or tag on origin
// holds, or the check could not read the workspace and so cannot say that it holds none.
const (
	DeclineUnpushedWork    = "unpushed_work"
	DeclineWorkspaceUnread = "workspace_unread"
)

// DeclineUnreadRetry is how long a decline whose check could not read the workspace stands with
// no turn and no start of a role. A failed read can have a cause that clears by itself (a role's
// connection that was down, a git lock a later command clears), so such a pod is asked again after
// an hour rather than held until a role acts; unpushed work does not go away by itself, so a
// decline for it waits for the role.
const DeclineUnreadRetry = time.Hour

// IdleDecline is the idle release the daemon last declined for an issue, as the idle view reads it.
// At is when the check first found the work the decline names, by the daemon's clock, and the
// moment the role was told; CheckedAt is when a check last read the workspace, or tried to. Each is
// the moment the read began, so a turn that starts while the read runs is a turn after it. Reason
// is one of the two above. StartedRow is the newest start row of the issue's claims at the last
// check, and PodUID the pod the last check read, "" where the runtime could not say. Work is
// whether the last read that could read the workspace found work that origin does not hold: a read
// that failed keeps what the read before it found (store's recordDecline). The zero IdleDecline is
// no decline.
//
// A check that reads the same work again through the same role (the same unpushed commits other
// than the working-copy commit, the same count of commits and the same change) keeps At and tells
// nobody (store's DeclineIssueRelease): the role was told at At, and telling it again would start
// another turn for nothing.
type IdleDecline struct {
	At         time.Time
	CheckedAt  time.Time
	Reason     string
	StartedRow int64
	PodUID     string
	Work       bool
}

// Stands is whether the decline still holds the pod at now, so that the pass marks no release,
// writes no outbox row, asks no shim and sends no message. It ends at the first of four facts the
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
//   - for a read that failed, DeclineUnreadRetry has passed since the last check.
func (d IdleDecline) Stands(v IdleView, now time.Time) bool {
	if d.At.IsZero() || d.podMoved(v) || d.RetryDue(now) {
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
// says nothing of the disk, so it ends nothing.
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
func (d IdleDecline) TurnedSince(turnStart time.Time) bool { return turnStart.After(d.checked()) }

// CheckedSince is whether the decline's last check began at at or after it, read against the
// moment the oldest start or claim that waits on the pod began to wait: a decline checked before
// every such wait began was read for nothing that waits now, so it holds back no update round for
// them. A check at the very moment the wait began is read as one made for it.
func (d IdleDecline) CheckedSince(at time.Time) bool { return !d.checked().Before(at) }

// RetryDue is whether the decline is of a read that failed (DeclineWorkspaceUnread) and
// DeclineUnreadRetry has passed at now since its last check (Stands).
func (d IdleDecline) RetryDue(now time.Time) bool {
	return d.Reason == DeclineWorkspaceUnread && !now.Before(d.checked().Add(DeclineUnreadRetry))
}

// podMoved is whether the runtime holds another pod for the issue than the one the decline's last
// check read. Where either uid is unknown it is not: holding the pod keeps the work, and a pass
// that cannot tell must not delete a disk a decline says holds work.
func (d IdleDecline) podMoved(v IdleView) bool {
	return d.PodUID != "" && v.PodUID != "" && d.PodUID != v.PodUID
}

// checked is the moment of the decline's last check, which is its first moment where no later
// check has read the same work.
func (d IdleDecline) checked() time.Time {
	if d.CheckedAt.Before(d.At) {
		return d.At
	}
	return d.CheckedAt
}
