package texts

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// This file holds the records of the notices to the controller. Each is one record.Notice on the
// wire, as a notice to an architect is, so the rules of records_notice.go hold here too.

// TriageRecord is the notice of an issue in triage whose root no architect owns (admit's triage
// wake). The issue is the whole of it.
type TriageRecord struct {
	NoticeHead
}

// SlotFreeRecord is the notice that admission released an issue's slot and no waiting issue took
// it (admit's slot-free wake). The issue is the whole of it.
type SlotFreeRecord struct {
	NoticeHead
}

// TodoRecord is the notice of an issue not handed to Legion that changed in todo while a slot
// stood free (admit's todo wake). The issue is the whole of it.
type TodoRecord struct {
	NoticeHead
}

// TickRecord is the daemon's periodic wake of the controller (admit's tick), whose issue is the
// project key. It names its lists whole, since the controller's daily report reads them there:
// every open row of the capability report, every issue blocked by another, every issue the
// daemon's record holds that stands in neither the active set nor the waiting line, and every
// phase worker nothing will prompt. Each key keeps the shape the controller's readers take. Beside
// them it carries what the project's slots in use are spent on (Slots), absent where the tick's
// reading of them failed.
type TickRecord struct {
	NoticeHead
	OpenCapabilities []string       `json:"openCapabilities,omitempty"`
	Blocked          []BlockedIssue `json:"blocked,omitempty"`
	Held             []HeldIssue    `json:"held,omitempty"`
	Silent           []SilentIssue  `json:"silent,omitempty"`
	Slots            *SlotsReading  `json:"slots,omitempty"`
}

// SlotsReading is what the project's slots in use are spent on at the tick, in the shape of
// record.SlotsReading, which `legion state` gives as well: the slots in use and the cap, how many
// holders are P0, the holders counted by what each is doing, the started work that waits without a
// slot (only for a slot, and in all), and the holders that rank below the first issue that waits
// for one. It carries no line: record.SlotsReading's Line writes these same counts as a sentence,
// and a record states each fact once.
type SlotsReading struct {
	InUse              int                `json:"inUse"`
	Cap                int                `json:"cap"`
	P0                 int                `json:"p0"`
	Working            StateCount         `json:"working"`
	Stopped            StateCount         `json:"stopped"`
	Person             StateCount         `json:"person"`
	Issue              StateCount         `json:"issue"`
	Idle               StateCount         `json:"idle"`
	WaitOnlyForSlot    StateCount         `json:"waitOnlyForSlot"`
	StartedWithoutSlot StateCount         `json:"startedWithoutSlot"`
	BelowFirstWaiting  *BelowFirstWaiting `json:"belowFirstWaiting,omitempty"`
}

// StateCount is one count of a slots reading and the oldest time among the counted, absent where
// the record holds a time for none of them (record.StateCount).
type StateCount struct {
	Count  int        `json:"count"`
	Oldest *time.Time `json:"oldest,omitempty"`
}

// BelowFirstWaiting is how many slot holders rank below the first issue that waits for a slot, and
// that issue, absent where none waits (record.BelowFirstWaiting).
type BelowFirstWaiting struct {
	Count int    `json:"count"`
	First string `json:"first,omitempty"`
}

// BlockedIssue is one issue Legion waits on another issue for, and the issues it waits on that
// are not done (record.BlockedIssue is this type).
type BlockedIssue struct {
	Issue     string   `json:"issue"`
	BlockedBy []string `json:"blockedBy"`
}

// MarshalJSON keeps blockedBy an array on the wire, empty rather than null: the plugin's reader
// refuses a null.
func (b BlockedIssue) MarshalJSON() ([]byte, error) {
	type wire BlockedIssue
	out := wire(b)
	if out.BlockedBy == nil {
		out.BlockedBy = []string{}
	}
	return json.Marshal(out)
}

