package notice_test

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"reflect"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/core/notice/leancopy"
)

type stepFunc func(notice.Limits, notice.State, notice.Event) (notice.State, []notice.Effect)

// run is one fixed sequence: its limits and its events, from the empty state.
type run struct {
	name   string
	limits notice.Limits
	events []notice.Event
}

var comparisonSeeds = []uint64{1, 2, 3, 5, 8, 13, 21, 34, 55, 89, 0x6532, 0x3570}

func tableRuns() []run {
	var out []run
	for _, r := range tableRows() {
		out = append(out, run{name: r.name, limits: r.limitsOf(), events: r.events})
	}
	return out
}

// runs are the fixed table rows and one sequence drawn from each fixed seed.
func runs() []run {
	out := tableRuns()
	for _, seed := range comparisonSeeds {
		out = append(out, sequence(seed))
	}
	return out
}

// sequence draws a run from seed: a keep and a lag each of 0, a few ms or an hour, a grain of 0, 1,
// 2 or a minute, and 300 events over four ids, three roles and the controller, whose times mostly
// rise and sometimes fall back, Envoy's dead letters and take receipts among them.
func sequence(seed uint64) run {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	keeps := []core.Time{0, 1, 5, 10, 3_600_000}
	grains := []core.Time{0, 1, 2, 60_000}
	l := notice.Limits{Keep: keeps[rng.IntN(len(keeps))], Lag: keeps[rng.IntN(len(keeps))], Grain: grains[rng.IntN(len(grains))]}
	ids := []string{"outbox/1", "outbox/2", "workflow/A/3", "table/4"}
	targets := []notice.Target{notice.RoleTarget("legion-a-architect"), notice.RoleTarget("legion-b-architect"),
		notice.RoleTarget("legion-a-tester"), notice.ControllerTarget}
	states := []notice.HolderState{notice.HolderNone, notice.Running, notice.Startable, notice.NotStartable,
		notice.Suspended, notice.NotAdmitted}
	outcomes := []notice.Outcome{{Kind: notice.Stored}, {Kind: notice.Held}, {Kind: notice.Failed},
		{Kind: notice.Refused, Why: notice.RefusedMode}, {Kind: notice.Refused, Why: notice.RefusedDenied},
		{Kind: notice.Refused, Why: notice.RefusedMessage}}
	kinds := []notice.Kind{notice.Plain, notice.Plain, notice.Upgrade}
	var at core.Time
	events := make([]notice.Event, 0, 300)
	for range 300 {
		if rng.IntN(10) == 0 {
			at = max(0, at-core.Time(rng.IntN(4)))
		} else {
			at += core.Time(rng.IntN(4)) * core.Time(1+rng.IntN(int(min(l.Bound(notice.ControllerTarget), 1_000_000))+1))
		}
		id, t := ids[rng.IntN(len(ids))], targets[rng.IntN(len(targets))]
		var e notice.Event
		switch rng.IntN(6) {
		case 0:
			e = notice.RaiseEvent(id, t, kinds[rng.IntN(len(kinds))], at)
		case 1:
			e = notice.ResultEvent(id, int64(rng.IntN(4)), outcomes[rng.IntN(len(outcomes))], at)
		case 2:
			e = notice.HolderEvent(t, notice.Holder{State: states[rng.IntN(len(states))], Eligible: rng.IntN(4) != 0}, at)
		case 3:
			e = notice.ExpiredEvent(id, t, at)
		case 4:
			e = notice.TakenEvent(id, t, at)
		default:
			e = notice.TickEvent(at)
		}
		events = append(events, e)
	}
	return run{name: fmt.Sprintf("seed %d", seed), limits: l, events: events}
}

func requireNoticeLean(t testing.TB) {
	t.Helper()
	if !leanlink.Available {
		if leanlink.Expected() {
			t.Fatal("the notice comparison requires the linked Lean copy")
		}
		t.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
	}
}

