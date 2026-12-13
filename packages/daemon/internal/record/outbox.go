package record

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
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
	OutboxKindRoleMessage      OutboxKind = "role_message"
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
	// OutboxKindPlanRecord writes the plan one run of the issue carries out onto Dispatch
	// (PlanRecord).
	OutboxKindPlanRecord OutboxKind = "plan_record"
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
	// OutboxKindCapPrompt is the review round cap's prompt to one agent of a task (CapPrompt),
	// which the outbox publishes with keep, as it publishes a hook prompt.
	OutboxKindCapPrompt OutboxKind = "cap_prompt"
)

// OutboxLane is which executor of an issue runs a kind. An issue's rows run on six lanes side by
// side. The lifecycle lane runs the rows that start, stop and tidy the issue's roles and their
// resources, one at a time in the order they were queued: each assumes the state its predecessor
// leaves (a start after the branch it waits for, a workspace removal after the suspend that
// stopped the roles). It also carries the production check's rows
// (check_wake, check_look, check_bound), which start and end the checking role's looks in order
// with the starts and suspends they queue, and the bound of a retro after a close (retro_bound),
// which ends that retro in order with the start that delivered it. The board lane runs the
// issue's Dispatch writes and notice publishes beside them, so a status write or a notice never
// waits behind a start pulling an image, and a slow publish never holds a stop back. It carries
// the deployment's gated-steps publish too, addressed like each state row (LaneState) to the bare
// project key, so that write runs on a board lane of the project's own, behind none of any
// issue's rows and holding none of them back. The role-message lane runs the kinds the daemon
// addresses to one role of the issue on that role's own topic: the end of a parent's phase that
// its open children stopped, which goes to that phase's worker (phase_ended), a hook's words,
// which go to a phase worker (hook_prompt), the review round cap's prompt, which goes to each agent
// of a task (cap_prompt), the message that tells the merger its pull request left the merge queue
// (merge_queue_removal), the messages of a merge forward, which go to the
// role asked to merge and to the worker of the phase the issue stays in
// (merge_forward), and an update round's ask, which goes to any role whose process runs in the
// issue's pod, its architect included (update_ask). It also runs the two reads of GitHub that
// come before a message: the read before a merge-queue removal's message (merge_queue_read), and
// the second read of a head a first read found conflicting, whose confirmation is what writes a
// merge forward's messages (conflict_confirm). It is a lane of its own because the board lane's
// architect notices are ordered among themselves and one of them waits for as long as its
// architect holds no role (the daemon's errNoticeWaits): a worker told that its open children
// ended its phase, a role given the words a hook fired on a move back or the cap's prompt, told
// that its pull request left the merge queue, asked to merge the base forward or to hold while that
// merge runs, or asked
// to get ready for the replacement of its pod must hear it while that is news, not after whatever
// the architect that owns its issue is owed.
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
// starts no role or workflow move.
// The record lane runs the writes of the records of the issue's work — each step's record and the
// rating a retro gave the plan (step_record), and the plan of each run (plan_record) — on a lane of
// their own, so a Dispatch that is slow to take a record, or one that backs a record off until it
// has the route, delays no status write, notice or start of that issue: a record is history, and
// the work it records never waits for it.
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
type OutboxLane string

const (
	LaneLifecycle   OutboxLane = "lifecycle"
	LaneBoard       OutboxLane = "board"
	LaneRoleMessage OutboxLane = "role_message"
	LaneClaim       OutboxLane = "claim"
	LaneDocuments   OutboxLane = "documents"
	LaneRecord      OutboxLane = "record"
	LaneState       OutboxLane = "state"
)

// laneKinds is each lane's kinds in the order LaneKinds lists them. Every OutboxKind is in exactly
// one lane (TestEveryOutboxKindIsInExactlyOneLane). The three seeds — the gate's, a pending
// basis's and a re-parented root's — each read Dispatch and apply what they read as a fact, and
// run on the lifecycle lane together.
var laneKinds = map[OutboxLane][]OutboxKind{
	LaneLifecycle:   {OutboxKindSupervise, OutboxKindIssueSuspend, OutboxKindIssueBundle, OutboxKindIssueRelease, OutboxKindLingerClose, OutboxKindWorkspaceRemove, OutboxKindGateSeed, OutboxKindPendingBasisSeed, OutboxKindReparentSeed, OutboxKindIssueBranch, OutboxKindTaskBranch, OutboxKindCheckWake, OutboxKindCheckLook, OutboxKindCheckBound, OutboxKindRetroBound},
	LaneBoard:       {OutboxKindDispatchStatus, OutboxKindDispatchMessage, OutboxKindNotice, OutboxKindControllerNotice, OutboxKindRoleMessage, OutboxKindGatedStepsPublish, OutboxKindProjectControllerPublish, OutboxKindDesignGatesPublish, OutboxKindRoleHoldersPublish, OutboxKindCloseWaitPublish},
	LaneRoleMessage: {OutboxKindPhaseEnded, OutboxKindHookPrompt, OutboxKindCapPrompt, OutboxKindUpdateAsk, OutboxKindMergeQueueRead, OutboxKindMergeQueueRemoval, OutboxKindConflictConfirm, OutboxKindMergeForward, OutboxKindPullRequestLinkRead, OutboxKindPullRequestBranchRead},
	LaneClaim:       {OutboxKindClaimRelease},
	LaneDocuments:   {OutboxKindDesignChanges, OutboxKindCloseRead, OutboxKindMergeRead, OutboxKindForwardMergeRead},
	LaneRecord:      {OutboxKindStepRecord, OutboxKindPlanRecord},
	LaneState:       {OutboxKindStateChange, OutboxKindStateAdmission, OutboxKindStateBoot},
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
// permanentRefusal, finishRefused). internal/daemon's TestEveryOutboxKindIsClassifiedForTheRoleWait
// names every kind the lanes run with its answer, so a kind added to a lane fails it until
// somebody decides which it is.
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

// pauseHolds is the one list of the rows a project's pause holds (decision 9 of
// dispatch://INFRA-3759): every row that launches a role, hands it a task or a message, or starts
// or ends a production check's look. Those are a supervise row whose op is `start`, an architect's
// notice (which resumes a released architect, the daemon's wakeForDelivery), the six messages to
// one role (phase_ended, hook_prompt, cap_prompt, role_message, update_ask, merge_forward), the
// merger's merge-queue message, and the three rows of a production check (check_wake, check_look,
// check_bound). Every other row runs while the project is paused: the stops (a supervise row of
// any other op, issue_suspend, issue_release, and the bound of a retro after a close, retro_bound,
// which ends a retro nobody reported and starts no turn), a supervise row that takes back a
// stopped phase's task (`retire_task`) or an ended look's task (`retire_look`), the reads and
// writes of Dispatch (the gate, pending-basis and re-parent seeds among them), the reconcile of a
// tree's news of its approved design (design_changes), which reads Dispatch and writes the news
// record and tells a role only by a news-only start, which is a start this list holds, the
// controller's notices (controller_notice), since the pause never holds the controller (spec
// Design item 8), and the state events (LaneState), since a pause's own claim moves are changes
// Dispatch observes. A state row carries the bare project key, which the pause's project scope
// matches, so it runs through the pause only because its kind is none of these.
// A forward_merge_read also runs through a pause: its fact records an answer and starts no turn.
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
	{kind: OutboxKindCheckWake},
	{kind: OutboxKindCheckLook},
	{kind: OutboxKindCheckBound},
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
}

// OutboxPayload is the sealed vocabulary of payloads a workflow may enqueue.
type OutboxPayload interface{ OutboxKind() OutboxKind }

// ClaimRelease releases the issue's Dispatch claim; the row's issue column names the issue. The
// holder and the issue's record are read when the row runs, not when it is queued, so a
// re-admission, a second park or a person who claims the issue meanwhile each end the row on their
// own, with no generation or holder to fence it.
type ClaimRelease struct {
	// Session, when set, is the session the daemon left behind for a claim of the issue: store's
	// putClaim queued the row in the claim write that moved the claim off it, and the row acts only
	// while Dispatch shows that session as the holder. Empty is the row of a move out of the
	// workflow and of the boot pass, which judge whatever holder Dispatch shows. A release before
	// this one decodes the payload strictly (DisallowUnknownFields) and would retry a row that
	// carries it for ever, so the way back of 20261127193428_claim_left deletes those rows.
	Session string `json:"session,omitempty"`
}

func (ClaimRelease) OutboxKind() OutboxKind { return OutboxKindClaimRelease }

// MessagePost is a Dispatch message body. The runner posts it as Posted: the body, then its outbox
// marker. Artifact, when set, is a document the body links (dispatch://<issue>/artifact/<name>):
// the runner puts it on the issue before it posts the body, so the link never comes before its
// document. No message of this release sets Artifact: its one producer was the pod rescue's
// message, removed with the rescue (INFRA-2848). The field stays because the outbox decodes a
// payload strictly and refuses an unknown field, so a row an older daemon queued with an artifact
// must still decode and still put its document up. It, MessageArtifact and the outbox's upload
// can go once no daemon of a release before this one shares the database and no unsent
// dispatch_message row holds an artifact.
//
// HookPrompts, when set, makes the message the one that names the undelivered hook prompts to one
// role of the issue (UndeliveredHookPrompts), and Body is the text the daemon rendered from it at
// its last write. A release before this field refuses a row that carries it
// (DisallowUnknownFields), so a rollback strips it first (docs/kubernetes.md, "Rolling back the
// release that names undelivered hook prompts on the issue"); Body then posts as it stands.
type MessagePost struct {
	Body        string                  `json:"body"`
	Artifact    *MessageArtifact        `json:"artifact,omitempty"`
	HookPrompts *UndeliveredHookPrompts `json:"hook_prompts,omitempty"`
}

// UndeliveredHookPrompts is what the message on an issue that names its undelivered hook prompts
// to one role holds as data (Store.NameUndeliveredHookPrompt): the role, which is how that role's
// open message is found, and one paragraph for each prompt it names (HookPrompt.Undelivered), in
// the order they ended. Message renders the row's Body from it each time the row is written, so
// the row posts as any message posts.
type UndeliveredHookPrompts struct {
	Role       claim.Role `json:"role"`
	Paragraphs []string   `json:"paragraphs"`
}

// MessageArtifact is the markdown document a message links. Name is the slug Dispatch files it
// under, so the message can link it before it exists: a name that is no slug is refused, since
// Dispatch would file it under another (its artifactSlug). Content is the markdown, at most
// MaxMessageArtifactBytes.
type MessageArtifact struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// MaxMessageArtifactBytes is the most bytes a message's artifact may hold: Dispatch's own bound on
// one markdown document (pmdoc.MaxDocumentBytes), past which it refuses the upload.
const MaxMessageArtifactBytes = 1 << 20

// artifactSlug is the grammar of a Dispatch slug, which every reader of a dispatch:// link spells.
var artifactSlug = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func (MessagePost) OutboxKind() OutboxKind { return OutboxKindDispatchMessage }

// The outbox marker closes every message the runner posts. It names the row, so a retried row
// finds the post it already made instead of posting twice.
const (
	messageSeparator   = "\n\n"
	messageMarkerOpen  = "<!-- legion-outbox:"
	messageMarkerClose = " -->"
)

// MessageMarker is the marker of outbox row id.
func MessageMarker(id int64) string {
	return messageMarkerOpen + strconv.FormatInt(id, 10) + messageMarkerClose
}

// outboxKeyPrefix begins the dedupe key the runner publishes a row under.
const outboxKeyPrefix = "legion-outbox:"

// OutboxKey is the dedupe key the runner publishes outbox row id under, so the listener and the
// plugin recognise a retried publish of the row as the same message.
func OutboxKey(id int64) string {
	return outboxKeyPrefix + strconv.FormatInt(id, 10)
}

// ParseOutboxKey is the row id OutboxKey names, and whether key is a key OutboxKey writes.
func ParseOutboxKey(key string) (int64, bool) {
	digits, found := strings.CutPrefix(key, outboxKeyPrefix)
	id, err := strconv.ParseInt(digits, 10, 64)
	return id, found && err == nil && id > 0 && OutboxKey(id) == key
}

// Posted is the message the runner posts for row id: the body, then the row's marker.
func (m MessagePost) Posted(id int64) string {
	return m.Body + messageSeparator + MessageMarker(id)
}

// LongestPost is the longest text the runner could ever post for body: the post Posted composes,
// for the largest row id a row can carry (outbox ids are a bigserial, so math.MaxInt64 is the
// longest marker there is). A caller that must know, before anything is recorded, whether
// Dispatch would take the post holds this text to Dispatch's bounds rather than the body alone
// (api's closeRoot and the merger's READY completion): the marker is a block of its own after a
// body that ends in a paragraph, and it is code inside a body that ends in an open fence, so a
// body that passes a bound can be a post that does not. It is built by Posted, the function the
// runner itself posts with, so the text checked and the text posted cannot be composed by two
// different rules.
func LongestPost(body string) string {
	return MessagePost{Body: body}.Posted(math.MaxInt64)
}

// NoticeKind is the kind of a notice: a kind on the one list (texts.Kind) whose form is a notice
// to an architect or a notice to the controller (texts.IsNotice).
type NoticeKind = texts.Kind

