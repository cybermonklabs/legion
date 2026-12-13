package supervise

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The durable same-session relaunch attempt: its data and every rule of its transitions. The
// store's transactions and each in-memory store apply these functions and add only storage, so
// no two stores can disagree on a transition.

// RuleRelaunchFence is a claim write or an attempt operation the attempt's ownership refuses.
const RuleRelaunchFence = "relaunch-fence"

// RelaunchPhase is where an attempt's stop stands; it is no claim state.
type RelaunchPhase string

const (
	RelaunchPrepared     RelaunchPhase = "prepared"
	RelaunchDispatching  RelaunchPhase = "dispatching"
	RelaunchEndedPhase   RelaunchPhase = "ended"
	RelaunchRefusedPhase RelaunchPhase = "refused"
)

// ContinuationState is what an ended attempt owes of its same-session launch.
type ContinuationState string

const (
	ContinuationNone     ContinuationState = "none"
	ContinuationQueued   ContinuationState = "queued"
	ContinuationReserved ContinuationState = "reserved"
	ContinuationStarted  ContinuationState = "started"
	ContinuationCanceled ContinuationState = "canceled"
)

// RelaunchContinuation is the continuation's state; a reserved one names the launch generation
// its reservation wrote, and a started one also names its successor's incarnation.
type RelaunchContinuation struct {
	State       ContinuationState `json:"state"`
	Generation  uint64            `json:"generation,omitempty"`
	Incarnation string            `json:"incarnation,omitempty"`
}

// ContinuedFence rides the claim write that records a reserved continuation's successor, through
// whichever store method that write takes. It is never a stored column.
type ContinuedFence struct {
	AttemptID             string
	ReservationGeneration uint64
	SuccessorGeneration   uint64
	SuccessorIncarnation  string
}

// RelaunchAllowance is the committed allowance pair an attempt began beside, absence included.
type RelaunchAllowance struct {
	At         time.Time `json:"at,omitzero"`
	Generation uint64    `json:"generation,omitempty"`
}

// AllowanceOf is c's committed allowance pair.
func AllowanceOf(c Claim) RelaunchAllowance {
	return RelaunchAllowance{At: c.LastRelaunch, Generation: c.LastRelaunchGeneration}
}

// Kept is the allowance a write of proposed over a stays: the later by time, then by generation,
// so no stale write moves a committed relaunch back. The store's upsert says the same in SQL.
func (a RelaunchAllowance) Kept(proposed RelaunchAllowance) RelaunchAllowance {
	if a.At.After(proposed.At) || a.At.Equal(proposed.At) && a.Generation > proposed.Generation {
		return a
	}
	return proposed
}

// RelaunchStanding is the claim's process and work as a proposal was decided over.
type RelaunchStanding struct {
	Tree               string
	TreeEpoch          uint64
	Role               claim.Role
	Generation         uint64
	Incarnation        string
	Session            string
	SessionFile        string
	State              ClaimState
	WorkRevision       WorkRevision
	WorkRevisionOp     string
	LastStartRow       int64
	ServingGeneration  uint64
	GivenEntry         int64
	ServedEntry        int64
	DeliveryID         string
	DeliveryGeneration uint64
	DeliveryPhase      phase.Phase
	DeliveryEntry      int64
	AssignmentRevision WorkRevision
}

// RelaunchStandingOf is c's standing.
func RelaunchStandingOf(c Claim) RelaunchStanding {
	s := RelaunchStanding{Tree: c.Tree, TreeEpoch: c.TreeEpoch, Role: c.Role, Generation: c.Generation,
		Session: c.Session, SessionFile: c.SessionFile, State: c.State, WorkRevision: c.WorkRevision,
		WorkRevisionOp: c.WorkRevisionOp, LastStartRow: c.LastStartRow, ServingGeneration: c.ServingGeneration,
		GivenEntry: c.GivenEntry, ServedEntry: c.ServedEntry}
	if c.Locator != nil {
		s.Incarnation = c.Locator.Incarnation
	}
	if p := c.Pending; p != nil {
		s.DeliveryID, s.DeliveryGeneration, s.DeliveryPhase = p.ID, p.Generation, p.Phase
		s.DeliveryEntry, s.AssignmentRevision = p.Entry, p.PhaseAssignmentRevision
	}
	return s
}