// Compare every fixed table row and seed, then exercise the comparison's negative and positive
// controls. A seeded run also compares a replay or fresh consecutive seeds for the requested time.
func TestStepAgreesWithLean(t *testing.T) {
	plan, err := noticeSeeds()
	if err != nil {
		t.Fatal(err)
	}
	requireNoticeLean(t)
	table := tableRuns()
	tableEvents := 0
	for _, r := range table {
		if i, diff := firstDifference(t, r, notice.Step); i >= 0 {
			t.Fatalf("%s: the Go step and the model differ first at %s", r.name, diff)
		}
		tableEvents += len(r.events)
	}
	seedEvents := 0
	for _, seed := range comparisonSeeds {
		seedEvents += compareNoticeSeed(t, seed, plan.failures)
	}
	t.Logf("notice fixed comparison: %d table runs (%d events) and %d seeds (%d events) agreed",
		len(table), tableEvents, len(comparisonSeeds), seedEvents)
	for _, f := range plantedFaults() {
		t.Run(f.name, func(t *testing.T) {
			r, want := firstChange(t, f.step)
			got, diff := firstDifference(t, r, f.step)
			if got != want {
				t.Fatalf("%s: the faulted step first differs from the model at event %d, want event %d, the first it changes\n%s",
					r.name, got, want, diff)
			}
			t.Logf("the comparison failed as planted: %s", diff)
		})
	}
	t.Run("a change of no behaviour", func(t *testing.T) {
		for _, r := range runs() {
			if i, diff := firstDifference(t, r, inFreshLists); i >= 0 {
				t.Fatalf("%s: a step that answers in lists of its own differs from the model at %s", r.name, diff)
			}
		}
	})
	if plan.extra && !t.Failed() {
		compareExtraNoticeSeeds(t, plan)
	}
}

// The deep run's target: the comparison over runs that new seeds draw.
func FuzzStepAgreesWithLean(f *testing.F) {
	requireNoticeLean(f)
	f.Add(uint64(0x6532))
	f.Fuzz(func(t *testing.T, seed uint64) {
		r := sequence(seed)
		if i, diff := firstDifference(t, r, notice.Step); i >= 0 {
			t.Fatalf("%s: the Go step and the model differ first at %s", r.name, diff)
		}
	})
}

// The comparison names the field or the effect where Go and the model first differ: a Go step whose
// new notices are sent 1 ms late differs first in that notice's Sent, one that publishes a delivery
// under the next attempt first in that effect's Attempt, and one whose publish leaves no wait for
// its answer first in that notice's Awaiting.
func TestComparisonNamesTheField(t *testing.T) {
	requireNoticeLean(t)
	for _, c := range []struct {
		fault string
		names string
	}{
		{"a raise is sent 1 ms late", `^State\.Notices\[\d+\]\.Sent$`},
		{"a delivery names the next attempt", `^effects\[\d+\]\.Attempt$`},
		{"a publish leaves no wait for its answer", `^State\.Notices\[\d+\]\.Awaiting$`},
		{"the keep asked is not floored to the grain", `^effects\[\d+\]\.KeepFor$`},
	} {
		t.Run(c.fault, func(t *testing.T) {
			i := slices.IndexFunc(plantedFaults(), func(f plantedFault) bool { return f.name == c.fault })
			f := plantedFaults()[i]
			r, want := firstChange(t, f.step)
			got, field := firstDifferingField(t, r, f.step)
			if got != want {
				t.Fatalf("%s: the comparison failed at event %d, want event %d, the first the fault changes", r.name, got, want)
			}
			if !regexp.MustCompile(c.names).MatchString(field) {
				t.Fatalf("%s: the comparison failed at event %d naming %q, not a field %s", r.name, got, field, c.names)
			}
		})
	}
}

// firstDifference runs r through step and through the model, both from the empty state, and
// compares the bytes of the whole next state and of the effects after each event. The bytes cannot
// tell a nil list from an empty one, so a Go list that is empty and not nil counts as a difference
// too. It answers the index of the first event at which they differ, -1 where none does, and there
// the first field of the state, or else of an effect, where they differ.
func firstDifference(t *testing.T, r run, step stepFunc) (int, string) {
	t.Helper()
	i, field, detail := compare(t, r, step)
	if i < 0 {
		return -1, ""
	}
	return i, fmt.Sprintf("event %d (%s): %s %s, after %+v under %+v", i, r.events[i].Kind, field, detail, r.events[i], r.limits)
}