// Notice is a role-facing workflow observation, and the one shape every notice takes on the wire:
// the listener echoes a notice back whole in a role-lane exception, which the daemon decodes into
// this type with unknown fields refused. The record of each notice kind on the list declares which
// of these keys a notice of that kind carries (NoticeKeys), and NoticeOf builds the notice from
// that record. Every key is left out when empty, so a notice carries the keys its record set and no
// other. Kind, Role and Phase stay the first three keys, in that order, since a reader of the
// card finds them on three lines in a row. A phase-finished notice carries the finishing
// worker's own summary and, beside it, the verdict it gave (the tester's, or a deployment role's). A
// review-stuck notice's summary names the fact that wrote it, and its topic is the reviewer's role
// topic, which the architect asks for the decision.
//
// A row an older daemon queued holds only the keys a notice had before the records of the list,
// with the facts of most kinds in Reason as a sentence, and still decodes and validates
// (DecodeOutboxPayload).
type Notice struct {
	Kind  NoticeKind  `json:"kind"`
	Role  claim.Role  `json:"role,omitempty"`
	Phase phase.Phase `json:"phase,omitempty"`
	// Issue is the issue the notice is of (texts.NoticeHead). A row an older daemon queued names
	// none: the row's own issue column names it.
	Issue string `json:"issue,omitempty"`
	// To is the phase a phase-finished notice's move went to, and MovedBack says that the move was
	// the worker's own move back (request_backward_move).
	To                  phase.Phase             `json:"to,omitempty"`
	MovedBack           bool                    `json:"moved_back,omitempty"`
	Summary             string                  `json:"summary,omitempty"`
	Verdict             string                  `json:"verdict,omitempty"`
	StepType            string                  `json:"step_type,omitempty"`
	HeldRole            claim.Role              `json:"held_role,omitempty"`
	HeldPosition        int                     `json:"held_position,omitempty"`
	ReturnsRole         claim.Role              `json:"returns_role,omitempty"`
	ReturnsPosition     int                     `json:"returns_position,omitempty"`
	ChecksAtPullRequest string                  `json:"checks_at_pull_request,omitempty"`
	HeldCause           string                  `json:"held_cause,omitempty"`
	OpenTasks           []string                `json:"open_tasks,omitempty"`
	ProductionChecks    []texts.WaitProduction  `json:"production_checks,omitempty"`
	HeldPullRequests    []texts.WaitPullRequest `json:"held_pull_requests,omitempty"`
	Version             int                     `json:"version,omitempty"`
	Reason              string                  `json:"reason,omitempty"`
	Topic               string                  `json:"topic,omitempty"`
	// Failure is why the claim failed, carried by the notices of a claim's failure and by no
	// other kind (validateOutboxPayload): the hold a phase worker's failed claim puts its issue
	// in and the worker-died that names the death (workflow's claimFailed). It is absent where
	// the daemon recorded no cause for the failure, and absent from the two held notices that
	// report no failure at all: the escalation's (workflow's retryOrEscalate) and the
	// re-admission's (workflow's HeldNotice).
	//
	// One nested record rather than seven fields beside Reason, because a count means nothing
	// apart from the limit it ran out against and the four counts do not have four limits:
	// deaths are measured against the launch failure limit, as launch failures are. So each
	// count travels inside the pair that names its own limit, where no reader has to pair them
	// up, and a notice of anything else costs one absent key rather than seven. Reason is left
	// to its one value `escalated`; the failure's own sentence is Failure.Detail.
	Failure *NoticeFailure `json:"failure,omitempty"`
	// Escalation is the architect's own words for the escalation it made, carried by the held
	// notice of that escalation and by no other kind or reason (validateOutboxPayload): a
	// controller woken by an escalated hold acts on it, and the words that say why the
	// architect escalated are what it acts on. It is absent for an escalation whose
	// retry_or_escalate named no reason, which is every escalation until an architect names one.
	//
	// It is a field of its own rather than Reason, which keeps its one value `escalated`.
	Escalation string `json:"escalation,omitempty"`
	// StoppedBy is the claim of the architect whose stop_task stopped the task a task-stopped
	// notice reports (workflow's taskStopped), carried by no other kind (validateOutboxPayload),
	// and absent from the task-stopped notice of a task that no architect stopped (workflow's
	// stopUnreturned and lostStop). The architect that made the call is answered by its own call,
	// so the daemon's notice executor publishes the notice only when the architect the issue's
	// notices reach is another claim (the daemon's deliverNotice). Published keeps it, so a re-held
	// copy is judged the same way.
	StoppedBy claim.Token `json:"stoppedBy,omitempty"`
	// Resends counts the times the notice was queued again after the listener could not forward
	// it to its architect's session (the daemon's rehold), which stops at a cap.
	Resends int `json:"resends,omitempty"`
	// PacedAt is the moment the daemon's wake pacing let out a catch-up it held to its turn: the
	// catch-up the outbox writes in place of a launch when a start row finds an architect already
	// running (the outbox's start, workflow's claimReady). Reading that catch-up is a wake of the
	// architect, and what the organization's per-minute cap counts is the context it reads, so the
	// row waits its turn in the pacing's second queue as a launch does (dispatch://INFRA-5682 R1).
	// It is CatchUpHeldAt while the row waits there, the let-out's moment once the pacer has let
	// the row out (ReleaseHeldCatchUp), and the zero value on every other notice.
	//
	// The moment is kept here rather than read back from the row's next_at because the two part
	// company: a failed attempt rewrites next_at to its backoff (RetryOutbox), while the turn the
	// pacing gave this wake never moves. The outbox writes that wake's one line from it, on
	// whichever attempt publishes (the daemon's wakeRan), and a ready that releases the
	// architect's waiting notices leaves the row where it stands only while the moment is still
	// ahead (the daemon's releaseWaiting), so a catch-up still held stays held, and one whose turn
	// has come is released like any other notice rather than waiting out a backoff the pacing
	// never asked for. It is the daemon's own bookkeeping, so the publish drops it (Published) as
	// it drops ResendOf; a re-held copy keeps it for that one line alone, its next_at being the
	// re-send delay (the daemon's noticeAnswered).
	PacedAt time.Time `json:"paced_at,omitzero"`
	// PacedFrom is the moment the engine wrote the row held, on the clock the let-out is read on,
	// and the two travel together: PacedAt less PacedFrom is how long the pacing held this wake,
	// which is what the line it writes reports (the daemon's wakeRan). The wait is read from this
	// pair rather than from PacedAt less the row's created_at, which is two clocks subtracted from
	// each other: created_at is the database's now() at the start of the fact's transaction
	// (store/migrations/0004_record.up.sql), while the row is held from the engine's clock later
	// in that same transaction (workflow's claimReady). A row the pacer let out at its join waited
	// no turn (PacedTurns 0), and its line names no wait whatever this pair reads, so the commit
	// that came between the write and the join is not read as a wait; its PacedAt is still the
	// real let-out moment (ReleaseHeldCatchUp).
	PacedFrom time.Time `json:"paced_from,omitzero"`
	// PacedTurns is how many turns the pacing let out between the row's join of its queue and its
	// own let-out (wakepace.Let.Turns), which the line its wake writes names beside the queue. The
	// let-out writes it with PacedAt (ReleaseHeldCatchUp), and it goes where PacedAt goes: dropped
	// at the publish, kept on a re-held copy.
	PacedTurns int `json:"paced_turns,omitempty"`
	// PacedDue, PacedPassedBy, PacedLeftAhead and PacedLate are the account of a held catch-up's
	// wait that a machine's paced launch keeps of its own (supervise.WakeWait): the moment the
	// pacer estimated for the row's place as it joined
	// the queue, how many wakes went ahead of it after that join and how many waiting ahead of it
	// gave their place up, and how long after the moment the limiter reserved for its turn that
	// turn came (wakepace.Let.Late). The line its wake writes names them beside the moment the
	// outbox published it (the daemon's wakeRan). The let-out writes them with PacedAt
	// (ReleaseHeldCatchUp) for a row that waited in the queue, and none of them for a row the
	// pacer let out at its join, which was given no due time; they go where PacedAt goes: dropped
	// at the publish, kept on a re-held copy. A release before these fields refuses a row that
	// carries them (DisallowUnknownFields), so the way back of
	// 20261205212853_claim_launch_failure_times takes them off every notice.
	PacedDue       time.Time     `json:"paced_due,omitzero"`
	PacedPassedBy  int           `json:"paced_passed_by,omitempty"`
	PacedLeftAhead int           `json:"paced_left_ahead,omitempty"`
	PacedLate      time.Duration `json:"paced_late,omitempty"`
	// ResendOf is the outbox row a re-held copy copies. The copy is published under that row's
	// dedupe key (OutboxKey), so the listener's report of a failed forward names the original row,
	// whichever copy failed (exceptionNotice), and the listener's role lane drops a copy that
	// reaches the holder the original reached within its delivery caches
	// (packages/envoy/cmd/listener/delivery.go). The stream and the hosts treat the key as no dedupe
	// key (dedupeKeyNamesItsEvent, packages/contracts/src/envelope.ts). The row is the daemon's own
	// bookkeeping: the executor publishes the notice without it.
	ResendOf int64 `json:"resend_of,omitempty"`
	// CatchUp is a catch-up notice's account of the tree, and absent from every other kind.
	CatchUp *CatchUp `json:"catch_up,omitempty"`
	// OpenCapabilities names every open row of the deployment's capability report
	// (capabilities.Deployment.Open) when the daemon reports them: a deployment row with no
	// decision, or a live row a live session's check failed (LEGION-663). Only a tick controller
	// notice carries it (admit.Admission.ReportCapabilities), and a tick with no open row carries
	// none. The controller reads each row's detail in `legion state`, and on a deployment row alone
	// the legion.yaml line that records a decision; a gap is the operator's to close or decide, a
	// live row's the session's environment to fix, and neither is the controller's.
	OpenCapabilities []string `json:"openCapabilities,omitempty"`
	// Blocked is every issue Legion waits on a Dispatch issue nobody has finished for (INFRA-225),
	// one it has still to start or one it started that gave its admission slot back for the wait,
	// with what each still waits on. Only a tick controller notice carries it, as OpenCapabilities
	// does. A tick with nothing blocked carries none.
	Blocked []BlockedIssue `json:"blocked,omitempty"`
	// Held is every issue of the project the daemon's own record holds in the workflow that
	// stands in neither the active set nor the waiting line, with the one word for why
	// (C3 of dispatch://INFRA-3107), in the shape the state carries them (api.Admission.Held,
	// an alias of this row). Only a tick controller notice carries it, as OpenCapabilities and
	// Blocked are: the tick is the turn that posts the day's report, so the controller reads
	// there what nothing starts beside what waits on a Dispatch issue. A tick with nothing held
	// carries none.
	Held []HeldIssue `json:"held,omitempty"`
	// Silent is every issue of the project whose phase worker is one nothing will prompt
	// (workflow.SilentPhaseWorker, dispatch://INFRA-3163), and every one whose worker's own
	// report of background work has stood past its bound, which the daemon never prompts
	// (workflow.BackgroundStalledWorker, SilentIssue.BackgroundSince), as admission derives the
	// list (admit.Admission.silentWorkers). Only a tick controller notice carries it, as Blocked
	// does: the tick is the turn that posts the day's report, and a tick with nothing silent
	// carries none. The architect that owns the issue is told of each of these by a `worker-silent`
	// or `worker-background-stalled` notice of its own, judged by the same rules, with the two
	// differences admit.Admission.silentWorkers sets out: a handler also refuses a fact whose run
	// is not the issue's current generation, a term the tick does not weigh, since it reads the
	// worker's claim by its token alone and that claim carries no serving run; and the sweep that
	// writes those notices runs once a minute, so a tick can name a worker up to a minute before
	// its architect is told. The controller is the second reader, because the notice can reach
	// nobody: a child's architect that does not hold its role is passed over for the one above
	// it, but a notice whose walk ends at a tree root whose architect claim failed, retired or is
	// gone ends undelivered. The controller holds `fresh_session` and reads the whole project.
	Silent []SilentIssue `json:"silent,omitempty"`
	// Slots is the project's slots reading at the tick (SlotsReading): what the slots in use are
	// spent on, the started work that waits without a slot and the holders that rank below the
	// first issue that waits for one, as the tick's record states them (texts.SlotsReading, which
	// TickSlots carries), with no Line. Only a tick controller notice carries it, as Silent is
	// carried: the tick is the turn that posts the day's report, and the reading is read there from
	// the same function the state reads it from.
	Slots *TickSlots `json:"slots,omitempty"`
	// Actor is who made the spec decision a design-approved, design-changes-requested or
	// carried-gate-opened notice reports, or the decision a parked-decision notice relays: the
	// Dispatch actor as `<kind>:<id>`, a person `user:<login>`. Empty where no person decided:
	// gates.design off opened the gate. A basis notice (basisNoticeKinds) may carry the person
	// whose act on the ancestor's document it reports.
	Actor string `json:"actor,omitempty"`
	// Ref is that decision's Dispatch reference: the document of the design-gate step a design
	// decision is of (workflow's stepRef), `dispatch://<KEY>/spec` for the spec step,
	// `dispatch://<KEY>/ask/<id>` for an answer or a resolution, `dispatch://<KEY>/comment/<id>`
	// for a reply. A basis notice may carry the reference of the ancestor's document it is about.
	Ref string `json:"ref,omitempty"`
	// Review is where Dispatch recorded the review a design-approved or design-changes-requested
	// notice reports: its event's sequence and Dispatch's time of it, each zero when the event or
	// the read gave none. The outbox keeps it with the decision when nobody in the tree hears the
	// notice (the daemon's parkDecision, ParkedDecision.At and Seq), so the kept decision is later
	// judged against the gate's approval by Dispatch's order, never by the daemon's clock. The
	// parked-decision controller notice that relays one of those two carries it as the notice did,
	// and the publish of a relayed changes request asks again of it whether the review stands (the
	// daemon's controllerNotice). A basis-changes-requested notice carries it of the person's
	// changes request on the ancestor's document it reports, which its delivery asks again as it
	// asks a design-changes-requested notice (ChangesRequest). Every other kind carries none.
	Review EventMark `json:"review,omitzero"`
	// Artifact is the Dispatch artifact id of the document that review is of, carried by the same
	// kinds: a step's gate can move to another document while its reference (Ref) stays the
	// step's, and the person's approval of the new document answers no review of the old one
	// (workflow.SupersedingApproval). A notice an earlier release queued carries none.
	Artifact string `json:"artifact,omitempty"`
	// Decision is what a parked-decision notice relays, and Root the root of the tree it was made
	// on. Every other kind carries neither.
	Decision DecisionKind `json:"decision,omitempty"`
	Root     string       `json:"root,omitempty"`
	// Update is an update-stalled notice's account of the round that is not finishing, and is
	// absent from every other kind. Only an UpdateStalledNotice carries one.
	Update *UpdateStalled `json:"update,omitempty"`
	// Pause is a project-paused or project-resumed notice's account of the act, and is absent
	// from every other kind. Only those two kinds carry one (texts.ProjectPausedRecord,
	// texts.ProjectResumedRecord); its reason is the words of who paused (pause.reason).
	Pause *ProjectPause `json:"pause,omitempty"`

	// The keys below are the ones the records of the list declare beside the keys a notice had
	// before them, each with the Go type its record gives it (texts/records_notice.go,
	// texts/records_controller.go).
	// The record of a kind says what each one means for that kind.

	// The handoff a phase-finished notice reports: its phase word, its version and its commit, and
	// the awaiting-children notice that replaces it carries them too. A pull-request-missing notice
	// names the handoff commit too.
	HandoffPhase   string `json:"handoff_phase,omitempty"`
	HandoffVersion int    `json:"handoff_version,omitempty"`
	HandoffCommit  string `json:"handoff_commit,omitempty"`
	// Working is the phase the issue works where the dead role does not work it, which
	// NothingHeld says holds nothing, and Look the look of a production check that lost its
	// checking role (worker-died). DetailCut says the worker-died cut its detail, PodEnd is the
	// pod end the claim's process was last found to have died of, and Death the first line of the
	// runtime's account of that death, which DeathCut says it cut (texts.WorkerDiedRecord).
	Working     phase.Phase `json:"working,omitempty"`
	NothingHeld bool        `json:"nothing_held,omitempty"`
	FailedClaim claim.Token `json:"failed_claim,omitempty"`
	Look        int         `json:"look,omitempty"`
	DetailCut   bool        `json:"detail_cut,omitempty"`
	PodEnd      string      `json:"pod_end,omitempty"`
	Death       string      `json:"death,omitempty"`
	DeathCut    bool        `json:"death_cut,omitempty"`
	// How the look of a production check ended and how the check closed, the looks that failed and
	// the retry the failure left, and the merge forward a worker's failed claim left owed with the
	// worker that merge holds, or the worker whose step the same agent works, so that no worker is
	// held (texts.WorkerDiedRecord).
	LookEnded        bool       `json:"look_ended,omitempty"`
	ClosedAs         string     `json:"closed_as,omitempty"`
	FailedLooks      int        `json:"failed_looks,omitempty"`
	OneAttemptLeft   bool       `json:"one_attempt_left,omitempty"`
	RetryLook        int        `json:"retry_look,omitempty"`
	RetryAt          time.Time  `json:"retry_at,omitzero"`
	RetryAtBound     bool       `json:"retry_at_bound,omitempty"`
	OwedMergeBase    string     `json:"owed_merge_base,omitempty"`
	OwedMergeHead    string     `json:"owed_merge_head,omitempty"`
	MergeForwardHold claim.Role `json:"merge_forward_hold,omitempty"`
	MergeForwardOwn  claim.Role `json:"merge_forward_own,omitempty"`
	// OwnerRestart is what the daemon did about the failed claim of an issue's own architect at the
	// issue's acceptance (texts.OwnerRestartNow or texts.OwnerRestartQueued,
	// texts.WorkerDiedRecord.OwnerRestart).
	OwnerRestart string `json:"owner_restart,omitempty"`
	// ReleasedForWait says that the worker's issue gave its admission slot back for a wait
	// (texts.WorkerStalledRecord), ParentBasisVersion is the version of the parent's primary
	// document that a person's approval stands for, which a reparented root can be written as a view on
	// (texts.ChildStatusRecord), and RunsEarlierGivers are the givers of the plan the first step
	// runs that were given by an earlier owner (texts.PlanNotTakenRecord).
	ReleasedForWait    bool     `json:"released_for_wait,omitempty"`
	ParentBasisVersion int      `json:"parent_basis_version,omitempty"`
	RunsEarlierGivers  []string `json:"runs_earlier_givers,omitempty"`
	// The stall and the silence of a worker (worker-stalled, worker-silent,
	// worker-background-stalled, and the bound of architect-stalled).
	LastStep       time.Time `json:"last_step,omitzero"`
	SilentFor      string    `json:"silent_for,omitempty"`
	Bound          string    `json:"bound,omitempty"`
	TurnStarted    time.Time `json:"turn_started,omitzero"`
	CallTool       string    `json:"call_tool,omitempty"`
	CallID         string    `json:"call_id,omitempty"`
	CallStarted    time.Time `json:"call_started,omitzero"`
	CallEnded      time.Time `json:"call_ended,omitzero"`
	End            string    `json:"end,omitempty"`
	WakeDue        time.Time `json:"wake_due,omitzero"`
	Stop           string    `json:"stop,omitempty"`
	LaunchFailures int       `json:"launch_failures,omitempty"`
	Sent           string    `json:"sent,omitempty"`
	Entry          int64     `json:"entry,omitempty"`
	Given          int64     `json:"given,omitempty"`
	Work           []string  `json:"work,omitempty"`
	ReportedAt     time.Time `json:"reported_at,omitzero"`
	StoodFor       string    `json:"stood_for,omitempty"`
	// The phase task whose adoption waits on background work (worker-background-stalled,
	// texts.WorkerBackgroundStalledRecord), the claim it waits for and the claim whose session
	// reports the work.
	Adopting string      `json:"adopting,omitempty"`
	Claim    claim.Token `json:"claim,omitempty"`
	Holder   claim.Token `json:"holder,omitempty"`
	Turn     bool        `json:"turn,omitempty"`
	// Hold is what held the issue (a held notice's variant word, which its urgency rule reads),
	// and what holds the held issue a checks-red notice is of, in the same words.
	Hold string `json:"hold,omitempty"`
	// The review round cap (pr-blocked). ConflictRounds is a pointer so a pr-blocked notice keeps
	// its 0 on the wire: its record names the conflict rounds not counted on every cap
	// (texts.PRBlockedRecord), and every other notice carries none.
	Cap             int           `json:"cap,omitempty"`
	Counted         int           `json:"counted,omitempty"`
	ConflictRounds  *int          `json:"conflict_rounds,omitempty"`
	Prompted        []claim.Agent `json:"prompted,omitempty"`
	Remedy          []claim.Agent `json:"remedy,omitempty"`
	PlanningUnnamed bool          `json:"planning_unnamed,omitempty"`
	NoPlanningStep  bool          `json:"no_planning_step,omitempty"`
	// LegacyWriters accepts queued cap notices; new PRBlockedRecord never emits it.
	LegacyWriters []claim.Role `json:"writers,omitempty"`
	// The pull request as owner/name#n (and, on an awaiting-children notice, the pull request of
	// the review its held words are), and the issues a merged pull request's close, or a held
	// parent's retro (retro-held), waits for.
	PullRequest string   `json:"pull_request,omitempty"`
	WaitingFor  []string `json:"waiting_for,omitempty"`
	Before      string   `json:"before,omitempty"`
	Repo        string   `json:"repo,omitempty"`
	Branch      string   `json:"branch,omitempty"`
	// The two texts dispatch://INFRA-3178's R6 has each notice that tells an architect to end a
	// child say, word for word (StatusNotTakenYet and EndChildRule, this package's constants): a
	// pr-merged notice whose close waits and a retro-held notice carry both, and a children-first
	// notice the second.
	StatusNotTakenYet string `json:"status_not_taken_yet,omitempty"`
	EndChildRule      string `json:"end_child_rule,omitempty"`
	// What Dispatch refused, and its answer (message-refused): its length, the daemon's sentence
	// its first line opens with where that line goes on with another author's words (the backward
	// move it states, or that it is the architect's close before the first phase), and that
	// author's words, or the daemon's whole line, or that the first line is empty. Status is also
	// the status of a child-status and a status-reasserted notice, and of the root of
	// a parked-decision of a refused handover.
	Refused        string `json:"refused,omitempty"`
	DispatchAnswer string `json:"dispatch_answer,omitempty"`
	Length         int    `json:"length,omitempty"`
	RefusedMove    string `json:"refused_move,omitempty"`
	RefusedClose   string `json:"refused_close,omitempty"`
	FirstLineEmpty bool   `json:"first_line_empty,omitempty"`
	Begins         string `json:"begins,omitempty"`
	Status         string `json:"status,omitempty"`
	StatusSet      *bool  `json:"status_set,omitempty"`
	ReasonPosted   *bool  `json:"reason_posted,omitempty"`
	// At is when a person's decision was made (the spec decisions, parked-decision).
	At time.Time `json:"at,omitzero"`
	// The change of a child (child-status), and the child and parent a child-release-stalled or
	// child-not-recorded notice names.
	Change           string   `json:"change,omitempty"`
	Child            string   `json:"child,omitempty"`
	Tree             string   `json:"tree,omitempty"`
	WaitedOn         []string `json:"waited_on,omitempty"`
	FromTree         string   `json:"from_tree,omitempty"`
	AcceptedAncestor string   `json:"accepted_ancestor,omitempty"`
	Parent           string   `json:"parent,omitempty"`
	StaysOwn         string   `json:"stays_own,omitempty"`
	// Children is every open child a children-first notice names.
	Children []texts.OpenChildFacts `json:"children,omitempty"`
	// What a child's move out of the workflow leaves behind (child-closed, and a child-status of a
	// child that left): its open pull request and each issue under it that is not done
	// (texts.LeftBehind).
	OpenPullRequest  string               `json:"open_pull_request,omitempty"`
	OpenPullRequests []string             `json:"open_pull_requests,omitempty"`
	UnderNotDone     []texts.NotDoneIssue `json:"under_not_done,omitempty"`
	// Why a released child is not recorded (child-release-stalled).
	Stall         string                  `json:"stall,omitempty"`
	Ancestor      string                  `json:"ancestor,omitempty"`
	Blocker       string                  `json:"blocker,omitempty"`
	BlockerStatus string                  `json:"blocker_status,omitempty"`
	Attempts      int                     `json:"attempts,omitempty"`
	Repos         []string                `json:"repos,omitempty"`
	Unrecorded    []texts.UnrecordedChild `json:"unrecorded,omitempty"`
	LetGo         []texts.LetGoChild      `json:"let_go,omitempty"`
	Resolved      string                  `json:"resolved,omitempty"`
	Refusal       string                  `json:"refusal,omitempty"`
	// Relaunch is what the last let-go of the architect's process ended (catch-up), as the ready
	// that queued the row carried it (intake.ClaimReady.Relaunch): the row's own, which the
	// delivery's read of the tree leaves as it stands (CatchUp).
	Relaunch *texts.RelaunchFacts `json:"relaunch,omitempty"`
	// The head that conflicts with its base, why the daemon asked for its merge forward and the
	// role it asked (checks-red, workflow.ChecksRedNotice), and a stuck review round (review-stuck) with the
	// checks and the commit statuses of its head, the checks GitHub skipped among them, beside the
	// field that says once that a skipped check ran nothing on the head, and the counts of the
	// checks (Passed) and of the commit statuses (PassedStatuses) that passed. Why is also why the
	// first step of an issue took no plan (plan-not-taken). Head is also the head a
	// pull-request-missing notice's pull request stands at, another than the handoff commit.
	ConflictsWith     string                  `json:"conflicts_with,omitempty"`
	Head              string                  `json:"head,omitempty"`
	Why               string                  `json:"why,omitempty"`
	Asked             claim.Role              `json:"asked,omitempty"`
	Cause             string                  `json:"cause,omitempty"`
	ApprovedHead      string                  `json:"approved_head,omitempty"`
	ApprovedByPerson  bool                    `json:"approved_by_person,omitempty"`
	CompletedAt       string                  `json:"completed_at,omitempty"`
	EndsRound         string                  `json:"ends_round,omitempty"`
	SetAside          string                  `json:"set_aside,omitempty"`
	MergeState        string                  `json:"merge_state,omitempty"`
	NotPassed         []texts.CheckConclusion `json:"not_passed,omitempty"`
	Skipped           []string                `json:"skipped,omitempty"`
	EachSkippedCheck  string                  `json:"each_skipped_check,omitempty"`
	Neutral           []string                `json:"neutral,omitempty"`
	NotPassedStatuses []texts.StatusState     `json:"not_passed_statuses,omitempty"`
	Passed            *int                    `json:"passed,omitempty"`
	PassedStatuses    int                     `json:"passed_statuses,omitempty"`
	ListPassed        string                  `json:"list_passed,omitempty"`
	// The facts of a head GitHub holds in a state it cannot decide: how many reads in a row
	// answered `mergeable` null with when the first was read, and how many review requests are
	// open on the pull request (review-stuck).
	MergeableNullReads int       `json:"mergeable_null_reads,omitempty"`
	MergeableNullSince time.Time `json:"mergeable_null_since,omitzero"`
	ReviewRequestsOpen int       `json:"review_requests_open,omitempty"`
	// The session that wrote a status and the status it wrote (status-reasserted), and the session
	// a claim forgot with why it was forgotten: the launcher's failed lookup and that Oh My Pi did
	// not resume it by its id (session-forgotten).
	Session        string `json:"session,omitempty"`
	Wrote          string `json:"wrote,omitempty"`
	LauncherLookup string `json:"launcher_lookup,omitempty"`
	ResumedByID    *bool  `json:"resumed_by_id,omitempty"`
	// The runtime's account of a lost session or a faulty session store, and how often the
	// daemon tries again.
	Detail     string `json:"detail,omitempty"`
	RetryEvery string `json:"retry_every,omitempty"`
	// The ask a basis-ended or resting-root notice names.
	Ask string `json:"ask,omitempty"`
	// The answer of an ask and the options it chose (parked-decision).
	Answer  string   `json:"answer,omitempty"`
	Options []string `json:"options,omitempty"`
	// Why a person's approval of the primary document of a root Legion is not running queued
	// nothing (a parked-decision of a refused handover, RefusedHandoverNoticeOf): the Dispatch
	// event of the approval, the first later event that changed the root's status, which Status
	// above names as Dispatch showed it when the daemon read the approval, that it queued nothing,
	// and the issue whose todo brings the root back.
	ApprovalSeq      int64  `json:"approval_seq,omitempty"`
	StatusChangedSeq int64  `json:"status_change_seq,omitempty"`
	NotQueued        bool   `json:"not_queued,omitempty"`
	SetTodo          string `json:"set_todo,omitempty"`
	// What holds an update round (update-stalled), or the pod a start waits for (pod-wait-held,
	// below), and, for a round that kept a held pod for its waiting launches (texts.HoldsPodKept),
	// that a project's pause held the pod, that the round read every head of its disk, and when the
	// daemon can read the disk again where the read failed (what the read found is Changed, Head,
	// Commits, CommitIDs, MoreCommitIDs and ReadError below).
	Holds            string         `json:"holds,omitempty"`
	PullRequestHolds []texts.PRHold `json:"pull_request_holds,omitempty"`
	NoTaskMoved      bool           `json:"no_task_moved,omitempty"`
	HeldByPause      bool           `json:"held_by_pause,omitempty"`
	ReadAllHeads     bool           `json:"read_all_heads,omitempty"`
	RetryAfter       string         `json:"retry_after,omitempty"`
	// A start that waits for the issue's pod, built before the start's role or without the slot of
	// its claim, while something holds that pod (pod-wait-held, texts.PodWaitHeldRecord): the
	// roles whose start waits, what the pod was built without where the start's fence tells it
	// (the slot of the claim's agent, the role of its step, or both), each claim whose suspension
	// keeps the pod with who suspended it, the idle period of the deployment's release, and, where
	// the decline of the pod on record holds it, whether the daemon opens the pod's update round
	// once that decline ends. What holds the pod is Holds above, and for a read that failed, how
	// long after it the decline holds the pod is RetryAfter above; the pod is Pod below.
	WaitingRoles []claim.Role           `json:"waiting_roles,omitempty"`
	LacksSlot    claim.Agent            `json:"lacks_slot,omitempty"`
	LacksRole    claim.Role             `json:"lacks_role,omitempty"`
	Suspended    []texts.SuspendedClaim `json:"suspended,omitempty"`
	IdleMinutes  int                    `json:"idle_minutes,omitempty"`
	RoundOpens   *bool                  `json:"round_opens,omitempty"`
	// The provider errors of a role (provider-errors), and whether the last of those turns ran no
	// prompt of the daemon's, so that the daemon sends no task again for it.
	Turns              int      `json:"turns,omitempty"`
	Model              string   `json:"model,omitempty"`
	ListedModels       []string `json:"listed_models,omitempty"`
	NoListedModels     bool     `json:"no_listed_models,omitempty"`
	HTTPStatus         int      `json:"http_status,omitempty"`
	Code               string   `json:"code,omitempty"`
	LastTurnUnprompted bool     `json:"last_turn_unprompted,omitempty"`
	// A stopped tree (tree-stalled), the step the controller takes first for it
	// (texts.TreeStalledFirst) and what it decides among then (texts.TreeStalledChoices).
	QuietFor string             `json:"quiet_for,omitempty"`
	Members  []texts.TreeMember `json:"members,omitempty"`
	First    string             `json:"first,omitempty"`
	Decide   []string           `json:"decide,omitempty"`
	// A root's stalled architect (architect-stalled): the arm that read it (an
	// ArchitectStallArm) and what the record says for that arm, with the moment it counted its
	// bound from where a project's pause moved that later, what that moment is and the pause.
	Arm              string    `json:"arm,omitempty"`
	QueuedAt         time.Time `json:"queued_at,omitzero"`
	Interrupted      bool      `json:"interrupted,omitempty"`
	Since            time.Time `json:"since,omitzero"`
	ClaimState       string    `json:"claim_state,omitempty"`
	RelaunchFailing  bool      `json:"relaunch_failing,omitempty"`
	StartWritten     bool      `json:"start_written,omitempty"`
	AwaitsPerson     bool      `json:"awaits_person,omitempty"`
	CountedFrom      time.Time `json:"counted_from,omitzero"`
	CountedFromEvent string    `json:"counted_from_event,omitempty"`
	PauseID          int64     `json:"pause_id,omitempty"`
	// A process of the controller's pod stopped for memory (memory-guard-kill): what stopped it
	// in Cause above (a texts.Kill word), the process by its executable, its pid, how much it held,
	// the pod's memory reading and the pod's limit (texts.MemoryGuardKillRecord). Process is a
	// pointer so an executable the launcher sent empty stays on the wire as `process: ""`.
	Process   *string `json:"process,omitempty"`
	PID       int     `json:"pid,omitempty"`
	Size      string  `json:"size,omitempty"`
	PodMemory string  `json:"pod_memory,omitempty"`
	Limit     string  `json:"limit,omitempty"`
	// The task a task-stopped, held or pr-blocked notice names, the place in it of the failed or
	// held step (texts.TaskStoppedRecord, texts.HeldRecord), and the tasks of the plan that need a
	// stopped task and wait for it (texts.TaskStoppedRecord.Waiting); what stopped a task is in
	// Cause above (a texts.TaskStopped word).
	Task    string   `json:"task,omitempty"`
	Step    int      `json:"step,omitempty"`
	Waiting []string `json:"waiting,omitempty"`
	// The versions of plans that the first step did not take, and the plan it runs instead: a
	// texts.PlanRuns word, with an owner's version, the dispatch:// link to its document, its
	// artifact and its giver; why it took none is in Why above (a texts.PlanNotTaken word), and,
	// for an issue whose experiment's group runs the project's default steps, the experiment and
	// the variant name that group (plan-not-taken, texts.PlanNotTakenRecord). A row an earlier
	// release queued names no link, and decodes with none: the decoder refuses an unknown key,
	// never a missing one.
	NotTaken     []texts.PlanVersionFacts `json:"not_taken,omitempty"`
	Runs         string                   `json:"runs,omitempty"`
	RunsVersion  int                      `json:"runs_version,omitempty"`
	RunsDocument string                   `json:"runs_document,omitempty"`
	RunsArtifact string                   `json:"runs_artifact,omitempty"`
	RunsGivenBy  string                   `json:"runs_given_by,omitempty"`
	Experiment   string                   `json:"experiment,omitempty"`
	Variant      string                   `json:"variant,omitempty"`
	// The version of a root's own document a step was registered at that no person approved,
	// where an ancestor's approval opened the step (design-approved, texts.DesignApprovedRecord),
	// and the version Dispatch reports a person's approval current for where its verdict opened
	// the gate a carried root brought with it (carried-gate-opened,
	// texts.CarriedGateOpenedRecord).
	UnapprovedVersion int `json:"unapproved_version,omitempty"`
	CurrentFor        int `json:"current_for,omitempty"`
	// A parent's wait on its open children (awaiting-children, texts.AwaitingChildrenRecord): the
	// start the wait holds, what that start was for in the daemon's own words (HeldFor), the words
	// of another author behind that cause, a review's body or the reason of a worker's move back,
	// in a block of their own (HeldWords, named in Words), with GitHub's id of the review whose body
	// they are (ReviewID) beside its pull request (PullRequest), where a cut body is read whole, and
	// the step the return starts instead where the pull request has not merged by then. A release
	// before ReviewID refuses a row that carries it (DisallowUnknownFields), as it refuses held_words,
	// which every row that carries it carries too.
	HeldStart phase.Phase `json:"held_start,omitempty"`
	HeldFor   string      `json:"held_for,omitempty"`
	HeldWords string      `json:"held_words,omitempty"`
	ReviewID  int64       `json:"review_id,omitempty"`
	ReturnsTo phase.Phase `json:"returns_to,omitempty"`
	// What ended a root's step's wait on an ancestor's approval request, or its standing open on
	// an ancestor's approval (basis-ended, and the resting-root notice of that end:
	// texts.BasisEnd), and a root that rests on an ancestor's
	// approval with its steps and the ancestor's requirements its checks serve (resting-root,
	// basis-changes-requested: texts.RestingRootRecord, texts.BasisChangesRequestedRecord).
	EndedBy           string      `json:"ended_by,omitempty"`
	NewerVersion      int         `json:"newer_version,omitempty"`
	OwnVersion        int         `json:"own_version,omitempty"`
	OwnCurrentFor     int         `json:"own_current_for,omitempty"`
	RegisteredVersion int         `json:"registered_version,omitempty"`
	VerdictVersion    int         `json:"verdict_version,omitempty"`
	RequestState      string      `json:"request_state,omitempty"`
	AcceptedBy        string      `json:"accepted_by,omitempty"`
	AncestorStatus    string      `json:"ancestor_status,omitempty"`
	AncestorPhase     phase.Phase `json:"ancestor_phase,omitempty"`
	RestingRoot       string      `json:"resting_root,omitempty"`
	Steps             []string    `json:"steps,omitempty"`
	Serves            []string    `json:"serves,omitempty"`
	// A hook's prompt that ended undelivered (hook-prompt-undelivered,
	// texts.HookPromptUndeliveredRecord): the hook, and when the message on the issue that names
	// it posts.
	Hook         string    `json:"hook,omitempty"`
	MessagePosts time.Time `json:"message_posts,omitzero"`
	// A pod kept for its disk or taken with it (workspace-kept, workspace-taken:
	// texts.WorkspaceKeptRecord, texts.WorkspaceTakenRecord): what kept it or took it, the pod, the
	// update round and its drift, the agent whose launch took it, the work the read of its
	// workspace found or the read's error, the state of each claim, and where the work went.
	Keep                   string                        `json:"keep,omitempty"`
	TakenBy                string                        `json:"taken_by,omitempty"`
	Pod                    string                        `json:"pod,omitempty"`
	Round                  string                        `json:"round,omitempty"`
	Drift                  string                        `json:"drift,omitempty"`
	BreaksPod              bool                          `json:"breaks_pod,omitempty"`
	VolumeKept             bool                          `json:"volume_kept,omitempty"`
	NotAnswered            []texts.ClaimState            `json:"not_answered,omitempty"`
	Agent                  claim.Agent                   `json:"agent,omitempty"`
	Sandbox                string                        `json:"sandbox,omitempty"`
	WithPod                bool                          `json:"with_pod,omitempty"`
	Changed                bool                          `json:"changed,omitempty"`
	Commits                int                           `json:"commits,omitempty"`
	CommitIDs              []string                      `json:"commit_ids,omitempty"`
	MoreCommitIDs          int                           `json:"more_commit_ids,omitempty"`
	ReadError              string                        `json:"read_error,omitempty"`
	Claims                 []texts.ClaimState            `json:"claims,omitempty"`
	MovedTo                string                        `json:"moved_to,omitempty"`
	MovedToUnread          bool                          `json:"moved_to_unread,omitempty"`
	OldWorkspace           string                        `json:"old_workspace,omitempty"`
	Confirmed              *texts.PodReleaseConfirmation `json:"confirmed,omitempty"`
	Operation              string                        `json:"operation,omitempty"`
	ShimRefused            bool                          `json:"shim_refused,omitempty"`
	Evidence               []string                      `json:"evidence,omitempty"`
	KeptHead               string                        `json:"kept_head,omitempty"`
	KeptCommits            int                           `json:"kept_commits,omitempty"`
	KeptChanged            bool                          `json:"kept_changed,omitempty"`
	Case                   string                        `json:"case,omitempty"`
	PostPause              bool                          `json:"post_pause,omitempty"`
	PodWaiting             []texts.PodWaiterFacts        `json:"pod_waiting,omitempty"`
	LimitValue             *int                          `json:"limit_value,omitempty"`
	AcceptancePullRequests []texts.AcceptancePullRequest `json:"acceptance_pull_requests,omitempty"`
	Open                   []string                      `json:"open,omitempty"`
	Fork                   string                        `json:"fork,omitempty"`
	OtherIssue             string                        `json:"other_issue,omitempty"`
	Exits                  int                           `json:"exits,omitempty"`
	// Words names each field of the notice that holds another author's words, by its path
	// (texts.WordsPaths), with that author and the time.
	Words map[string]texts.WordsMeta `json:"words,omitempty"`
	// Volume is what a volume-near-full notice carries: one sweep of the issue pod's volume as
	// the cache trimmer in that pod's launcher reported it. Only that kind carries one.
	Volume *VolumeNearFull `json:"volume,omitempty"`
	// Count is how many messages the intake gave up that an intake-gave-up notice counts, and how
	// many next changes of its issue a next-change-count notice counts (texts.NextChangeCountRecord);
	// GiveUps names the first of the give-ups, at most giveUpNoticeNames (Postgres.countIntakeGiveUp,
	// texts.IntakeGaveUpRecord). Only those two kinds carry a count, and only intake-gave-up names
	// give-ups (validateNoticeGiveUps): the controller reads the rest in the state.
	Count   int            `json:"count,omitempty"`
	GiveUps []NoticeGiveUp `json:"giveUps,omitempty"`
	// A claim write the store refused for good (claim-write-refused,
	// texts.ClaimWriteRefusedRecord): the claim's generation, the store call that was refused, the
	// state the store holds and the state the daemon tried to write, the server's code, and the
	// constraint the server named or the store's own rule word.
	Generation   uint64 `json:"generation,omitempty"`
	StoreCall    string `json:"store_call,omitempty"`
	StoredState  string `json:"stored_state,omitempty"`
	RefusedState string `json:"refused_state,omitempty"`
	SQLState     string `json:"sqlstate,omitempty"`
	Constraint   string `json:"constraint,omitempty"`
	// OwnerStep is the run an owner-step notice tells (OwnerStepNotice, texts.OwnerStepRecord): the
	// place of the step and the count of starts that began its run. Every owner-step carries it, and
	// no other kind does (validateOutboxPayload). The notice is delivered only while that run is open:
	// a notice of a run that ended is stale, and the daemon's executor finishes it undelivered.
	OwnerStep *NoticeStep `json:"ownerStep,omitempty"`
	// The merged pull request's issue and merge commit, and the open pull request that is still
	// based on its branch (base-merged, texts.BaseMergedRecord). The merged pull request and its
	// branch are PullRequest and Branch above, and the issue of the stacked pull request is Issue.
	MergedIssue        string `json:"merged_issue,omitempty"`
	MergeCommit        string `json:"merge_commit,omitempty"`
	StackedPullRequest string `json:"stacked_pull_request,omitempty"`
	// A pull request merged into a non-default branch recorded as the head of another issue's pull
	// request in the same project and repository (pr-merged-into-base,
	// texts.PRMergedIntoBaseRecord): the branch it merged into and the default branch, that the
	// issue was done before the merge, how the change reaches the default branch (a texts.Reach
	// word) through the pull request Through names into the branch ThroughBase names or a later
	// merge of the branch WaitsFor names, whether the production check follows that path, and that
	// the issue is a root. The merged pull request is PullRequest above.
	Base                 string `json:"base,omitempty"`
	DefaultBranch        string `json:"default_branch,omitempty"`
	AlreadyDone          bool   `json:"already_done,omitempty"`
	Reaches              string `json:"reaches,omitempty"`
	Through              string `json:"through,omitempty"`
	ThroughBase          string `json:"through_base,omitempty"`
	WaitsFor             string `json:"waits_for,omitempty"`
	ProductionCheck      bool   `json:"production_check,omitempty"`
	RootIssue            bool   `json:"root_issue,omitempty"`
	Linked               bool   `json:"linked,omitempty"`
	CloseJudgedAgain     bool   `json:"close_judged_again,omitempty"`
	NoOwnProductionCheck bool   `json:"no_own_production_check,omitempty"`
	// The close's wait for the checks of the goal and the next changes it starts (texts'
	// records_close.go): the status a close-waits notice set back, the check, its deciding result
	// and commit (check-failed, check-unknown, closed-check-failed), how a production check closed and
	// whether no role runs a check after the merge, with each check that has no pass
	// (close-wait-no-result), the checks changed without approval (checks-unapproved), each term of a
	// daily close-wait-standing, the reporter, the defect and the change that carries it
	// (defect-reported), whether reasons joined an open change and each reason of a change
	// (next-change, next-change-count), and each pull request of an issue's generations
	// (next-change-count). A record of the kind says what each one means for that kind.
	SetBack      string                `json:"set_back,omitempty"`
	Check        string                `json:"check,omitempty"`
	Result       string                `json:"result,omitempty"`
	Commit       string                `json:"commit,omitempty"`
	Outcome      string                `json:"outcome,omitempty"`
	NoCheckRole  bool                  `json:"no_check_role,omitempty"`
	NoPass       []texts.CheckAnswer   `json:"no_pass,omitempty"`
	Checks       []string              `json:"checks,omitempty"`
	Unread       *texts.WaitUnread     `json:"unread,omitempty"`
	Unapproved   *texts.WaitUnapproved `json:"unapproved,omitempty"`
	Beneath      []texts.WaitIssue     `json:"beneath,omitempty"`
	OpenChildren []texts.WaitIssue     `json:"open_children,omitempty"`
	Production   *texts.WaitProduction `json:"production,omitempty"`
	Reasons      []texts.NoticeReason  `json:"reasons,omitempty"`
	TreeLingers  bool                  `json:"tree_lingers,omitempty"`
	ReportedBy   claim.Role            `json:"reported_by,omitempty"`
	Defect       int64                 `json:"defect,omitempty"`
	NextChange   uint64                `json:"next_change,omitempty"`
	Joined       bool                  `json:"joined,omitempty"`
	PullRequests []string              `json:"pull_requests,omitempty"`
	// A next change's branch or working copy (next-change-workspace): the branch's tip, the merged
	// head, the head of the base the tip does not hold and the shim's answer to a refused start; and
	// a branch row refused for good (branch-refused): the write, its error (the far side's text,
	// bounded as the row kept it and quoted), and whether a later branch row tries the create again.
	Tip        string `json:"tip,omitempty"`
	MergedHead string `json:"merged_head,omitempty"`
	BaseHead   string `json:"base_head,omitempty"`
	ShimAnswer string `json:"shim_answer,omitempty"`
	Write      string `json:"write,omitempty"`
	Error      string `json:"error,omitempty"`
	Retried    bool   `json:"retried,omitempty"`
}

// NoticeStep is one run of a step of an issue as an owner-step notice names it: the place of the
// step in its task (StepPlace) and the count of starts of that place that began the run
// (StepStart.Starts). It keeps a copy of the shape of texts.OwnerStepRun, so that the place of the
// step stays a method of this type (TestTheShapesRecordKeepsAreTheShapesTheRecordsDeclare).
type NoticeStep struct {
	Task   string `json:"task"`
	Kind   string `json:"kind"`
	Place  int    `json:"place"`
	Starts int64  `json:"starts"`
}

// StepPlace is the place of the step the run is of.
func (s NoticeStep) StepPlace() StepPlace {
	return StepPlace{Task: s.Task, Kind: s.Kind, Place: s.Place}
}

// NoticeGiveUp names one message the intake gave up, in an intake-gave-up notice: its record's id
// in intake_failures, which a replay or a discard names, the consumer that delivered it and its
// subject (texts.GiveUp).
type NoticeGiveUp = texts.GiveUp

// NoticeFailure is why a claim failed, as the notices of that failure name it: Cause is the one
// word the site that failed the claim chose, Detail the sentence that site wrote beside the word
// (supervise.FailureCause and supervise.Claim.Failure), and the four counts the failure left,
// each beside the limit it is measured against: LaunchFailures and Deaths both run out at the
// launch failure limit, and the prompt counts at one of their own. Death is why the claim's
// process was last found gone and StartFailure why its last start produced no running agent,
// each as the claim recorded it and each absent where it recorded none (dispatch://INFRA-714 R6):
// two answers to two questions, never merged into one sentence. The cause is a string here, as
// UpdateWaiting's state is, so the record package stays below the supervisor it reports on; the
// two words are the ones an agent reads of the same failure over the API
// (api.ClaimFailureView), so one failure reads the same on both surfaces.
//
// Every count is named, zero or not: `deaths 0 of 3` is what tells the reader the deaths are not
// what ran out, which an absent key would leave it to guess. The shape is the one the records of
// the list declare (texts.NoticeFailure).
type NoticeFailure = texts.NoticeFailure

// FailureBudget is one of a failed claim's counts beside the limit it is measured against, both
// as the failure left them (texts.FailureBudget).
type FailureBudget = texts.FailureBudget

// UpdateStalled is what an update-stalled controller notice carries (texts.UpdateRound): the
// update round the daemon opened over an issue's pod, and why something holds it past its bound
// (the daemon's tellUpdateStalled). Round is the round's identity (supervise.Claim.UpdateRound)
// and Pod the pod it was opened over. Images and Settings are the drift the round was opened for,
// each changed image by its short digest and each changed setting by its key; Reasons is that
// drift as the text a round an older daemon opened records, one string and never a list, since a
// single reason of that text carries ", " inside it already. Waiting is every claim of the issue
// with a session that has not failed (the daemon's noticeClaims), each with its role, its state
// and whether it answered. A claim the daemon suspended is listed too, although the round neither
// asks it nor waits for it, unless a project's pause stopped its agent and still owes that role a
// launch (internal/daemon's podHolds.owes). So the controller finds the claims in the round, and
// which of them are suspended and by whom, without reading the whole claims list; what each entry
// says is UpdateWaiting's. Its MarshalJSON keeps `waiting` an array on the wire, empty rather
// than `null`: the plugin's strict reader refuses a null. The notice's issue is the outbox row's
// own.
type UpdateStalled = texts.UpdateRound

// ProjectPause is what the controller is told when the operator pauses or resumes its project
// (decision 24 of dispatch://INFRA-3759, texts.ProjectPause): who acted, when, and why. A
// project-paused notice names the pause the act began and the reason it was given, the words of
// who paused, bounded at texts.OneAct and named in the notice's words object (pause.reason); a
// project-resumed notice names the pause the act ended, which is its why, and carries no reason
// of its own.
type ProjectPause = texts.ProjectPause

// PauseActor is who paused a project or ended its pause: the kind `controller` with the
// controller's session id, or the kind `operator` with no session (texts.PauseActor). The store
// records the same two shapes (store.PauseActor, the checks of project_pauses).
type PauseActor = texts.PauseActor

// The two kinds of PauseActor.
const (
	PauseByController = "controller"
	PauseByOperator   = "operator"
)

