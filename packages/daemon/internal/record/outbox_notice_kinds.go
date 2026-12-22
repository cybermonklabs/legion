package record

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// NoticeKind identifies one persisted notice delivery.
type NoticeKind string

// WorkerBackgroundStalledNotice tells the architect about a long activity hold on its issue.
const WorkerBackgroundStalledNotice NoticeKind = "worker-background-stalled"

// RefreshHeldNotice tells the owner of a held role's issue that the role's stale-plugin refresh has
// been held past the limit (validNoticeKinds says when it is written).
const RefreshHeldNotice NoticeKind = "refresh-held"

// The notices of the composed core's obligations. An owner notice tells the owner its obligation is
// open after its work point. A controller notice tells the project's controller that a step's
// start was refused because the deployment no longer defines its role or model (workflow's
// refuseLostStart). An alert notice is the alert of an obligation still open at its alert point
// (R7): a ControllerNotice row of the alert class, which the outbox gives the deployment's alert
// route, keyed by its row so the alert sink posts it once, and never the controller
// (ObligationAlert writes it beside the issue's message).
const (
	CoreObligationOwnerNotice      NoticeKind = "core-obligation-owner"
	CoreObligationControllerNotice NoticeKind = "core-obligation-controller"
	CoreObligationAlertNotice      NoticeKind = "core-obligation-alert"
)

// ObligationAlert is what R7's alert point writes for ref, an obligation still open there, as text:
// the message on its issue (a Dispatch message, which its outbox row posts and retries until
// Dispatch takes it) and one alert of the deployment's alert route (an alert-class row, which the
// outbox delivers once, keyed by its row, and never to the controller). No agent carries either.
// The two rows are queued in one transaction by the step's carrier.
func ObligationAlert(text string, ref ObligationRef) (MessagePost, ControllerNotice) {
	return MessagePost{Body: text}, ControllerNotice{Kind: CoreObligationAlertNotice, Reason: text, Obligation: &ref}
}

// ObligationRef identifies the exact work obligation a carried notice acknowledges.
type ObligationRef struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Episode int64  `json:"episode"`
}

func (ref *ObligationRef) validate() error {
	if ref != nil && (strings.TrimSpace(ref.Kind) == "" || strings.TrimSpace(ref.Subject) == "" || ref.Episode <= 0) {
		return fmt.Errorf("an obligation requires its kind, subject and positive episode")
	}
	return nil
}

// ControllerNotice is a Notice for the project's controller alone, published to the controller's
// role topic once the registered controller session holds that role live (the daemon's outbox,
// controllerNotice), in an outbox row of its own, so its publish retries apart from the
// architect's notice row. It is published as the Notice it is.
type ControllerNotice Notice

func (ControllerNotice) OutboxKind() OutboxKind { return OutboxKindControllerNotice }

// validateObligation refuses a controller notice whose obligation is incomplete, and a core
// obligation controller or alert notice without its obligation.
func (n ControllerNotice) validateObligation() error {
	if err := n.Obligation.validate(); err != nil {
		return err
	}
	if (n.Kind == CoreObligationControllerNotice || n.Kind == CoreObligationAlertNotice) && n.Obligation == nil {
		return fmt.Errorf("a core obligation %s notice requires its obligation", n.Kind)
	}
	return nil
}

