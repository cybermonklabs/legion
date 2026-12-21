package leancopy

import (
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
)

// The type numbers of the copy's round trip (Cores/Notice/Link.lean).
const (
	KindLimits uint32 = iota
	KindTarget
	KindHolder
	KindNotice
	KindState
	KindEvent
	KindEffect
)

// Names numbers the core's id and role strings in the order it first meets them: the one-to-one map
// onto the model's numbers (Cores/Notice/State.lean), under which the core's comparisons of ids and
// roles, which are equality alone, answer as the model's do.
type Names struct {
	number map[string]int64
}

// Number is s's number, a new one where s is new.
func (n *Names) Number(s string) int64 {
	if n.number == nil {
		n.number = map[string]int64{}
	}
	v, ok := n.number[s]
	if !ok {
		v = int64(len(n.number))
		n.number[s] = v
	}
	return v
}

// The copy's types as its bytes carry them: each id and role is its number (Names), and each field
// keeps the name of the core's field it carries, so a comparison names the core's field.

type Target struct {
	Controller bool
	Role       int64
}

type Holder = notice.Holder

type Notice struct {
	ID       int64
	To       Target
	Kind     notice.Kind
	Created  int64
	Attempts int64
	Sent     int64
	Awaiting bool
	LiveOnly bool
}

type RoleHolder struct {
	Role   int64
	Holder Holder
}

type State struct {
	Notices    []Notice
	Holders    []RoleHolder
	Controller Holder
	Now        int64
}

type Event struct {
	Kind       notice.EventKind
	At         int64
	ID         int64
	Target     Target
	NoticeKind notice.Kind
	Attempt    int64
	Outcome    notice.Outcome
	Holder     Holder
	LiveOnly   bool
}

type Effect struct {
	Kind    notice.EffectKind
	ID      int64
	Role    int64
	Attempt int64
	KeepFor int64
	Target  Target
}

func (n *Names) Target(t notice.Target) Target {
	if t.Controller() {
		return Target{Controller: true}
	}
	return Target{Role: n.Number(t.Role())}
}

func (n *Names) Notice(x notice.Notice) Notice {
	return Notice{ID: n.Number(x.ID), To: n.Target(x.To), Kind: x.Kind, Created: int64(x.Created), Attempts: x.Attempts,
		Sent: int64(x.Sent), Awaiting: x.Awaiting, LiveOnly: x.LiveOnly}
}

func (n *Names) State(s notice.State) State {
	w := State{Controller: s.Controller, Now: int64(s.Now)}
	for _, x := range s.Notices {
		w.Notices = append(w.Notices, n.Notice(x))
	}
	for _, p := range s.Holders {
		w.Holders = append(w.Holders, RoleHolder{Role: n.Number(p.Role), Holder: p.Holder})
	}
	return w
}

func (n *Names) Event(e notice.Event) Event {
	w := Event{Kind: e.Kind, At: int64(e.At)}
	switch e.Kind {
	case notice.EventRaise:
		w.ID, w.Target, w.NoticeKind, w.LiveOnly = n.Number(e.ID), n.Target(e.Target), e.NoticeKind, e.LiveOnly
	case notice.EventResult:
		w.ID, w.Attempt, w.Outcome = n.Number(e.ID), e.Attempt, e.Outcome
	case notice.EventHolder:
		w.Target, w.Holder = n.Target(e.Target), e.Holder
	case notice.EventExpired, notice.EventTaken:
		w.ID, w.Target = n.Number(e.ID), n.Target(e.Target)
	case notice.EventWithdrawUnsent:
		w.ID = n.Number(e.ID)
	}
	return w
}

func (n *Names) Effect(f notice.Effect) Effect {
	w := Effect{Kind: f.Kind, ID: n.Number(f.ID)}
	switch f.Kind {
	case notice.Deliver:
		w.Role, w.Attempt, w.KeepFor = n.Number(f.Role), f.Attempt, int64(f.KeepFor)
	case notice.Start:
		w.Target = n.Target(f.Target)
	case notice.Escalate:
		w.Attempt, w.KeepFor = f.Attempt, int64(f.KeepFor)
	}
	return w
}

// Effects is nil for no effects, as the decoded answer of the copy is.
func (n *Names) Effects(fs []notice.Effect) []Effect {
	var out []Effect
	for _, f := range fs {
		out = append(out, n.Effect(f))
	}
	return out
}

