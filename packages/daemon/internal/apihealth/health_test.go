package apihealth

import (
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

var healthBoot = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

func healthAt(seconds int) time.Time {
	return healthBoot.Add(time.Duration(seconds) * time.Second)
}

func healthIdentity(name, pod string) Identity {
	return Identity{Claim: claim.Token(name), Session: "session-" + name, Generation: 1, Incarnation: "incarnation-" + name, PodUID: pod}
}

func healthPair(h *Health, at time.Time) (Identity, Identity) {
	a, b := healthIdentity("a", "pod-a"), healthIdentity("b", "pod-b")
	h.Contact(at, a, true)
	h.Contact(at, b, true)
	return a, b
}

func healthState(t *testing.T, got Snapshot, state State, recheck time.Time) {
	t.Helper()
	if got.State != state || !got.RecheckAt.Equal(recheck) {
		t.Fatalf("state = %v, recheck = %v; want %v, %v", got.State, got.RecheckAt, state, recheck)
	}
	if state == Open && (got.Episode.Sequence == 0 || !got.Episode.End.IsZero()) {
		t.Fatalf("open state has no open episode: %+v", got)
	}
}

func TestR1HealthEvidence(t *testing.T) {
	t.Run("reporter population", func(t *testing.T) {
		rows := []struct {
			name     string
			ids      []Identity
			eligible []bool
			want     State
			pods     int
		}{
			{name: "zero reporters", want: Healthy},
			{name: "starting claim", ids: []Identity{healthIdentity("start", "pod-start")}, eligible: []bool{false}, want: Healthy},
			{name: "legacy claims", ids: []Identity{healthIdentity("a", "pod-a"), healthIdentity("b", "pod-b")}, eligible: []bool{false, false}, want: Healthy},
			{name: "one reporter", ids: []Identity{healthIdentity("a", "pod-a")}, eligible: []bool{true}, want: Healthy, pods: 1},
			{name: "same pod roles", ids: []Identity{healthIdentity("a", "pod-a"), healthIdentity("b", "pod-a")}, eligible: []bool{true, true}, want: Healthy, pods: 1},
			{name: "no pod identity", ids: []Identity{healthIdentity("a", ""), healthIdentity("b", "")}, eligible: []bool{true, true}, want: Healthy},
			{name: "only one pod identity", ids: []Identity{healthIdentity("a", "pod-a"), healthIdentity("b", "")}, eligible: []bool{true, true}, want: Healthy, pods: 1},
			{name: "two independent pods", ids: []Identity{healthIdentity("a", "pod-a"), healthIdentity("b", "pod-b")}, eligible: []bool{true, true}, want: Open, pods: 2},
		}
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				h := New(healthBoot)
				for i, id := range row.ids {
					h.Contact(healthBoot, id, row.eligible[i])
				}
				got := h.Reconcile(healthAt(90))
				healthState(t, got, row.want, time.Time{})
				if got.ReporterPods != row.pods {
					t.Fatalf("reporter pods = %d, want %d", got.ReporterPods, row.pods)
				}
				if row.want == Open && (got.Episode.Witness != ReporterWitness || !got.Episode.Start.Equal(healthBoot)) {
					t.Fatalf("reporter episode = %+v", got.Episode)
				}
			})
		}
	})

	t.Run("healthy quiet fleet and probes never defer", func(t *testing.T) {
		h := New(healthBoot)
		a, b := healthPair(h, healthBoot)
		h.Probe(healthBoot, true)
		for second := 30; second <= 7200; second += 30 {
			h.Contact(healthAt(second), a, true)
			h.Contact(healthAt(second), b, true)
			h.Probe(healthAt(second), true)
			healthState(t, h.Reconcile(healthAt(second+29)), Healthy, time.Time{})
		}
		if credit, _ := h.Overlap(healthBoot, healthAt(7229)); credit != 0 {
			t.Fatalf("healthy fleet credited %v", credit)
		}
	})

	t.Run("reporter pending has absolute ninety second edge", func(t *testing.T) {
		h := New(healthBoot)
		healthPair(h, healthBoot)
		healthState(t, h.Reconcile(healthAt(34)), Healthy, time.Time{})
		for _, second := range []int{35, 60, 89} {
			healthState(t, h.Reconcile(healthAt(second)), Pending, healthAt(90))
		}
		healthState(t, h.Reconcile(healthAt(90).Add(-time.Nanosecond)), Pending, healthAt(90))
		got := h.Reconcile(healthAt(90))
		healthState(t, got, Open, time.Time{})
		if got.Started.Sequence == 0 || !got.Started.Start.Equal(healthBoot) {
			t.Fatalf("confirmation did not retain its evidence origin: %+v", got)
		}
	})

	t.Run("probe success resets successive failure count", func(t *testing.T) {
		h := New(healthBoot)
		h.Probe(healthBoot, true)
		h.Probe(healthAt(35), false)
		h.Probe(healthAt(65), false)
		h.Probe(healthAt(90), true)
		h.Probe(healthAt(125), false)
		healthState(t, h.Probe(healthAt(155), false), Pending, healthAt(185))
		healthState(t, h.Reconcile(healthAt(185).Add(-time.Nanosecond)), Pending, healthAt(185))
		healthState(t, h.Probe(healthAt(185), false), Open, time.Time{})
	})

	t.Run("current nonreporter application refusal recovers", func(t *testing.T) {
		h := New(healthBoot)
		healthPair(h, healthBoot)
		h.Reconcile(healthAt(90))
		got := h.Contact(healthAt(120), healthIdentity("registered", ""), false)
		healthState(t, got, Healthy, time.Time{})
		if !got.Ended.End.Equal(healthAt(120)) || got.Ended.Witness != ReporterWitness {
			t.Fatalf("authenticated positive evidence did not end episode: %+v", got)
		}
		credit, _ := h.Overlap(healthAt(60), healthAt(120))
		if credit != time.Minute {
			t.Fatalf("overlap = %v, want 1m", credit)
		}
	})

	t.Run("late recovery reconciles before closing", func(t *testing.T) {
		h := New(healthBoot)
		a, _ := healthPair(h, healthBoot)
		got := h.Contact(healthAt(200), a, true)
		if got.Started.Sequence == 0 || got.Started.Sequence != got.Ended.Sequence || !got.Ended.End.Equal(healthAt(200)) {
			t.Fatalf("unobserved confirmed interval was lost: %+v", got)
		}
		if credit, _ := h.Overlap(healthBoot, healthAt(200)); credit != 200*time.Second {
			t.Fatalf("late-reconciled overlap = %v, want 200s", credit)
		}
	})

	t.Run("probe requires success this boot", func(t *testing.T) {
		h := New(healthBoot)
		for _, second := range []int{35, 65, 95, 125, 155} {
			healthState(t, h.Probe(healthAt(second), false), Healthy, time.Time{})
		}
	})

	t.Run("qualified probe third timeout at ninety five", func(t *testing.T) {
		h := New(healthBoot)
		h.Probe(healthBoot, true)
		for _, second := range []int{35, 65} {
			healthState(t, h.Probe(healthAt(second), false), Pending, healthAt(95))
		}
		healthState(t, h.Reconcile(healthAt(94)), Pending, healthAt(95))
		got := h.Probe(healthAt(95), false)
		healthState(t, got, Open, time.Time{})
		if got.Episode.Witness != ProbeWitness || !got.Episode.Start.Equal(healthBoot) {
			t.Fatalf("probe-only episode = %+v", got.Episode)
		}
		recovery := h.Probe(healthAt(110), true)
		healthState(t, recovery, Healthy, time.Time{})
		if !recovery.Ended.End.Equal(healthAt(110)) {
			t.Fatalf("probe success did not close probe-only episode: %+v", recovery)
		}
	})

	t.Run("probe pending cannot be renewed by reconciliation", func(t *testing.T) {
		h := New(healthBoot)
		h.Probe(healthBoot, true)
		h.Probe(healthAt(35), false)
		healthState(t, h.Reconcile(healthAt(94)), Pending, healthAt(95))
		for _, second := range []int{95, 96, 600, 7200} {
			healthState(t, h.Reconcile(healthAt(second)), Healthy, time.Time{})
		}
	})

	t.Run("worker contact prevents probe confirmation", func(t *testing.T) {
		h := New(healthBoot)
		h.Probe(healthBoot, true)
		h.Probe(healthAt(35), false)
		h.Probe(healthAt(65), false)
		h.Contact(healthAt(80), healthIdentity("legacy", ""), false)
		healthState(t, h.Probe(healthAt(95), false), Healthy, time.Time{})
		healthState(t, h.Reconcile(healthAt(170)), Healthy, time.Time{})
	})

	t.Run("one pod failure invisible to healthy probe", func(t *testing.T) {
		h := New(healthBoot)
		h.Contact(healthBoot, healthIdentity("a", "pod-a"), true)
		for second := 0; second <= 7200; second += 30 {
			h.Probe(healthAt(second), true)
			healthState(t, h.Reconcile(healthAt(second)), Healthy, time.Time{})
		}
	})

	t.Run("probe success does not end reporter episode", func(t *testing.T) {
		h := New(healthBoot)
		healthPair(h, healthBoot)
		h.Probe(healthBoot, true)
		h.Reconcile(healthAt(90))
		got := h.Probe(healthAt(95), true)
		healthState(t, got, Open, time.Time{})
		if got.Ended.Sequence != 0 || got.Episode.Witness != ReporterWitness {
			t.Fatalf("healthy advertised path erased reporter failure: %+v", got)
		}
	})

	t.Run("remove frozen cohort and require recovery", func(t *testing.T) {
		h := New(healthBoot)
		a, b := healthPair(h, healthBoot)
		c := healthIdentity("c", "pod-c")
		h.Contact(healthBoot, c, true)
		h.Probe(healthBoot, true)
		h.Reconcile(healthAt(90))
		healthState(t, h.Remove(healthAt(100), a), Open, time.Time{})
		got := h.Remove(healthAt(110), b)
		healthState(t, got, Healthy, time.Time{})
		if !got.Ended.End.Equal(healthAt(110)) || got.Ended.Witness != ReporterWitness {
			t.Fatalf("removal failed to close cohort: %+v", got)
		}
		for _, second := range []int{200, 300, 400} {
			h.Probe(healthAt(second), false)
			healthState(t, h.Reconcile(healthAt(second)), Healthy, time.Time{})
		}
		h.Contact(healthAt(500), a, true)
		healthState(t, h.Reconcile(healthAt(590)), Open, time.Time{})
	})

	t.Run("probe preserves episode after reporter removal", func(t *testing.T) {
		h := New(healthBoot)
		a, _ := healthPair(h, healthBoot)
		h.Probe(healthBoot, true)
		h.Probe(healthAt(35), false)
		h.Probe(healthAt(65), false)
		h.Probe(healthAt(95), false)
		got := h.Remove(healthAt(100), a)
		healthState(t, got, Open, time.Time{})
		if got.Episode.Witness != ProbeWitness || !got.Episode.Start.Equal(healthBoot) {
			t.Fatalf("remaining service witness = %+v", got.Episode)
		}
		healthState(t, h.Probe(healthAt(105), true), Healthy, time.Time{})
	})

	t.Run("new reporter closes old cohort", func(t *testing.T) {
		h := New(healthBoot)
		healthPair(h, healthBoot)
		first := h.Reconcile(healthAt(90)).Episode
		got := h.Contact(healthAt(100), healthIdentity("new", "pod-new"), true)
		healthState(t, got, Healthy, time.Time{})
		if got.Ended.Sequence != first.Sequence || got.ReporterPods != 3 {
			t.Fatalf("new reporter did not recover and join: %+v", got)
		}
		next := h.Reconcile(healthAt(190)).Episode
		if next.Sequence == first.Sequence || !next.Start.Equal(healthAt(100)) || next.ReporterPods != 3 {
			t.Fatalf("new episode did not freeze new cohort: %+v", next)
		}
	})

	t.Run("stale removal cannot remove current identity", func(t *testing.T) {
		mutations := []struct {
			name   string
			change func(*Identity)
		}{
			{"session", func(id *Identity) { id.Session = "new-session" }},
			{"generation", func(id *Identity) { id.Generation++ }},
			{"incarnation", func(id *Identity) { id.Incarnation = "new-incarnation" }},
			{"pod", func(id *Identity) { id.PodUID = "new-pod" }},
		}
		for _, mutation := range mutations {
			t.Run(mutation.name, func(t *testing.T) {
				h := New(healthBoot)
				old, _ := healthPair(h, healthBoot)
				current := old
				mutation.change(&current)
				h.Contact(healthAt(10), current, true)
				h.Remove(healthAt(20), old)
				got := h.Reconcile(healthAt(100))
				healthState(t, got, Open, time.Time{})
				if got.ReporterPods != 2 || !got.Episode.Start.Equal(healthAt(10)) {
					t.Fatalf("stale removal affected replacement: %+v", got)
				}
			})
		}
	})

	t.Run("eligibility can be withdrawn by current contact", func(t *testing.T) {
		h := New(healthBoot)
		a, _ := healthPair(h, healthBoot)
		h.Contact(healthAt(10), a, false)
		got := h.Reconcile(healthAt(200))
		healthState(t, got, Healthy, time.Time{})
		if got.ReporterPods != 1 {
			t.Fatalf("ineligible claim retained reporter membership: %+v", got)
		}
	})

	t.Run("old times clamp at lock", func(t *testing.T) {
		h := New(healthBoot)
		a, _ := healthPair(h, healthBoot)
		h.Reconcile(healthAt(200))
		got := h.Contact(healthAt(10), a, true)
		if !got.At.Equal(healthAt(200)) || !got.Ended.End.Equal(healthAt(200)) {
			t.Fatalf("old contact rewound episode: %+v", got)
		}
		got = h.Reconcile(healthAt(0))
		if !got.At.Equal(healthAt(200)) {
			t.Fatalf("old reconciliation rewound clock: %+v", got)
		}
		h.Probe(healthAt(1), true)
		h.Remove(healthAt(2), healthIdentity("missing", ""))
		healthState(t, h.Reconcile(healthAt(289)), Pending, healthAt(290))
		healthState(t, h.Reconcile(healthAt(290)), Open, time.Time{})
	})

	t.Run("probe episode retains last good probe origin", func(t *testing.T) {
		h := New(healthBoot)
		h.Probe(healthBoot, true)
		h.Probe(healthAt(35), false)
		h.Probe(healthAt(65), false)
		h.Probe(healthAt(95), false)
		h.Contact(healthAt(100), healthIdentity("start", ""), false)
		h.Probe(healthAt(135), false)
		h.Probe(healthAt(165), false)
		got := h.Probe(healthAt(195), false)
		healthState(t, got, Open, time.Time{})
		if !got.Episode.Start.Equal(healthBoot) {
			t.Fatalf("probe episode lost its last successful probe origin: %+v", got)
		}
		if credit, _ := h.Overlap(healthBoot, healthAt(195)); credit != 195*time.Second {
			t.Fatalf("repeated probe interval credited twice: %v", credit)
		}
		h.Contact(healthAt(200), healthIdentity("start", ""), false)
		if credit, _ := h.Overlap(healthBoot, healthAt(200)); credit != 200*time.Second {
			t.Fatalf("settled overlapping probe episodes credited twice: %v", credit)
		}
	})
}