// The controller notices, each of a kind this comment names and each in a row of its own
// (#4065). A triage notice's root is unrecorded, so no architect owns it; a slot-free notice
// names the issue whose slot admission released while no waiting issue took it. A todo notice
// names an issue not handed to Legion that changed in `todo` while a slot stood free. On either
// of the two the controller runs its prioritization pass and its deployment's intake. A tick is
// the daemon's periodic wake, whose issue is the project key. An update-stalled notice names an
// issue whose update round has passed its bound (`pod_update_grace_minutes` after it opened)
// while something still holds it: a holding suspension of a role the round asks, a pod
// replacement the runtime refused (ReplacePod, or ReplaceIssuePod for a pod with no role process
// in it), no claim recording a process in the round's pod (or in any pod), claims recording two
// pods, or a pod the runtime cannot read. No process in the round's pod holds the round past its
// bound only where a suspension that holds (an operator's or the controller's) holds a role of
// it, where the runtime cannot say which pod the issue's Sandbox holds, or where the replacement
// by issue is refused or not offered (runtime.IssuePodReplacer): otherwise the daemon replaces
// that pod by issue at the bound. It is told once per round (the daemon's reconcilePodUpdates).
// An agent-question notice names a question to a stopped agent that the daemon's answer loop
// passed on, with its account (Notice.Question), the agent's role and why (Reason), once per
// question.
// A provider-errors notice names an issue whose role has ended six turns in a row in a provider
// error: its Role is that role, and its Reason the model and the HTTP status the provider
// answered, where it answered one, in words built from structured fields alone (supervise's
// tellOfProviderErrors). It is told once for each run of such turns (supervise.Claim's
// ProviderErrorRun says what ends a run); nothing is held and nothing is bounded, because a
// chain's bottom refusing deterministically costs one request every ten minutes. It is one of the
// two kinds of these that an architect is told as well, in a notice row of its own, with
// claim-write-refused below (validNoticeKinds; the daemon's providerErrorRunReached says which
// architect, and for which run none). A tree-stalled notice names a root of the daemon's own
// whose tree has stopped: nothing of the tree has moved for longer than
// `stalled_tree_notice_hours`, no claim of it is at work, and it does not wait by design (admit's
// tellStalledTrees says which trees are told). Its issue is that root,
// and its Reason names the tree's quiet hours, each issue the workflow still runs with its phase,
// the role whose turn it is and the state of its pull request, and what the controller is to
// decide. It is told once for each stall: the daemon marks the root with the movement the notice
// was told for, and tells again only once the tree moves past that mark. When admission sends
// each of the others is its rule (admit.Admission.wakeController and its callers,
// admit.Admission.TellController).
//
// A parked-decision notice names a person's decision on a tree Legion is not running, which
// nobody inside the tree will hear: a spec decision the notice executor could not deliver to the
// tree's architect (it stopped with its finished tree, or its claim ended), or a person's answer,
// resolution or reply (one that leaves the turn with the agent, or one under a closed ask) on an ask
// of an issue whose tree lingers or has closed. Its issue is where the decision was made, Root the
// tree's root, Decision what the person did, Ref where in Dispatch, Actor who; a spec decision
// carries its Version, a changes request its Reason. The controller decides whether the tree runs
// again.
//
// The daemon tells the controller no notice on which it does nothing.
// So a root that waits on a person (workflow's enterAwaiting) and a root admission took out
// of the workflow (admit's releaseUnslotted) are told to nobody: the controller does nothing for
// the first, and reads the second from the state, a root at `phase: done` whose status is one
// only a running tree has. Their two kinds, `awaiting-person` and `unslotted`, went with their
// notices, and the migration 20261115121838_drop_controller_wakes_for_nothing deletes the rows an
// earlier release left queued.
//
// An architect-stalled notice names a root whose own architect has stalled, in one of the three
// readings ArchitectStallArm names below. Its Role is the architect, and its
// Reason names the arm, the root and what the record says. One root raises one notice per arm,
// per run of its tree (Store.TellArchitectsStalled, admit's architectStalls), so a root that
// two arms read raises two and neither hides the other. Nobody inside the tree is told: the
// architect is the role that would be, and each arm is a reading that it did not take, cannot be
// reached, or has not moved.
//
// A pod-wait-held notice names an issue whose pod was built before the deployment defined a role
// that waits for it — a start (the outbox's roleWaitsForItsPod) or a claim whose launch the runtime
// refused for the pod's update round — where something holds back what would end that wait: the
// idle rule keeps the pod because a suspension the operator or the controller holds keeps a claim
// of it (the daemon's releaseUnownedPod, told once per streak of that hold); no claim records the
// pod, no update round is open over it and no pause's hold keeps it, so no round can open, and the
// deployment's idle release is off or a decline of the pod stands (told once per wait by the
// start's fence); the hold of a pause that has ended keeps the pod; or a claim records the pod and
// a decline of it or a limit of the project on its update rounds holds that round back (the last
// two told by the daemon's walk, once per holder). Its Role is the first waiting role, and its
// Reason what the controller is told, in words built from structured fields alone. It tells nobody
// to delete the pod: the pod's disk can hold work a role did not push.
//
// A memory-guard-kill notice names one of the controller's own programs that the memory guard of
// the controller's pod ended with SIGKILL because the pod was near its memory limit. Its issue is
// the project key, as a tick's is, its Role is the controller, and its Reason names the process,
// its pid, its size, the pod's reading and the limit, with none of the process's arguments, and
// says what to run instead (workflow's controllerMemoryGuardKill). Each kill is a row of its own,
// written by the workflow in the kill's own fact and never through admit.Admission.wakeController,
// whose rule keeps one unsent notice per kind: two kills are two programs ended, and the second
// must not be dropped behind the first.
//
// A project-paused notice tells the controller that the operator paused its project, and a
// project-resumed notice that the operator resumed it. Its issue is the project key,
// and its Pause names who acted, when, and why: the pause's reason, or
// the pause the resume ended (ProjectPause). Each is queued in the pause's or the resume's own
// transaction (store's Pause and Resume); the controller's own pause or resume tells it nothing.
//
// An intake-gave-up notice counts the messages the intake gave up while it waited for its
// publish, and names the first giveUpNoticeNames of them by their records' ids (Count, GiveUps).
// It carries no role, and its issue is the project key, as a tick's is. The give-up writes it,
// and only while a controller is registered (Postgres.GiveUpIntakeMessage, countIntakeGiveUp):
// the first give-up of a burst opens it, due giveUpNoticeDelay later, each later give-up joins it
// while no publish has taken it, and one that finds it leased or given back to retry opens the
// next. Nobody inside a tree is told: the message is the intake's, of no issue an architect runs,
// and the controller replays or discards it.
//
// A closed-check-failed notice names an issue that this release closed by its checks
// (issues.closed_on_checks_at), the check, and the result that recorded a fail after that close.
// Legion opens and reopens nothing for the issue, and the controller routes the fail as it routes
// any defect. No earlier release decodes the kind, so block A of the done-by-checks migration
// deletes its unsent rows.
//
// A merge-unread notice names a closed issue whose request for new work waits because the merge
// read could not tell whether its work merged (MergeUnreadNotice, workflow's tellMergeUnread): the
// record holds no proof of its merge and the read found no candidate that answers, or the record
// knows a merge without its base or its final head and the read of that pull request did not
// confirm it, or a stage of the read failed three times. It names the issue and what the read waits
// on, and, for a merge the record knows without its base or its final head, that pull request and
// what the record lacks. A person ends the wait by a link or by a confirmation, and the controller
// asks one. It is written once when the read ends so, and once each UTC day after while the request
// stands (MergeRead.ToldAt). No earlier release decodes the kind, so the way back of migration
// 20261207090000_request_asker deletes its unsent rows, as the way back of 20261201223438 does.
//
// A claim-write-refused notice names a claim whose write the store refused for good under
// fault.ClaimWrite: the store, the server or the driver judged the row the daemon's memory
// held, so the daemon put the claim back to the row the store holds and asks the agent for its
// state. Its Role is the claim's role, and its Reason names the claim, the store call, the stored
// and the refused state, the SQLSTATE and the constraint, and says what the architect and the
// controller do (workflow's claimWriteRefused). The controller's copy is queued in the fact that
// tells the refusal, beside the architect's notice, and never through
// admit.Admission.wakeController: the daemon applies that fact once for each claim, generation,
// SQLSTATE and constraint, also across a restart (the daemon's claimWriteRefused). validNoticeKinds
// says which architect is told, and for which claim none.
//
// A refresh-held-alert is the telling of a stale-plugin refresh held past its limit
// (RefreshHeldNotice) for the people who run the deployment, which the daemon's alert route
// delivers and no controller reads. The daemon queues one where the telling's owner architect does
// not take it, beside the Dispatch message on the held role's issue, and one for each telling of a
// role held on another project's issue, which has no owner the daemon routes to. Its Role is the
// held role, its Claim the held claim where that is not its role's own, its Reason the telling's
// words with the operator's commands that end the hold, its HeldSince the hold's start, and its
// HeldIssue the issue of a role held on another project's issue, whose alert is keyed by the
// daemon's project. No earlier release decodes it, so the way back of the migration that adds
// stale_refresh_holds deletes its unsent rows.
const (
	TriageNotice            NoticeKind = "triage"
	SlotFreeNotice          NoticeKind = "slot-free"
	TodoNotice              NoticeKind = "todo"
	TickNotice              NoticeKind = "tick"
	ParkedDecisionNotice    NoticeKind = "parked-decision"
	UpdateStalledNotice     NoticeKind = "update-stalled"
	AgentQuestionNotice     NoticeKind = "agent-question"
	ProviderErrorsNotice    NoticeKind = "provider-errors"
	TreeStalledNotice       NoticeKind = "tree-stalled"
	ArchitectStalledNotice  NoticeKind = "architect-stalled"
	PodWaitHeldNotice       NoticeKind = "pod-wait-held"
	MemoryGuardKillNotice   NoticeKind = "memory-guard-kill"
	ProjectPausedNotice     NoticeKind = "project-paused"
	ProjectResumedNotice    NoticeKind = "project-resumed"
	IntakeGaveUpNotice      NoticeKind = "intake-gave-up"
	ClosedCheckFailedNotice NoticeKind = "closed-check-failed"
	MergeUnreadNotice       NoticeKind = "merge-unread"
	ClaimWriteRefusedNotice NoticeKind = "claim-write-refused"
	RefreshHeldAlertNotice  NoticeKind = "refresh-held-alert"
	// ArchitectEscalationNotice is an architect's escalation to the controller (the `legion`
	// tool's `escalate`, `POST /legion/v1/escalations`): Role is the architect, and Reason the
	// architect's words, which say what it needs of the controller.
	ArchitectEscalationNotice NoticeKind = "architect-escalation"
	// StallStoppedNotice is a root architect's report that its stall watch stopped short of the
	// step that would free a stuck tool call (`POST /legion/v1/stall/stopped`): Role is the
	// architect, and Reason the daemon's own sentence built from the report's typed fields.
	StallStoppedNotice NoticeKind = "stall-stopped"
)

