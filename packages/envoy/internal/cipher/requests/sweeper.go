package requests

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// SweepRecoveredMessage is logged, at INFO, by Tick for one of its sweeps on the first run of that
// sweep that succeeds after one that failed, followed by sweep=<the sweep's name in sweeps>. One
// message names the recovery of all nine sweeps, the sweep field saying which, so one text finds
// every recovery in the log. No broker metric counts a sweep or its outcome, and no alert this
// repository describes reads these lines: a sweep's failures and recoveries are read in the log.
//
// A sweep's failure line is its own message in sweeps, at WARN, followed by sweep= and error=. It
// is written on the first failure of a run of failures and not again until this line has ended
// that run, as enroll.ServingClock.Run logs its beats: a database that stays away for an hour
// writes two lines for each sweep, not one every BROKER_SWEEP_SECONDS.
const SweepRecoveredMessage = "broker sweeper: a sweep that failed succeeded again"

// FinalGrantFailedMessage is logged, at WARN, by Tick's final-grants sweep for an all-granted
// per-key request whose final grant check (Machine.FinalizeKeyRequest) failed and left it pending,
// followed by record=, request= and error=, the check's cause. It is written at the first failure
// of a run of that request's failures and not again until a check grants or ends the request, as
// a sweep's failure line is: a group that stays unread for an hour writes one line, not one every
// BROKER_SWEEP_SECONDS. The sweep checks the request again at every tick until a check grants it,
// a deterministic denial ends it, or its pending deadline does (the pending-requests sweep).
const FinalGrantFailedMessage = "broker sweeper: the final grant check of an all-granted request failed; the request stays pending and the sweep checks it again"

// FinalGrantEndedMessage is logged, at INFO, by Tick's final-grants sweep when its check of an
// all-granted per-key request granted it, or ended it denied for a deterministic denial, followed
// by record=, request=, state= (granted or denied) and detail=, the denial's reason.
const FinalGrantEndedMessage = "broker sweeper: the final grant check of an all-granted request ended it"

// sweep is one of the nine sweeps Tick runs, in Tick's order: an index into sweeps and into
// Sweeper.failing.
type sweep int

const (
	sweepLapsedEnrollments sweep = iota
	sweepDormantEnrollments
	sweepPendingRequests
	sweepPendingMachineLogins
	sweepSpentOAuthState
	sweepExpiredBrowserSessions
	sweepEndedGrantPlaceholders
	sweepJudgeHolds
	sweepFinalGrants
)

// sweeps names each sweep: name is the sweep field of both of its lines, and failed the message
// of its failure line.
var sweeps = [...]struct{ name, failed string }{
	sweepLapsedEnrollments:      {"lapsed-enrollments", "broker sweeper: end lapsed enrollments"},
	sweepDormantEnrollments:     {"dormant-enrollments", "broker sweeper: end dormant enrollments"},
	sweepPendingRequests:        {"pending-requests", "broker sweeper: expire or deny pending requests"},
	sweepPendingMachineLogins:   {"pending-machine-logins", "broker sweeper: expire pending machine logins"},
	sweepSpentOAuthState:        {"spent-oauth-state", "broker sweeper: delete spent OAuth state"},
	sweepExpiredBrowserSessions: {"expired-browser-sessions", "broker sweeper: delete expired browser sessions"},
	sweepEndedGrantPlaceholders: {"ended-grant-placeholders", "broker sweeper: delete the placeholders of grants that have ended"},
	sweepJudgeHolds:             {"judge-holds", "broker sweeper: hand over unresolved keys whose judge hold expired"},
	sweepFinalGrants:            {"final-grants", "broker sweeper: run the final grant check of each all-granted per-key request again"},
}

