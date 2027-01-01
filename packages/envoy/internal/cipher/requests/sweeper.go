package requests

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/machine"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

// SweepRecoveredMessage is logged, at INFO, by Tick for one of its sweeps on the first run of that
// sweep that succeeds after one that failed, followed by sweep=<the sweep's name in sweeps>. One
// message names the recovery of each sweep, the sweep field saying which, so one text finds
// every recovery in the log. No broker metric counts a sweep or its outcome, and no alert this
// repository describes reads these lines: a sweep's failures and recoveries are read in the log.
//
// A sweep's failure line is its own message in sweeps, at WARN, followed by sweep= and error=. It
// is written on the first failure of a run of failures and not again until this line has ended
// that run, as enroll.ServingClock.Run logs its beats: a database that stays away for an hour
// writes two lines for each sweep, not one every BROKER_SWEEP_SECONDS.
const SweepRecoveredMessage = "broker sweeper: a sweep that failed succeeded again"

// sweep is one of the sweeps Tick runs, in Tick's order: an index into sweeps and into
// Sweeper.failing.
type sweep int

const (
	sweepLapsedEnrollments sweep = iota
	sweepDormantEnrollments
	sweepPendingRequests
	sweepPendingMachineLogins
	sweepSpentOAuthState
	sweepRetireIssuerKeys
	sweepExpiredBrowserSessions
	sweepEndedGrantPlaceholders
	sweepExpiredGoogleTokens
	sweepOrdinaryGradeObservations
	sweepOwedWakes
)

// sweeps names each sweep: name is the sweep field of both of its lines, and failed the message
// of its failure line.
var sweeps = [...]struct{ name, failed string }{
	sweepLapsedEnrollments:         {"lapsed-enrollments", "broker sweeper: end lapsed enrollments"},
	sweepDormantEnrollments:        {"dormant-enrollments", "broker sweeper: end dormant enrollments"},
	sweepPendingRequests:           {"pending-requests", "broker sweeper: expire or deny pending requests"},
	sweepPendingMachineLogins:      {"pending-machine-logins", "broker sweeper: expire pending machine logins"},
	sweepSpentOAuthState:           {"spent-oauth-state", "broker sweeper: delete spent OAuth state"},
	sweepRetireIssuerKeys:          {"retire-issuer-keys", "broker sweeper: retire unused issuer keys"},
	sweepExpiredBrowserSessions:    {"expired-browser-sessions", "broker sweeper: delete expired browser sessions"},
	sweepEndedGrantPlaceholders:    {"ended-grant-placeholders", "broker sweeper: delete the placeholders of grants that have ended"},
	sweepExpiredGoogleTokens:       {"expired-google-tokens", "broker sweeper: delete expired Google service account token records"},
	sweepOrdinaryGradeObservations: {"ordinary-grade-observations", "broker sweeper: delete the ordinary grade observations that no reader can use"},
	sweepOwedWakes:                 {"owed-wakes", "broker sweeper: send the wakes that sessions are owed"},
}

// Sweeper is the one thing that ends what no human decides: every tick it ends the enrollments
// whose lease lapsed (revoking their grants and cancelling their pending requests), ends the
// dormant enrollments whose carry window passed, expires overdue
// pending agent_secret requests, denies on a broker with
// BROKER_SIGNIN=off each pending one a broker with sign-in on left or leaves, under the committed
// policy head alone (Machine.denyUndecidable), expires overdue pending machine logins,
// deletes spent OAuth state (oauthstore.Store.Sweep), retires unused issuer keys
// (oauthstore.Store.RetireIssuerKeys), deletes expired browser sessions, airlock placeholders
// of ended grants, and expired Google service account token records, deletes the expired ordinary
// grade observations that no reader can use (store.Store.SweepOrdinaryGradeObservations, at most
// store.OrdinaryGradeObservationSweepBatch at a tick), and sends each session the
// wake it is owed for a request that expired or was denied so (Machine.Wakes), all
// read fresh from Postgres, never from memory, so a restart resumes exactly where the rows are. A
// lease that ran out while no broker was serving is not lapsed (enroll.Service.EndLapsed), so the
// first sweep after an outage never ends it for that: the broker's serving clock
// (enroll.ServingClock) gives it the time back instead.
type Sweeper struct {
	Enrollments   *enroll.Service
	Machine       *Machine
	MachineLogins *machine.Service
	OAuth         *oauthstore.Store
	Interval      time.Duration
	// Log is the logger the lines this Sweeper writes of its own go to, as Machine.Log is the
	// machine's: nil is slog.Default(), read at each line (logger). A line a sweep has Machine
	// write goes to Machine's Log.
	Log *slog.Logger
	// failing is, for each sweep, whether its last run failed (settle), which is the whole of
	// what this Sweeper remembers between ticks: the rows are read fresh every tick.
	failing [len(sweeps)]bool
}