// validateProjectPause holds the account p of a notice of kind to its kind's fields: an id, an
// actor of one of the two shapes, a moment, and a reason with words in it on a project-paused
// notice and none on a project-resumed notice.
func validateProjectPause(p ProjectPause, kind NoticeKind) error {
	if p.ID <= 0 || p.At.IsZero() {
		return fmt.Errorf("a %s notice names its pause and when it was acted on", kind)
	}
	switch p.By.Kind {
	case PauseByController:
		if p.By.Session == "" {
			return fmt.Errorf("a %s notice by the controller names the controller's session", kind)
		}
	case PauseByOperator:
		if p.By.Session != "" {
			return fmt.Errorf("a %s notice by the operator names no session; it names %q", kind, p.By.Session)
		}
	default:
		return fmt.Errorf("a %s notice is by the controller or the operator, not %q", kind, p.By.Kind)
	}
	if kind == ProjectPausedNotice && strings.TrimSpace(p.Reason) == "" {
		return fmt.Errorf("a %s notice names the reason the project was paused", kind)
	}
	if kind != ProjectPausedNotice && p.Reason != "" {
		return fmt.Errorf("a %s notice carries no reason; only a project-paused notice does", kind)
	}
	return nil
}

// VolumeNearFull is one sweep of an issue pod's volume as the trimmer in its launcher process
// reported it (shimwire.LauncherVolumeReport), plus the pod it was of, which the report does not
// carry: the launcher is authenticated for one pod and the session names it (texts.VolumeSweep,
// the shape the volume-near-full record declares). It is what a volume-near-full notice tells the
// issue's architect, and the one thing in Legion that sees the volume the roles of an issue share
// fill under them (INFRA-2009).
//
// It holds everything the report holds. Trimmer is the identifier the trimmer minted for itself
// when the launcher process started, which is what counts a restarted roles container apart from
// the first episode, Episode the trimmer's own episode number and RaisedBy what raised it
// (shimwire.VolumeEpisodeFirst, VolumeEpisodeRecovery, VolumeEpisodeRise). UsedBytes and
// FreeBytes are the volume as the sweep's last reading saw it and FreedBytes what the sweep
// freed, read from the volume and never counted from the bytes unlinked: the sweep's first
// reading's used bytes less its last's, negative where the volume's used bytes grew while the
// sweep ran. StopReason is why the sweep stopped, in the trimmer's own words, and RefusedReads
// the /proc reads the kernel refused that no report had carried yet, of this sweep and of earlier
// ones that sent no report: one per process the trimmer could not read, or one for /proc itself
// when /proc could not be listed.
//
// Sizes are the size walk's targets with their two age splits (VolumeSize), SizesAt when they
// were measured — a report made between walks carries the last walk's numbers with that walk's
// time, and a report no walk has measured for, such as a switched-off trimmer's, carries none,
// which the row leaves out (texts.VolumeSweep) — SizesPartial a walk its budget or the
// container's stop cut before it reached every target, which is the one way a walk ends early,
// and SizesMissing every target the walk did not measure at all, and the volume root or an
// immediate child of it where the walk did not list one in full, each with its reason where a read
// was refused (VolumeMissing): a directory it could not open or list, a file whose lstat was
// refused, and, of a walk that was cut, every target it had not measured when it was cut, as far
// as the report's cap and counted past it (SizesMissingOmitted) — where the cut came while it
// listed them, every one it had listed, the child of the volume root whose names it was reading,
// whole, and every child it had not yet listed, or the volume root alone where the cut came inside
// the root's own listing
// (shimwire.LauncherVolumeReport). A directory the walk could read only in part is a
// size that names the first read under it the walk did not make, one the kernel refused or a
// directory deeper than the walk descends (VolumeSize). Faults are the panics the trimmer
// recovered from, each with its stack, and SwitchedOff the report no sweep produces: the trimmer
// has stopped itself after three faults in a row, and the daemon sends that one whatever its
// bounds stand at, since the protection this notice exists for has stopped on exactly the pod
// that has been reporting.
//
// The four Omitted counts are how many entries the launcher's own bound left out of each list,
// which it cuts because a path two levels under /legion is a name a role of the pod chose and a
// pod may hold thousands of them (internal/launcher's bound, and its walk's own for the sizes,
// which keeps the largest): a reader of a notice is never shown a cut list as the whole of what
// the trimmer measured.
//
// It is a shape the daemon's own packages declare rather than the wire's because it is a durable
// payload: an outbox row's JSON is read back by a daemon of a later release (the re-hold's decode,
// Notice's own), so the shape a row carries must be one the daemon owns and can keep. Its
// MarshalJSON keeps `sizes` an array on the wire, empty rather than `null`, as UpdateStalled keeps
// `waiting` one: the plugin's strict reader refuses a null.
type VolumeNearFull = texts.VolumeSweep

// VolumeSize is one target of the trimmer's size walk — a directory two levels under the pod's
// volume root, a regular file beside such directories in an immediate child of the root, or an
// immediate child of the root that holds no directory of its own — as the walk measured it: the
// bytes of the regular files under it, or of the file itself, and of those the bytes of the files
// whose modification time is more than an hour old and more than a day old, which are what tell
// a reader a working set from cold bytes. Refused names the first read under Path the walk did
// not make — one the kernel refused, or a directory deeper below Path than the walk descends,
// which it does not open — as Path/<name> for a name in it and Path/.../<name> (depth N) for a
// name N levels below it, and Refusals is how many such reads there were in all: a size that
// carries them is a lower bound of the directory's own, never the whole of it. A target the walk
// read nothing of is no size but one of SizesMissing (VolumeMissing, shimwire.LauncherVolumeSize;
// texts.VolumeSize).
type VolumeSize = texts.VolumeSize

// VolumeMissing is one target the trimmer's size walk measured none of, or the volume root or an
// immediate child of it that the walk did not list in full, and why where a read was refused: the
// read and the kernel's answer, as `openat: permission denied`, for a directory the walk could
// not open or list or a file whose lstat was refused, and nothing for one the cut of a walk left
// unmeasured, which VolumeNearFull.SizesPartial says (shimwire.LauncherVolumeMissing;
// texts.VolumeMissing).
type VolumeMissing = texts.VolumeMissing

// UpdateWaiting is one claim the notice lists (UpdateStalled.Waiting, texts.UpdateWaiting): its
// token, the role it holds, the state it is in (supervise.ClaimState — the agent of a claim under
// a suspension that holds waits for a resume by whoever may lift that suspension, which the
// entry's suspended_by names, and the round waits for no other suspended claim but one whose agent
// a project's pause stopped while the pause still owes that role a launch, internal/daemon's
// podHolds.owes; a pod round lists no `failed` claim, whose machine records no round), and
// Answered for a claim that has already answered this round.
//
// The contract the claim's plugin records is not here. A plugin with no ready_for_update op is
// asked like any other, on its role's own topic (UpdateAsk), and the round ends at its bound
// whether or not it answers, so such a claim is one the round is waiting on like any other, and
// the reader of the notice has nothing of its own to do about it.
//
// Answered tells the reader what each role said. It is no list of roles to prompt: the round
// ends at its bound whether or not a role answers, and the notice is told only for what holds the
// round past that bound.
type UpdateWaiting = texts.UpdateWaiting

// BlockedIssue is one issue Legion waits on another issue for and the issues it waits on that are
// not done, in the order Dispatch lists them (blockers.Unfinished): a root admission skips, a
// child the workflow holds at `admitted`, or a started issue that gave its admission slot back
// for the wait. It lives below both readers, so the tick notice above and the state's `blocked`
// (api.BlockedIssue, an alias of this type) carry one shape rather than two that could drift: the
// shape the tick's record declares (texts.BlockedIssue), whose MarshalJSON keeps `blockedBy` an
// array on the wire, empty rather than `null`, since the plugin's reader refuses a null.
type BlockedIssue = texts.BlockedIssue

// SilentIssue is one issue whose phase worker nothing will prompt, as the tick notice above
// carries it: the issue, the role whose claim is silent, the moment that claim's agent last
// stepped (supervise.StepRecord.LastStep), and how long it has been quiet. For a plain silence
// the last step is never the zero time, which workflow.SilentPhaseWorker refuses to judge from;
// an entry of the other kind below, judged by its report alone, names neither where the claim's
// record holds no step (texts.SilentIssue leaves both out).
// It is the shape the tick's record declares (texts.SilentIssue), named here beside BlockedIssue
// for the same reason that one is: one shape of the fact, named where every reader of the notice
// can see it.
//
// BackgroundSince is set on an entry of the other kind alone: a worker whose own session's
// report of background work has stood past `worker_background_hours`
// (workflow.BackgroundStalledWorker), which the daemon tells of and never prompts. It is the
// moment of that report (RoleClaim.ActivityAt), and absent from a plain silence's entry.
//
// Silent is text rather than a number of seconds or a time.Duration, and it is
// time.Duration.String's own text rounded to the minute ("2h30m0s"): the controller reads this
// list in the day's report, where a reader needs the length at a glance, and the `worker-silent`
// notice the issue's architect was sent states the same silence the same way (workflow's
// WorkerSilentNotice). The minute is the smallest unit any of this is measured in — the sweep
// that finds a silence runs every minute, and the bound is `worker_silence_minutes` — so no
// reader is owed the seconds.
type SilentIssue = texts.SilentIssue

// TickSlots is the slots reading a tick notice carries (Notice.Slots): the counts the tick's
// record states (texts.SlotsReading), and Line, a key a tick row of an earlier release carries
// beside them.
type TickSlots struct {
	texts.SlotsReading
	// Line is the reading as one sentence (SlotsLine), which an earlier release wrote in the slots
	// of every tick notice it queued, its Notice.Slots being a SlotsReading. No tick of this release
	// carries it: the tick's record states the reading as its counts alone. It stays because the
	// outbox decodes a payload strictly and refuses an unknown field (DecodeOutboxPayload): without
	// it a tick row that release queued fails on every attempt, and while that row stands no later
	// tick is queued (Store.ControllerNoticePending), so the controller gets no tick, and no daily
	// report, until an operator deletes the row. The decode takes the sentence and keeps none of it
	// (droppedString), so the tick published from such a row states the record's counts alone, as
	// every tick of this release does. It can go once no daemon of a release before this one shares
	// the database and no unsent controller_notice row holds it.
	Line droppedString `json:"line,omitzero"`
}

// droppedString is a string key that a row an earlier release queued carries and this release
// does not read (TickSlots.Line). Its decode takes a JSON string and keeps nothing of it, so it is
// always empty and is never encoded (omitzero).
type droppedString struct{}

// UnmarshalJSON takes data, which must be a JSON string, and keeps nothing of it.
func (*droppedString) UnmarshalJSON(data []byte) error {
	var dropped string
	return json.Unmarshal(data, &dropped)
}

// CatchUp is what an architect is told of the issues it owns when its claim is ready at a launch
// (a catch-up notice). It is a child's own architect's first instruction, since a child's first
// phase start launches that architect with no task; a tree's root architect is launched with the
// task its record derives (workflow.ArchitectStartTask), or with none where it derives none, and
// is told its tree here beside it. The generation of the architect's own issue and the launch of
// the architect's claim it was written for are the ones the row was queued at, and the rest is
// read from the record when the notice is delivered: the issues the architect owns (CatchUpTree),
// composed again in the delivery's own read (workflow.TreeCatchUp), and the decisions of Kept the
// notice names, each asked again of the gates as the delivery reads them
// (workflow.CatchUpKept, workflow.SupersedingApproval), so it names no decision that stopped being
// the person's word while the row waited, and names the kept approval as a kept-decisions task
// does, not in a fill window and at the latest version the gate records. The notice that is
// published carries that; the row keeps Kept as it was queued. Kept is what a person decided on
// the tree while nobody in it could hear
// it and the start did not name (a decision made while the architect's claim had ended, before
// this relaunch), each decision with its words; empty when there is none, and on every child's
// catch-up, since what is kept for a tree is its root architect's to hear. Kept is what the row
// claimed for that telling when it was queued, and it stays the row's: a published catch-up
// forgets it (Store.ForgetKeptDecisions), a catch-up a newer one supersedes hands it over to a
// fresh catch-up instead (workflow.Engine.HandOverKept), and one that finishes undelivered any other way
// leaves it all for the architect's next ready to name again. Decided is those decisions in the
// words of workflow.KeptDecisionsTask, as a catch-up an older daemon queued carries them: this
// daemon writes none, and a delivery of a row that names Kept tells none of it.
//
// What the last let-go of the architect's process ended, which the ready that queued the row
// carried (intake.ClaimReady.Relaunch), rides on the notice beside the catch-up (Notice.Relaunch,
// texts.CatchUpRecord), not in it. It stays the row's, as Generation and Launch do, since what
// ended before the launch is no part of the tree a later read restates, and it goes out with the
// publish, so a re-held copy, which carries only what the publish carried (Published), keeps it
// for its own delivery.
//
// A row an earlier release queued carries the sentence of that in the catch-up too (Relaunch), and
// the key is here so that such a row still decodes: DecodeOutboxPayload refuses a key it does not
// know, and a row it refuses fails every state read that passes it. This release puts the key on
// no row of its own, so a rollback leaves no row the earlier release refuses for it. What the
// delivery tells of it is the daemon's recomposedCatchUp.told.
//
// It keeps record's own type rather than naming texts.CatchUpFacts, so that Gates keeps its
// DesignStep and Kept its DecisionKind; its JSON, CatchUpTree's keys in its place, is that
// record's, key for key (TestTheShapesRecordKeepsAreTheShapesTheRecordsDeclare).
type CatchUp struct {
	Generation uint64 `json:"generation"`
	Launch     uint64 `json:"launch"`
	Relaunch   string `json:"relaunch,omitempty"`
	CatchUpTree
	Decided string         `json:"decided,omitempty"`
	Kept    *KeptDecisions `json:"kept,omitempty"`
}

// CatchUpTree is the record half of a catch-up: the issues the architect owns as
// workflow.TreeCatchUp reads them, which the delivery replaces whole with its own read, so no part
// of it reaches the architect as the row was queued. It is embedded in CatchUp, so its fields are
// the payload's own keys: whether a hand-over created the root at this generation with its
// child's phase and pull request (HandedOver) and whether its old root's gate came with them
// (Carried), the design gate step by step (Gates), and the issues the architect owns — a root's
// whole tree, a child's own issue and every issue under it: Issues names each one that is not
// done, with its fields, and Done each one that is done, by its key alone. A child registers no
// gate and no hand-over creates one, so a child's catch-up states no step and is neither handed
// over nor carried. A handed-over root's workers already run their phases, so its architect
// decomposes nothing anew; one that carried no gate registers its own spec. Unreleased names each
// child its architect filed and has not released, and Accepting the keys of the issues that wait
// in accepting for this architect's acceptance, which no worker gives. Resting names, for each
// owned issue still in the workflow, every root whose design-gate step rests on that issue's
// approval and still stands in the workflow (RestingRoot), which holds that issue's sign-off and
// close, and its retro where its task has no acceptance step, while any of them does.
type CatchUpTree struct {
	HandedOver bool                    `json:"handed_over,omitempty"`
	Carried    bool                    `json:"carried,omitempty"`
	Gates      []CatchUpGate           `json:"gates"`
	Issues     []CatchUpIssue          `json:"issues"`
	Done       []string                `json:"done,omitempty"`
	Unreleased []texts.UnreleasedChild `json:"unreleased,omitempty"`
	Accepting  []string                `json:"accepting,omitempty"`
	Resting    []CatchUpResting        `json:"resting,omitempty"`
}

// CatchUpResting is one root resting on an owned issue's approval as a catch-up names it
// (RestingRoot): the root, the issue whose approval it rests on, the steps of the root that rest
// on it and the phase the root stands in.
type CatchUpResting struct {
	Root  string       `json:"root"`
	On    string       `json:"on"`
	Steps []DesignStep `json:"steps"`
	Phase phase.Phase  `json:"phase"`
}

// CatchUpGate is one design-gate step as a catch-up states it: the step, whether a person must
// approve its document (Gated), the document as a dispatch:// link (Document, workflow's stepRef:
// the reference the start task names it by too) and, once the architect has registered it, the
// artifact it is registered as, its latest version, the version a person approved, if any, and
// whether the step is open. Unregistered says the root holds no record of the step at all, which
// is the step its architect has still to register.
//
// A step can also stand open on an ancestor's approval, or wait, closed, on an ancestor's open
// approval request (dispatch://INFRA-3320, R1 and R2): Basis names that approval or that request,
// and Pending says the step waits on the request. A step open on a basis reads Open with no
// Approved, since no person approved the version the root registered, so a relaunched architect
// reads the step as open and registered on its ancestor's approval rather than as one a person
// approved, or as one it must ask a person to approve. A pending step reads Open false, Pending,
// and the version a person approved of the root's own document, if any. A step whose basis has
// ended carries neither, and reads as registered on the root's own document.
//
// A catch-up carries one entry for each step the root must hold open before its tree works
// (TreeGate.Required: the steps the tree is gated on, or spec alone where none), so a deployment
// that gates nothing carries the one spec entry with Gated false: that registration opens the
// step at once and asks no person, which is what the policy word `off` said. The list replaced
// that word, because one word cannot name a list and each entry now says its own step's part of
// it. A criteria row the architect registered beside a deployment that gates spec alone of the two
// is an entry with Gated true, since that row holds the tree as the spec's does. Its JSON is
// texts.CatchUpGate's, with the step a DesignStep here. A catch-up an older daemon queued names no
// Document.
type CatchUpGate struct {
	Step         DesignStep    `json:"step"`
	Gated        bool          `json:"gated"`
	Unregistered bool          `json:"unregistered,omitempty"`
	Document     string        `json:"document,omitempty"`
	Artifact     string        `json:"artifact,omitempty"`
	Version      int           `json:"version,omitempty"`
	Approved     int           `json:"approved,omitempty"`
	Open         bool          `json:"open"`
	Pending      bool          `json:"pending,omitempty"`
	Basis        *CatchUpBasis `json:"basis,omitempty"`
}

// CatchUpBasis is the ancestor's approval a step stands open on, or the ancestor's open approval
// request it waits on, as a catch-up names it (GateBasis, texts.CatchUpBasis): its version is,
// for an approval, the ancestor's latest version whose approval by a person Dispatch reported
// standing when the root registered, and so names no version a person approved
// (GateBasis.Version), and for a request the version it asks a person to approve.
type CatchUpBasis = texts.CatchUpBasis

// CatchUpBasisOf is basis as a catch-up names it.
func CatchUpBasisOf(basis GateBasis) *CatchUpBasis {
	stated := &CatchUpBasis{Issue: basis.Issue, Artifact: basis.ArtifactID, Version: basis.Version,
		Approver: basis.Approver, ApprovedAt: basis.Approval.At}
	if basis.Pending != nil {
		stated.Ask = basis.Pending.Ask
	}
	return stated
}

// CatchUpIssue is one issue of the tree as a catch-up lists it: an issue that is not done
// (texts.CatchUpIssue).
type CatchUpIssue = texts.CatchUpIssue

func (Notice) OutboxKind() OutboxKind { return OutboxKindNotice }

// Published is the notice the runner publishes for outbox row id, and the dedupe key it goes under:
// a re-held copy goes under the key of the row it copies, and without ResendOf. The account of
// the wake pacing goes out with neither (WithPacingOf): it is the daemon's own bookkeeping of the
// row, and what the pacing did says nothing to the architect that reads the notice (the daemon's
// wakeRan writes it to the log instead). A re-held copy carries only what the publish carried:
// the daemon's exceptionNotice decodes the listener's report into a notice and puts nothing back,
// and only the receipt-timeout path restores the account by hand (the daemon's noticeAnswered).
// Both then validate the copy before queueing it (reholdNotice, through NewOutboxRow), so a field
// validateOutboxPayload requires for its kind, as it requires CatchUp of a catch-up notice, is
// stripped here only together with a restore of its own there, or every re-hold of that kind is
// refused for want of it (record's TestAPublishedNoticeIsStillAValidOutboxPayload).
func (n Notice) Published(id int64) (Notice, string) {
	n = n.WithPacingOf(Notice{})
	if n.ResendOf == 0 {
		return n, OutboxKey(id)
	}
	copied := n.ResendOf
	n.ResendOf = 0
	return n, OutboxKey(copied)
}

// UrgencyVariant is the variant n's urgency is read with (texts.UrgencyOf): its keys of the same
// names. The daemon's publish of a notice (the daemon's noticeUrgency) and the publish capture
// program (internal/notify/publishcapture) both read it here, so they give a notice the same
// urgency.
func (n Notice) UrgencyVariant() texts.Variant {
	return texts.Variant{Role: n.Role, Phase: n.Phase, To: n.To, Change: n.Change, Hold: n.Hold, Head: n.Head,
		StepType: n.StepType, Verdict: n.Verdict}
}

// WithPacingOf is n carrying from's account of the wake pacing: the moment the pacing let the
// catch-up out and the moment its hold began, the turns it waited, and the due time its join was
// given with what moved it (PacedAt, PacedFrom, PacedTurns, PacedDue, PacedPassedBy,
// PacedLeftAhead, PacedLate). It is the one statement of which fields that account is, for the
// publish that strips it (Published, from the zero notice) and the re-hold that puts it back on
// the copy (the daemon's noticeAnswered), so a field added to the account is stripped and carried
// alike.
func (n Notice) WithPacingOf(from Notice) Notice {
	n.PacedAt, n.PacedFrom, n.PacedTurns = from.PacedAt, from.PacedFrom, from.PacedTurns
	n.PacedDue, n.PacedPassedBy, n.PacedLeftAhead, n.PacedLate = from.PacedDue, from.PacedPassedBy, from.PacedLeftAhead, from.PacedLate
	return n
}

// CatchUpHeldAt is the moment a catch-up the wake pacing holds is written at, in its row's
// next_at and in its notice's PacedAt: a moment no clock of this daemon reaches, which is the row
// having no due moment until the pacer lets it out (ReleaseHeldCatchUp). A place in the pacing's
// queue has no moment of its own until then (dispatch://INFRA-5682 R1), and the row has to stand
// in the outbox meanwhile, so that a restart finds it and joins it to the queue again (the
// daemon's catchUpPacing). The outbox runs a row only once it is due, so no lane takes a held row
// up, and a reader of a notice's due moment that meets this one (CatchUpIsHeld) reads the pacer's
// estimate for the row's place instead (the daemon's pacedCatchUps and deliverNotice).
var CatchUpHeldAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// CatchUpIsHeld is whether at, a row's next_at or a notice's PacedAt, is CatchUpHeldAt: the
// moment of a catch-up the wake pacing still holds in its queue, which is no due moment. The
// daemon's earlierNoticeFor, catchUpPacing.restore and pacedCatchUps, where it names a row's moment
// in the state's wakesWaiting, test the moment with it, so none of them takes it for a deadline.
// Two statements of the store compare next_at with CatchUpHeldAt itself (ReleaseHeldCatchUp,
// CatchUpHeld), and the other readers rely on the held moment sorting after any now: the outbox
// runs a row only once its next_at has come, and the daemon's releaseWaiting and pacedCatchUps
// tell a held notice by a PacedAt still ahead of now.
func CatchUpIsHeld(at time.Time) bool {
	return at.Equal(CatchUpHeldAt)
}

// ControllerNotice is a Notice for the project's controller alone, published to the controller's
// role topic once the registered controller session holds that role live (the daemon's outbox,
// controllerNotice), in an outbox row of its own, so its publish retries apart from the
// architect's notice row. It is published as the Notice it is.
type ControllerNotice Notice

func (ControllerNotice) OutboxKind() OutboxKind { return OutboxKindControllerNotice }

// The controller notices, each of a kind this comment names and each in a row of its own
// (#4065). A triage notice's root is unrecorded, so no architect owns it; a slot-free notice
// names the issue whose slot admission released while no waiting issue took it. A todo notice
// names an issue not handed to Legion that changed in `todo` while a slot stood free. On either
// of the two the controller runs its prioritization pass and its deployment's intake. A tick is
// the daemon's periodic wake, whose issue is the project key. An update-stalled notice names an
// issue whose update round has passed its bound (`pod_update_grace_minutes` after it opened)
// while something still holds it: a holding suspension of a role the round asks, a pod
// replacement that failed (ReplacePod, or ReplaceIssuePod for a pod with no role process
// in it), no claim recording a process in the round's pod (or in any pod), claims recording two
// pods, or a pod the runtime cannot read. No process in the round's pod holds the round past its
// bound only where a suspension that holds (an operator's or the controller's) holds a role of
// it, where the runtime cannot say which pod the issue's Sandbox holds, or where the replacement
// by issue is refused or not offered (runtime.IssuePodReplacer): otherwise the daemon replaces
// that pod by issue at the bound. It is told once per round (the daemon's reconcilePodUpdates).
// A provider-errors notice names an issue whose role has ended six turns in a row in a provider
// error: its Role is that role, and the fields of its record (texts.ProviderErrorsRecord) name the
// turns, the model and the HTTP status the provider answered, where it answered one, Oh My Pi's
// class of the error where the daemon names it, and what the daemon does about the last turn: how
// often at most it sends the task again, or that the turn ran no prompt of the daemon's
// (supervise's tellOfProviderErrors, ProviderErrorsNotice). It is told once for each run of such
// turns (supervise.Claim's ProviderErrorRun says what ends a run); nothing is held and nothing is
// bounded, because a chain's bottom refusing deterministically costs one request every ten minutes.
// It is one of the two kinds of these that an architect is told as well, in a notice row of its
// own, with claim-write-refused below (the daemon's providerErrorRunReached says which architect,
// and for which run none). A tree-stalled notice names a root of the daemon's own whose tree has
// stopped: nothing of the tree has moved for longer than `stalled_tree_notice_hours`, no claim of
// it is at work, and it does not wait by design (admit's tellStalledTrees says which trees are
// told). Its issue is that root, and the fields of its record (texts.TreeStalledRecord,
// admit.TreeStalledNotice) name how long the tree has been quiet, each issue the workflow still
// runs with its phase, each role whose turn it is and its pull request and state, what the
// controller reads first, and what it decides among. It is told once for each stall: the daemon
// marks the root with the movement the notice was told for, and tells again only once the tree
// moves past that mark. When admission sends each is its rule (admit.Admission.wakeController and
// its callers, admit.Admission.TellController).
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
// readings ArchitectStallArm names below. Its Role is the architect, its Arm the arm, and the
// fields of its record (texts.ArchitectStalledRecord) what the record says for that arm; a row
// an older daemon queued names the arm and the rest in Reason. One root raises one notice per arm,
// per run of its tree (Store.TellArchitectsStalled, admit's architectStalls), so a root that
// two arms read raises two and neither hides the other. Nobody inside the tree is told: the
// architect is the role that would be, and each arm is a reading that it did not take, cannot be
// reached, or has not moved (dispatch://INFRA-2614).
//
// A pod-wait-held notice names an issue whose pod was built before the deployment defined a role
// that waits for it, without its role or claim slot, or whose launch the runtime refused for an
// update round. The pod can remain held by a suspension, an old pause, an unavailable idle release,
// a workspace decline or the project's update-round limit. The record names those facts;
// nobody is told to delete a disk that can hold unpushed work.
//
// A memory-guard-kill notice names one of the controller's own programs that the memory guard of
// the controller's pod ended with SIGKILL because the pod was near its memory limit, or that the
// controller's microVM pod's own kernel stopped because the pod ran out of memory. Its issue is
// the project key, as a tick's is, and the fields of its record (texts.MemoryGuardKillRecord) name
// what stopped the process, the process by its executable, with none of its arguments, its pid,
// its size, the pod's reading and the limit (workflow's controllerMemoryGuardKill), and no Role,
// which would be its reader's own; a row an older daemon queued names the controller in Role and
// the rest in Reason, with what to run instead. Each kill is a row of its own, written by the
// workflow in the kill's own fact and never through admit.Admission.wakeController, whose rule
// keeps one unsent notice per kind: two kills are two programs ended, and the second must not be
// dropped behind the first.
//
// A project-paused notice tells the controller that the operator paused its project, and a
// project-resumed notice that the operator resumed it (decision 24 of dispatch://INFRA-3759). Its
// issue is the project key, and its Pause names who acted, when, and why: the pause's reason, or
// the pause the resume ended (ProjectPause). Each is queued in the pause's or the resume's own
// transaction (store's Pause and Resume); the controller's own pause or resume tells it nothing.
//
// An intake-gave-up notice counts the messages the intake gave up while it waited for its
// publish, and names the first giveUpNoticeNames of them, each by its record's id with its
// consumer and its subject: the fields of its record (texts.IntakeGaveUpRecord, which GaveUpNotice
// builds), Count and GiveUps. Its issue is the project key, as a tick's is, and it carries no
// role; a row an older daemon queued names no issue, and the row's own issue column, the project
// key, names it. The give-up writes it, and only while a controller is registered
// (Postgres.GiveUpIntakeMessage, countIntakeGiveUp): the first give-up of a burst opens it, due
// giveUpNoticeDelay later, each later give-up joins it while no publish has taken it, and one that
// finds it leased or given back to retry opens the next. Nobody inside a tree is told: the message
// is the intake's, of no issue an architect runs, and the controller replays or discards it
// (dispatch://INFRA-1575).
//
// A closed-check-failed notice names an issue that this release closed by its checks
// (issues.closed_on_checks_at), the check, and the result that recorded a fail after that close.
// Legion opens and reopens nothing for the issue, and the controller routes the fail as it routes
// any defect. No earlier release decodes the kind, so block A of the done-by-checks migration
// deletes its unsent rows.
//
// A claim-write-refused notice names a claim whose write the store refused for good (supervise's
// SortClaimWriteFailure): the store, the server or the driver judged the row the daemon's memory
// held, so the daemon put the claim back to the row the store holds and asks the agent for its
// state. Its Role is the claim's role, and the fields of its record (texts.ClaimWriteRefusedRecord)
// name the claim's generation, the store call, the stored and the refused state, the SQLSTATE and
// the constraint (workflow's claimWriteRefused, which says which architect is told, and for which
// claim none: NoticeStartsAtParent). The controller's copy is queued in the fact that tells the
// refusal, beside the architect's notice, and never through admit.Admission.wakeController: the
// daemon applies that fact once for each claim, generation, SQLSTATE and constraint, also across
// a restart (the daemon's claimWriteRefused).
//
// Each is the kind of the one list that bears its name (texts/kinds.go), where the list marks it
// a controller notice.
const (
	TriageNotice              NoticeKind = texts.Triage
	SlotFreeNotice            NoticeKind = texts.SlotFree
	TodoNotice                NoticeKind = texts.Todo
	TickNotice                NoticeKind = texts.Tick
	ParkedDecisionNotice      NoticeKind = texts.KeptDecisionNotice
	UpdateStalledNotice       NoticeKind = texts.UpdateStalled
	ProviderErrorsNotice      NoticeKind = texts.ProviderErrors
	TreeStalledNotice         NoticeKind = texts.TreeStalled
	ArchitectStalledNotice    NoticeKind = texts.ArchitectStalled
	PodWaitHeldNotice         NoticeKind = texts.PodWaitHeld
	MemoryGuardKillNotice     NoticeKind = texts.MemoryGuardKill
	ProjectPausedNotice       NoticeKind = texts.ProjectPaused
	ProjectResumedNotice      NoticeKind = texts.ProjectResumed
	IntakeGaveUpNotice        NoticeKind = texts.IntakeGaveUp
	ClosedCheckFailedNotice   NoticeKind = texts.ClosedCheckFailed
	ClaimWriteRefusedNotice   NoticeKind = texts.ClaimWriteRefused
	ArchitectEscalationNotice NoticeKind = texts.ArchitectEscalation
	StallStoppedNotice        NoticeKind = texts.StallStopped
)

// ArchitectStallArm names which reading raised an architect-stalled notice. It is part of the
// mark that keeps one wake to one root, one run and one arm (ArchitectStall,
// Store.TellArchitectsStalled), and the notice's arm field, so a controller that reads two wakes
// of one root reads two different facts:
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

// Words is the arm in words, as an operator's summary of the state prints it (cmd/legion's
// entrySummary) and as the reason of an architect-stalled notice gives it (admit's
// ArchitectStalledNotice), word for word as the controller's skill quotes it; the reason of a
// notice an older daemon queued began with it and went on. An arm nothing here names reads as its
// own value, which no caller writes.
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

