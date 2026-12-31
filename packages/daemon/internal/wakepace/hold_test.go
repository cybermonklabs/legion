package wakepace

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func reportCapacityRefusals(p *Pacer, reports []CapacityRefusal) {
	for _, report := range reports {
		p.ReportCapacityRefusal(report.Claim, report.Status, report.At)
	}
}

func capacityTripAt(at time.Time) []CapacityRefusal {
	return []CapacityRefusal{{"a", 429, at}, {"a", 529, at}, {"b", 429, at}}
}

func TestTheHoldsStateTable(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rate    int
		reports []CapacityRefusal
		held    bool
	}{
		{name: "no reports", rate: 8},
		{name: "two refusals", rate: 8, reports: []CapacityRefusal{{"a", 429, origin}, {"b", 529, origin}}},
		{name: "one claim", rate: 8, reports: []CapacityRefusal{{"a", 429, origin}, {"a", 529, origin}, {"a", 429, origin}}},
		{name: "unrelated status", rate: 8, reports: []CapacityRefusal{{"a", 429, origin}, {"a", 529, origin}, {"b", 503, origin}}},
		{name: "rate zero", reports: capacityTripAt(origin)},
		{name: "three refusals from two claims", rate: 8, reports: capacityTripAt(origin), held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, clock := newPacer(tc.rate, 4)
			var events []string
			p.UseCapacityHoldEvents(func(hold CapacityHold) {
				events = append(events, "start")
				if got := p.CapacityHold(); got == nil || !got.Until.Equal(hold.Until) {
					t.Errorf("hold during start callback = %+v, callback hold = %+v", got, hold)
				}
				if len(hold.Cause) != 3 {
					t.Fatalf("start cause = %+v, want three refusals", hold.Cause)
				}
				hold.Cause[0].Claim = "callback modified copy"
			}, func() {
				events = append(events, "end")
				if p.CapacityHeld() || p.CapacityHold() != nil {
					t.Error("hold still active during end callback")
				}
			})
			reportCapacityRefusals(p, tc.reports)
			if got := p.CapacityHeld(); got != tc.held {
				t.Fatalf("CapacityHeld() = %t, want %t", got, tc.held)
			}
			pl := p.Join(Second)
			if _, out := pl.Let(); out == tc.held {
				t.Fatalf("wake released at join = %t with held = %t", out, tc.held)
			}
			if hold := p.CapacityHold(); tc.held {
				if hold == nil || hold.HeldWakes != 1 || !hold.Until.Equal(origin.Add(2*time.Minute)) || !slices.Equal(hold.Cause, tc.reports) {
					t.Fatalf("hold = %+v, want one held wake, the reported cause, and expiry at +2m", hold)
				}
				hold.Cause[0].Claim = "reader modified copy"
				if got := p.CapacityHold(); !slices.Equal(got.Cause, tc.reports) {
					t.Fatalf("hold cause after modifying snapshot = %+v", got.Cause)
				}
			} else if hold != nil {
				t.Fatalf("inactive hold = %+v", hold)
			}
			clock.advance(2 * time.Minute)
			if tc.held {
				if !slices.Equal(events, []string{"start", "end"}) {
					t.Fatalf("events = %v, want [start end]", events)
				}
				if let, out := pl.Let(); !out || !let.At.Equal(origin.Add(2*time.Minute)) {
					t.Fatalf("wake let = %+v, out = %t, want release at +2m", let, out)
				}
			} else if len(events) != 0 {
				t.Fatalf("events with no hold = %v", events)
			}
		})
	}
}

func TestCapacityHoldQualifiesInEveryArrivalOrder(t *testing.T) {
	reports := []CapacityRefusal{
		{"a", 429, origin.Add(90 * time.Second)},
		{"a", 529, origin.Add(120 * time.Second)},
		{"b", 429, origin.Add(120 * time.Second)},
	}
	for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		p, clock := newPacer(rate, 1)
		clock.advance(120 * time.Second)
		for i, idx := range order {
			report := reports[idx]
			p.ReportCapacityRefusal(report.Claim, report.Status, report.At)
			if got, want := p.CapacityHeld(), i == 2; got != want {
				t.Fatalf("arrival order %v, report %d: held = %t, want %t", order, i+1, got, want)
			}
		}
		hold := p.CapacityHold()
		if want := origin.Add(240 * time.Second); hold == nil || !hold.Until.Equal(want) {
			t.Fatalf("arrival order %v: hold = %+v, want expiry at %s", order, hold, want)
		}
		if len(hold.Cause) != 3 {
			t.Fatalf("arrival order %v: cause = %+v, want three reports", order, hold.Cause)
		}
		for _, report := range reports {
			if !slices.Contains(hold.Cause, report) {
				t.Fatalf("arrival order %v: cause = %+v, missing %+v", order, hold.Cause, report)
			}
		}
	}
}