func firstDifferingField(t *testing.T, r run, step stepFunc) (int, string) {
	t.Helper()
	i, field, _ := compare(t, r, step)
	return i, field
}

func compare(t *testing.T, r run, step stepFunc) (int, string, string) {
	t.Helper()
	var names leancopy.Names
	h, err := leancopy.Core.Load(leancopy.EncodeRun(r.limits, names.State(notice.State{})))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	var s notice.State
	for i, e := range r.events {
		next, effects := step(r.limits, s, e)
		got, err := h.Step(leancopy.EncodeEvent(names.Event(e)))
		if err != nil {
			t.Fatalf("%s, event %d, %+v: %v", r.name, i, e, err)
		}
		if list := emptyNotNil(next, effects); list != "" {
			return i, list, "is an empty list that is not nil in Go"
		}
		wantState, wantEffects := names.State(next), names.Effects(effects)
		if want := leancopy.EncodeStep(wantState, wantEffects); !bytes.Equal(got, want) {
			gotState, gotEffects, err := leancopy.DecodeStep(got)
			if err != nil {
				t.Fatalf("%s, event %d, %+v: the model's answer % x: %v", r.name, i, e, got, err)
			}
			field, goValue, leanValue := firstField("State", reflect.ValueOf(wantState), reflect.ValueOf(gotState))
			if field == "" {
				field, goValue, leanValue = firstField("effects", reflect.ValueOf(wantEffects), reflect.ValueOf(gotEffects))
			}
			return i, field, fmt.Sprintf("is %s in Go and %s in the model", goValue, leanValue)
		}
		s = next
	}
	return -1, "", ""
}

// firstField is the path of the first field where a and b differ, with their values; "" where they
// are equal.
func firstField(path string, a, b reflect.Value) (string, string, string) {
	switch a.Kind() {
	case reflect.Struct:
		for i := range a.NumField() {
			if f, x, y := firstField(path+"."+a.Type().Field(i).Name, a.Field(i), b.Field(i)); f != "" {
				return f, x, y
			}
		}
		return "", "", ""
	case reflect.Slice:
		for i := range min(a.Len(), b.Len()) {
			if f, x, y := firstField(fmt.Sprintf("%s[%d]", path, i), a.Index(i), b.Index(i)); f != "" {
				return f, x, y
			}
		}
		if a.Len() != b.Len() {
			return path, fmt.Sprintf("%d long", a.Len()), fmt.Sprintf("%d long", b.Len())
		}
		return "", "", ""
	}
	if !reflect.DeepEqual(a.Interface(), b.Interface()) {
		return path, fmt.Sprintf("%v", a.Interface()), fmt.Sprintf("%v", b.Interface())
	}
	return "", "", ""
}

// emptyNotNil names a list of the step's answer that is empty and not nil, "" where none is.
func emptyNotNil(s notice.State, effects []notice.Effect) string {
	switch {
	case s.Notices != nil && len(s.Notices) == 0:
		return "State.Notices"
	case s.Holders != nil && len(s.Holders) == 0:
		return "State.Holders"
	case effects != nil && len(effects) == 0:
		return "effects"
	}
	return ""
}

// firstChange is the first run and event at which step answers otherwise than Step, given the same
// state.
func firstChange(t *testing.T, step stepFunc) (run, int) {
	t.Helper()
	for _, r := range runs() {
		var s notice.State
		for i, e := range r.events {
			want, wantEffects := notice.Step(r.limits, s, e)
			got, gotEffects := step(r.limits, s, e)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotEffects, wantEffects) {
				return r, i
			}
			s = want
		}
	}
	t.Fatal("no fixed run has an event this fault changes")
	return run{}, 0
}

// plantedFault is a faulted Go step.
type plantedFault struct {
	name string
	step stepFunc
}