// NoticePerClaim is whether one unpublished controller notice of kind stands per claim — the
// issue, the role and the claim that name it (Notice.Claim, none for the role's own claim) —
// rather than one per project (admit.Admission.wakeController reads it before it queues a wake).
//
// Two kinds answer true. A provider-errors notice names the claim whose turns keep ending in a
// provider error, and in an outage every claim of the project has a notice of its own to send.
// It is told at exactly the sixth turn in a row and once for each run (supervise.Claim's
// ProviderErrorRun says what ends a run), so a second claim's notice dropped behind the first
// claim's would never be sent at all. Two claims of one issue are two such claims — an issue's
// architect and its worker fail their turns in the same outage, and two claims can hold one role
// (record.WorkerClaim) — so neither the issue
// nor the issue and the role is the key: the claim is the rest of it.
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

// SuperviseOp identifies a worker-session operation: "start" starts, resumes, or retries the role's
// claim; "suspend" stops its process and keeps its session; "release" stops its process and keeps
// its session too, as one role stop of an idle pod's release, and is its own op rather than a
// second "suspend" because the open-issue invariant reads the op to say which act it is reading —
// a suspend stops a role of an issue the workflow is taking out, a release stops a role of an
// issue that stays in the workflow and comes back at the next wake; "step_stop" stops the process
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
	// Claim is the claim the row names and acts on where it is not Role's own token: a start of an
	// agent whose name no role has, such as a second agent of one role `…-implementer-2`, names that
	// agent's own token, so it runs in that agent's slot and its own claim, beside the role's own; a
	// row of a walk over every claim of an issue names each stored claim it reaches that is not its
	// role's own (workflow's claimTargets); and a pause's stop names the claim it stops
	// (pause.StopRow); all through SuperviseClaimNamed. A row that names none stands for Role's own
	// token (ClaimOf), so a row of a role's own claim carries no claim key, and with no plan that
	// names a key no row carries one. validateOutboxPayload checks a named claim against ClaimIssue.
	// A release before this field refuses a row that carries it (DisallowUnknownFields),
	// so a rollback past this field needs no such row queued.
	Claim claim.Token `json:"claim,omitempty"`
	Task  string      `json:"task,omitempty"`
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
	// task of a phase start (workflow's nameStartBranch), whose working copy its delivery adopts,
	// or of the retro beside the merge (workflow's handRetroTask), a task of no phase whose delivery
	// adopts none and names it as the branch it works on (supervise.Delivery.BranchOf). Empty means
	// the issue's own branch.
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
	// generation's worker.
	// Three requests are not held to it. A production check's look start (CheckLook) is fenced on
	// its check instead (the daemon outbox's checkLookHolds). A tree close of the issue's own tree
	// whose cleanup is reserved still retires its claim and drives that cleanup, however stale its
	// generation (reservedTreeClose). And a suspend or a tree close of a tree the issue has since
	// left (Tree is not the issue's tree) still stops a claim that stands in that tree, which no
	// worker of the issue's new tree is until that tree's start re-points it (stopInLeftTree).
	Generation uint64 `json:"generation"`
	// Phase is the phase a phase worker's start serves; a start for a phase the issue has left
	// finishes without acting. It is empty for a root's architect, which serves every phase, for a
	// child's own architect's plain start (workflow's childArchitectStart), and for a suspend or a
	// tree's close, which must still act after the issue moves on. The start a re-admission writes
	// to bring back a mid-phase child's own architect names the phase the child stands in (admit's
	// startMidPhaseMembers), and finishes without acting once the child has left it.
	Phase phase.Phase `json:"phase,omitempty"`
	// Entry is the phase entry this start's task is of, as the transition raised it on the role's
	// phases row in its own transaction (record.PhaseRow.Entry). It travels to the claim's
	// delivery and, once a confirmed delivery is retired, onto the claim, so a completion can be
	// held to the entry the turn reporting it was given (intake.EntryFence) rather than to the run
	// alone, whose value every phase entry of one run shares. Three starts raise the entry they
	// carry: a transition's start of the phase the issue has moved into, the promotion's start of
	// a mid-phase worker a re-admitted tree brings back (workflow's start and
	// StartPromotedWorker), and a root architect's start that hands it work it was not on —
	// admission's promotion of its root and the sweep's raise for an architect whose row names no
	// entry, where the derivation serves it a task (workflow.Engine.StartArchitect), and the
	// resume of a root a person answered (workflow.Engine.ResumeAwaitedRoot). The
	// architect's start names no phase (Phase above), so the outbox holds it to the generation
	// and the claim's given entry alone. A start may carry the entry its role's row already names
	// without raising it: the send of an owed entry, the sweep's start of a root architect behind
	// its entry, a held phase's retry, or a level-entry resume. A level resume uses the entry as
	// the row's fence and provenance; the delivery itself uses entry zero.
	// Entry is zero for an operation that hands no numbered entry's work, including a plain
	// architect start, a production check look, a pod wake, a cancelled idle release's resume,
	// and a start queued only for design news.
	Entry int64 `json:"entry,omitempty"`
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
	// RuleResume marks the boot's resume-by-rule start, and the boot's one-time start of a merger
	// the `awaiting_merge` cutover left released (workflow's cutoverMergerRepair). If its resumed
	// claim spends its launch budget, the runner finishes this row rather than retrying it as
	// RequestRetry with fresh budgets: the failed claim stays failed for the boot report to name.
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
	// the issue's pod for the start (idleWaitingRow). What such a start means for a backstop is
	// the workflow's podBackstopDue's to say, by Issue.HoldsQueued.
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
	// minted for a start and wrote on the role's phases row, which Entry above replaced
	// (INFRA-2800); the outbox decodes it now and acts on it nowhere.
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
	// (ChildrenWait.Readmission, HeldStart.Readmission, WaitedStart.Readmission). Such a start is a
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
	// run (docs/kubernetes.md, "Rolling back the release that keeps no saved workspace").
	TurnStart *time.Time `json:"turnStart,omitempty"`
	// CheckLook is the look of the issue's production check a start starts, 0 for a phase start.
	// A check start runs after the close, where the issue has no phase and its tree may linger, so
	// the outbox fences it on the open check and its look (the row acts only while the check is
	// open at that look with the look open) instead of on the generation and the lingering tree.
	CheckLook int `json:"checkLook,omitempty"`
	// CheckOpenedAt identifies the check the look belongs to (ProductionCheck.OpenedAt).
	// Each merge's check counts its looks from one. The outbox only starts the look of the
	// check this row identifies. A zero opening is from a release before the field and
	// can identify only the newest check at generation zero.
	CheckOpenedAt time.Time `json:"checkOpenedAt,omitzero"`
	// LookID is the secret look id of the look a start of a look starts (CheckLook): the id the
	// check recorded for that look (ProductionCheck.LookID), which the start's Task gives the
	// checking role and which travels to the claim's delivery (supervise.RequestDeliver.LookID).
	// Only a start of a look carries one, and a start of a look that an older daemon queued
	// carries none. A release before this key refuses a row that carries it
	// (DisallowUnknownFields), so the way back (docs/kubernetes.md, "Rolling back the release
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
	// the pause has ended (decision 4 of dispatch://INFRA-3759). A start may carry the pause that
	// held it, and the launch a pause owed a role it stopped always does: the start the stop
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
	// StartAt is where a phase worker's start of a next change starts the working copy before the
	// task reaches its role: the machine asks the role's shim to start the working copy at the
	// branch the merge moved (runtime's StartAtBranch). Every start of a phase worker on a next
	// change whose start merge names a merge (Issue.NextChangeStart) carries it until the issue's
	// mark says the start at the branch ran in that generation (Issue.BranchStartedGeneration,
	// workflow's started), and a start that replaces a start carrying it in the outbox carries it
	// too (Store.EnqueueStart). Every other request carries none, a start of a next change whose
	// run before merged nothing in the issue's own repository among them.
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
	// (docs/kubernetes.md, "Rolling back idle release").
	WakeDetail string `json:"wakeDetail,omitempty"`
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
// workspace alone holds (runtime.StartAt). A change whose run merged nothing in the issue's own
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

// BringsBack says whether the request is a start that brings a role back and hands it nothing: a
// start that carries no task, no news, no entry, no production check's look and no wake's mark. It
// is the start a re-admission's promotion writes for each role of a mid-phase member that has run
// and is not the phase's own (admit's startMidPhaseMembers): the role comes back and is told
// nothing. Such a start serves no work of the phase it names, which is the phase the member stood
// in when it was queued, so it is held to that phase alone (Issue.HoldsStart) and not to the role
// of the step: at the phase step the role is the running step's, and a role that ran another step
// of the task is never that.
func (r SuperviseRequest) BringsBack() bool {
	return r.Op == "start" && r.Phase != "" && r.Task == "" && !r.News && r.Entry == 0 && r.CheckLook == 0 && r.WakeKind == ""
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
	own, err := claim.NewToken(project, issue, role)
	if err != nil {
		return "", err
	}
	if token == own {
		return "", nil
	}
	return token, nil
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
	if named != "" {
		return named, nil
	}
	return claim.NewToken(project, issue, role)
}

// ClaimIssue is the issue a named claim (SuperviseRequest.Claim) must belong to: the issue its
// payload names (SuperviseRequest.Issue) where it carries one, as a pause_stop row keyed by the
// project does, else key, the row's own.
func (r SuperviseRequest) ClaimIssue(key string) string {
	return cmp.Or(r.Issue, key)
}

// GateSeed records the design document version that starts a gate, and the step whose row it
// starts: the seed reads that document from Dispatch and applies what it finds there.
type GateSeed struct {
	ArtifactID string `json:"artifactId"`
	// Step is the design-gate step the registered document is that of. A row written before a
	// deployment could name a list carries none, and the facts its seed builds name no step.
	Step    DesignStep `json:"step,omitempty"`
	Version int        `json:"version"`
	// Generation is the issue generation that registered the gate; the seed's fact is that
	// generation's.
	Generation uint64 `json:"generation"`
}

func (GateSeed) OutboxKind() OutboxKind { return OutboxKindGateSeed }