func TestR1HealthProbeUnion(t *testing.T) {
	h := New(healthBoot)
	a, _ := healthPair(h, healthBoot)
	h.Probe(healthBoot, true)
	h.Reconcile(healthAt(90))
	h.Contact(healthAt(100), a, true)
	h.Contact(healthAt(120), a, true)
	h.Reconcile(healthAt(210))
	h.Contact(healthAt(220), a, true)
	h.Remove(healthAt(220), a)
	h.Probe(healthAt(255), false)
	h.Probe(healthAt(285), false)
	state := h.Probe(healthAt(315), false)
	healthState(t, state, Open, time.Time{})
	if !state.Episode.Start.Equal(healthBoot) {
		t.Fatalf("probe-only origin = %v, want %v", state.Episode.Start, healthBoot)
	}
	if credit, _ := h.Overlap(healthBoot, healthAt(315)); credit != 315*time.Second {
		t.Fatalf("backdated open probe union = %v, want 315s", credit)
	}
	h.Contact(healthAt(320), healthIdentity("start", ""), false)
	if credit, _ := h.Overlap(healthBoot, healthAt(320)); credit != 320*time.Second {
		t.Fatalf("backdated settled probe union = %v, want 320s", credit)
	}
	if len(h.intervals) != 1 {
		t.Fatalf("probe interval did not merge all intersected settled intervals: %+v", h.intervals)
	}
}