// plantedFaults are Go steps that each answer one rule otherwise.
func plantedFaults() []plantedFault {
	return []plantedFault{
		{"a raise is sent 1 ms late", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			next, effects := notice.Step(l, s, e)
			if e.Kind == notice.EventRaise && len(next.Notices) > len(s.Notices) {
				next.Notices = slices.Clone(next.Notices)
				next.Notices[len(next.Notices)-1].Sent++
			}
			return next, effects
		}},
		{"a delivery names the next attempt", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			next, effects := notice.Step(l, s, e)
			effects = slices.Clone(effects)
			for i := range effects {
				if effects[i].Kind == notice.Deliver {
					effects[i].Attempt++
				}
			}
			return next, effects
		}},
		{"a refusal drops the notice", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			next, effects := notice.Step(l, s, e)
			if e.Kind == notice.EventResult && e.Outcome.Kind == notice.Refused {
				var kept []notice.Effect
				for _, f := range effects {
					if f.ID != e.ID {
						kept = append(kept, f)
					}
				}
				return next, kept
			}
			return next, effects
		}},
		{"an upgrade notice goes to the controller", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			next, effects := notice.Step(l, s, e)
			effects = slices.Clone(effects)
			for i, f := range effects {
				if f.Kind == notice.Issue {
					effects[i] = notice.Effect{Kind: notice.Escalate, ID: f.ID, Attempt: 1}
				}
			}
			return next, effects
		}},
		{"the keep ends a millisecond late", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			return notice.Step(notice.Limits{Keep: l.Keep + 1, Lag: l.Lag, Grain: l.Grain}, s, e)
		}},
		{"the bound is the keep alone", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			return notice.Step(notice.Limits{Keep: l.Keep, Grain: l.Grain}, s, e)
		}},
		{"the keep asked is not floored to the grain", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			next, effects := notice.Step(l, s, e)
			effects = slices.Clone(effects)
			for i, f := range effects {
				if f.Kind != notice.Deliver && f.Kind != notice.Escalate {
					continue
				}
				for _, x := range next.Notices {
					if x.ID == f.ID {
						effects[i].KeepFor = max(0, x.Sent+l.Keep-next.Now)
					}
				}
			}
			return next, effects
		}},
		{"a failure publishes again with under one grain left", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			return notice.Step(notice.Limits{Keep: l.Keep, Lag: l.Lag, Grain: min(l.Grain, 1)}, s, e)
		}},
		{"a publish leaves no wait for its answer", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			next, effects := notice.Step(l, s, e)
			next.Notices = slices.Clone(next.Notices)
			for i := range next.Notices {
				next.Notices[i].Awaiting = false
			}
			return next, effects
		}},
		{"a notice awaiting its answer moves as if answered", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			s.Notices = slices.Clone(s.Notices)
			for i := range s.Notices {
				s.Notices[i].Awaiting = false
			}
			return notice.Step(l, s, e)
		}},
		{"a dead letter is read as a tick", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			if e.Kind == notice.EventExpired {
				e = notice.TickEvent(e.At)
			}
			return notice.Step(l, s, e)
		}},
		{"a 200 holder answer ends the notice", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			next, effects := notice.Step(l, s, e)
			if e.Kind == notice.EventResult && e.Outcome.Kind == notice.Stored {
				next.Notices = slices.DeleteFunc(slices.Clone(next.Notices), func(x notice.Notice) bool {
					return x.ID == e.ID && x.Attempts == e.Attempt
				})
			}
			return next, effects
		}},
		{"a take receipt is read as a tick", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			if e.Kind == notice.EventTaken {
				e = notice.TickEvent(e.At)
			}
			return notice.Step(l, s, e)
		}},
		{"the clock follows each event back", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			next, effects := notice.Step(l, s, e)
			next.Now = e.At
			return next, effects
		}},
		{"an empty notice list is not nil", func(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
			next, effects := notice.Step(l, s, e)
			if next.Notices == nil && len(s.Notices) > 0 {
				next.Notices = []notice.Notice{}
			}
			return next, effects
		}},
	}
}

// inFreshLists answers Step's answer in lists of its own, each nil where Step's is: unlike the
// planted empty list that is not nil, it alters no behaviour.
func inFreshLists(l notice.Limits, s notice.State, e notice.Event) (notice.State, []notice.Effect) {
	next, effects := notice.Step(l, s, e)
	next.Notices, next.Holders = slices.Clone(next.Notices), slices.Clone(next.Holders)
	return next, slices.Clone(effects)
}