// EncodeRun is the state the copy loads: the limits, then the state.
func EncodeRun(l notice.Limits, s State) []byte {
	var w leancodec.Writer
	PutLimits(&w, l)
	PutState(&w, s)
	return w.Bytes()
}

func EncodeEvent(e Event) []byte {
	var w leancodec.Writer
	PutEvent(&w, e)
	return w.Bytes()
}

// EncodeStep is what the copy's step answers: the next state, then the effects.
func EncodeStep(s State, effects []Effect) []byte {
	var w leancodec.Writer
	PutState(&w, s)
	leancodec.List(&w, effects, PutEffect)
	return w.Bytes()
}

func DecodeStep(b []byte) (State, []Effect, error) {
	r := leancodec.NewReader(b)
	s := GetState(r)
	effects := leancodec.ReadList(r, GetEffect)
	return s, effects, r.Done()
}

// EncodeCarrierEvent writes the tagged input of the carrier comparison. Failure carries its own
// notice ID and carrier; it is not an Envoy result for that notice.
func (n *Names) EncodeCarrierEvent(e notice.CarrierEvent) []byte {
	var w leancodec.Writer
	if f := e.Failure(); f.Carrier != "" {
		w.Nat(1)
		w.Nat(n.Number(f.ID))
		carrierKinds.put(&w, f.Carrier)
		w.Nat(int64(e.Event().At))
	} else {
		w.Nat(0)
		PutEvent(&w, n.Event(e.Event()))
	}
	return w.Bytes()
}

// EncodeCarrierResult writes the carrier comparison's next state, effects, and optional outage
// contribution, in that order.
func (n *Names) EncodeCarrierResult(r notice.CarrierResult) []byte {
	var w leancodec.Writer
	PutState(&w, n.State(r.State))
	leancodec.List(&w, r.Effects, func(w *leancodec.Writer, f notice.Effect) { PutEffect(w, n.Effect(f)) })
	if r.Outage.Carrier == "" {
		w.Nat(0)
	} else {
		w.Nat(1)
		w.Nat(n.Number(r.Outage.ID))
		carrierKinds.put(&w, r.Outage.Carrier)
	}
	return w.Bytes()
}

// tags numbers each value of an enumeration in the order the model's inductive declares it. A value
// it does not hold writes a tag the copy refuses.
type tags[T comparable] []T

func (ts tags[T]) put(w *leancodec.Writer, v T) {
	for i, t := range ts {
		if t == v {
			w.Nat(int64(i))
			return
		}
	}
	w.Nat(int64(len(ts)))
}

func (ts tags[T]) get(r *leancodec.Reader, what string) T {
	var zero T
	i := r.Nat()
	if r.Err() != nil {
		return zero
	}
	if i >= int64(len(ts)) {
		r.Refuse("leancopy: %d is no %s", i, what)
		return zero
	}
	return ts[i]
}

type noticeMode struct {
	kind     notice.Kind
	liveOnly bool
}

var (
	modes        = tags[noticeMode]{{notice.Plain, false}, {notice.Upgrade, false}, {notice.Plain, true}, {notice.Upgrade, true}}
	holderStates = tags[notice.HolderState]{notice.Running, notice.Startable, notice.NotStartable, notice.Suspended,
		notice.NotAdmitted, notice.HolderNone}
	refusals   = tags[notice.Refusal]{notice.RefusedMode, notice.RefusedDenied, notice.RefusedMessage}
	outcomes   = tags[notice.OutcomeKind]{notice.Stored, notice.Held, notice.Refused, notice.Failed}
	eventKinds = tags[notice.EventKind]{notice.EventRaise, notice.EventResult, notice.EventHolder, notice.EventTick,
		notice.EventExpired, notice.EventTaken, notice.EventWithdrawUnsent}
	effectKinds  = tags[notice.EffectKind]{notice.Deliver, notice.Start, notice.Escalate, notice.Issue, notice.Alert}
	carrierKinds = tags[notice.Carrier]{notice.IssueCarrier, notice.AlertCarrier}
)

func PutLimits(w *leancodec.Writer, l notice.Limits) {
	w.Nat(int64(l.Keep))
	w.Nat(int64(l.Lag))
	w.Nat(int64(l.Grain))
}