func TestR1HealthOverlap(t *testing.T) {
	t.Run("uncapped long open and repeated intervals", func(t *testing.T) {
		h := New(healthBoot)
		a, _ := healthPair(h, healthBoot)
		h.Reconcile(healthAt(90))
		for _, second := range []int{3600, 10800} {
			credit, state := h.Overlap(healthBoot, healthAt(second))
			healthState(t, state, Open, time.Time{})
			if credit != time.Duration(second)*time.Second {
				t.Fatalf("open credit at %ds = %v", second, credit)
			}
		}
		h.Contact(healthAt(10800), a, true)
		h.Contact(healthAt(10830), a, true)
		h.Reconcile(healthAt(10920))
		h.Contact(healthAt(11000), a, true)
		rows := []struct{ from, to, seconds int }{
			{0, 11000, 10970}, {60, 11000, 10910}, {10800, 11000, 170},
			{10810, 10820, 0}, {10820, 10840, 10}, {10990, 11050, 10},
			{11000, 11000, 0}, {11080, 11000, 0},
		}
		for _, row := range rows {
			for range 3 {
				credit, _ := h.Overlap(healthAt(row.from), healthAt(row.to))
				if credit != time.Duration(row.seconds)*time.Second {
					t.Fatalf("overlap [%d,%d) = %v, want %ds", row.from, row.to, credit, row.seconds)
				}
			}
		}
	})

	t.Run("generated intervals match independent coverage oracle", func(t *testing.T) {
		random := rand.New(rand.NewPCG(6978, 1))
		for sequence := range 40 {
			h := New(healthBoot)
			a, _ := healthPair(h, healthBoot)
			covered := make([]bool, 4000)
			cursor := 0
			for range 12 {
				gap := random.IntN(30)
				cursor += gap
				h.Contact(healthAt(cursor), a, true)
				length := 90 + random.IntN(140)
				end := cursor + length
				h.Reconcile(healthAt(cursor + 90))
				for second := cursor; second < end; second++ {
					covered[second] = true
				}
				h.Contact(healthAt(end), a, true)
				cursor = end
			}
			for range 80 {
				from, to := random.IntN(cursor+40), random.IntN(cursor+40)
				want := 0
				for second := from; second < to; second++ {
					if covered[second] {
						want++
					}
				}
				got, _ := h.Overlap(healthAt(from), healthAt(to))
				if got != time.Duration(want)*time.Second {
					t.Fatalf("sequence %d query [%d,%d): %v, want %ds", sequence, from, to, got, want)
				}
			}
		}
	})
}

