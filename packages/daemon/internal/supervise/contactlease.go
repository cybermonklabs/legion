package supervise

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/apihealth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/daemonwait"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type HTTPContact struct {
	Session        string
	Generation     uint64
	Incarnation    string
	CapabilityHash []byte
	BootTokenHash  []byte
	Lease          bool
}

type ContactWindowSnapshot struct {
	Sequence    uint64
	Generation  uint64
	Incarnation string
	Origin      time.Time
	Allowance   time.Duration
	Credit      time.Duration
	Due         time.Time
	PostHello   bool
	Current     bool
	Armed       bool
	ArmedFor    time.Time
}

type ContactWindowsSnapshot struct {
	Claim        claim.Token
	Session      string
	Registration ContactWindowSnapshot
	Lease        ContactWindowSnapshot
}

type contactWindow struct {
	sequence    uint64
	generation  uint64
	incarnation string
	origin      time.Time
	allowance   time.Duration
	credit      time.Duration
	pendingEnd  time.Time
	postHello   bool
}

type contactState struct {
	next         uint64
	registration contactWindow
	lease        contactWindow
	observed     apihealth.Identity
	// A completed runtime stop survives a refused write that restores the old live row.
	stopped string
}

const (
	ContactEpisodeLine  = "daemon contact episode"
	ContactWitnessLine  = "daemon contact witness"
	ContactDeadlineLine = "daemon contact deadline"
	ContactLeaseLine    = "daemon contact lease"
	ContactLapseLine    = "daemon contact lapse"
	ContactStopLine     = "daemon contact stop"
)

func LogContactHealth(log *slog.Logger, snapshot apihealth.Snapshot) {
	for _, transition := range []struct {
		action  string
		episode apihealth.Episode
	}{
		{"start", snapshot.Started}, {"end", snapshot.Ended},
	} {
		if e := transition.episode; e.Sequence != 0 {
			log.Info(ContactEpisodeLine, "action", transition.action, "episode", e.Sequence,
				"start", e.Start, "end", e.End, "witness", uint8(e.Witness), "reporterPods", e.ReporterPods, "at", snapshot.At)
		}
	}
}

func (m *Machine) contactIdentity() apihealth.Identity {
	id := apihealth.Identity{Claim: m.claim.Token, Session: m.claim.Session, Generation: m.claim.Generation}
	if loc := m.claim.Locator; loc != nil {
		id.Incarnation, id.PodUID = loc.Incarnation, locatorPod(loc)
	}
	return id
}

func (m *Machine) contactEligible() bool {
	return m.deps.ContactReportingContract > 0 && m.claim.PluginContract >= m.deps.ContactReportingContract
}

func (m *Machine) ObserveHTTPContact(input HTTPContact) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil || m.claim.Locator == nil || m.contactStopped() || m.processGone || m.claim.DeathCharged ||
		input.Generation != m.claim.Generation || input.Incarnation != m.claim.Locator.Incarnation ||
		(m.claim.Session != "" && !m.claim.HoldsSession(input.Session)) {
		return false
	}
	secret := len(input.CapabilityHash) != 0 && len(input.BootTokenHash) == 0 && HoldsCapability(m.claim.State) &&
		subtle.ConstantTimeCompare(input.CapabilityHash, m.claim.CapabilityHash) == 1
	boot := len(input.BootTokenHash) != 0 && len(input.CapabilityHash) == 0 &&
		(IsStarting(m.claim.State) || HoldsCapability(m.claim.State)) &&
		subtle.ConstantTimeCompare(input.BootTokenHash, m.claim.BootTokenHash) == 1
	if !secret && !boot {
		return false
	}
	now := m.deps.Clock.Now()
	id := m.contactIdentity()
	if m.deps.ContactHealth != nil {
		eligible := m.contactEligible() && SaidReady(m.claim.State)
		m.logHealth(m.deps.ContactHealth.Contact(now, id, eligible))
		if eligible {
			m.contact.observed = id
		}
		m.log.Info(ContactWitnessLine, "witness", "worker", "action", "contact", "session", id.Session,
			"generation", id.Generation, "incarnation", id.Incarnation, "podUID", id.PodUID,
			"reporter", eligible && id.PodUID != "", "lease", secret && input.Lease, "at", now)
	}
	m.reconcileContactWindow(TimerRegistration, now, "contact")
	m.reconcileContactWindow(TimerContactLease, now, "contact")
	if secret && input.Lease && m.contactEligible() && SaidReady(m.claim.State) {
		m.startContactLease(now, "renew")
	}
	return true
}