// SameProcess fences a proposal to the process and session it was decided over; metadata a
// stream or activity write moves meanwhile does not make it stale.
func (s RelaunchStanding) SameProcess(other RelaunchStanding) bool {
	return s.Tree == other.Tree && s.TreeEpoch == other.TreeEpoch && s.Role == other.Role &&
		s.Generation == other.Generation && s.Incarnation == other.Incarnation && s.Session == other.Session
}

// SameWork is whether two standings are of one step and run. A take-back's rotation of the task's
// id keeps the step, so the delivery's id is no part of it.
func (s RelaunchStanding) SameWork(other RelaunchStanding) bool {
	return s.WorkRevision == other.WorkRevision && s.LastStartRow == other.LastStartRow &&
		s.ServingGeneration == other.ServingGeneration && s.GivenEntry == other.GivenEntry &&
		s.ServedEntry == other.ServedEntry && s.DeliveryGeneration == other.DeliveryGeneration &&
		s.DeliveryPhase == other.DeliveryPhase && s.DeliveryEntry == other.DeliveryEntry &&
		s.AssignmentRevision == other.AssignmentRevision
}

type heldEndingData struct {
	Kind   string        `json:"kind"`
	Cause  string        `json:"cause,omitempty"`
	Source SuspendSource `json:"source,omitempty"`
	Reason string        `json:"reason,omitempty"`
	Step   bool          `json:"step,omitempty"`
	Pause  int64         `json:"pause,omitempty"`
}

// HeldEnding is the ending a dispatched stop's claim is held for: none, a retirement, a
// suspension, or a project pause.
type HeldEnding struct{ data heldEndingData }

// RetiringRelaunch is a held retirement: an issue or tree close, or an operator's stop or close.
func RetiringRelaunch(cause string) HeldEnding {
	return HeldEnding{data: heldEndingData{Kind: "retirement", Cause: cause}}
}

// SuspendingRelaunch is the held suspension or pause request stands as.
func SuspendingRelaunch(request RequestSuspend) HeldEnding {
	kind := "suspension"
	if request.Pause != 0 {
		kind = "pause"
	}
	return HeldEnding{data: heldEndingData{Kind: kind, Source: request.By, Reason: request.Reason, Step: request.StepSuspend, Pause: request.Pause}}
}

func (h HeldEnding) Empty() bool { return h.data.Kind == "" || h.data.Kind == "none" }

func (h HeldEnding) Retirement() (string, bool) { return h.data.Cause, h.data.Kind == "retirement" }

func (h HeldEnding) Suspension() (RequestSuspend, bool) {
	request := RequestSuspend{By: h.data.Source, Reason: h.data.Reason, StepSuspend: h.data.Step, Pause: h.data.Pause}
	return request, h.data.Kind == "suspension" || h.data.Kind == "pause"
}

func (h HeldEnding) Validate() error {
	d := h.data
	switch d.Kind {
	case "", "none":
		if d.Cause != "" || d.Source != "" || d.Reason != "" || d.Step || d.Pause != 0 {
			return errors.New("relaunch hold: an empty hold carries an ending")
		}
	case "retirement":
		if d.Cause == "" || d.Source != "" || d.Reason != "" || d.Step || d.Pause != 0 {
			return errors.New("relaunch hold: a retirement carries its cause alone")
		}
	case "suspension", "pause":
		sources := []SuspendSource{SuspendedByOperator, SuspendedByController, SuspendedByDaemon, SuspendedByReleased}
		if d.Cause != "" || !slices.Contains(sources, d.Source) || d.Step && d.Source != SuspendedByDaemon {
			return errors.New("relaunch hold: an invalid suspension")
		}
		if d.Kind == "pause" && (d.Pause <= 0 || d.Source != SuspendedByReleased) || d.Kind == "suspension" && d.Pause != 0 {
			return errors.New("relaunch hold: an invalid pause")
		}
	default:
		return fmt.Errorf("relaunch hold: unknown ending %q", d.Kind)
	}
	return nil
}

func (h HeldEnding) MarshalJSON() ([]byte, error) {
	if err := h.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(h.data)
}

func (h *HeldEnding) UnmarshalJSON(raw []byte) error {
	var d heldEndingData
	if err := json.Unmarshal(raw, &d); err != nil {
		return err
	}
	parsed := HeldEnding{data: d}
	if err := parsed.Validate(); err != nil {
		return err
	}
	*h = parsed
	return nil
}

