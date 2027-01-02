package wakepace

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProviderCapacityHoldDrainsAtPaceEvenWithBurst(t *testing.T) {
	p, clock := newPacer(8, 4)
	report := func(claim string, status int) {
		p.ReportReceivedCapacityRefusal(CapacityRefusal{Claim: claim, Status: status, At: clock.Now()})
	}

	report("a", 429)
	report("a", 529)
	report("a", 429)
	var got []time.Time
	join := func() {
		if let, ready := p.Join(Second).Bind(func(let Let) { got = append(got, let.At) }); ready {
			got = append(got, let.At)
		}
	}
	join()
	if len(got) != 1 {
		t.Fatal("refusals from one claim must not hold a wake")
	}
	clock.advance(time.Minute)
	report("b", 529)
	trip := clock.Now()
	join()
	join()
	join()
	if len(got) != 1 {
		t.Fatalf("a refusal on the inclusive one-minute boundary did not hold wakes: %v", got)
	}
	clock.advance(30 * time.Second)
	report("b", 429)
	report("a", 529)
	expires := trip.Add(150 * time.Second)
	clock.advance(2*time.Minute - time.Nanosecond)
	if len(got) != 1 {
		t.Fatalf("wakes escaped before the extended hold ended: %v", got)
	}
	clock.advance(time.Nanosecond)
	if len(got) != 2 || !got[1].Equal(expires) {
		t.Fatalf("hold released %v, want one wake at %s", got, expires)
	}
	clock.advance(15 * time.Second)
	if len(got) != 4 || !got[2].Equal(expires.Add(7500*time.Millisecond)) || !got[3].Equal(expires.Add(15*time.Second)) {
		t.Fatalf("held wakes released at %v, want 7.5 seconds between releases", got)
	}
}

func TestCapacityTripCountsOnlyRefusalsWithinOneMinute(t *testing.T) {
	p, clock := newPacer(8, 1)
	report := func(claim string, status int) {
		p.ReportReceivedCapacityRefusal(CapacityRefusal{Claim: claim, Status: status, At: clock.Now()})
	}
	report("a", 429)
	clock.advance(time.Minute + time.Nanosecond)
	report("b", 529)
	report("b", 429)
	report("a", 503)
	if hold := p.CapacityHold(); hold != nil {
		t.Fatalf("an expired receipt or unrelated 503 opened a capacity hold: %+v", hold)
	}
	report("a", 529)
	if hold := p.CapacityHold(); hold == nil || len(hold.Cause) != 3 {
		t.Fatalf("three recent capacity refusals from two claims did not open the hold: %+v", hold)
	}
}

func TestDisabledPacingDoesNotOpenCapacityHold(t *testing.T) {
	p, clock := newPacer(0, 1)
	for _, claim := range []string{"a", "b", "a"} {
		p.ReportReceivedCapacityRefusal(CapacityRefusal{Claim: claim, Status: 429, At: clock.Now()})
	}
	if _, ready := p.Join(Second).Bind(nil); !ready {
		t.Fatal("capacity refused a wake for a project that disabled pacing")
	}
	release, open := p.BeginAdmission()
	if !open {
		t.Fatal("capacity refused admission for a project that disabled pacing")
	}
	release()
}