func (m *Machine) logHealth(snapshot apihealth.Snapshot) { LogContactHealth(m.log, snapshot) }

func (m *Machine) contactWindow(kind TimerKind) *contactWindow {
	if kind == TimerRegistration {
		return &m.contact.registration
	}
	return &m.contact.lease
}

func (m *Machine) retainContact(w contactWindow) {
	if m.deps.ContactHealth != nil && w.sequence != 0 {
		m.deps.ContactHealth.Retain(apihealth.Window{Claim: m.claim.Token, Sequence: w.sequence}, w.origin)
	}
}

func (m *Machine) releaseContact(kind TimerKind) {
	if kind == TimerRegistration {
		m.contactPending.Store(false)
	}
	w := m.contactWindow(kind)
	if w.sequence != 0 {
		m.reconcileContactWindow(kind, m.deps.Clock.Now(), "end")
	}
	if w.sequence != 0 && m.deps.ContactHealth != nil {
		m.deps.ContactHealth.Release(apihealth.Window{Claim: m.claim.Token, Sequence: w.sequence})
	}
	*w = contactWindow{}
}

func (m *Machine) beginContactWindow(kind TimerKind, origin time.Time, allowance time.Duration, postHello bool) {
	m.releaseContact(kind)
	m.contact.next++
	w := m.contactWindow(kind)
	*w = contactWindow{sequence: m.contact.next, generation: m.claim.Generation, origin: origin, allowance: allowance, postHello: postHello}
	if m.claim.Locator != nil {
		w.incarnation = m.claim.Locator.Incarnation
	}
	m.retainContact(*w)
}

func (m *Machine) armRegistration() {
	if m.ctx.Err() != nil || m.claim.Locator == nil || m.contactStopped() {
		return
	}
	w := &m.contact.registration
	postHello := m.claim.State != StateLaunching
	if w.sequence == 0 || w.generation != m.claim.Generation || w.incarnation != m.claim.Locator.Incarnation || postHello && !w.postHello {
		allowance := runtime.RegistrationDeadline(m.deps.Timeouts.Boot, m.deps.Timeouts.RegistrationIntervals, 0)
		if postHello {
			allowance += daemonwait.RestartBudget
		} else {
			allowance += m.deps.Runtime.ProvisionBound()
		}
		m.beginContactWindow(TimerRegistration, m.deps.Clock.Now(), allowance, postHello)
		m.log.Info(ContactDeadlineLine, "action", "start", "timer", string(TimerRegistration),
			"session", m.claim.Session, "generation", w.generation, "incarnation", w.incarnation,
			"window", w.sequence, "origin", w.origin, "credit", w.credit, "due", w.origin.Add(w.allowance))
	}
	m.contactPending.Store(true)
	m.armAt(TimerRegistration, w.origin.Add(w.allowance+w.credit), "")
}

func (m *Machine) startContactLease(origin time.Time, action string) {
	if !m.contactEligible() || !SaidReady(m.claim.State) || m.claim.Locator == nil || m.contactStopped() || m.ctx.Err() != nil {
		return
	}
	m.beginContactWindow(TimerContactLease, origin, daemonwait.ContactLease, false)
	w := m.contact.lease
	if !m.launchMet() {
		m.armAt(TimerContactLease, w.origin.Add(w.allowance), "")
	}
	m.log.Info(ContactLeaseLine, "action", action, "session", m.claim.Session, "generation", w.generation,
		"incarnation", w.incarnation, "window", w.sequence, "origin", w.origin, "due", w.origin.Add(w.allowance), "at", m.deps.Clock.Now())
	m.pruneContact()
}