// An earlier daemon would retry this notice instead of delivering later writes on its lane.
// A rollback removes it first, as docs/rollbacks/sections/rolling-back-the-release-that-holds-a-production-check-its-closed-tree-cannot-start.md describes.
const ProductionCheckHeldNotice NoticeKind = "production-check-held"

// ArchitectStallArm names which reading raised an architect-stalled notice. It is part of the
// mark that keeps one wake to one root, one run and one arm (ArchitectStall,
// Store.TellArchitectsStalled), and the first words of the notice's reason, so a controller that
// reads two wakes of one root reads two different facts:
//
//   - ArchitectTookNothing: the task of the entry the architect's phases row names stands queued
//     to its claim, no turn of that claim confirmed it, and more than
//     workflow.StrandedReleaseWake has passed since the later of the first queueing of that entry,
//     which the claim's handshake keeps (supervise.Claim.Handshake) however many times the daemon
//     queued that entry's task again, and the last ready of the claim's agent. The task is counted
//     only while the claim is ready, working or idle, so a launch the wake pacing holds back counts
//     nothing; a task no let-go took back, held by a claim that is suspended, failed or retired, is
//     counted from that first queueing. The daemon writes no second start of that entry while
//     its task stands (workflow.OwedEntry), so the wake is the one thing left. A task the root's
//     own record has superseded — one that carries an entry, of a run before its generation or of
//     an entry the row has moved past — is no such task: the sweep writes the start of the row's
//     entry and that start's task takes its place (workflow.ArchitectStartPending,
//     supervise.Delivery.SupersededBy). Nor is a task of no entry, such as a wake's: no start takes
//     its place, and the sweep holds the entry's start back until a turn takes it.
//   - ArchitectClaimUnreachable: the architect's claim is failed or retired, or the root has no
//     architect claim at all and the work of its entry has stood that same bound, and in either
//     case no start of the root's run is the daemon's next move for it, which
//     workflow.ArchitectRelaunchOf decides. A root waiting on a person is read as any root is,
//     since the daemon queues the next start of its architect only when that wait is answered.
//   - ArchitectSlowBeforeGate: the root stands at phase.Admitted with no design-gate step
//     registered 90 minutes after it was admitted, or after its architect's entry was last
//     raised, whichever is later, counted from no earlier than the moment the wake pacing let
//     out the launch of the architect that the latest pause held, and, once a turn of the
//     architect has confirmed a task of that entry, than the moment it first did. While no turn
//     has confirmed one, the pacing's queue counts against the bound, and a healthy architect
//     confirms its entry's task long before the bound.
type ArchitectStallArm string

