package record

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
)

// OutboxKind names one durable side effect.
type OutboxKind string

// The kinds the outbox's rows carry. These constants are the one list of them: the store holds no
// list of kinds and takes a row of any kind (store migration 20261207062440_drop_outbox_kinds), so a
// new kind needs no migration. A new kind's payload type and that type's OutboxKind method go in a
// file of their own, record/outbox_<kind>.go, rather than after the last type of this file. Its
// constant, its lane's line in laneKinds and its decode case still join the lists in this file.
const (
	OutboxKindDispatchStatus   OutboxKind = "dispatch_status"
	OutboxKindDispatchMessage  OutboxKind = "dispatch_message"
	OutboxKindNotice           OutboxKind = "notice"
	OutboxKindControllerNotice OutboxKind = "controller_notice"
	OutboxKindSupervise        OutboxKind = "supervise"
	OutboxKindGateSeed         OutboxKind = "gate_seed"
	OutboxKindLingerClose      OutboxKind = "linger_close"
	OutboxKindIssueSuspend     OutboxKind = "issue_suspend"
	OutboxKindWorkspaceRemove  OutboxKind = "workspace_remove"
	OutboxKindIssueBranch      OutboxKind = "issue_branch"
	OutboxKindTaskBranch       OutboxKind = "task_branch"
	OutboxKindCheckWake        OutboxKind = "check_wake"
	OutboxKindCheckLook        OutboxKind = "check_look"
	OutboxKindCheckBound       OutboxKind = "check_bound"
	OutboxKindWaitDue          OutboxKind = "wait_due"
	OutboxKindRoleMessage      OutboxKind = "role_message"
	// OutboxKindCoreOutage opens or closes the project's one outage issue on Dispatch for a
	// composed-core outage obligation (CoreOutage, outbox_core_outage.go).
	OutboxKindCoreOutage OutboxKind = "core_outage"
	// OutboxKindCorePoint is one point of an obligation a composed core keeps, due at the point's
	// runner time, which the core's runner applies when it comes due (CorePoint,
	// outbox_core_point.go).
	OutboxKindCorePoint OutboxKind = "core_point"
	// OutboxKindTaskPullRequestsClose closes open pull requests of tasks of an issue: those of the
	// other tasks once the pull request of the task that merges has merged into a branch that is
	// not another issue's, or a later merge has carried its merge into another issue's branch on
	// to such a branch, and that of a task a later version of the plan removed
	// (TaskPullRequestsClose).
	OutboxKindTaskPullRequestsClose OutboxKind = "task_pull_requests_close"
	// OutboxKindTaskCopyRemove removes the working copy of a task that a later version of the
	// plan removed (TaskCopyRemove).
	OutboxKindTaskCopyRemove OutboxKind = "task_copy_remove"
	// OutboxKindPhaseEnded tells the worker of a parent the admission pass moved into
	// awaiting_children that its phase ended (PhaseEnded).
	OutboxKindPhaseEnded OutboxKind = "phase_ended"
	OutboxKindHookPrompt OutboxKind = "hook_prompt"
	OutboxKindUpdateAsk  OutboxKind = "update_ask"
	// OutboxKindIssueBundle is the kind of the idle release's workspace check
	// (IssueWorkspaceCheck). The check replaced the release's save of a bundle, and its kind keeps
	// the save's stored name, which this identifier spells: a row either release queued reads as
	// the first act of a release, so a row an earlier daemon queued before an upgrade runs as this
	// check, and a row this daemon queued before a rollback runs as that release's save, with no
	// migration of the outbox's kind check and no row left that one release cannot run.
	OutboxKindIssueBundle  OutboxKind = "issue_bundle"
	OutboxKindIssueRelease OutboxKind = "issue_release"
	// OutboxKindGatedStepsPublish uses the bare project key in the issue column (GatedStepsPublish).
	OutboxKindGatedStepsPublish OutboxKind = "gated_steps_publish"
	// OutboxKindProjectControllerPublish also uses the bare project key (ProjectControllerPublish).
	OutboxKindProjectControllerPublish OutboxKind = "project_controller_publish"
	OutboxKindClaimRelease             OutboxKind = "claim_release"
	// OutboxKindDesignGatesPublish publishes one issue's design-gate documents onto its Dispatch
	// row (DesignGatesPublish). Unlike the gated_steps_publish above it, this row's issue column
	// is an issue key like every other kind's.
	OutboxKindDesignGatesPublish OutboxKind = "design_gates_publish"
	// OutboxKindMergeQueueRead reads a pull request once after GitHub reported that it left the
	// merge queue (MergeQueueRead), and OutboxKindMergeQueueRemoval tells the issue's merger that it
	// left (MergeQueueRemoval).
	OutboxKindMergeQueueRead    OutboxKind = "merge_queue_read"
	OutboxKindMergeQueueRemoval OutboxKind = "merge_queue_removal"
	// OutboxKindPendingBasisSeed reads the ancestor's approval request a root's step waits on
	// (PendingBasisSeed), and OutboxKindReparentSeed the new Dispatch parent of a root that ran as
	// a tree of its own (ReparentSeed). Each applies what it read as a fact, as the gate seed
	// does.
	OutboxKindPendingBasisSeed OutboxKind = "pending_basis_seed"
	OutboxKindReparentSeed     OutboxKind = "reparent_seed"
	// OutboxKindDesignChanges reconciles one tree's news of its approved design
	// (DesignNewsReconcile): it reads what changed between the versions its holders took and the
	// versions approved now, and queues the starts that tell them. Its issue column is the tree's
	// root.
	OutboxKindDesignChanges OutboxKind = "design_changes"
	// OutboxKindRoleHoldersPublish publishes the role sessions of one issue whose claims hold their
	// roles onto its Dispatch row (RoleHoldersPublish).
	OutboxKindRoleHoldersPublish OutboxKind = "role_holders_publish"
	// OutboxKindStateChange, OutboxKindStateAdmission and OutboxKindStateBoot are the daemon's
	// state events (StateChange, StateAdmission, StateBoot), named as package stateevent names
	// them. Like gated_steps_publish, each row's issue column holds the bare project key, so a
	// project's state events run on one lane (LaneState).
	OutboxKindStateChange    OutboxKind = stateevent.KindChange
	OutboxKindStateAdmission OutboxKind = stateevent.KindAdmission
	OutboxKindStateBoot      OutboxKind = stateevent.KindBoot
	OutboxKindWorkerEvent    OutboxKind = "worker_event"
	// OutboxKindStepRecord writes one start or one end of a step of the issue onto Dispatch's
	// record of that step, or the rating a retro gave the plan onto the retro's record
	// (StepRecord).
	OutboxKindStepRecord OutboxKind = "step_record"
	// OutboxKindConflictConfirm reads a pull request's head again a minute after a first read
	// found it conflicting with its base (ConflictConfirm), and OutboxKindMergeForward carries one
	// message of a merge forward, the daemon's act on a confirmed conflict, to one role of the
	// issue (MergeForwardMessage).
	OutboxKindConflictConfirm OutboxKind = "conflict_confirm"
	OutboxKindMergeForward    OutboxKind = "merge_forward"
	// OutboxKindTestingHeadRead reads the pull request a testing move waits on from GitHub, where
	// the record holds it at another head than the tested one and no read of it was answered after
	// the tester's report (TestingHeadRead).
	OutboxKindTestingHeadRead OutboxKind = "testing_head_read"
	// OutboxKindTestingWaitBound is the bound of a testing move's wait (TestingWaitBound).
	OutboxKindTestingWaitBound OutboxKind = "testing_wait_bound"
	// OutboxKindPlanRecord writes the plan one run of the issue carries out onto Dispatch
	// (PlanRecord).
	OutboxKindPlanRecord OutboxKind = "plan_record"
	// OutboxKindAttestationRecord carries a task verdict to Dispatch (AttestationRecord).
	OutboxKindAttestationRecord OutboxKind = "attestation_record"
	// OutboxKindCloseRead reads Dispatch's states of an issue's checks, and its children, for the
	// judge of its close (CloseRead), and OutboxKindCloseWaitPublish writes the issue's stored wait
	// onto its document close-wait.md (CloseWaitPublish).
	OutboxKindCloseRead        OutboxKind = "close_read"
	OutboxKindCloseWaitPublish OutboxKind = "close_wait_publish"
	// OutboxKindMergeRead reads, outside the fact transaction, whether the work of a closed issue
	// whose record shows no merge (MergeHistoryPartial, MergeHistoryNone) merged, for the request
	// for new work that waits on it (MergeRead).
	OutboxKindMergeRead OutboxKind = "merge_read"
	// OutboxKindForwardMergeRead reads one pair through Dispatch outside the fact transaction.
	OutboxKindForwardMergeRead OutboxKind = "forward_merge_read"
	// OutboxKindRetroBound is the bound of a retro Legion runs after an issue's close, due
	// RetroAfterCloseBound after the retro's start (RetroBound): it ends a retro nobody reported.
	OutboxKindRetroBound OutboxKind = "retro_bound"
	// OutboxKindPullRequestLinkRead reads from GitHub a pull request that the issue links in
	// Dispatch, in its own repository (PullRequestLinkRead).
	OutboxKindPullRequestLinkRead OutboxKind = "pull_request_link_read"
	// OutboxKindPullRequestBranchRead reads from GitHub the open pull requests on each branch a
	// task of the issue holds, before the close of the last open pull request of the issue's set
	// that held its close is decided (PullRequestBranchRead).
	OutboxKindPullRequestBranchRead OutboxKind = "pull_request_branch_read"
	// OutboxKindStackedCarryRead reads from GitHub whether the merge of an issue's task that
	// merges into its default branch holds the commit at which a done issue's production check
	// waits on a branch of another task of that issue (StackedCarryRead).
	OutboxKindStackedCarryRead OutboxKind = "stacked_carry_read"
	// OutboxKindAgentMessage is for giving an agent of the issue whose claim the daemon released
	// a message its answer loop does not answer for it, waking the claim for it (AgentMessage).
	OutboxKindAgentMessage OutboxKind = "agent_message"
	// OutboxKindCapPrompt is a kept prompt to one agent of a task (CapPrompt): an attestation
	// message to a task's agent (workflow's tellInputHead, clarifyAttestationFailure, and the
	// workflow core's late_review), which the outbox publishes with keep, as it publishes a hook
	// prompt.
	OutboxKindCapPrompt OutboxKind = "cap_prompt"
	// OutboxKindGatewayClass writes or removes the gateway-class mark and its fencing counter on
	// one Sandbox pod template (GatewayClass).
	OutboxKindGatewayClass OutboxKind = "gateway_class"
)