func (m *Machine) buildContact(event string) {
	if event == doubtEventRestart {
		m.contact = contactState{}
	} else {
		id := m.contactIdentity()
		for _, kind := range []TimerKind{TimerRegistration, TimerContactLease} {
			w := m.contactWindow(kind)
			if w.generation != id.Generation || w.incarnation != id.Incarnation {
				m.releaseContact(kind)
			}
		}
	}
	if SaidReady(m.claim.State) && m.contactEligible() && !m.claim.DeathCharged && !m.contactStopped() {
		if w := m.contact.lease; w.sequence != 0 {
			m.armAt(TimerContactLease, w.origin.Add(w.allowance+w.credit), "")
		} else if event == doubtEventRestart {
			origin := m.deps.ContactBoot
			if origin.IsZero() {
				origin = m.deps.Clock.Now()
			}
			m.startContactLease(origin, "boot")
		}
	}
	m.syncContact()
}

func (m *Machine) syncContact() {
	if m.contactStopped() {
		m.endContact()
		return
	}
	id := m.contactIdentity()
	if observed := m.contact.observed; observed.Incarnation != "" &&
		(observed != id || !SaidReady(m.claim.State) || !m.contactEligible() || m.processGone || m.claim.DeathCharged) {
		m.removeContactReporter()
	}
	if !SaidReady(m.claim.State) || m.claim.Locator == nil || !m.contactEligible() {
		m.disarm(TimerContactLease)
		if !m.keepContactWindow(TimerContactLease) {
			m.releaseContact(TimerContactLease)
		}
	} else if !m.processGone && !m.claim.DeathCharged && !m.launchMet() {
		if w := m.contact.lease; w.sequence == 0 {
			origin := m.claim.LastReady
			if m.deps.ContactBoot.After(origin) {
				origin = m.deps.ContactBoot
			}
			if origin.IsZero() {
				origin = m.deps.Clock.Now()
			}
			m.startContactLease(origin, "restored")
		} else if _, armed := m.timers[TimerContactLease]; !armed {
			m.armAt(TimerContactLease, w.origin.Add(w.allowance+w.credit), "")
		}
	}
	if SaidReady(m.claim.State) || m.claim.Locator == nil || !IsStarting(m.claim.State) {
		m.disarm(TimerRegistration)
		m.contactPending.Store(false)
		if !m.keepContactWindow(TimerRegistration) {
			m.releaseContact(TimerRegistration)
		}
	}
	if m.processGone || m.claim.DeathCharged {
		m.pauseContact()
	} else if m.launchMet() {
		m.disarm(TimerRegistration)
		m.disarm(TimerContactLease)
	}
	m.pruneContact()
}

func (m *Machine) pruneContact() {
	if m.deps.ContactHealth != nil {
		m.logHealth(m.deps.ContactHealth.Prune(m.deps.Clock.Now()))
	}
}

func (m *Machine) endContact() {
	m.removeContactReporter()
	for _, kind := range []TimerKind{TimerRegistration, TimerContactLease} {
		m.disarm(kind)
		m.releaseContact(kind)
	}
	m.pruneContact()
}

func (m *Machine) removeContactReporter() {
	if observed := m.contact.observed; observed.Incarnation != "" && m.deps.ContactHealth != nil {
		now := m.deps.Clock.Now()
		m.logHealth(m.deps.ContactHealth.Remove(now, observed))
		m.log.Info(ContactWitnessLine, "witness", "worker", "action", "remove", "session", observed.Session,
			"generation", observed.Generation, "incarnation", observed.Incarnation, "podUID", observed.PodUID, "at", now)
	}
	m.contact.observed = apihealth.Identity{}
}

func (m *Machine) pauseContact() {
	if m.contactStopped() {
		m.endContact()
		return
	}
	m.removeContactReporter()
	// The registration deadline stays armed: a death whose relaunch is refused keeps its process,
	// and that deadline is then what retires and relaunches it.
	m.disarm(TimerContactLease)
	m.contactPending.Store(false)
}

