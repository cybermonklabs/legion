package daemon

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

// cleanSessionStop is what a machine calls once a claim's agent process has ended — a probe
// judged it gone, or a suspension's stop returned (supervise.Deps.SessionGone): it deletes that
// session's registration from the Envoy listener, so the listener reads the session `gone` at
// once instead of holding its issue claims for the whole live window, and
// a message to a released role raises the wake that brings it back rather than being stored for
// a session nothing reads (the role claim stays until the listener's reaper frees it,
// notify.HTTPPublisher.DeleteSession). It runs on the same client the daemon's notices go through
// (listenerCredential.publisher), beside controllerProber, on the same base URL and credential: the
// bearer, or the daemon's own broker token, which the listener takes for this stop of another
// session's registration because it is a Legion daemon's (its daemonCaller).
//
// The machine calls it inside its own decision, under its lock, so the read and the delete run on
// a goroutine of their own, on a context of their own that only cleanSessionStopBudget ends (send):
// not the decision's, which the machine's caller can end the moment the decision returns, and not
// supervision's, which the halt cancels. inFlight is told when the stop starts and, if it counted
// it, when it ends (sessionStopsInFlight says which stops the daemon's stop waits for).
// goneAt, the moment the stop belongs to, is read here, inside the decision, where no lock is
// waited on: for a death before any relaunch (Machine.died calls sessionGone first), and for a
// suspension once the runtime's stop has returned, which both runtimes do only when the process
// has ended, so the process's last heartbeat lands before it.
//
// That delete must never take the registration of the process that replaced the ended one. For
// a death the very decision that asks for the stop goes on to relaunch the claim under the same
// session id (Machine.died); for a suspension a later wake resumes it under that id, which can
// register before the stop's read is answered. Either relaunch registers that id again. So the
// stop names the ended process's own registration — its client instance id, read from the
// listener first (send) — and carries goneAt beside it, and the listener deletes only under
// both. What each condition is for, and why neither alone would do, is on
// notify.DeleteConditions.
//
// The listener keeps the entry when either condition refuses it, so the id rescues no
// registration the moment refuses: a heartbeat whose write lands after the moment, or a listener
// clock ahead of this daemon's, is kept even where the id names the ended process, and that
// session waits for its record to expire.
//
// The read and the delete share one budget, cleanSessionStopBudget, so a listener that never
// answers does not leave the stop in flight for as long as it likes, and nothing else ends them:
// send says why the daemon's stop must not.
//
// A listener that refuses the delete, keeps the registration, or cannot be reached costs the
// session nothing beyond the wait it already had: the registration lapses on its own when its
// record expires (the session bucket's maximum age, 5 minutes by default). With no listener
// configured nothing is told.
func cleanSessionStop(inFlight *sessionStopsInFlight, envoyURL string, credential listenerCredential, log *slog.Logger, registry *metrics.Registry) func(string) {
	if envoyURL == "" {
		return nil
	}
	stop := sessionStop{sessions: credential.publisher(envoyURL), log: log, registry: registry}
	return func(session string) {
		goneAt := time.Now()
		counted := inFlight.start()
		go func() {
			if counted {
				defer inFlight.end()
			}
			stop.send(session, goneAt)
		}()
	}
}

// roleHolderLookup is the supervisor's read of a role's holder at the Envoy listener
// (supervise.Deps.RoleHolder, notify.HTTPPublisher.RoleHolder), which a forget of a session its
// claim does not hold asks before it clears anything (supervise's mayForget), presenting
// credential. With no listener configured it is nil, and nothing is asked.
func roleHolderLookup(envoyURL string, credential listenerCredential) func(ctx context.Context, role string) (holder, state string, err error) {
	if envoyURL == "" {
		return nil
	}
	return credential.publisher(envoyURL).RoleHolder
}

// sessionStopsInFlight counts the clean stops of session registrations in flight
// (cleanSessionStop), which no decision waits for and the halt does not end. The daemon's stop
// waits for them last, in a final wait (supervision.stop), and that wait is for every clean stop
// started before it began: one sent before the halt, and one sent after it while the daemon's
// stop still waits for the decisions. Each runs to its own budget (cleanSessionStopBudget), so
// one sent late can still be in flight when the stop's budget runs out: run then stops waiting at
// that budget and logs `legion daemon stopped waiting for its work`, whose `deciding` names no
// claim when that stop is all that is left (awaitStop).
//
// A stop started once the final wait has begun is not counted and nothing waits for it: it runs,
// uncounted, to its own budget. A decision can still send one then: a timer the halt did not
// disarm fires its decision on a goroutine of its own, straight into the machine rather than
// through the supervisor the halt closed (Machine.arm), and a death that decision judges sends a
// stop (Machine.died). A sync.WaitGroup has no such cut-off: an Add that starts its count from
// zero while its Wait runs races that Wait, which the race detector reports, and an Add in the
// instant a Done brings the count to zero under a blocked Wait panics. The zero value counts
// nothing and has no wait begun.
type sessionStopsInFlight struct {
	mu    sync.Mutex
	count int
	// waiting is whether the final wait has begun, and drained, made when it begins, is closed
	// once it has and no counted stop is left.
	waiting bool
	drained chan struct{}
}

