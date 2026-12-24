package leasetime

import "time"

const (
	NotServingSweeps = 3

	RenewDivisor = 3

	RenewBackoffInitial = 2 * time.Second
	RenewBackoffMax     = 10 * time.Second

	HelperMinRenew = 30 * time.Second

	RenewClientTimeout = 30 * time.Second

	maxSearchedLease = 3600
)

func RenewAfter(leaseLeft time.Duration) time.Duration { return leaseLeft / RenewDivisor }

func NextBackoff(current time.Duration) time.Duration { return Production().NextBackoff(current) }

func HelperRenewAfter(leaseLeft, minRenew time.Duration) time.Duration {
	return max(minRenew, leaseLeft/RenewDivisor)
}

type Renewer string

const (
	RenewerAgentSecrets Renewer = "agent-secrets renew"
	RenewerHelper       Renewer = "agent-secrets-helper"
)

func Renewers() []Renewer { return []Renewer{RenewerAgentSecrets, RenewerHelper} }

type Model struct {
	BackoffInitial, BackoffMax time.Duration
	HelperMinRenew             time.Duration
	ClientTimeout              time.Duration
	Unit                       time.Duration
}

func Production() Model {
	return Model{
		BackoffInitial: RenewBackoffInitial,
		BackoffMax:     RenewBackoffMax,
		HelperMinRenew: HelperMinRenew,
		ClientTimeout:  RenewClientTimeout,
		Unit:           time.Second,
	}
}

func (m Model) Scale(unit time.Duration) Model {
	if unit == m.Unit {
		return m
	}
	at := func(d time.Duration) time.Duration {
		return (d/m.Unit)*unit + ((d%m.Unit)*unit)/m.Unit
	}
	return Model{
		BackoffInitial: at(m.BackoffInitial),
		BackoffMax:     at(m.BackoffMax),
		HelperMinRenew: at(m.HelperMinRenew),
		ClientTimeout:  at(m.ClientTimeout),
		Unit:           unit,
	}
}

func (m Model) NextBackoff(current time.Duration) time.Duration {
	if current <= 0 {
		return m.BackoffInitial
	}
	return min(2*current, m.BackoffMax)
}

type Attempt struct {
	At     time.Duration
	Failed time.Duration
}

func (a Attempt) Refused() bool        { return a.Failed != 0 }
func (a Attempt) Delay() time.Duration { return a.Failed - a.At }

type Phase struct {
	Renewer          Renewer
	Lease            time.Duration
	GapStart, GapEnd time.Duration
	Attempts         []Attempt
	Renewed          time.Duration
}

func (p Phase) Survived() bool { return p.Renewed < p.Lease }

func (m Model) Survives(lease, sweep time.Duration) bool {
	for _, r := range Renewers() {
		if renewed, _ := m.worstRenewal(r, lease, NotServingSweeps*sweep); renewed >= lease {
			return false
		}
	}
	return true
}

func (m Model) WorstFor(r Renewer, lease, sweep time.Duration) Phase {
	gap := NotServingSweeps * sweep
	_, refusals := m.worstRenewal(r, lease, gap)
	return m.Walk(r, lease, gap, m.firstWait(r, lease), m.worstDelays(r, lease, gap, refusals)...)
}

func (m Model) worstRenewal(r Renewer, lease, gap time.Duration) (renewed time.Duration, refusals int) {
	first := m.firstWait(r, lease)
	end := first + gap
	lo, loWait := first, time.Duration(0)
	hi, hiWait := first, time.Duration(0)
	for step := 1; lo < end; step++ {
		_, next, kept := m.step(r, lease, min(hi, end-1), hiWait, m.ClientTimeout)
		if next >= end && next > renewed {
			renewed, refusals = next, step
		}
		_, loNext, loKept := m.step(r, lease, lo, loWait, 0)
		lo, loWait = loNext, loKept
		hi, hiWait = next, kept
	}
	return renewed, refusals
}

func (m Model) worstDelays(r Renewer, lease, gap time.Duration, refusals int) []time.Duration {
	if refusals <= 0 {
		return nil
	}
	target := m.firstWait(r, lease) + gap - 1
	lo, hi := time.Duration(0), time.Duration(refusals-1)*m.ClientTimeout
	for lo < hi {
		if budget := lo + (hi-lo+1)/2; m.spend(r, lease, refusals, budget).at <= target {
			lo = budget
		} else {
			hi = budget - 1
		}
	}
	return append(m.spend(r, lease, refusals, lo).delays, m.ClientTimeout)
}

type spent struct {
	delays []time.Duration
	at     time.Duration
}

func (m Model) spend(r Renewer, lease time.Duration, refusals int, budget time.Duration) spent {
	s := spent{delays: make([]time.Duration, refusals-1)}
	for i := len(s.delays) - 1; i >= 0 && budget > 0; i-- {
		s.delays[i] = min(budget, m.ClientTimeout)
		budget -= s.delays[i]
	}
	at, wait := m.firstWait(r, lease), time.Duration(0)
	for _, delay := range s.delays {
		_, next, kept := m.step(r, lease, at, wait, delay)
		at, wait = next, kept
	}
	s.at = at
	return s
}

func (m Model) step(r Renewer, lease, at, previous, delay time.Duration) (failed, next, kept time.Duration) {
	failed = at + min(max(delay, 0), m.ClientTimeout)
	kept = m.waitAfterFailure(r, previous, lease-failed)
	return failed, failed + kept, kept
}

func (m Model) Walk(r Renewer, lease, gap, gapStart time.Duration, delays ...time.Duration) Phase {
	p := Phase{Renewer: r, Lease: lease, GapStart: gapStart, GapEnd: gapStart + gap}
	at, wait := m.firstWait(r, lease), time.Duration(0)
	for i := 0; ; i++ {
		if at < p.GapStart || at >= p.GapEnd {
			p.Attempts = append(p.Attempts, Attempt{At: at})
			p.Renewed = at
			return p
		}
		var delay time.Duration
		if i < len(delays) {
			delay = delays[i]
		}
		failed, next, kept := m.step(r, lease, at, wait, delay)
		p.Attempts = append(p.Attempts, Attempt{At: at, Failed: failed})
		at, wait = next, kept
	}
}

func (m Model) Shortest(sweep time.Duration) time.Duration {
	return m.shortest(func(lease time.Duration) bool { return m.Survives(lease, sweep) })
}

func (m Model) ShortestFor(r Renewer, sweep time.Duration) time.Duration {
	return m.shortest(func(lease time.Duration) bool { return m.WorstFor(r, lease, sweep).Survived() })
}

func (m Model) shortest(survives func(lease time.Duration) bool) time.Duration {
	for seconds := 1; seconds <= maxSearchedLease; seconds++ {
		if lease := time.Duration(seconds) * m.Unit; survives(lease) {
			return lease
		}
	}
	return 0
}

func (m Model) firstWait(r Renewer, lease time.Duration) time.Duration {
	if r == RenewerHelper {
		return HelperRenewAfter(lease, m.HelperMinRenew)
	}
	return RenewAfter(lease)
}

func (m Model) waitAfterFailure(r Renewer, previous, remaining time.Duration) time.Duration {
	if r == RenewerHelper {
		return HelperRenewAfter(remaining, m.HelperMinRenew)
	}
	return m.NextBackoff(previous)
}