func (m *Machine) contactStopped() bool {
	return m.claim.Locator != nil && m.claim.Locator.Incarnation == m.contact.stopped
}

func (m *Machine) noteContactStop(loc *runtime.Locator) {
	if loc == nil {
		return
	}
	m.contact.stopped = loc.Incarnation
	if m.contactStopped() {
		m.endContact()
	}
}

// An owed end can still rebuild over the previous process; its excluded time must remain retained.
func (m *Machine) keepContactWindow(kind TimerKind) bool {
	w := m.contactWindow(kind)
	return m.owedWrite != nil && m.previous != nil && w.sequence != 0 &&
		w.incarnation == m.previous.Incarnation && w.incarnation != m.contact.stopped
}

func (m *Machine) contactDue(kind TimerKind) bool {
	w := m.contactWindow(kind)
	if w.sequence == 0 {
		return true
	}
	now := m.deps.Clock.Now()
	snapshot := m.reconcileContactWindow(kind, now, "expiry")
	due := w.origin.Add(w.allowance + w.credit)
	if now.Before(due) {
		m.armAt(kind, due, "")
		return false
	}
	if snapshot.State == apihealth.Open {
		m.armAt(kind, now.Add(daemonwait.ContactPeriod), "")
		return false
	}
	if snapshot.State == apihealth.Pending {
		if w.pendingEnd.IsZero() {
			w.pendingEnd = snapshot.RecheckAt
			m.log.Info(ContactDeadlineLine, "action", "pending", "timer", string(kind),
				"session", m.claim.Session, "generation", w.generation, "incarnation", w.incarnation,
				"window", w.sequence, "origin", w.origin, "credit", w.credit,
				"due", due, "recheckAt", w.pendingEnd, "at", now)
		}
		if now.Before(w.pendingEnd) {
			m.armAt(kind, w.pendingEnd, "")
			return false
		}
	}
	return true
}

func contactLeaseExpired(m *Machine, ctx context.Context, _ Event) error {
	if !m.contactDue(TimerContactLease) {
		return nil
	}
	if m.claim.Locator == nil {
		m.endContact()
		return nil
	}
	w, loc := m.contact.lease, *m.claim.Locator
	m.log.Warn(ContactLapseLine, "session", m.claim.Session, "generation", m.claim.Generation,
		"incarnation", loc.Incarnation, "window", w.sequence, "origin", w.origin, "credit", w.credit,
		"due", w.origin.Add(w.allowance+w.credit), "at", m.deps.Clock.Now())
	if err := m.makeStop(ctx, processStop{loc: &loc}); err != nil {
		m.log.Error(ContactStopLine, "outcome", "refused", "session", m.claim.Session, "generation", m.claim.Generation,
			"incarnation", loc.Incarnation, "window", w.sequence, "at", m.deps.Clock.Now(), "errorClass", stopRefusalClass(err))
		m.armAt(TimerContactLease, m.deps.Clock.Now().Add(m.deps.Timeouts.Probe), "")
		return &contactStopError{token: m.claim.Token, err: err}
	}
	m.log.Info(ContactStopLine, "outcome", "stopped", "session", m.claim.Session, "generation", m.claim.Generation,
		"incarnation", loc.Incarnation, "window", w.sequence, "at", m.deps.Clock.Now())
	m.endContact()
	observation := runtime.Observation{Locator: loc, Kind: runtime.Gone, At: m.deps.Clock.Now(), Detail: "the contact lease lapsed"}
	m.recordProcessVerdict(observation)
	return m.died(ctx, observation)
}

// The runtime's error can carry its request's URL or response, and the timer line logs whatever this
// decision returns. So the returned error's text names a fixed class only, while errors.Is and
// errors.As still read the runtime's error.
type contactStopError struct {
	token claim.Token
	err   error
}