const (
	ArchitectTookNothing      ArchitectStallArm = "took-nothing"
	ArchitectClaimUnreachable ArchitectStallArm = "claim-unreachable"
	ArchitectSlowBeforeGate   ArchitectStallArm = "slow-before-gate"
)

// Words is the arm in the words an architect-stalled notice's reason begins with, before what
// the record says (admit's architectStalls). The words and the mark's arm are written from
// one value, so the wake a controller reads and the row that keeps it to one cannot name two
// different readings. An arm nothing here names reads as its own value, which no caller writes.
func (a ArchitectStallArm) Words() string {
	switch a {
	case ArchitectTookNothing:
		return "the architect took nothing"
	case ArchitectClaimUnreachable:
		return "the architect's claim cannot be reached"
	case ArchitectSlowBeforeGate:
		return "the root is slow before its gate"
	}
	return string(a)
}

// ArchitectStall is one arm an admission pass read over one root's own architect: the root, the
// tree it stands in, the generation of that tree's run, the arm, and the moment the pass read it.
// The first four are the key of the mark that keeps one wake to one root, one run and one arm
// (Store.TellArchitectsStalled), and At is kept on the mark for a reader of the table alone.
type ArchitectStall struct {
	Issue      string
	Tree       string
	Generation uint64
	Arm        ArchitectStallArm
	At         time.Time
}