// RelaunchRefusal is the proof that no stop of the attempt was sent.
type RelaunchRefusal struct {
	Prepared bool                         `json:"prepared,omitempty"`
	NoSend   *runtime.RelaunchNoSendProof `json:"noSend,omitempty"`
	Reason   string                       `json:"reason"`
}

// RelaunchAttempt is one durable same-session relaunch of a claim.
type RelaunchAttempt struct {
	ID               string                   `json:"id"`
	Claim            claim.Token              `json:"claim"`
	Project          string                   `json:"project"`
	TreeEpoch        uint64                   `json:"treeEpoch"`
	Role             claim.Role               `json:"role"`
	Generation       uint64                   `json:"generation"`
	Target           runtime.Locator          `json:"target"`
	Session          string                   `json:"session"`
	SessionFile      string                   `json:"sessionFile,omitempty"`
	CreatedAt        time.Time                `json:"createdAt"`
	Prior            RelaunchAllowance        `json:"prior"`
	Cause            string                   `json:"cause"`
	MayReplacePod    bool                     `json:"mayReplacePod,omitempty"`
	Plan             runtime.RelaunchStopPlan `json:"plan"`
	Phase            RelaunchPhase            `json:"phase"`
	DispatchID       string                   `json:"dispatchId,omitempty"`
	DispatchSequence uint64                   `json:"dispatchSequence,omitempty"`
	Evidence         *runtime.Observation     `json:"evidence,omitempty"`
	Refusal          *RelaunchRefusal         `json:"refusal,omitempty"`
	Held             HeldEnding               `json:"held"`
	Standing         RelaunchStanding         `json:"standing"`
	AppliedAt        time.Time                `json:"appliedAt,omitzero"`
	Continuation     RelaunchContinuation     `json:"continuation"`
}

// NewRelaunchAttempt is a prepared attempt of c's running process under plan.
func NewRelaunchAttempt(id string, c Claim, plan runtime.RelaunchStopPlan, cause string, at time.Time) (RelaunchAttempt, error) {
	if c.Locator == nil {
		return RelaunchAttempt{}, errors.New("relaunch attempt: the claim records no process")
	}
	a := RelaunchAttempt{ID: id, Claim: c.Token, Project: c.Project, TreeEpoch: c.TreeEpoch, Role: c.Role,
		Generation: c.Generation, Target: *cloneLocator(c.Locator), Session: c.Session, SessionFile: c.SessionFile,
		CreatedAt: at.UTC().Truncate(time.Microsecond), Prior: RelaunchAllowance{At: c.LastRelaunch, Generation: c.LastRelaunchGeneration},
		Cause: cause, MayReplacePod: plan.Data().MayReplacePod, Plan: plan, Phase: RelaunchPrepared,
		Standing: RelaunchStandingOf(c), Continuation: RelaunchContinuation{State: ContinuationNone}}
	return a, a.Validate()
}

