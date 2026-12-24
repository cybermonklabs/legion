package leasetime

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

func launched(attempts []Attempt) string {
	parts := make([]string, len(attempts))
	for i, a := range attempts {
		if a.Refused() {
			parts[i] = fmt.Sprintf("%v+%v", a.At, a.Delay())
		} else {
			parts[i] = "renewed " + a.At.String()
		}
	}
	return strings.Join(parts, ", ")
}

func TestSurvivesWalksEachRenewersOwnRetrySchedule(t *testing.T) {
	const ns = time.Nanosecond
	for _, c := range []struct {
		what         string
		renewer      Renewer
		lease, sweep time.Duration
		gapStart     time.Duration
		attempts     string
		renewed      time.Duration
		survives     bool
	}{
		{
			what:    "agent-secrets-helper, the largest lease that lapses at a 5-second sweep",
			renewer: RenewerHelper, lease: 90 * time.Second, sweep: 5 * time.Second,
			gapStart: 30 * time.Second,
			attempts: "30s+30s, renewed 1m30s",
			renewed:  90 * time.Second, survives: false,
		},
		{
			what:    "agent-secrets-helper, one second more at a 5-second sweep",
			renewer: RenewerHelper, lease: 91 * time.Second, sweep: 5 * time.Second,
			gapStart: 30333333333 * ns,
			attempts: "30.333333333s+30s, renewed 1m30.333333333s",
			renewed:  90333333333 * ns, survives: true,
		},
		{
			what:    "agent-secrets renew, the largest lease that lapses at a 10-second sweep",
			renewer: RenewerAgentSecrets, lease: 104 * time.Second, sweep: 10 * time.Second,
			gapStart: 34666666666 * ns,
			attempts: "34.666666666s+0s, 36.666666666s+0s, 40.666666666s+15.999999999s, 1m4.666666665s+30s, renewed 1m44.666666665s",
			renewed:  104666666665 * ns, survives: false,
		},
		{
			what:    "agent-secrets renew, one second more at a 10-second sweep",
			renewer: RenewerAgentSecrets, lease: 105 * time.Second, sweep: 10 * time.Second,
			gapStart: 35 * time.Second,
			attempts: "35s+0s, 37s+0s, 41s+15.999999999s, 1m4.999999999s+30s, renewed 1m44.999999999s",
			renewed:  104999999999 * ns, survives: true,
		},
		{
			what:    "agent-secrets-helper, the largest lease that lapses at a 60-second sweep",
			renewer: RenewerHelper, lease: 359 * time.Second, sweep: time.Minute,
			gapStart: 119666666666 * ns,
			attempts: "1m59.666666666s+0s, 3m19.444444444s+0s, 4m12.629629629s+17.037037036s, 4m59.666666665s+30s, renewed 5m59.666666665s",
			renewed:  359666666665 * ns, survives: false,
		},
		{
			what:    "agent-secrets-helper, one second more at a 60-second sweep",
			renewer: RenewerHelper, lease: 360 * time.Second, sweep: time.Minute,
			gapStart: 120 * time.Second,
			attempts: "2m0s+0s, 3m20s+0s, 4m13.333333333s+16.666666666s, 4m59.999999999s+30s, renewed 5m59.999999999s",
			renewed:  359999999999 * ns, survives: true,
		},
		{
			what:    "agent-secrets renew, a lease the two-outcome model accepted",
			renewer: RenewerAgentSecrets, lease: 100 * time.Second, sweep: 10 * time.Second,
			gapStart: 33333333333 * ns,
			attempts: "33.333333333s+0s, 35.333333333s+0s, 39.333333333s+15.999999999s, 1m3.333333332s+30s, renewed 1m43.333333332s",
			renewed:  103333333332 * ns, survives: false,
		},
		{
			what:    "agent-secrets-helper, a lease the two-outcome model accepted",
			renewer: RenewerHelper, lease: 355 * time.Second, sweep: time.Minute,
			gapStart: 118333333333 * ns,
			attempts: "1m58.333333333s+0s, 3m17.222222222s+0s, 4m9.814814814s+18.518518518s, 4m58.333333332s+30s, renewed 5m58.333333332s",
			renewed:  358333333332 * ns, survives: false,
		},
	} {
		t.Run(c.what, func(t *testing.T) {
			p := Production().WorstFor(c.renewer, c.lease, c.sweep)
			if p.GapStart != c.gapStart || p.GapEnd != c.gapStart+NotServingSweeps*c.sweep {
				t.Errorf("gap [%v, %v), want it to begin at %v and last %d sweeps", p.GapStart, p.GapEnd, c.gapStart, NotServingSweeps)
			}
			if got := launched(p.Attempts); got != c.attempts {
				t.Errorf("renewals %s,\n     want %s", got, c.attempts)
			}
			if p.Renewed != c.renewed || p.Survived() != c.survives {
				t.Errorf("renewed at %v, survived %v; want %v and %v", p.Renewed, p.Survived(), c.renewed, c.survives)
			}
		})
	}
}

func TestNoOutageRenewsLaterThanWorstForFound(t *testing.T) {
	m := Production()
	for _, sweep := range []time.Duration{time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second, time.Minute} {
		gap := NotServingSweeps * sweep
		for lease := 30 * time.Second; lease <= 400*time.Second; lease += 11 * time.Second {
			for _, r := range Renewers() {
				worst := m.WorstFor(r, lease, sweep)
				first := m.firstWait(r, lease)
				got, how := time.Duration(0), ""
				if sweep == time.Second {
					got, how = m.scanFailures(r, lease, first+gap, first, 0, time.Second), "a grid of every failure instant"
				} else {
					got, how = m.sampleFailures(r, lease, first+gap, 10000), "ten thousand sampled walks"
				}
				if got > worst.Renewed {
					t.Fatalf("%s at lease %v sweep %v: %s renews at %v, later than the %v WorstFor found",
						r, lease, sweep, how, got, worst.Renewed)
				}
			}
		}
	}
}