// OutboxLane is which executor runs a kind. The outbox runs ten lanes side by side. State and
// worker each run per project. The lifecycle lane runs the rows that start, stop and
// tidy the issue's roles and their resources, one at a time in the order they were queued: each
// assumes the state its predecessor leaves (a start after the branch it waits for, a workspace
// removal after the suspend that stopped the roles). It also carries the production check's rows
// (check_wake, check_look, check_bound), which start and end the checking role's looks in order
// with the starts and suspends they queue, and the bound of a retro after a close (retro_bound),
// which ends that retro in order with the start that delivered it. The board lane runs the
// issue's Dispatch writes and notice publishes beside them, so a status write or a notice never
// waits behind a start pulling an image, and a slow publish never holds a stop back. It carries
// the deployment's gated-steps publish too, addressed like each state row (LaneState) to the bare
// project key, so that write runs on a board lane of the project's own, behind none of any
// issue's rows and holding none of them back. It runs as well the bound of a testing move's wait
// (testing_wait_bound), whose only act is the architect's notice: on the role-message lane it would
// hold the issue's pod for the whole bound (store's idleWaitingKinds). The role-message lane runs
// the kinds the daemon addresses to one role of the issue on that role's own topic: the end of a
// parent's phase that
// its open children stopped, which goes to that phase's worker (phase_ended), a hook's words,
// which go to a phase worker (hook_prompt), a kept prompt to one agent of a task, the review round
// cap's among them (cap_prompt), the message that tells the merger its pull request left the merge
// queue (merge_queue_removal), the messages of a merge forward, which go to the
// role asked to merge and to the worker of the phase the issue stays in
// (merge_forward), an update round's ask, which goes to any role whose process runs in the
// issue's pod, its architect included (update_ask), and a message for an agent whose claim the
// daemon released that the answer loop does not answer for it (agent_message). It also runs the
// three reads of GitHub that come before a message: the read before a merge-queue removal's
// message (merge_queue_read), the second read of a head a first read found conflicting, whose
// confirmation is what writes a merge forward's messages (conflict_confirm), and the read of the
// pull request a testing move waits on, whose end at its bound tells the architect
// (testing_head_read). It is a lane of its
// own because the board lane's architect notices are ordered among themselves and one of them
// waits for as long as its architect holds no role (the daemon's errNoticeWaits): a worker told
// that its open children ended its phase, a role given the words a hook fired on a move back or
// the cap's prompt, told that its pull request left the merge queue, asked to merge the base
// forward or to hold while that merge runs, asked to get ready for the replacement of its pod, or
// given a message that came for it while it was released must hear it while that is news, not
// after whatever the architect that owns its issue is owed.
// The claim lane runs the release of an issue's Dispatch claim (claim_release) on a lane of its
// own, because that row may wait up to an hour on a holder that has not stopped, and an hour of
// waiting on one issue's claim must delay no status write and no notice of that same issue, which
// is what a place on the board lane would cost it.
// The documents lane runs the reconcile of a tree's news of its approved design (design_changes),
// which reads Dispatch for what changed between two versions of a gated document, on a lane of its
// own: on the lifecycle lane that read would hold every start, stop and suspend of the tree's
// root behind it, and on the board lane it would wait behind a notice that waits as long as its
// architect holds no role, while the news it sends is owed to every holder of the tree. It also
// runs the read of an issue's checks for the judge of its close (close_read), a read of Dispatch
// that writes nothing there and must not wait behind such a notice either. The close read also
// reads GitHub's merged pull request where the issue's merge snapshot is not complete
// (Merge.Complete), and applies it as a fact. It also runs the read of whether a closed issue's
// work merged (merge_read), which reads Dispatch and GitHub and applies what it read as a fact, as
// the close read does. The document that says what the close waits for (close_wait_publish) is a
// write of the issue's Dispatch row, so it runs on the board lane among the issue's other writes,
// ahead of the status write of its close.
// It also runs forward_merge_read, a bounded Dispatch computation that records its answer and
// starts no role or workflow move, and the read of whether the merge of an issue's task that
// merges holds the change a done issue's production check waits for (stacked_carry_read), which
// reads GitHub and applies what it read as a fact, as the merge read does, and speaks to no role.
// The record lane runs the writes of the records of the issue's work — each step's record and the
// rating a retro gave the plan (step_record), and the plan of each run (plan_record) — on a lane of
// their own, so a Dispatch that is slow to take a record, or one that backs a record off until it
// has the route, delays no status write, notice or start of that issue: a record is history, and
// the work it records never waits for it.
// The core-point lane runs the points of the obligations a composed core keeps (core_point), each
// due at its point's runner time, on a lane of its own: a point must be applied within the runner's
// allowance of its time (ten seconds, internal/core/daemon's DefaultLimits Runner), so it may not
// wait behind a start pulling an image on the lifecycle lane, nor behind a notice whose architect
// holds no role on the board lane, and it holds none of those back. The lane's timer is armed for
// its next row's next_at, so a point runs at its time, and the outbox's first sweep after a boot
// runs each point that came due while the daemon was down.
//
// The state lane (LaneState) runs the daemon's state events (state_change, state_admission,
// state_boot), and it is a project's lane, not an issue's: every state row carries the bare
// Dispatch project key in its issue column, as the gated-steps publish does, so a project has
// exactly one state lane. Each row takes its sequence when its transaction commits
// (OutboxRow.StateSeq), and the lane publishes the rows strictly in that order (store.go's
// outboxInOrder), since Dispatch reads the sequence for gaps and lanes that ran side by side, one
// per issue, would publish out of sequence. So a state row that fails holds every later state row
// of its project until it is published, but for one the listener refuses the same way however
// often it is sent: internal/daemon's settle finishes that row, logged (permanentRefusal,
// finishRefused), and the rows after it run.
//
// The worker lane (LaneWorker) runs the worker events (worker_event): each launch, prompt, prompt
// result and end of a worker session, and each release of its pod. It publishes them to a topic of
// their own (notify.WorkerTopic), separate from the state lane, so the state lane's readers read
// its messages unchanged; no consumer of the daemon subscribes to the worker lane. Like the state
// lane it is a project's lane, not an issue's: every worker row carries the bare Dispatch project
// key in its issue column (internal/daemon's queueWorkerEvent), and a worker row waits while an
// older worker row of its project is in the outbox (store.go's outboxInOrder), so a project's
// worker lane publishes its rows one at a time, in id order among committed rows.
//
// The gateway-class lane (LaneGatewayClass) runs the writes of the gateway-class mark and its
// fencing counter onto a Sandbox pod template (gateway_class). It is a lane of its own so a mark
// update waits behind no launch, suspend or seed of the lifecycle lane and no Dispatch write of the
// board lane; it starts no turn, so a project's pause never holds it. Rows targeting an issue of
// this project are keyed by that issue, and rows targeting the controller, another project's issue
// or a Sandbox by name are keyed by the bare project key (GatewayClassKey).
type OutboxLane string