// Validate refuses an attempt no phase admits.
func (a RelaunchAttempt) Validate() error {
	if a.ID == "" || a.Claim == "" || a.Project == "" || a.Role == "" || a.Generation == 0 || a.Session == "" || a.CreatedAt.IsZero() || a.Cause == "" {
		return errors.New("relaunch attempt: no identity, target, session, cause or creation time")
	}
	if err := a.Target.Validate(); err != nil {
		return err
	}
	if err := a.Plan.Validate(); err != nil {
		return err
	}
	d := a.Plan.Data()
	if a.Target.Claim != a.Claim || d.AttemptID != a.ID || d.Role != a.Role || d.Generation != a.Generation ||
		!sameRelaunchTarget(d.Target, a.Target) || d.MayReplacePod != a.MayReplacePod {
		return errors.New("relaunch attempt: the frozen stop names another target")
	}
	if err := a.Held.Validate(); err != nil {
		return err
	}
	if a.Evidence != nil && !sameRelaunchTarget(a.Target, a.Evidence.Locator) {
		return errors.New("relaunch attempt: its evidence is of another process")
	}
	if (a.DispatchID == "") != (a.DispatchSequence == 0) || d.DispatchID != a.DispatchID || d.DispatchSequence != a.DispatchSequence {
		return errors.New("relaunch attempt: its dispatch and its frozen stop disagree")
	}
	switch a.Phase {
	case RelaunchPrepared:
		if a.DispatchSequence != 0 || a.Refusal != nil || !a.AppliedAt.IsZero() || a.Continuation.State != ContinuationNone || !a.Held.Empty() {
			return errors.New("relaunch attempt: a prepared attempt carries a dispatch or an outcome")
		}
	case RelaunchDispatching:
		if a.DispatchSequence == 0 || a.Refusal != nil || !a.AppliedAt.IsZero() || a.Continuation.State != ContinuationNone {
			return errors.New("relaunch attempt: a dispatching attempt carries an outcome or no dispatch")
		}
	case RelaunchRefusedPhase:
		if a.Refusal == nil || a.Evidence != nil || a.AppliedAt.IsZero() || a.Continuation.State != ContinuationNone {
			return errors.New("relaunch attempt: a refusal carries no proof, or an end")
		}
	case RelaunchEndedPhase:
		if a.Evidence == nil || !endedObservation(*a.Evidence) || a.Refusal != nil || a.AppliedAt.IsZero() {
			return errors.New("relaunch attempt: an end carries no verified end of its original target")
		}
	default:
		return fmt.Errorf("relaunch attempt: unknown phase %q", a.Phase)
	}
	c := a.Continuation
	switch c.State {
	case ContinuationNone, ContinuationQueued:
		if c.Generation != 0 || c.Incarnation != "" {
			return errors.New("relaunch attempt: an unreserved continuation names a launch")
		}
	case ContinuationReserved:
		if c.Generation <= a.Generation || c.Incarnation != "" {
			return errors.New("relaunch attempt: a reservation names no later launch, or a process")
		}
	case ContinuationStarted:
		if c.Generation <= a.Generation || c.Incarnation == "" {
			return errors.New("relaunch attempt: a started continuation names no successor")
		}
	case ContinuationCanceled:
		if c.Incarnation != "" {
			return errors.New("relaunch attempt: a canceled continuation names a successor")
		}
	default:
		return fmt.Errorf("relaunch attempt: unknown continuation %q", c.State)
	}
	return nil
}

func (a RelaunchAttempt) Pending() bool {
	return a.Phase == RelaunchPrepared || a.Phase == RelaunchDispatching
}

func (a RelaunchAttempt) OwnsContinuation() bool {
	return a.Phase == RelaunchEndedPhase && (a.Continuation.State == ContinuationQueued || a.Continuation.State == ContinuationReserved)
}

// OwnsClaim is whether the attempt still owns its claim's process or launch, so no other write may
// change them and no second attempt may replace it.
func (a RelaunchAttempt) OwnsClaim() bool { return a.Pending() || a.OwnsContinuation() }

// Clone is a, sharing no pointer with it.
func (a RelaunchAttempt) Clone() RelaunchAttempt {
	a.Target = *cloneLocator(&a.Target)
	if a.Evidence != nil {
		o := *a.Evidence
		o.Locator = *cloneLocator(&o.Locator)
		a.Evidence = &o
	}
	if a.Refusal != nil {
		r := *a.Refusal
		if r.NoSend != nil {
			proof := *r.NoSend
			r.NoSend = &proof
		}
		a.Refusal = &r
	}
	return a
}

// WithHeldEnding is a's held ending after the machine changes it: a retirement sticks.
func (a RelaunchAttempt) WithHeldEnding(h HeldEnding) RelaunchAttempt {
	if _, retiring := a.Held.Retirement(); !retiring {
		a.Held = h
	}
	return a
}

// IndependentEnd is whether o establishes a cause of the original target's end that the attempt's
// own stop did not make. A terminal pod or container is the controller's own pod action where
// that subaction is armed.
func (a RelaunchAttempt) IndependentEnd(o runtime.Observation) bool {
	return o.OutOfMemory || o.Cause.Kind != "" || o.EndReading != "" || o.Displaced ||
		o.EndSource != "" && o.EndSource != runtime.ProcessEndUnknown && !a.Plan.Data().PodSuspension
}