func TestCapacityHoldRejectsStaleIncomingReports(t *testing.T) {
	p, clock := newPacer(rate, 1)
	clock.advance(120 * time.Second)
	reportCapacityRefusals(p, []CapacityRefusal{{"a", 429, origin}, {"a", 429, clock.Now()}, {"b", 529, clock.Now()}})
	if hold := p.CapacityHold(); hold != nil {
		t.Fatalf("hold with stale report in history A = %+v", hold)
	}
	p.ReportCapacityRefusal("a", 529, clock.Now().Add(-time.Minute-time.Nanosecond))
	if hold := p.CapacityHold(); hold != nil {
		t.Fatalf("hold with report older than one minute = %+v", hold)
	}
	p.ReportCapacityRefusal("a", 529, clock.Now().Add(-time.Minute))
	if want, hold := origin.Add(240*time.Second), p.CapacityHold(); hold == nil || !hold.Until.Equal(want) {
		t.Fatalf("hold = %+v, want the report exactly one minute old to trip until %s", hold, want)
	}
}

func TestCapacityHoldDoesNotResurrectAnExpiredReportWindow(t *testing.T) {
	p, clock := newPacer(rate, 1)
	p.ReportCapacityRefusal("a", 429, origin)
	p.ReportCapacityRefusal("b", 529, origin)
	received := origin.Add(59 * time.Second)
	clock.advance(2 * time.Minute)
	p.ReportReceivedCapacityRefusal("a", 429, origin, received)
	if hold := p.CapacityHold(); hold != nil {
		t.Fatalf("a delayed accepted report reopened an expired capacity hold: %+v", hold)
	}
}

func TestCapacityHoldIncludesPreviouslyAcceptedReportsInAnOlderSpan(t *testing.T) {
	p, clock := newPacer(rate, 1)
	p.ReportCapacityRefusal("a", 429, origin)
	clock.advance(20 * time.Second)
	p.ReportCapacityRefusal("a", 529, clock.Now())
	clock.advance(55 * time.Second)
	p.ReportCapacityRefusal("b", 429, origin.Add(15*time.Second))
	if want, hold := origin.Add(140*time.Second), p.CapacityHold(); hold == nil || !hold.Until.Equal(want) {
		t.Fatalf("hold = %+v, want the accepted reports at +0s, +15s and +20s to trip until %s", hold, want)
	}
}

func TestCapacityHoldExtendsOnlyOnAQualifyingEventTimeSpan(t *testing.T) {
	p, clock := newPacer(rate, 1)
	starts, ends := 0, 0
	p.UseCapacityHoldEvents(func(CapacityHold) { starts++ }, func() { ends++ })
	reportCapacityRefusals(p, capacityTripAt(origin))
	clock.advance(55 * time.Second)
	p.ReportCapacityRefusal("a", 429, clock.Now())
	if want, hold := origin.Add(175*time.Second), p.CapacityHold(); hold == nil || !hold.Until.Equal(want) {
		t.Fatalf("extended hold = %+v, want expiry at %s", hold, want)
	}
	clock.advance(20 * time.Second)
	p.ReportCapacityRefusal("a", 529, clock.Now())
	if want, hold := origin.Add(175*time.Second), p.CapacityHold(); hold == nil || !hold.Until.Equal(want) {
		t.Fatalf("hold after isolated +75s refusal = %+v, want expiry at %s", hold, want)
	}
	p.ReportCapacityRefusal("b", 529, origin.Add(30*time.Second))
	if want, hold := origin.Add(195*time.Second), p.CapacityHold(); hold == nil || !hold.Until.Equal(want) || !slices.Contains(hold.Cause, CapacityRefusal{"b", 529, origin.Add(30 * time.Second)}) {
		t.Fatalf("hold after late +30s refusal = %+v, want that refusal in the cause and expiry at %s", hold, want)
	}
	clock.advance(100 * time.Second)
	if !p.CapacityHeld() || starts != 1 || ends != 0 {
		t.Fatalf("at old expiry: held = %t, starts = %d, ends = %d; want true, 1, 0", p.CapacityHeld(), starts, ends)
	}
	clock.advance(20 * time.Second)
	if p.CapacityHeld() || starts != 1 || ends != 1 {
		t.Fatalf("at extended expiry: held = %t, starts = %d, ends = %d; want false, 1, 1", p.CapacityHeld(), starts, ends)
	}
}