// AgentDecisionNotice names a person's decision on an ask a stopped agent opened — their answer to
// it, or their reply that hands it back to the agent — which the daemon's answer loop passed on,
// with its account (Notice.AgentDecision) and the agent's role, once per decision. It is an
// architect's notice, sent to the architect that owns the agent's issue while that architect holds
// its role, and the controller's otherwise, in a controller notice row of the same kind.
const AgentDecisionNotice NoticeKind = "agent-decision"

// NoticePerClaim is whether one unpublished controller notice of kind stands per claim — the
// issue, the role and the claim that name it (Notice.Claim, none for the role's own claim) —
// rather than one per project (admit.Admission.wakeController reads it before it queues a wake).
//
// Two kinds answer true. A provider-errors notice names the claim whose turns keep ending in a
// provider error, and in an outage every claim of the project has a notice of its own to send.
// It is told at exactly the sixth turn in a row and once for each run (supervise.Claim's
// ProviderErrorRun says what ends a run), so a second claim's notice dropped behind the first
// claim's would never be sent at all. Two claims of one issue are two such claims — an issue's
// architect and its workers can fail in the same outage. Each stored run's claim has its own key.
//
// A tree-stalled notice names one root whose tree has stopped, and carries no role: the stall
// is the whole tree's and not one agent's. So its key is the issue alone, which is what an
// empty role gives it — the role is a term the pending read leaves out when the caller names
// none (Store.ControllerNoticePending) — and the issue is the tree's root. It is keyed that way
// because a project can have two trees stopped at once, which is the very shape its controller
// most needs to read: keyed per project, the second tree's notice would be dropped for as long
// as the first tree's waited in the outbox, and no pass could tell the controller of it until
// that first notice was published.
//
// Every other kind that wakeController queues says something about the project — a free slot, a
// todo issue, the day's tick — which one wake carries however many facts find it pending. A
// memory-guard-kill notice never passes through that rule: the workflow writes one row for each
// kill. Nor does a claim-write-refused notice: the workflow queues its row in the fact that tells
// the refusal, which the daemon applies once for each claim, generation, SQLSTATE and constraint.
func NoticePerClaim(kind NoticeKind) bool {
	return kind == ProviderErrorsNotice || kind == TreeStalledNotice
}