// WithEvidence keeps o where it is of the original target, never letting a generic later read
// erase a structured end.
func (a RelaunchAttempt) WithEvidence(o runtime.Observation) (RelaunchAttempt, error) {
	if !sameRelaunchTarget(a.Target, o.Locator) {
		return a, errors.New("relaunch evidence: the observation is of another process")
	}
	if held := a.Evidence; held != nil && endedObservation(*held) {
		if !endedObservation(o) {
			return a, nil
		}
		o.OutOfMemory = o.OutOfMemory || held.OutOfMemory
		o.Displaced = o.Displaced || held.Displaced
		if held.Cause.Kind != "" {
			o.Cause = held.Cause
		}
		if held.EndReading != "" {
			o.EndReading = held.EndReading
		}
		if held.EndSource != "" && held.EndSource != runtime.ProcessEndUnknown {
			o.EndSource = held.EndSource
		}
		if held.PodEnd != "" {
			o.PodEnd = held.PodEnd
		}
	}
	o.Locator = *cloneLocator(&o.Locator)
	a.Evidence = &o
	return a, nil
}

func relaunchRefused(format string, args ...any) error {
	return &RowRefusedError{Rule: RuleRelaunchFence, Err: fmt.Errorf(format, args...)}
}

// BeginAttempt decides a Begin over the stored claim and the attempt its store holds, if any.
func BeginAttempt(held *RelaunchAttempt, stored Claim, next RelaunchAttempt) (RelaunchAttempt, AttemptDisposition, error) {
	if err := next.Validate(); err != nil {
		return RelaunchAttempt{}, AttemptSuperseded, relaunchRefused("begin the relaunch: %w", err)
	}
	if held != nil && (held.ID == next.ID || held.OwnsClaim()) {
		if held.ID == next.ID {
			return *held, AttemptAlreadyApplied, nil
		}
		return *held, AttemptSuperseded, nil
	}
	row := RelaunchStandingOf(stored)
	if next.Claim != stored.Token || next.Project != stored.Project || next.Phase != RelaunchPrepared ||
		!next.Standing.SameProcess(row) || !next.Standing.SameWork(row) ||
		!stored.LastRelaunch.Equal(next.Prior.At) || stored.LastRelaunchGeneration != next.Prior.Generation {
		return RelaunchAttempt{}, AttemptSuperseded, relaunchRefused("begin the relaunch of %s: its process, work or allowance changed", stored.Token)
	}
	return next, AttemptApplied, nil
}

// Dispatch durably authorizes one stop invocation under nonce. Only the controller's
// pod-suspension subaction may follow the frozen stop.
func (a RelaunchAttempt) Dispatch(nonce string, plan runtime.RelaunchStopPlan) (RelaunchAttempt, AttemptDisposition, error) {
	switch {
	case !a.Pending():
		return a, AttemptSuperseded, nil
	case nonce == "":
		return a, AttemptSuperseded, relaunchRefused("dispatch the relaunch of %s: no nonce", a.Claim)
	case a.DispatchID == nonce:
		return a, AttemptAlreadyApplied, nil
	case !sameFrozenRelaunchPlan(a.Plan, plan):
		return a, AttemptSuperseded, relaunchRefused("dispatch the relaunch of %s: the stop changed", a.Claim)
	case a.DispatchSequence >= math.MaxInt64:
		return a, AttemptSuperseded, &RowRefusedError{Rule: RuleBigintFit, Err: fmt.Errorf("dispatch the relaunch of %s: its sequence is exhausted", a.Claim)}
	}
	bound, err := plan.WithDispatch(nonce, a.DispatchSequence+1)
	if err != nil {
		return a, AttemptSuperseded, relaunchRefused("dispatch the relaunch of %s: %w", a.Claim, err)
	}
	a.Phase, a.DispatchID, a.DispatchSequence, a.Plan = RelaunchDispatching, nonce, a.DispatchSequence+1, bound
	return a, AttemptApplied, nil
}

// Record keeps original-target evidence of a pending attempt.
func (a RelaunchAttempt) Record(o runtime.Observation) (RelaunchAttempt, AttemptDisposition, error) {
	if !a.Pending() {
		return a, AttemptSuperseded, nil
	}
	next, err := a.WithEvidence(o)
	if err != nil {
		return a, AttemptSuperseded, relaunchRefused("record relaunch evidence of %s: %w", a.Claim, err)
	}
	return next, AttemptApplied, nil
}