// EnqueueGateSeed queues seed, the gate seed of a step of issue, due at at, unless the outbox
// holds a gate_seed row of issue with the same payload that no live lease holds: that row reads
// Dispatch when it runs, the read this one would make, so it queues nothing. A row a lane holds
// may have read Dispatch already, so a row is queued beside it. It answers whether it queued one.
// Three queues of a seed go through it, each of which can repeat before the row runs: the
// workflow's seed of a review of an older version in hash mode (dispatch://INFRA-6065 R3), the
// read of Dispatch before a start the design gate holds, which a held start makes again at each
// try (R4), and the boot's seeds of many steps (EnqueueGateSeeds: each closed step, and every
// registered step after an earlier release's boot), which a restart loop makes again (R2). It
// adds no kind and no field: the row is the gate seed every queue writes.
func EnqueueGateSeed(ctx context.Context, tx pgx.Tx, store Store, issue string, seed GateSeed, at time.Time) (bool, error) {
	row, err := NewOutboxRow(issue, seed, at)
	if err != nil {
		return false, err
	}
	var pending bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from outbox where kind = $1 and issue = $2 and payload = $3::jsonb
		and (lease_until is null or lease_until <= $4))`, string(OutboxKindGateSeed), issue, string(row.Payload), at).Scan(&pending); err != nil {
		return false, fmt.Errorf("read whether %s has the gate seed of %s pending: %w", issue, seed.Step, err)
	}
	if pending {
		return false, nil
	}
	return true, store.Enqueue(ctx, tx, row)
}

// EnqueueGateSeeds queues, due at now, the gate seed (GateSeed) of each of gates whose step the
// deployment takes (TakesStep, asked once for each gate) and whose issue is recorded in a tree
// whose root is in the workflow (InWorkflow), each through EnqueueGateSeed, which queues none
// beside a seed still pending, and answers how many it queued. issues is the records of the gates'
// issues and of their trees' roots, by key, as ReadIssuesAndTreeRoots reads them: a gate whose
// issue or root it lacks is one of an issue the record does not hold, and gets none. It is the one
// rule of which steps a pass over many rows seeds: the boot's seed of each closed step (the
// daemon's queueRecordedGatesPublish), and the seed of every registered step by the boot's reset
// after an earlier release's boot (ResetGatesAfterEarlierRelease).
func EnqueueGateSeeds(ctx context.Context, tx pgx.Tx, store Store, steps []DesignStep, gates []DesignGate, issues map[string]Issue,
	now time.Time) (int, error) {
	seeded := 0
	for _, gate := range gates {
		step := gate.Step.OrSpec()
		issue, recorded := issues[gate.Issue]
		if root, ok := issues[issue.Tree]; !TakesStep(steps, step) || !recorded || !ok || !InWorkflow(root) {
			continue
		}
		added, err := EnqueueGateSeed(ctx, tx, store, gate.Issue,
			GateSeed{ArtifactID: gate.ArtifactID, Step: step, Version: gate.LatestVersion, Generation: issue.Generation}, now)
		if err != nil {
			return 0, err
		}
		if added {
			seeded++
		}
	}
	return seeded, nil
}

// PendingBasisSeed reads, from Dispatch, the ancestor's document and issue a root's step waits on
// through the ancestor's approval request (DesignGate.Basis.Pending) and applies what it finds, as
// a fact of its own rather than the gate seed's: a person's approval of the version opens the
// step, a changes request, a newer version, the request's close with no approval or the
// ancestor's leave ends the wait, and a request still waiting changes nothing. The row's issue is
// the root, and RegisteredAt names which registration of the step it reads for (normalized once,
// by PendingBasisSeedOf, to UTC microsecond precision, matching the stored row), so a second wait
// registered again on the same request is a fact of its own. Its read is the one that opens or
// ends such a wait, and it is queued whenever the daemon must learn what Dispatch shows of it:
// when the step is registered on the request, for every such step of the project at the daemon's
// boot, whatever phase its root stands in, and on every event that is a cue for the step
// (workflow's pendingBasisCue), which itself opens and ends nothing.
type PendingBasisSeed struct {
	// Step and ArtifactID are the root's step and its own document the step was registered on.
	Step       DesignStep `json:"step"`
	ArtifactID string     `json:"artifactId"`
	// BasisArtifactID is the ancestor's document, and BasisVersion the version of it the request
	// asks a person to approve.
	BasisArtifactID string `json:"basisArtifactId"`
	BasisVersion    int    `json:"basisVersion"`
	// Ask is the approval request the step waits on (PendingBasis.Ask).
	Ask string `json:"ask"`
	// Generation is the root generation that registered the step; the seed's fact is that
	// generation's.
	Generation uint64 `json:"generation"`
	// RegisteredAt is the daemon's own time of the registration the seed reads for
	// (GateBasis.RegisteredAt, which PendingBasisSeedOf normalizes once to UTC microseconds as the
	// store keeps it), so each registration of the step on the same request is a wait of its own.
	RegisteredAt time.Time `json:"registeredAt"`
}

func (PendingBasisSeed) OutboxKind() OutboxKind { return OutboxKindPendingBasisSeed }

// PendingBasisSeedOf is the seed of gate, a step that waits on an ancestor's approval request
// (DesignGate.PendingOnBasis), for the root generation that registered it: the one row every
// queue of such a read writes, so each reads the same ancestor, version, request and registration.
// RegisteredAt is normalized here, and nowhere else, to UTC at microsecond precision, the precision
// Postgres stores and reads back, so a seed queued from an in-memory gate names the same wait as
// one queued from the stored row.
func PendingBasisSeedOf(gate DesignGate, generation uint64) PendingBasisSeed {
	return PendingBasisSeed{Step: gate.Step.OrSpec(), ArtifactID: gate.ArtifactID, BasisArtifactID: gate.Basis.ArtifactID,
		BasisVersion: gate.Basis.Version, Ask: gate.Basis.Pending.Ask, Generation: generation,
		RegisteredAt: gate.Basis.RegisteredAt.UTC().Truncate(time.Microsecond)}
}

// ReparentSeed reads the new Dispatch parent of a root that ran as a tree of its own and that a
// person has made a child of a live tree (workflow's tellReparented), and applies what it finds
// as a fact that posts the message on the row's issue, the re-parented root, and queues the
// child-status notice to the architect of the parent's tree. The engine does no I/O, so the read
// of whether the parent carries the legion label, whether a person's approval of its primary
// document stands for that document's latest version (dispatch.Approval.Stands, whatever version
// the person approved), and whether that latest version marks requirement blocks, which decides
// whether the words name the path of a view on that parent, waits on this row.
type ReparentSeed struct {
	// Parent is the root's new Dispatch parent, whose labels and primary document the row reads.
	Parent string `json:"parent"`
	// Tree is the root of the live tree Parent belongs to, whose architect the notice goes to.
	Tree string `json:"tree"`
	// Ran is why the root stays a tree of its own (workflow's RanAsRoot), which the words name.
	Ran string `json:"ran"`
}

func (ReparentSeed) OutboxKind() OutboxKind { return OutboxKindReparentSeed }

// LingerClose records the issue generation whose linger should close. RetrosEnded, set, makes it
// the hour after the end of the tree's last retro after a close (at RetrosEnded) coming due: the
// end of that retro queues it, due then. In a tree whose linger still runs it stops the root
// architect a retro's wake brought back, and the root's pod with it (the workflow's
// suspendArchitectAfterRetros and suspendAfterRetros); in a tree past its linger it closes what the
// linger's end left to the tree's retros (the workflow's closeTreeAfterRetros and
// closeAfterRetros). A row with none is the linger's own end.
type LingerClose struct {
	Generation  uint64     `json:"generation"`
	RetrosEnded *time.Time `json:"retrosEnded,omitempty"`
}

func (LingerClose) OutboxKind() OutboxKind { return OutboxKindLingerClose }

// IssueSuspend stops an issue's pod after its close has stopped every role, and deletes the
// Sandbox the roles ran in (runtime.IssueSuspender). Both workflow generations and this row's ID
// fence a later re-admission or start. The issue keeps nothing: an ephemeral disk is its pod's own
// and goes with the pod, and a kept volume goes with the Sandbox, so a later todo re-enters the
// issue fresh on a Sandbox its next launch makes.
//
// TurnStart, on the suspension of a left pod's close that stops a role, is the turn start its
// workspace check read, as each of that close's `suspend` rows carries it
// (SuperviseRequest.TurnStart): the suspension finishes without acting where a claim of the issue
// started a turn after it (store.IssueSuspension), as the stop of that claim's role did, so
// nothing of the close outlives a stop its fence held and the next idle pass decides the close
// again with a read of its own. Every other suspension carries none: nil is no fence, and the
// zero moment is a fence that any turn passes. A release before this field refuses a row that
// carries it (DisallowUnknownFields), so a rollback waits for such rows to run
// (docs/kubernetes.md, "Rolling back the release that keeps no saved workspace").
//
// PodUID, on the suspension a left pod's close queues after its check, is the pod that check's
// read named, else the pod the check was queued over (IssueWorkspaceCheck.PodUID): the pod a clean
// read, through a live role or the pod's launcher, found clean, or the pod a person's confirmation
// let go where no path of it could read the workspace (internal/daemon's checkLeftPodWorkspace).
// The suspension takes that pod or nothing, read under the runtime's pod lock (internal/daemon's
// suspendIssue). "" binds no pod. A release before this field refuses a row that carries it
// (DisallowUnknownFields), so a rollback waits for such rows to run too (docs/kubernetes.md,
// "Rolling back the release that keeps no saved workspace").
type IssueSuspend struct {
	Tree           string     `json:"tree"`
	Generation     uint64     `json:"generation"`
	TreeGeneration uint64     `json:"treeGeneration"`
	TurnStart      *time.Time `json:"turnStart,omitempty"`
	PodUID         string     `json:"podUid,omitempty"`
}

func (IssueSuspend) OutboxKind() OutboxKind { return OutboxKindIssueSuspend }

// IssueWorkspaceCheck is the first act of an idle pod's release: it asks the shim of Role — a role
// whose process is still running in the pod, because this row runs before the `release` rows that
// stop them — to read whether the workspace every role of the issue shares holds work that no
// branch or tag on origin holds (runtime.WorkspaceWorkReader). Only a shim can read it: it runs the
// `jj` of the workspace it already works in, and it dies with its role's process, so the read has
// to happen while that process is there. A read that finds work, or that fails, declines the
// release: the pod stays with the work, and Role is told once that the release waits for its push
// (internal/daemon's checkIssueWorkspace). The daemon pushes nothing for a role.
//
// It stops nothing, so a release cancelled here costs only the read, and it sits before the
// release's boundary (the first `release` row), so a delivery queued while it runs, save a start
// that waits for its pod, still cancels the whole release (outbox.cancelRelease). The teardown
// waits for it (store.IssueRelease).
//
// CloseRoles, where it names any role, makes the row the first act of another act: the close of a
// pod whose issue left the workflow while its tree runs on (workflow.LeftPodClose), which marks no
// release. Those are the live roles the close stops. The check reads the same way and declines the
// same way, and on a read that finds nothing origin does not hold it queues the close's stops and
// the Sandbox suspension itself (internal/daemon's checkLeftPodWorkspace). A row with no
// CloseRoles is a release's, and its JSON is the one an earlier release wrote.
//
// TurnStart, on a close's row, is the newest turn start of the issue's claims in the view the pass
// queued the close from (pods.IdleView.NewestTurnStart), zero where none had had a turn: the close
// stops no role after a turn that started since, as a release's mark holds the same moment for its
// own stops (issue_releases.turn_start). The check holds the close on a turn before its decision
// (workflow.LeftPodCloseAfterCheck), and each `suspend` it queues carries the moment on
// (SuperviseRequest.TurnStart), so a turn between the decision and the stop holds that stop. A
// release's row leaves it zero, since its mark holds it.
//
// Launcher makes the pod's launcher read the workspace rather than Role's shim (R6 of
// #5285, runtime.PodWorkspaceReader): no role process runs in the pod, so no shim
// is there to read through. It is the check of the release of a pod no claim owns
// (workflow.UnownedPodRelease), inside that release's mark, and, with Close, of the close of a left
// pod with no live claim, which marks no release and stops no role: its clean read queues the
// Sandbox suspension alone, fenced on TurnStart. Such a row names no Role, since no role's shim
// reads it; a decline it records tells the issue's architect (workspace-kept, WorkspaceKeptNotice).
// A release before these two fields refuses a row that carries either (DisallowUnknownFields), so
// a rollback waits for such rows to run (docs/kubernetes.md, "Rolling back the release that keeps
// no saved workspace").
//
// PodUID, on a launcher's row and on a role's row alike, is the pod the pass read the runtime
// holding when it queued the check (pods.IdleView.PodUID), "" where it could not say: a read made
// in another pod, through the launcher, through a role's shim or the fallback reader of a shim that
// cannot read, is evidence of that pod alone, and is discarded (internal/daemon's
// checkIssueWorkspace and checkLeftPodWorkspace), and the teardown and the suspension that a clean
// read or a person's confirmation lets through take that pod or nothing (IssueRelease.PodUID,
// IssueSuspend.PodUID).
type IssueWorkspaceCheck struct {
	Tree           string     `json:"tree"`
	Generation     uint64     `json:"generation"`
	TreeGeneration uint64     `json:"treeGeneration"`
	Role           claim.Role `json:"role"`
	// Claim is the claim whose shim is asked, the live claim that works the first of the steps the
	// check reads for (internal/daemon's checkClaim), where it is not Role's own token
	// (SuperviseClaimNamed). A row that names none asks Role's own claim (ClaimOrOwn), as a row the
	// release before wrote does. A launcher's row names none, since no claim's shim reads it. A
	// release before this field refuses a row that carries it (DisallowUnknownFields).
	Claim      claim.Token  `json:"claim,omitempty"`
	CloseRoles []claim.Role `json:"closeRoles,omitempty"`
	TurnStart  time.Time    `json:"turnStart,omitzero"`
	Launcher   bool         `json:"launcher,omitempty"`
	Close      bool         `json:"close,omitempty"`
	PodUID     string       `json:"podUid,omitempty"`
	// AllHeads, on a launcher's row of the release of a pod a pause holds (pods.IdleView.PauseHeld,
	// internal/daemon's unownedReleaseRows), asks the launcher for its all-heads read
	// (workspace.ReadAllWork) rather than the ordinary one, and takes the read as made only where
	// the launcher's reply affirms that scope (shimwire.WorkspaceWorkResult.AllHeads): a launcher
	// that cannot make it keeps the pod and its hold. A release before this field refuses a row
	// that carries it (DisallowUnknownFields), so a rollback waits for such rows to run
	// (docs/kubernetes.md, "Rolling back the release that reads every head of a held pod").
	AllHeads bool `json:"allHeads,omitempty"`
}

// LeftPodClose is whether the check is the first act of a left pod's close (CloseRoles, or Close
// for a close that stops no role) rather than of a release.
func (c IssueWorkspaceCheck) LeftPodClose() bool { return len(c.CloseRoles) > 0 || c.Close }

func (IssueWorkspaceCheck) OutboxKind() OutboxKind { return OutboxKindIssueBundle }

// IssueRelease is the last act of an idle pod's release, queued behind the workspace check
// (IssueWorkspaceCheck) and the per-role `release` supervise rows that stopped the pod's role
// processes: it asks the runtime's release (runtime.IssueReleaser), which suspends the issue's
// Sandbox and waits its pod out, keeps a Sandbox that owns the issue's kept volume and deletes
// every other Sandbox with the role Secrets it owns, and records the release. Both workflow
// generations and this row's ID fence a start or a re-admission that came after, as an
// IssueSuspend's do.
//
// Unlike a close, the issue stays in the workflow: the claims keep their phase and their pending
// task, and the next wake for one of the roles brings a new pod, whose workspace provisioning makes
// again from what was pushed to the issue's branch. The check took the pod only because the
// workspace held nothing that was not pushed. A new pod of a kept Sandbox mounts the volume the
// last pod used.
//
// PodUID, on the teardown of a release whose check reads the workspace first, through a live role
// or the pod's launcher, is the pod that check was queued over (IssueWorkspaceCheck.PodUID): the
// teardown takes that pod or nothing, read under the runtime's pod lock, whether a clean read or a
// person's confirmation of a pod no path can read let it through, and a pod that took its place
// since cancels the release (internal/daemon's releaseIssue). "" binds no pod. A release before
// this field refuses a row that carries it (DisallowUnknownFields), so a rollback waits for such
// rows to run, an issue_release row behind its check among them (docs/kubernetes.md, "Rolling back
// the release that keeps no saved workspace").
type IssueRelease struct {
	Tree           string `json:"tree"`
	Generation     uint64 `json:"generation"`
	TreeGeneration uint64 `json:"treeGeneration"`
	PodUID         string `json:"podUid,omitempty"`
}

func (IssueRelease) OutboxKind() OutboxKind { return OutboxKindIssueRelease }

// WorkspaceRemove removes the workspace named by the row's issue.
type WorkspaceRemove struct {
	// Linger is the root generation whose linger the removal expires. Like a tree close, it acts
	// only while the tree lingers at that root generation: once re-admission moves the root on, the
	// workspace there is the tree's next run's, whatever generation the issue itself keeps.
	Linger uint64 `json:"linger"`
	// Tree is the tree whose linger queued the removal. An issue adopted into another tree since
	// (workflow.Engine.Adopt) works there now, so the removal finishes without acting. A row queued
	// by an earlier release has none, and is fenced by Linger against the issue's current tree.
	Tree string `json:"tree,omitempty"`
}

func (WorkspaceRemove) OutboxKind() OutboxKind { return OutboxKindWorkspaceRemove }

// RoleMessage is one message the daemon sends a role holder, published to that role's topic: Role
// is the claim token, which the runner addresses as a role topic. It is how the daemon reaches a
// worker with something to read rather than a task to do - a settled head's check results, which
// move nothing (workflow's tellChecks, dispatch://INFRA-714/spec R1). A role with no live holder
// is told nothing: the row finishes, since the message is of a moment that has passed by the time
// anyone claims the role, and every recipient can read the pull request's checks on GitHub for
// itself.
//
// Kind is a role-message kind of the one list, Fields that kind's record as JSON (the object the
// runner publishes, Record), and Urgency the urgency its builder decided for its reader from the
// list (texts.UrgencyOf), since the builder knows the reader and the issue's phase. NewRoleMessage
// builds one. A row an older daemon queued has no kind: its Body is the whole of what the holder
// is told, and it is published as that text for one release, at med. A conflict notice's row of
// no kind (Conflict set) is the exception: it tells the record of the conflict drawn at delivery
// in place of its body (ConflictNotice), as a row of a kind does.
//
// A low message to a role whose claim is released is told nothing either, and is not woken for:
// the row finishes without a publish. Before a release stopped its session cleanly, such a
// message was dropped all the same once that session expired, and a wake for each message
// would start a pod for every CI settlement, once per released role. Published, the
// message would meet a released role as one nobody holds: the listener answers holder_lapsed, or
// unclaimed once the reaper has freed the claim, and raises the role's wake beside either for a
// med message alone (its wakesItsRole). A med message - a gate's move, an approved round stuck,
// and a CI settlement to the role that works the issue's phase - is the reader's to act on, so it
// is published: the listener's wake brings the released pod back, and the message itself, which
// asks for no keep, ends its row as one to a role with no live holder does.
//
// The one exception is a row a project's pause held for a role a pause stopped: without the pause
// the role would have had the message, so the row is published to the role after the resume,
// whatever its urgency, and that publish wakes it; a low one, whose wake the listener does not
// report, the daemon wakes the role for itself (internal/daemon's outbox.roleMessage, R4 of
// dispatch://INFRA-3759).
//
// A conflict notice (Conflict set) describes an ongoing conflict, not a past event. Its row waits
// for the recipient's session, wakes a released role, and is checked against the current issue,
// pull request and the notice's owner on the record (PullRequest.ConflictNotice) at each attempt.
type RoleMessage struct {
	Role     string            `json:"role"`
	Kind     texts.Kind        `json:"kind,omitempty"`
	Urgency  texts.Urgency     `json:"urgency,omitempty"`
	Fields   json.RawMessage   `json:"fields,omitempty"`
	Body     string            `json:"body,omitempty"`
	Conflict *ConflictDelivery `json:"conflict,omitempty"`
}

func (RoleMessage) OutboxKind() OutboxKind { return OutboxKindRoleMessage }

// NewRoleMessage is the role message that tells the holder of role (the claim token) rec, the
// record of a role-message kind on the list (texts.CISettledRecord and the others, or a pointer to
// one), at urgency. It fails for a record that is not its kind's record type, or whose kind is no
// role message.
func NewRoleMessage(role string, rec any, urgency texts.Urgency) (RoleMessage, error) {
	entry, encoded, err := entryOfRecord(rec)
	if err != nil {
		return RoleMessage{}, err
	}
	if entry.Form != texts.RoleMessage {
		return RoleMessage{}, fmt.Errorf("a %s record is a %s, not a role message", entry.Kind, entry.Form)
	}
	return RoleMessage{Role: role, Kind: entry.Kind, Urgency: urgency, Fields: encoded}, nil
}

// Record is the record the row's fields hold: a pointer to the record type of its kind's entry on
// the list, decoded with unknown fields refused, so a key the record does not declare is an error.
// It is what the runner publishes, marshalled in the record's own field order, which the row's
// jsonb column does not keep. A row with no kind, or with fields that are not its kind's record,
// has none.
func (m RoleMessage) Record() (any, error) {
	entry, ok := texts.Lookup(m.Kind)
	if !ok || entry.Form != texts.RoleMessage {
		return nil, fmt.Errorf("a role message of kind %q, which is no role-message kind on the list", m.Kind)
	}
	if len(m.Fields) == 0 {
		return nil, fmt.Errorf("a %s role message carries no fields", m.Kind)
	}
	rec := reflect.New(reflect.TypeOf(entry.Record))
	if err := decodeStrictly(m.Fields, rec.Interface()); err != nil {
		return nil, fmt.Errorf("the fields of a %s role message are not its record: %w", m.Kind, err)
	}
	if kind := rec.Elem().FieldByName("Kind"); !kind.IsValid() || texts.Kind(kind.String()) != m.Kind {
		return nil, fmt.Errorf("the fields of a %s role message do not name that kind", m.Kind)
	}
	return rec.Interface(), nil
}

// ConflictDelivery identifies the conflict and phase a conflict notice's row still applies to:
// the issue generation, the phase the issue stood at when the notice was assigned, and the pull
// request and head of the conflict. SentLaunch is the launch of the owner's claim the workflow
// sent the row again at (workflow's tellConflictAgain), 0 for the first row, as
// MergeForwardMessage.SentLaunch is for a merge-forward ask. A queued row is matched by these
// fields by name, SentLaunch aside (Store.QueuedConflictNotice).
type ConflictDelivery struct {
	Generation uint64      `json:"generation"`
	Phase      phase.Phase `json:"phase"`
	Repo       string      `json:"repo"`
	Number     int         `json:"number"`
	Head       string      `json:"head"`
	SentLaunch uint64      `json:"sentLaunch,omitempty"`
}

// validConflictDelivery is the check validateOutboxPayload makes of the delivery a conflict
// notice's row carries, of a kind or of an earlier release's: it names a claim token, the issue
// generation, the phase, the pull request by repository and number, and the head.
func validConflictDelivery(role string, c ConflictDelivery) error {
	if _, _, valid := claim.Token(role).Cut(); !valid || c.Generation == 0 ||
		c.Phase == "" || c.Repo == "" || c.Number <= 0 || c.Head == "" {
		return fmt.Errorf("conflict notice requires a claim token, generation, phase, repository, pull request and head")
	}
	return nil
}

// GatedStepsPublish is the design-gate steps the deployment gates, written onto the Dispatch
// project row so a person reading Dispatch sees what holds a tree's work without reading the
// deployment's configuration. Project is the Dispatch project key, and Steps the configured list
// in the order the deployment gates it, empty for a deployment that gates nothing.
//
// The row belongs to no issue: its issue column holds Project itself, the bare key, which the
// generated project column used by the readers also holds. The daemon publishes at every boot and
// keeps no record of what it last published, so the route is what decides whether anything
// changed; a boot whose list matches the stored one writes no row there and appends no event.
type GatedStepsPublish struct {
	Project string       `json:"project"`
	Steps   []DesignStep `json:"steps"`
}

func (GatedStepsPublish) OutboxKind() OutboxKind { return OutboxKindGatedStepsPublish }

// ProjectControllerPublish queues a read of the current registration, not a copy of the session.
// The row's issue column is the Dispatch project this publication updates.
type ProjectControllerPublish struct{}

func (ProjectControllerPublish) OutboxKind() OutboxKind { return OutboxKindProjectControllerPublish }

// DesignGatesPublish is the document each of an issue's design-gate steps records, written onto
// the issue's Dispatch row (PUT /api/v1/issues/{key}/design-gates) so Dispatch's write advice and
// its CLI can name the document a step holds without reading the daemon's record. Issue is the
// issue key, and Gates the steps it records a document for, empty for an issue whose gates record
// none, which is the set that clears what Dispatch holds.
//
// The row belongs to its issue, unlike the gated_steps_publish beside it, so it waits on that
// issue's board lane among the issue's other Dispatch writes. The write replaces the issue's
// whole set and tells nobody, so a set Dispatch already holds costs an issue nothing.
type DesignGatesPublish struct {
	Issue string               `json:"issue"`
	Gates []DesignGateDocument `json:"gates"`
}

// DesignGateDocument is one step of a publication, the document that step's gate recorded, and
// Holds, whether the issue's tree is gated on that step (GateDocuments: TreeSteps over the
// deployment's steps and the issue's own rows). Dispatch's advice reads Holds to name the gates a
// new version of an approved document closes: a criteria row a root registered beside a
// deployment that gates spec and not criteria holds that tree although the project's gated steps
// do not name criteria, and a row kept under `gates.design: off` holds nothing although the row is
// there.
// Holds is nil only in a payload an older daemon queued, which carried no such field; it is sent
// as null, which Dispatch reads as a row an older daemon published and answers by the project's
// gated steps, as it answered every row before this field.
type DesignGateDocument struct {
	Step       DesignStep `json:"step"`
	ArtifactID string     `json:"artifactId"`
	Holds      *bool      `json:"holds"`
}

func (DesignGatesPublish) OutboxKind() OutboxKind { return OutboxKindDesignGatesPublish }

// DesignNewsReconcile is the reconcile of one tree's news of its approved design: the row's issue
// column is the tree's root, which is the whole of what it carries. Its executor (the daemon's
// designChanges) reads what the tree owes (OwedNews) when it runs, never what it owed when the row
// was queued, so one unrun row stands for every reason to run one, and a write that would queue a
// second beside it queues nothing (QueueDesignNews). A row already running is not that row: it
// may have read the record before the write that would queue one, so such a write queues another.
type DesignNewsReconcile struct{}

func (DesignNewsReconcile) OutboxKind() OutboxKind { return OutboxKindDesignChanges }

// RoleHoldersPublish writes the session of each claim of Issue that holds a Legion role
// (supervise.HoldsRole) onto the issue's Dispatch row by session (PUT
// /api/v2/issues/{key}/role-holder-session-set, dispatch.HTTPClient.PutRoleHolders), which
// Dispatch reads to take the role of a result from the session that wrote it. The payload
// names the issue alone: the executor reads the set from the claims when the row runs
// (publishRoleHolders), so a row queued before a claim ended sends the set without it, and two
// events of one issue never publish a stale set.
//
// The row waits on its issue's board lane among the issue's other Dispatch writes. The write
// replaces the issue's whole set and tells nobody, so a set Dispatch already holds costs nothing.
type RoleHoldersPublish struct {
	Issue string `json:"issue"`
}

func (RoleHoldersPublish) OutboxKind() OutboxKind { return OutboxKindRoleHoldersPublish }

// StateChange is a state_change row's payload: what one write moved of what Dispatch observes of
// one issue, one row for each issue the write moved (stateevent.Change, which documents its
// fields). Its shape and its checks are package stateevent's, which the claim writes of
// internal/store build too, so every state row has one shape. It is a type of its own over that
// shape, not an alias, only because an outbox payload carries its kind as a method
// (OutboxPayload), and a method cannot be declared on another package's type; StateChange(change)
// and stateevent.Change(value) convert between the two.
type StateChange stateevent.Change

func (StateChange) OutboxKind() OutboxKind { return OutboxKindStateChange }

// StateField names one field of an issue that a state change can move (stateevent.Field).
type StateField = stateevent.Field

// The six fields Dispatch observes of an issue, named as the state route serves them.
const (
	StateFieldPhase     = stateevent.FieldPhase
	StateFieldTree      = stateevent.FieldTree
	StateFieldSlot      = stateevent.FieldSlot
	StateFieldWaitingOn = stateevent.FieldWaitingOn
	StateFieldClaim     = stateevent.FieldClaim
	StateFieldStepRole  = stateevent.FieldStepRole
)

// StateFieldChange is one field a write moved (stateevent.FieldChange).
type StateFieldChange = stateevent.FieldChange

// StateAdmission is a state_admission row's payload, the judged admission block
// (stateevent.Admission, including `p0Holders` and without `p0Bound`, which the state route adds
// separately). Its producer encodes AdmissionBlock, whose JSON is the route's own without
// `p0Bound` (QueueAdmissionBlock). It is a type of its own over that shape for the reason
// StateChange is.
type StateAdmission stateevent.Admission

func (StateAdmission) OutboxKind() OutboxKind { return OutboxKindStateAdmission }

// StateBoot is a state_boot row's payload, a daemon run's first state event (stateevent.Boot). It
// is a type of its own over that shape for the reason StateChange is.
type StateBoot stateevent.Boot

func (StateBoot) OutboxKind() OutboxKind { return OutboxKindStateBoot }

// StepRecord is one write of an issue's record of one step onto Dispatch (PUT
// /api/v1/issues/{key}/steps/{id}): the start of the step, its end, or the report alone of a
// completion that landed after that end (workflow's reportEndedStep). ID is the record's id, a
// uuid every write of one run of the step computes, and the row's issue column is the issue. Each
// other field is a field of the route's body under the same name, but the commits (StartCommit and
// EndCommit), which Dispatch takes on a route of their own.
//
// Dispatch writes each field once and keeps every field a write leaves out, so the writes of one
// run merge in any order and a write that runs again changes nothing. Every write carries the
// identity of the step (task, step, kind, role, type, agent and generation), the empty type of a
// retro or a merge and the place 0 of either included, and each field a write may not know yet is
// a pointer, nil for one the write leaves to another. The route takes a text field sent as "" as
// left out, so for a text field the pointer only says what the write knows; for a time and for
// ReturnedTo it is what tells "not known" apart from a value: a zero time would be a moment
// Dispatch keeps for good, and ReturnedTo 0 is a return to the retro, whose place is 0.
//
// SetModel and Answers are written by the end of a step alone. SetModel is the model the step's
// role was set to. Answers is each model that answered the step's agent, with its calls. A nil
// Answers says the end does not know them, and a pointer to an empty list is a step with no call.
// A pointer to a nil list is refused where it is queued (validateOutboxPayload).
//
// Profile is written by the end of a step alone too, as Model is: the role profile the launch of
// the step's agent ran (`legacy` or `rebuilt`), which that launch's claim_launches row names
// (workflow.StepAgent), so `dispatch steps` reads which roles a run's agent was started on. Nil
// where the end reads none, a launch of the release before the profile among them: the record
// names no profile then rather than a guess. The release before decodes a step_record row
// strictly, so a rollback takes this key off the queued rows (store migration
// 20261205230000_launch_profile's way back).
type StepRecord struct {
	ID         string        `json:"id"`
	Task       string        `json:"task"`
	Step       int           `json:"step"`
	Kind       string        `json:"kind"`
	Role       string        `json:"role"`
	Type       string        `json:"type"`
	Agent      string        `json:"agent"`
	Generation uint64        `json:"generation"`
	Session    *string       `json:"session,omitempty"`
	Model      *string       `json:"model,omitempty"`
	SetModel   *string       `json:"set_model,omitempty"`
	Answers    *[]ModelCalls `json:"answers,omitempty"`
	Profile    *string       `json:"profile,omitempty"`
	StartedAt  *time.Time    `json:"started_at,omitempty"`
	EndedAt    *time.Time    `json:"ended_at,omitempty"`
	Result     *string       `json:"result,omitempty"`
	ReturnedTo *int          `json:"returned_to,omitempty"`
	Report     *string       `json:"report,omitempty"`
	// StartCommit and EndCommit are the commits the run of the step started and ended at. Each is
	// nil where the write does not name it. The release before decodes strictly, so the way back
	// of 20261208143936_step_commits takes the two off each queued record.
	StartCommit *string `json:"startCommit,omitempty"`
	EndCommit   *string `json:"endCommit,omitempty"`
	// PlanRating is the rating the retro gave the plan, with its reason: the one write that carries
	// it is the retro's rating, which Dispatch takes on the record's rating route
	// (dispatch.HTTPClient.PutStep), and every other write leaves it out. It is embedded, so its two
	// members are members of the payload itself, written together and left out together when it is
	// nil (validateOutboxPayload holds a stored row to that).
	*PlanRating
	// StepExperiment is the experiment a draw put the record's issue in and the variant it drew
	// there, nil for an issue that no such draw names. Dispatch takes it on the record's experiment
	// route, after the write of the record itself (dispatch.HTTPClient.PutStepExperiment). It is
	// embedded, as PlanRating is, so its two members are members of the payload, written together
	// and left out together (validateOutboxPayload holds a stored row to that).
	*StepExperiment
}

// PlanRating is a retro's rating of the plan its issue ran: Rating, on the scale
// github.com/sjawhar/envoy/steprecord holds (RatingLeast, the plan cost the work, to RatingMost,
// the plan fit the work), and Reason, why. The two are one value, so a step record carries a
// rating with its reason or no rating. It mirrors dispatch.PlanRating, which the publication
// converts it to (publishStepRecord), because the dispatch package imports no record of the daemon's;
// internal/daemon's TestAStepRecordReachesDispatchWithEveryField holds the two to the same fields.
type PlanRating struct {
	Rating int    `json:"rating"`
	Reason string `json:"rating_reason"`
}

// ModelCalls is one model that answered a step's agent and the calls it answered. It mirrors
// dispatch.ModelCalls, which the publication converts it to (stepWriteOf), because the dispatch
// package imports no record of the daemon's.
type ModelCalls struct {
	Model string `json:"model"`
	Calls uint64 `json:"calls"`
}

// StepExperiment is the experiment a draw put an issue in and the variant it drew there. The two
// are one value, so a step record names both or neither. It mirrors dispatch.StepExperiment, which
// the publication converts it to (publishStepExperiment), as PlanRating mirrors
// dispatch.PlanRating; internal/daemon's TestAStepRecordReachesDispatchWithEveryField holds the two
// to the same fields.
type StepExperiment struct {
	Experiment string `json:"experiment"`
	Variant    string `json:"variant"`
}

func (StepRecord) OutboxKind() OutboxKind { return OutboxKindStepRecord }

// PlanRecord is the plan one run of an issue carries out, written onto Dispatch (PUT
// /api/v1/issues/{key}/plans/{id}) when the run's work starts and again at each later version of
// the owner's plan that Legion takes (workflow's planNode). ID is the plan's id, a uuid of the
// issue and its run, one for each run, and the row's issue column is the issue. Each other field
// is a field of the route's body under the same name: the run (record.Issue.Generation), where the
// plan came from (default, the steps Legion runs when the owner gave none, or owner), the owner's
// document with its version, which a plan of the source default leaves out, and each task with its
// steps in order. The source, the document, the version and the tasks are one fact, so each write
// carries all four: a write whose version is above the version Dispatch holds replaces all four,
// and a write at or below it changes nothing, a version left out (the source default) counting as
// 0. So a write that arrives late or twice does no harm.
type PlanRecord struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
	Source     string `json:"source"`
	// PlanDocument is embedded, so its two members are members of the payload itself, written
	// together and left out together when it is nil.
	*PlanDocument
	Tasks []PlanRecordTask `json:"tasks"`
}

// PlanDocument is the owner's document a plan of the source owner was taken from: the artifact and
// the version of it Legion took. The two are one value, so a plan names its document with its
// version or no document. It mirrors dispatch.PlanDocument, which the publication converts it to
// (publishPlanRecord), because the dispatch package imports no record of the daemon's.
type PlanDocument struct {
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
}

// PlanRecordTask is one task of a plan: its id, its steps in order, each a role or `role:key`, and
// the tasks it needs, each by its id (record.PlanTask.Needs, as register_plan resolved them), [] for
// a task that needs none. Needs is nil in a row the release before wrote, which carried no needs:
// the write then carries no member, and Dispatch reads the plan's needs as not recorded. The
// release before decodes strictly (DisallowUnknownFields), so the way back in docs/kubernetes.md,
// "Rolling back the release that records each task's needs", takes `needs` off each queued row
// before that release boots.
type PlanRecordTask struct {
	ID    string    `json:"id"`
	Steps []string  `json:"steps"`
	Needs *[]string `json:"needs,omitempty"`
}

func (PlanRecord) OutboxKind() OutboxKind { return OutboxKindPlanRecord }

// IssueBranch creates the row's issue's branch, legion/<KEY>, on GitHub at the repository's default
// branch, where GitHub does not have it yet, before any role of the issue starts: GitHub can refuse
// the push that creates a branch of a large repository, where it takes a push that moves one. A
// start of the issue waits while the row is unfinished (outboxInOrder).
type IssueBranch struct {
	// Generation is the issue generation the branch is created for. A row of an earlier generation,
	// or of a tree that lingers, finishes without acting.
	Generation uint64 `json:"generation"`
	// From is where a next change's branch starts: the base the merge it starts from merged into
	// and the head that was merged (Issue.NextChangeStart, the newest merge of the run it left in
	// the issue's own repository). It is nil for every generation that is no next change, and for a
	// next change whose run merged nothing in the issue's own repository, whose branch is made at
	// the default branch as before. A next change whose start merge knows neither carries a From
	// that names neither, which starts at the recorded default branch and moves no branch GitHub
	// has (the daemon's startBranchAtBase).
	// A release before the field refuses a row that carries it (DisallowUnknownFields), so the way
	// back of the done-by-checks migration deletes such rows.
	From *BranchFrom `json:"from,omitempty"`
}

// BranchFrom is where a next change's branch starts (IssueBranch.From): Base, the branch the merge
// it starts from merged into, and MergedHead, the final head that was merged
// (Issue.NextChangeStart). A field that merge does not know is empty, and stays so: no reader
// invents it.
type BranchFrom struct {
	Base       string `json:"base,omitempty"`
	MergedHead string `json:"mergedHead,omitempty"`
}

// IssueBranchOf builds an issue's branch row: the row of the issue's generation, with From set
// from the merge its next change starts from (Issue.NextChangeStart) where that generation is a
// next change (Issue.NextChange is the generation) and such a merge stands, and nil for any other
// generation. It never reads the merge snapshot (Issue.Merge), which can be a linked merge of
// another repository. The engine builds the row of every first phase here (workflow's
// gateOpened), so the first phase of a next change queues a
// row with From. Admit builds its two rows directly, with no From. The root a promotion opens a
// tree for (admit's promoteHolds) stands on no next change: a queued root never ran, or a
// re-admission took it back, a hand-over's among them, which clears Issue.NextChange (admit's
// readmit), and a root on a next change kept its opened design gate, which says it ran
// (QueuedRoot). A member past admitted that a re-admitted tree's first run brings back (admit's
// startMidPhaseMembers) keeps its own generation, so it can stand on a next change: that change's
// first phase queued its row with From already, and the later row, with none, moves no branch
// GitHub has (the daemon's issueBranch).
func IssueBranchOf(issue Issue) IssueBranch {
	row := IssueBranch{Generation: issue.Generation}
	if issue.NextChange != 0 && issue.NextChange == issue.Generation && issue.NextChangeStart.Merged() {
		row.From = &BranchFrom{Base: issue.NextChangeStart.Base, MergedHead: issue.NextChangeStart.Head}
	}
	return row
}

func (IssueBranch) OutboxKind() OutboxKind { return OutboxKindIssueBranch }

// TaskBranch makes on GitHub the branch of a task of the plan of the row's issue
// (PlanTask.BranchOf, Postgres.AssignTaskBranch) from the work of the tasks it needs: at the
// repository's default branch for a task with no needs, at the head of its one need, and at its
// first need with a merge of each other need for a task with several, writing on the task's row
// each need whose merge conflicted (Postgres.SetJoinConflicts). The workflow queues one for a task
// that does not take the issue's own branch, and for a task on the issue's own branch that has
// needs, whose work IssueBranch's branch at the default branch lacks (workflow's startTaskCopy); a
// task on the issue's own branch with no needs queues none, since IssueBranch makes that branch,
// so the one task of a plan of one queues none. No start of the issue waits for a row of this
// kind, as one waits for IssueBranch (outboxInOrder), so a branch GitHub keeps refusing holds back
// no role of the issue.
type TaskBranch struct {
	// Generation is the issue generation of the task's plan. A row that serves no task that starts,
	// one of an earlier generation among them, finishes without acting.
	Generation uint64 `json:"generation"`
	// Task is the id of the task, as the plan's rows name it.
	Task string `json:"task"`
}

func (TaskBranch) OutboxKind() OutboxKind { return OutboxKindTaskBranch }

// CloseRead reads Dispatch's states of the row's issue's checks (GET /api/v1/issues/{key}/results),
// its children (dispatch.Client.IssueChildren) and the approval of its Verification document, and
// carries them back as a fact the judge of the close reads. Generation is the generation the issue
// stood at when the row was queued. The read carries back the generation of the issue record when
// the read begins (the daemon's closeRead), so no reader of this release reads Generation. The
// field stays because the outbox decodes a payload strictly and refuses an unknown field, so a row
// an older daemon queued must still decode, and an older daemon tags its read with it. One row
// stands for an issue at a time.
type CloseRead struct {
	Generation uint64 `json:"generation"`
}

func (CloseRead) OutboxKind() OutboxKind { return OutboxKindCloseRead }

// CloseWaitPublish writes the row's issue's stored wait (Issue.CloseWait) onto its Dispatch document
// close-wait.md, rendered when the row runs, so one row standing stands for each change of the wait
// before it runs. Generation is the generation whose wait was stored.
type CloseWaitPublish struct {
	Generation uint64 `json:"generation"`
}

func (CloseWaitPublish) OutboxKind() OutboxKind { return OutboxKindCloseWaitPublish }

// MergeRead reads whether the work of the row's issue merged, for the request for new work that
// waits on it: the issue's record shows no positive merge (MergeHistoryPartial or MergeHistoryNone),
// so the door queued this read instead of a next change. Issue and Generation are the issue and
// the generation the request was taken at. Requester is who asked (RequesterPerson,
// claim.RoleController or claim.RoleArchitect), and Request the request's text. A later request by
// a person writes its asker and its text over the row's; the apply of the read's fact reads both
// from the row as it stands then. Progress is the read's saved stage, written by the executor
// alone. One row stands for an issue at a time.
type MergeRead struct {
	Issue      string            `json:"issue"`
	Generation uint64            `json:"generation"`
	Requester  claim.Role        `json:"requester"`
	Request    string            `json:"request"`
	Progress   MergeReadProgress `json:"progress"`
}

func (MergeRead) OutboxKind() OutboxKind { return OutboxKindMergeRead }

// The stages of a merge read, in the order the census and the outbox's executor run them
// (MergeReadProgress.Stage). The empty stage is a read not started. The metadata stage is the
// executor's alone: the one read of the pull request of a merge the record already knows, where
// the record lacks its base or its final head.
const (
	MergeReadStageLinks      = "links"
	MergeReadStageResults    = "results"
	MergeReadStageBases      = "bases"
	MergeReadStageCandidates = "candidates"
	MergeReadStageMetadata   = "metadata"
)

// The states of a merge read beside the stage it stands at (MergeReadProgress.State). The empty
// state is a read still reading.
const (
	// MergeReadStateUnread is a search that completed and found no candidate that answers.
	MergeReadStateUnread = "unread"
	// MergeReadStateStopped is a stage whose third attempt failed: no automatic attempt follows.
	MergeReadStateStopped = "stopped"
)

// MergeReadMaxFailures is the failed attempts one stage of a merge read may count: after the third
// it stops (MergeReadStateStopped).
const MergeReadMaxFailures = 3

// MergeReadProgress is the saved stage of one merge read, which a later turn resumes from. Each
// field is optional and its zero value is a read not started. Stage is the stage the read stands
// at, State whether it reads, ended unread or stopped. Cursor is the next page, or the deferred
// redirect, of the current base's commits/{sha}/pulls listing, empty for its first page. Resolved
// is the repository Dispatch resolves the issue to, read at the links stage and kept so the results
// stage filters its bases and candidates by the links' own rule (linkOfIssue), and the issue's own
// repository where Dispatch names none, so a read past its links stage never holds it empty. Bases
// are the merge commits whose pull requests the read lists, and Candidates the pull requests it
// reads. Attempts counts every GET attempt reserved, retries and redirects included, and Failures
// the failed attempts of the current stage, with Cause the last failure's text and RetryAt the
// stage's next attempt after it. Reserved is an attempt reserved whose answer is not saved yet, and
// Uncertain counts such attempts a crash left. MetadataReads counts the pull-request reads of
// missing branch metadata of a known merge. Refreshes counts the doors' asks for one links read
// each, which the executor's save never writes over (store.CheckpointMergeRead), and RefreshesRead
// how many of them the executor's links reads answered: a refresh asked while a links read runs is
// one more than that read answers, so it stays asked (RefreshAsked). No token or credential is kept
// here.
type MergeReadProgress struct {
	Stage         string               `json:"stage,omitempty"`
	State         string               `json:"state,omitempty"`
	Cursor        string               `json:"cursor,omitempty"`
	Resolved      string               `json:"resolved,omitempty"`
	Bases         []MergeReadBase      `json:"bases,omitempty"`
	Candidates    []MergeReadCandidate `json:"candidates,omitempty"`
	Attempts      int                  `json:"attempts,omitempty"`
	Failures      int                  `json:"failures,omitempty"`
	Cause         string               `json:"cause,omitempty"`
	RetryAt       time.Time            `json:"retryAt,omitzero"`
	Reserved      bool                 `json:"reserved,omitempty"`
	Uncertain     int                  `json:"uncertain,omitempty"`
	MetadataReads int                  `json:"metadataReads,omitempty"`
	Refreshes     int                  `json:"refreshes,omitempty"`
	RefreshesRead int                  `json:"refreshesRead,omitempty"`
}

// RefreshAsked says whether a door asked a links read that no links read has answered yet.
func (p MergeReadProgress) RefreshAsked() bool { return p.Refreshes > p.RefreshesRead }

// The sources of a merge read's base (MergeReadBase.Source): Dispatch's results read, or the
// issue's production check.
const (
	MergeReadSourceResults    = "results"
	MergeReadSourceProduction = "production"
)

// The sources of a merge read's candidate beside those two (MergeReadCandidate.Source): an
// external link of the issue, a clock a clear kept, and the issue's retained pull request row.
const (
	MergeReadSourceLink     = "link"
	MergeReadSourceCleared  = "cleared"
	MergeReadSourceRetained = "retained"
)

// MergeReadBase is one merge commit whose pull requests a merge read lists
// (GET /repos/{repo}/commits/{sha}/pulls): its repository, its commit, where it was found, and
// whether every page of its listing was read.
type MergeReadBase struct {
	Repo   string `json:"repo"`
	SHA    string `json:"sha"`
	Source string `json:"source"`
	Done   bool   `json:"done,omitempty"`
}

// MergeReadCandidate is one pull request a merge read reads (GET /repos/{repo}/pulls/{n}): its
// repository and number, where it was found, and its answer, nil until that read answered.
type MergeReadCandidate struct {
	Repo   string           `json:"repo"`
	Number int              `json:"number"`
	Source string           `json:"source"`
	Answer *MergeReadAnswer `json:"answer,omitempty"`
}

// MergeReadAnswer is what GitHub answered of one candidate: whether it merged, whether it may
// answer the read (Names: its branch or its body names the issue, and, where it merged, its base is
// no other issue's branch, which the daemon's merge read judges), and its final head, merge commit,
// base and merged_at where it merged.
type MergeReadAnswer struct {
	Merged   bool      `json:"merged"`
	Names    bool      `json:"names"`
	Head     string    `json:"head,omitempty"`
	SHA      string    `json:"sha,omitempty"`
	Base     string    `json:"base,omitempty"`
	MergedAt time.Time `json:"mergedAt,omitzero"`
}

// CheckWakeDue is the one row that can start a production check's next look beside the check's
// own bound (CheckBound): the wake the checking agent named for itself on a pending report
// (ProductionCheck.WakeAt), or the retry of a look nobody reported. It is enqueued at the end of a
// look and consumed when it fires. Two writes queue another while it waits, each in the
// transaction that moves the check's wake: workflow's checkWakeDue, for an issue back in the
// workflow, which finishes the row it came from, and a failure of the checking role's claim
// between looks, which names the next look later (workflow's failedBetweenLooks) and leaves the
// row before it standing. Nothing else wakes a check: no boot, no build and no deploy event reads
// production any more.
//
// Look is the look the check stood at when the wake was named, so a row left over from an earlier
// look starts nothing. OpenedAt identifies the check; a zero opening can identify only the newest
// check at generation zero. WakeAt fences the queued wake at microsecond precision, except for a
// legacy zero wake. Reason carries the requested wake's summary or the daemon's retry reason.
// Retry and Pending distinguish those causes; a legacy row with neither is classified from that
// release's exact retry sentence (workflow's queuedRetry).
type CheckWakeDue struct {
	Look     int       `json:"look"`
	OpenedAt time.Time `json:"openedAt,omitzero"`
	WakeAt   time.Time `json:"wakeAt,omitzero"`
	Reason   string    `json:"reason"`
	Retry    bool      `json:"retry,omitempty"`
	Pending  bool      `json:"pending,omitempty"`
}

func (CheckWakeDue) OutboxKind() OutboxKind { return OutboxKindCheckWake }

// CheckLook is a look's bound: due at the look's wake plus the look bound, it ends look Look of
// the issue's production check as a pending report would, when the look is still open then.
// OpenedAt identifies the check whose look ends. A look bound from one merge must not end a
// look of another check just because its number matches. A zero opening can identify only
// the newest check at generation zero.
type CheckLook struct {
	Look     int       `json:"look"`
	OpenedAt time.Time `json:"openedAt,omitzero"`
}

func (CheckLook) OutboxKind() OutboxKind { return OutboxKindCheckLook }

// CheckBound is the whole check's bound, due at its bound_at: it starts the check's last look, or
// defers while a look is open.
type CheckBound struct {
	// OpenedAt identifies the check whose whole-check bound is due. A zero opening from the
	// release before reads as the issue's newest check.
	OpenedAt time.Time `json:"openedAt,omitzero"`
}

func (CheckBound) OutboxKind() OutboxKind { return OutboxKindCheckBound }

// RetroBound is the bound of the retro Legion runs after the issue's close, due at the run's
// row's bound_at (RunRetro.BoundAt, RetroAfterCloseBound after the retro's start): it ends the
// retro as stopped, with no rating, when it is still open at that run. Generation is the run the
// retro is of, so a row left over from an earlier run of the issue ends nothing, and a row that
// names no run (0) is refused. It runs on the lifecycle lane, and a project's pause does not hold
// it: it ends a retro and starts no turn. The release before it refuses the kind, and the way
// back of migration 20261126164240_run_retros deletes such rows.
type RetroBound struct {
	Generation uint64 `json:"generation"`
}

func (RetroBound) OutboxKind() OutboxKind { return OutboxKindRetroBound }

// PhaseEnded tells the worker of a parent that the admission pass moved into awaiting_children in
// the middle of its phase that its phase is over, on that role's own Envoy topic: a parent whose
// Dispatch child is open starts no phase, so the daemon ends the phase its worker is in and no task
// of that worker's follows (workflow's StopForChildren, dispatch://INFRA-3320 R10). Without it
// nothing tells the worker, since the daemon's next task for a role waits for that role's turn to
// end. Role is the recipient, From the phase that ended, To the phase the issue is in now, which is
// awaiting_children, Reason what the held start was for (childrenHold.Cause in workflow's
// awaitChildren: the daemon's own sentence, with no child in it), Project the Dispatch project key
// of the parent, Children each open child that holds the parent with its Dispatch status, in the
// order the hold names them (childrenHold.Open, which is the order of Store.DispatchChildren's
// read of the daemon's mirror of Dispatch's issues: by status, rank and key, as `dispatch issues
// --parent` lists them), and MergeForward the merge forward of the parent's pull request that the
// move dropped while it was still open and not withdrawn (Record).
// It stops nothing: the recipient keeps its turn, its jobs, its process and its session.
//
// A row that an earlier release queued carries only Reason, which names the open children in its
// words (the reason the held start keeps, workflow's childrenWaitReason), and no Project or
// Children: Record carries such a Reason as the message's held reason as it stands, and names no
// child in a field. A row that carries Children carries Project too (the command that lists them
// needs it), which the validation holds it to.
//
// The kind is phase_ended, which the releases before dispatch://INFRA-4374 wrote for a head that
// conflicts with its base, and whose queued rows INFRA-4374's migration 20261119003157 deleted. A
// row that names no dropped merge forward, no project and no children has that kind's shape, so a
// release that still decodes it reads such a row. `mergeForward`, `project` and `children` are
// this release's fields, and a release before this one decodes strictly (DisallowUnknownFields),
// so it refuses a row that carries one.
type PhaseEnded struct {
	Role     claim.Role           `json:"role"`
	Claim    claim.Token          `json:"claim,omitempty"`
	From     phase.Phase          `json:"from"`
	To       phase.Phase          `json:"to"`
	Reason   string               `json:"reason"`
	Project  string               `json:"project,omitempty"`
	Children []texts.NotDoneIssue `json:"children,omitempty"`
	// MergeForward is the merge forward the move into awaiting_children dropped while it was still
	// open and not withdrawn (PullRequest.MergeForward, OpenMergeForward), nil where it dropped
	// none, and nil where the claim the row is for is also the claim of the worker on the step of
	// the role the merge forward was asked of, one agent on both steps, which a role message tells
	// of it (workflow's awaitChildren).
	MergeForward *DroppedMergeForward `json:"mergeForward,omitempty"`
}