const (
	LaneLifecycle    OutboxLane = "lifecycle"
	LaneBoard        OutboxLane = "board"
	LaneRoleMessage  OutboxLane = "role_message"
	LaneClaim        OutboxLane = "claim"
	LaneDocuments    OutboxLane = "documents"
	LaneRecord       OutboxLane = "record"
	LaneState        OutboxLane = "state"
	LaneWorker       OutboxLane = "worker"
	LaneCorePoint    OutboxLane = "core_point"
	LaneGatewayClass OutboxLane = "gateway_class"
)

// laneKinds is each lane's kinds in the order LaneKinds lists them. Every OutboxKind is in exactly
// one lane (TestEveryOutboxKindIsInExactlyOneLane). The three seeds — the gate's, a pending
// basis's and a re-parented root's — each read Dispatch and apply what they read as a fact, and
// run on the lifecycle lane together.
var laneKinds = map[OutboxLane][]OutboxKind{
	LaneLifecycle:    {OutboxKindSupervise, OutboxKindIssueSuspend, OutboxKindIssueBundle, OutboxKindIssueRelease, OutboxKindLingerClose, OutboxKindWorkspaceRemove, OutboxKindGateSeed, OutboxKindPendingBasisSeed, OutboxKindReparentSeed, OutboxKindIssueBranch, OutboxKindTaskBranch, OutboxKindTaskPullRequestsClose, OutboxKindTaskCopyRemove, OutboxKindCheckWake, OutboxKindCheckLook, OutboxKindCheckBound, OutboxKindRetroBound, OutboxKindWaitDue},
	LaneBoard:        {OutboxKindDispatchStatus, OutboxKindDispatchMessage, OutboxKindNotice, OutboxKindControllerNotice, OutboxKindRoleMessage, OutboxKindGatedStepsPublish, OutboxKindProjectControllerPublish, OutboxKindDesignGatesPublish, OutboxKindRoleHoldersPublish, OutboxKindCloseWaitPublish, OutboxKindCoreOutage, OutboxKindTestingWaitBound},
	LaneRoleMessage:  {OutboxKindPhaseEnded, OutboxKindHookPrompt, OutboxKindCapPrompt, OutboxKindUpdateAsk, OutboxKindMergeQueueRead, OutboxKindMergeQueueRemoval, OutboxKindConflictConfirm, OutboxKindTestingHeadRead, OutboxKindMergeForward, OutboxKindPullRequestLinkRead, OutboxKindPullRequestBranchRead, OutboxKindAgentMessage},
	LaneClaim:        {OutboxKindClaimRelease},
	LaneDocuments:    {OutboxKindDesignChanges, OutboxKindCloseRead, OutboxKindMergeRead, OutboxKindForwardMergeRead, OutboxKindStackedCarryRead},
	LaneRecord:       {OutboxKindStepRecord, OutboxKindPlanRecord, OutboxKindAttestationRecord},
	LaneState:        {OutboxKindStateChange, OutboxKindStateAdmission, OutboxKindStateBoot},
	LaneWorker:       {OutboxKindWorkerEvent},
	LaneCorePoint:    {OutboxKindCorePoint},
	LaneGatewayClass: {OutboxKindGatewayClass},
}

// LaneOf is the lane that runs kind.
func LaneOf(kind OutboxKind) OutboxLane {
	for lane, kinds := range laneKinds {
		if slices.Contains(kinds, kind) {
			return lane
		}
	}
	return ""
}

// LaneKinds is the kinds lane runs, in a fixed order; nil for a lane that is not one.
func LaneKinds(lane OutboxLane) []OutboxKind {
	return slices.Clone(laneKinds[lane])
}

// OutboxLanes is every lane the outbox's rows run on (OutboxLane), in name order: the lanes
// laneKinds holds, so a reader that needs every lane, or every kind, takes them from here rather
// than from a list of its own, which a new lane would leave short.
func OutboxLanes() []OutboxLane {
	return slices.Sorted(maps.Keys(laneKinds))
}

// HeldByProjectRelease is whether a project release holds an outbox row of payload until the
// daemon's next boot: the outbox answers such a row a wait, and it runs
// once the boot has ended the release and started again the claims the release stopped. A held
// row is one that would start or prompt a role, which a released daemon does for nobody:
//
//   - a supervise row that starts a role (op `start`: a start, a resume, a retry, a phase's task,
//     a start queued for news of the approved design alone (SuperviseRequest.News), the launch
//     a project pause owed a role it stopped, WakeKind pods.WakePause, and the two starts of a
//     retro after a close, its agent's (SuperviseRequest.RetroRun) and the wake of its tree root's
//     architect for its finding (SuperviseRequest.RetroWake)) or stops one for an idle release
//     (op `release`, whose release the project release took over);
//   - the rows that publish to a role or its architect, each of which prompts a turn or waits for
//     a released pod to come back: notice (the architect's notices of a root's design-gate basis
//     and of a parent's wait on its children, resting-root, basis-ended, basis-changes-requested,
//     awaiting-children and retro-held, among them), controller_notice of a wake or an escalation
//     (a project pause's project-paused and project-resumed notices among them), role_message,
//     phase_ended (the end of a parent's worker's phase, which wakes a released role as a hook
//     prompt does), hook_prompt, cap_prompt (a kept prompt to one agent of a task, the review
//     round cap's or an attestation message, kept as the hook prompt is), agent_message (a message
//     to an agent whose claim the daemon released, which wakes that claim), merge_queue_removal
//     and merge_forward, and the two reads of GitHub whose answers write such a message:
//     merge_queue_read, which writes that removal's message, and conflict_confirm, whose
//     confirmation writes a merge forward's messages;
//   - the production check's rows, which start and end the checking role's looks: check_wake,
//     check_look and check_bound;
//   - the time of a worker's declared wait (wait_due), whose fact ends the wait and hands the
//     worker the task of its wait's time or wakes its released pod for it;
//   - the idle release's own workspace check and teardown (issue_bundle, issue_release), and the
//     workspace check of a left pod's close, of the same kind, which the project release took over;
//   - an update round's ask (update_ask), but for the asks of the daemon's own release
//     (releaseRound, the round its asks ride, while it runs and once it finished; "" before its
//     record committed, which holds every ask).
//
// A held row spends no attempt, and nothing of its executor runs, so nothing ends it while the
// release holds it, a hook prompt's, a phase-ended message's or a cap prompt's hour
// (internal/daemon's keptRoleMessageEnded) included. At the next boot it runs as any row of its
// kind. One for a role the release stopped that the boot starts again waits for that start until
// its session holds the role again, and the hour cannot end it while that start is coming (the
// daemon's wakeComing and bootStartComing); its hour then runs from that session's ready. For any
// other role the release's time counts toward the hour.
//
// Every other row runs: a controller notice of an alert (ClassAlert: claim-write-refused,
// session-store-fault, worker-stalled and stall-stopped), which prompts no role and goes to the
// deployment's alert route while the release runs, where a route with a topic posts it and one
// with no topic logs it as undelivered (internal/daemon's outbox.controllerNotice); the Dispatch
// writes and publishes (dispatch_status, dispatch_message, gated_steps_publish,
// project_controller_publish, design_gates_publish, role_holders_publish and close_wait_publish;
// a claim the release stops holds its role (supervise.HoldsRole), so its stop queues no
// publication and Dispatch's set names its session through the release and the boot's start of
// it), the project's state events
// (state_change, state_admission and state_boot on the state lane, which publish what Dispatch
// observes, the claims the release stops among it, and which a held row would hold every later
// event of the project behind), the writes of an issue's step records and of the plan its run
// carries out (step_record, plan_record), the release of a Dispatch claim (claim_release: the
// move's, the boot pass's, and the one a claim write queues for a session it left behind, which
// starts no role either; a claim the release stops keeps its session, so its stop leaves no
// session behind, and a left session's row that finds a stopped claim naming that session as its
// current one leaves the Dispatch claim to it, works-now), the reconcile of a tree's news of its
// approved design (design_changes), which reads Dispatch and writes the news record, the read of
// an issue's checks for its close (close_read), the read of whether a closed issue's work merged
// (merge_read), the read through Dispatch of whether a head seen in merging is a forward merge
// alone (forward_merge_read), which records its answer and queues nothing, and the three reads of
// GitHub for an issue's pull requests, of one its issue links in Dispatch (pull_request_link_read),
// of the open ones on each branch a task of it holds (pull_request_branch_read) and of whether a
// merge into its default branch holds the change a done issue's production check waits for
// (stacked_carry_read), each of which applies what it read as a fact, a supervise
// row that stops a role (op `suspend`, `issue_close`, `tree_close`, a stopped task's `step_stop`,
// and a project pause's `pause_stop`, which stops a live role and keeps its session, phase and
// task, and stops nothing once its pause has ended), the retirement of the task of a phase the
// workflow stopped (op `retire_task`) or of a look that ended (op `retire_look`), each of which
// writes the claim's record alone while the release holds, since the machine hands no claim
// anything then (supervise.Deps.ProjectReleaseHolds), an
// issue's pod deleted after its close (issue_suspend), a linger's close and its workspace's
// removal (linger_close, workspace_remove), the removal of the working copy of a task a later
// version of the plan removed, on the daemon's host (task_copy_remove), the close of open pull
// requests of tasks of an issue on GitHub (task_pull_requests_close), the bound of a retro after a
// close (retro_bound), which ends a retro nobody reported and starts no turn, a gate's seed
// (gate_seed), the two reads of Dispatch for a root's design-gate basis and for a re-parented root
// (pending_basis_seed, reparent_seed), each of which applies what it read as a fact, and an
// issue's branch and the branch of a task of its plan (issue_branch, task_branch). None of them
// makes a pod or prompts a role, and a start or a notice one of them queues is a row this holds. A
// `pause_stop` that runs while the release holds suspends a role the release has not stopped yet
// with the idle release's source, which the release's own suspension then takes over
// (supervise's suspensionRank), and leaves a role the release stopped as it stands, ending its
// stop as taken over (internal/daemon's pauseStopAnswered).
func HeldByProjectRelease(payload OutboxPayload, releaseRound string) bool {
	switch value := payload.(type) {
	case SuperviseRequest:
		return value.Op == "start" || value.Op == "release"
	case UpdateAsk:
		return releaseRound == "" || value.Round != releaseRound
	case ControllerNotice:
		class, _ := ControllerNoticeClass(value.Kind)
		return class != ClassAlert
	}
	switch payload.OutboxKind() {
	case OutboxKindNotice, OutboxKindRoleMessage, OutboxKindAgentMessage, OutboxKindPhaseEnded, OutboxKindHookPrompt, OutboxKindCapPrompt,
		OutboxKindMergeQueueRead, OutboxKindMergeQueueRemoval, OutboxKindConflictConfirm, OutboxKindMergeForward,
		OutboxKindCheckWake, OutboxKindCheckLook, OutboxKindCheckBound, OutboxKindWaitDue, OutboxKindIssueBundle, OutboxKindIssueRelease:
		return true
	}
	return false
}