// HeldIssue is one issue the daemon's record holds that stands in neither the active set nor the
// waiting line: its key, the one word for why (a record.HeldReason) and the issues that hold it,
// as record.HeldIssue names them.
type HeldIssue struct {
	Issue  string   `json:"issue"`
	Reason string   `json:"reason"`
	HeldBy []string `json:"heldBy,omitempty"`
}

// SilentIssue is one issue whose phase worker nothing will prompt (record.SilentIssue is this
// type): the issue, the role, when its agent last stepped, how long it has been quiet, and, for a
// worker that waits on its own background work, the moment of that report. The last step and the
// time quiet are left out where the claim's record holds no step of its agent, which only a
// background stall, judged by its report, can name (admit's silentWorkers): a zero time stated
// would be a step at year 1. A row an older daemon queued, which wrote them always, reads back the
// same.
type SilentIssue struct {
	Issue           string     `json:"issue"`
	Role            claim.Role `json:"role"`
	LastStep        time.Time  `json:"lastStep,omitzero"`
	Silent          string     `json:"silent,omitempty"`
	BackgroundSince time.Time  `json:"backgroundSince,omitzero"`
}

// The words of why a root that awaits a person cannot resume (workflow's Unresumable, which
// admission logs): its legion label was removed, it left the workflow, or a person or a session
// outside its tree holds its Dispatch claim.
const (
	UnresumableLabelRemoved = "label-removed"
	UnresumableLeftWorkflow = "left-workflow"
	UnresumableClaimed      = "claimed"
)

// KeptDecisionRecord is the notice of a person's decision on a tree Legion is not running
// (record's RelayParkedDecision, the daemon's parkDecision): what the person did (a
// record.DecisionKind word), the tree's root, the decision's reference, who and when, the version
// of a spec decision, the reason of a changes request (words), the answer of an ask (words) with
// the options it chose. Each words field is bounded at OneAct.
//
// A person's approval of the primary document of a root that Legion is not running, which Legion
// did not queue as their handover of the root, because the root's status changed after the
// approval (record's RelayRefusedHandover, workflow's refuseHandover), says so as fields: the
// Dispatch event of the approval (ApprovalSeq), the first later event that changed the root's status
// (StatusChangedSeq), the status Dispatch showed the root at when the daemon read the approval,
// after that change (Status), that the approval queued nothing (NotQueued), and the issue whose
// todo brings the root back (SetTodo). An earlier release's notice said each but Status in its reason ("the
// approval, at Dispatch event %d, came before a change of %s's status: its status changed after
// the approval, by event %d, so Legion did not queue %s as the person's handover; set %s to todo
// to bring it back"), and R8 of dispatch://INFRA-3686 keeps each as a field; the step of setting
// the root to todo is the controller's prompt's (roles/controller.md), and the status is a
// fact the daemon read that an earlier release's sentence did not name.
type KeptDecisionRecord struct {
	NoticeHead
	Decision         string               `json:"decision,omitempty"`
	Root             string               `json:"root,omitempty"`
	Ref              string               `json:"ref,omitempty"`
	Actor            string               `json:"actor,omitempty"`
	At               time.Time            `json:"at,omitzero"`
	Version          int                  `json:"version,omitempty"`
	ApprovalSeq      int64                `json:"approval_seq,omitempty"`
	StatusChangedSeq int64                `json:"status_change_seq,omitempty"`
	Status           string               `json:"status,omitempty"`
	NotQueued        bool                 `json:"not_queued,omitempty"`
	SetTodo          string               `json:"set_todo,omitempty"`
	Reason           string               `json:"reason,omitempty" texts:"words"`
	Answer           string               `json:"answer,omitempty" texts:"words"`
	Options          []string             `json:"options,omitempty"`
	Words            map[string]WordsMeta `json:"words,omitempty"`
}