// DroppedMergeForward is a merge forward a move into awaiting_children dropped while it was open
// (PhaseEnded.MergeForward): Head is the head the merge forward was asked of, Base the base branch
// it was to merge forward onto that head, and Role the role it was asked of (MergeForward.Asked):
// the agent of the task's implementation step, or the merger for an ask made in merging. Its one
// writer, workflow's awaitChildren, sets Role on every value, and no release before this one wrote
// a row that carries the type, since such a release refuses a row with `mergeForward`
// (PhaseEnded). The row's validation refuses a dropped merge forward whose role no ask goes to
// (MergeForwardReaches), so no reader meets an empty role.
type DroppedMergeForward struct {
	Head string     `json:"head"`
	Base string     `json:"base"`
	Role claim.Role `json:"role"`
}

// Record is the role message of the role d was asked of (Role), sent when a move of issue into
// awaiting_children that ends no phase of that role's drops d (workflow's awaitChildren,
// texts.MergeForwardDroppedRecord): the phase the issue is in now, and d's head and base. What the
// role does with a merge it began, and that it merges the base forward in a later task only once
// GitHub reads the pull request CONFLICTING (dispatch://INFRA-3320 R10), are its prompt's.
func (d DroppedMergeForward) Record(issue string) texts.MergeForwardDroppedRecord {
	return texts.MergeForwardDroppedRecord{RoleHead: texts.RoleHead{Kind: texts.MergeForwardDropped, Issue: issue},
		Phase: phase.AwaitingChildren, Head: d.Head, ConflictsWith: d.Base}
}

func (PhaseEnded) OutboxKind() OutboxKind { return OutboxKindPhaseEnded }

// Record is what the runner publishes for issue (texts.PhaseEndedRecord, dispatch://INFRA-3320
// R10): the phase that ended, the phase the issue is in now, what the held start was for (Reason,
// the hold's cause, with no child in it), or, in a row an earlier release queued, the held start's
// reason, which names every open child (Record carries it as it stands), the first
// texts.PhaseEndedChildren open children in the order the row holds them, each with its status,
// the count of the others where there are any, and the command that lists them all
// (texts.ListChildren, over the project and the issue), and the merge forward the move dropped,
// where it dropped one, with the role it was asked of. A row with no children names none of those
// three. That no task of the worker's follows and a completion of the phase is refused, what the
// worker does with the work it has —
// commit and push it and do no more work on the phase; where the dropped merge forward was asked
// of it, finish a merge it began and begin none; where it was asked of another role, write and
// push nothing more and put what it found on the Dispatch issue — that the issue's next task comes
// once its children are finished, and that nothing of its own is stopped, are its prompt's
// (roles/pod.md).
func (p PhaseEnded) Record(issue string) texts.PhaseEndedRecord {
	ended := texts.PhaseEndedRecord{RoleHead: texts.RoleHead{Kind: texts.PhaseEnded, Issue: issue}, Phase: p.From, To: p.To,
		HeldReason: p.Reason}
	if len(p.Children) > 0 {
		named := min(len(p.Children), texts.PhaseEndedChildren)
		ended.Children, ended.MoreChildren = p.Children[:named:named], len(p.Children)-named
		ended.ListChildren = texts.ListChildren(p.Project, issue)
	}
	if dropped := p.MergeForward; dropped != nil {
		ended.MergeForwardHead, ended.MergeForwardBase, ended.MergeForwardAsked = dropped.Head, dropped.Base, dropped.Role
	}
	return ended
}

// HookPrompt is a hook of the deployment that fired on a move back of the issue, and its words
// put in front of one role of the issue on that role's own Envoy topic. Hook is the hook's name
// as the deployment spells it, Role the recipient, From the phase the work left and To the phase
// it went back to, Count the hook's own count at the firing (the counts of every move back the
// hook selects, added up after the move: workflow's hookCount), Counts every backward-move count
// of the issue after the move, PullRequest the issue's pull request as `owner/name#n` where the
// issue has one, and Prompt the hook's own words.
//
// It rides the role-message lane (LaneRoleMessage) because a role hears a hook prompt while it is
// news, as it hears a merge forward's messages (MergeForwardMessage): a prompt held behind
// whatever the architect that owns its issue is owed would reach the role rounds after the round
// the firing wrote it for.
//
// The daemon writes the facts and never substitutes anything into the hook's own words: Message
// names the hook and the move on its first line, then gives the prompt exactly as the deployment
// wrote it, so a hook that spells a word in angle brackets says that word, and then the counts
// and the pull request as fields. There is nothing for a hook to interpolate, because every fact
// it could ask for stands beside its words already.
//
// The prompt is published with keep and names no source session, since the daemon is none. The
// Envoy listener keeps nothing for such a publish to a role no live session holds, since no notice
// of an expired copy could reach its sender, and answers it 404; the row is then the prompt's
// keeper, and waits up to an hour after it was made for a session to hold the role before it ends
// undelivered with a message on the issue. A listener that keeps such a publish answers it kept,
// and the row ends with one log line, the listener its keeper. The daemon's hookPrompt and
// publishKeptToRole say what each answer does to the row, and why a later round's session can be
// handed the prompt and what bounds it; the move back and the counts Message states tell that
// reader which round the words were written for.
type HookPrompt struct {
	Hook        string         `json:"hook"`
	Task        string         `json:"task,omitempty"`
	Role        claim.Role     `json:"role"`
	From        phase.Phase    `json:"from"`
	To          phase.Phase    `json:"to"`
	Count       int            `json:"count"`
	Counts      map[string]int `json:"counts"`
	PullRequest string         `json:"pullRequest,omitempty"`
	Prompt      string         `json:"prompt"`
	// Claim is the claim the prompt is for, the agent that works Role's step in the round the move
	// opened, where it is not Role's own token (SuperviseClaimNamed). A row that names none, a row
	// a release before wrote among them, is for Role's own token (ClaimOrOwn). A release before
	// this field refuses a row that carries it (DisallowUnknownFields).
	Claim claim.Token `json:"claim,omitempty"`
}

func (HookPrompt) OutboxKind() OutboxKind { return OutboxKindHookPrompt }

// Record is the hook prompt's record for issue (texts.HookPromptRecord): the hook, the issue, the
// move back, the hook's words, and its facts — the plan task whose returns fired it (Task, absent
// for a run with no plan rows), the hook's own count at the firing, every backward-move count of
// the task and the pull request where it has one. The counts are listed in the order
// phase.MovePairs() gives rather than the map's own, so two readings of one row read alike; a pair
// the map does not hold is left out, and an empty map gives an empty list, which tells a reader of
// a row written any other way that the daemon counted nothing.
func (p HookPrompt) Record(issue string) texts.HookPromptRecord {
	counts := make([]texts.MoveCount, 0, len(p.Counts))
	for _, pair := range phase.MovePairs() {
		if count, ok := p.Counts[pair]; ok {
			counts = append(counts, texts.MoveCount{Move: pair, Count: count})
		}
	}
	return texts.HookPromptRecord{Hook: p.Hook, Issue: issue, From: p.From, To: p.To, Prompt: p.Prompt,
		HookFacts: texts.HookFacts{Task: p.Task, Count: p.Count, Counts: counts, PullRequest: p.PullRequest}}
}

// Message is what the runner publishes for issue, the hook prompt's text (the record's Text), in
// three parts with a blank line between them: the first line, which names the hook and the move
// back and which a worker knows a hook by (`Legion hook `, named by its role prompt and skill);
// the hook's words exactly as written; and the facts as key: value lines. The facts stand below
// the words because the words point at them: the shipped hook says the work "has gone back the
// number of times recorded below".
func (p HookPrompt) Message(issue string) (string, error) {
	return p.Record(issue).Text()
}

// Undelivered is the paragraph of the message on the issue that names this prompt, which ended
// undelivered for why (UndeliveredHookPrompts): written in the form of the message the hook's
// firing posts (workflow's Engine.fireHook: "Legion hook <name> fired at <n> moves back: <from> to
// <to>."), so the two read as a pair, then why it was not delivered and the words it carried, so a
// person or the issue's architect can give them to the role another way.
func (p HookPrompt) Undelivered(why string) string {
	return fmt.Sprintf("Legion hook %s fired at %d moves back: %s to %s. Its prompt for that round was not delivered, because %s. The prompt told the %s: %q",
		p.Hook, p.Count, p.From, p.To, why, p.Role, p.Prompt)
}

// Message is the message on issue that names these prompts: the data it is found and added to by
// (Store.NameUndeliveredHookPrompt), and the body rendered from it, which is an opening, each
// prompt's paragraph (HookPrompt.Undelivered) in the order they ended, and a closing, a blank line
// between each. The body is rendered at each write, so the row posts as any message posts, and a
// row whose data a rollback stripped posts the body it holds.
func (p UndeliveredHookPrompts) Message(issue string) MessagePost {
	opening := fmt.Sprintf("Legion hook prompts to the %s of %s were not delivered. This message names every prompt to the %s that ended undelivered in the hour after the first of them did.",
		p.Role, issue, p.Role)
	closing := fmt.Sprintf("No session of the %s received these words, and the daemon will not send them again.", p.Role)
	body := opening + "\n\n" + strings.Join(p.Paragraphs, "\n\n") + "\n\n" + closing
	return MessagePost{Body: body, HookPrompts: &p}
}

// UpdateAsk is an update round's ask to one role of the issue, on that role's own Envoy topic:
// the daemon opened Round over Pod and will replace that pod. Role is the recipient: a phase
// worker or the issue's architect, since every role whose process runs in the pod loses that
// process at the replacement. Pod is the pod the round was opened over: the sweep asks only a
// round whose claims record one.
//
// The row carries the round's facts as the round recorded them when it opened, since a text
// built from what a later tick read would name drift the round was not opened for: Images is
// each changed image by its short digest (texts.ShortDigest) and Settings each changed setting
// by its key, BuiltFrom and Repository the repository the round's pod was built from and the one
// the issue's record holds when the ask is queued, where the round is over a repository
// correction, Reasons the drift as the text of a round an older daemon opened, which records no
// items, BreaksPod that the round is over a drift that breaks the pod (runtime.Breaks of the
// reasons the round recorded), so the daemon replaces the pod whatever the read of its workspace
// finds and the ask promises no keep (texts.UpdateAskRecord.BreaksPod), and EndsAt the moment the
// round ends. Record builds the ask from them. Text is the whole ask as the sweep of an older
// daemon built it, which a row that daemon queued carries in place of the facts, and which the
// runner publishes unchanged.
//
// The ask is best effort: the round ends at its bound whether or not the role reads it. So a
// row whose role no live session holds finishes undelivered, and a row whose round the claim no
// longer records, or whose claim the daemon suspended after the row was queued, finishes without
// a publish (the daemon's updateAsk). The daemon marks a claim asked only once its row's publish
// reached a session, so an ask that finished undelivered is lost, not given, and the daemon's
// sweep writes the claim a new row of this kind at a later tick.
type UpdateAsk struct {
	Role       claim.Role  `json:"role"`
	Claim      claim.Token `json:"claim,omitempty"`
	Round      string      `json:"round"`
	Pod        string      `json:"pod,omitempty"`
	Images     []string    `json:"images,omitempty"`
	Settings   []string    `json:"settings,omitempty"`
	BuiltFrom  string      `json:"builtFrom,omitempty"`
	Repository string      `json:"repository,omitempty"`
	Reasons    string      `json:"reasons,omitempty"`
	BreaksPod  bool        `json:"breaksPod,omitempty"`
	EndsAt     time.Time   `json:"endsAt,omitzero"`
	Text       string      `json:"text,omitempty"`
}

func (UpdateAsk) OutboxKind() OutboxKind { return OutboxKindUpdateAsk }

// Record is the ask the runner publishes for issue: the ask to the row's role
// (supervise.UpdateTask, whose ask to a role that creates no commit names no push), with the
// round's facts the row carries and the facts every ask gives.
func (p UpdateAsk) Record(issue string) texts.UpdateAskRecord {
	ask := supervise.UpdateTask(issue, p.Round, p.Pod, nil, p.Reasons, p.EndsAt)
	ask.Images, ask.Settings, ask.BuiltFrom, ask.Repository = p.Images, p.Settings, p.BuiltFrom, p.Repository
	if p.BreaksPod {
		ask.BreaksPod = true
	}
	return ask
}

// MergeQueueRead is the daemon's one read of a pull request that GitHub reported leaving the merge
// queue (intake.PullRequestDequeued). The transaction that applies that event writes it, while the
// issue is in merging at the head the event names, and its executor reads the pull request from
// GitHub once, retrying only a read that failed. A merged answer applies the merge, as the
// webhook's merge would. Any other answer, or no answer from any read the executor makes, applies
// the fact that writes the merger's message (MergeQueueRemoval), and ends this row. Number is the
// pull request, and Head the head that left the queue.
//
// The read and the message are two rows because no row's payload is rewritten and every retry is
// an attempt: one row that both read and waited for the merger's session would read GitHub again
// at each of those waits, and a later failed read would hold back a message an earlier read had
// already decided. A durable row, rather than a read held in memory, is what a restart between the
// event and the read cannot lose, since the event is acknowledged once its transaction commits.
// repoOrIssues is the repository a row names, repo, and its issue's, issueRepo, for a row that
// names none: a payload that names a pull request by its number names its repository since
// dispatch://INFRA-5910, and the release before read each such row in its issue's repository, so a
// row it wrote means that one.
func repoOrIssues(repo, issueRepo string) string {
	if repo == "" {
		return issueRepo
	}
	return repo
}

type MergeQueueRead struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number"`
	Head   string `json:"head"`
}

func (MergeQueueRead) OutboxKind() OutboxKind { return OutboxKindMergeQueueRead }

// RepoOf is the repository of the pull request the row reads, for a row of an issue whose
// repository is issueRepo: Repo, and issueRepo for a row that names none (repoOrIssues).
func (p MergeQueueRead) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

// MergeQueueRemoval tells the issue's merger, on the merger's own role topic, that the pull request
// left the merge queue at Head. The fact the merge-queue read applies writes it when GitHub did not
// report the pull request merged (MergeQueueRead). Repo and Number are the pull request, its
// repository "" in a row of the release before, which means the issue's (RepoOf), and Head the head
// that left the queue. Unread is that no read of GitHub succeeded, so the daemon does not know
// whether GitHub merged the pull request, and the message says so. GitHub's event names no reason
// for the removal, so the merger reads the reason on GitHub itself. The row names no role: the
// merger is the one role it is ever for.
//
// The row is held as an architect's notice is held, not ended as a hook prompt nobody holds is:
// it wakes a released merger and waits until the merger's session holds its role, since
// a merger whose pod was released would otherwise never learn that its pull request is out of the
// queue. While the root's design gate is closed, or while the merger is owed news of the approved
// design whose change set is not recorded yet, it neither wakes nor tells a released merger, which
// could enqueue the pull request again against the gate or before it reads what changed, and it
// waits as the merger's start waits; a merger whose session holds its role is told at once. The
// row ends undelivered when the issue has left merging at Head (its phase is not merging, it is
// out of the workflow, its tree lingers, or its pull request is not open at Head), and when the
// merger's claim is failed or retired. A merger with no claim yet is no end: the row waits for it.
type MergeQueueRemoval struct {
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number"`
	Head   string `json:"head"`
	Unread bool   `json:"unread,omitempty"`
}

func (MergeQueueRemoval) OutboxKind() OutboxKind { return OutboxKindMergeQueueRemoval }

// RepoOf preserves the issue repository for a queued row that predates repository identity.
func (p MergeQueueRemoval) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

// Record keeps the removal's event facts separate from the merger's standing instructions.
func (p MergeQueueRemoval) Record(issue, repo string) texts.MergeQueueRemovalRecord {
	return texts.MergeQueueRemovalRecord{
		RoleHead:    texts.RoleHead{Kind: texts.MergeQueueRemoval, Issue: issue},
		PullRequest: texts.PullRequestRef(repo, p.Number),
		Head:        p.Head,
		Unread:      p.Unread,
		EventReason: texts.QueueEventReasonNone,
		ReadOn:      texts.QueueReadOnGitHub,
	}
}

// ConflictConfirm is the daemon's second read of a pull request whose head a first read found
// conflicting with its base (PullRequest.ConflictRead, dispatch://INFRA-4374 R2). The transaction
// that records the first read writes it, due a minute after that read (workflow's mergeability),
// and its executor reads the pull request from GitHub again. GitHub computes mergeability in a
// background job and can answer CONFLICTING about a base it has not caught up with, so one read
// acts on nothing: a CONFLICTING answer about the same head and base branch, a minute or more
// after the first read, confirms the conflict, and a MERGEABLE answer releases it, each through
// the mergeability fact every read of the pull request applies. An UNKNOWN answer is read again,
// a bounded number of times; when the last read still answers UNKNOWN, or no read succeeded, the
// row applies the fact that releases the first read (intake.ConflictConfirmDone). Number is the
// pull request, Head the head the first read found conflicting, and FirstReadAt when that first
// read was made (PullRequest.ConflictRead.At).
//
// A first read a MERGEABLE read released and a later CONFLICTING read of the same head made again
// is a new first read with a row of its own, so the head alone does not say which first read a row
// is the second read of: FirstReadAt does. Its executor finishes without a read once the record's
// first read was made at another time, and the fact its last attempt applies carries the time
// (intake.ConflictConfirmDone.FirstReadAt), so a row of a released first read can neither read for
// nor release the newer one. Both this payload and pull_requests.conflict_read are jsonb, where
// Go's time is kept to the nanosecond, so the two times compare equal for the same read.
//
// It is a durable row rather than a timer held in memory for the reason MergeQueueRead is: a
// restart between the two reads loses nothing, since the first read's fact is acknowledged once
// its transaction commits.
type ConflictConfirm struct {
	Repo        string    `json:"repo,omitempty"`
	Number      int       `json:"number"`
	Head        string    `json:"head"`
	FirstReadAt time.Time `json:"firstReadAt"`
}

func (ConflictConfirm) OutboxKind() OutboxKind { return OutboxKindConflictConfirm }

// RepoOf is the repository of the pull request the row reads again, for a row of an issue whose
// repository is issueRepo: Repo, and issueRepo for a row that names none (repoOrIssues).
func (p ConflictConfirm) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

// MergeForwardStep is which message of a merge forward a MergeForwardMessage carries
// (PullRequest.MergeForward): the two the act on a confirmed conflict writes, the withdrawal it
// writes where the merger's ask ends the implementer's, the landed the landing of a new head
// writes, and the review, which nothing writes.
type MergeForwardStep string

const (
	// MergeForwardAsk asks the role the daemon asks, before merging the agent of the task's step
	// that does its implementation work and in merging the merger, to merge the base forward onto
	// the head and push (workflow's mergeForward).
	MergeForwardAsk MergeForwardStep = "ask"
	// MergeForwardHold tells the worker of the phase the issue stays in, when that is the
	// planner, the tester, the reviewer, the merger or, at step, the role of the running step, to
	// stop writing the workspace while the merge runs.
	MergeForwardHold MergeForwardStep = "hold"
	// MergeForwardLanded tells that same worker that the merge landed, and which head it left.
	MergeForwardLanded MergeForwardStep = "landed"
	// MergeForwardReview is written by nothing: the daemon starts no review round for a forward
	// merge, and the merger merges the head it left as MergedHeadApproval says. A
	// stored review row, which asks the reviewer to approve the head a landed merge left, can still
	// be in the table at deploy. The outbox
	// decodes and validates each row it runs (DecodeOutboxPayload, validateOutboxPayload), and a
	// payload the decode refuses is a row that retries for ever, so the step stays decodable; and
	// such a row is delivered as written (Message), because a merger task composed with it waits
	// for that review's approval.
	MergeForwardReview MergeForwardStep = "review"
	// MergeForwardWithdrawn tells the agent of the task's implementation step (the implementer of
	// the default steps) that the merge forward it was asked for is no longer its work: the merger
	// is asked for the same head (workflow's mergeForward), and one merge of one head has one asked
	// role at a time.
	MergeForwardWithdrawn MergeForwardStep = "withdrawn"
)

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

// MergeForwardReaches says whether step of a merge forward goes to role (mergeForwardRoles): the
// one list MergeForwardWorker reads for the hold and the landed and a row is validated against
// (validateOutboxPayload), a merge-forward message by its step and the dropped merge forward a
// phase-ended message names by the ask. The ask, the hold, the landed and the withdrawal also go
// to a role the deployment or the plan defines: the ask and the withdrawal to the agent of a step
// of the type implementation whose role has another name than implementer (workflow's
// implementationAgent), which a role's name alone does not tell, and the hold and the landed to the
// worker of a step that runs as step, which reads the head as the tester and the reviewer do.
func MergeForwardReaches(step MergeForwardStep, role claim.Role) bool {
	if (step == MergeForwardAsk || step == MergeForwardHold || step == MergeForwardLanded || step == MergeForwardWithdrawn) && claim.IsDeploymentRole(role) {
		return true
	}
	return slices.Contains(mergeForwardRoles[step], role)
}

// MergeForwardWorker is the worker of issue at the phase at, the role that works it there
// (Issue.WorkerAt: the role of its first running step at at, which at step is the role the plan
// names, or the role phase.RoleFor gives at where no step runs there), and whether step of a merge
// forward, a hold or a landed, goes to it
// (MergeForwardReaches). It is the one rule the workflow addresses the hold and the landed by
// (workflow's mergeForward, heldWorker, which the start's hold and the completion fence read, and
// mergeForwardLanded) and a row of either is validated against (validateOutboxPayload): each goes
// to the worker of the phase it names, and to no other role.
func MergeForwardWorker(step MergeForwardStep, issue Issue, at phase.Phase) (claim.Role, bool) {
	worker := issue.WorkerAt(at)
	return worker, MergeForwardReaches(step, worker)
}

// OpenMergeForward is the merge forward pr's record holds while it is the open ask of the head pr
// stands at - an ask of that head that has not landed (MergeForward.Landed), on a pull request
// that is open - and whether it is. A close keeps the record's ask (workflow's Engine.closed), and
// so does a reopen (pullRequestOpened). While the pull request is closed, the record retains the
// ask but treats no merge as owed, and no worker is told to wait. A delivery attempt while the
// pull request is closed ends the row undelivered. When the pull request reopens, the workflow
// queues the ask again if the merge is still owed (askAtReopen). Every reader of the record's open
// ask reads this one rule, including the workflow's drop of it on a move into awaiting_children.
// Two checks of the state stand apart, on purpose, since neither reads the record's ask: the
// workflow's mergeForward refuses to write a new ask for a closed pull request. Its
// leftMergeForwardAt tells the daemon to end a queued row undelivered if the pull request is not
// open, even for a message that says the merge forward landed.
func OpenMergeForward(pr PullRequest) (MergeForward, bool) {
	asked := pr.MergeForward
	if pr.State != PullRequestOpen || asked == nil || asked.Head != pr.HeadSHA || asked.Landed != "" {
		return MergeForward{}, false
	}
	return *asked, true
}

// MergeForwardOwedAt says whether the role asked names (MergeForward.Asked) still owes the merge
// while issue stands at at (StandsAt): the merger's ask while the issue stands in merging, where
// the merge is its own; the ask made at the task's implementation step (MergeForward.Own) while
// the issue stands in the phase it was made in and the role that works the step there
// (Issue.WorkerAt) is the role asked, which that ask covers alone; any other ask of the
// implementation step's agent (the implementer, or a role of the type implementation under
// another name) wherever the issue stands, merging included, where the merger is held for it; and
// never once that agent was told that the ask is no longer its work (MergeForward.Withdrawn). An
// ask that records no asked role, which a daemon before cybermonklabs/legion#4979 wrote, reads as
// the implementer's. An asked role whose claim ended still owes it: the head still conflicts, a
// worker that goes on at it makes work the merge replaces, and the ready of that role's next
// launch asks it again (workflow's askAgainAtLaunch).
func MergeForwardOwedAt(asked MergeForward, issue Issue, at phase.Phase) bool {
	switch {
	case asked.Withdrawn:
		return false
	case asked.Asked() == claim.RoleMerger:
		return at == phase.Merging
	case asked.Own:
		return at == asked.Phase && issue.WorkerAt(at) == asked.Asked()
	}
	return true
}

// OwedMergeForward is the record's open ask of the head pr stands at (OpenMergeForward) while its
// asked role owes the merge where issue stands at at (MergeForwardOwedAt), and whether it is.
// It is the one rule of whether the merge of that head is owed to a role, which every reader of the
// ask reads: the workflow's mergeForward, which asks no second role while it is; the hold at each
// start and the completion fence (MergeForwardHolds); the landed message (mergeForwardLanded); the
// delivery of each row (leftMergeForwardAt); the ask sent again at the asked role's next launch
// (askAgainAtLaunch) and to the merger's launch at the move into merging (askMergerAtEntry); and
// the ask queued at a reopen (askAtReopen).
func OwedMergeForward(pr PullRequest, issue Issue, at phase.Phase) (MergeForward, bool) {
	asked, open := OpenMergeForward(pr)
	return asked, open && MergeForwardOwedAt(asked, issue, at)
}

// MergeForwardHolds says whether the merge forward pr records (PullRequest.MergeForward) holds
// role while issue stands at at (StandsAt): the merge of the head pr stands at is owed
// (OwedMergeForward: an open ask of that head, not landed, whose asked role still owes it at at),
// role is the worker of issue at at that the ask's hold reaches (MergeForwardWorker,
// MergeForwardHold: at step the role of the running step, issue.WorkerAt(step), which the plan names
// and the phase alone cannot), and role is not the role the ask names (MergeForward.Asked). Such a
// hold told role to stop writing the workspace, not to complete at the head pr stands at, and to
// wait for the daemon's landed message (MergeForwardLanded). So an ask of the implementation step's
// agent made away from that step holds the planner, the tester, the reviewer, the merger or the
// role of the running step of each phase the issue stands in until it lands, whether the ask was
// made in that phase or carried into it, and an ask that records no asked role, which a daemon
// before cybermonklabs/legion#4979 wrote, holds them alike. The ask made at the implementation step
// (MergeForward.Own) holds nobody, since it covers that step alone, whose worker is the role asked;
// the merger's ask in merging holds nobody either, since merging's worker is the merger. The role
// asked is never held: the merge is its own open work, the implementation step's agent's at its
// step and in retro alike and the merger's in merging, so the ask goes to it and no hold does, and
// reminding it of that work is what the reminder is for. The architect in accepting is held by
// nothing, its checks-red notice being what tells it. A nil pr, one that records no ask, one that
// is not open, an ask that landed and an ask whose agent was told it is withdrawn hold nothing.
//
// It is the one rule the daemon holds a role to while a merge forward waits to land
// (dispatch://INFRA-2746 R1): the hold of each worker a move, a retry, a launch's ready, the
// silence repair or admission's owed-entry send starts (workflow's heldWorker, holdStartedWorker);
// the owed route (api's owedBy), which tells a held role that it owes no completion; the idle
// release's reminder hold and the backstop of a released or pause-stopped worker, through the idle
// view (FillIdleClaims, PhaseOwed); and the completion fence of a merge forward (workflow's
// mergedForwardRefusal), which tells a held role that completes to wait for the landed message
// rather than to complete at the head pr stands at.
func MergeForwardHolds(pr *PullRequest, issue Issue, at phase.Phase, role claim.Role) bool {
	if pr == nil {
		return false
	}
	asked, owed := OwedMergeForward(*pr, issue, at)
	if !owed {
		return false
	}
	worker, reaches := MergeForwardWorker(MergeForwardHold, issue, at)
	return reaches && worker == role && role != asked.Asked()
}

// ConflictNotice is the record of the conflict notice for issue, the message to the owner of its
// phase that pr's head conflicts with its base and that no merge forward request covers the
// conflict (texts.ConflictNoticeRecord).
func ConflictNotice(issue string, pr *PullRequest) texts.ConflictNoticeRecord {
	return texts.ConflictNoticeRecord{RoleHead: texts.RoleHead{Kind: texts.ConflictNotice, Issue: issue},
		PullRequest: texts.PullRequestRef(pr.Repo, pr.Number), Head: pr.HeadSHA, ConflictsWith: pr.Base,
		MergeForward: texts.MergeForwardNone}
}

// NewConflictNotice is the role message that tells owner, the claim token of the owner of issue's
// phase, the conflict of pr's head (ConflictNotice), with the delivery the row is fenced by
// (RoleMessage's note on a conflict notice). It is published at the urgency the list gives the
// kind for owner's role.
func NewConflictNotice(owner claim.Token, issue string, pr *PullRequest, delivery ConflictDelivery) (RoleMessage, error) {
	slot, _ := owner.Slot() // validateOutboxPayload refuses a row whose token names no agent.
	role := claim.Role(slot)
	message, err := NewRoleMessage(string(owner), ConflictNotice(issue, pr), texts.UrgencyOf(texts.ConflictNotice, role, texts.Variant{}))
	if err != nil {
		return RoleMessage{}, err
	}
	message.Conflict = &delivery
	return message, nil
}

// MergeForwardMessage is one message of a merge forward (PullRequest.MergeForward,
// dispatch://INFRA-4374 R1) to one role of the issue, on that role's own Envoy topic. The daemon
// acts on a confirmed conflict without moving the issue out of its phase: it asks the agent of the
// task's implementation step (workflow's implementationAgent: the implementer of the default
// steps), or in merging the merger, to merge Base
// forward onto Head in the issue workspace and push (MergeForwardAsk), and tells the worker of the
// phase the issue stays in, where that is another role, to stop writing that workspace while the
// merge runs (MergeForwardHold). Once a new head lands it tells that worker so
// (MergeForwardLanded). Where the merger is asked for a head the agent of the implementation step
// was asked to merge forward, it tells that agent that the merge is no longer its work
// (MergeForwardWithdrawn).
//
// Role is the recipient, and Step the message (mergeForwardRoles says which role each step goes
// to). Head is the head that conflicted, Landed the head the merge left ("" before it lands), Base
// the base branch (empty where the record holds none), Phase the phase the issue stays in,
// PullRequest the pull request's number, and Why the first conflict reason that held. Checks
// names required checks with no pass on the head for ConflictCheckNotGreen, and none otherwise.
//
// SentLaunch is carried by an ask the workflow sent again at a launch of the asked role's claim
// (workflow's askAgain): that launch. An ask queued at a reopen carries the launch after the
// one the record's ask was last told (workflow's askAtReopen). The daemon ends the row undelivered
// rather than telling a launch below SentLaunch (the daemon's mergeForwardMessage and
// heldMessage.sentLaunch). When a delivered row still belongs to the record's ask, the record
// keeps the latest of SentLaunch, the launch the row reached, and the launch the record's ask was
// last told (workflow's MergeForwardAskEnded). If the listener names no holder, the delivery is
// credited to the launch the daemon read before the publish. Every other row carries none.
// A release before the key refuses a row that carries it
// (DecodeOutboxPayload, DisallowUnknownFields), so its rollback takes the key off such rows first,
// leaving a plain ask (docs/kubernetes.md, "Rolling back the release that holds every worker while
// a merge forward is owed").
//
// It is a row of its own kind rather than a RoleMessage, because a RoleMessage ends undelivered on
// a released claim, and a released agent of the implementation step must still be woken for the
// merge; its executor follows the merge-queue removal's (MergeQueueRemoval).
type MergeForwardMessage struct {
	Role        claim.Role       `json:"role"`
	Step        MergeForwardStep `json:"step"`
	Head        string           `json:"head"`
	Landed      string           `json:"landed,omitempty"`
	Base        string           `json:"base"`
	Phase       phase.Phase      `json:"phase"`
	Repo        string           `json:"repo,omitempty"`
	PullRequest int              `json:"pullRequest"`
	Why         ConflictWhy      `json:"why,omitempty"`
	Checks      []string         `json:"checks,omitempty"`
	SentLaunch  uint64           `json:"sentLaunch,omitempty"`
	// Claim is the claim the message is for, the agent that works Role's step when the workflow
	// writes it, where it is not Role's own token (SuperviseClaimNamed). A row that names none, a
	// row a release before wrote among them, is for Role's own token (ClaimOrOwn). A release before
	// this field refuses a row that carries it (DisallowUnknownFields).
	Claim claim.Token `json:"claim,omitempty"`
}