func (e *contactStopError) Error() string {
	return fmt.Sprintf("stop %s after its contact lease lapsed: the runtime refused the stop (%s)", e.token, stopRefusalClass(e.err))
}

func (e *contactStopError) Unwrap() error { return e.err }

func stopRefusalClass(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	default:
		return "runtime"
	}
}

func (m *Machine) currentTimer(ev Timer) bool {
	a, ok := m.timers[ev.Kind]
	if !ok || a.seq != ev.Seq || ev.Generation != m.claim.Generation || a.deliveryID != ev.DeliveryID {
		return false
	}
	if ev.Kind == TimerRegistration || ev.Kind == TimerContactLease {
		w := m.contactWindow(ev.Kind)
		return m.claim.Locator != nil && ev.Incarnation == m.claim.Locator.Incarnation &&
			ev.Incarnation == w.incarnation && ev.Window == w.sequence
	}
	return true
}

func (m *Machine) stopContactTimers() {
	for kind := range m.timers {
		// A pod start's grant is still decided on the ended context, which gives the pod to the
		// next start (podStartDue).
		if kind != TimerPodStart {
			m.disarm(kind)
		}
	}
	m.endContact()
}

func (m *Machine) RegistrationPending() bool {
	return m.ctx.Err() == nil && m.contactPending.Load()
}

// Recovery on another claim changes this window's credit without waking this machine.
// Evidence reads reconcile it without running a durable decision or changing the armed timer.
func (m *Machine) ContactWindows() ContactWindowsSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.deps.Clock.Now()
	m.reconcileContactWindow(TimerRegistration, now, "snapshot")
	m.reconcileContactWindow(TimerContactLease, now, "snapshot")
	return ContactWindowsSnapshot{Claim: m.claim.Token, Session: m.claim.Session,
		Registration: m.contactWindowSnapshot(TimerRegistration),
		Lease:        m.contactWindowSnapshot(TimerContactLease)}
}

func (m *Machine) contactWindowSnapshot(kind TimerKind) ContactWindowSnapshot {
	w := m.contactWindow(kind)
	if w.sequence == 0 {
		return ContactWindowSnapshot{}
	}
	armed, exists := m.timers[kind]
	return ContactWindowSnapshot{Sequence: w.sequence, Generation: w.generation, Incarnation: w.incarnation,
		Origin: w.origin, Allowance: w.allowance, Credit: w.credit, Due: w.origin.Add(w.allowance + w.credit),
		PostHello: w.postHello, Armed: exists, ArmedFor: armed.due,
		Current: m.ctx.Err() == nil && m.claim.Locator != nil && !m.contactStopped() &&
			!m.processGone && !m.claim.DeathCharged && w.generation == m.claim.Generation &&
			w.incarnation == m.claim.Locator.Incarnation}
}

func (m *Machine) reconcileContactWindow(kind TimerKind, now time.Time, reason string) apihealth.Snapshot {
	w := m.contactWindow(kind)
	snapshot := apihealth.Snapshot{At: now}
	if w.sequence == 0 {
		return snapshot
	}
	before := w.credit
	if m.deps.ContactHealth != nil && (kind != TimerRegistration || w.postHello) {
		credit, observed := m.deps.ContactHealth.Overlap(w.origin, now)
		snapshot = observed
		m.logHealth(snapshot)
		if credit > w.credit {
			w.credit = credit
		}
	}
	if w.credit != before || reason == "snapshot" || reason == "ready" || reason == "end" {
		armed, exists := m.timers[kind]
		m.log.Info(ContactDeadlineLine, "action", "calculate", "reason", reason, "timer", string(kind),
			"session", m.claim.Session, "generation", w.generation, "incarnation", w.incarnation, "window", w.sequence,
			"origin", w.origin, "allowance", w.allowance, "postHello", w.postHello, "credit", w.credit,
			"due", w.origin.Add(w.allowance+w.credit), "armed", exists, "armedFor", armed.due, "at", now,
			"episode", snapshot.Episode.Sequence, "witness", uint8(snapshot.Episode.Witness))
	}
	return snapshot
}