// The words of what holds an update round past its bound (UpdateStalledRecord.Holds). No process
// in the round's pod (HoldsNoProcess) holds a round past its bound only where the runtime replaces
// no pod by issue (runtime.IssuePodReplacer): where it does, the daemon replaces the pod once the
// bound has come, and only a failure of that replacement is told (HoldsReplacementFailed). A pod the
// runtime cannot read (HoldsPodUnread) decides nothing, so the round waits for a read of it that
// succeeds. An operator's suspension of an agent of the round (HoldsOperator) holds it until the
// operator resumes; a round only the controller's own suspension holds (HoldsController) is one
// the controller lifts itself. A round that ended with no replacement, because the read of every
// head of a pod a pause held found work that origin lacks or could not be made, while launches wait
// for that round's replacement (HoldsPodKept), is told when it ends, not past its bound.
const (
	HoldsNoProcess         = "no-process"
	HoldsTwoPods           = "two-pods"
	HoldsOperator          = "operator"
	HoldsController        = "controller"
	HoldsReplacementFailed = "replacement-failed"
	HoldsNoPod             = "no-pod"
	HoldsPodUnread         = "pod-unread"
	HoldsPodKept           = "pod-kept"
)

// UpdateStalledRecord is the notice that an update round is held past its bound (the daemon's
// tellUpdateStalled): what holds it (a Holds word), the runtime's error from the replacement that
// failed (Refusal; the call may have failed after its suspension landed), and the round. A round
// that kept a held pod for its waiting launches (HoldsPodKept, the daemon's waitingLaunchKept) says
// that a project's pause held the pod (HeldByPause), that the round read every head of the pod's
// disk (ReadAllHeads), what the read found or why it failed (WorkFound), and for a read that failed
// when the daemon can open another round to read the disk again (RetryAfter). What the daemon
// pushes and what the controller does are the controller's prompt's.
type UpdateStalledRecord struct {
	NoticeHead
	Holds        string       `json:"holds"`
	Refusal      string       `json:"refusal,omitempty"`
	Update       *UpdateRound `json:"update,omitempty"`
	HeldByPause  bool         `json:"held_by_pause,omitempty"`
	ReadAllHeads bool         `json:"read_all_heads,omitempty"`
	WorkFound
	RetryAfter string `json:"retry_after,omitempty"`
}

// UpdateRound is the update round an update-stalled notice names (record.UpdateStalled is this
// type): the round, the pod it was opened over, each changed image by its short digest and each
// changed setting by its key, and each claim of the issue with a session that has not failed,
// those the round passes over among them. Reasons is the text of the drift that a round an older
// daemon opened records, and empty for a round this daemon opened, which names its drift by those
// items alone: an empty reasons is left out, as the update ask leaves out its own
// (UpdateAskRecord.Reasons), so no notice states `reasons: ""`.
type UpdateRound struct {
	Round    string          `json:"round"`
	Pod      string          `json:"pod,omitempty"`
	Images   []string        `json:"images,omitempty"`
	Settings []string        `json:"settings,omitempty"`
	Reasons  string          `json:"reasons,omitempty"`
	Waiting  []UpdateWaiting `json:"waiting"`
}

// MarshalJSON keeps waiting an array on the wire, empty rather than null: the plugin's strict
// reader refuses a null.
func (u UpdateRound) MarshalJSON() ([]byte, error) {
	type wire UpdateRound
	out := wire(u)
	if out.Waiting == nil {
		out.Waiting = []UpdateWaiting{}
	}
	return json.Marshal(out)
}

