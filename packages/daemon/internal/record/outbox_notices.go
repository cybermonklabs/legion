package record

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Notice is a role-facing workflow observation. A phase-finished notice carries the finishing
// worker's own summary and, beside it, the verdict it gave, except a testing step's (CarriesVerdict).
// From the tester's phase its reason names each check that does not pass at the tested head, or
// what the move waits for, and the notice carries what its reason names as fields too (Head,
// WaitsFor, Waiting, Failing). A review-stuck notice's summary names the fact that wrote it, and
// its topic is the reviewer's role topic, which the architect asks for the decision.
type Notice struct {
	Kind NoticeKind `json:"kind"`
	Role claim.Role `json:"role,omitempty"`
	// Claim identifies the worker's stored run where it uses a claim other than the role's own.
	Claim   claim.Token `json:"claim,omitempty"`
	Phase   phase.Phase `json:"phase,omitempty"`
	Summary string      `json:"summary,omitempty"`
	// Verdict is the pass or fail of the step whose end the notice tells, on every notice but one
	// of a testing step's (CarriesVerdict).
	Verdict    string         `json:"verdict,omitempty"`
	Version    int            `json:"version,omitempty"`
	Reason     string         `json:"reason,omitempty"`
	Topic      string         `json:"topic,omitempty"`
	Obligation *ObligationRef `json:"obligation,omitempty"`
	// Head, WaitsFor, Waiting and Failing are what the tester's phase-finished notice of the
	// testing move names in its Reason, as fields, and no other notice carries them
	// (validateOutboxPayload): the tested head; on a wait, what the move waits for and the checks
	// whose states it waits for; on a move back, each check that does not pass there, with its state
	// and reason. The move writes the Reason and these from one value, so the architect reads each as
	// a value and not only inside a sentence. A release before these keys decodes a notice strictly
	// (DisallowUnknownFields), so the way back of 20261220145250_phase_verdict_gone deletes them from
	// each queued notice before that release boots.
	Head     string         `json:"head,omitempty"`
	WaitsFor string         `json:"waits_for,omitempty"`
	Waiting  []string       `json:"waiting,omitempty"`
	Failing  []FailingCheck `json:"failing,omitempty"`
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
	// row waits its turn in the pacing's second queue as a launch does.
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
	// publish key (Notice.PublishKey), which names its id and created_at. A listener's report of a
	// failed forward therefore names the same source row for each copy (exceptionNotice). A copy
	// has its own Resends count, so the listener does not mistake its bytes for a retry of the
	// original. ResendOf is local bookkeeping and is stripped before the publish.
	ResendOf int64 `json:"resend_of,omitempty"`
	// CatchUp is a catch-up notice's account of the tree, and absent from every other kind.
	CatchUp *CatchUp `json:"catch_up,omitempty"`
	// OpenCapabilities names every open row of the deployment's capability report
	// (capabilities.Deployment.Open) when the daemon reports them: a deployment row with no
	// decision, or a live row a live session's check failed. Only a tick controller
	// notice carries it (admit.Admission.ReportCapabilities), and a tick with no open row carries
	// none. The controller reads each row's detail in `legion state`, and on a deployment row alone
	// the legion.yaml line that records a decision; a gap is the operator's to close or decide, a
	// live row's the session's environment to fix, and neither is the controller's.
	OpenCapabilities []string `json:"openCapabilities,omitempty"`
	// Question is an agent-question notice's account of the question the answer loop passed on,
	// and absent from every other kind; the notice's Role is the agent's and its Reason why the
	// question was passed on.
	Question *AgentQuestion `json:"question,omitempty"`
	// AgentDecision is an agent-decision notice's account of the person's decision the answer loop
	// passed on, and absent from every other kind; the notice's Role is the agent's.
	AgentDecision *AgentDecision `json:"agent_decision,omitempty"`
	// Blocked is every issue Legion waits on a Dispatch issue nobody has finished for,
	// one it has still to start or one it started that gave its admission slot back for the wait,
	// with what each still waits on. Only a tick controller notice carries it, as OpenCapabilities
	// does. A tick with nothing blocked carries none.
	Blocked []BlockedIssue `json:"blocked,omitempty"`
	// Held is every issue of the project the daemon's own record holds in the workflow that
	// stands in neither the active set nor the waiting line, with the one word for why,
	// in the shape the state carries them (api.Admission.Held, an alias of this row).
	// Only a tick controller notice carries it, as OpenCapabilities and
	// Blocked are: the tick is the turn that posts the day's report, so the controller reads
	// there what nothing starts beside what waits on a Dispatch issue. A tick with nothing held
	// carries none.
	Held []HeldIssue `json:"held,omitempty"`
	// Silent is every issue of the project whose phase worker is one nothing will prompt
	// (workflow.SilentPhaseWorker), and every one whose worker's own session has reported
	// background work running for longer than its bound, which the daemon never prompts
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
	// StalledMerges is the tick's list of merge tasks whose recorded pull request is overdue and open.
	// The prior release decodes strictly, so its rollback strips this field from unsent ticks first
	// (docs/rollbacks/sections/rolling-back-the-release-that-lists-overdue-merges.md).
	StalledMerges []StalledMerge `json:"stalledMerges,omitempty"`
	// Slots is the project's slots reading at the tick (SlotsReading): what the slots in use are
	// spent on, the started work that waits without a slot and the holders that rank below the
	// first issue that waits for one, with the sentence `legion state` prints for it. Only a tick
	// controller notice carries it, as Silent is carried: the tick is the turn that posts the
	// day's report, and the reading is read there from the same function the state reads it from.
	Slots *SlotsReading `json:"slots,omitempty"`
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
	// from every other kind. Only those two kinds carry one.
	Pause *ProjectPause `json:"pause,omitempty"`
	// Volume is what a volume-near-full notice carries: one sweep of the issue pod's volume as
	// the cache trimmer in that pod's launcher reported it. Only that kind carries one.
	Volume *VolumeNearFull `json:"volume,omitempty"`
	// Count is how many messages the intake gave up that an intake-gave-up notice counts, and
	// GiveUps names the first of them, at most giveUpNoticeNames (Postgres.countIntakeGiveUp). Only
	// that kind carries either: the controller reads the rest in the state.
	Count   int            `json:"count,omitempty"`
	GiveUps []NoticeGiveUp `json:"giveUps,omitempty"`
	// OwnerStep is the run an owner-step notice tells (OwnerStepNotice): the place of the step and
	// the count of starts that began its run. Every owner-step carries it, and no other kind does
	// (validateOutboxPayload). The notice is delivered only while that run is open: a notice of a
	// run that ended is stale, and the daemon's executor finishes it undelivered.
	OwnerStep *NoticeStep `json:"ownerStep,omitempty"`
}