// PRMergedIntoBaseNotice is the architect's notice of a merge into a base that holds no merge of
// the issue: another Legion issue's branch, a non-default branch recorded as the head of another
// issue's pull request in the same project and repository, or one whose name is another issue's
// Legion branch, or any join branch, the issue's own among them (workflow's Engine.OtherIssueBase;
// validNoticeKinds says when it is written).
const PRMergedIntoBaseNotice NoticeKind = "pr-merged-into-base"

// WorkspaceNoReaderNotice carries the facts of a read that found no reader and the steps of its
// reader in Notice.Reason or ControllerNotice.Reason. See validNoticeKinds for the payload.
const WorkspaceNoReaderNotice NoticeKind = "workspace-no-reader"

// OwnerStepNotice is the notice of the owner's acceptance, told to the owner by rule (OwnerClaim),
// the issue's own architect, and to no architect above it (validNoticeKinds says when it is
// written).
const OwnerStepNotice NoticeKind = "owner-step"

// CloseWaitStandingNotice is the owning architect's daily notice of the terms that hold the close
// of its issue in verifying, which workflow's tellEachStanding writes (validNoticeKinds says when
// it is written). An agreed check without a pass is not one of them: the controller reads that
// wait from close_waits. While such a check stands the notice names no production check either,
// and a production fail only as the reason its fail recorded. The daemon's delivery publishes it
// only while the issue is in verifying.
const CloseWaitStandingNotice NoticeKind = "close-wait-standing"

// CloseWaitNoResultNotice is the owning architect's notice that checks of its issue have no
// result, which workflow's closeNoResultAtRead writes after a production check closed
// (validNoticeKinds says when it is written). The daemon's delivery publishes it while the issue
// is in the workflow (InWorkflow), an open next change included, since a next change can open
// before the notice is delivered.
const CloseWaitNoResultNotice NoticeKind = "close-wait-no-result"

// BaseMergedNotice is the architect's notice that the pull request its issue's open pull request
// is based on merged (validNoticeKinds says when it is written).
const BaseMergedNotice NoticeKind = "base-merged"

// TaskJoinFailedNotice is the architect's notice of a task whose join of its needs cannot end
// (validNoticeKinds says when it is written).
const TaskJoinFailedNotice NoticeKind = "task-join-failed"

// HookPromptUndeliveredNotice is the architect's notice of a hook's prompt that ended undelivered
// (validNoticeKinds says when it is written).
const HookPromptUndeliveredNotice NoticeKind = "hook-prompt-undelivered"

// BranchRefusedNotice is the architect's notice of a branch row refused for good (validNoticeKinds
// says every meaning it carries). No earlier release decodes it: block A of migration
// 20261201223437's way back deletes its unsent rows in a rollback to a release that holds
// 20261202160500 (legion-v26.92.0 and later), and the way back of migration 20261202160500 deletes
// them in a rollback to a release before it.
const BranchRefusedNotice NoticeKind = "branch-refused"