// Hold saves the machine's held ending of a dispatched stop.
func (a RelaunchAttempt) Hold(ending HeldEnding) (RelaunchAttempt, AttemptDisposition, error) {
	if err := ending.Validate(); err != nil {
		return a, AttemptSuperseded, relaunchRefused("hold the relaunch ending of %s: %w", a.Claim, err)
	}
	if a.Phase != RelaunchDispatching {
		return a, AttemptSuperseded, nil
	}
	return a.WithHeldEnding(ending), AttemptApplied, nil
}

// SettledWrite is the claim write a settlement commits with its attempt.
type SettledWrite struct {
	Claim          Claim
	Delivery       *Delivery
	RetireDelivery string
}

// Settle decides a sealed settlement over the stored claim. A nil write is an attempt-only
// change; the store commits a non-nil one in the attempt's own transaction.
func (a RelaunchAttempt) Settle(stored Claim, settlement RelaunchSettlement) (RelaunchAttempt, *SettledWrite, AttemptDisposition, error) {
	if a.MatchesSettlement(settlement) {
		return a, nil, AttemptAlreadyApplied, nil
	}
	row := RelaunchStandingOf(stored)
	write := SettledWrite{}
	switch end := settlement.(type) {
	case RefusedRelaunch:
		proof := end.Proof
		valid := a.Phase == RelaunchPrepared && proof.Prepared && proof.NoSend == nil
		if p := proof.NoSend; p != nil {
			valid = !proof.Prepared && a.Phase == RelaunchDispatching && a.DispatchSequence == 1 &&
				p.DispatchSequence == 1 && p.AttemptID == a.ID && p.DispatchID == a.DispatchID
		}
		if !valid || proof.Reason == "" || end.At.IsZero() {
			return a, nil, AttemptSuperseded, nil
		}
		a.Phase, a.Refusal, a.Evidence, a.AppliedAt = RelaunchRefusedPhase, &proof, nil, end.At.UTC().Truncate(time.Microsecond)
		return a, nil, AttemptApplied, nil
	case EndedRelaunch:
		if !a.Pending() || !end.Expected.SameProcess(row) {
			return a, nil, AttemptSuperseded, nil
		}
		if end.At.IsZero() {
			return a, nil, AttemptSuperseded, relaunchRefused("end the relaunch of %s: no application time", a.Claim)
		}
		ended, err := a.WithEvidence(end.Observation)
		if err != nil || !endedObservation(*ended.Evidence) {
			return a, nil, AttemptSuperseded, relaunchRefused("end the relaunch of %s: no verified end of its original target", a.Claim)
		}
		a = ended.WithHeldEnding(end.Held)
		if cause, retiring := a.Held.Retirement(); retiring && (cause == "" || end.Next.State != StateRetired) {
			return a, nil, AttemptSuperseded, relaunchRefused("end the relaunch of %s: a held retirement settles retired", a.Claim)
		}
		if held, suspending := a.Held.Suspension(); suspending && held.Pause == 0 && (end.Next.State != StateSuspended || end.Next.SuspendedBy != held.By) {
			return a, nil, AttemptSuperseded, relaunchRefused("end the relaunch of %s: a held suspension settles suspended by its source", a.Claim)
		}
		continues := end.Continue && a.Phase == RelaunchDispatching && !a.IndependentEnd(*a.Evidence)
		a.Phase, a.AppliedAt = RelaunchEndedPhase, end.At.UTC().Truncate(time.Microsecond)
		a.Continuation = RelaunchContinuation{State: ContinuationNone}
		write = SettledWrite{Claim: end.Next, Delivery: end.Delivery, RetireDelivery: end.RetireDelivery}
		write.Claim.LastRelaunch, write.Claim.LastRelaunchGeneration = stored.LastRelaunch, stored.LastRelaunchGeneration
		if continues {
			write.Claim.LastRelaunch, write.Claim.LastRelaunchGeneration = a.AppliedAt, 0
			a.Continuation.State = ContinuationQueued
			if !a.Held.Empty() || !a.Standing.SameWork(end.Expected) {
				a.Continuation.State = ContinuationCanceled
			}
		}
	case ReservedRelaunch:
		if !a.OwnsContinuation() || !end.Expected.SameProcess(row) || end.Generation <= a.Continuation.Generation {
			return a, nil, AttemptSuperseded, nil
		}
		if end.Generation != stored.Generation+1 || end.Next.Generation != end.Generation || end.Next.Locator != nil ||
			end.Next.State != StateLaunching || len(end.Next.BootTokenHash) == 0 || end.At.IsZero() {
			return a, nil, AttemptSuperseded, relaunchRefused("reserve the relaunch's launch of %s: an invalid try", a.Claim)
		}
		write.Claim = end.Next
		write.Claim.LastRelaunch, write.Claim.LastRelaunchGeneration = stored.LastRelaunch, end.Generation
		a.Continuation = RelaunchContinuation{State: ContinuationReserved, Generation: end.Generation}
	case CanceledRelaunch:
		if !a.OwnsContinuation() || !end.Expected.SameProcess(row) || a.Continuation.Generation != end.ReservationGeneration {
			return a, nil, AttemptSuperseded, nil
		}
		write.Claim = end.Next
		a.Continuation.State = ContinuationCanceled
	default:
		return a, nil, AttemptSuperseded, relaunchRefused("settle the relaunch of %s: no settlement", a.Claim)
	}
	if write.Claim.Token != stored.Token || write.Claim.Project != stored.Project || write.Claim.Tree != stored.Tree || write.Claim.TreeEpoch != stored.TreeEpoch {
		return a, nil, AttemptSuperseded, relaunchRefused("settle the relaunch of %s: the claim's identity changed", a.Claim)
	}
	write.Claim.ContinuedFence = nil
	next, err := a.AfterClaimWrite(write.Claim)
	if err != nil {
		return a, nil, AttemptSuperseded, err
	}
	write.Claim.RelaunchAttempt = &next
	return next, &write, AttemptApplied, nil
}