func TestCapacityHoldPausesAnArmedWakeAndDrainsBothQueues(t *testing.T) {
	p, clock := newPacer(rate, 4)
	for range 4 {
		if _, out := p.Join(Second).Let(); !out {
			t.Fatal("configured initial burst did not release a wake")
		}
	}
	var log letLog
	armed := log.join(p, Second, "armed other")
	if !armed.Estimate().Equal(origin.Add(interval)) || clock.waitingTimers() != 1 {
		t.Fatal("the other wake did not arm its ordinary timer before the trip")
	}
	kept, waiting := p.Join(First).Keep()
	if !waiting {
		t.Fatal("waiting message could not keep its place")
	}
	reportCapacityRefusals(p, capacityTripAt(origin))
	for i := range 3 {
		log.join(p, First, message(i))
	}
	returned := kept.Rejoin(First)
	returned.Bind(func(let Let) { log.add("kept message", let) })
	log.join(p, Second, "later other")
	until := origin.Add(2 * time.Minute)
	if hold := p.CapacityHold(); hold == nil || hold.HeldWakes != 6 || !returned.Estimate().Equal(until) {
		t.Fatalf("hold = %+v, returned estimate = %s, want six held wakes with returned message first at %s", hold, returned.Estimate(), until)
	}
	clock.advance(2*time.Minute - time.Nanosecond)
	log.check(t, nil)
	clock.advance(time.Nanosecond)
	order := []string{"kept message", message(0), message(1), "armed other", message(2), "later other"}
	queues := []Queue{First, First, First, Second, First, Second}
	var want []entry
	for i, name := range order {
		want = append(want, entry{name, Let{At: until.Add(time.Duration(i) * interval), Queue: queues[i], Turns: i + 1}})
		log.check(t, want)
		if i < len(order)-1 {
			clock.advance(interval - time.Nanosecond)
			log.check(t, want)
			clock.advance(time.Nanosecond)
		}
	}
	if let, out := returned.Let(); !out || !let.KeptPlace || !let.JoinedAt.Equal(origin) || !kept.IsZero() {
		t.Fatalf("returned place = %+v, out = %t, want original, spent kept place", let, out)
	}
}

func TestCapacityHoldDoesNotSpendLimiterReservationsWhileHeld(t *testing.T) {
	p, clock := newPacer(1, 1)
	reportCapacityRefusals(p, capacityTripAt(origin))
	for range 4 {
		p.Join(First)
		p.Join(Second)
	}
	clock.advance(time.Minute)
	if at := p.limiter.Reserve(clock.Now()); !at.Equal(clock.Now()) {
		t.Fatalf("unused limiter's first reservation during hold due at %s, want %s", at, clock.Now())
	}
}

func TestCapacityHoldDoesNotAccrueBurstCredit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		withWake bool
	}{
		{name: "empty at expiry"},
		{name: "last held wake at expiry", withWake: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, clock := newPacer(rate, 4)
			for range 4 {
				if _, out := p.Join(Second).Let(); !out {
					t.Fatal("initial wake did not use burst credit")
				}
			}
			reportCapacityRefusals(p, capacityTripAt(origin))
			var held *Place
			if tc.withWake {
				held = p.Join(First)
			}
			clock.advance(2 * time.Minute)
			if held != nil {
				if _, out := held.Let(); !out {
					t.Fatal("held wake did not leave at expiry")
				}
			}
			joined := p.Join(Second)
			if _, out := joined.Let(); out {
				t.Fatal("wake joined at expiry used burst credit accrued during the hold")
			}
			clock.advance(interval)
			if let, out := joined.Let(); !out || !let.At.Equal(clock.Now()) {
				t.Fatalf("wake after expiry = %+v, out = %t, want release one interval after expiry", let, out)
			}
		})
	}
}

func TestCapacityHoldOrdersTheLastRefusalAgainstAnAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, _ := newPacer(rate, 1)
		p.ReportCapacityRefusal("a", 429, origin)
		p.ReportCapacityRefusal("b", 529, origin)
		finish, ok := p.BeginAdmission()
		if !ok {
			t.Fatal("an open pacer refused an admission before the trip")
		}
		done := make(chan struct{})
		go func() {
			p.ReportCapacityRefusal("a", 429, origin)
			close(done)
		}()
		synctest.Wait()
		stayedOpen := !p.CapacityHeld()
		finish()
		<-done
		if !stayedOpen || !p.CapacityHeld() {
			t.Fatal("the last refusal did not wait for the admitted transaction before starting the hold")
		}
		if release, ok := p.BeginAdmission(); ok {
			release()
			t.Fatal("a new admission crossed the trip")
		}
	})
}

func TestCapacityHoldKeepsAReceivedReportAndBlocksWakesWhileAdmissionFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, clock := newPacer(60, 1)
		p.ReportCapacityRefusal("a", 429, origin)
		p.ReportCapacityRefusal("b", 529, origin)
		clock.advance(59 * time.Second)
		if _, out := p.Join(Second).Let(); !out {
			t.Fatal("the wake before the trip did not run")
		}
		armed := p.Join(Second)
		finish, ok := p.BeginAdmission()
		if !ok {
			t.Fatal("admission was held before the qualifying report")
		}
		reported := make(chan struct{})
		go func() {
			p.ReportCapacityRefusal("a", 429, origin)
			close(reported)
		}()
		synctest.Wait()
		afterTrip := p.Join(First)
		clock.advance(2 * time.Second)
		_, armedRan := armed.Let()
		_, afterTripRan := afterTrip.Let()
		finish()
		<-reported
		hold := p.CapacityHold()
		if armedRan || afterTripRan || hold == nil || !hold.Until.Equal(origin.Add(2*time.Minute)) || hold.HeldWakes != 2 {
			t.Fatalf("a report received before the cutoff was lost or let a wake through: hold %+v, armed ran %t, new wake ran %t",
				hold, armedRan, afterTripRan)
		}
	})
}