// roleWaitKinds is the one list of the kinds whose row publishes a message to one role's Envoy
// topic (WaitsForRole).
var roleWaitKinds = []OutboxKind{
	OutboxKindNotice, OutboxKindControllerNotice, OutboxKindMergeQueueRemoval, OutboxKindMergeForward,
	OutboxKindHookPrompt, OutboxKindPhaseEnded, OutboxKindCapPrompt, OutboxKindRoleMessage, OutboxKindUpdateAsk,
}

// WaitsForRole is whether a row of kind publishes a message to one role's Envoy topic: an
// architect's notice, a controller's notice, the merger's message that its pull request left the
// merge queue, a merge forward's message, a hook's words, the end of a phase, a review cap's
// prompt, a role message (a merge-conflict notice among them) and an update round's ask. Every
// other kind publishes to no role and answers false. internal/daemon's settle reads it to end, at
// that run, a row whose message the listener refused for the message itself (messageRefused,
// permanentRefusal, finishRefused).
func (k OutboxKind) WaitsForRole() bool {
	return slices.Contains(roleWaitKinds, k)
}

// LaneKey names one lane of one issue.
type LaneKey struct {
	Issue string
	Lane  OutboxLane
}

// SeedStep names the step of an issue one seed reads, and the seed's kind: OutboxKindGateSeed or
// OutboxKindPendingBasisSeed (Store.QueuedSeedSteps).
type SeedStep struct {
	Issue string
	Kind  OutboxKind
	Step  DesignStep
}

// HeldRow is a due lifecycle row its lane cannot run yet: WaitsOn is the id of the row of its issue
// under the live lease it waits behind (Store.HeldRows).
type HeldRow struct {
	OutboxRow
	WaitsOn int64
}

// pauseHold is one shape of outbox row a project's pause holds: every row of kind, or, where op
// is set, the rows of kind whose supervise op is op.
type pauseHold struct {
	kind OutboxKind
	op   SuperviseOp
}

// pauseHolds is the one list of the rows a project's pause holds: every row that launches a role,
// hands it a task or a message, or starts or ends a production check's look.
// Those are a supervise row whose op is `start`, an architect's
// notice (which resumes a released architect, the daemon's wakeForDelivery), the seven messages to
// one role (phase_ended, hook_prompt, cap_prompt, role_message, update_ask, merge_forward, and
// agent_message), the merger's merge-queue message, the three rows of a production check
// (check_wake, check_look, check_bound), and the time of a worker's declared wait (wait_due), whose
// fact hands the worker
// the task of its wait's time or wakes its released pod for it: a wake of a role the pause stopped
// waits for the resume, as each task and notice of such a role does, and the wait stands until
// then. Every other row runs while the project is paused: the stops (a supervise row of
// any other op, issue_suspend, issue_release, and the bound of a retro after a close, retro_bound,
// which ends a retro nobody reported and starts no turn), a supervise row that takes back a
// stopped phase's task (`retire_task`) or an ended look's task (`retire_look`), the reads and
// writes of Dispatch (the gate, pending-basis and re-parent seeds among them), the reconcile of a
// tree's news of its approved design (design_changes), which reads Dispatch and writes the news
// record and tells a role only by a news-only start, which is a start this list holds, the
// controller's notices (controller_notice), since the pause never holds the controller, and the
// state events (LaneState), since a pause's own claim moves are changes
// Dispatch observes. A state row carries the bare project key, which the pause's project scope
// matches, so it runs through the pause only because its kind is none of these.
// A forward_merge_read also runs through a pause: its fact records an answer and starts no turn.
// So does a core_point: its run applies an obligation point's event in the core and starts no
// turn; of what that event queues, the owner's notice is a notice, which this list holds, and the
// alert point's message on its issue (a Dispatch write) and its alert (a controller_notice row of
// the alert class), and the outage join, run through the pause as they do for every obligation.
//
// The outbox's claim reads the list as SQL literals (store.go's outboxPauseFree, built from it),
// so DueRows, ClaimRow, HeldRows and PauseHeldRows hold exactly these rows, and the resume marks
// exactly these rows with the pause it ends (MarkPauseHeldRows).
// TestEveryOutboxKindIsHeldOrNotHeldByAPause names every kind the lanes run as held or not held,
// so a kind added to a lane fails it until somebody decides which it is.
var pauseHolds = []pauseHold{
	{kind: OutboxKindSupervise, op: "start"},
	{kind: OutboxKindNotice},
	{kind: OutboxKindPhaseEnded},
	{kind: OutboxKindHookPrompt},
	{kind: OutboxKindCapPrompt},
	{kind: OutboxKindRoleMessage},
	{kind: OutboxKindUpdateAsk},
	{kind: OutboxKindMergeForward},
	{kind: OutboxKindMergeQueueRemoval},
	{kind: OutboxKindAgentMessage},
	{kind: OutboxKindCheckWake},
	{kind: OutboxKindCheckLook},
	{kind: OutboxKindCheckBound},
	{kind: OutboxKindWaitDue},
}

// PauseHeldRow is one row a project's pause holds, as the state lists it and the resume logs it
// (Postgres.PauseHeldRows, Postgres.MarkPauseHeldRows). Claim is the claim the row is for where
// the row names one, and empty where it names none: an architect's notice goes to the architect
// that owns its issue when it runs (the daemon's readNoticeRoute walks the tree for it), and a
// production check's rows name no role. WaitedSeconds counts from the moment the row came due
// (next_at), as api.HeldOutboxRow's do in the state.
type PauseHeldRow struct {
	OutboxRow
	Claim         claim.Token
	WaitedSeconds int64
}