func TestR1HealthRetention(t *testing.T) {
	h := New(healthBoot)
	a, _ := healthPair(h, healthBoot)
	registration := Window{Claim: a.Claim, Sequence: 1}
	lease := Window{Claim: a.Claim, Sequence: 2}
	h.Retain(registration, healthBoot)
	h.Retain(lease, healthAt(50))
	h.Reconcile(healthAt(90))
	h.Contact(healthAt(100), a, true)
	h.Contact(healthAt(120), a, true)
	h.Reconcile(healthAt(210))
	h.Contact(healthAt(220), a, true)
	h.Prune(healthAt(220))
	if credit, _ := h.Overlap(healthBoot, healthAt(220)); credit != 200*time.Second {
		t.Fatalf("active registration lost retained credit: %v", credit)
	}
	h.Retain(registration, healthAt(150))
	h.Prune(healthAt(220))
	if credit, _ := h.Overlap(healthAt(50), healthAt(220)); credit != 150*time.Second {
		t.Fatalf("second active window lost retained credit: %v", credit)
	}
	h.Release(lease)
	h.Prune(healthAt(220))
	if credit, _ := h.Overlap(healthAt(150), healthAt(220)); credit != 70*time.Second {
		t.Fatalf("advanced active window lost retained credit: %v", credit)
	}
	if len(h.intervals) != 1 {
		t.Fatalf("settled interval no window needs was retained: %+v", h.intervals)
	}
	h.Reconcile(healthAt(310))
	h.Release(registration)
	h.Prune(healthAt(10800))
	if len(h.intervals) != 0 {
		t.Fatalf("unneeded settled history survived prune: %+v", h.intervals)
	}
	credit, state := h.Overlap(healthAt(500), healthAt(10800))
	healthState(t, state, Open, time.Time{})
	if credit != 10300*time.Second || !state.Episode.Start.Equal(healthAt(220)) {
		t.Fatalf("pruning truncated ongoing outage: credit %v, state %+v", credit, state)
	}
}