// CarriesVerdict says whether n may carry the verdict of the step it tells of (Verdict): every
// notice but one of the tester's role or of its phase, testing, whose verdict no stored notice
// holds, since on a test record with a serial the check states decide that step in its place.
// validateOutboxPayload refuses a Verdict on such a notice, and the outbox drops one that a daemon
// of the release before queued (decodeNotice). A notice of the step of a role the issue's plan
// defines with the type testing carries none either, but the notice names no step and so no type:
// its writers leave the verdict off from the step's type (the workflow's Walk.testingRole, the
// core adapter's line.testingRole and the core's awaitChildren), and neither this nor the decoder
// can.
func (n Notice) CarriesVerdict() bool {
	return n.Role != claim.RoleTester && n.Phase != phase.Testing
}

// validateObligation refuses a notice of issue whose obligation is incomplete, a core obligation
// owner notice without its obligation or without a recipient claim of issue's project, and a claim
// on any other kind.
func (n Notice) validateObligation(issue string) error {
	if err := n.Obligation.validate(); err != nil {
		return err
	}
	if n.Kind != CoreObligationOwnerNotice {
		if n.Claim != "" {
			return fmt.Errorf("a %s notice names a claim; only a core obligation owner notice does", n.Kind)
		}
		return nil
	}
	project, ok := n.Claim.Project()
	_, _, valid := n.Claim.Cut()
	if !ok || !valid || !claim.KeyOfProject(project, issue) || n.Obligation == nil {
		return fmt.Errorf("a core obligation owner notice requires its obligation and a recipient claim of the same project")
	}
	return nil
}