func GetLimits(r *leancodec.Reader) notice.Limits {
	keep := core.Time(r.Nat())
	lag := core.Time(r.Nat())
	return notice.Limits{Keep: keep, Lag: lag, Grain: core.Time(r.Nat())}
}

func MarkLimits(p int64, l notice.Limits) notice.Limits {
	return notice.Limits{Keep: l.Keep + core.Time(p+1), Lag: l.Lag + core.Time(p+2), Grain: l.Grain + core.Time(p+3)}
}

func PutTarget(w *leancodec.Writer, t Target) {
	if t.Controller {
		w.Nat(1)
		return
	}
	w.Nat(0)
	w.Nat(t.Role)
}

func GetTarget(r *leancodec.Reader) Target {
	tag := r.Nat()
	switch {
	case r.Err() != nil:
	case tag == 0:
		return Target{Role: r.Nat()}
	case tag == 1:
		return Target{Controller: true}
	default:
		r.Refuse("leancopy: %d is no target", tag)
	}
	return Target{}
}

func MarkTarget(p int64, t Target) Target {
	if t.Controller {
		return t
	}
	return Target{Role: t.Role + p + 1}
}

func PutHolder(w *leancodec.Writer, h Holder) {
	holderStates.put(w, h.State)
	w.Bool(h.Eligible)
	w.Bool(h.LiveEligible)
}

func GetHolder(r *leancodec.Reader) Holder {
	return Holder{State: holderStates.get(r, "holder state"), Eligible: r.Bool(), LiveEligible: r.Bool()}
}

func MarkHolder(p int64, h Holder) Holder {
	return Holder{State: h.State, Eligible: leancodec.MarkBool(p+2, h.Eligible), LiveEligible: leancodec.MarkBool(p+3, h.LiveEligible)}
}

func PutNotice(w *leancodec.Writer, x Notice) {
	w.Nat(x.ID)
	PutTarget(w, x.To)
	modes.put(w, noticeMode{x.Kind, x.LiveOnly})
	w.Nat(x.Created)
	w.Nat(x.Attempts)
	w.Nat(x.Sent)
	w.Bool(x.Awaiting)
}

func GetNotice(r *leancodec.Reader) Notice {
	id, target, mode := r.Nat(), GetTarget(r), modes.get(r, "notice mode")
	return Notice{ID: id, To: target, Kind: mode.kind, LiveOnly: mode.liveOnly, Created: r.Nat(),
		Attempts: r.Nat(), Sent: r.Nat(), Awaiting: r.Bool()}
}

func MarkNotice(p int64, x Notice) Notice {
	return Notice{ID: x.ID + p + 1, To: MarkTarget(p+2, x.To), Kind: x.Kind, Created: x.Created + p + 4,
		Attempts: x.Attempts + p + 5, Sent: x.Sent + p + 6, Awaiting: leancodec.MarkBool(p+7, x.Awaiting), LiveOnly: x.LiveOnly}
}

func putRoleHolder(w *leancodec.Writer, h RoleHolder) {
	w.Nat(h.Role)
	PutHolder(w, h.Holder)
}

func getRoleHolder(r *leancodec.Reader) RoleHolder {
	return RoleHolder{Role: r.Nat(), Holder: GetHolder(r)}
}

func markRoleHolder(p int64, h RoleHolder) RoleHolder {
	return RoleHolder{Role: h.Role + p + 1, Holder: MarkHolder(p+2, h.Holder)}
}

func PutState(w *leancodec.Writer, s State) {
	leancodec.List(w, s.Notices, PutNotice)
	leancodec.List(w, s.Holders, putRoleHolder)
	PutHolder(w, s.Controller)
	w.Nat(s.Now)
}

func GetState(r *leancodec.Reader) State {
	return State{Notices: leancodec.ReadList(r, GetNotice), Holders: leancodec.ReadList(r, getRoleHolder),
		Controller: GetHolder(r), Now: r.Nat()}
}

func MarkState(p int64, s State) State {
	return State{Notices: leancodec.MarkList(p+1, s.Notices, MarkNotice), Holders: leancodec.MarkList(p+2, s.Holders, markRoleHolder),
		Controller: MarkHolder(p+3, s.Controller), Now: s.Now + p + 4}
}

func putOutcome(w *leancodec.Writer, o notice.Outcome) {
	outcomes.put(w, o.Kind)
	if o.Kind == notice.Refused {
		refusals.put(w, o.Why)
	}
}

