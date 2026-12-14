package daemon_test

import (
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

type routedStepFunc func(daemon.DeliveryLimits, daemon.DeliveryState, daemon.DeliveryEvent) (daemon.DeliveryState, []daemon.DeliveryEffect)

// routedFault names one wrong rule of the routing.
type routedFault string

const (
	// The planted faults of the comparison.
	dropMoot        routedFault = "the routing drops a delivery Moot"
	ownerCheckFirst routedFault = "the owner check runs before the work point of the delivery core"
	carryUnrouted   routedFault = "the NoticeCarried of a telling is not routed to the table"
	ordinaryCarryUnrouted routedFault = "the NoticeCarried of an ordinary notice is not routed to the table"
	carryTellingOnly routedFault = "a notice with a Telling skips its own owed obligation"
	// The controls of the fixed cases.
	openUnrouted  routedFault = "an Open passes out unrouted"
	closeUnrouted routedFault = "a Close passes out unrouted"
	workPointOut  routedFault = "a work point of the delivery core passes out"
	noticeUntold  routedFault = "a notice of the table passes out untold"
	restartClears routedFault = "a restart clears the table"
)

var everyRoutedFault = []routedFault{dropMoot, ownerCheckFirst, carryUnrouted, ordinaryCarryUnrouted, carryTellingOnly,
	openUnrouted, closeUnrouted, workPointOut, noticeUntold, restartClears}

// faultedStep is the copy of the routing with the wrong rule f in place of its right one.
func faultedStep(f routedFault) routedStepFunc { return routedCopy(f, nil) }

// routedCopy is a copy of StepDelivery's rules, built from the exported steps of both cores, with
// the wrong rule f in place of its right one; saw, where not nil, hears the name of each branch the
// copy takes. TestFaultedCopyIsTheStepWithoutItsFault pins routedCopy("", nil) to StepDelivery, so a
// faulted step differs from StepDelivery only where its fault does, and the branches the copy names
// are the step's.
func routedCopy(f routedFault, saw func(string)) routedStepFunc {
	if saw == nil {
		saw = func(string) {}
	}
	return func(l daemon.DeliveryLimits, s daemon.DeliveryState, e daemon.DeliveryEvent) (daemon.DeliveryState, []daemon.DeliveryEffect) {
		r := &faultedRouting{f: f, saw: saw, l: l, s: s}
		switch e.Kind {
		case daemon.DeliveryCoreEvent:
			at := r.deliver(e.Delivery)
			if e.Delivery.Kind == delivery.EventRestart {
				saw("restart to both")
				r.table(daemon.RestartEvent(at))
				if f == restartClears {
					r.s.Table.Entries = nil
				}
			}
		case daemon.DeliveryPointEvent:
			if e.Point.Kind != daemon.TablePoint {
				saw("point event that is no point")
				break
			}
			r.point(e.Point)
		default:
			saw("event of no kind")
		}
		return r.s, r.out
	}
}

type faultedRouting struct {
	f   routedFault
	saw func(string)
	l   daemon.DeliveryLimits
	s   daemon.DeliveryState
	out []daemon.DeliveryEffect
}

func (r *faultedRouting) deliver(e delivery.Event) core.Time {
	owed := r.s.Delivery.Owed
	d, out := delivery.Step(r.l.Delivery, r.s.Delivery, e)
	r.s.Delivery = d
	for _, f := range out {
		r.route(d.Now, f, owed)
	}
	return d.Now
}

func (r *faultedRouting) route(at core.Time, f delivery.Effect, owed []delivery.Owed) {
	switch {
	case f.Kind == delivery.EffectOpen && r.f != openUnrouted:
		r.saw("open to the table")
		r.table(daemon.OpenEvent(at, f.Open))
	case f.Kind == delivery.EffectClose && r.f != closeUnrouted:
		r.saw("close to the table")
		r.table(daemon.CloseEvent(at, f.Close))
	case f.Kind == delivery.EffectMoot && r.f == dropMoot:
	case f.Kind == delivery.EffectMoot:
		r.saw("moot to the table")
		id := daemon.ID{Kind: f.Moot.Kind, Subject: f.Moot.Subject, Episode: f.Moot.Episode}
		_, heldBefore := find(r.s.Table, id)
		held := len(r.s.Table.Entries)
		r.table(daemon.MootEvent(at, f.Moot))
		if len(r.s.Table.Entries) < held {
			r.saw("moot ends an entry")
		}
		if _, heldAfter := find(r.s.Table, id); heldBefore && heldAfter {
			r.saw("moot leaves its entry open")
		}
	case f.Kind == delivery.EffectNoticeCarried:
		i := slices.IndexFunc(r.s.Tellings, func(t daemon.Telling) bool { return t.Notice == f.NoticeCarried.Notice })
		if i < 0 {
			r.saw("notice carried of no telling")
		}
		oi := slices.IndexFunc(owed, func(o delivery.Owed) bool {
			return o.Kind == delivery.KindNotice && o.Subject == f.NoticeCarried.Notice
		})
		if oi >= 0 && r.f != ordinaryCarryUnrouted && !(i >= 0 && r.f == carryTellingOnly) {
			o := owed[oi]
			r.table(daemon.NoticeCarriedEvent(at, daemon.ID{Kind: o.Kind, Subject: o.Subject, Episode: o.Episode}))
		}
		if i < 0 {
			return
		}
		r.saw("telling carried to the table")
		ref := r.s.Tellings[i].Ref
		r.s.Tellings = slices.Delete(slices.Clone(r.s.Tellings), i, i+1)
		if len(r.s.Tellings) == 0 {
			r.s.Tellings = nil
		}
		if r.f != carryUnrouted {
			held := len(r.s.Table.Entries)
			r.table(daemon.NoticeCarriedEvent(at, ref))
			if len(r.s.Table.Entries) < held {
				r.saw("telling carried ends an entry")
			}
		}
	default:
		r.saw("delivery effect passes out")
		r.out = append(r.out, daemon.DeliveryEffect{Core: "delivery", Delivery: f})
	}
}

func (r *faultedRouting) pass(g daemon.TableEffect) {
	r.saw("table effect " + string(g.Kind) + " passes out")
	r.out = append(r.out, daemon.DeliveryEffect{Core: "table", Table: g})
}

func (r *faultedRouting) table(e daemon.TableEvent) {
	t, out := daemon.StepTable(r.l.Table, r.s.Table, e)
	r.s.Table = t
	for _, g := range out {
		r.pass(g)
	}
}

func (r *faultedRouting) ownerCheck(at core.Time, ref daemon.ID) {
	t, checked := daemon.StepTable(r.l.Table, r.s.Table, daemon.OwnerCheckEvent(at, ref))
	r.s.Table = t
	for _, h := range checked {
		if h.Kind == daemon.OwnerNotice && r.f != noticeUntold {
			r.saw("owner notice telling")
			r.tell(at, h.Ref, "owner", h.To)
			continue
		}
		r.pass(h)
	}
}

func (r *faultedRouting) point(e daemon.TableEvent) {
	at := e.At
	t, out := daemon.StepTable(r.l.Table, r.s.Table, e)
	r.s.Table = t
	if len(out) == 0 {
		r.saw("point the table ignores")
	}
	for _, g := range out {
		switch {
		case g.Kind == daemon.AtWorkPoint:
			if r.f == ownerCheckFirst {
				r.ownerCheck(at, g.Ref)
			}
			if (g.Ref.Kind == delivery.KindDeliver || g.Ref.Kind == delivery.KindNotice) && r.f != workPointOut {
				r.saw("work point to the delivery core")
				before := len(r.out)
				r.deliver(delivery.NewWorkPoint(at, g.Ref.Kind, g.Ref.Subject, g.Ref.Episode))
				if slices.ContainsFunc(r.out[before:], func(f daemon.DeliveryEffect) bool {
					return f.Core == "delivery" && f.Delivery.Kind == delivery.EffectPrompt
				}) {
					r.saw("work point resends a task")
				}
			} else {
				if g.Ref.Kind != delivery.KindDeliver && g.Ref.Kind != delivery.KindNotice {
					r.saw("work point of another core passes out")
				}
				r.pass(g)
			}
			if r.f != ownerCheckFirst {
				r.ownerCheck(at, g.Ref)
			}
		case g.Kind == daemon.OwnerNotice && r.f != noticeUntold:
			r.saw("owner notice telling")
			r.tell(at, g.Ref, "owner", g.To)
		case g.Kind == daemon.ControllerNotice && r.f != noticeUntold:
			r.saw("controller notice telling")
			r.tell(at, g.Ref, "controller", "")
		default:
			r.pass(g)
		}
	}
}

func (r *faultedRouting) tell(at core.Time, ref daemon.ID, who, to string) {
	id := "tell:" + who + ":" + ref.Kind + ":" + ref.Subject + ":" + strconv.FormatInt(ref.Episode, 10)
	if !slices.ContainsFunc(r.s.Tellings, func(t daemon.Telling) bool { return t.Notice == id }) {
		r.s.Tellings = append(slices.Clone(r.s.Tellings), daemon.Telling{Notice: id, Ref: ref})
	}
	r.deliver(delivery.NewNoticeReady(at, delivery.NoticeReady{Notice: id, To: to, Cause: who, Telling: true}))
}

// The copy of the routing with no wrong rule answers as StepDelivery after every event of the fixed
// routed sequences, so a faulted step differs from StepDelivery only through its fault; and each
// wrong rule changes an answer of the fixed sequences, so no fault passes unexercised.
func TestFaultedCopyIsTheStepWithoutItsFault(t *testing.T) {
	t.Parallel()
	copied := faultedStep("")
	for _, run := range fixedRoutedSequences() {
		s := run.start
		for i, e := range run.events {
			want, wantEffects := daemon.StepDelivery(run.limits, s, e)
			got, gotEffects := copied(run.limits, s, e)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotEffects, wantEffects) {
				t.Fatalf("seed %d, event %d, %+v: the copy of the routing answers otherwise than StepDelivery", run.seed, i, e)
			}
			s = want
		}
	}
	for _, f := range everyRoutedFault {
		if _, _, ok := firstRoutedChange(faultedStep(f)); !ok {
			t.Errorf("no fixed routed sequence has an event that %q changes", f)
		}
	}
}

// firstRoutedChange is the first fixed routed sequence and event at which step answers otherwise
// than StepDelivery, given the same state.
func firstRoutedChange(step routedStepFunc) (routedRun, int, bool) {
	for _, run := range fixedRoutedSequences() {
		s := run.start
		for i, e := range run.events {
			want, wantEffects := daemon.StepDelivery(run.limits, s, e)
			got, gotEffects := step(run.limits, s, e)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotEffects, wantEffects) {
				return run, i, true
			}
			s = want
		}
	}
	return routedRun{}, 0, false
}
