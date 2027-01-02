package wakepace

import (
	"slices"
	"testing"
	"time"
)

func refusal(claim string, status int, at time.Time) CapacityRefusal {
	return CapacityRefusal{Claim: claim, Status: status, At: at}
}

func threeRefusalsFromTwoClaims(at time.Time) []CapacityRefusal {
	return []CapacityRefusal{refusal("a", 429, at), refusal("a", 529, at), refusal("b", 429, at)}
}

func reportCapacity(p *Pacer, reports ...CapacityRefusal) {
	for _, report := range reports {
		p.ReportReceivedCapacityRefusal(report)
	}
}

func TestOnlyThreeRefusalsFromTwoClaimsHoldAndNoHookOrReaderChangesTheCause(t *testing.T) {
	for _, tc := range []struct {
		name    string
		rate    int
		reports []CapacityRefusal
		held    bool
	}{
		{name: "no reports", rate: rate},
		{name: "two refusals from two claims", rate: rate, reports: []CapacityRefusal{refusal("a", 429, origin), refusal("b", 529, origin)}},
		{name: "three refusals from one claim", rate: rate, reports: []CapacityRefusal{refusal("a", 429, origin), refusal("a", 529, origin), refusal("a", 429, origin)}},
		{name: "an unrelated status", rate: rate, reports: []CapacityRefusal{refusal("a", 429, origin), refusal("a", 529, origin), refusal("b", 503, origin)}},
		{name: "pacing off", reports: threeRefusalsFromTwoClaims(origin)},
		{name: "three refusals from two claims", rate: rate, reports: threeRefusalsFromTwoClaims(origin), held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, clock := newPacer(tc.rate, 4)
			var events []string
			p.UseCapacityHoldEvents(func(hold CapacityHold) {
				events = append(events, "began")
				if got := p.CapacityHold(); got == nil || !got.Until.Equal(hold.Until) {
					t.Errorf("during the start hook the hold is %+v, want the hook's hold until %s", got, hold.Until)
				}
				if len(hold.Cause) == 0 {
					t.Errorf("the start hook got the hold %+v with no cause, want its three reports", hold)
					return
				}
				hold.Cause[0].Claim = "changed by the start hook"
			}, func(CapacityHold) {
				events = append(events, "extended")
			}, func() {
				events = append(events, "ended")
				if hold := p.CapacityHold(); hold != nil {
					t.Errorf("during the end hook the hold is %+v, want none", hold)
				}
			})
			reportCapacity(p, tc.reports...)
			place := p.Join(Second)
			if _, out := place.Let(); out == tc.held {
				t.Fatalf("the wake that joined after the reports went at once: %t; want %t", out, !tc.held)
			}
			hold := p.CapacityHold()
			switch until := origin.Add(2 * time.Minute); {
			case !tc.held && hold != nil:
				t.Fatalf("the reports gave the hold %+v, want no hold", hold)
			case tc.held && (hold == nil || hold.HeldWakes != 1 || !hold.Until.Equal(until) || !slices.Equal(hold.Cause, tc.reports)):
				t.Fatalf("the hold is %+v, want one held wake until %s, caused by %+v", hold, until, tc.reports)
			case tc.held:
				hold.Cause[0].Claim = "changed by a reader"
				if got := p.CapacityHold(); !slices.Equal(got.Cause, tc.reports) {
					t.Fatalf("after the start hook and a reader changed their copies, the hold's cause is %+v, want %+v", got.Cause, tc.reports)
				}
			}
			clock.advance(2 * time.Minute)
			if !tc.held {
				if len(events) != 0 {
					t.Fatalf("with no hold the hooks gave %q, want none", events)
				}
				return
			}
			if want := []string{"began", "ended"}; !slices.Equal(events, want) {
				t.Fatalf("the hooks gave %q, want %q", events, want)
			}
			if let, out := place.Let(); !out || !let.At.Equal(origin.Add(2*time.Minute)) {
				t.Fatalf("the held wake went %t at %s, want it to go at %s", out, let.At, origin.Add(2*time.Minute))
			}
		})
	}
}