// OwedStart is one pending worker start that waits for its issue's admission slot
// (SuperviseRequest.NeedsSlot) and that no live lease holds, as the waiting line orders it: the
// row's own creation time and its id. That pair is the line's ordering key because it is durable
// — the transition wrote the row in its own transaction, and a restart finds it exactly where it
// was — and because it is already the order the issue's work came back in, which is the order the
// line gives those issues their slots back (Waiting). The role, phase and generation the row
// serves travel with it so that the one read also answers admission's repair of a row that has
// outlived the fences the outbox would have run it under, and LeaseToken with them: a row whose
// lease has lapsed is still owed, and that repair must name the token the dead lane left to
// finish it (Store.FinishOutbox).
type OwedStart struct {
	Issue     string
	CreatedAt time.Time
	ID        int64
	// WriteMark is the number outbox_write_mark_seq handed the write that last put this payload
	// in the row: the insert that queued it, which takes one through the column's own default,
	// whether that insert is an issue's first start or the one written in place of the start it
	// already owed (Store.EnqueueStart). It is the row's side of the stop rule, which weighs it
	// against the mark a claim's retirement took (store's putClaim) to tell a start written
	// after the stop from one the stop outlived (admit's stopOutlivedStart). The created_at
	// cannot do that work: a start written in place of an owed one carries that row's
	// created_at, which is how the issue keeps its place in the line.
	WriteMark  int64
	Role       claim.Role
	Phase      phase.Phase
	Generation uint64
	LeaseToken string

	// Claim is the actual claim named by the queued payload, resolving an empty claim to the
	// role's own token. Stands is the shared task/run fence read from that same payload and the
	// stored open runs (queuedStartStandsSQL), not the issue's aggregate phase.
	Claim  claim.Token
	Stands bool
	// OwedEffect is the workflow core's owed effect the row carries (SuperviseRequest.OwedEffect),
	// 0 for none: a writer that finishes the row unrun tells the core (workflow's
	// OwedStartFinished), which would otherwise owe the start for good.
	OwedEffect int64
}

// OutboxPayload is the sealed vocabulary of payloads a workflow may enqueue.
type OutboxPayload interface{ OutboxKind() OutboxKind }

// artifactSlug is the grammar of a Dispatch slug, which every reader of a dispatch:// link spells.
var artifactSlug = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// CatchUpHeldAt is the moment a catch-up the wake pacing holds is written at, in its row's
// next_at and in its notice's PacedAt: a moment no clock of this daemon reaches, which is the row
// having no due moment until the pacer lets it out (ReleaseHeldCatchUp). A place in the pacing's
// queue has no moment of its own until then, and the row has to stand
// in the outbox meanwhile, so that a restart finds it and joins it to the queue again (the
// daemon's catchUpPacing). The outbox runs a row only once it is due, so no lane takes a held row
// up, and a reader of a notice's due moment that meets this one (CatchUpIsHeld) reads the pacer's
// estimate for the row's place instead (the daemon's pacedCatchUps and deliverNotice).
var CatchUpHeldAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// mergeForwardRoles is Legion's roles each step of a merge forward may go to: the ask to the
// implementer, or in merging to the merger, whose merge it is; the hold to a worker of the phase
// the issue stays in that is neither the role asked, whom the ask tells, nor the architect, whom
// the checks-red notice tells; the landed to the worker of that phase, the merger included, which
// in merging made the merge and learns from it to merge the new head as MergedHeadApproval says;
// the review, which nothing writes, to the reviewer; and the withdrawal to the implementer, whose
// ask the merger's ends. The
// hold and the landed go to each role that works the head in the
// workspace every role of the issue shares: the planner, whose step may follow the implementer's,
// the tester, the reviewer, and the merger, which is held in merging while another role's merge
// forward of the head stands (MergeForwardHolds, which names the worker a hold told to wait).
var mergeForwardRoles = map[MergeForwardStep][]claim.Role{
	MergeForwardAsk:       {claim.RoleImplementer, claim.RoleMerger},
	MergeForwardHold:      {claim.RolePlanner, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger},
	MergeForwardLanded:    {claim.RolePlanner, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger},
	MergeForwardReview:    {claim.RoleReviewer},
	MergeForwardWithdrawn: {claim.RoleImplementer},
}

// mergeReadRequesters are who may ask for the request a merge read waits on.
var mergeReadRequesters = []claim.Role{RequesterPerson, claim.RoleController, claim.RoleArchitect}

