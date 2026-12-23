package record

import (
	"cmp"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// SuperviseOp identifies a worker-session operation: "start" starts, resumes, or retries the role's
// claim; "suspend" stops its process and keeps its session; "release" stops its process and keeps
// its session too, as one role stop of an idle pod's release, and is its own op rather than a
// second "suspend" because the open-issue invariant reads the op to say which act it is reading —
// a suspend stops a role of an issue the workflow is taking out, a release stops a role whose
// claim and session wait for its next wake; "step_stop" stops the process
// of the step a stopped task ran and keeps its session, as a suspend does and from the same source
// (the daemon), and is its own op for the same reason a release is: the stopped task's issue stays
// in the workflow, held, until a later version of its plan starts the task again (workflow's
// stopTask); "tree_close" is the tree's
// close — the request that ends the claim, the tree's root claim included; "issue_close" is a
// child issue's close as done, which ends the claim as a tree close does and keeps its session, so
// the issue's next run, should a person set it todo again, resumes each claim's session rather
// than starting fresh (supervise's RequestIssueClose); "retire_task" takes back the task the
// role's claim holds for a phase the workflow stopped under its worker (Phase, at the generation
// and no later than Entry), and stops nothing: the worker keeps its process, its turn and its
// session (workflow's StopForChildren, supervise.Machine.RetireStoppedTask); "retire_look" takes
// back the task of one look of the issue's production check (CheckLook, CheckOpenedAt) once that
// look has ended, and stops nothing either: the checking role keeps its process, its turn and its
// session, and Reported says the look ended with the role's report; "pause_stop" is a
// project pause's stop of one live role (store's Pause), which stops its process and keeps its
// session, phase and task as an idle release's stop does, and is its own op because it is bound to
// its pause (Pause below) and does nothing once that pause has ended.
// There is no plain stop: only a close ends a claim from the workflow, so the op states which.
type SuperviseOp string

// SuperviseRequest describes the session operation the outbox runner performs.
type SuperviseRequest struct {
	Op   SuperviseOp `json:"op"`
	Tree string      `json:"tree"`
	Role claim.Role  `json:"role"`
	// Claim is the claim the row names and acts on, wherever that claim is not Role's own token:
	// every writer names it through SuperviseClaimNamed, which leaves it empty for the role's own,
	// so a start of an agent whose name no role has (`…-implementer-2`), a row of a walk over every
	// claim of an issue (workflow's claimTargets), a boot start of a claim the project release
	// stopped, a pause's stop (pause.StopRow) and a start of a step's worker that is not its role's
	// own claim each name theirs. A row that names none stands for Role's own token (ClaimOf), so a
	// row of a role's own claim carries no claim key.
	// Numbered agents and keyed agents alike can need Claim. validateOutboxPayload checks a named
	// claim against ClaimIssue. A release before this field refuses a row that carries it
	// (DisallowUnknownFields), so a rollback past this field needs no such row queued.
	Claim claim.Token `json:"claim,omitempty"`
	Task  string      `json:"task,omitempty"`
	// MinPluginContract is the numbered daemon API contract the start's task needs its session's
	// plugin to have registered (api.ContractNumber), or zero for work any plugin can take. Only a
	// start with a task carries one, and only when it is nonzero, so a rollback past this field
	// still decodes every row that names none (DisallowUnknownFields).
	MinPluginContract int `json:"minPluginContract,omitempty"`
	// OwnerStep is the run of the owner step whose text an architect's start carries, as an
	// owner-step notice names its run (Notice.OwnerStep): the outbox finishes the start unsent once
	// that run no longer stands open (internal/daemon's ownerStepRuns), as it finishes such a
	// notice, so a start queued for one acceptance never reaches the architect after that
	// acceptance ended and a later one of the same generation opened. Only an architect's start
	// with a task carries one (workflow's olderPluginOwnerStep, the boot's step for an older plugin).
	OwnerStep *NoticeStep `json:"ownerStep,omitempty"`
	// WaitID fences a time-wake task against later declarations on its original run.
	WaitID string `json:"waitId,omitempty"`
	// PlanTask is the id of the plan task whose step a phase worker's start starts
	// (workflow's startRequest) or tells news to (the daemon's settleNews), for a run with plan
	// rows, and of the task that merges for the start of the retro beside the merge of such a run
	// (workflow's handRetroTask); Task is that start's text, whose owner's part the send rewrites
	// with that task's text in force (workflow.SentTask). Every other request names none: a start
	// of a run with no plan rows, the retro after a close, every other op, and a row the release
	// before wrote. EnqueueStart takes out only a pending start of a phase of the same plan task,
	// one that names none, or one of a task the plan no longer holds, so the starts of two tasks'
	// steps stand side by side.
	PlanTask string `json:"planTask,omitempty"`
	// Branch is the start's task branch, where it is not the issue's own: the branch of the plan
	// task of a phase start (workflow's nameStartBranch), whose working copy the task's text names
	// and the role makes or brings up in its own turn (`legion working-copy --branch`), or of the
	// retro beside the merge (workflow's handRetroTask), a task of no phase whose delivery names it
	// as the branch it works on (supervise.Delivery.BranchOf).
	// Empty means the issue's own branch.
	Branch string `json:"branch,omitempty"`
	// Kept is what an architect start's Task named of the decisions its root keeps
	// (workflow.Engine.ParkedDecisionTask). The start settles them once it has run (the outbox's
	// settleKept): a task the root architect's claim queued forgets them
	// (Store.ForgetKeptDecisions), but for a kept approval that the told standing alone withholds
	// from the task at its send, which stays KEPT (workflow.KeptApprovalWithheld), and a start that
	// reached no claim hands them over to a fresh catch-up (workflow.Engine.HandOverKept). Every
	// other request carries none.
	Kept *KeptDecisions `json:"kept,omitempty"`
	// Awaiting is the wait an architect start answers when it is the resume task of a root a
	// person answered (workflow.Engine.ResumeAwaitedRoot), and nil for every other start, which
	// carries its text in Task as it always has. Such a start carries no Task: the text is rendered
	// at send (workflow.ResumeAwaitedRootTask, through the daemon's rootTask), because the gate
	// may move between the moment the row is written and the moment the task is sent, and the
	// delivery carries the wait on to every send of it (supervise.Delivery.Resume), since the
	// issue's record clears its wait when the root resumes. The field is decoded strictly, as
	// every field is (DecodeOutboxPayload), so a daemon of an earlier release refuses a row this
	// one wrote and retries it on its backoff until this release runs again; a row an earlier
	// release wrote has no Awaiting and carries its Task, which this release delivers as it was
	// written.
	Awaiting *Awaiting `json:"awaiting,omitempty"`
	// Generation is the generation of the issue the request serves (Issue.GenerationOf): the
	// architect's run for a start of the architect, which is the tree's run on a tree root, and the
	// issue's own generation for every other request. A request of another generation than the
	// record holds for it finishes without acting: it must never suspend, stop, or start the next
	// generation's worker. A start of a claim the project release stopped may still start that claim
	// with no task, at the generation the record holds, in its place (ReleaseStoppedStart).
	// Three requests are not held to it. A production check's look start (CheckLook) is fenced on
	// its check instead (the daemon outbox's checkLookHolds). A tree close of the issue's own tree
	// whose cleanup is reserved still retires its claim and drives that cleanup, however stale its
	// generation (reservedTreeClose). And a suspend or a tree close of a tree the issue has since
	// left (Tree is not the issue's tree) still stops a claim that stands in that tree, which no
	// worker of the issue's new tree is until that tree's start re-points it (stopInLeftTree).
	Generation uint64 `json:"generation"`
	// Phase is the phase a phase worker's start serves; a start for a phase the issue has left
	// finishes without acting, unless its claim is one the project release stopped, which it then
	// starts with no task (ReleaseStoppedStart). A start queued for news alone (News below)
	// finishes without acting even then, since it is never the claim's start
	// (workflow.StartsWork). It is empty for a root's architect, which serves every phase, for a
	// child's own architect's plain start (workflow's childArchitectStart), and for a suspend or a
	// tree's close, which must still act after the issue moves on. The start a re-admission writes
	// to bring back a mid-phase child's own architect names the phase the child stands in (admit's
	// startMidPhaseMembers), and is held to that phase as a phase worker's start is.
	Phase phase.Phase `json:"phase,omitempty"`
	// Entry is the phase entry this start's task is of, as the transition raised it on the role's
	// phases row in its own transaction (record.PhaseRow.Entry). It travels to the claim's
	// delivery and, once a confirmed delivery is retired, onto the claim, so a completion can be
	// held to the entry the turn reporting it was given (rule 8 of the workflow core's report)
	// rather than to the run alone, whose value every phase entry of one run shares. Three starts
	// raise the entry they
	// carry: a transition's start of the phase the issue has moved into, the promotion's start of
	// a mid-phase worker a re-admitted tree brings back (workflow's start and
	// StartPromotedWorker), and a root architect's start that hands it work it was not on —
	// admission's promotion of its root and the sweep's raise for an architect whose row names no
	// entry, where the derivation serves it a task (workflow.Engine.StartArchitect), and the
	// resume of a root a person answered (workflow.Engine.ResumeAwaitedRoot). The
	// architect's start names no phase (Phase above), so the outbox holds it to the generation
	// and the claim's given entry alone. A start may carry the entry its role's row already names
	// without raising it: the send of an owed entry, the sweep's start of a root architect behind
	// its entry, a held phase's retry, or a level-entry resume, the boot's start of a phase owner
	// the project release stopped level with its entry among them (workflow's startStoppedClaim). A
	// level resume uses the entry as the row's fence and provenance; the delivery itself uses entry
	// zero. Entry is zero for an operation that hands no numbered entry's work, including a plain
	// architect start, a production check look (and the boot's start of the open look again), a
	// pod wake, a cancelled idle release's resume, the boot's start of a claim the project release
	// stopped that owns no open step (workflow's startReleaseStopped), the start of such a claim put
	// in place of a start of its role that would otherwise end unrun (ReleaseStoppedStart), and a
	// start queued only for design news.
	Entry int64 `json:"entry,omitempty"`
	// OwedEffect is the id of the workflow core's owe_task effect whose task this start delivers
	// (internal/corerun/workflowcore): the daemon applies that task's delivery to the core under its
	// id once the outbox hands the task to its claim, and the core closes the task's wait. 0 for a
	// start the core owes no task of. A release before this field refuses a row that carries it
	// (DisallowUnknownFields), so the way back of store migration 20261217084903_core_runner takes
	// the key off every supervise row.
	OwedEffect int64 `json:"owedEffect,omitempty"`
	// Obligation is the exact open episode carried by this owed start. A legacy start has none;
	// it must not be reconstructed from the claim's later task or phase.
	Obligation *ObligationRef `json:"obligation,omitempty"`
	// ObligationGeneration is the original issue generation recorded when this episode opened.
	// It is not the claim's launch fence, which can refer to a different generation.
	ObligationGeneration uint64 `json:"obligationGeneration,omitempty"`
	// News marks a start queued for news of the approved design alone: the reconcile of a tree's
	// news (the daemon's design_changes executor) queues it as a row of its own (Store.Enqueue),
	// never through workflow.StartOrOwe, which would take the issue's owed phase start out in its
	// place, and it waits for no admission slot.
	// It carries no task and no entry of its own: its executor reads, when it runs, what the record
	// owes the claim it reaches and hands that as the task, and finishes without acting where the
	// record owes it nothing then. A holder's carries the phase of the member it tells (Phase), so
	// it finishes once that member has left the phase; an architect's carries none, as every
	// architect start, and is queued on the architect's own issue: the tree root's for its
	// summary, and the owning architect's for the holder form of a member in accepting.
	News bool `json:"news,omitempty"`
	// ResendEntry marks work of the entry the phases row already names, so the claim's given
	// entry does not decline it. A held phase's retry and a level-entry resume set it; for the
	// latter the outbox uses the row's entry as a fence and sends the delivery at entry zero.
	// The outbox row-id guard prevents a retry of the same row from sending the task twice.
	ResendEntry bool `json:"resendEntry,omitempty"`
	// ResumeTask marks Task as the phase's resume task (workflow's Engine.ResumeTask), the one a
	// re-admitted tree's promotion gives a mid-phase child: a claim that already holds a task for
	// the same generation and phase is given it once it is ready, so the start delivers none.
	ResumeTask bool `json:"resumeTask,omitempty"`
	// RoundNamed is the typed fact that Task ends with the daemon's two sentences of the reviewer's
	// review round (reviewround.Sentences). The queue sets it on each start of the reviewer that
	// carries a task, once it has named that task (workflow's queuedRow, namingTheReviewRound), and
	// the starts whose task holds the sentences already set it before the queue, so the queue adds
	// none: the three that send the task enter stored with the sentences in it (workflow's
	// startMarks.roundNamed), and the reviewer's resume task a ready worker's catch-up and the send
	// of an owed entry whose row stores no task name from the reviewer's row (workflow's
	// readyWorkerTask and sendOwedEntry). The outbox's start carries it into the claim's delivery
	// (supervise.RequestDeliver.RoundNamed), and the one
	// place each prompt of a delivery is composed reads it there (supervise's Delivery.message): a
	// reviewer's task with no such fact, which only a row the release before this one queued can
	// be, is given the daemon's sentences naming no commit and no entry at its end, so no text a
	// task of the release before ends with is taken for the daemon's. A row the release before
	// wrote decodes with it false. The release before decodes strictly (DisallowUnknownFields), so
	// the way back of 20261116234034_phase_reviewed_head deletes the key from each row before that
	// release boots.
	RoundNamed bool `json:"roundNamed,omitempty"`
	// RuleResume marks the boot's resume-by-rule start, the boot's one-time start of a merger the
	// `awaiting_merge` cutover left released (workflow's cutoverMergerRepair), and the boot's start
	// of each claim the project release stopped (workflow's startReleaseStopped). It marks too the
	// start of such a claim put in place of a start of its role that would otherwise end unrun
	// (ReleaseStoppedStart). If its resumed claim spends its launch budget, the runner finishes
	// this row rather than retrying it as RequestRetry with fresh budgets: the failed claim stays
	// failed for the boot report to name.
	RuleResume bool `json:"ruleResume,omitempty"`
	// ReleaseResume marks the resume a cancelled idle release queues for each claim it suspended
	// (the daemon's releaseResume): a start that brings a role back where it stands, naming no agent.
	// A release before this field refuses a row that carries it (DisallowUnknownFields), so the way
	// back of 20261203131223_step_suspension_and_delivery_agent takes the key off each queued
	// supervise row.
	ReleaseResume bool `json:"releaseResume,omitempty"`
	// NeedsSlot marks a start whose phase holds one of the cap's slots (SlotRule.PhaseKeepsSlot)
	// as one that waits for its issue's admission slot. The cap counts the issues the daemon has
	// started whose change is still to write, so what it must bound is the start of a phase that
	// holds a row; everything else the transition writes — the phase, the Dispatch status, the
	// entry and its task on the role's phases row, the notices — is written in the transition's
	// own transaction and waits for nothing. A start into accepting, retro or merging carries no
	// mark, since an issue in those phases holds no row for such a start to wait for, and it is
	// claimable the moment it commits. workflow.StartOrOwe is the
	// one writer of the mark, which it reads from the start's own phase, so no caller decides
	// it. The hold is on this row's claimability alone (store.go's outboxInOrder): a row that is
	// merely unclaimable takes no lease, so none of its issue's later rows is held behind it.
	// The row carries the worker's task whether or not it is marked, since a start is one row
	// either way; what the mark decides is when the worker comes back with it. While the hold
	// stands, the daemon's store reads the same rule (its slotWaitingStart, held to this one by
	// TestTheIdleRuleAndTheOutboxAgreeOnAStartWaitingForItsSlot): the idle release does not keep
	// the issue's pod for the start (idleWaitingRow). Whether such a start silences a backstop uses
	// the same task/run fence as admission (Postgres.WaitsForItsSlot).
	NeedsSlot bool `json:"needsSlot,omitempty"`
	// Relaunch is written by nothing. It marked the task-less half of the two rows a phase
	// worker's start used to be, before a start became one row that carries its task
	// (workflow.StartOrOwe); the outbox decodes it now and acts on it nowhere.
	//
	// It is kept for one release because the outbox decodes strictly
	// (DecodeOutboxPayload, DisallowUnknownFields) and a row the previous release wrote may
	// still be in the table when this one deploys: a payload the decoder refuses is a row that
	// retries for ever. The validation rule below is kept with it, so such a row still passes
	// the check the decode makes. The release after this one may delete both.
	Relaunch bool `json:"relaunch,omitempty"`
	// Assignment is written by nothing. It carried the token the release before the phase entry
	// minted for a start and wrote on the role's phases row, which Entry above replaced;
	// the outbox decodes it now and acts on it nowhere.
	//
	// It is kept for one release for the reason Relaunch above is, and for the one the
	// migration's own header gives (migrations/20261111225552_phase_entry.up.sql): a rollback is
	// followed by a roll-forward, and the release before this one mints that token again at each
	// role's next start, so rows carrying assignment are written after any strip of the key has
	// run and are read again by this release. A decoder that refuses the field leaves such a row
	// retrying for ever and fails every admission pass of its issue besides, since
	// record.Postgres.RoleRuns strictly decodes every supervise row of the issues it reads. No
	// validation rule names it: the start it rides on passes the checks above as it stands. The
	// release after this one may delete it, and the strip of the key belongs there beside it.
	Assignment string `json:"assignment,omitempty"`
	// FreshSession marks a start that must not resume the session its claim recorded: the
	// operator's `legion claims retry --fresh-session` (api's retryClaim). The runner passes it
	// to the claim's retry, which forgets the session inside that one decision (supervise's
	// RequestRetry), so a start that never ran leaves the session where it was.
	FreshSession bool `json:"freshSession,omitempty"`
	// Readmission names the person's re-admission that produced the start, a move of an issue back
	// to todo (Readmission, Issue.Readmitted): admission's start of the promoted root's architect
	// (workflow.Engine.StartPromotedArchitect), every start its return of the tree's mid-phase
	// members writes (admit's startMidPhaseMembers: each phase worker's,
	// workflow.Engine.StartPromotedWorker, and each other role's that has run), each start of the
	// re-admitted issue's first phase, a root's or a child's (workflow's gateOpened: a child's own
	// architect and the first step's worker), and each start a person's todo on a held root
	// produces, which reopens no generation (workflow's releaseHeldRoot: the held phase's retry among
	// them). A start such a move leaves to a later fact names it as well, from the wait that kept it
	// (ChildrenWait.Readmission, WaitedStart.Readmission). Such a start is a
	// person's retry of its claim, and it starts the hour of the claim's failed launches over
	// (supervise.Claim.LaunchFailureTimes): the outbox hands the
	// re-admission to the decision that brings the claim back (supervise's RequestSpawn,
	// RequestRuleResume and RequestRetry, which reaches a claim held for its failed launches too),
	// and the claim records it as taken with the reset, so it resets each claim once, however often
	// the outbox attempts the row, however many of the re-admission's starts reach the claim and
	// whatever re-admission of another issue the claim took between (supervise.Claim.Readmissions).
	// A start for any other reason carries none and leaves the hour.
	// A release before this field refuses a row that carries it (DisallowUnknownFields), so the way
	// back of 20261205212853_claim_launch_failure_times takes the key off every supervise row.
	Readmission *Readmission `json:"readmission,omitempty"`
	// Agent is the agent of the step the start is a run of, in the identity plan.Agent.ID gives
	// (plan.AgentID): `key:<key>` for the agent of a key, `step:<place>:<task>` for the agent of a
	// step with no key, or empty, a start that names none. Of a start that names none, of a claim
	// that records none (supervise.Claim.SessionAgent) and has run nothing, whichever try of the
	// start made the claim, the runner takes the agent the steps give the claim's name
	// (store.ClaimAgentFromSteps). It hands the agent to the decision that brings the claim back
	// (supervise.StartWork.Agent), which leaves the claim's session behind where it is another
	// agent's and records this agent as the agent of the session it begins or takes. A start that
	// hands no agent takes the session its claim holds. The release before decodes strictly
	// (DisallowUnknownFields), so the way back of 20261203110224_claim_session_agent takes the key
	// off each queued supervise row.
	Agent plan.AgentID `json:"agent,omitempty"`
	// Linger is the root generation whose linger a tree close expires. A member keeps its
	// generation across re-admission, so the close acts only while its tree lingers at that root
	// generation: never in the tree's next run, nor in a later linger of it.
	Linger uint64 `json:"linger,omitempty"`
	// Reason is why a suspend stops the claim, for the line the suspended claim logs.
	Reason string `json:"reason,omitempty"`
	// TurnStart fences the `suspend` of a left pod's close on a turn: it is the newest turn start
	// of the issue's claims in the view the pass queued the close from, as the close's workspace
	// check carried it (IssueWorkspaceCheck.TurnStart), the zero moment where none had had a turn.
	// The suspend of a claim whose last turn started after it finishes without acting (the daemon
	// outbox's suspend), since that turn may have made work the check's read did not see, as a
	// release's role stop is cancelled by a turn after its mark (issue_releases.turn_start). The
	// claim stays live, the close's Sandbox suspension carries the same fence and finishes without
	// acting too (IssueSuspend.TurnStart), and the next idle pass decides the close again. Every
	// other request carries none: nil is no
	// fence, and the zero moment is a fence that any turn passes. A release before this field
	// refuses a row that carries it (DisallowUnknownFields), so a rollback waits for such rows to
	// run (docs/rollbacks/20261123050533_idle_release_keeps_no_workspace.md, "Rolling back the release that keeps no saved workspace").
	TurnStart *time.Time `json:"turnStart,omitempty"`
	// CheckLook is the look of the issue's production check a start starts, 0 for a phase start.
	// A check start runs after the close, where the issue has no phase and its tree may linger, so
	// the outbox fences it on the open check and its look (the row acts only while the check is
	// open at that look with the look open) instead of on the generation and the lingering tree.
	CheckLook int `json:"checkLook,omitempty"`
	// CheckOpenedAt identifies the check the look belongs to (ProductionCheck.OpenedAt).
	// A wake or cancelled release's resume with CheckLook zero also names the open check whose
	// inter-look wait it resumes, without a look task or report. That row is fenced on this check
	// and its worker claim, not the issue's phase. Each merge's check counts its looks from one.
	// A look with a zero opening is an older row and can identify only the newest generation-zero check.
	CheckOpenedAt time.Time `json:"checkOpenedAt,omitzero"`
	// LookID is the secret look id of the look a start of a look starts (CheckLook): the id the
	// check recorded for that look (ProductionCheck.LookID), which the start's Task gives the
	// checking role and which travels to the claim's delivery (supervise.RequestDeliver.LookID).
	// Only a start of a look carries one, and a start of a look that an older daemon queued
	// carries none. A release before this key refuses a row that carries it
	// (DisallowUnknownFields), so the way back (docs/rollbacks/20261127171352_production_check_look_id.md, "Rolling back the release
	// whose look report gives its look id") takes it off every supervise row of the project that
	// rolls back.
	LookID string `json:"lookId,omitempty"`
	// LookReissue marks the start of a look that is open already: the start the boot queues as
	// the look's new task with a new look id (workflow.Engine.RepairOpenChecks). It comes only with
	// a LookID. A release before this key refuses a row that carries it, and the same way back
	// takes it off.
	LookReissue bool `json:"lookReissue,omitempty"`
	// Reported marks a `retire_look` of a look that ended with the checking role's report, which
	// retires the look's task as one its turn served. Every other request carries none. A release
	// before this key knows no `retire_look`, and the same way back deletes each such row of the
	// project that rolls back.
	Reported bool `json:"reported,omitempty"`
	// RetroRun is the run (the issue's generation) of the retro Legion runs after the issue's
	// close that a start delivers, 0 for every other start. Like a look's start it runs after the
	// close, where the issue stands in no phase and its tree may linger, so the outbox fences it
	// on the run's open retro and its agent (RunRetro) instead of on the generation and the
	// lingering tree. It names a role of the issue, no phase, no entry and no look, and it is no
	// start for news, for a slot or for the wake of a root architect (RetroWake): the validation
	// refuses any other row that carries it. A release before this field refuses a row that
	// carries it (DisallowUnknownFields), and the way back of migration 20261126164240_run_retros
	// deletes such rows. The outbox fences it on the run's record (the daemon's retroHolds).
	RetroRun uint64 `json:"retroRun,omitempty"`
	// RetroWake marks the wake of a root architect whose claim the tree's close suspended, made
	// while a retro after a close is open in its tree, so that the architect hears the finding
	// the retro's agent published to its role topic. It is a start of the architect with a wake
	// kind (WakeKind) and no phase, no entry, no look and no retro run, for neither news nor a
	// slot, and the validation refuses any other row that carries it; the outbox lets it through
	// the guard that drops a wake for a claim the daemon suspended (the daemon's retroWakeHolds). A
	// release before this field refuses a row that carries it, and the way back of migration
	// 20261126164240_run_retros deletes such rows.
	RetroWake bool `json:"retroWake,omitempty"`
	// Pause is the project pause a row serves (store's Pause, its id). A `pause_stop` row carries
	// it always: its executor stops the claim for that pause, and finishes without acting once
	// the pause has ended. A start may carry the pause that held it,
	// and the launch a pause owed a role it stopped always does: the start the stop
	// transaction writes beside the held wake (WakeKind pods.WakePause). Every other request
	// carries none.
	Pause int64 `json:"pause,omitempty"`
	// Issue is the issue of the claim a `pause_stop` row stops where the row is keyed by the
	// project rather than by that issue (pause.StopKey): a claim of another project's issue, which
	// the operator's spawn makes under the daemon's own project token. Such a row is keyed by the
	// project because the outbox runs only the rows of its own project's keys (DueRows), and its
	// executor reads the claim from this issue. It is an issue key, and every other row carries
	// none, a `pause_stop` row keyed by its claim's issue among them. A release before this key
	// refuses a row that carries it (DisallowUnknownFields); the rollback deletes every
	// `pause_stop` row (migrations/20261115194357_project_pause.up.sql).
	Issue string `json:"issue,omitempty"`
	// WakeKind marks a start that brings a released role back for a wake: the wake's kind, one of
	// the pods wake kinds (validWakeKind), as the resume the wake took records it. The start
	// finishes without acting when its claim is suspended by the daemon, since a park, a close or
	// a moved phase took the role over while the row waited (decision 10).
	// A start that is no wake, and every request of another op, carries none.
	WakeKind string `json:"wakeKind,omitempty"`
	// StartAt is where a phase worker's start of a next change starts the working copy: the task's
	// text tells the role to start its working copy at the branch the merge moved before it changes
	// a file, with `legion working-copy --branch <branch> --base <base> --merged-head <head>`
	// (workspace.StartAtBranch), which moves nothing in a working copy already there. Every start of
	// a phase worker on a next change whose start merge names a merge (Issue.NextChangeStart), on
	// the issue's own branch, carries it (workflow's started), and a start that replaces a start
	// carrying it in the outbox carries it too (Store.EnqueueStart). Every other request carries
	// none, a start of a next change whose run before merged nothing in the issue's own repository
	// among them.
	// A release before the field refuses a row that carries it (DisallowUnknownFields), so the way
	// back of the done-by-checks migration deletes such rows.
	StartAt *StartAt `json:"startAt,omitempty"`
	// WakeDetail is the detail of the wake whose kind WakeKind names: the head and what its
	// settlement came to, the role token or the session a message was sent to, or the backstop
	// that came due. The task of the start is WakeTask of that kind and detail (workflow's
	// wakeRow), so a cancel or a release's record that must tell the same wake in other words
	// renders the task again from the two rather than cutting words out of it (workflow's
	// retellWakeTask). Every wake the workflow takes names a detail that is not empty. A start
	// that an earlier daemon queued carries no detail, and the payload of such a start still
	// decodes, with WakeDetail empty: the store keeps the task of such a start as it is
	// (store's retellStarts). A pause's owed launch carries no task and no detail. Every other
	// request carries none. A release before this key refuses a row that carries it
	// (DisallowUnknownFields), so a rollback strips it from each queued start first
	// (docs/rollbacks/20261120210000_issue_release_committed.md, "Rolling back idle release").
	WakeDetail string `json:"wakeDetail,omitempty"`
	// ExitWake marks the start of a wake of a tree root's architect that its own exit suspended
	// (workflow's listenerWakeExited, the one writer that sets it). Its task says that the
	// architect's own exit stopped its session and that this wake starts it again (workflow.WakeTask,
	// StoppedByExit), so the start executor finishes it without acting once the claim is no longer
	// suspended by its exit: another start or the daemon's exitWake resumed it, or another holder
	// took it over, and those words would then be false. It is a start of the architect with a wake
	// kind and no phase, no entry, no look and no retro run, for neither news nor a slot nor a
	// retro's finding (RetroWake) nor a first message's start (FirstMessage), and the validation
	// refuses any other row that carries it. The
	// field is decoded strictly, as every field is (DecodeOutboxPayload), so a daemon of an earlier
	// release refuses a row this one wrote and retries it on its backoff until this release runs
	// again; a rollback deletes such rows first
	// (docs/rollbacks/sections/rolling-back-the-release-that-wakes-a-root-architect-its-own-exit-stopped.md,
	// store's exit_wake_way_back.sql). Every other request carries none.
	ExitWake bool `json:"exitWake,omitempty"`
	// AfterSignOff marks the merger's start that the move into merging owes after the owner's
	// sign-off of the issue's head (workflow's followsSignOff), and the launch a pause owed that
	// start's claim when it stopped it with the mark standing (workflow.PauseWakeRow): the same
	// launch, carried on the pause's row. The outbox marks the merger's claim for this row before it
	// runs it (store.MarkClaimSignOff), so the launch it raises waits in the wake pacing's first
	// queue (supervise.Claim.SignOffMarked); the pause's row marks it only while the issue stands in
	// merging on the entry of the start it carries on. The validation refuses it on every row but a
	// `start` of the merger in merging that carries a task and its entry, or a pause's start of the
	// merger with no phase, no entry and no task. A release before this key refuses a row that
	// carries it (DisallowUnknownFields), so the way back of store migration
	// 20261206053940_sign_off_wake takes it off every supervise row.
	AfterSignOff bool `json:"afterSignOff,omitempty"`
	// FirstMessage marks the taskless start the workflow queues for a role of a live task of the
	// issue that has no claim, on a wake the listener raised once it stored a message for that role
	// (workflow's firstMessageWake): the start that brings the role up so that its first message,
	// kept by Envoy, is the first thing it reads. The outbox checks the task's role again before it
	// runs the row, and holds the row until that message starts a turn of the claim, or until the
	// message's keep has ended and no turn can start from it (internal/daemon's
	// firstMessageKeepBound); every start of that claim and generation that carries a phase or a task
	// waits behind it (store's outboxInOrder). The validation refuses it on every row but a start of
	// a role message's wake that names its detail and carries no phase, no task, no entry, and is
	// neither news, nor held for a slot, nor a fresh session, nor a retro's wake, nor the merger's
	// start after a sign-off (firstMessageStart). A release before this key refuses a row that
	// carries it (DisallowUnknownFields), so a rollback takes the key off every queued supervise row
	// of the project first, with store's first_message_way_back.sql
	// (docs/rollbacks/sections/rolling-back-the-release-that-starts-a-role-on-its-first-message.md).
	FirstMessage bool `json:"firstMessage,omitempty"`
}

// validateObligation refuses an obligation on anything but a start, an incomplete one, one whose
// original generation is missing or out of range or whose episode is not the owed effect, and an
// original generation without its obligation.
func (r SuperviseRequest) validateObligation() error {
	if r.Obligation == nil {
		if r.ObligationGeneration != 0 {
			return fmt.Errorf("an obligation generation requires its original obligation")
		}
		return nil
	}
	if err := r.Obligation.validate(); err != nil {
		return err
	}
	if r.Op != "start" || r.ObligationGeneration == 0 || r.ObligationGeneration > maxInt64 || r.OwedEffect != r.Obligation.Episode {
		return fmt.Errorf("a start's obligation requires its original generation and matching owed effect")
	}
	return nil
}

// firstMessageStart is whether value has the shape that may carry FirstMessage: a start of a role
// message's wake that names its detail, with no phase, no task and no entry, for neither news nor a
// slot nor a fresh session nor a retro's wake nor the merger's start after a sign-off.
func firstMessageStart(value SuperviseRequest) bool {
	return value.Op == "start" && value.WakeKind == pods.WakeRoleMessage && value.WakeDetail != "" &&
		value.Phase == "" && value.Task == "" && value.Entry == 0 && !value.News && !value.NeedsSlot &&
		!value.FreshSession && !value.RetroWake && !value.AfterSignOff
}

// signOffStart is whether value has a shape that may carry AfterSignOff: the merger's start in
// merging with its task and its entry, or the pause's start of the merger (pods.WakePause) with no
// phase, no entry and no task, which carries on the launch of that start the pause stopped.
func signOffStart(value SuperviseRequest) bool {
	if value.Op != "start" || value.Role != claim.RoleMerger {
		return false
	}
	if value.WakeKind == pods.WakePause {
		return value.Pause > 0 && value.Phase == "" && value.Entry == 0 && value.Task == ""
	}
	return value.Phase == phase.Merging && value.Entry > 0 && value.Task != ""
}

// StartAt is where a next change's working copy starts (SuperviseRequest.StartAt): Bookmark, the
// issue's branch, legion/<KEY>, Base, the branch the merge the change's branch starts from merged
// into, both fetched before the working copy moves to the bookmark, and MergedHead, the final head
// of that merge, which the start subtracts so that pull request's commits are not read as work the
// working copy alone holds (workspace.StartAtBranch). A change whose run merged nothing in the issue's own
// repository has no such merge and carries no StartAt. MergedHead is optional in the record: a start
// written while the issue's start merge named no head carries none (workflow's nextChangeStartAt
// copies Issue.NextChangeStart.Head), and the start's caller then takes the head the start merge
// names at its attempt, else reads it from GitHub (the daemon's startMergedHead).
type StartAt struct {
	Bookmark   string `json:"bookmark"`
	Base       string `json:"base"`
	MergedHead string `json:"mergedHead,omitempty"`
}

func (SuperviseRequest) OutboxKind() OutboxKind { return OutboxKindSupervise }

// ReleaseStoppedStart is the start of a claim the project release stopped (stored suspended by
// `project_release`): resumed by rule (RuleResume), with no phase, task, entry or slot mark, so
// no phase or entry fence holds it and it waits for no slot. named is the claim the start names
// (SuperviseRequest.Claim, SuperviseClaimNamed's answer): empty for the role's own token. The
// boot starts with it each such claim of an issue in the workflow that works no open step of it
// (workflow's startStoppedClaim, which starts a phase owner with the work of the entry it is
// behind or, level with that entry, with its phase's resume task); a claim of an issue out of the
// workflow that the boot starts gets the start of the look, the retro or the retro's wake it was
// in (workflow.OutOfWorkflowStartOf) instead, and one that is both the look's role and the
// retro's agent gets both starts.
// The boot writes no start for a claim a queued start already covers (workflow's
// startReleaseStopped), so a queued start may be that claim's one start, and ended unrun it would
// leave the claim suspended with every delivery for it waiting (the daemon's bootStartComing). A
// next change raises the issue's generation and deletes no queued row, so such a start may also
// serve a generation, or a look, the issue has left. So each of six places that would end a start
// of such a claim unrun puts this start in its place, at the generation a start of its role serves
// then (Issue.GenerationOf):
//
//   - the outbox's phase fence and its entry fence, for a start they would finish other than one
//     queued for news alone (SuperviseRequest.News), which is never the claim's start (the
//     daemon's releaseStoppedStart, workflow.StartsWork);
//   - the outbox's generation fence and its look fence, for such a start of an issue in the
//     workflow whose tree runs, the claims the boot starts (the daemon's releaseStoppedInRun);
//   - Store.EnqueueStart, for a start of another claim (by role and named claim) that it takes
//     out, whatever its generation;
//   - and admission's repair, for a held start whose phase alone the issue has left (or, at the
//     phase step, its step: Issue.HoldsQueued), or of another generation of an issue in the
//     workflow whose tree runs (admit's finishFencedStarts).
func ReleaseStoppedStart(tree string, role claim.Role, named claim.Token, generation uint64) SuperviseRequest {
	return SuperviseRequest{Op: "start", Tree: tree, Role: role, Claim: named, Generation: generation, RuleResume: true}
}

// LevelResume identifies a resume of an entry the claim has already been given. Its row fences
// the entry, while the delivery carries entry zero.
func (r SuperviseRequest) LevelResume() bool { return r.ResumeTask && r.ResendEntry }

// SuperviseClaimNamed is the claim a supervise row of role on issue names for the claim token
// stands for (SuperviseRequest.Claim): none where token is role's own token (claim.NewToken), the
// claim a row that names none reads back as (SuperviseRequest.ClaimOf), so a row of a role's own
// claim carries no claim key, and token otherwise. It is the one rule of every row and fact that
// names a claim beside its role (HookPrompt, MergeForwardMessage, and intake's ClaimReady,
// ClaimFailed, RetryOrEscalate, RestartPhase and SessionLost). project is the project's token.
//
// An issue whose key claim.IsIssueKey refuses has no claim token at all (claim.NewToken refuses
// its key), so no claim of it is another claim of a role, and its rows name none. Every key
// Dispatch gives is an issue key; the record holds another only where a test wrote it (workflow's
// recordsSteps).
func SuperviseClaimNamed(project, issue string, role claim.Role, token claim.Token) (claim.Token, error) {
	if !claim.IsIssueKey(issue) {
		return "", nil
	}
	return token.NamedForRole(project, issue, role)
}

// rowClaimOf is the claim an outbox row of issue stands for: named where set, else role's own
// token, by the one rule of a supervise row's claim (claim.ResolveSlot), which refuses a named
// claim of another project.
func rowClaimOf(project, issue string, role claim.Role, named claim.Token) (claim.Token, error) {
	token, _, err := claim.ResolveSlot(project, issue, role, named)
	return token, err
}

// ClaimOf is the claim r, a supervise row of issue, stands for: the claim it names, else its
// role's own token (claim.NewToken), which a row of a role's own claim names none of
// (SuperviseClaimNamed). claim.ResolveSlot is the shared resolution and project check, which
// refuses a named claim of another project before any executor path acts on it. The record
// cannot know that project at enqueue. project is the project's token.
func (r SuperviseRequest) ClaimOf(project, issue string) (claim.Token, error) {
	token, _, err := claim.ResolveSlot(project, issue, r.Role, r.Claim)
	return token, err
}

// ClaimOrOwn is the claim a row or fact of role on issue that names named stands for: named, else
// role's own token (claim.NewToken), which every writer names none of (SuperviseClaimNamed), and
// which a row or fact written before it named claims stands for as well. project is the project's
// token.
func ClaimOrOwn(project, issue string, role claim.Role, named claim.Token) (claim.Token, error) {
	token, _, err := claim.ResolveSlot(project, issue, role, named)
	return token, err
}

// ClaimIssue is the issue a named claim (SuperviseRequest.Claim) must belong to: the issue its
// payload names (SuperviseRequest.Issue) where it carries one, as a pause_stop row keyed by the
// project does, else key, the row's own.
func (r SuperviseRequest) ClaimIssue(key string) string {
	return cmp.Or(r.Issue, key)
}