// NoticeStep is one run of a step of an issue as an owner-step notice names it: the place of the
// step in its task (StepPlace) and the count of starts of that place that began the run
// (StepRef.Starts, StepRef.Notice).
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
// subject.
type NoticeGiveUp struct {
	ID       int64  `json:"id"`
	Consumer string `json:"consumer"`
	Subject  string `json:"subject"`
}

// FailingCheck is one check that does not pass at the tested head, as the testing move judged the
// state Dispatch published of it there: the check's id, its state, no or
// unknown, and the reason of that state, "" where Dispatch gave none. It also records the new
// head where moving away from the tested head is why the check no longer waits for CI. The
// tester's phase-finished notice of a move back carries each (Notice.Failing), and the
// implementer's task and that notice's reason name each as String writes it.
type FailingCheck struct {
	Check  string `json:"check"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// MovedTo is the pull request's new head when the check would have waited for CI at the
	// tested head, but Dispatch's CI reconcile pass no longer reads that head.
	MovedTo string `json:"moved_to,omitempty"`
}

// String is the check as a task and a notice's reason name it: its id and its state, then its
// reason in parentheses where it has one, and the moved-to head where the move stopped waiting
// for CI.
func (c FailingCheck) String() string {
	if c.MovedTo != "" {
		var separator string
		if c.Reason != "" {
			separator = "; "
		}
		return c.Check + ": " + c.State + " (" + c.Reason + separator + "the pull request moved to " + c.MovedTo + ")"
	}
	if c.Reason == "" {
		return c.Check + ": " + c.State
	}
	return c.Check + ": " + c.State + " (" + c.Reason + ")"
}

// ProjectPause is what the controller is told when the operator pauses or resumes its project:
// who acted, when, and why. A project-paused notice names the pause the act began
// and the reason it was given; a project-resumed notice names the pause
// the act ended, which is its why, and carries no reason of its own.
type ProjectPause struct {
	// ID is the pause: the one begun, or the one ended (store's Pause, its id).
	ID int64 `json:"id"`
	// By is who acted: who paused, or who resumed.
	By PauseActor `json:"by"`
	// At is when the act was done.
	At time.Time `json:"at"`
	// Reason is why the project was paused, on a project-paused notice alone.
	Reason string `json:"reason,omitempty"`
}

// PauseActor is who paused a project or ended its pause: the kind `controller` with the
// controller's session id, or the kind `operator` with no session. The store records the same two
// shapes (store.PauseActor, the checks of project_pauses).
type PauseActor struct {
	Kind    string `json:"kind"`
	Session string `json:"session,omitempty"`
}

// The two kinds of PauseActor.
const (
	PauseByController = "controller"
	PauseByOperator   = "operator"
)

// validate holds the account to its kind's fields: an id, an actor of one of the two shapes, a
// moment, and a reason with words in it on a project-paused notice and none on a
// project-resumed notice.
func (p ProjectPause) validate(kind NoticeKind) error {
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
// carry: the launcher is authenticated for one pod and the session names it. It is what a
// volume-near-full notice tells the issue's architect, and the one thing in Legion that sees the
// volume the roles of an issue share fill under them.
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
// time — SizesPartial a walk its budget or the container's stop cut before it reached every
// target, which is the one way a walk ends early, and SizesMissing every target the walk did not
// measure at all, and the volume root or an immediate child of it where the walk did not list
// one in full, each with its reason where a read was refused (VolumeMissing): a directory it
// could not open or list, a file whose lstat was refused, and, of a walk that was cut, every
// target it had not measured when it was cut, as far as the report's cap and counted past it
// (SizesMissingOmitted) — where the cut came while it listed them, every one it had listed, the
// child of the volume root whose names it was reading, whole, and every child it had not yet
// listed, or the volume root alone where the cut came inside the root's own listing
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
// It is a shape of this package rather than the wire's because it is a durable payload: an
// outbox row's JSON is read back by a daemon of a later release (the re-hold's decode, Notice's
// own), so the shape a row carries must be one this package owns and can keep.
type VolumeNearFull struct {
	PodUID              string          `json:"podUid"`
	Trimmer             string          `json:"trimmer"`
	Episode             int             `json:"episode"`
	RaisedBy            string          `json:"raisedBy"`
	UsedBytes           int64           `json:"usedBytes"`
	FreeBytes           int64           `json:"freeBytes"`
	FreedBytes          int64           `json:"freedBytes"`
	StopReason          string          `json:"stopReason"`
	RefusedReads        []string        `json:"refusedReads,omitempty"`
	RefusedReadsOmitted int             `json:"refusedReadsOmitted,omitempty"`
	Sizes               []VolumeSize    `json:"sizes"`
	SizesOmitted        int             `json:"sizesOmitted,omitempty"`
	SizesAt             time.Time       `json:"sizesAt"`
	SizesPartial        bool            `json:"sizesPartial,omitempty"`
	SizesMissing        []VolumeMissing `json:"sizesMissing,omitempty"`
	SizesMissingOmitted int             `json:"sizesMissingOmitted,omitempty"`
	Faults              []string        `json:"faults,omitempty"`
	FaultsOmitted       int             `json:"faultsOmitted,omitempty"`
	SwitchedOff         bool            `json:"switchedOff,omitempty"`
}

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
// read nothing of is no size but one of SizesMissing (VolumeMissing, shimwire.LauncherVolumeSize).
type VolumeSize struct {
	Path          string `json:"path"`
	Bytes         int64  `json:"bytes"`
	BytesOverHour int64  `json:"bytesOverHour"`
	BytesOverDay  int64  `json:"bytesOverDay"`
	Refused       string `json:"refused,omitempty"`
	Refusals      int    `json:"refusals,omitempty"`
}

// VolumeMissing is one target the trimmer's size walk measured none of, or the volume root or an
// immediate child of it that the walk did not list in full, and why where a read was refused: the
// read and the kernel's answer, as `openat: permission denied`, for a directory the walk could
// not open or list or a file whose lstat was refused, and nothing for one the cut of a walk left
// unmeasured, which VolumeNearFull.SizesPartial says (shimwire.LauncherVolumeMissing).
type VolumeMissing struct {
	Path   string `json:"path"`
	Reason string `json:"reason,omitempty"`
}

// MarshalJSON keeps `sizes` an array on the wire, empty rather than `null`, exactly as
// UpdateStalled.MarshalJSON keeps `waiting` one and for the same reason: the plugin's strict
// reader refuses a null. The `wire` alias is what keeps the method from re-entering itself.
func (v VolumeNearFull) MarshalJSON() ([]byte, error) {
	type wire VolumeNearFull
	out := wire(v)
	if out.Sizes == nil {
		out.Sizes = []VolumeSize{}
	}
	return json.Marshal(out)
}

// AgentQuestion is a question to a stopped agent that the daemon's answer loop passed to the
// controller (an agent-question notice): the question's id (answer_questions), the agent's issue
// and session, who asked (`user:<login>`, or `session:<id>` with the asking session's title when
// the listener stamped one), where it was asked (a dispatch:// reference, or `envoy:<event id>`),
// its text, cut at AgentQuestionTextLimit characters with a note saying so, and every gh call that
// writes which the loop ran for it before it was passed on, absent for none.
type AgentQuestion struct {
	ID      string               `json:"id"`
	Issue   string               `json:"issue"`
	Session string               `json:"session"`
	Asker   string               `json:"asker"`
	Ref     string               `json:"ref"`
	Text    string               `json:"text"`
	Writes  []AgentQuestionWrite `json:"writes,omitempty"`
}

// AgentQuestionWrite is one gh call that writes which the answer loop ran for a question, as the
// loop's gh tool reads it from the question's calls: its seq among the question's calls, its
// command words (for gh api its method and endpoint), the repository its arguments name ("" for
// none), and gh's exit status, null where gh answered none, since it could not start or the
// daemon stopped while it ran.
type AgentQuestionWrite struct {
	Seq        int    `json:"seq"`
	Command    string `json:"command"`
	Repository string `json:"repository"`
	Exit       *int   `json:"exit"`
}

// AgentDecision is a person's decision on an ask a stopped agent opened, which the daemon's answer
// loop passed on (an agent-decision notice): the decision's id (`dispatch:<event id>` of the ask's
// answer, or `dispatch:<comment id>` of a reply that hands the ask back to the agent), the agent's
// issue and session, the person who decided (`user:<login>`), where (`dispatch://<KEY>/ask/<id>`
// or `dispatch://<KEY>/comment/<id>`), and what they decided (the options they selected and their
// text), cut as AgentDecisionText cuts it.
type AgentDecision struct {
	ID      string `json:"id"`
	Issue   string `json:"issue"`
	Session string `json:"session"`
	Asker   string `json:"asker"`
	Ref     string `json:"ref"`
	Text    string `json:"text"`
}

// AgentQuestionTextLimit is the most characters of a question's or a decision's text an
// agent-question or agent-decision notice carries; the rest is left out, and a note says how long
// the text was and where to read it.
const AgentQuestionTextLimit = 2000

// AgentQuestionText is text as an agent-question notice carries it: whole when it is at most
// AgentQuestionTextLimit characters, otherwise its first AgentQuestionTextLimit characters and a
// note naming its length and ref, where the whole question is.
func AgentQuestionText(text, ref string) string { return cutNoticeText(text, ref, "question") }

// AgentDecisionText is text as an agent-decision notice carries it, cut as AgentQuestionText cuts a
// question's.
func AgentDecisionText(text, ref string) string { return cutNoticeText(text, ref, "decision") }

func cutNoticeText(text, ref, what string) string {
	runes := 0
	for i := range text {
		if runes == AgentQuestionTextLimit {
			return text[:i] + fmt.Sprintf("\n\n[cut: the %s is %d characters; the first %d are shown, the whole %s is at %s]",
				what, AgentQuestionTextLimit+utf8.RuneCountInString(text[i:]), AgentQuestionTextLimit, what, ref)
		}
		runes++
	}
	return text
}

// NoticeFailure is why a claim failed, as the notices of that failure name it: Cause is the one
// word the site that failed the claim chose, Detail the sentence that site wrote beside the word
// (supervise.FailureCause and supervise.Claim.Failure), and the four counts the failure left,
// each beside the limit it is measured against. The cause is a string here, as UpdateWaiting's
// state is, so the record package stays below the supervisor it reports on; the two words are
// the ones an agent reads of the same failure over the API (api.ClaimFailureView), so one
// failure reads the same on both surfaces.
//
// Every count is named, zero or not: `deaths 0 of 3` is what tells the reader the deaths are not
// what ran out, which an absent key would leave it to guess.
type NoticeFailure struct {
	Cause  string `json:"cause"`
	Detail string `json:"detail,omitempty"`
	// The four counts of supervise.Budgets, each against the limit of supervise.Limits it runs
	// out at: LaunchFailures and Deaths both run out at the launch failure limit, and the
	// prompt counts at one of their own.
	LaunchFailures FailureBudget `json:"launchFailures"`
	Deaths         FailureBudget `json:"deaths"`
	PromptFailures FailureBudget `json:"promptFailures"`
	PromptRetires  FailureBudget `json:"promptRetires"`
	// Death is why the claim's process was last found gone and StartFailure why its last start
	// produced no running agent, each as the claim recorded it and each absent where it recorded
	// none. They are two answers to two questions and are never merged
	// into one sentence: a claim that cannot start and a claim that keeps dying are different
	// faults, and an agent deciding between a retry and an escalation reads them apart. Cause
	// above says which of them ended this claim; these say what the runtime and the launcher
	// last said, which no other surface tells the architect or the controller.
	Death        string `json:"death,omitempty"`
	StartFailure string `json:"startFailure,omitempty"`
}

// FailureBudget is one of a failed claim's counts beside the limit it is measured against, both
// as the failure left them.
type FailureBudget struct {
	Count int `json:"count"`
	Limit int `json:"limit"`
}

// UpdateStalled is what an update-stalled controller notice carries: the update round the daemon
// opened over an issue's pod, and why something holds it past its bound (the daemon's
// tellUpdateStalled). Round is the round's identity (supervise.Claim.UpdateRound), Pod the pod it
// was opened over, and Reasons the drift the round was opened for, as the ask states it. Waiting is
// every claim of the issue with a session that has not failed (the daemon's noticeClaims), each
// with its role, its state and whether it answered. A claim the daemon suspended is listed too,
// although the round neither asks it nor waits for it, unless a project's pause stopped its agent
// and still owes that role a launch (internal/daemon's podHolds.owes). So the controller finds the
// claims in the round, and which of them are suspended, without reading the whole claims list;
// the notice's Reason names who holds each held agent and who may resume it. What each entry says
// is UpdateWaiting's. The notice's issue is the outbox row's own.
//
// Reasons is one string, never a list: a single reason carries ", " inside it already — a moved
// address reads `<where> <held>, now <handed>`, a pod-shape drift `image <was>, now <now>`, and a
// plugin round's reason, which only an earlier daemon's round carries, names both contracts — so
// a list built by splitting what the claim
// records (supervise.Claim.UpdateReasons, one string) would cut each reason into pieces that read
// as reasons of their own. It is the drift exactly as the round's ask states it to each role.
type UpdateStalled struct {
	Round   string          `json:"round"`
	Pod     string          `json:"pod,omitempty"`
	Reasons string          `json:"reasons"`
	Waiting []UpdateWaiting `json:"waiting"`
}

// UpdateWaiting is one claim the notice lists (UpdateStalled.Waiting): its token, the role it
// holds, the state it is in (supervise.ClaimState — the agent of a claim under a suspension that
// holds waits for a resume by whoever may lift that suspension, which the notice's Reason names, and the round
// waits for no other suspended claim but one whose agent a project's pause stopped while the pause still owes
// that role a launch, internal/daemon's podHolds.owes; a pod round lists no `failed` claim, whose
// machine records no round), and Answered for a claim that has already answered this round.
//
// The contract the claim's plugin records is not here. A plugin with no ready_for_update op is
// asked like any other, on its role's own topic (UpdateAsk), and the round ends at its bound
// whether or not it answers, so such a claim is one the round is waiting on like any other, and
// the reader of the notice has nothing of its own to do about it.
//
// Answered tells the reader what each role said. It is no list of roles to prompt: the round
// ends at its bound whether or not a role answers, and the notice is told only for what holds the
// round past that bound.
type UpdateWaiting struct {
	Claim    string     `json:"claim"`
	Role     claim.Role `json:"role,omitempty"`
	State    string     `json:"state"`
	Answered bool       `json:"answered,omitempty"`
}

// MarshalJSON keeps `waiting` an array on the wire, empty rather than `null`: the plugin's strict
// reader refuses a null.
func (u UpdateStalled) MarshalJSON() ([]byte, error) {
	type wire UpdateStalled
	out := wire(u)
	if out.Waiting == nil {
		out.Waiting = []UpdateWaiting{}
	}
	return json.Marshal(out)
}

// BlockedIssue is one issue Legion waits on another issue for and the issues it waits on that are
// not done, in the order Dispatch lists them (blockers.Unfinished): a root admission skips, a
// child the workflow holds at `admitted`, or a started issue that gave its admission slot back
// for the wait. It lives here, below both readers, so the tick notice
// above and the state's `blocked` (api.BlockedIssue, an alias of this type) carry one shape
// rather than two that could drift.
//
// Cycle names the issue above this one on its own Dispatch parent chain that one of its own
// blocked_by links names while that issue waits for it, a parent's children-first wait or a
// started parent's wait on its open children (OpenChild.Cycle, ChildWaitRows): a cycle, which
// no wait of the two ends by itself. A person's act ends it: the link's removal, the child's close,
// icebox or move to another parent, or the done of the issue above (cycleAncestor). BlockedBy names
// that issue too, so a reader that knows no cycle still reads the wait. It is empty, and absent
// from the wire, on every row whose wait is no such cycle, and on every held child of a wave
// release (api.HeldChild, an alias of this type), which release_children judges from its
// children's blocked_by links alone (api's releaseOutcome). A release before this field refuses a
// tick notice row that carries it (DecodeOutboxPayload, DisallowUnknownFields), so a rollback past
// it first takes the key off each blocked row of every queued controller notice.
type BlockedIssue struct {
	Issue     string   `json:"issue"`
	BlockedBy []string `json:"blockedBy"`
	Cycle     string   `json:"cycle,omitempty"`
}

// MarshalJSON keeps `blockedBy` an array on the wire, empty rather than `null`: the plugin's
// reader refuses a null.
func (b BlockedIssue) MarshalJSON() ([]byte, error) {
	type wire BlockedIssue
	out := wire(b)
	if out.BlockedBy == nil {
		out.BlockedBy = []string{}
	}
	return json.Marshal(out)
}

// StalledMerge identifies a merge the controller should ask its merger to check.
type StalledMerge struct {
	Issue  string `json:"issue"`
	Task   string `json:"task"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

// SilentIssue is one issue whose phase worker nothing will prompt, as the tick notice above
// carries it: the issue, the role whose claim is silent, the moment that claim's agent last
// stepped (supervise.StepRecord.LastStep), and how long it has been quiet. For a plain silence
// the last step is never the zero time, which workflow.SilentPhaseWorker refuses to judge from.
// It lives here beside BlockedIssue, below its reader, for the same reason that one does: one
// shape of the fact, named where every reader of the notice can see it.
//
// BackgroundSince is set on an entry of the other kind alone: a worker whose own session has
// reported background work running for longer than `worker_background_hours`
// (workflow.BackgroundStalledWorker), which the daemon tells of and never prompts. It is when the
// session first reported that work running, in the stretch of reports that have each said it runs
// since (RoleClaim.ActivityBackgroundSince): the newest report is no measure, since a session
// reports at every turn's end and on each change of what it reads. It is absent from a plain
// silence's entry.
//
// Silent is text rather than a number of seconds or a time.Duration, and it is
// time.Duration.String's own text rounded to the minute ("2h30m0s"): the controller reads this
// list in the day's report, where a reader needs the length at a glance, and the `worker-silent`
// notice the issue's architect was sent states the same silence the same way (workflow's
// workerSilentRecord). The minute is the smallest unit any of this is measured in — the sweep
// that finds a silence runs every minute, and the bound is `worker_silence_minutes` — so no
// reader is owed the seconds.
type SilentIssue struct {
	Issue           string     `json:"issue"`
	Role            claim.Role `json:"role"`
	LastStep        time.Time  `json:"lastStep"`
	Silent          string     `json:"silent"`
	BackgroundSince time.Time  `json:"backgroundSince,omitzero"`
}

// CatchUp is what an architect is told of the issues it owns when its claim is ready at a launch
// (a catch-up notice). It is a child's own architect's first instruction, since a child's first
// phase start launches that architect with no task; a tree's root architect is launched with the
// task its record derives (workflow.ArchitectStartTask), or with none where it derives none, and
// is told its tree here beside it. The generation of the architect's own issue and the launch of
// the architect's claim it was written for are the ones the row was queued at, and the rest is
// read from the record when the notice is delivered: the issues the architect owns (CatchUpTree),
// composed again in the delivery's own read (workflow.TreeCatchUp), and Decided. Decided names
// what a person decided on the tree while nobody in it could hear it and the start did not name
// (a decision made while the architect's claim had ended, before this relaunch), in the words of
// workflow.KeptDecisionsTask; empty when there is none, and on every child's catch-up, since what
// is kept for a tree is its root architect's to hear. Kept is what the row claimed for that
// telling when it was queued, and it stays the row's: a published catch-up forgets it
// (Store.ForgetKeptDecisions), a catch-up a newer one supersedes hands it over to a fresh catch-up
// instead (workflow.Engine.HandOverKept), and one that finishes undelivered any other way leaves it all
// for the architect's next ready to name again. Decided is written again at the delivery from
// Kept, each decision asked again of the gates as the delivery reads them
// (workflow.SupersedingApproval), so it names no decision that stopped being the person's word
// while the row waited.
//
// Relaunch is the sentence of what the last let-go of the architect's process ended, which the
// ready that queued the row carried (intake.ClaimReady.Relaunch), and empty for every other
// catch-up. It stays the row's, as Generation and Launch do: the delivery composes the notice's
// reason again from the tree it reads and puts this sentence in front of it unchanged
// (workflow.CatchUpReason), since what ended before the launch is no part of the tree a later
// read restates. It goes out with the publish, so a re-held copy, which carries only what the
// publish carried (Published), keeps it for its own delivery.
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
// (Carried), the design gate step by step (Gates), and every issue the architect owns — a root's
// whole tree, a child's own issue and every issue under it. A child registers no gate and no
// hand-over creates one, so a child's catch-up states no step and is neither handed over nor
// carried. A handed-over root's workers already run their phases, so its architect decomposes
// nothing anew; one that carried no gate registers its own spec.
type CatchUpTree struct {
	HandedOver bool           `json:"handed_over,omitempty"`
	Carried    bool           `json:"carried,omitempty"`
	Gates      []CatchUpGate  `json:"gates"`
	Issues     []CatchUpIssue `json:"issues"`
}

// CatchUpGate is one design-gate step as a catch-up states it: the step, whether a person must
// approve its document (Gated) and, once the architect has registered it, the document, its
// latest version, the version a person approved, if any, and whether the step is open.
// Unregistered says the root holds no record of the step at all, which is the step its architect
// has still to register.
//
// A step can also stand open on an ancestor's approval, or wait, closed, on an ancestor's open
// approval request: Basis names that approval or that request,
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
// is an entry with Gated true, since that row holds the tree as the spec's does.
type CatchUpGate struct {
	Step         DesignStep    `json:"step"`
	Gated        bool          `json:"gated"`
	Unregistered bool          `json:"unregistered,omitempty"`
	Artifact     string        `json:"artifact,omitempty"`
	Version      int           `json:"version,omitempty"`
	Approved     int           `json:"approved,omitempty"`
	Open         bool          `json:"open"`
	Pending      bool          `json:"pending,omitempty"`
	Basis        *CatchUpBasis `json:"basis,omitempty"`
}

// CatchUpBasis is the ancestor's approval a step stands open on, or the ancestor's open approval
// request it waits on, as a catch-up names it (GateBasis): the ancestor, its document and a
// version of it, which for an approval is the ancestor's latest version whose approval by a
// person Dispatch reported standing when the root registered, and so names no version a person
// approved (GateBasis.Version), and for a request the version it asks a person to approve; for an
// approval, who gave it and Dispatch's time of it; for a request, its ask id.
type CatchUpBasis struct {
	Issue      string    `json:"issue"`
	Artifact   string    `json:"artifact"`
	Version    int       `json:"version"`
	Approver   string    `json:"approver,omitempty"`
	ApprovedAt time.Time `json:"approved_at,omitzero"`
	Ask        string    `json:"ask,omitempty"`
}

// CatchUpBasisOf is basis as a catch-up names it.
func CatchUpBasisOf(basis GateBasis) *CatchUpBasis {
	stated := &CatchUpBasis{Issue: basis.Issue, Artifact: basis.ArtifactID, Version: basis.Version,
		Approver: basis.Approver, ApprovedAt: basis.Approval.At}
	if basis.Pending != nil {
		stated.Ask = basis.Pending.Ask
	}
	return stated
}

// CatchUpIssue is one issue of the tree as a catch-up lists it. StepRole is the role that runs the
// issue's step where it stands at step (Issue.RunWorkerAt over its open runs), a role the
// issue's plan defines, which the phase alone does not name; it is absent at every other phase.
type CatchUpIssue struct {
	Key      string      `json:"key"`
	Parent   string      `json:"parent,omitempty"`
	Title    string      `json:"title"`
	Phase    phase.Phase `json:"phase"`
	StepRole claim.Role  `json:"stepRole,omitempty"`
	Status   string      `json:"status"`
}

func (Notice) OutboxKind() OutboxKind { return OutboxKindNotice }

// Published is the notice the runner publishes for outbox row id, and the key the daemon keeps its
// marks of that publish under (OutboxKey): a re-held copy goes out without ResendOf, and its marks
// are those of the row it copies. The account of the wake pacing goes out with neither
// (WithPacingOf): it is the daemon's own bookkeeping of the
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

// PublishKey is the dedupe key the runner publishes the notice of row under (OutboxPublishKey).
// A re-held copy uses the source row's id and carries its created_at, since the source may be gone
// before the copy runs. If a legacy report has no timestamp, the first copy gets its own
// created_at from the store and subsequent copies keep that timestamp.
func (n Notice) PublishKey(row OutboxRow) string {
	return OutboxPublishKey(cmp.Or(n.ResendOf, row.ID), row.CreatedAt)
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