// validNoticeKinds is every notice kind the daemon publishes, which is also every kind a row may
// decode as (DecodeOutboxPayload) and every kind the validation accepts: a kind reaches the
// outbox only by being on this list, since validNoticeKind decides from it alone and NewOutboxRow
// refuses a notice of any other kind. It is a list rather than a switch so a test can range over
// it, and a kind added here turns up as a row that test is missing rather than as a kind nobody
// checked. `ready-refused` is not one of them: READY went with the daemon's merge, so nothing
// writes the kind, and migration 20261029120800 deletes every row an older daemon left carrying
// it, in the same migration that drops the four merge kinds from this list.
//
// `worker-stalled` is what the daemon's stall backstop did to a worker whose agent stopped
// stepping, with the task it was serving still owed (internal/daemon's backstopStalledTurns),
// which is a fact of that worker's issue and so the issue's architect's to read, as
// `worker-died` is. What it did is usually the turn ended and the session brought back; where
// the wake pacing parked the relaunch, it is the task taken back with that launch queued and
// the stalled process still running until the launch's turn, which the notice names. The notice
// says what became of that stalled process as well, where the end let it go: that it was
// stopped, or that the runtime did not confirm the stop and it may be running still
// (internal/daemon's stallBackstopEnds, stallStopClause).
//
// `worker-silent` is the worker that stopped between turns rather than inside one: its process
// is up, it holds no task, and its agent has not stepped for longer than the bound the
// deployment sets (`worker_silence_minutes`), so nothing in the daemon and nothing in that
// process will prompt it (workflow's SilentPhaseWorker, workerSilent). It is that worker's
// issue's architect's to read, as `worker-stalled` is, and it says what the daemon wrote about
// it, by the phase entry the role's phases row names: the start row that sends that entry's own
// work to a claim behind it, or the phase's task again to a claim level with it (workflow's
// repairSilence, workerSilentDid).
//
// `worker-background-stalled` tells the issue's architect about a prolonged activity hold:
// workflow's workerBackgroundStalled writes it when a worker waits on its own background work.
// The notice does not release the hold.
//
// `provider-errors` is a claim whose turns have ended six times in a row in an error the model's
// provider returned (supervise's tellOfProviderErrors). It is told to an architect and to the
// controller, the controller's copy in a row of its own (ProviderErrorsNotice); internal/daemon's
// providerErrorRunReached says which architect, and for which run none (NoticeStartsAtParent).
//
// `claim-write-refused` is a claim write the store refused for good (supervise's refusedWrite and
// fault.ClaimWrite): the store, the server or the driver judged the row the daemon's memory
// held, so the daemon put the claim back to the row the store holds and asks the agent for its
// state. Workflow's claimWriteRefused writes it, in the fact that internal/daemon's
// claimWriteRefused applies once for each claim, generation, SQLSTATE and constraint, so a second
// refusal of the same claim with the same key tells nobody, also after a restart. It reaches the
// architects a provider-errors notice reaches, and the controller in a row of its own
// (ClaimWriteRefusedNotice): a phase worker's claim tells the architect that owns the issue, the
// tree root's architect's own claim tells no architect, and a child's own architect's claim tells
// the architect above that child (NoticeStartsAtParent). Its reason names the claim, the store
// call, the stored and the refused state, the SQLSTATE and the constraint, or the store's rule word
// where the store refused the write itself — before it sent a statement, or as a retirement over
// another delivery in the claim's row — and says what the architect and the controller do. No
// earlier release decodes it, so a rollback deletes its unsent rows first.
//
// The three basis notices (basisNoticeKinds) are of a root's design-gate step on an ancestor's
// approval: `basis-ended` tells a root's architect that its step's wait on
// the ancestor's approval request has ended, and what ended it; `basis-changes-requested` tells a
// root's architect, and the ancestor's, of a person's changes request on the ancestor's version
// an open step rests on; and `resting-root` tells the ancestor's architect that a root's step
// rests on it.
//
// `awaiting-children` tells a parent's architect that the parent entered awaiting_children in place
// of a phase start, because a Dispatch child of it is open (workflow's awaitChildren):
// the start it holds, each open child and what ends the wait. It replaces the phase-finished
// notice that start would have sent, and carries that notice's summary.
//
// `task-stopped` is a task stopped where it stands, its issue held: by its owner's stop_task
// (workflow's taskStopped), whose notice names the architect that made the call (StoppedBy) and
// reaches the issue's architect only when that is another claim (the daemon's deliverNotice);
// or by a failed step that no step before it of the type implementation can take the work back
// from (workflow's stopUnreturned); or by a step whose role the plan in force defines on a model
// the deployment no longer lists, stopped on a move onto it, at the daemon's boot or kept stopped
// at a person's todo (workflow's lostStop), whose notice names that role. The task's owner reads which task, and which step,
// which architect or which role, in its reason.
//
// `retro-held` is a parent whose task's last step is not the owner's acceptance, held before its
// retro because it passed its last step, or moved back out of merging, while a hold on its
// acceptance holds it: issues beneath it whose work has still to happen (WorkBeneath), roots that
// rest on its approval still in the workflow, or its open Dispatch children (workflow's retroHeld,
// retroHeldNotice; HoldForChildren). Its reason names the move that entered the hold, each issue
// of the first of them that holds it and what starts the retro: none of them holding it any longer
// (workflow's StartHeldRetro). It is told once for each of the three holds and each run of the
// retro (workflow's tellRetroHeld).
//
// `plan-not-taken` tells the architect which plans the first step passed over and which plan it
// chose (workflow's tellPassedOver and tellNotTaken). If passing over a plan would discard work,
// the notice instead explains why Legion kept it (applyFirstPlan). For a default-step group,
// the notice explains either why the default steps ran or why Legion kept the owner plan.
//
// `session-forgotten` tells the architect the daemon left the old session intact. It could not be
// resumed by ID, could not be resumed in the required workspace, or does not match the launch's
// backend or Claude Code role (workflow's sessionLost).
//
// `next-change-workspace` is a next change's branch or working copy the owning architect must look
// at before the change's work can go on: a branch tip that is neither the merged head nor a commit
// the merged head holds, and does not hold the base, which the daemon left where it stands
// (internal/daemon's startBranchAtBase, branchLeftNotice); a start of the change that knows no head
// of the merge its branch starts from, which waits until that head is recorded or read
// (internal/daemon's noStartMergedHead). No earlier release
// decodes it, so block A of the done-by-checks migration deletes its unsent rows.
//
// `close-waits`, `check-failed`, `check-unknown`, `defect-reported`, `next-change`,
// `close-wait-no-result`, `close-wait-standing` and `checks-unapproved` are the owning
// architect's notices of an issue that waits for its checks after its merge, and of the next
// changes that wait starts. No earlier release decodes any of them, so block A of the
// done-by-checks migration deletes their unsent rows.
//
// `pr-merged-into-base` is written by workflow's merged when an issue's pull request merges
// into a base that holds no merge of the issue (workflow's Engine.OtherIssueBase): another Legion
// issue's branch, a non-default branch recorded as the head of another issue's pull request in the
// same project and repository, or one whose name is another issue's Legion branch, whether or not
// that issue has a pull request yet, or any join branch, the issue's own among them. The merge of
// the issue's own pull request closes no issue
// and moves no phase; the merge of a pull request the issue links holds its close no longer, so
// the close is judged again. The notice tells the architect
// above a child, or a root's own architect, what the merge means for the issue and its production
// check. Workflow's strandedNotice writes it too, at an issue's close or at a merge its production
// check waited for, where the change of the issue's merge went on into a join branch and stays
// there, so no production check opens or waits for it; and workflow's tellUnshownCarry, at the
// merge of another issue's task that merges into its default branch, where that merge is not shown
// to hold the change a done issue's production check waits for on a branch of another task of that
// issue (StackedCarryRead), so no check opens on it and the wait stands. Earlier releases decode outbox
// payloads strictly and refuse this kind, so the way back of migration 20261130100000 deletes its
// unsent rows before rollback.
//
// `workspace-kept` (WorkspaceKeptNotice) is a pod no role runs in that the daemon keeps for its
// disk, or a pod an update round kept for its disk; `workspace-taken` (WorkspaceTakenNotice) is a
// replacement that still took a disk that may hold work.
//
// `workspace-no-reader` (WorkspaceNoReaderNotice) reports a read of an issue pod that found no
// reader, before an idle release, a left pod's close or a nonbreaking update round. Its Reason
// names the issue, pod, act, each reader's quoted evidence and whether a role shim refused or
// none was asked. It includes work an earlier read found and an update round's reason and waiting
// launches, where present. Then it gives the steps of its reader for what the read shows, so the
// architect's copy (Notice) and the controller's copy (ControllerNotice) end in different words
// (internal/daemon's noReaderArchitectSteps and noReaderControllerSteps). No earlier release
// decodes it, so the way back of migration 20261207034849 deletes its unsent rows.
//
// `hook-prompt-undelivered` is a hook's prompt to a role of the issue that ended with no session of
// that role handed it: the role's claim failed or was retired, or no session of it held the role
// within the prompt's hour (internal/daemon's keptRoleMessageEnded, finishRefused). The issue's
// architect is told once for each message on the issue that names such prompts, when the first of
// them opens that message (Store.NameUndeliveredHookPrompt), so a role that is not coming makes
// one notice an hour, as it makes one message. The reason names the role, the hook, why the
// prompt was not delivered, and when the message that names every prompt of that hour posts,
// with the words, which the architect can give to the role another way. No earlier release
// decodes it, so a rollback deletes its unsent rows first (docs/rollbacks/sections/rolling-back-the-release-that-names-undelivered-hook-prompts-on-the-issue.md, "Rolling back the
// release that names undelivered hook prompts on the issue").
//
// `branch-refused` (BranchRefusedNotice) is an issue_branch row that GitHub, or the deployment's
// private-name rules, refused in a way a retry meets again, so the row ended rather than retried
// (internal/daemon's permanentRefusal, finishRefused, branchRefusedNotice): its Role is the
// issue's architect, and its Reason names the branch, whether the row created or moved it, the
// refusal's kind and the write's error, with GitHub's answer quoted as data. It is told once for
// each generation of the issue, the generation the refused row served (Store.RefuseBranch): a
// second refused row of the generation, and one run again after a restart, tell nobody. The
// issue's roles start without the write (for a create, their first push must create the branch),
// and a later create that ends with no error — the branch made or found standing — or a move
// whose write GitHub takes clears the refusal (Store.ClearBranchRefusals). No architect inside
// the tree acts on it; the owning architect reads it and asks a person to fix the refusal, which
// the notice names by its kind. No earlier release decodes it: block A of migration
// 20261201223437's way back deletes its unsent rows in a rollback to a release that holds
// 20261202160500 (legion-v26.92.0 and later), and the way back of migration 20261202160500 deletes
// them in a rollback to a release before it.
//
// `owner-step` is the owner's acceptance (`acceptance:owner`), told to the owner, the issue's own
// architect (OwnerClaim), and to no architect above it: the step's role, the phase the issue
// stands in, and the step's task, the text the agent of the step would be given (workflow's
// tellOwner), with the run it tells (Notice.OwnerStep). The move into accepting tells it, and so
// does a parent's return from awaiting_children to its acceptance; the daemon tells it again when
// no turn of the owner heard it (workflow's tellOwedStep). No earlier release decodes it, so a
// rollback deletes its unsent rows first (docs/rollbacks/20261128211638_step_owner_told.md, "Rolling back below the release
// whose owner does a step").
//
// `base-merged` tells the architect of an issue whose open pull request is based on another
// issue's branch that the other issue's pull request merged: workflow's tellBaseMerged writes it
// as the daemon records that merge (workflow's merged), one on the issue of each open pull request
// the record holds on the merged pull request's branch whose issue the daemon records on that
// repository (workflow's ownPullRequest, which drops another project's issue too), naming both
// pull requests and their issues, the merge commit and the branch. It is written once for each
// merge, in whatever phase the merged issue stands, merging included, before that merge's close or
// its pr-merged notice. The stacked issue's architect reads it, reached by the walk every notice of
// that issue takes, which starts at the issue (NoticeStartsAtParent): the architect of stacked work
// waits in accepting for that merge and nothing else tells it of that merge, and GitHub moves the
// stacked pull request's base only when the merged branch is deleted. It moves no phase, slot or
// hold. No earlier release decodes it, so a rollback deletes its unsent rows first
// (docs/rollbacks/sections/rolling-back-the-release-that-tells-an-architect-its-base-merged.md, "Rolling back the release that tells an architect its base merged").
//
// `task-join-failed` (TaskJoinFailedNotice) is a task whose join of its needs cannot end, told to
// its owner, the issue's architect, at its task_branch row's first try that GitHub answers 404 for
// a need's branch (the daemon's taskBranch, joinCannotEnd): the task's step waits for its join, the
// row tries again on its backoff, and the reason names the task, the need and the branch GitHub
// lacks. No earlier release decodes it, so the way back of migration 20261204062900_join_wait
// deletes its unsent rows.
//
// Three kinds are of an issue with several pull requests, its tasks' and the ones it links in
// Dispatch: `pr-closed-others-open`, `pr-holds-close` and `pr-link-refused`,
// each told to the issue's architect, and each naming a pull request as
// `owner/name#number`. No earlier release decodes any of the three, so the way back of migration
// 20261204192929 deletes their unsent rows.
//
// `pr-closed-others-open` is a pull request of the issue closed without a merge while another of
// its set that holds the close is still open (workflow's tellOthersOpen).
//
// `pr-holds-close` is a pull request of the issue's set that holds the issue's close: a linked one
// still open, one whose read is still owed, or one whose repository the daemon does not serve or
// cannot read (workflow's tellHolds, refuseLink).
//
// `pr-link-refused` is a link of the issue that the daemon took into no set (LinkRefusal): a pull
// request whose head is in a fork, or that the record holds for another issue (workflow's
// refuseLink).
//
// `worker-restarts-stopped` tells the architect that the workflow core owes no more the entry of a
// step whose worker's sessions ended launch_failure_limit times at that run, whenever each fell
// (the core's workerLostJudge): the reason names the claim, the run and the way on. No earlier
// release decodes it, so the way back of the start_fresh migration deletes its unsent
// rows.
var validNoticeKinds = []NoticeKind{
	"phase-finished", "worker-died", "worker-stalled", "worker-silent", WorkerBackgroundStalledNotice, "held",
	"pr-merged", PRMergedIntoBaseNotice, "pr-closed-unmerged", "pull-request-missing", "message-refused",
	"design-approved", "design-changes-requested", "carried-gate-opened",
	"basis-ended", "basis-changes-requested", "resting-root",
	"child-closed", "child-status", "children-first", "awaiting-children", "child-release-stalled", "child-not-recorded",
	"catch-up", "checks-red", "review-stuck", "status-reasserted", VolumeNearFullNotice,
	AgentDecisionNotice,
	"session-lost", "session-forgotten", "session-store-fault", ProviderErrorsNotice,
	ClaimWriteRefusedNotice,
	"task-stopped", "plan-not-taken", "retro-held",
	"pr-closed-others-open", "pr-holds-close", "pr-link-refused",
	"next-change-workspace", "worker-restarts-stopped",
	"close-waits", "check-failed", "check-unknown", "defect-reported", "next-change", CloseWaitNoResultNotice,
	CloseWaitStandingNotice, "checks-unapproved",
	WorkspaceKeptNotice, WorkspaceTakenNotice,
	WorkspaceNoReaderNotice,
	HookPromptUndeliveredNotice, BranchRefusedNotice,
	CoreObligationOwnerNotice,
	OwnerStepNotice, BaseMergedNotice, TaskJoinFailedNotice,
}