func (MergeForwardMessage) OutboxKind() OutboxKind { return OutboxKindMergeForward }

func (p MergeForwardMessage) RepoOf(issueRepo string) string { return repoOrIssues(p.Repo, issueRepo) }

// knownConflictWhy refuses reasons no reader's prompt defines.
func knownConflictWhy(why ConflictWhy) bool {
	switch why {
	case ConflictMergeNext, ConflictRulesUnread, ConflictRequiresCurrent, ConflictCheckNotGreen:
		return true
	}
	return false
}

// Kind is the kind on the list of the message of p's step: merge-forward-ask, -hold, -landed,
// -review or -withdrawn.
func (p MergeForwardMessage) Kind() texts.Kind {
	switch p.Step {
	case MergeForwardAsk:
		return texts.MergeForwardAsk
	case MergeForwardHold:
		return texts.MergeForwardHold
	case MergeForwardLanded:
		return texts.MergeForwardLanded
	case MergeForwardReview:
		return texts.MergeForwardReview
	case MergeForwardWithdrawn:
		return texts.MergeForwardWithdrawn
	}
	return ""
}

// Record uses the current pull request to retain the asked agent's own-step assignment and
// task branch. Standing merge, workspace and review instructions belong to the role prompts.
func (p MergeForwardMessage) Record(issue string, pr PullRequest) any {
	head := texts.RoleHead{Kind: p.Kind(), Issue: issue}
	pull := texts.PullRequestRef(pr.Repo, p.PullRequest)
	switch p.Step {
	case MergeForwardAsk:
		ask := texts.MergeForwardAskRecord{RoleHead: head, PullRequest: pull, Head: p.Head, ConflictsWith: p.Base, HeadConflictsWithBase: true,
			ConflictReads: texts.ConflictReadsConfirmed, Phase: p.Phase, Why: string(p.Why), PushTo: claim.IssueBranch(issue),
			Checks: p.Checks}
		if pr.Branch != "" {
			ask.PushTo = pr.Branch
		}
		if pr.MergeForward != nil && pr.MergeForward.Own && pr.MergeForward.Phase == p.Phase {
			ask.OwnAssignment = true
		}
		return ask
	case MergeForwardHold:
		asked := claim.RoleImplementer
		if pr.MergeForward != nil {
			asked = pr.MergeForward.Asked()
		}
		hold := texts.MergeForwardHoldRecord{RoleHead: head, PullRequest: pull, Head: p.Head, ConflictsWith: p.Base, Phase: p.Phase, Why: string(p.Why),
			Asked: asked, Checks: p.Checks}
		if p.Role == claim.RoleReviewer {
			hold.Workspace, hold.Relaunch = texts.HoldWorkspaceShared, texts.HoldRelaunchAtNewHead
		}
		return hold
	case MergeForwardLanded:
		return texts.MergeForwardLandedRecord{RoleHead: head, PullRequest: pull, Head: p.Head, Landed: p.Landed, ConflictsWith: p.Base, Phase: p.Phase}
	case MergeForwardWithdrawn:
		return texts.MergeForwardWithdrawnRecord{RoleHead: head, PullRequest: pull, Head: p.Head, ConflictsWith: p.Base, Phase: p.Phase}
	}
	return texts.MergeForwardReviewRecord{RoleHead: head, PullRequest: pull, Head: p.Head, Landed: p.Landed, ConflictsWith: p.Base, Phase: p.Phase,
		ReviewAsked: texts.MergeForwardReviewAsked}
}

// Tells is the worker of the phase a review names that the reviewer tells what it decided beside
// the architect, as the reviewer's prompt has it: the role phase.RoleFor gives that phase, the
// planner, the tester, the implementer in retro or the merger, and "" where that is the
// architect, in accepting, or the reviewer itself. It is "" for every other step, which tells
// nobody.
func (p MergeForwardMessage) Tells() claim.Role {
	if p.Step != MergeForwardReview {
		return ""
	}
	if worker := phase.RoleFor(p.Phase); worker != claim.RoleArchitect && worker != p.Role {
		return worker
	}
	return ""
}

// PullRequestLinkRead is the daemon's read of a pull request that the row's issue links in Dispatch
// (PullRequestLink): Repo and Number name it, in its own repository, which need not be the issue's.
// A link whose pull request the record holds no row of is a link whose read is still owed, and the
// read is what records it, or what refuses the link (LinkRefusal). It is a durable row rather than
// a read held in memory for the reason MergeQueueRead is: a restart between the link and its read
// loses nothing. The daemon's outbox runs it on the role-message lane (LaneRoleMessage).
//
// Cleared marks the read a clear of the issue's generation queues (workflow's rereadLinks), which
// records the pull request only where GitHub shows it open (dispatch://INFRA-5910 D3): a merge or a
// close the clear deleted is the earlier run's, and does not come back. Every other read, a new
// link's, a link change's, a refused link's again or an event's of a pull request the record holds
// no row of, carries none and records what GitHub shows, save a read of a link marked read with
// nothing recorded (PullRequestLink.ClearedRead), which records nothing of a pull request GitHub
// shows merged or closed either, and a read of a pull request GitHub merged or closed before the
// issue's run began, which records nothing of it (D6). The executor carries it onto the read's fact
// (intake.PullRequestLinkReadDone.Cleared). It is left out where false, so a read that is not a
// clear's is written as before. No earlier release decodes the kind at all, and the way back of
// 20261204192929 deletes every row of it, so the key needs no way back of its own.
type PullRequestLinkRead struct {
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Cleared bool   `json:"cleared,omitempty"`
}

func (PullRequestLinkRead) OutboxKind() OutboxKind { return OutboxKindPullRequestLinkRead }

// PullRequestBranchRead is the daemon's read from GitHub, in the row's issue's repository and with
// the implement App, of the open pull requests on each branch a task of the issue holds there
// (Branches), as the per-issue read lists a task's branch (dispatch://INFRA-5910 D5). The workflow
// queues it where Number of Repo, the last open pull request of the issue's set that held its close
// (a link that holds it, or a task's own pull request), closed without a merge at the issue's
// generation Generation, and decides nothing of that close in that transaction. It is a durable row
// for the reason MergeQueueRead is: a restart between the close and the read loses nothing.
type PullRequestBranchRead struct {
	// Generation is the issue's generation at the close: the fact of a read queued at another
	// generation decides nothing.
	Generation uint64 `json:"generation"`
	// Repo and Number name the pull request that closed, in its own repository, which need not be
	// the issue's: a linked pull request is of the set too.
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	// Branches is each branch a task of the issue holds in the issue's repository
	// (StoredPlan.HoldsBranch), in name order: the issue's own branch for an issue with no plan
	// rows.
	Branches []string `json:"branches"`
}

func (PullRequestBranchRead) OutboxKind() OutboxKind { return OutboxKindPullRequestBranchRead }

// retryBackoffDoublings is how many times a row's backoff doubles before it stops at
// RetryBackoffMost.
const retryBackoffDoublings = 6

// RetryBackoffMost is the longest a row waits to run again after a failed run: the backoff's cap.
const RetryBackoffMost = time.Second << retryBackoffDoublings