// SuspendedByPause is what an update-stalled notice's suspended_by says of a claim that a
// project's pause stopped, whether or not the claim answered the round: the pause, and no idle
// release of the claim's pod, suspended it. It names two cases. In the first the pause still owes
// the claim a launch (the daemon's podHolds.owedLaunch): the claim's role has not run in the pod
// since the pause stopped it, and before the round's bound the round asks such a claim once its
// agent is ready and waits for it while it has not answered (podHolds.owes). In the second the
// pause stopped the claim while it held no task and met no launch, owing it none, and neither a
// release of the pod that suspended the claim's role nor a ready of the claim came after that stop
// (the daemon's stoppedByAPause, store.StoppingPause): a release that suspended other roles alone
// left the claim as the stop left it. The notice is told only past the bound, where no
// answer holds the round, so the word names who suspended the claim and nothing the round waits
// for. The claim's own source is released (supervise.SuspendedByReleased), as an idle release's
// is, so this word is the notice's, read from the pause's hold of the pod and its record of the
// pause's stops.
const SuspendedByPause = "pause"

// UpdateWaiting is one claim an update-stalled notice lists (record.UpdateWaiting is this type):
// its token, its role, its state, whether it answered, and, for a suspended claim, who suspended
// it: a supervise.SuspendSource word (operator for the operator's suspension, which only the
// operator's resume ends, released for the daemon's idle release of its pod, and daemon, exit or
// unknown for a suspension of the daemon's own), or SuspendedByPause for a claim a project's pause
// stopped, owing it a launch or not. A claim not suspended yet names operator too where its machine
// holds the operator's suspension for its agent's turn or launch (supervise.Claim.SuspensionHeld).
// LeftRound says that the claim left the round's pod (supervise.Claim.LeftPodRound): its process
// came up in another pod while the round was open, so the round asks it nothing, and an operator's
// suspension of it does not hold the round's pod.
type UpdateWaiting struct {
	Claim       string     `json:"claim"`
	Role        claim.Role `json:"role,omitempty"`
	State       string     `json:"state"`
	Answered    bool       `json:"answered,omitempty"`
	SuspendedBy string     `json:"suspended_by,omitempty"`
	LeftRound   bool       `json:"left_round,omitempty"`
}

// TreeStalledRecord is the notice that a tree has stopped (admit's tellStalledTrees): how long the
// tree has been quiet, each issue the workflow still runs, the step the controller takes first
// (First, TreeStalledFirst: read the tree) and what it decides among once it has read the tree
// (Decide, TreeStalledChoices): ask a role what it waits on, or move the tree's root to backlog.
// dispatch://INFRA-2560's R5 has the notice tell the controller to read the tree and decide, and
// an earlier release's notice said it ("Read the tree and decide what it needs. You can ask a role what it waits
// on. You can park the tree."), and named no move of an issue back a phase: no operation of the
// controller's `legion` tool makes that move. R8 of dispatch://INFRA-3686 keeps that step as
// fields: the read in First, the decision in Decide.
type TreeStalledRecord struct {
	NoticeHead
	QuietFor string       `json:"quiet_for"`
	Members  []TreeMember `json:"members"`
	First    string       `json:"first"`
	Decide   []string     `json:"decide"`
}

// TreeStalledFirst is the step a tree-stalled notice has the controller take first, before it
// decides among TreeStalledChoices: read the tree (TreeStalledRecord.First).
const TreeStalledFirst = "read_tree"

// The choices a tree-stalled notice names for the controller once it has read the tree
// (TreeStalledRecord.Decide).
const (
	DecideAskRole = "ask_role_what_it_waits_on"
	DecideBacklog = "move_root_to_backlog"
)

// TreeStalledChoices is the list a tree-stalled notice carries in Decide, in an earlier release's order: ask a
// role what it waits on, move the tree's root to backlog. What the controller does with them is
// the controller's prompt's (roles/controller.md). Each call is a list of its own, so no
// notice holds a list another can write.
func TreeStalledChoices() []string { return []string{DecideAskRole, DecideBacklog} }

// TreeMember is one issue of a stopped tree: its key, its phase, each role whose turn it is (Turns:
// the role of each running step where the issue stands, each once in task id order, or the role of
// the step a stop ended for a member held for its stopped task; absent where no role works the
// phase), and every pull request with its state.
type TreeMember struct {
	Key          string            `json:"key"`
	Phase        phase.Phase       `json:"phase"`
	Turns        []claim.Role      `json:"turns,omitempty"`
	PullRequests []TreePullRequest `json:"pull_requests,omitempty"`
}