func TestR1HealthConcurrentInputs(t *testing.T) {
	h := New(healthBoot)
	a, b := healthPair(h, healthBoot)
	h.Probe(healthBoot, true)
	for round := range 40 {
		start := make(chan struct{})
		var group sync.WaitGroup
		for operation := range 4 {
			group.Add(1)
			go func(operation int) {
				defer group.Done()
				<-start
				for step := range 20 {
					now := healthAt(round*200 + step*5)
					switch operation {
					case 0:
						h.Contact(now, a, true)
					case 1:
						h.Probe(now, step%4 == 0)
					case 2:
						h.Remove(now, b)
					case 3:
						h.Reconcile(now)
					}
				}
			}(operation)
		}
		close(start)
		group.Wait()
		now := healthAt(round*200 + 100)
		old := a
		a.Generation++
		a.Session = fmt.Sprintf("session-%d", round)
		a.Incarnation = fmt.Sprintf("incarnation-%d", round)
		h.Contact(now, a, true)
		h.Contact(now, b, true)
		h.Remove(now, old)
		state := h.Reconcile(now.Add(90 * time.Second))
		healthState(t, state, Open, time.Time{})
		if state.ReporterPods != 2 || !state.Episode.Start.Equal(now) {
			t.Fatalf("round %d current identity lost after concurrent inputs: %+v", round, state)
		}
		credit, _ := h.Overlap(healthBoot, now.Add(90*time.Second))
		if credit < 0 || credit > now.Add(90*time.Second).Sub(healthBoot) {
			t.Fatalf("round %d incoherent union credit: %v", round, credit)
		}
		for i, interval := range h.intervals {
			if !interval.end.After(interval.start) || (i > 0 && !interval.start.After(h.intervals[i-1].end)) {
				t.Fatalf("round %d overlapping or inverted interval ledger: %+v", round, h.intervals)
			}
		}
	}
}