func (m Model) scanFailures(r Renewer, lease, gapEnd, at, wait, step time.Duration) time.Duration {
	if at >= gapEnd {
		return at
	}
	worst := time.Duration(0)
	for delay := time.Duration(0); delay <= m.ClientTimeout; delay += step {
		_, next, kept := m.step(r, lease, at, wait, delay)
		if got := m.scanFailures(r, lease, gapEnd, next, kept, step); got > worst {
			worst = got
		}
	}
	return worst
}

func (m Model) sampleFailures(r Renewer, lease, gapEnd time.Duration, walks int) time.Duration {
	draw := rand.New(rand.NewPCG(uint64(lease), uint64(gapEnd)))
	worst := time.Duration(0)
	for walk := range walks + 2 {
		at, wait := m.firstWait(r, lease), time.Duration(0)
		for at < gapEnd {
			delay := time.Duration(draw.Int64N(int64(m.ClientTimeout) + 1))
			switch walk {
			case 0:
				delay = 0
			case 1:
				delay = m.ClientTimeout
			}
			_, next, kept := m.step(r, lease, at, wait, delay)
			at, wait = next, kept
		}
		worst = max(worst, at)
	}
	return worst
}

func TestShortestIsTheWorseOfTheTwoRenewers(t *testing.T) {
	m := Production()
	for _, c := range []struct {
		sweep time.Duration
		floor time.Duration
		by    Renewer
	}{
		{time.Second, 91 * time.Second, RenewerHelper},
		{5 * time.Second, 91 * time.Second, RenewerHelper},
		{10 * time.Second, 105 * time.Second, RenewerAgentSecrets},
		{15 * time.Second, 158 * time.Second, RenewerHelper},
		{20 * time.Second, 180 * time.Second, RenewerHelper},
		{30 * time.Second, 225 * time.Second, RenewerHelper},
		{time.Minute, 360 * time.Second, RenewerHelper},
	} {
		if got := m.Shortest(c.sweep); got != c.floor {
			t.Errorf("Shortest(%v) = %v, want %v", c.sweep, got, c.floor)
		}
		if got := m.ShortestFor(c.by, c.sweep); got != c.floor {
			t.Errorf("at sweep %v the floor %v is meant to be %s's own, but that renewer's is %v", c.sweep, c.floor, c.by, got)
		}
	}
	for seconds := 1; seconds <= 60; seconds++ {
		sweep := time.Duration(seconds) * time.Second
		shortest := m.Shortest(sweep)
		if shortest <= 0 {
			t.Fatalf("Shortest(%v) found no lease that survives", sweep)
		}
		if worse := max(m.ShortestFor(RenewerAgentSecrets, sweep), m.ShortestFor(RenewerHelper, sweep)); worse != shortest {
			t.Errorf("at sweep %v the shortest lease is %v, but the worse of the two renewers' own floors is %v", sweep, shortest, worse)
		}
	}
}

func TestShortestLeavesEveryDeploymentBooting(t *testing.T) {
	m := Production()
	for seconds := 1; seconds <= 60; seconds++ {
		sweep := time.Duration(seconds) * time.Second
		if !m.Survives(900*time.Second, sweep) {
			t.Errorf("the default lease of 900 s is refused at a sweep of %v", sweep)
		}
		floor := m.Shortest(sweep)
		for lease := floor; lease <= maxSearchedLease*time.Second; lease += time.Second {
			if !m.Survives(lease, sweep) {
				t.Fatalf("at sweep %v the floor is %v but a lease of %v is refused", sweep, floor, lease)
			}
		}
	}
}

func TestScaleDoesNotOverflowAndPreservesUnit(t *testing.T) {
	prod := Production()
	if got := prod.Scale(time.Second); got != prod {
		t.Fatalf("Production().Scale(1s) = %+v, want %+v unchanged", got, prod)
	}
	for _, unit := range []time.Duration{
		time.Millisecond,
		3 * time.Millisecond,
		25 * time.Millisecond,
		50 * time.Millisecond,
		500 * time.Millisecond,
		time.Second,
	} {
		scaled := prod.Scale(unit)
		want := Model{
			BackoffInitial: 2 * unit,
			BackoffMax:     10 * unit,
			HelperMinRenew: 30 * unit,
			ClientTimeout:  30 * unit,
			Unit:           unit,
		}
		if scaled != want {
			t.Errorf("Production().Scale(%v) = %+v, want %+v", unit, scaled, want)
		}
		sweep := 5 * unit
		if got := scaled.Shortest(sweep); got != 91*unit {
			t.Errorf("Scale(%v).Shortest(%v) = %v, want %v", unit, sweep, got, 91*unit)
		}
		if !scaled.Survives(91*unit, sweep) {
			t.Errorf("Scale(%v).Survives(%v, %v) = false, want true", unit, 91*unit, sweep)
		}
		if scaled.Survives(90*unit, sweep) {
			t.Errorf("Scale(%v).Survives(%v, %v) = true, want false", unit, 90*unit, sweep)
		}
	}
}