func TestThreeRefusalsHoldInEveryArrivalOrderUntilTwoMinutesAfterTheNewest(t *testing.T) {
	reports := []CapacityRefusal{
		refusal("a", 429, origin.Add(90*time.Second)),
		refusal("a", 529, origin.Add(2*time.Minute)),
		refusal("b", 429, origin.Add(2*time.Minute)),
	}
	for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		p, clock := newPacer(rate, 1)
		clock.advance(2 * time.Minute)
		for i, next := range order {
			p.ReportReceivedCapacityRefusal(reports[next])
			if held, want := p.CapacityHold() != nil, i == len(order)-1; held != want {
				t.Fatalf("in arrival order %v, after report %d the hold is in effect: %t; want %t", order, i+1, held, want)
			}
		}
		hold := p.CapacityHold()
		if want := origin.Add(4 * time.Minute); !hold.Until.Equal(want) || len(hold.Cause) != len(reports) {
			t.Fatalf("in arrival order %v the hold is %+v, want three reports and the deadline %s", order, hold, want)
		}
		for _, report := range reports {
			if !slices.Contains(hold.Cause, report) {
				t.Fatalf("in arrival order %v the hold's cause is %+v, want it to hold %+v", order, hold.Cause, report)
			}
		}
	}
}

func TestARefusalThatArrivesLastHoldsOnlyWithinTheMinuteOfTheOthers(t *testing.T) {
	p, clock := newPacer(rate, 1)
	clock.advance(2 * time.Minute)
	now := clock.Now()
	reportCapacity(p, refusal("a", 429, origin), refusal("a", 429, now), refusal("b", 529, now))
	if hold := p.CapacityHold(); hold != nil {
		t.Fatalf("a refusal two minutes older than two others gave the hold %+v, want no hold", hold)
	}
	p.ReportReceivedCapacityRefusal(refusal("a", 529, now.Add(-time.Minute-time.Nanosecond)))
	if hold := p.CapacityHold(); hold != nil {
		t.Fatalf("a refusal that arrived last, one minute and one nanosecond older than two others, gave the hold %+v, want no hold", hold)
	}
	p.ReportReceivedCapacityRefusal(refusal("a", 529, now.Add(-time.Minute)))
	if want, hold := origin.Add(4*time.Minute), p.CapacityHold(); hold == nil || !hold.Until.Equal(want) {
		t.Fatalf("a refusal that arrived last, exactly one minute older than two others, gave the hold %+v, want a hold until %s", hold, want)
	}
}

func TestARefusalThatArrivesAtTheDeadlineOfItsSetStartsNoHold(t *testing.T) {
	p, clock := newPacer(rate, 1)
	reportCapacity(p, refusal("a", 429, origin), refusal("b", 529, origin))
	clock.advance(2 * time.Minute)
	p.ReportReceivedCapacityRefusal(refusal("a", 429, origin))
	if hold := p.CapacityHold(); hold != nil {
		t.Fatalf("a refusal that arrived two minutes after its set gave the hold %+v, want no hold, since the set's deadline has come", hold)
	}
}

func TestALateRefusalCompletesASetWhoseFirstRefusalIsOverAMinuteOld(t *testing.T) {
	p, clock := newPacer(rate, 1)
	first := refusal("a", 429, origin)
	p.ReportReceivedCapacityRefusal(first)
	clock.advance(20 * time.Second)
	second := refusal("a", 529, clock.Now())
	p.ReportReceivedCapacityRefusal(second)
	clock.advance(55 * time.Second)
	late := refusal("b", 429, origin.Add(15*time.Second))
	p.ReportReceivedCapacityRefusal(late)
	want := []CapacityRefusal{first, late, second}
	if until, hold := origin.Add(140*time.Second), p.CapacityHold(); hold == nil || !hold.Until.Equal(until) || !slices.Equal(hold.Cause, want) {
		t.Fatalf("75 seconds after the first refusal, a late refusal at +15s gave the hold %+v, want a hold until %s caused by %+v", hold, until, want)
	}
}