func (s *Sweeper) Run(ctx context.Context) {
	ticker := time.NewTicker(s.Interval)
	defer ticker.Stop()
	for {
		s.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Tick runs one sweep: lapsed enrollments, then the dormant enrollments whose carry window
// passed, then agent_secret requests, then machine logins, then
// spent OAuth state, then unused issuer keys, then expired browser sessions, then the airlock
// placeholders of ended grants, then expired Google service account token records, then the
// ordinary grade observations that no reader can use, then the wakes
// that sessions are owed, last since a hub or a listener that does not answer holds that sweep for
// its whole bound. Each
// sweep's own failure does not stop the others — they share nothing but the ticker — and is
// logged when it starts a run of failures, not at every tick of that run (settle).
// Lapsed enrollments go first, so a request whose session is gone is cancelled with it rather
// than expired and its owner woken; the carry sweep follows them, so a lapse that leaves an
// enrollment dormant with the carry turned off (enroll.Service.Carry 0) is finished in the same
// tick. One Sweeper's ticks run one at a time, as Run's do: Tick reads and writes the state
// settle keeps, under no lock.
func (s *Sweeper) Tick(ctx context.Context) {
	ended, err := s.Enrollments.EndLapsed(ctx)
	for _, e := range ended {
		s.logger().Info("broker sweeper: ended an enrollment whose lease lapsed", "enrollment_id", e.ID, "kind", e.Kind,
			"runtime_id", e.RuntimeID, "slot", e.Slot, "lease_expired_at", e.LeaseExpires,
			"grants_revoked", e.GrantsRevoked, "requests_cancelled", e.RequestsCancelled, "left_dormant", e.Dormant, "handed_to", e.HandedTo)
	}
	s.settle(ctx, sweepLapsedEnrollments, err)
	carried, err := s.Enrollments.EndCarried(ctx)
	for _, e := range carried {
		s.logger().Info("broker sweeper: ended a dormant enrollment whose carry window passed", "enrollment_id", e.ID,
			"kind", e.Kind, "runtime_id", e.RuntimeID, "slot", e.Slot, "session_id", e.SessionID,
			"dormant_since", e.DormantSince, "grants_revoked", e.GrantsRevoked, "requests_cancelled", e.RequestsCancelled)
	}
	s.settle(ctx, sweepDormantEnrollments, err)
	now := time.Now()
	_, err = s.Machine.ExpirePending(ctx, now)
	s.settle(ctx, sweepPendingRequests, errors.Join(err, s.Machine.denyUndecidable(ctx, now)))
	s.settle(ctx, sweepPendingMachineLogins, s.MachineLogins.ExpirePending(ctx, now))
	s.settle(ctx, sweepSpentOAuthState, s.OAuth.Sweep(ctx))
	s.settle(ctx, sweepRetireIssuerKeys, s.OAuth.RetireIssuerKeys(ctx))
	deleted, err := s.Machine.Store.DeleteExpiredBrowserSessions(ctx, now)
	s.settle(ctx, sweepExpiredBrowserSessions, err)
	if err == nil && deleted > 0 {
		s.logger().Info("broker sweeper: deleted expired browser sessions", "count", deleted)
	}
	deleted, err = s.Machine.deleteSpentPlaceholders(ctx)
	s.settle(ctx, sweepEndedGrantPlaceholders, err)
	if err == nil && deleted > 0 {
		s.logger().Info("broker sweeper: deleted the placeholders of grants that have ended", "count", deleted)
	}
	_, err = s.Machine.Store.Pool.Exec(ctx, `delete from google_account_live_tokens where account in (
			select account from google_account_live_tokens
			where expires_at <= statement_timestamp()
			for update skip locked)`)
	s.settle(ctx, sweepExpiredGoogleTokens, err)
	_, err = s.Machine.Store.SweepOrdinaryGradeObservations(ctx, store.OrdinaryGradeObservationSweepBatch)
	s.settle(ctx, sweepOrdinaryGradeObservations, err)
	if s.Machine.Wakes != nil {
		s.settle(ctx, sweepOwedWakes, s.Machine.Wakes.SendOwed(ctx, time.Now()))
	}
}

// settle logs a change in one sweep's state, keyed on whether its last run failed and never on
// an error's text, as enroll.ServingClock.Run logs its beats: the sweep's failure line at the
// first failure of a run, SweepRecoveredMessage at the first success after one, and nothing for a
// run that goes on as the one before it went. A run that ends once ctx has, the broker shutting
// down, says nothing of the database: it logs nothing and leaves the state as it was.
func (s *Sweeper) settle(ctx context.Context, sw sweep, err error) {
	switch {
	case ctx.Err() != nil:
	case err != nil && !s.failing[sw]:
		s.logger().Warn(sweeps[sw].failed, "sweep", sweeps[sw].name, "error", err)
		s.failing[sw] = true
	case err == nil && s.failing[sw]:
		s.logger().Info(SweepRecoveredMessage, "sweep", sweeps[sw].name)
		s.failing[sw] = false
	}
}

// logger is the logger of the lines this Sweeper writes of its own (Sweeper.Log): Log, or
// slog.Default() when nil, read at each call.
func (s *Sweeper) logger() *slog.Logger {
	if s.Log == nil {
		return slog.Default()
	}
	return s.Log
}