// TreePullRequest is one pull request of a tree member's set (owner/name#n) and its state.
type TreePullRequest struct {
	PullRequest string `json:"pull_request"`
	State       string `json:"state"`
}

// UnmarshalJSON reads queued single-PR members without keeping a second published shape.
func (m *TreeMember) UnmarshalJSON(data []byte) error {
	type wire TreeMember
	var decoded struct {
		wire
		PullRequest      string `json:"pull_request"`
		PullRequestState string `json:"pull_request_state"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return err
	}
	*m = TreeMember(decoded.wire)
	if len(m.PullRequests) == 0 && decoded.PullRequest != "" {
		m.PullRequests = []TreePullRequest{{PullRequest: decoded.PullRequest, State: decoded.PullRequestState}}
	}
	return nil
}

// ArchitectStalledRecord is the notice that a root's own architect has stalled (admit's
// architectStalls): the architect's role, the arm that read it (a record.ArchitectStallArm word)
// and the root's phase. Took nothing: the phase entry of the task, when it was first queued,
// whether a let-go took it back from a turn, and the moment the arm counts from where that is
// later than the first queueing (the relaunched agent's ready, or the agent's last ready). Claim
// unreachable: the claim's state, whether its relaunch is failing, whether the daemon wrote the
// start of its architect again, and whether the root waits on a person; for a root with no claim,
// the entry whose work has stood and since when. Slow before the gate: the later of the root's
// admission and its entry's last raise. Each arm names its bound, apart from a claim-unreachable
// arm whose relaunch is failing, which waits on no bound.
//
// Where an arm counted its bound from a moment later than the one it names, the notice states
// that moment (CountedFrom), what it is (a CountedFrom word: the end of the project's latest pause
// that held its architect, the let-out of the architect's launch that pause held, or the first
// confirmation of the entry's task by a turn of the architect, which a slow-before-gate arm counts
// from whether or not a pause came first) and the pause it is of (PauseID, none for a
// confirmation). A slow-before-gate arm that counted from a confirmation names the entry
// confirmed (Entry).
//
// An earlier release's notice began its reason with the arm in words
// (record.ArchitectStallArm.Words) and said the rest after it. No prompt or skill reads those
// words, so the record names the arm once, in Arm, and has no reason; a row that release queued
// still decodes and is delivered with its reason (record.Notice.Reason).
type ArchitectStalledRecord struct {
	NoticeHead
	Role             claim.Role  `json:"role,omitempty"`
	Arm              string      `json:"arm"`
	Phase            phase.Phase `json:"phase,omitempty"`
	Entry            int64       `json:"entry,omitempty"`
	QueuedAt         time.Time   `json:"queued_at,omitzero"`
	Interrupted      bool        `json:"interrupted,omitempty"`
	Since            time.Time   `json:"since,omitzero"`
	ClaimState       string      `json:"claim_state,omitempty"`
	RelaunchFailing  bool        `json:"relaunch_failing,omitempty"`
	StartWritten     bool        `json:"start_written,omitempty"`
	AwaitsPerson     bool        `json:"awaits_person,omitempty"`
	Bound            string      `json:"bound,omitempty"`
	CountedFrom      time.Time   `json:"counted_from,omitzero"`
	CountedFromEvent string      `json:"counted_from_event,omitempty"`
	PauseID          int64       `json:"pause_id,omitempty"`
}

// The words of what an architect-stalled arm counted its bound from, where that is later than the
// moment the arm names (ArchitectStalledRecord.CountedFromEvent).
const (
	CountedFromPauseEnd       = "pause-end"
	CountedFromLaunchLetOut   = "launch-let-out"
	CountedFromEntryConfirmed = "entry-confirmed"
)

// PodWaitHeldRecord is the notice that a start, or the launch of a claim, waits for the issue's
// pod, which was built before the deployment defined the role of its step, without the slot its
// claim runs in, or, for a start on a task's own branch, by a daemon whose shim cannot adopt that
// branch, while something holds back what would end that wait: the roles that wait (WaitingRoles)
// and what holds the pod (Holds, a PodHeld word). Three writers tell it. The fence of a start (the
// outbox's roleWaitsForItsPod, podWaitWithNoReleaseNotice and podWaitDeclinedNotice) names the
// pod (Pod) and what the pod was built without of that start (runtime.PodLacks' answer): the slot
// of the claim's agent (LacksSlot), a name no role has that the issue's plan gave a second agent
// of one role (`implementer-2`), and the role of the step, which the deployment defined after the
// pod was built (LacksRole); one of them, or both. The release of a pod no claim owns (the
// daemon's podWaitHeldNotice) and the supervision's walk (the daemon's tellWaitOnce) name each
// wait in Waiting instead, with its role, its slot, its task branch and what the pod lacks of it
// (PodWaiterFacts), and the walk names the pod too.
//
// A held suspension (PodHeldBySuspension) names each claim whose suspension keeps the pod, with its
// role, its state and who suspended it (Suspended), and the time with no activity after which the
// daemon releases such a pod (IdleMinutes, the deployment's idle_minutes). A decline on record
// (PodHeldUnpushedWork, PodHeldWorkspaceUnread, PodHeldWorkspaceNoReader) says whether the daemon
// opens the pod's update round once the decline ends (RoundOpens), and for a read that failed, how
// long after it the decline holds the pod (RetryAfter). The hold of a pause that has ended
// (PodHeldPause) names that pause (Pause), and a limit of the project on its update rounds
// (PodHeldLimits) names the setting as legion.yaml names it and the value it sets (Limit,
// LimitValue); each says that the round opens (RoundOpens) once the hold or the limit lets it.
// An earlier release's notice said these in its reason, with the first waiting role as its role;
// R8 of dispatch://INFRA-3686 keeps each as a field, and names no role beside the waiting roles.
// The steps that release's reason gave are the controller's prompt's (roles/controller.md).
type PodWaitHeldRecord struct {
	NoticeHead
	WaitingRoles []claim.Role     `json:"waiting_roles"`
	Waiting      []PodWaiterFacts `json:"pod_waiting,omitempty"`
	Pod          string           `json:"pod,omitempty"`
	LacksSlot    claim.Agent      `json:"lacks_slot,omitempty"`
	LacksRole    claim.Role       `json:"lacks_role,omitempty"`
	Holds        string           `json:"holds"`
	Suspended    []SuspendedClaim `json:"suspended,omitempty"`
	IdleMinutes  int              `json:"idle_minutes,omitempty"`
	RoundOpens   *bool            `json:"round_opens,omitempty"`
	RetryAfter   string           `json:"retry_after,omitempty"`
	Limit        string           `json:"limit,omitempty"`
	LimitValue   *int             `json:"limit_value,omitempty"`
	Pause        int64            `json:"pause_id,omitempty"`
}

// PodWaiterFacts identifies the role, agent slot and task branch that a pod cannot serve. PlanRole
// says the slot is named for another role and was judged without reading the plan, so Role may be
// a plan-defined role rather than a deployment-defined one.
type PodWaiterFacts struct {
	Role        claim.Role  `json:"role"`
	Slot        claim.Agent `json:"slot,omitempty"`
	Branch      string      `json:"branch,omitempty"`
	LacksSlot   bool        `json:"lacks_slot,omitempty"`
	LacksRole   bool        `json:"lacks_role,omitempty"`
	LacksBranch bool        `json:"lacks_branch,omitempty"`
	PlanRole    bool        `json:"plan_role,omitempty"`
}

// The words of what holds the pod a pod-wait-held notice names (PodWaitHeldRecord.Holds). A
// suspension that the operator or the controller holds over a claim of the issue keeps the pod
// against the release of a pod no claim owns (PodHeldBySuspension), and the notice is told once
// for each streak of that hold. Where no claim records the pod, no update round is open over it
// and no pause's hold keeps it, no round can open, and the deployment's idle release is off
// (PodHeldNoIdleRelease), or the decline of the pod on record holds it against that release.
// A decline, whoever tells it, is one of three: the last read of the pod's workspace that did not
// fail found work that no branch or tag on origin holds (PodHeldUnpushedWork), the last read
// failed (PodHeldWorkspaceUnread), or no path of the pod could read the workspace and no read
// found work (PodHeldWorkspaceNoReader). The supervision's walk tells two holds more: the hold of
// an ended pause that still keeps the pod (PodHeldPause), and a limit of the project that holds
// back the pod's round (PodHeldLimits). Each of these but a held suspension is told once for each
// wait.
const (
	PodHeldBySuspension      = "suspension"
	PodHeldNoIdleRelease     = "no-idle-release"
	PodHeldUnpushedWork      = "unpushed-work"
	PodHeldWorkspaceUnread   = "workspace-unread"
	PodHeldWorkspaceNoReader = "workspace-no-reader"
	PodHeldPause             = "pause"
	PodHeldLimits            = "limits"
)

// SuspendedClaim is one claim whose suspension keeps the pod a pod-wait-held notice names (the
// daemon's heldSuspensions): its role, its state, and who suspended it, a supervise.SuspendSource
// word that names one of the two suspensions no rule of the daemon undoes: operator for the
// operator's, controller for the controller's own.
type SuspendedClaim struct {
	Role        claim.Role `json:"role"`
	State       string     `json:"state"`
	SuspendedBy string     `json:"suspended_by"`
}

// MemoryGuardKillRecord is the notice that one of the controller's own processes was stopped for
// memory (workflow's ControllerMemoryGuardKillNotice), whose issue is the project key, as a tick's
// is: what stopped it (a Kill word: the memory guard of the controller's pod, or the microVM pod's
// own kernel, of a command or of one of the processes that run the controller's session), the
// process by its executable as the launcher sent it, with none of its arguments, its pid, how much
// it held, the pod's memory reading and the pod's limit, each size in binary units, as a
// memory-kill message names them (MemoryKillRecord). The pod's reading is its anonymous memory for
// the guard and its memory counter for the kernel. It names no role: the process is the
// controller's on every cause, the controller is the notice's one reader, and a card for a daemon
// notice carries no role of its reader (dispatch://INFRA-3686's R4), so an earlier release's `role: controller`
// is no field, as its `role: architect` is none of the checks-red notice.
// dispatch://INFRA-3531's R2, which the approved R1 of its parent dispatch://INFRA-3368 covers, has
// the notice carry the pid, the executable's base name, the size, the pod's reading and the limit,
// and no argument; R8 of dispatch://INFRA-3686 keeps each as a field. What an earlier release's notice said
// beside them (that the controller's session and the pod's other processes go on, what to run in
// place of the same program, and what the end of one of the session's own processes does) is the
// controller's prompt's (roles/controller.md): no approved requirement fixes those words.
type MemoryGuardKillRecord struct {
	NoticeHead
	Cause     string `json:"cause"`
	Process   string `json:"process"`
	PID       int    `json:"pid"`
	Size      string `json:"size"`
	PodMemory string `json:"pod_memory"`
	Limit     string `json:"limit"`
}

// ProjectPausedRecord is the notice that the operator paused the project (the pause package's
// pausedNotice, decision 24 of dispatch://INFRA-3759), whose issue is the project key: the pause
// the act began, who paused, when, and the reason they gave. The reason is their words
// (pause.reason), bounded at OneAct and named in the words object with who paused and when.
type ProjectPausedRecord struct {
	NoticeHead
	Pause *ProjectPause        `json:"pause,omitempty"`
	Words map[string]WordsMeta `json:"words,omitempty"`
}

// ProjectResumedRecord is the notice that the operator resumed the project (the pause package's
// resumedNotice), whose issue is the project key: the pause the act ended, which is its why, who
// resumed, and when. It carries no reason, so it names no words; it declares the words object
// because the key pause has one type in every notice record, and that type holds a reason.
type ProjectResumedRecord struct {
	NoticeHead
	Pause *ProjectPause        `json:"pause,omitempty"`
	Words map[string]WordsMeta `json:"words,omitempty"`
}

// ProjectPause is the act a project-paused or a project-resumed notice tells (record.ProjectPause
// is this type): the pause begun or ended (its id), who acted, when, and, on a project-paused
// notice alone, the reason the pause was given, which is the words of who paused.
type ProjectPause struct {
	ID     int64      `json:"id"`
	By     PauseActor `json:"by"`
	At     time.Time  `json:"at"`
	Reason string     `json:"reason,omitempty" texts:"words"`
}

// PauseActor is who paused a project or ended its pause (record.PauseActor is this type): the
// kind controller with the controller's session id, or the kind operator with no session.
type PauseActor struct {
	Kind    string `json:"kind"`
	Session string `json:"session,omitempty"`
}

// IntakeGaveUpRecord is the notice that the intake gave up messages whose handling kept failing
// (record's GaveUpNotice, which Postgres.countIntakeGiveUp opens and joins), whose issue is the
// project key, as a tick's is: how many it gave up while the notice waited for its publish
// (Count), and the first of them, at most a hundred (record's giveUpNoticeNames), each by the id
// of its record, the consumer that delivered it and its subject (GiveUps); the controller reads
// the rest in the state, which counts each consumer's open give-ups. It names no role: the message
// is the intake's, of no issue an architect runs, and the controller is the notice's one reader,
// which replays or discards each give-up (dispatch://INFRA-1575). An earlier release's notice carried
// its kind, the count and the give-ups under these keys and nothing else, so it gave its reader no
// sentence and no step; R8 of dispatch://INFRA-3686 keeps each as a field, and the record adds the
// project key as its issue. Both keys keep that release's shape, omitempty, though the outbox refuses a
// notice of this kind that counts or names none.
//
// It has no urgency rule (rules.go), so it is Med for the controller, its one reader. Each
// message it names stays given up, its fact unapplied, until a replay or a discard closes it, and
// the controller must replay or discard it (replay_give_up, discard_give_up): it is no text to
// leave for a later turn.
type IntakeGaveUpRecord struct {
	NoticeHead
	Count   int      `json:"count,omitempty"`
	GiveUps []GiveUp `json:"giveUps,omitempty"`
}

// GiveUp is one message an intake-gave-up notice names (record.NoticeGiveUp is this type): the id
// of its record in intake_failures, which a replay or a discard names, the consumer that delivered
// it, and its subject as the store keeps text.
type GiveUp struct {
	ID       int64  `json:"id"`
	Consumer string `json:"consumer"`
	Subject  string `json:"subject"`
}

// ArchitectEscalationRecord carries the architect's bounded request to the controller.
type ArchitectEscalationRecord struct {
	NoticeHead
	Role   claim.Role           `json:"role,omitempty"`
	Reason string               `json:"reason,omitempty" texts:"words"`
	Words  map[string]WordsMeta `json:"words,omitempty"`
}

// StallStoppedRecord is an operational alert, not work for the controller.
type StallStoppedRecord struct {
	NoticeHead
	Role     claim.Role `json:"role,omitempty"`
	CallTool string     `json:"call_tool,omitempty"`
	CallID   string     `json:"call_id,omitempty"`
	Stop     string     `json:"stop,omitempty"`
	Exits    int        `json:"exits,omitempty"`
}