// Sweeper is the one thing that ends what no human decides: every tick it ends the enrollments
// whose lease lapsed (revoking their grants and cancelling their pending requests), ends the
// dormant enrollments whose carry window passed, expires overdue
// pending agent_secret requests (waking each one's owner), denies on a broker with
// BROKER_SIGNIN=off each pending one a broker with sign-in on left or leaves, under the committed
// policy head alone (Machine.denyUndecidable), expires overdue pending machine logins,
// deletes spent OAuth state (oauthstore.Store.Sweep), deletes expired browser sessions,
// deletes the airlock placeholders of grants that have ended, hands over unresolved
// judge keys whose original hold expired, and runs the final grant check again for each per-key
// request whose every key is granted but which that check left pending — all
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
	Wake          func(ctx context.Context, enrollmentID, requestID, state string)
	// Log is the logger the lines this Sweeper writes of its own go to, as Machine.Log is the
	// machine's: nil is slog.Default(), read at each line (logger). A line a sweep has Machine
	// write goes to Machine's Log.
	Log *slog.Logger
	// failing is, for each sweep, whether its last run failed (settle), and finalFailing the
	// all-granted requests whose last final grant check failed (finalGrants): together the whole
	// of what this Sweeper remembers between ticks, the rows being read fresh every tick.
	failing      [len(sweeps)]bool
	finalFailing map[string]bool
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
// spent OAuth state, then expired browser sessions, then the airlock placeholders of grants that
// have ended, then unresolved judge keys whose holds expired, then the final grant check of each
// all-granted per-key request. Each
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
	// The pending-requests sweep: the overdue expire, and on a broker with BROKER_SIGNIN=off the
	// denial of every request a broker with sign-in on left or leaves pending
	// (Machine.denyUndecidable), each one's session woken once with the state it reached. The
	// denial is fenced: behind the committed policy head it denies nothing and answers no error.
	// One sweep, so a failure of either is one run of failures.
	expired, err := s.Machine.expirePending(ctx, now)
	denied, deniedErr := s.Machine.denyUndecidable(ctx, now)
	s.settle(ctx, sweepPendingRequests, errors.Join(err, deniedErr))
	for _, ended := range []struct {
		requests []endedRequest
		state    string
	}{{expired, "expired"}, {denied, "denied"}} {
		for _, r := range ended.requests {
			if s.Wake != nil {
				s.Wake(ctx, r.EnrollmentID, r.ID, ended.state)
			}
		}
	}
	s.settle(ctx, sweepPendingMachineLogins, s.MachineLogins.ExpirePending(ctx, now))
	s.settle(ctx, sweepSpentOAuthState, s.OAuth.Sweep(ctx))
	deleted, err := s.Machine.Store.DeleteExpiredBrowserSessions(ctx, now)
	s.settle(ctx, sweepExpiredBrowserSessions, err)
	if err == nil && deleted > 0 {
		s.logger().Info("broker sweeper: deleted expired browser sessions", "count", deleted)
	}
	// The placeholders of a revoked or expired grant, which the table would otherwise keep for
	// as long as the grant row lives. Deleting them is safe at the moment the grant ends,
	// whatever still holds one: every read of a placeholder checks its grant's liveness first
	// (AirlockConnection), so such a placeholder already opens nothing, and the only thing the
	// rows still do is answer a 407 a little more slowly. A deleted grant takes its rows with
	// it through the foreign key's on delete cascade; this is for the far commoner grant that
	// ends without being deleted.
	deleted, err = s.Machine.deleteSpentPlaceholders(ctx)
	s.settle(ctx, sweepEndedGrantPlaceholders, err)
	if err == nil && deleted > 0 {
		s.logger().Info("broker sweeper: deleted the placeholders of grants that have ended", "count", deleted)
	}
	s.settle(ctx, sweepJudgeHolds, s.Machine.handOverDueJudgeKeys(ctx))
	s.settle(ctx, sweepFinalGrants, s.finalGrants(ctx))
}

// handOverDueJudgeKeys uses the runner's pending-parent and controller CAS.
// Concurrent completion or cancellation cannot produce another move or notice.
func (m *Machine) handOverDueJudgeKeys(ctx context.Context) error {
	rows, err := m.Store.Pool.Query(ctx, `select r.record_id from requests r
		where r.decision_mode='per-key' and r.state='pending' and r.pending_expires_at>clock_timestamp()
		and r.judge_until<=clock_timestamp() and exists(select 1 from request_secrets k
			where k.request_id=r.id and k.key_controller='judge' and k.key_result='pending')
		order by r.id`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if _, err := m.HandOverJudgeKeys(ctx, id, nil, "hold-expired", true); err != nil &&
			!errors.Is(err, ErrTerminal) && !errors.Is(err, ErrExpired) && !errors.Is(err, ErrJudgeHolds) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// finalGrants runs the final grant check (Machine.FinalizeKeyRequest) again for each pending
// per-key request whose every key that needs a decision is granted: one whose check at its last
// key's result failed and left it pending with every key's result kept, as a stale group read or a
// Dispatch read that failed does. Each check runs under the judge's one bound on Dispatch
// (JudgeDispatchOn), as the runner's own check does, and moves the request as it would there:
// granted once, or denied once for a refusal that ends a key's decision (perKeyRefusalEnds), its
// session then woken with that state; or left pending, FinalGrantFailedMessage logged at the first
// failure of its run (finalFailing). A request another writer settled first is left as it is. The
// sweep's own failure is its read of the requests; a check that fails is its request's line, not
// the sweep's. Once ctx has ended, the broker shutting down, it logs nothing more and keeps
// finalFailing as it was.
func (s *Sweeper) finalGrants(ctx context.Context) error {
	rows, err := s.Machine.Store.Pool.Query(ctx, `select r.record_id,r.id,r.enrollment_id from requests r
		where r.decision_mode='per-key' and r.state='pending' and r.pending_expires_at>clock_timestamp()
		and not exists(select 1 from request_secrets k
			where k.request_id=r.id and k.decision='approval' and k.key_result is distinct from 'granted')
		order by r.id`)
	if err != nil {
		return err
	}
	type allGranted struct{ RecordID, RequestID, EnrollmentID string }
	due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[allGranted])
	if err != nil {
		return err
	}
	failing := make(map[string]bool, len(due))
	for _, r := range due {
		check, stop := JudgeDispatchOn(ctx, s.Machine.clock(), time.Time{})
		d, err := s.Machine.FinalizeKeyRequest(check, r.RecordID)
		stop()
		if ctx.Err() != nil {
			return nil
		}
		switch {
		case errors.Is(err, ErrTerminal) || errors.Is(err, ErrExpired):
			// Another writer granted, denied, cancelled or expired it first.
		case err == nil && d.State != "pending":
			s.logger().Info(FinalGrantEndedMessage, "record", r.RecordID, "request", r.RequestID, "state", d.State, "detail", d.Detail)
			if s.Wake != nil {
				s.Wake(ctx, r.EnrollmentID, r.RequestID, d.State)
			}
		default:
			if err == nil {
				err = d.FinalizeError
			}
			if !s.finalFailing[r.RecordID] {
				s.logger().Warn(FinalGrantFailedMessage, "record", r.RecordID, "request", r.RequestID, "error", err)
			}
			failing[r.RecordID] = true
		}
	}
	s.finalFailing = failing
	return nil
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