// start counts one stop, unless the final wait has begun, and reports whether it counted it. A
// stop it counted calls end when it ends.
func (s *sessionStopsInFlight) start() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting {
		return false
	}
	s.count++
	return true
}

// end is the end of a stop start counted.
func (s *sessionStopsInFlight) end() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count--
	if s.waiting && s.count == 0 {
		close(s.drained)
	}
}

// wait begins the final wait, after which start counts no stop, and blocks until every stop
// start counted has ended.
func (s *sessionStopsInFlight) wait() {
	s.mu.Lock()
	if !s.waiting {
		s.waiting = true
		s.drained = make(chan struct{})
		if s.count == 0 {
			close(s.drained)
		}
	}
	drained := s.drained
	s.mu.Unlock()
	<-drained
}

// sessionStop sends this daemon's clean stops, one call of send each; cleanSessionStop says when a
// machine asks for one and what the delete's two conditions keep. It holds what every stop
// shares: the listener client, the log that says what became of each stop, and the budget a
// stop's read and delete share, cleanSessionStopBudget when zero; only a test sets another.
type sessionStop struct {
	sessions *notify.HTTPPublisher
	log      *slog.Logger
	registry *metrics.Registry
	budget   time.Duration
}

// send is the work of the goroutine cleanSessionStop starts, with goneAt the moment the machine
// told it the process had ended: a probe's judgement of a death, or the return of a suspension's
// stop. It reads what the listener holds for the session and then deletes that registration by
// name: one read, one delete, one answer, and nothing is sent twice.
//
// A read the listener does not answer sends no delete at all. The moment is this daemon's own,
// but the instance id is not: a failed read leaves unknown whether the entry names a client
// process, and a delete sent then would rest on the moment alone for an entry that may well name
// one, which is the case where the id is the relaunch's guard against a daemon clock ahead of
// the listener's. An entry the listener answers with no instance id is known to name none, so
// the moment-only delete is the only delete there is, and it is sent. A registration left
// standing lapses when its record expires, the wait the session already had. An answer of no
// registration is the outcome the stop asked for, already reached.
//
// It reports the stop refused, kept or done, one line either way, since no decision reads its
// answer. The listener keeps a registration for three separate reasons — another client
// instance owns it, it was written after the moment, or the delete lost its compare-and-swap —
// so the line says only that it was kept and carries the listener's own words for which
// (SessionDeleted.Reason), beside the two conditions the stop named and the registration the
// read answered with. The registration is what the read saw, not what the delete compared, so
// where the entry changed between the two the line cannot say whose write refused it; where it
// did not, it tells a stop refused for a successor's registration from one refused for the ended
// process's own last heartbeat without asking the listener anything.
//
// Nothing but its budget ends it: not the decision that sent it, and not the daemon's stop, which
// waits for it or leaves it running (sessionStopsInFlight). The halt ends the machines' context,
// but a decision can return just before the halt with its stop still in flight — an idle release
// the workflow's outbox decided on serve's context, not the machines', or an operator's
// suspension a route decided — and a released claim is the one a message's wake acts on. Cut
// short there, its stop would leave the registration standing, and a message to the role would
// be stored for a session that reads nothing, with no wake raised, until the registration's
// record expires.
func (s sessionStop) send(session string, goneAt time.Time) {
	budget := s.budget
	if budget == 0 {
		budget = cleanSessionStopBudget
	}
	ctx, cancel := context.WithTimeout(backgroundMetrics(s.registry), budget)
	defer cancel()
	registration, err := s.sessions.ReadSessionRegistration(ctx, session)
	if err != nil {
		s.log.Warn("the Envoy listener did not answer what a dead role's session registration is, so no clean stop was sent",
			"session", session, "error", err)
		return
	}
	if !registration.Registered {
		s.log.Info("the Envoy listener answered no registration of a dead role's session, so none was stopped", "session", session)
		return
	}
	stopped, err := s.sessions.DeleteSession(ctx, session, notify.DeleteConditions{
		ClientInstanceID:   registration.ClientInstanceID,
		NotRegisteredAfter: goneAt,
	})
	if err != nil {
		// A refused delete and an unreachable listener did not stop the session, and an answer
		// that could not be read to its end leaves whether it did unknown; the error says which.
		s.log.Warn("the Envoy listener did not confirm the clean stop of a dead role's session", "session", session, "error", err)
		return
	}
	if !stopped.Deleted {
		s.log.Info("the Envoy listener kept the registration of a dead role's session",
			"session", session, "goneAt", goneAt.UnixMilli(),
			"clientInstanceID", registration.ClientInstanceID, "lastSeen", registration.LastSeen,
			"reason", stopped.Reason)
		return
	}
	s.log.Info("the Envoy session of a role whose process is gone was stopped", "session", session)
}