// basisNoticeKinds are the notices of a step on an ancestor's approval, which may carry the
// Dispatch reference of the document they are about and the person who acted on it (Notice.Ref,
// Notice.Actor) as a spec decision's notice does, and which are no spec decision: SpecDecision
// names none of them, so the backlog relay passes none of them on (a root back from the backlog
// starts a new generation with no gate, and its architect reads the ancestor again when it
// registers). basis-changes-requested carries the review's mark and document as well
// (Notice.Review, Notice.Artifact), as the person's changes request the outbox asks again
// (ChangesRequest).
var basisNoticeKinds = []NoticeKind{"basis-ended", "basis-changes-requested", "resting-root"}

// controllerNoticeClasses is the class of each kind a controller notice can carry, one row per
// kind, and the one list of what a controller notice may be: a ControllerNotice of a kind no row
// classes is refused when its row is built or decoded (validateOutboxPayload).
//
// A wake is a kind the controller's job acts on: admission and the tick, a person's decision on
// a parked tree, the operator's pause and resume, a stopped tree or root architect, the intake's
// give-ups, a tree root architect whose claim failed (`worker-died`, workflow's claimFailed), a
// disk no architect will hear of (the daemon's tellControllerOfKeptPod), a pod no path can read,
// whose notice gives the controller its steps for that pod (WorkspaceNoReaderNotice, the
// daemon's noReaderControllerSteps), an update round held past its bound, whose holds the
// controller lifts or names to the operator
// (supervision.tellUpdateStalled), a question to a stopped agent that the answer loop passed on
// for the controller to answer or route (AgentQuestionNotice, its AgentQuestion), a person's
// decision on an ask a stopped agent opened, which the answer loop passes on to the controller
// when no architect holds the agent's issue (AgentDecisionNotice, its AgentDecision), a program of
// the controller's own that the memory guard ended
// (workflow's controllerMemoryGuardKill), a run of provider errors, whose session the
// controller compacts or starts fresh (the daemon's providerErrorRunReached), a fail recorded
// after an issue closed by its checks, which the controller routes as it routes any defect
// (ClosedCheckFailedNotice, workflow's tellClosedCheckFailed), or a request awaiting a person's
// merge evidence (MergeUnreadNotice, workflow's tellMergeUnread). An escalation is an architect's
// hand-off:
// the escalated hold (`held`, workflow's retryOrEscalate) and the architect's own escalation
// (ArchitectEscalationNotice). An alert is a fault of the deployment
// that the controller's job does not act on: a refused claim write, a session store that does not
// answer, a tree root architect's stall whose stop the runtime did not confirm
// (`worker-stalled`, the daemon's enqueueStallNotice), a root architect's stall watch that
// stopped short of the step that would free its stuck call (StallStoppedNotice), and an obligation
// still open at its alert point (CoreObligationAlertNotice, R7: "No agent carries it, and the
// controller is not told"), whose message on its issue the same carrier queues beside it.
var controllerNoticeClasses = map[NoticeKind]NoticeClass{
	TriageNotice:                   ClassWake,
	SlotFreeNotice:                 ClassWake,
	TodoNotice:                     ClassWake,
	TickNotice:                     ClassWake,
	ParkedDecisionNotice:           ClassWake,
	ProjectPausedNotice:            ClassWake,
	ProjectResumedNotice:           ClassWake,
	TreeStalledNotice:              ClassWake,
	PodWaitHeldNotice:              ClassWake,
	ArchitectStalledNotice:         ClassWake,
	IntakeGaveUpNotice:             ClassWake,
	CoreObligationControllerNotice: ClassWake,
	"worker-died":                  ClassWake,
	WorkspaceKeptNotice:            ClassWake,
	WorkspaceTakenNotice:           ClassWake,
	WorkspaceNoReaderNotice:        ClassWake,
	UpdateStalledNotice:            ClassWake,
	AgentQuestionNotice:            ClassWake,
	AgentDecisionNotice:            ClassWake,
	MemoryGuardKillNotice:          ClassWake,
	ProviderErrorsNotice:           ClassWake,
	ClosedCheckFailedNotice:        ClassWake,
	ProductionCheckHeldNotice:      ClassWake,
	MergeUnreadNotice:              ClassWake,
	"held":                         ClassEscalation,
	ArchitectEscalationNotice:      ClassEscalation,
	ClaimWriteRefusedNotice:        ClassAlert,
	"session-store-fault":          ClassAlert,
	"worker-stalled":               ClassAlert,
	StallStoppedNotice:             ClassAlert,
	CoreObligationAlertNotice:      ClassAlert,
}

// OutboxRow is one effect that has not yet been completed. A claimed row carries a non-empty
// lease token and its expiry; callers must present that exact token to finish or retry it.
type OutboxRow struct {
	ID   int64
	Kind OutboxKind
	// Issue is the issue the effect belongs to. A project-level row carries the bare project key
	// instead — the deployment's gated-steps publish, which belongs to no issue, and a project
	// pause's stop of a claim of another project's issue (SuperviseRequest.Issue) — and the same
	// generated project column that scopes an issue's row to its own daemon answers that key
	// itself, since a project key holds no hyphen.
	Issue      string
	Payload    json.RawMessage
	Attempts   int
	NextAt     time.Time
	LastError  string
	CreatedAt  time.Time
	LeaseToken string
	LeaseUntil *time.Time
	// HeldByPause is the id of the project pause that held the row, and 0 for a row no pause
	// held. The resume writes it, in its own transaction, on every row the pause it ends holds
	// (Postgres.MarkPauseHeldRows), whatever the row's kind or due time, and nothing else writes it:
	// a row that runs after the resume carries it, so the wake the row takes of a released role
	// is that pause's held wake (internal/daemon's wakeForDelivery, store.Store.TakePodWake).
	HeldByPause int64
	// AwaitsPodSince is the row's awaits_pod_since: where the row's last try ended in a wait for
	// the issue's pod, the moment the first try of that wait ended, and nil otherwise
	// (Postgres.RetryOutbox writes it, pods.StartWaitsForPodSQL reads it).
	AwaitsPodSince *time.Time
	// StateSeq, StateAt and StateTx are a state row's sequence, time and transaction (LaneState),
	// which the row takes when the transaction that inserted it commits (the commit trigger of
	// migration 20261126163320_state_events): the project's next sequence, the time every state
	// row of that transaction shares, and that transaction's id. They are zero on a row of any
	// other kind, and on a state row read inside the transaction that inserted it.
	StateSeq int64
	StateAt  time.Time
	StateTx  int64
	// FirstPublish is the message the row's first publish attempt kept to send to Envoy, and nil for
	// a row no publish has been attempted for (Store.KeepFirstPublish).
	FirstPublish *FirstPublish
}