func TestAnIsolatedLaterRefusalMovesNoDeadlineUntilALateRefusalCompletesItsSet(t *testing.T) {
	p, clock := newPacer(rate, 1)
	var events []string
	note := func(kind string) func(CapacityHold) {
		return func(hold CapacityHold) { events = append(events, kind+" "+hold.Until.Sub(origin).String()) }
	}
	p.UseCapacityHoldEvents(note("began"), note("extended"), func() { events = append(events, "ended") })
	reportCapacity(p, threeRefusalsFromTwoClaims(origin)...)
	clock.advance(55 * time.Second)
	p.ReportReceivedCapacityRefusal(refusal("a", 429, clock.Now()))
	clock.advance(20 * time.Second)
	isolated := refusal("a", 529, clock.Now())
	p.ReportReceivedCapacityRefusal(isolated)
	want := []string{"began 2m0s", "extended 2m55s"}
	if until, hold := origin.Add(175*time.Second), p.CapacityHold(); hold == nil || !hold.Until.Equal(until) || !slices.Equal(events, want) {
		t.Fatalf("after a refusal at +75s with no other claim's refusal in its minute, the hold is %+v and the hooks gave %q; want the hold until %s and %q", hold, events, until, want)
	}
	late := refusal("b", 529, origin.Add(30*time.Second))
	p.ReportReceivedCapacityRefusal(late)
	want = append(want, "extended 3m15s")
	if until, hold := origin.Add(195*time.Second), p.CapacityHold(); hold == nil || !hold.Until.Equal(until) ||
		!slices.Contains(hold.Cause, late) || !slices.Contains(hold.Cause, isolated) || !slices.Equal(events, want) {
		t.Fatalf("after a late refusal at +30s, the hold is %+v and the hooks gave %q; want the hold until %s, caused by the +30s and +75s refusals, and %q", hold, events, until, want)
	}
	clock.advance(100 * time.Second)
	if hold := p.CapacityHold(); hold == nil || !slices.Equal(events, want) {
		t.Fatalf("at the earlier deadline the hold is %+v and the hooks gave %q; want the hold and %q", hold, events, want)
	}
	clock.advance(20 * time.Second)
	want = append(want, "ended")
	if hold := p.CapacityHold(); hold != nil || !slices.Equal(events, want) {
		t.Fatalf("at the moved deadline the hold is %+v and the hooks gave %q; want no hold and %q", hold, events, want)
	}
}

func TestACapacityHoldKeepsAnArmedWakeAndDrainsBothQueuesAtPaceInTheirShare(t *testing.T) {
	p, clock := newPacer(rate, 4)
	for range 4 {
		if _, out := p.Join(Second).Let(); !out {
			t.Fatal("a wake of the initial burst did not go at once")
		}
	}
	var log letLog
	armed := log.join(p, Second, "armed other")
	if due, timers := armed.Estimate(), clock.waitingTimers(); !due.Equal(origin.Add(interval)) || timers != 1 {
		t.Fatalf("the wake after the burst is due at %s with %d timers armed, want it due at %s on one armed timer", due, timers, origin.Add(interval))
	}
	kept, waiting := p.Join(First).Keep()
	if !waiting {
		t.Fatal("a waiting message wake could not keep its place")
	}
	reportCapacity(p, threeRefusalsFromTwoClaims(origin)...)
	for i := range 3 {
		log.join(p, First, message(i))
	}
	returned := kept.Rejoin(First)
	returned.Bind(func(let Let) { log.add("kept message", let) })
	log.join(p, Second, "later other")
	until := origin.Add(2 * time.Minute)
	if hold, due := p.CapacityHold(), returned.Estimate(); hold == nil || hold.HeldWakes != 6 || !due.Equal(until) {
		t.Fatalf("the hold is %+v and the returned message is due at %s, want six held wakes and the returned message due first, at %s", hold, due, until)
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
		t.Fatalf("the returned message went %t as %+v and its kept place is spent: %t; want it out on its kept place joined at %s, and the place spent", out, let, kept.IsZero(), origin)
	}
}

func TestAWakeThatJoinsAtTheEndOfACapacityHoldGetsNoBurstCreditFromTheHold(t *testing.T) {
	for _, tc := range []struct {
		name string
		held bool
	}{
		{name: "the queue is empty at the end"},
		{name: "the last held wake goes at the end", held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, clock := newPacer(rate, 4)
			for range 4 {
				if _, out := p.Join(Second).Let(); !out {
					t.Fatal("a wake of the initial burst did not go at once")
				}
			}
			reportCapacity(p, threeRefusalsFromTwoClaims(origin)...)
			var first *Place
			if tc.held {
				first = p.Join(First)
			}
			clock.advance(2 * time.Minute)
			end := clock.Now()
			if first == nil {
				first = p.Join(Second)
			}
			if let, out := first.Let(); !out || !let.At.Equal(end) {
				t.Fatalf("the first wake at the hold's end went %t at %s, want it to go at the end, %s", out, let.At, end)
			}
			next := p.Join(Second)
			if let, out := next.Let(); out {
				t.Fatalf("a second wake that joined at the hold's end went at once, at %s; want it to wait one interval, with no burst credit from the hold", let.At)
			}
			clock.advance(interval)
			if let, out := next.Let(); !out || !let.At.Equal(end.Add(interval)) {
				t.Fatalf("the second wake after the hold went %t at %s, want it to go one interval after the end, at %s", out, let.At, end.Add(interval))
			}
		})
	}
}