// VolumeNearFullNotice is the architect's notice of a sweep of its issue pod's volume that left
// that volume still above its low mark, or of the trimmer having switched itself off: the one
// word anybody in Legion gets that the disk the roles of an issue share is filling under them.
// It is the architect's and not the controller's because the work that filled the
// volume is the issue's — a repository cache, a build tree, a test run's artefacts — and the
// architect is who can stop or redirect it.
const VolumeNearFullNotice NoticeKind = "volume-near-full"

// WorkspaceKeptNotice is the architect's notice that the daemon keeps a pod in which no role
// process runs, because the pod's launcher read its workspace and found work that no branch or tag
// on origin holds, or could not read it (R6 of #5285, internal/daemon's
// keptMessage): the release of a pod no claim owns and the close of a left pod with no live claim
// delete a disk only after a read shows it clean. It names the state of each claim of the issue
// and what the read found, and it is sent once for each pod kept so (store's recordDecline). It is
// the architect's because no live role of the issue is there to push the work, and the architect
// is who can bring one back. Where the owning architect will not hold its role again, the notice
// reaches the project's controller instead, as a ControllerNotice of the same kind and words
// (internal/daemon's tellControllerOfKeptPod), since the pod counts as told once its notice is
// queued. No earlier release decodes it, so a rollback deletes its unsent rows, the controller's
// among them, first (docs/rollbacks/20261123050533_idle_release_keeps_no_workspace.md, "Rolling back the release that keeps no saved workspace").
//
// An update round over a drift the pod's roles can keep working under that reads work in the pod's
// workspace, or cannot read it, keeps the pod too (R7 of #5285, internal/daemon's
// keepPodForRound): where the open phase's worker has no live process in the pod, its architect is
// told by this notice, once for the pod, with each claim's state and what the read found.
const WorkspaceKeptNotice NoticeKind = "workspace-kept"

// WorkspaceTakenNotice is the architect's notice that a replacement of its issue's pod took a disk
// that may hold work no branch or tag on origin holds (R7 of #5285): an update
// round over a drift that breaks the pod (runtime.Breaks), or a launch's own
// replacement of an issue pod (runtime.TakenPod), whose read of the workspace before the
// replacement found such work or could not be made. It names each commit and the working-copy
// change, or that no read could be made and why, and it is sent once for each replacement. It is
// the architect's because the work is gone with the pod and the architect is who can have it made
// again. Where the owning architect will not hold its role again, it reaches the project's
// controller instead, as WorkspaceKeptNotice does. No earlier release decodes it, so a rollback
// deletes its unsent rows with the workspace-kept ones (docs/rollbacks/20261123050533_idle_release_keeps_no_workspace.md, "Rolling back the
// release that keeps no saved workspace").
const WorkspaceTakenNotice NoticeKind = "workspace-taken"

// validNoticeKind says whether kind is a notice an architect is told.
func validNoticeKind(kind NoticeKind) bool {
	return slices.Contains(validNoticeKinds, kind)
}

// basisNoticeKind says whether kind is one of basisNoticeKinds.
func basisNoticeKind(kind NoticeKind) bool {
	return slices.Contains(basisNoticeKinds, kind)
}

// NoticeClass says who acts on a notice. The controller receives wakes and escalations. The
// daemon's alert route delivers operational alerts outside the controller when it has an alert
// topic. Without a topic, alerts are logged as undelivered and reach no controller.
type NoticeClass string

// The three classes of a controller notice.
const (
	ClassWake       NoticeClass = "wake"
	ClassEscalation NoticeClass = "escalation"
	ClassAlert      NoticeClass = "alert"
)

// ControllerNoticeClass is kind's class, and false for a kind no row of controllerNoticeClasses
// classes, which no controller notice may carry.
func ControllerNoticeClass(kind NoticeKind) (NoticeClass, bool) {
	class, classed := controllerNoticeClasses[kind]
	return class, classed
}