// MatchesSettlement is whether a already holds settlement's outcome: its repeat is AlreadyApplied.
func (a RelaunchAttempt) MatchesSettlement(s RelaunchSettlement) bool {
	switch s := s.(type) {
	case RefusedRelaunch:
		return a.Phase == RelaunchRefusedPhase
	case EndedRelaunch:
		return a.Phase == RelaunchEndedPhase
	case ReservedRelaunch:
		return a.Phase == RelaunchEndedPhase && a.Continuation.State == ContinuationReserved && a.Continuation.Generation == s.Generation
	case CanceledRelaunch:
		return a.Phase == RelaunchEndedPhase && a.Continuation.State == ContinuationCanceled && a.Continuation.Generation == s.ReservationGeneration
	}
	return false
}

// ApplyClaimWrite is the one rule of an ordinary claim write over the attempt its claim holds,
// nil for none: a write may not move the process or launch an attempt owns unless it carries
// that attempt's Continued fence or is the attempt's own settlement; a fence starts the reserved
// continuation; a write into a gone state cancels a queued or reserved one.
func ApplyClaimWrite(held *RelaunchAttempt, c Claim, settlement bool) (*RelaunchAttempt, error) {
	if held == nil {
		if c.ContinuedFence != nil {
			return nil, relaunchRefused("put claim %s: its relaunch reservation is gone", c.Token)
		}
		return nil, nil
	}
	a := held.Clone()
	if !settlement && c.ContinuedFence == nil {
		moved := func(generation uint64, locator bool) bool {
			return c.Generation != generation || (c.Locator != nil) != locator
		}
		switch {
		case a.Pending() && (moved(a.Generation, true) || !sameRelaunchTarget(*c.Locator, a.Target)):
			return nil, relaunchRefused("put claim %s: relaunch attempt %s still owns its process", c.Token, a.ID)
		case a.OwnsContinuation() && a.Continuation.State == ContinuationQueued && moved(a.Generation, false),
			a.OwnsContinuation() && a.Continuation.State == ContinuationReserved && moved(a.Continuation.Generation, false):
			return nil, relaunchRefused("put claim %s: relaunch attempt %s still owns its launch", c.Token, a.ID)
		}
	}
	next, err := a.AfterClaimWrite(c)
	if err != nil {
		return nil, err
	}
	return &next, nil
}