func TestCodecRoundTrip(t *testing.T) {
	requireNoticeLean(t)
	var (
		names   leancopy.Names
		limits  []notice.Limits
		targets []leancopy.Target
		holders []leancopy.Holder
		notices []leancopy.Notice
		states  []leancopy.State
		events  []leancopy.Event
		effects []leancopy.Effect
	)
	for _, r := range runs() {
		limits = append(limits, r.limits)
		var s notice.State
		for i, e := range r.events {
			next, effs := notice.Step(r.limits, s, e)
			w := names.Event(e)
			events = append(events, w)
			targets = append(targets, w.Target)
			holders = append(holders, w.Holder)
			effects = append(effects, names.Effects(effs)...)
			if i%25 == 0 || e.LiveOnly {
				ws := names.State(next)
				states = append(states, ws)
				notices = append(notices, ws.Notices...)
			}
			s = next
		}
	}
	for _, err := range []error{
		leancodec.RoundTrip(leancopy.Core, leancopy.KindLimits, limits, leancopy.PutLimits, leancopy.GetLimits, leancopy.MarkLimits),
		leancodec.RoundTrip(leancopy.Core, leancopy.KindTarget, targets, leancopy.PutTarget, leancopy.GetTarget, leancopy.MarkTarget),
		leancodec.RoundTrip(leancopy.Core, leancopy.KindHolder, holders, leancopy.PutHolder, leancopy.GetHolder, leancopy.MarkHolder),
		leancodec.RoundTrip(leancopy.Core, leancopy.KindNotice, notices, leancopy.PutNotice, leancopy.GetNotice, leancopy.MarkNotice),
		leancodec.RoundTrip(leancopy.Core, leancopy.KindState, states, leancopy.PutState, leancopy.GetState, leancopy.MarkState),
		leancodec.RoundTrip(leancopy.Core, leancopy.KindEvent, events, leancopy.PutEvent, leancopy.GetEvent, leancopy.MarkEvent),
		leancodec.RoundTrip(leancopy.Core, leancopy.KindEffect, effects, leancopy.PutEffect, leancopy.GetEffect, leancopy.MarkEffect),
	} {
		if err != nil {
			t.Error(err)
		}
	}
}

func TestCarrierStepAgreesWithLean(t *testing.T) {
	requireNoticeLean(t)

	var names leancopy.Names
	var state notice.State
	handle, err := leancopy.CarrierCore.Load(leancopy.EncodeRun(defaultLimits, names.State(state)))
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()

	for i, event := range []notice.CarrierEvent{
		notice.CarrierNoticeEvent(ctlUp),
		notice.CarrierNoticeEvent(raise("moved", r1, notice.Plain, 0)),
		notice.CarrierFailedEvent("moved", notice.IssueCarrier, 1),
		notice.CarrierNoticeEvent(notice.HolderEvent(r1, up, 2)),
		notice.CarrierNoticeEvent(raise("waiting", r1, notice.Plain, 2)),
		notice.CarrierNoticeEvent(result("waiting", 1, kept, 3)),
		notice.CarrierNoticeEvent(raise("checks-red", r1, notice.Plain, 3)),
		notice.CarrierNoticeEvent(result("checks-red", 1, failed, 4)),
		notice.CarrierNoticeEvent(notice.WithdrawUnsentEvent("checks-red", 5)),
		notice.CarrierFailedEvent("moved", notice.AlertCarrier, 17),
		notice.CarrierFailedEvent("moved", notice.AlertCarrier, 4),
	} {
		got, err := handle.Step(names.EncodeCarrierEvent(event))
		if err != nil {
			t.Fatalf("event %d: %v", i, err)
		}
		want := notice.CarrierStep(defaultLimits, state, event)
		if want.Outage != (notice.OutageContribution{}) {
			// Plant O1 in the Go answer: losing the contribution must change the bytes.
			dropped := want
			dropped.Outage = notice.OutageContribution{}
			if bytes.Equal(got, names.EncodeCarrierResult(dropped)) {
				t.Fatalf("event %d: the comparison did not catch the dropped outage contribution", i)
			}
		}
		if encoded := names.EncodeCarrierResult(want); !bytes.Equal(got, encoded) {
			t.Fatalf("event %d: Lean = %x, want Go = %x (%+v)", i, got, encoded, want)
		}
		state = want.State
	}
}