// FirstPublish is the message an outbox row's first publish attempt keeps to send to Envoy: its
// payload_summary, its payload as the listener's envelope carries it, a JSON document in a string,
// and its dedupe key. The listener names a daemon's stored message by the key and a digest of the
// summary and the payload, so every later attempt of the row sends these again, whatever the row
// would compose from the record now, and a retry of a publish the listener may have stored is the
// same message rather than a second one.
type FirstPublish struct {
	Message   string `json:"message"`
	Payload   string `json:"payload"`
	DedupeKey string `json:"dedupe_key"`
}

// NewOutboxRow encodes one validated payload for durable delivery at nextAt.
func NewOutboxRow(issue string, payload OutboxPayload, nextAt time.Time) (OutboxRow, error) {
	if err := validateOutboxPayload(issue, payload); err != nil {
		return OutboxRow{}, err
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return OutboxRow{}, fmt.Errorf("encode outbox payload: %w", err)
	}
	return OutboxRow{Kind: payload.OutboxKind(), Issue: issue, Payload: encoded, NextAt: nextAt}, nil
}

// DecodeOutboxPayload strictly decodes a row's typed payload.
func DecodeOutboxPayload(row OutboxRow) (OutboxPayload, error) {
	payload, err := decodeOutboxJSON(row)
	if err != nil {
		return nil, err
	}
	if err := validateOutboxPayload(row.Issue, payload); err != nil {
		return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	if payload.OutboxKind() != row.Kind {
		return nil, fmt.Errorf("decode outbox row %d: kind %q does not match payload kind %q", row.ID, row.Kind, payload.OutboxKind())
	}
	return payload, nil
}

// releasedNotice is a notice as a build of the release before can write it: a Notice that may
// name a verdict under the key verdict, which Notice no longer has: the tester's, or the pass or
// fail of a role the issue's plan defines on its phase-finished notice of the phase step, which
// Notice names StepVerdict. Such a notice is one queued before the upgrade, which migration
// 20261220145250_phase_verdict_gone rewrites; one a daemon of the release before queues on the
// database the two share during a roll, after that migration ran; or one a listener reports failed
// with the payload as it went out. Decoded into this, the key is read as that migration reads it
// (notice): a step's pass or fail stands as StepVerdict and every other verdict is dropped, so each
// such notice is sent with the rest of what it says, and every other key Notice does not have is
// still refused.
type releasedNotice struct {
	Notice
	Verdict json.RawMessage `json:"verdict"`
}

// notice is n as this release reads it: Notice, with the verdict of a phase-finished notice of the
// phase step, pass or fail, as its StepVerdict where it names none.
func (n releasedNotice) notice() Notice {
	notice := n.Notice
	var verdict string
	if notice.StepVerdict == "" && notice.Kind == "phase-finished" && notice.Phase == phase.Step &&
		json.Unmarshal(n.Verdict, &verdict) == nil && (verdict == "pass" || verdict == "fail") {
		notice.StepVerdict = verdict
	}
	return notice
}

// DecodeNotice strictly decodes a notice's payload as the outbox decodes a queued one
// (releasedNotice): the key verdict is read as a step's StepVerdict or dropped, and any other key
// Notice does not have refuses it.
func DecodeNotice(payload []byte) (Notice, error) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	return decodeReleasedNotice(decoder)
}

// decodeReleasedNotice decodes the next value of decoder as a releasedNotice, as this release
// reads it (releasedNotice.notice).
func decodeReleasedNotice(decoder *json.Decoder) (Notice, error) {
	var value releasedNotice
	if err := decoder.Decode(&value); err != nil {
		return Notice{}, err
	}
	return value.notice(), nil
}

func decodeOutboxJSON(row OutboxRow) (OutboxPayload, error) {
	decoder := json.NewDecoder(bytes.NewReader(row.Payload))
	decoder.DisallowUnknownFields()
	var payload OutboxPayload
	switch row.Kind {
	case OutboxKindDispatchStatus:
		value := StatusWrite{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindDispatchMessage:
		value := MessagePost{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindNotice:
		notice, err := decodeReleasedNotice(decoder)
		if err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = notice
	case OutboxKindControllerNotice:
		value := ControllerNotice{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindSupervise:
		value := SuperviseRequest{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindGateSeed:
		value := GateSeed{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindPendingBasisSeed:
		value := PendingBasisSeed{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindReparentSeed:
		value := ReparentSeed{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindLingerClose:
		value := LingerClose{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindIssueSuspend:
		value := IssueSuspend{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindIssueBundle:
		value := IssueWorkspaceCheck{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindIssueRelease:
		value := IssueRelease{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindWorkspaceRemove:
		value := WorkspaceRemove{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindRoleMessage:
		value := RoleMessage{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindGatedStepsPublish:
		value := GatedStepsPublish{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindProjectControllerPublish:
		value := ProjectControllerPublish{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindDesignGatesPublish:
		value := DesignGatesPublish{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		// A row the release before queued may name its `decisions` step, which the enqueue of this
		// release refuses; the rest of the set is what Dispatch takes, so the row sends that.
		value.Gates = slices.DeleteFunc(value.Gates, func(gate DesignGateDocument) bool {
			return !gate.Step.Valid() // kept for one release: design-gate-rows
		})
		payload = value
	case OutboxKindRoleHoldersPublish:
		value := RoleHoldersPublish{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindStateChange:
		value := StateChange{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindStateAdmission:
		value := StateAdmission{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindStateBoot:
		value := StateBoot{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindWorkerEvent:
		value := WorkerEvent{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindIssueBranch:
		value := IssueBranch{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindTaskBranch:
		value := TaskBranch{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindTaskPullRequestsClose:
		value := TaskPullRequestsClose{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindTaskCopyRemove:
		value := TaskCopyRemove{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCheckWake:
		value := CheckWakeDue{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCheckLook:
		value := CheckLook{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCheckBound:
		value := CheckBound{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindWaitDue:
		value := WaitDue{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		if value.ID == "" {
			return nil, fmt.Errorf("decode outbox row %d: a wait timer needs its declaration id", row.ID)
		}
		payload = value
	case OutboxKindRetroBound:
		value := RetroBound{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindPhaseEnded:
		value := PhaseEnded{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindHookPrompt:
		value := HookPrompt{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCapPrompt:
		value := CapPrompt{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindUpdateAsk:
		value := UpdateAsk{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindMergeQueueRead:
		value := MergeQueueRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindMergeQueueRemoval:
		value := MergeQueueRemoval{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindConflictConfirm:
		value := ConflictConfirm{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindTestingHeadRead:
		value := TestingHeadRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindTestingWaitBound:
		value := TestingWaitBound{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindMergeForward:
		value := MergeForwardMessage{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindAgentMessage:
		value := AgentMessage{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindStepRecord:
		value := StepRecord{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindPlanRecord:
		value := PlanRecord{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindAttestationRecord:
		value := AttestationRecord{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindClaimRelease:
		value := ClaimRelease{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCloseRead:
		value := CloseRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCloseWaitPublish:
		value := CloseWaitPublish{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindMergeRead:
		value := MergeRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindForwardMergeRead:
		value := ForwardMergeRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindDesignChanges:
		value := DesignNewsReconcile{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindGatewayClass:
		value := GatewayClass{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindPullRequestLinkRead:
		value := PullRequestLinkRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindPullRequestBranchRead:
		value := PullRequestBranchRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindStackedCarryRead:
		value := StackedCarryRead{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCoreOutage:
		value := CoreOutage{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	case OutboxKindCorePoint:
		value := CorePoint{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
	default:
		return nil, fmt.Errorf("decode outbox row %d: unknown kind %q", row.ID, row.Kind)
	}
	if row.Kind == OutboxKindDispatchMessage {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(row.Payload, &fields); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		if _, ok := fields["body"]; !ok {
			return nil, fmt.Errorf("decode outbox row %d: payload has no body", row.ID)
		}
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("decode outbox row %d: payload has trailing JSON", row.ID)
		}
		return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	return payload, nil
}