// AfterClaimWrite is a after the claim write c lands: c's Continued fence starts the reserved
// continuation (a repeat of the same successor changes nothing), and a write into a gone state
// cancels a continuation still queued or reserved. The store applies it to the locked row and
// the machine to the attempt it holds.
func (a RelaunchAttempt) AfterClaimWrite(c Claim) (RelaunchAttempt, error) {
	if f := c.ContinuedFence; f != nil {
		mismatch := func() (RelaunchAttempt, error) {
			return a, relaunchRefused("the continuation no longer holds launch reservation %d", f.ReservationGeneration)
		}
		if a.ID != f.AttemptID || a.Phase != RelaunchEndedPhase || f.ReservationGeneration == 0 ||
			f.ReservationGeneration != f.SuccessorGeneration || f.SuccessorIncarnation == "" {
			return mismatch()
		}
		switch a.Continuation.State {
		case ContinuationReserved:
			if a.Continuation.Generation != f.ReservationGeneration {
				return mismatch()
			}
			a.Continuation = RelaunchContinuation{State: ContinuationStarted, Generation: f.SuccessorGeneration, Incarnation: f.SuccessorIncarnation}
		case ContinuationStarted:
			if a.Continuation.Generation != f.SuccessorGeneration || a.Continuation.Incarnation != f.SuccessorIncarnation {
				return mismatch()
			}
		default:
			return mismatch()
		}
	}
	if a.OwnsContinuation() && IsGone(c.State) {
		a.Continuation.State = ContinuationCanceled
	}
	return a, nil
}

func sameRelaunchTarget(a, b runtime.Locator) bool {
	return a.Runtime == b.Runtime && a.Claim == b.Claim && a.Incarnation == b.Incarnation &&
		(a.Tmux == nil) == (b.Tmux == nil) && (a.Tmux == nil || *a.Tmux == *b.Tmux) &&
		(a.Sandbox == nil) == (b.Sandbox == nil) && (a.Sandbox == nil || *a.Sandbox == *b.Sandbox)
}

func sameFrozenRelaunchPlan(held, next runtime.RelaunchStopPlan) bool {
	a, b := held.Data(), next.Data()
	if !sameRelaunchTarget(a.Target, b.Target) || a.PodSuspension && !b.PodSuspension {
		return false
	}
	a.Target, b.Target = runtime.Locator{}, runtime.Locator{}
	a.DispatchID, b.DispatchID, a.DispatchSequence, b.DispatchSequence = "", "", 0, 0
	a.PodSuspension, b.PodSuspension = false, false
	return a == b
}

func endedObservation(o runtime.Observation) bool {
	return o.Kind == runtime.Gone || o.Kind == runtime.NotRecordedProcess
}

// AttemptDisposition is a store's answer to an attempt operation.
type AttemptDisposition string

const (
	AttemptApplied        AttemptDisposition = "applied"
	AttemptAlreadyApplied AttemptDisposition = "already_applied"
	AttemptSuperseded     AttemptDisposition = "superseded"
	AttemptMissing        AttemptDisposition = "missing"
)

// AttemptWrite is a store's answer with the attempt and the claim it stores after the operation.
type AttemptWrite struct {
	Disposition AttemptDisposition
	Attempt     RelaunchAttempt
	Claim       *Claim
}

func (w AttemptWrite) Confirmed() bool {
	return w.Disposition == AttemptApplied || w.Disposition == AttemptAlreadyApplied
}

// RelaunchSettlement is sealed: RefusedRelaunch, EndedRelaunch, ReservedRelaunch, CanceledRelaunch.
type RelaunchSettlement interface{ relaunchSettlement() }

type RefusedRelaunch struct {
	Proof RelaunchRefusal
	At    time.Time
}

type EndedRelaunch struct {
	Expected       RelaunchStanding
	Observation    runtime.Observation
	Next           Claim
	Delivery       *Delivery
	RetireDelivery string
	Held           HeldEnding
	Continue       bool
	At             time.Time
}

type ReservedRelaunch struct {
	Expected   RelaunchStanding
	Next       Claim
	Generation uint64
	At         time.Time
}

type CanceledRelaunch struct {
	Expected              RelaunchStanding
	Next                  Claim
	ReservationGeneration uint64
	At                    time.Time
}

func (RefusedRelaunch) relaunchSettlement()  {}
func (EndedRelaunch) relaunchSettlement()    {}
func (ReservedRelaunch) relaunchSettlement() {}
func (CanceledRelaunch) relaunchSettlement() {}