func getOutcome(r *leancodec.Reader) notice.Outcome {
	o := notice.Outcome{Kind: outcomes.get(r, "outcome")}
	if o.Kind == notice.Refused {
		o.Why = refusals.get(r, "refusal")
	}
	return o
}

func PutEvent(w *leancodec.Writer, e Event) {
	eventKinds.put(w, e.Kind)
	switch e.Kind {
	case notice.EventRaise:
		w.Nat(e.ID)
		PutTarget(w, e.Target)
		modes.put(w, noticeMode{e.NoticeKind, e.LiveOnly})
	case notice.EventResult:
		w.Nat(e.ID)
		w.Nat(e.Attempt)
		putOutcome(w, e.Outcome)
	case notice.EventHolder:
		PutTarget(w, e.Target)
		PutHolder(w, e.Holder)
	case notice.EventExpired, notice.EventTaken:
		w.Nat(e.ID)
		PutTarget(w, e.Target)
	case notice.EventWithdrawUnsent:
		w.Nat(e.ID)
	}
	w.Nat(e.At)
}

func GetEvent(r *leancodec.Reader) Event {
	e := Event{Kind: eventKinds.get(r, "event kind")}
	switch e.Kind {
	case notice.EventRaise:
		e.ID, e.Target = r.Nat(), GetTarget(r)
		mode := modes.get(r, "notice mode")
		e.NoticeKind, e.LiveOnly = mode.kind, mode.liveOnly
	case notice.EventResult:
		e.ID, e.Attempt, e.Outcome = r.Nat(), r.Nat(), getOutcome(r)
	case notice.EventHolder:
		e.Target, e.Holder = GetTarget(r), GetHolder(r)
	case notice.EventExpired, notice.EventTaken:
		e.ID, e.Target = r.Nat(), GetTarget(r)
	case notice.EventWithdrawUnsent:
		e.ID = r.Nat()
	}
	e.At = r.Nat()
	return e
}

func MarkEvent(p int64, e Event) Event {
	switch e.Kind {
	case notice.EventRaise:
		e.ID, e.Target, e.At = e.ID+p+1, MarkTarget(p+2, e.Target), e.At+p+4
	case notice.EventResult:
		e.ID, e.Attempt, e.At = e.ID+p+1, e.Attempt+p+2, e.At+p+4
	case notice.EventHolder:
		e.Target, e.Holder, e.At = MarkTarget(p+1, e.Target), MarkHolder(p+2, e.Holder), e.At+p+3
	case notice.EventTick:
		e.At += p + 1
	case notice.EventExpired, notice.EventTaken:
		e.ID, e.Target, e.At = e.ID+p+1, MarkTarget(p+2, e.Target), e.At+p+3
	case notice.EventWithdrawUnsent:
		e.ID, e.At = e.ID+p+1, e.At+p+2
	}
	return e
}

func PutEffect(w *leancodec.Writer, f Effect) {
	effectKinds.put(w, f.Kind)
	w.Nat(f.ID)
	switch f.Kind {
	case notice.Deliver:
		w.Nat(f.Role)
		w.Nat(f.Attempt)
		w.Nat(f.KeepFor)
	case notice.Start:
		PutTarget(w, f.Target)
	case notice.Escalate:
		w.Nat(f.Attempt)
		w.Nat(f.KeepFor)
	}
}

func GetEffect(r *leancodec.Reader) Effect {
	f := Effect{Kind: effectKinds.get(r, "effect kind"), ID: r.Nat()}
	switch f.Kind {
	case notice.Deliver:
		f.Role, f.Attempt, f.KeepFor = r.Nat(), r.Nat(), r.Nat()
	case notice.Start:
		f.Target = GetTarget(r)
	case notice.Escalate:
		f.Attempt, f.KeepFor = r.Nat(), r.Nat()
	}
	return f
}

func MarkEffect(p int64, f Effect) Effect {
	f.ID += p + 1
	switch f.Kind {
	case notice.Deliver:
		f.Role, f.Attempt, f.KeepFor = f.Role+p+2, f.Attempt+p+3, f.KeepFor+p+4
	case notice.Start:
		f.Target = MarkTarget(p+2, f.Target)
	case notice.Escalate:
		f.Attempt, f.KeepFor = f.Attempt+p+2, f.KeepFor+p+3
	}
	return f
}