func TestCapacityTripHoldsTheNextWakeWhileAnEarlierAdmissionFinishes(t *testing.T) {
	p, clock := newPacer(8, 1)
	report := func(claim string) {
		p.ReportReceivedCapacityRefusal(CapacityRefusal{Claim: claim, Status: 429, At: clock.Now()})
	}
	release, open := p.BeginAdmission()
	if !open {
		t.Fatal("admission was unexpectedly held before the refusals")
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	report("a")
	report("a")
	report("b")
	if armed := clock.waitingTimers(); armed != 1 {
		t.Fatalf("the hold armed %d timers while an earlier admission ran; want its end armed at once", armed)
	}
	if release, open := p.BeginAdmission(); open {
		release()
		t.Fatal("a new admission began after the capacity trip")
	}
	if _, ready := p.Join(Second).Bind(nil); ready {
		t.Fatal("a new paced wake escaped while the hold waited for an earlier admission")
	}
	if p.CapacityHold() != nil {
		t.Fatal("the hold was shown as active before the earlier admission finished")
	}
	release()
	release = nil
	testwait.Eventually(t, "the earlier admission finishes and the hold takes effect", func() bool {
		return p.CapacityHold() != nil
	})
	if hold := p.CapacityHold(); hold.HeldWakes != 1 || !hold.Until.Equal(origin.Add(2*time.Minute)) {
		t.Fatalf("hold after the earlier admission finished = %+v; want one held wake until %s", hold, origin.Add(2*time.Minute))
	}
}

func TestACapacityHoldThatEndsBeforeAnEarlierAdmissionFinishesBeginsAndEndsInOrder(t *testing.T) {
	p, clock := newPacer(8, 1)
	events := make(chan string, 2)
	p.UseCapacityHoldEvents(func(CapacityHold) { events <- "began" }, func(CapacityHold) { events <- "extended" }, func() { events <- "ended" })
	release, open := p.BeginAdmission()
	if !open {
		t.Fatal("admission was unexpectedly held before the refusals")
	}
	for _, claim := range []string{"a", "b", "a"} {
		p.ReportReceivedCapacityRefusal(CapacityRefusal{Claim: claim, Status: 529, At: clock.Now()})
	}
	lets := make(chan Let, 1)
	if _, ready := p.Join(Second).Bind(func(let Let) { lets <- let }); ready {
		t.Fatal("a paced wake escaped the capacity hold")
	}
	clock.advance(2 * time.Minute)
	if len(lets) != 0 || len(events) != 0 {
		t.Fatalf("the hold ended while an earlier admission ran: %d wakes, %d events; want the end to wait for the admission", len(lets), len(events))
	}
	release()
	for _, want := range []string{"began", "ended"} {
		if event := testwait.Receive(t, "the hold "+want, events); event != want {
			t.Fatalf("hold event %q, want %q", event, want)
		}
	}
	if let := testwait.Receive(t, "the held wake after the hold", lets); !let.At.Equal(origin.Add(2 * time.Minute)) {
		t.Fatalf("the held wake went at %s, want %s", let.At, origin.Add(2*time.Minute))
	}
	if hold := p.CapacityHold(); hold != nil {
		t.Fatalf("the hold %+v stayed after its end", hold)
	}
}

func TestAnExtendedCapacityHoldGivesEachMoveOnceAndOutlivesItsFirstDeadline(t *testing.T) {
	p, clock := newPacer(8, 1)
	var events []string
	note := func(kind string) func(CapacityHold) {
		return func(hold CapacityHold) { events = append(events, kind+" "+hold.Until.Sub(origin).String()) }
	}
	p.UseCapacityHoldEvents(note("began"), note("extended"), func() { events = append(events, "ended") })
	report := func(claim string, at time.Time) {
		p.ReportReceivedCapacityRefusal(CapacityRefusal{Claim: claim, Status: 529, At: at})
	}
	for _, claim := range []string{"a", "b", "a"} {
		report(claim, clock.Now())
	}
	clock.advance(30 * time.Second)
	report("b", clock.Now())
	report("a", clock.Now())
	report("b", origin.Add(10*time.Second))
	want := []string{"began 2m0s", "extended 2m30s"}
	if !slices.Equal(events, want) {
		t.Fatalf("after a report that moved the deadline and two that did not, the hooks gave %q; want %q", events, want)
	}
	clock.advance(90 * time.Second)
	if hold := p.CapacityHold(); hold == nil || !hold.Until.Equal(origin.Add(150*time.Second)) || !slices.Equal(events, want) {
		t.Fatalf("at the first deadline the hold is %+v and the hooks gave %q; want the hold until %s and no end", hold, events, origin.Add(150*time.Second))
	}
	clock.advance(30 * time.Second)
	want = append(want, "ended")
	if hold := p.CapacityHold(); hold != nil || !slices.Equal(events, want) {
		t.Fatalf("at the extended deadline the hold is %+v and the hooks gave %q; want no hold and %q", hold, events, want)
	}
}

func TestAStoppedPacerGivesItsHoldAndLogsNoLaterEnd(t *testing.T) {
	p, clock := newPacer(8, 1)
	ended := 0
	p.UseCapacityHoldEvents(func(CapacityHold) {}, func(CapacityHold) {}, func() { ended++ })
	if _, held := p.StopCapacityHold(); held {
		t.Fatal("a pacer with no hold gave a hold at its stop")
	}
	p.UseCapacityHoldEvents(func(CapacityHold) {}, func(CapacityHold) {}, func() { ended++ })
	for _, claim := range []string{"a", "b", "a"} {
		p.ReportReceivedCapacityRefusal(CapacityRefusal{Claim: claim, Status: 429, At: clock.Now()})
	}
	hold, held := p.StopCapacityHold()
	if !held || !hold.Until.Equal(origin.Add(2*time.Minute)) || len(hold.Cause) != 3 {
		t.Fatalf("the stop gave the hold %+v (%t), want the hold until %s with its three reports", hold, held, origin.Add(2*time.Minute))
	}
	clock.advance(2 * time.Minute)
	if ended != 0 {
		t.Fatalf("the hold's deadline after the stop called the end hook %d times, want none", ended)
	}
}