// RetryBackoff is how long a row waits to run again after a failed run, given its attempts before
// that run (the count RetryOutbox raises): one second, doubled at each attempt, at most
// RetryBackoffMost. The daemon's outbox sets a retried row's next run by it.
func RetryBackoff(attempts int) time.Duration {
	return time.Second << min(max(attempts, 0), retryBackoffDoublings)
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
		value := Notice{}
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		payload = value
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
	case OutboxKindMergeForward:
		value := MergeForwardMessage{}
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

// validateOutboxPayload refuses a payload no row may carry. issue is the row's key
// (OutboxRow.Issue), which a `pause_stop` row's own Issue is read against.
func validateOutboxPayload(issue string, payload OutboxPayload) error {
	switch value := payload.(type) {
	case StatusWrite:
		// A row whose kind is not one of StatusRowKinds can never be queued, and one stored by an
		// older release is given its kind by migration 20261102003600 before this release reads
		// it: so a kind the outbox has no rule for is a kind somebody added to StatusRowKinds
		// and nowhere else, which fails here rather than reaching the outbox to be judged by
		// another kind's rule.
		if !slices.Contains(StatusRowKinds, value.Kind) {
			return fmt.Errorf("outbox status write has unknown kind %q", value.Kind)
		}
		if value.Status == "" {
			return fmt.Errorf("outbox status write has empty status")
		}
		// A reason is posted on the issue before the status lands: a done write's, and an ordinary
		// move's that nothing else on Dispatch explains (workflow's moveReason: a worker's backward
		// move). A hand-over, a re-assertion or a person's handover repeats or carries out a move
		// whose cause is already on the issue, so it posts none.
		if value.Reason != "" && value.Status != "done" && value.Kind != OrdinaryStatusRow {
			return fmt.Errorf("a %s status write to %s carries a reason; only a done write or the workflow's own move does", value.Kind, value.Status)
		}
	case MessagePost:
		// Each is a refusal Dispatch would make of the upload on every run, or a link that would
		// name no document, so the row is refused before it is queued.
		if artifact := value.Artifact; artifact != nil {
			if !artifactSlug.MatchString(artifact.Name) {
				return fmt.Errorf("a message's artifact is named %q, which is no Dispatch slug: runs of lowercase ASCII letters and digits, each two joined by one dash", artifact.Name)
			}
			if strings.TrimSpace(artifact.Content) == "" {
				return fmt.Errorf("a message's artifact %s holds no content", artifact.Name)
			}
			if len(artifact.Content) > MaxMessageArtifactBytes {
				return fmt.Errorf("a message's artifact %s holds %d bytes, more than the %d of one Dispatch document", artifact.Name, len(artifact.Content), MaxMessageArtifactBytes)
			}
		}
		// The role is how the message is found again (Store.NameUndeliveredHookPrompt), and a
		// message that names no prompt names nothing.
		if prompts := value.HookPrompts; prompts != nil {
			if prompts.Role == "" || len(prompts.Paragraphs) == 0 || value.Artifact != nil {
				return fmt.Errorf("a message of undelivered hook prompts requires its role and at least one prompt, and carries no artifact")
			}
		}
	case GateSeed, LingerClose, IssueBranch, CheckBound, ClaimRelease, DesignNewsReconcile:
	case TaskBranch:
		if value.Task == "" {
			return fmt.Errorf("a task's branch row requires the task it makes the branch of")
		}
	case PendingBasisSeed:
		if !value.Step.Valid() || value.ArtifactID == "" || value.BasisArtifactID == "" || value.BasisVersion <= 0 || value.Ask == "" || value.Generation == 0 || value.RegisteredAt.IsZero() {
			return fmt.Errorf("a pending-basis seed names the root's step and document, the ancestor's document and the version its request asks approval of, the request, the generation that registered the step and when it registered")
		}
	case ReparentSeed:
		if value.Parent == "" || value.Tree == "" || value.Ran == "" {
			return fmt.Errorf("a re-parent seed names the root's new parent, the live tree that parent is in and why the root stays a tree of its own")
		}
	case CloseRead:
		if value.Generation == 0 {
			return fmt.Errorf("a read of the checks names the generation it was queued for")
		}
	case CloseWaitPublish:
		if value.Generation == 0 {
			return fmt.Errorf("a publish of the close's wait names the generation whose wait it writes")
		}
	case MergeRead:
		return validMergeRead(issue, value)
	case IssueSuspend:
		if value.Tree == "" || value.Generation == 0 || value.TreeGeneration == 0 {
			return fmt.Errorf("issue suspension requires its tree and both workflow generations")
		}
	case IssueWorkspaceCheck:
		if value.Tree == "" || value.Generation == 0 || value.TreeGeneration == 0 || (value.Role == "") != value.Launcher {
			return fmt.Errorf("a release's workspace check requires its tree, both workflow generations and the role whose shim reads the workspace, and names no role where the pod's launcher reads it")
		}
		if value.Launcher && len(value.CloseRoles) > 0 {
			return fmt.Errorf("a workspace check the pod's launcher reads stops no role, so it names no close roles")
		}
		if value.Close && !value.Launcher {
			return fmt.Errorf("a close's workspace check that stops no role is read by the pod's launcher")
		}
		if value.Launcher && value.Claim != "" {
			return fmt.Errorf("a workspace check the pod's launcher reads is read by no claim's shim, so it names no claim")
		}
		if err := namedClaim(value.Claim, issue); err != nil {
			return err
		}
	case IssueRelease:
		if value.Tree == "" || value.Generation == 0 || value.TreeGeneration == 0 {
			return fmt.Errorf("an issue release requires its tree and both workflow generations")
		}
	case WorkspaceRemove:
		if value.Linger == 0 {
			return fmt.Errorf("workspace removal requires the root generation of its linger")
		}
	case Notice:
		if !texts.IsNotice(value.Kind) {
			return fmt.Errorf("a notice of kind %q, which is no notice kind on the list", value.Kind)
		}
		if texts.IsControllerNotice(value.Kind) {
			return fmt.Errorf("a %s notice is the controller's alone, so it goes in a controller notice and never to an architect", value.Kind)
		}
		if value.Claim != "" && value.Kind != texts.WorkerBackgroundStalled {
			return fmt.Errorf("a %s notice names a claim; only the controller's provider-errors notice does, which speaks for one claim of its role", value.Kind)
		}
		if (value.Kind == texts.CatchUp) != (value.CatchUp != nil) {
			return fmt.Errorf("a %s notice carries a catch-up only when it is one", value.Kind)
		}
		decision, spec := SpecDecision(value.Kind)
		if !spec && !basisNoticeKind(value.Kind) && (value.Actor != "" || value.Ref != "") {
			return fmt.Errorf("a %s notice carries an actor or a ref; only a spec decision's does, and a basis notice's", value.Kind)
		}
		// A person's changes request on an ancestor's document is no spec decision, and its notice
		// carries the review as a design-changes-requested notice does, since the outbox asks both
		// again (changesRequestKind).
		if carriesReview(value) && !designReview(decision) && !changesRequestKind(value.Kind) {
			return fmt.Errorf("a %s notice carries a review's mark or document; "+
				"only a design-approved or design-changes-requested notice does, and a basis-changes-requested one", value.Kind)
		}
		if value.Decision != "" || value.Root != "" {
			return fmt.Errorf("a %s notice carries a decision or a root; only a parked-decision controller notice does", value.Kind)
		}
		if catchUp := value.CatchUp; catchUp != nil && catchUp.Kept != nil {
			if err := catchUp.Kept.validate(); err != nil {
				return err
			}
		}
		if value.Update != nil {
			return fmt.Errorf("a %s notice carries an update round; only the controller's update-stalled notice does", value.Kind)
		}
		if value.Pause != nil {
			return fmt.Errorf("a %s notice carries a project pause; only the controller's project-paused and project-resumed notices do", value.Kind)
		}
		if value.Slots != nil {
			return fmt.Errorf("a %s notice carries a slots reading; only the controller's tick notice does", value.Kind)
		}
		if (value.OwnerStep != nil) != (value.Kind == OwnerStepNotice) {
			return fmt.Errorf("a %s notice carries the run of an owner's step only when it is an owner-step, and an owner-step names the run it tells", value.Kind)
		}
		if (value.Kind == VolumeNearFullNotice) != (value.Volume != nil) {
			return fmt.Errorf("a %s notice carries a volume sweep only when it is one", value.Kind)
		}
		if volume := value.Volume; volume != nil && (volume.PodUID == "" || volume.Trimmer == "" || volume.Episode <= 0) {
			return fmt.Errorf("a volume-near-full notice requires the pod it is of, the trimmer that swept it and the episode it was in")
		}
		if err := validateNoticeFailure(value.Kind, value.Failure); err != nil {
			return err
		}
		if err := validateNoticeEscalation(value.Kind, value.Reason, value.Escalation); err != nil {
			return err
		}
		if err := validateNoticeGiveUps(value.Kind, value.Role, value.Count, value.GiveUps); err != nil {
			return err
		}
		if err := validateNoticeStopper(value.Kind, value.StoppedBy); err != nil {
			return err
		}
	case ControllerNotice:
		if _, classed := ControllerNoticeClass(value.Kind); !classed {
			return fmt.Errorf("unknown controller notice kind %q: it has no class (wake, escalation or alert) in the controller notice table", value.Kind)
		}
		if value.Claim != "" && value.Kind != ProviderErrorsNotice {
			return fmt.Errorf("a %s controller notice names a claim; only a provider-errors notice speaks for one claim of its role", value.Kind)
		}
		if err := namedClaim(value.Claim, issue); err != nil {
			return err
		}
		if value.Kind == ParkedDecisionNotice {
			if !validDecisionKind(value.Decision) || value.Root == "" || value.Ref == "" || !PersonActor(value.Actor) {
				return fmt.Errorf("a parked-decision notice needs a known decision, its tree's root, the decision's Dispatch reference and the person who made it")
			}
		} else if value.Decision != "" || value.Actor != "" || value.Ref != "" || value.Root != "" {
			return fmt.Errorf("a %s controller notice carries a decision, an actor, a ref or a root; only a parked-decision does", value.Kind)
		}
		if carriesReview(Notice(value)) && (value.Kind != ParkedDecisionNotice || !designReview(value.Decision)) {
			return fmt.Errorf("a %s controller notice carries a review's mark or document; only a "+
				"parked-decision notice relaying a design approval or changes request does",
				value.Kind)
		}
		if (value.Kind == UpdateStalledNotice) != (value.Update != nil) {
			return fmt.Errorf("a %s notice carries an update round only when it is one", value.Kind)
		}
		if update := value.Update; update != nil && (update.Round == "" || len(update.Waiting) == 0) {
			return fmt.Errorf("an update-stalled notice requires its round and the claims it waits on")
		}
		if value.Kind != TickNotice && len(value.Held) > 0 {
			return fmt.Errorf("a %s notice carries held issues only when it is a tick", value.Kind)
		}
		if value.Kind != TickNotice && value.Slots != nil {
			return fmt.Errorf("a %s notice carries a slots reading only when it is a tick", value.Kind)
		}
		pauseKind := value.Kind == ProjectPausedNotice || value.Kind == ProjectResumedNotice
		if pauseKind != (value.Pause != nil) {
			return fmt.Errorf("a %s notice carries a project pause only when it is a project-paused or a project-resumed notice", value.Kind)
		}
		if pause := value.Pause; pause != nil {
			if value.Reason != "" {
				return fmt.Errorf("a %s notice carries its reason in its pause, not beside it", value.Kind)
			}
			if err := validateProjectPause(*pause, value.Kind); err != nil {
				return err
			}
		}
		if value.Volume != nil {
			return fmt.Errorf("a %s controller notice carries a volume sweep; a filling issue pod's volume is its own architect's to read", value.Kind)
		}
		if err := validateNoticeFailure(value.Kind, value.Failure); err != nil {
			return err
		}
		if err := validateNoticeEscalation(value.Kind, value.Reason, value.Escalation); err != nil {
			return err
		}
		if err := validateNoticeStopper(value.Kind, value.StoppedBy); err != nil {
			return err
		}
		if value.Kind == ArchitectStalledNotice {
			switch ArchitectStallArm(value.Arm) {
			case ArchitectTookNothing, ArchitectClaimUnreachable, ArchitectSlowBeforeGate:
			case "":
				if value.Reason == "" {
					return fmt.Errorf("an architect-stalled notice names the arm that read it, as a row an older daemon queued names it in its reason")
				}
			default:
				return fmt.Errorf("an architect-stalled notice names the arm %q, which is no arm of the wake", value.Arm)
			}
		}
		if err := validateNoticeGiveUps(value.Kind, value.Role, value.Count, value.GiveUps); err != nil {
			return err
		}
	case SuperviseRequest:
		if !validSuperviseOp(value.Op) {
			return fmt.Errorf("unknown supervise operation %q", value.Op)
		}
		if err := namedClaim(value.Claim, value.ClaimIssue(issue)); err != nil {
			return err
		}
		if value.Op == "start" && value.Tree == "" {
			return fmt.Errorf("supervise start requires tree")
		}
		if value.Op == "start" && value.Role == "" {
			return fmt.Errorf("supervise start requires role")
		}
		if value.Branch != "" {
			key, slug, ok := claim.BranchTask(value.Branch)
			if value.Op != "start" || (value.Task == "" && !value.News) || !ok || slug == "" || key != issue {
				return fmt.Errorf("a supervise %s on %s names branch %q; only a start of a task or a start for news can name a task branch of its own issue", value.Op, issue, value.Branch)
			}
		}
		if (value.Op == "tree_close") != (value.Linger != 0) {
			return fmt.Errorf("a tree close, and only a tree close, names the root generation of its linger")
		}
		if value.Op == "retire_task" && (value.Role == "" || value.Phase == "" || value.Task != "" || value.NeedsSlot) {
			return fmt.Errorf("a supervise retire_task names the role and the phase whose task it retires, and carries no task")
		}
		if value.ResumeTask && (value.Op != "start" || value.Task == "" || value.Phase == "") {
			return fmt.Errorf("a supervise resume task requires a start with a task and a phase")
		}
		if value.ResendEntry && (value.Op != "start" || value.Task == "" || value.Phase == "") {
			return fmt.Errorf("a supervise start that resends the entry its role's row names requires a start with a task and a phase")
		}
		if value.NeedsSlot && (value.Op != "start" || value.Task == "" || value.Phase == "") {
			return fmt.Errorf("a supervise start held for an admission slot requires a start with a task and a phase")
		}
		if value.Relaunch && (value.Op != "start" || value.Task != "" || value.Phase == "" || value.NeedsSlot) {
			return fmt.Errorf("the relaunch half of a start carries a phase and no task, and waits for no slot")
		}
		if value.Op == "retire_look" && (!worksCheck(value.Role) || value.CheckLook <= 0 || value.CheckOpenedAt.IsZero() || value.Phase != "" || value.Task != "") {
			return fmt.Errorf("a supervise retire_look names the implementer or the tester, the look and the time its check opened, and carries no phase and no task")
		}
		if value.CheckLook != 0 && (value.CheckLook < 0 || (value.Op != "start" && value.Op != "retire_look") || !worksCheck(value.Role) || value.Phase != "") {
			return fmt.Errorf("a supervise check look names a start of the implementer or the tester with no phase, or the retire_look of such a look; no other request carries one")
		}
		if value.LookID != "" && (value.Op != "start" || value.CheckLook == 0) {
			return fmt.Errorf("a supervise %s names a look id; only the start of a look names one", value.Op)
		}
		if value.LookReissue && value.LookID == "" {
			return fmt.Errorf("a supervise %s marks the new task of an open look and names no look id; only a start that names the look id is marked so", value.Op)
		}
		if value.Reported && value.Op != "retire_look" {
			return fmt.Errorf("a supervise %s says the look was reported; only a retire_look says it", value.Op)
		}
		if value.RetroRun != 0 && (value.Op != "start" || !claim.IsRole(value.Role) || value.Phase != "" || value.Entry != 0 ||
			value.CheckLook != 0 || value.News || value.NeedsSlot || value.RetroWake) {
			return fmt.Errorf("a supervise retro run names a start of a role of the issue with no phase, no entry and no look, for neither news nor a slot nor a wake of the root architect")
		}
		if value.RetroWake && (value.Op != "start" || value.Role != claim.RoleArchitect || value.WakeKind == "" || value.Phase != "" ||
			value.Entry != 0 || value.CheckLook != 0 || value.News || value.NeedsSlot) {
			return fmt.Errorf("a supervise retro wake names a start of the architect with a wake kind and no phase, no entry, no look and no retro run, for neither news nor a slot")
		}
		if value.Awaiting != nil && (value.Op != "start" || value.Role != claim.RoleArchitect || value.Task != "" || value.Phase != "" || value.Kept != nil) {
			return fmt.Errorf("a supervise start that carries an answered wait is an architect's start with no task, no phase and no kept decisions")
		}
		if value.News && (value.Op != "start" || value.Task != "" || value.Entry != 0 || value.RuleResume || value.CheckLook != 0 ||
			(value.Phase == "") != (value.Role == claim.RoleArchitect)) {
			return fmt.Errorf("a supervise start for news alone carries no task and no entry, and names the phase of the holder it tells, or none for an architect")
		}
		if value.ReleaseResume && (value.Op != "start" || value.Phase != "" || value.Entry != 0 || value.CheckLook != 0 || value.News) {
			return fmt.Errorf("a supervise release resume names a start with no phase, no entry, no look and no news")
		}
		if value.Kept != nil {
			if value.Op != "start" || value.Task == "" {
				return fmt.Errorf("only a supervise start with a task names the decisions it kept")
			}
			if err := value.Kept.validate(); err != nil {
				return err
			}
		}
		if value.Op == "pause_stop" && (value.Pause <= 0 || !claim.IsRole(value.Role)) {
			return fmt.Errorf("a pause's stop names its pause and the role it stops; it names pause %d and role %q", value.Pause, value.Role)
		}
		if value.Issue != "" && (value.Op != "pause_stop" || !claim.IsIssueKey(value.Issue) || claim.IsIssueKey(issue)) {
			return fmt.Errorf("a supervise %s names the issue %q on a row keyed by %q; only a pause's stop keyed by its project names its claim's issue, and that is an issue key",
				value.Op, value.Issue, issue)
		}
		if value.Op == "pause_stop" && value.Issue == "" && !claim.IsIssueKey(issue) {
			return fmt.Errorf("a pause's stop keyed by %q, which is no issue key, names the issue of the claim it stops", issue)
		}
		if value.Pause < 0 || (value.Pause != 0 && value.Op != "pause_stop" && value.Op != "start") {
			return fmt.Errorf("a supervise %s names pause %d; only a pause's stop and a start name one", value.Op, value.Pause)
		}
		if value.WakeKind != "" && (value.Op != "start" || !validWakeKind(value.WakeKind)) {
			return fmt.Errorf("a supervise %s names the wake kind %q; only a start names one, and it is one of the pods wake kinds", value.Op, value.WakeKind)
		}
		if value.WakeKind == pods.WakePause && value.Pause == 0 {
			return fmt.Errorf("a start for a %s wake names the pause that owed it", value.WakeKind)
		}
		if value.WakeDetail != "" && value.WakeKind == "" {
			return fmt.Errorf("a supervise %s names a wake detail and no wake kind; only a wake's start names one", value.Op)
		}
		if value.TurnStart != nil && value.Op != "suspend" {
			return fmt.Errorf("a supervise %s names a turn start; only a left pod's close's suspend names one", value.Op)
		}
		if at := value.StartAt; at != nil && (value.Op != "start" || at.Bookmark == "" || at.Base == "") {
			return fmt.Errorf("a supervise %s names where the working copy starts, and only a start names it, with the bookmark and the base", value.Op)
		}
		if value.AfterSignOff && !signOffStart(value) {
			return fmt.Errorf("a supervise %s of the %s in phase %q is marked as the merger's start after the owner's sign-off; only a start of the merger in merging that carries a task and its entry, or a pause's start of that merger with no phase, no entry and no task, is marked so",
				value.Op, value.Role, value.Phase)
		}
	case RoleMessage:
		if value.Role == "" {
			return fmt.Errorf("role message requires role")
		}
		if value.Kind == "" {
			// A row a daemon before the list queued: its body is the whole of what it tells, and
			// a conflict notice's also carries the delivery its row is fenced by.
			if value.Body == "" {
				return fmt.Errorf("role message requires body")
			}
			if value.Urgency != "" || len(value.Fields) > 0 {
				return fmt.Errorf("a role message of no kind carries its body alone, with no urgency and no fields; a conflict notice's also carries its conflict delivery")
			}
			if value.Conflict != nil {
				return validConflictDelivery(value.Role, *value.Conflict)
			}
			break
		}
		if !texts.IsRoleMessage(value.Kind) {
			return fmt.Errorf("a role message of kind %q, which is no role-message kind on the list", value.Kind)
		}
		if value.Body != "" {
			return fmt.Errorf("a %s role message carries its record's fields and no body", value.Kind)
		}
		if value.Urgency != texts.Low && value.Urgency != texts.Med {
			return fmt.Errorf("a %s role message carries the urgency its builder decided, low or med; it carries %q", value.Kind, value.Urgency)
		}
		if _, err := value.Record(); err != nil {
			return err
		}
		if c := value.Conflict; c != nil {
			if value.Kind != texts.ConflictNotice {
				return fmt.Errorf("a %s role message carries no conflict delivery, which is the conflict notice's alone", value.Kind)
			}
			return validConflictDelivery(value.Role, *c)
		}
	case GatedStepsPublish:
		if value.Project == "" {
			return fmt.Errorf("a gated-steps publish requires the project whose row it writes")
		}
		for _, step := range value.Steps {
			if !step.Valid() {
				return fmt.Errorf("a gated-steps publish names %q, which is no design-gate step", step)
			}
		}
	case ProjectControllerPublish:
		if !claim.IsProjectKey(issue) {
			return fmt.Errorf("a project controller publication requires a bare project key, got %q", issue)
		}
	// Dispatch refuses each of these as 400 INVALID_ISSUE, which the executor's rule retries
	// rather than ends, so a row carrying one would be sent for as long as the issue lives:
	// the enqueue is where such a set stops.
	case DesignGatesPublish:
		if value.Issue == "" {
			return fmt.Errorf("a design-gates publish requires the issue whose gates it writes")
		}
		named := make(map[DesignStep]bool, len(value.Gates))
		for _, gate := range value.Gates {
			if !gate.Step.Valid() {
				return fmt.Errorf("a design-gates publish names %q, which is no design-gate step", gate.Step)
			}
			if gate.ArtifactID == "" {
				return fmt.Errorf("a design-gates publish names no document for the %s step", gate.Step)
			}
			if named[gate.Step] {
				return fmt.Errorf("a design-gates publish names the %s step twice", gate.Step)
			}
			named[gate.Step] = true
		}
	case RoleHoldersPublish:
		if value.Issue == "" {
			return fmt.Errorf("a role-holders publish requires the issue whose role sessions it writes")
		}
	// A state row's message is what Dispatch writes its observations from, so each state row, the
	// claim writes' among them, is checked here by the checks package stateevent holds for its kind
	// (Change.Validate, Admission.Validate, Boot.Validate): checks of the row's own fields, not of
	// the whole message.
	case StateChange:
		if err := stateevent.Change(value).Validate(); err != nil {
			return err
		}
	case StateAdmission:
		if err := stateevent.Admission(value).Validate(); err != nil {
			return err
		}
	case StateBoot:
		if err := stateevent.Boot(value).Validate(); err != nil {
			return err
		}
	case CheckWakeDue:
		if value.Look <= 0 {
			return fmt.Errorf("check wake requires the look it was named at")
		}
		if value.Reason == "" {
			return fmt.Errorf("check wake requires the reason it wakes the check")
		}
	case CheckLook:
		if value.Look <= 0 {
			return fmt.Errorf("check look bound requires the look it bounds")
		}
	case RetroBound:
		if value.Generation == 0 {
			return fmt.Errorf("retro bound requires the run it bounds")
		}
	case PhaseEnded:
		if !claim.IsRole(value.Role) || value.Role == claim.RoleArchitect {
			return fmt.Errorf("a phase-ended message goes to the worker whose phase ended, never to an architect, which its awaiting-children notice tells; %q is neither", value.Role)
		}
		if err := namedClaim(value.Claim, issue); err != nil {
			return err
		}
		if value.From == "" || value.From == phase.AwaitingChildren || value.To != phase.AwaitingChildren {
			return fmt.Errorf("a phase-ended message names the phase that ended and awaiting_children, the phase the parent waits in; it names %q and %q", value.From, value.To)
		}
		if value.Reason == "" {
			return fmt.Errorf("a phase-ended message carries what the held start was for")
		}
		if len(value.Children) > 0 && value.Project == "" {
			return fmt.Errorf("a phase-ended message that names open children names the Dispatch project of the parent, for the command that lists them")
		}
		if dropped := value.MergeForward; dropped != nil && (dropped.Head == "" || dropped.Base == "") {
			return fmt.Errorf("a phase-ended message that names a dropped merge forward names its head and its base; it names head %q and base %q", dropped.Head, dropped.Base)
		}
		// The role is one a merge forward's ask goes to (MergeForwardReaches on MergeForwardAsk),
		// the role asked (MergeForward.Asked), which awaitChildren writes on every dropped merge
		// forward (DroppedMergeForward.Role): a row with another role, or none, would address its
		// message to no role that was asked.
		if dropped := value.MergeForward; dropped != nil && !MergeForwardReaches(MergeForwardAsk, dropped.Role) {
			return fmt.Errorf("a phase-ended message that names a dropped merge forward names the role it was asked of, the implementer, the merger or a role the deployment or the plan defines; it names %q", dropped.Role)
		}
	case HookPrompt:
		if value.Hook == "" {
			return fmt.Errorf("a hook prompt carries the name of the hook that fired it")
		}
		if !claim.IsRole(value.Role) || value.Role == claim.RoleArchitect {
			return fmt.Errorf("a hook prompt goes to a phase worker of the issue, never to an architect, whose own wake the daemon writes as a notice; %q is neither", value.Role)
		}
		if err := namedClaim(value.Claim, issue); err != nil {
			return err
		}
		// A move back is one by the order of the issue's task (workflow's Walk.MovesBack), which need
		// not be today's, so the pair is any pair the daemon counts (phase.MovePairs): two different
		// workflow phases, or step-step.
		if !phase.IsMovePair(value.From, value.To) {
			return fmt.Errorf("a hook prompt names the move back that fired it; %q to %q is no move back", value.From, value.To)
		}
		if value.Count <= 0 {
			return fmt.Errorf("a hook prompt counts the move that fired it, so its count is one or more; it is %d", value.Count)
		}
		if value.Prompt == "" {
			return fmt.Errorf("a hook prompt carries the hook's own words, which the daemon puts in front of the role")
		}
	case CapPrompt:
		if !claim.IsRole(value.Role) || value.Role == claim.RoleArchitect {
			return fmt.Errorf("the review round cap's prompt goes to an agent of a task's step, never to an architect, whose word is the pr-blocked notice; %q is neither", value.Role)
		}
		// The claim is one of the row's own issue (claim.Token.Cut), whose role topic the prompt
		// is published to.
		if of, _, ok := value.Claim.Cut(); !ok || !strings.HasSuffix(of, "-"+strings.ToLower(issue)) {
			return fmt.Errorf("the review round cap's prompt to the %s names the claim of an agent of %s; it names %q", value.Role, issue, value.Claim)
		}
		if value.Body == "" && (value.Issue != issue || value.Task == "" || value.Cap < 1 || value.Counted < value.Cap || len(value.Agents) == 0) {
			return fmt.Errorf("the review round cap's prompt carries its issue, task, cap, counted rounds and agents, or the words an earlier release queued")
		}
	case UpdateAsk:
		if !claim.IsRole(value.Role) {
			return fmt.Errorf("an update ask goes to a role whose process runs in the issue's pod, the architect among them; %q is no role", value.Role)
		}
		if err := namedClaim(value.Claim, issue); err != nil {
			return err
		}
		if value.Round == "" {
			return fmt.Errorf("an update ask names the round it asks for")
		}
		facts := !value.EndsAt.IsZero() || len(value.Images) > 0 || len(value.Settings) > 0 || value.Reasons != "" || value.BreaksPod ||
			value.BuiltFrom != "" || value.Repository != ""
		if value.Text == "" && value.EndsAt.IsZero() {
			return fmt.Errorf("an update ask names the moment its round ends, as a row an older daemon queued carries the text the sweep built for its round")
		}
		if value.Text != "" && facts {
			return fmt.Errorf("an update ask carries its round's facts or, in a row an older daemon queued, the text the sweep built, and never both")
		}
	case MergeQueueRead:
		if value.Number < 1 || value.Head == "" {
			return fmt.Errorf("a merge-queue read names the pull request it reads and the head that left the queue; it names #%d at %q", value.Number, value.Head)
		}
	case MergeQueueRemoval:
		if value.Number < 1 || value.Head == "" {
			return fmt.Errorf("a merge-queue removal names the pull request that left the queue and the head it left at; it names #%d at %q", value.Number, value.Head)
		}
	case ConflictConfirm:
		if value.Number < 1 || value.Head == "" {
			return fmt.Errorf("a conflict confirm names the pull request it reads again and the head the first read found conflicting; it names #%d at %q", value.Number, value.Head)
		}
		if value.FirstReadAt.IsZero() {
			return fmt.Errorf("a conflict confirm names when the first read it reads again was made; its read of #%d at %q names no time", value.Number, value.Head)
		}
	case ForwardMergeRead:
		if value.ID == "" || value.Number < 1 || value.Generation == 0 || value.Head == "" {
			return fmt.Errorf("a forward-merge read names its identity, generation, pull request and new head; it names %q, %d, #%d at %q",
				value.ID, value.Generation, value.Number, value.Head)
		}
	case MergeForwardMessage:
		if _, known := mergeForwardRoles[value.Step]; !known {
			return fmt.Errorf("a merge-forward message is an ask, a hold, a landed or a review, or a withdrawal; %q is none of them", value.Step)
		}
		if !MergeForwardReaches(value.Step, value.Role) {
			return fmt.Errorf("a merge-forward ask goes to the implementer or the merger, a hold or a landed to the planner, the tester, the reviewer or the merger, a review to the reviewer, and a withdrawal to the implementer, each but the review also to a role the deployment or the plan defines; a %s to %q is none of these", value.Step, value.Role)
		}
		if err := namedClaim(value.Claim, issue); err != nil {
			return err
		}
		// The base is named where the record holds one: a pull request recorded before the daemon
		// kept the base holds none, and its message names the head and no base, as checks-red does.
		if value.Head == "" || value.Phase == "" || value.PullRequest < 1 {
			return fmt.Errorf("a merge-forward message names the head, the phase the issue stays in and the pull request; it names %q, %q and #%d", value.Head, value.Phase, value.PullRequest)
		}
		if value.Step == MergeForwardHold || value.Step == MergeForwardLanded {
			if value.Phase == phase.Step {
				// A row names no step of the task, so at step the worker it goes to, the role of the
				// running step (MergeForwardWorker, Issue.WorkerAt), is held only to be a role the
				// deployment or the issue's plan defines, the one kind of role that runs a step there.
				if !claim.IsDeploymentRole(value.Role) {
					return fmt.Errorf("a merge-forward hold or landed naming %q goes to the role of the running step, a role the deployment or the issue's plan defines; a %s goes to %q", value.Phase, value.Step, value.Role)
				}
			} else if worker, _ := MergeForwardWorker(value.Step, Issue{}, value.Phase); worker != value.Role {
				return fmt.Errorf("a merge-forward hold or landed goes to the worker of the phase it names; a %s naming %q goes to %q, not %q", value.Step, value.Phase, worker, value.Role)
			}
		}
		// The merger is asked only in merging. Another role's ask stays valid in merging: the ask of
		// the implementation step's agent is owed there too, and a row that sends it again names the
		// phase the issue stands at (workflow's mergeForwardMessageOf).
		if value.Step == MergeForwardAsk && value.Role == claim.RoleMerger && value.Phase != phase.Merging {
			return fmt.Errorf("a merge-forward ask goes to the merger only while the issue stands in merging; this one names %q", value.Phase)
		}
		landing := value.Step == MergeForwardLanded || value.Step == MergeForwardReview
		if landing != (value.Landed != "") {
			return fmt.Errorf("a merge-forward landed or review names the head that landed, and an ask or a hold names none; a %s names %q", value.Step, value.Landed)
		}
		if !knownConflictWhy(value.Why) && (value.Why != "" || !landing) {
			return fmt.Errorf("a merge-forward ask or hold names why the daemon acted, as one of R0's reasons, and a landed or a review names one of them or none; a %s names %q", value.Step, value.Why)
		}
		if value.Step != MergeForwardAsk && value.SentLaunch != 0 {
			return fmt.Errorf("only a merge-forward ask sent again at a launch names the launch it was sent at; a %s names %d", value.Step, value.SentLaunch)
		}
	// The rest of what Dispatch takes is Dispatch's to judge, and a value it refuses ends the row
	// with a warning (the outbox's permanentRefusal). These two it would not: an empty id
	// addresses the route's parent path, which Dispatch's router answers NOT_FOUND "no route for
	// …", the one answer the row waits on for ever; and a write without the step's identity is
	// refused only when it is the record's first, so the same defect would make a record on one
	// run and none on another.
	// A rating is held whole here too, though Dispatch's rating route would refuse half of one: the
	// workflow (rateRetro) writes the rating and its reason as one value, so a rating of 0 or an
	// empty reason, which is what a stored row naming only one of the two reads as, is a defect of
	// the daemon, refused where it is queued rather than found by a warning after the completion
	// that carried it committed. The experiment and the variant of the record's issue are held
	// whole for the same reason: they are one value, which a row naming one of them alone breaks.
	case StepRecord:
		if _, err := uuid.Parse(value.ID); err != nil {
			return fmt.Errorf("a step record names no uuid as its id; it names %q", value.ID)
		}
		if value.Task == "" || value.Kind == "" || value.Role == "" {
			return fmt.Errorf("a step record carries its task, kind and role on every write; it carries %q, %q and %q", value.Task, value.Kind, value.Role)
		}
		// The words and the place rule are Dispatch's own (steprecord, from contracts): one it
		// refuses is a 400 STEP_INPUT that ends the row, and the run would have no record.
		if !steprecord.PlaceHolds(value.Kind, value.Step) {
			return fmt.Errorf("a step record's step %d is no place of a run of kind %q", value.Step, value.Kind)
		}
		if value.Result != nil && !slices.Contains([]string{steprecord.ResultPassed, steprecord.ResultFailed, steprecord.ResultStopped}, *value.Result) {
			return fmt.Errorf("a step record's result %q is no result of a run", *value.Result)
		}
		if value.PlanRating != nil && (value.PlanRating.Rating == 0 || value.PlanRating.Reason == "") {
			return fmt.Errorf("a step record carries the rating of the plan with its reason or neither; it carries the rating %d with the reason %q",
				value.PlanRating.Rating, value.PlanRating.Reason)
		}
		if value.StepExperiment != nil && (value.StepExperiment.Experiment == "" || value.StepExperiment.Variant == "") {
			return fmt.Errorf("a step record carries the experiment of its issue with its variant or neither; it carries the experiment %q with the variant %q",
				value.StepExperiment.Experiment, value.StepExperiment.Variant)
		}
		// Dispatch refuses a whole write whose set model or answers break its rules (400
		// STEP_INPUT), which ends the row, and the step's end would never land. The workflow
		// builds both within those rules, so a write outside them is a defect of the daemon. A set
		// model of "" is left out, as Dispatch takes any text field sent as "".
		if value.SetModel != nil && *value.SetModel != "" && !steprecord.AgentTextHolds(*value.SetModel) {
			return fmt.Errorf("a step record's set model %q is not an agent's text Dispatch takes", *value.SetModel)
		}
		if value.Profile != nil && *value.Profile != "" && !steprecord.AgentTextHolds(*value.Profile) {
			return fmt.Errorf("a step record's profile %q is not an agent's text Dispatch takes", *value.Profile)
		}
		if err := answersHold(value.Answers); err != nil {
			return err
		}
	// The rest of a plan Dispatch judges, as it judges a step record's; its id is held here for the
	// same reason a step record's is.
	case PlanRecord:
		if _, err := uuid.Parse(value.ID); err != nil {
			return fmt.Errorf("a plan record names no uuid as its id; it names %q", value.ID)
		}
	case PullRequestLinkRead:
		if value.Repo == "" || value.Number < 1 {
			return fmt.Errorf("a linked pull request's read names the repository and the number of the pull request it reads; it names %q#%d",
				value.Repo, value.Number)
		}
	case PullRequestBranchRead:
		if value.Generation == 0 || value.Repo == "" || value.Number < 1 || len(value.Branches) == 0 || slices.Contains(value.Branches, "") {
			return fmt.Errorf("a branch read names the generation, the pull request that closed and each branch it reads; it names generation %d, %q#%d and %q",
				value.Generation, value.Repo, value.Number, value.Branches)
		}
	default:
		return fmt.Errorf("unknown outbox payload %T", payload)
	}
	return nil
}

// answersHold is nil where answers keep the rules Dispatch holds a step record's answers to, and
// else the first rule they break. Nil answers state nothing and keep every rule. A pointer to a nil
// list is refused: it is stored as null, which reads back as not known, so a step with no call
// states an empty list. That rule is the daemon's own. The rest are Dispatch's, through
// CheckAnswers. A fault CheckAnswers names that this daemon does not know is refused by its
// number.
func answersHold(answers *[]ModelCalls) error {
	if answers == nil {
		return nil
	}
	if *answers == nil {
		return fmt.Errorf("a step record's answers point to no list: a step with no call states an empty list")
	}
	fault, at := CheckAnswers(*answers)
	switch fault {
	case steprecord.AnswersHold:
		return nil
	case steprecord.AnswersTooMany:
		return fmt.Errorf("a step record's answers hold %d entries, more than the %d a step record holds", len(*answers), steprecord.AnswersMax)
	case steprecord.AnswerModelForm:
		return fmt.Errorf("a step record's answers entry %d names %q, which is not an agent's text Dispatch takes", at+1, (*answers)[at].Model)
	case steprecord.AnswerNoCall:
		return fmt.Errorf("a step record's answers entry %d (%s) has %d calls: a model that answered has 1 or more", at+1, (*answers)[at].Model, (*answers)[at].Calls)
	case steprecord.AnswerModelTwice:
		return fmt.Errorf("a step record's answers name %s twice: each model is listed once with all its calls", (*answers)[at].Model)
	default:
		return fmt.Errorf("a step record's answers break rule %d of a step record's answers, which this daemon does not know", fault)
	}
}

// CheckAnswers is the first rule of a step record's answers that answers break, and the index of
// the entry that breaks it (steprecord.CheckAnswers). Dispatch reads calls as int64. A count past
// its range wraps below 1, so it is refused, as Dispatch refuses it.
func CheckAnswers(answers []ModelCalls) (steprecord.AnswersFault, int) {
	return steprecord.CheckAnswers(answers, func(answer ModelCalls) (string, int64) { return answer.Model, int64(answer.Calls) })
}

// carriesReview says whether n carries anything of a person's review of a design document:
// Dispatch's mark of it (Review) or the document it is of (Artifact). The two travel together,
// so one rule of the kinds that may carry them holds both.
func carriesReview(n Notice) bool {
	return n.Review.Seq != 0 || !n.Review.At.IsZero() || n.Artifact != ""
}

// designReview says whether decision is a person's review of a design document, an approval or a
// changes request: the two decisions whose notice, and whose relay to the controller, may carry
// the review's mark and document (carriesReview).
func designReview(decision DecisionKind) bool {
	return decision == DecisionDesignApproved || decision == DecisionDesignChangesRequested
}

// mergeReadRequesters are who may ask for the request a merge read waits on.
var mergeReadRequesters = []claim.Role{RequesterPerson, claim.RoleController, claim.RoleArchitect}

// validMergeRead refuses a merge read no row may carry: one of another issue than the row's, of no
// generation, of an asker who cannot ask, or of no request's text, and a saved stage the executor
// could not resume (validMergeReadProgress).
func validMergeRead(issue string, value MergeRead) error {
	switch {
	case value.Issue == "" || value.Issue != issue:
		return fmt.Errorf("a merge read names its row's issue %s. It names %q", issue, value.Issue)
	case value.Generation == 0:
		return fmt.Errorf("a merge read names the generation its request was taken at")
	case !slices.Contains(mergeReadRequesters, value.Requester):
		return fmt.Errorf("a merge read's request was asked by a person, the controller or an architect, not %q", value.Requester)
	case strings.TrimSpace(value.Request) == "":
		return fmt.Errorf("a merge read carries the text of the request it waits on")
	}
	return validMergeReadProgress(value.Progress)
}

// validMergeReadProgress refuses a saved stage of a merge read that names a stage, a state or a
// source the executor does not know, more failed attempts than a stage may count, a count below
// zero, or a base or a candidate that names no pull request it can read.
func validMergeReadProgress(progress MergeReadProgress) error {
	stages := []string{"", MergeReadStageLinks, MergeReadStageResults, MergeReadStageBases, MergeReadStageCandidates, MergeReadStageMetadata}
	switch {
	case !slices.Contains(stages, progress.Stage):
		return fmt.Errorf("a merge read stands at no stage it runs: %q", progress.Stage)
	case !slices.Contains([]string{"", MergeReadStateUnread, MergeReadStateStopped}, progress.State):
		return fmt.Errorf("a merge read is in no state it knows: %q", progress.State)
	case progress.Failures < 0 || progress.Failures > MergeReadMaxFailures:
		return fmt.Errorf("a merge read's stage counts %d failed attempts, not 0 to %d", progress.Failures, MergeReadMaxFailures)
	case progress.Attempts < 0 || progress.Uncertain < 0 || progress.MetadataReads < 0:
		return fmt.Errorf("a merge read counts no attempt below zero")
	}
	for _, base := range progress.Bases {
		if base.Repo == "" || base.SHA == "" || !slices.Contains([]string{MergeReadSourceResults, MergeReadSourceProduction}, base.Source) {
			return fmt.Errorf("a merge read's base names its repository, its merge commit and its source, results or production. It names %q, %q and %q",
				base.Repo, base.SHA, base.Source)
		}
	}
	sources := []string{MergeReadSourceLink, MergeReadSourceCleared, MergeReadSourceRetained, MergeReadSourceProduction, MergeReadSourceResults}
	for _, candidate := range progress.Candidates {
		if candidate.Repo == "" || candidate.Number <= 0 || !slices.Contains(sources, candidate.Source) {
			return fmt.Errorf("a merge read's candidate names its repository, a pull request number above 0 and a source it knows. It names %q, #%d and %q",
				candidate.Repo, candidate.Number, candidate.Source)
		}
	}
	return nil
}

// HookPromptUndeliveredNotice is the architect's notice of a hook's prompt to a role of the issue
// that ended with no session of that role handed it: the role's claim failed or was retired, or
// no session of it held the role within the prompt's hour (internal/daemon's
// keptRoleMessageEnded, finishRefused). The issue's architect is told once for each message on the
// issue that names such prompts, when the first of them opens that message
// (Store.NameUndeliveredHookPrompt), so a role that is not coming makes one notice an hour, as it
// makes one message. Its record (texts.HookPromptUndeliveredRecord) names the role, the hook, why
// the prompt was not delivered, and when the message that names every prompt of that hour posts,
// with the words, which the architect can give to the role another way. No earlier release
// decodes it, so a rollback deletes its unsent rows first (docs/kubernetes.md, "Rolling back the
// release that names undelivered hook prompts on the issue").
const HookPromptUndeliveredNotice NoticeKind = texts.HookPromptUndelivered

// OwnerStepNotice is the notice of the owner's acceptance (`acceptance:owner`), told to the owner,
// the issue's own architect (OwnerClaim), and to no architect above it: the step's role, the phase
// the issue stands in, the step's task, the text the agent of the step would be given, as the
// record of its kind carries it (texts.OwnerStepRecord, which says when it is written), and the run
// it tells (Notice.OwnerStep). No earlier release decodes it, so a rollback deletes its unsent rows
// first (docs/kubernetes.md, "Rolling back below the release whose owner does a step").
const OwnerStepNotice NoticeKind = texts.OwnerStep

// BranchRefusedNotice is the architect's notice of a branch row refused for good
// (texts.BranchRefusedRecord says when it is written and what it names). No earlier release
// decodes it: block A of migration 20261201223437's way back deletes its unsent rows in a rollback
// to a release that holds 20261202160500 (legion-v26.92.0 and later), and the way back of migration
// 20261202160500 deletes them in a rollback to a release before it.
const BranchRefusedNotice NoticeKind = texts.BranchRefused

const (
	PRMergedIntoBaseNotice  NoticeKind = texts.PRMergedIntoBase
	WorkspaceNoReaderNotice NoticeKind = texts.WorkspaceNoReader
	CloseWaitStandingNotice NoticeKind = texts.CloseWaitStanding
	CloseWaitNoResultNotice NoticeKind = texts.CloseWaitNoResult
	BaseMergedNotice        NoticeKind = texts.BaseMerged
)

// VolumeNearFullNotice is the architect's notice of a sweep of its issue pod's volume that left
// that volume still above its low mark, or of the trimmer having switched itself off: the one
// word anybody in Legion gets that the disk the roles of an issue share is filling under them
// (INFRA-2009). It is the architect's and not the controller's because the work that filled the
// volume is the issue's — a repository cache, a build tree, a test run's artefacts — and the
// architect is who can stop or redirect it (texts.VolumeNearFullRecord).
const VolumeNearFullNotice NoticeKind = texts.VolumeNearFull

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
// among them, first (docs/kubernetes.md, "Rolling back the release that keeps no saved workspace").
//
// An update round over a drift the pod's roles can keep working under that reads work in the pod's
// workspace, or cannot read it, keeps the pod too (R7 of #5285, internal/daemon's
// keepPodForRound): where the open phase's worker has no live process in the pod, its architect is
// told by this notice, once for the pod, with each claim's state and what the read found.
const WorkspaceKeptNotice NoticeKind = texts.WorkspaceKept

// WorkspaceTakenNotice is the architect's notice that a replacement of its issue's pod took a disk
// that may hold work no branch or tag on origin holds (R7 of #5285): an update
// round over a drift that breaks the pod (runtime.Breaks), or a launch's own
// replacement of an issue pod (runtime.TakenPod), whose read of the workspace before the
// replacement found such work or could not be made. It names each commit and the working-copy
// change, or that no read could be made and why, and it is sent once for each replacement. It is
// the architect's because the work is gone with the pod and the architect is who can have it made
// again. Where the owning architect will not hold its role again, it reaches the project's
// controller instead, as WorkspaceKeptNotice does. No earlier release decodes it, so a rollback
// deletes its unsent rows with the workspace-kept ones (docs/kubernetes.md, "Rolling back the
// release that keeps no saved workspace").
const WorkspaceTakenNotice NoticeKind = texts.WorkspaceTaken

// basisNoticeKinds are the notices of a root's design-gate step on an ancestor's approval
// (dispatch://INFRA-3320): `basis-ended` tells a root's architect that its step's wait on the
// ancestor's approval request has ended, and what ended it; `basis-changes-requested` tells a
// root's architect, and the ancestor's, of a person's changes request on the ancestor's version
// an open step rests on; and `resting-root` tells the ancestor's architect that a root's step
// rests on it. They may carry the Dispatch reference of the document they are about and the
// person who acted on it (Notice.Ref, Notice.Actor) as a spec decision's notice does, and they
// are no spec decision: SpecDecision names none of them, so the backlog relay passes none of them
// on (a root back from the backlog starts a new generation with no gate, and its architect reads
// the ancestor again when it registers). basis-changes-requested carries the review's mark and
// document as well (Notice.Review, Notice.Artifact), as the person's changes request the outbox
// asks again (ChangesRequest).
var basisNoticeKinds = []NoticeKind{texts.BasisEnded, texts.BasisChangesRequested, texts.RestingRoot}

// basisNoticeKind says whether kind is one of basisNoticeKinds.
func basisNoticeKind(kind NoticeKind) bool {
	return slices.Contains(basisNoticeKinds, kind)
}

// validateNoticeFailure holds a notice's failure record to the two kinds that report a claim's
// failure: the hold a phase worker's failed claim puts its issue in and the worker-died that
// names the death (workflow's claimFailed). Both arms of the switch above call it, because a
// controller notice of either kind is a converted copy of the architect's (workflow's
// noticeWithController), and a rule written in one arm alone would take the copy of a notice the
// other refused.
//
// A notice of either kind carrying no record is valid and stays valid: the escalation's held
// notice and the re-admission's report a hold rather than a failure (workflow's retryOrEscalate,
// HeldNotice), a failure the daemon recorded no cause for names none, and a record Published
// never drops is a record no re-hold of these kinds can be refused for want of.
func validateNoticeFailure(kind NoticeKind, failure *NoticeFailure) error {
	if failure == nil {
		return nil
	}
	if kind != texts.Held && kind != texts.WorkerDied {
		return fmt.Errorf("a %s notice names a claim failure; only a held or a worker-died notice does", kind)
	}
	if failure.Cause == "" {
		return fmt.Errorf("a %s notice naming a claim failure names the cause it failed under", kind)
	}
	return nil
}

// validateNoticeEscalation holds the architect's own words for an escalation to the one notice
// that carries them: the held notice of that escalation, which names it in reason (workflow's
// retryOrEscalate). Both arms of the switch above call it, as they call validateNoticeFailure
// and for the same reason — the controller reads a converted copy of the architect's notice.
//
// The rule is positive rather than a list of the kinds that may not carry it: an escalation
// that named no reason carries none, and every other notice carries none at all.
func validateNoticeEscalation(kind NoticeKind, reason, escalation string) error {
	if escalation == "" {
		return nil
	}
	if kind != texts.Held || reason != string(HoldEscalated) {
		return fmt.Errorf("a %s notice with reason %q carries the architect's words for an escalation; only a held notice of an escalation does", kind, reason)
	}
	return nil
}

// validateNoticeGiveUps holds named give-ups to intake-gave-up, which counts one or more, names
// between one and min(Count, giveUpNoticeNames), each by its positive record id, and carries no
// role since it is the controller's alone, and a count to intake-gave-up and next-change-count,
// which shares Count for its number of changes and names no give-ups. Each rule refuses on its
// own. Both arms of the switch above call this check.
func validateNoticeGiveUps(kind NoticeKind, role claim.Role, count int, giveUps []NoticeGiveUp) error {
	if kind != IntakeGaveUpNotice {
		if len(giveUps) > 0 {
			return fmt.Errorf("a %s notice names give-ups; only an intake-gave-up notice does", kind)
		}
		if count != 0 && kind != texts.NextChangeCount {
			return fmt.Errorf("a %s notice carries a count; only an intake-gave-up or a next-change-count notice does", kind)
		}
		return nil
	}
	if count < 1 {
		return fmt.Errorf("an intake-gave-up notice counts one give-up or more, not %d", count)
	}
	if most := min(count, giveUpNoticeNames); len(giveUps) < 1 || len(giveUps) > most {
		return fmt.Errorf("an intake-gave-up notice that counts %d names between 1 and %d of them, not %d", count, most, len(giveUps))
	}
	for _, giveUp := range giveUps {
		if giveUp.ID <= 0 {
			return fmt.Errorf("an intake-gave-up notice names each give-up by its positive record id, not %d", giveUp.ID)
		}
	}
	if role != "" {
		return fmt.Errorf("an intake-gave-up notice carries no role, not %q: it is the controller's alone", role)
	}
	return nil
}

// validateNoticeStopper holds the claim of the architect that stopped a task to the one notice
// that carries it: the task-stopped notice of its owner's stop_task (workflow's taskStopped),
// which the daemon's executor publishes only to an architect that is not that claim. Both arms
// of the switch above call it, as they call validateNoticeFailure and for the same reason.
func validateNoticeStopper(kind NoticeKind, stoppedBy claim.Token) error {
	if stoppedBy != "" && kind != texts.TaskStopped {
		return fmt.Errorf("a %s notice names the architect that stopped its task; only a task-stopped notice does", kind)
	}
	return nil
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
// (supervision.tellUpdateStalled), a program of the controller's own that the memory guard ended
// (workflow's controllerMemoryGuardKill), a run of provider errors, whose session the
// controller compacts or starts fresh (the daemon's providerErrorRunReached), a fail recorded
// after an issue closed by its checks, which the controller routes as it routes any defect
// (ClosedCheckFailedNotice, workflow's tellClosedCheckFailed), an issue whose next changes
// reached a multiple of the round cap, where the controller decides whether the work goes on
// (`next-change-count`, workflow's tellChangeCount). An escalation is an architect's hand-off:
// the escalated hold (`held`, workflow's retryOrEscalate) and the architect's own escalation
// (ArchitectEscalationNotice). An alert is a fault of the deployment
// that the controller's job does not act on: a refused claim write, a session store that does not
// answer, a tree root architect's stall whose stop the runtime did not confirm
// (`worker-stalled`, the daemon's enqueueStallNotice), and a root architect's stall watch that
// stopped short of the step that would free its stuck call (StallStoppedNotice).
var controllerNoticeClasses = map[NoticeKind]NoticeClass{
	TriageNotice:              ClassWake,
	SlotFreeNotice:            ClassWake,
	TodoNotice:                ClassWake,
	TickNotice:                ClassWake,
	ParkedDecisionNotice:      ClassWake,
	ProjectPausedNotice:       ClassWake,
	ProjectResumedNotice:      ClassWake,
	TreeStalledNotice:         ClassWake,
	PodWaitHeldNotice:         ClassWake,
	ArchitectStalledNotice:    ClassWake,
	IntakeGaveUpNotice:        ClassWake,
	"worker-died":             ClassWake,
	WorkspaceKeptNotice:       ClassWake,
	WorkspaceTakenNotice:      ClassWake,
	WorkspaceNoReaderNotice:   ClassWake,
	UpdateStalledNotice:       ClassWake,
	MemoryGuardKillNotice:     ClassWake,
	ProviderErrorsNotice:      ClassWake,
	ClosedCheckFailedNotice:   ClassWake,
	"next-change-count":       ClassWake,
	"held":                    ClassEscalation,
	ArchitectEscalationNotice: ClassEscalation,
	ClaimWriteRefusedNotice:   ClassAlert,
	"session-store-fault":     ClassAlert,
	"worker-stalled":          ClassAlert,
	StallStoppedNotice:        ClassAlert,
}

// ControllerNoticeClass is kind's class, and false for a kind no row of controllerNoticeClasses
// classes, which no controller notice may carry.
func ControllerNoticeClass(kind NoticeKind) (NoticeClass, bool) {
	class, classed := controllerNoticeClasses[kind]
	return class, classed
}

// namedClaim refuses a claim a row of issue names that is no agent's claim token (claim.Token.Cut)
// or is a claim of another issue, so such a row is never written; a row that names none passes. The
// claim's project is the executor's to check (SuperviseRequest.ClaimOf).
func namedClaim(named claim.Token, issue string) error {
	if named == "" {
		return nil
	}
	project, _ := named.Project()
	_, agent, ok := named.Cut()
	if !ok {
		return fmt.Errorf("a row names the claim it acts on by an agent's claim token on an issue; %q is none", named)
	}
	if want, err := claim.AgentToken(project, issue, agent); err != nil || want != named {
		return fmt.Errorf("a row names the claim %q, which is not of the issue %q", named, issue)
	}
	return nil
}

func validSuperviseOp(op SuperviseOp) bool {
	switch op {
	case "start", "suspend", "release", "step_stop", "tree_close", "issue_close", "retire_task", "retire_look", "pause_stop":
		return true
	default:
		return false
	}
}

// validWakeKind says whether kind is one of the pods wake kinds a resume records, the one
// vocabulary a start's WakeKind is held to.
func validWakeKind(kind string) bool {
	switch kind {
	case pods.WakeDelivery, pods.WakeChecks, pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic, pods.WakeBackstop, pods.WakePause:
		return true
	default:
		return false
	}
}

// worksCheck says whether role may work a production check's look: the two values a check's
// record can hold, the migration's default (implementer) and the one value the project's
// `production_check` setting takes (tester). An architect's look is refused.
func worksCheck(role claim.Role) bool {
	return role == claim.RoleImplementer || role == claim.RoleTester
}
