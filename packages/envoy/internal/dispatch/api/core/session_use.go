package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	sessionUseTimeout  = time.Second
	sessionUseSettings = `set local lock_timeout = '200ms'`
	sessionTieRetry    = `select set_config('lock_timeout', ceil(extract(epoch from current_setting('transaction_timeout')::interval) * 800)::text, true)
		where current_setting('lock_timeout')::interval not between interval '1 ms' and current_setting('transaction_timeout')::interval * 0.8`
)

type missedRecord struct{ what, reason string }

func heldToOneProject(caller ciphertoken.Caller) bool {
	return (caller.ProjectScope == cipheroauth.ProjectScopeNamed || caller.ResultsOnly) && len(caller.Projects) == 1
}

func lostEveryProject(caller ciphertoken.Caller) bool {
	return len(caller.Projects) == 0 && len(caller.RefusedProjects()) > 0
}

func (s *Server) recordProvenSession(ctx context.Context, caller ciphertoken.Caller) error {
	use := store.SessionUse{Session: caller.Session, Person: caller.Person, Projects: caller.Projects, Lost: lostEveryProject(caller), Broker: true}
	if heldToOneProject(caller) {
		use.Project = caller.Projects[0]
	}
	return s.recordSessionUse(ctx, use, nil)
}

func (s *Server) recordNamedSession(ctx context.Context, caller model.Actor, session string) error {
	if CredentialProvesSession(caller) {
		return nil
	}
	return s.recordSessionUse(ctx, namedSessionUse(caller, session), nil)
}

func namedSessionUse(caller model.Actor, session string) store.SessionUse {
	use := store.SessionUse{Session: session}
	if caller.Owner != nil {
		use.Person = model.CanonicalLogin(*caller.Owner)
	}
	if caller.Credential != nil {
		use.Projects, use.Lost = caller.Credential.Projects, caller.Credential.LostProjects
	}
	return use
}

func (s *Server) WriteAsSession(r *http.Request, caller model.Actor, session string, supplied *model.Actor) error {
	NoteActorSession(r, session, supplied)
	return s.recordNamedSession(r.Context(), caller, session)
}

func (s *Server) ActThroughSession(r *http.Request, session string) error {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return ErrNoAdmittedCaller
	}
	accesslog.NoteActingSession(r.Context(), session)
	return s.recordNamedSession(r.Context(), caller, session)
}

// ReadThroughSession records a read that names session as a use of it: only where a personal token
// makes the read, and only where session is not known to act for another person.
//
// A read that leaves something out while session has no record gives wholeUnrecorded, which tells
// whether it is whole all the same. It is asked once the record failed. Where it says no, or fails,
// the record gets the longer second try, and a record that fails again fails the read.
func (s *Server) ReadThroughSession(r *http.Request, session string, wholeUnrecorded func(context.Context) (bool, error)) error {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return ErrNoAdmittedCaller
	}
	if !HoldsPersonalToken(caller) {
		return nil
	}
	if err := s.RefuseNamedConversationSession(r.Context(), s.Database(), caller, session); err != nil {
		if RefusesAnotherPerson(err) {
			return nil
		}
		return err
	}
	accesslog.NoteActingSession(r.Context(), session)
	err := s.recordSessionUse(r.Context(), namedSessionUse(caller, session), wholeUnrecorded)
	if _, refused := errors.AsType[*apicode.Refused](err); err == nil || refused {
		return err
	}
	return fmt.Errorf("%w: %w", Errorf(apicode.InternalError,
		"the session's use could not be recorded, so nothing was read; retry the request"), err)
}

// HoldsPersonalToken is whether caller's credential is a personal token.
func HoldsPersonalToken(caller model.Actor) bool {
	return caller.Credential != nil && caller.Credential.TokenID != ""
}

// RefusesAnotherPerson is whether err is the refusal of a session that acts for another person, and
// no failure to read its owner.
func RefusesAnotherPerson(err error) bool {
	var refused *apicode.Refused
	return errors.As(err, &refused) && refused.Code == apicode.ActorSessionMismatch
}

func (s *Server) recordSessionUse(ctx context.Context, use store.SessionUse, wholeUnrecorded func(context.Context) (bool, error)) error {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil
	}
	if use.Session == "" || len(use.Session) > store.MaxSessionIDBytes || s.SessionRecords.recorded(use) {
		return nil
	}
	request := ctx
	ctx = store.WithSystemWork(store.AsideFromRequest(asof.WithoutCut(ctx)))
	settled, err := s.writeSessionUseBriefly(ctx, use)
	if err != nil {
		if _, stale := errors.AsType[*legion.StaleEpochError](err); stale {
			return err
		}
		if s.mayGoUnrecorded(ctx, s.Deps.Store.Pool, use) && s.readsWhole(request, wholeUnrecorded) {
			reason := missedRecordReason(err)
			s.Log().Warn("dispatch: a session's use was not recorded, so the request goes on without the record",
				"session", use.Session, "reason", reason, "count", s.SessionRecords.miss("use", reason), "error", err)
			return nil
		}
		if settled, err = s.writeSessionUseBounded(ctx, use); err != nil {
			return err
		}
	}
	if settled {
		s.SessionRecords.mu.Lock()
		s.SessionRecords.remember(use.Session).use = use
		s.SessionRecords.mu.Unlock()
	}
	return nil
}

func missedRecordReason(err error) string {
	state := store.ReadSQLState(err)
	switch {
	case state.Is(pgerrcode.LockNotAvailable, pgerrcode.DeadlockDetected):
		return "lock"
	case state.Is(pgerrcode.QueryCanceled, store.TransactionTimeout), errors.Is(err, context.DeadlineExceeded):
		return "time"
	}
	return "error"
}

func (s *Server) mayGoUnrecorded(ctx context.Context, q store.Queryer, use store.SessionUse) bool {
	ctx, cancel := s.Clock().WithTimeout(ctx, sessionUseTimeout)
	defer cancel()
	required, err := access.SessionUseRequired(ctx, q, use)
	return err == nil && !required
}

func (s *Server) readsWhole(ctx context.Context, wholeUnrecorded func(context.Context) (bool, error)) bool {
	if wholeUnrecorded == nil {
		return true
	}
	ctx, cancel := s.Clock().WithTimeout(ctx, sessionUseTimeout)
	defer cancel()
	whole, err := wholeUnrecorded(ctx)
	return err == nil && whole
}

func (s *Server) writeSessionUseBriefly(ctx context.Context, use store.SessionUse) (bool, error) {
	ctx, cancel := s.Clock().WithTimeout(ctx, sessionUseTimeout)
	defer cancel()
	tx, err := s.Deps.Store.Pool.BeginSet(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, sessionUseSettings)
	if err != nil {
		return false, err
	}
	return s.writeSessionUse(ctx, tx, use)
}

func (s *Server) writeSessionUseBounded(ctx context.Context, use store.SessionUse) (bool, error) {
	ctx, cancel := BoundedTransaction(ctx)
	defer cancel()
	settled := false
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err == nil {
		defer tx.Rollback(ctx)
		if err = limitToTransactionBound(ctx, tx); err == nil {
			settled, err = s.writeSessionUse(ctx, tx, use)
		}
	}
	if stoppedBeforeCommit(ctx, err) {
		return false, Errorf(apicode.TransactionTimeout,
			"the session's use could not be recorded within %s, so the request was not applied; retry the request",
			ServerTransactionBound)
	}
	return settled, err
}

func (s *Server) writeSessionUse(ctx context.Context, tx pgx.Tx, use store.SessionUse) (bool, error) {
	defer tx.Rollback(ctx)
	settled := false
	if err := store.AsOwner(ctx, tx, store.OwnerRecordsSessionUse, func(tx pgx.Tx) error {
		var err error
		settled, err = store.RecordSessionUse(ctx, tx, use)
		return err
	}); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return settled, nil
}

func (s *Server) tieSession(ctx context.Context, pool *store.Pool, session, person string, proof access.SessionProof) (bool, error) {
	ctx = store.AsideFromRequest(asof.WithoutCut(ctx))
	newest, err := writeSessionTie(ctx, pool, sessionUseSettings, session, person, proof)
	if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return newest, err
	}
	ctx, cancel := BoundedTransaction(ctx)
	defer cancel()
	newest, err = writeSessionTie(ctx, pool, "", session, person, proof)
	if stoppedBeforeCommit(ctx, err) {
		return false, Errorf(apicode.TransactionTimeout,
			"the session's person could not be recorded within %s, so the request was not applied; retry the request",
			ServerTransactionBound)
	}
	return newest, err
}

func writeSessionTie(ctx context.Context, pool *store.Pool, settings, session, person string, proof access.SessionProof) (bool, error) {
	tx, err := pool.BeginSet(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, settings)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := limitToTransactionBound(ctx, tx); err != nil {
		return false, err
	}
	if underTransactionBound(ctx) {
		if _, err := tx.Exec(ctx, sessionTieRetry); err != nil {
			return false, err
		}
	}
	newest, err := access.TieSessionIn(ctx, tx, session, person, proof)
	if err != nil {
		return false, err
	}
	return newest, tx.Commit(ctx)
}

func (records *sessionRecords) recorded(use store.SessionUse) bool {
	records.mu.Lock()
	defer records.mu.Unlock()
	element, held := records.items[use.Session]
	if !held {
		return false
	}
	records.order.MoveToFront(element)
	last := element.Value.(*sessionRecord).use
	return last.Session == use.Session && last.Person == use.Person && last.Project == use.Project &&
		last.Lost == use.Lost && last.Broker == use.Broker && slices.Equal(last.Projects, use.Projects)
}

func (records *sessionRecords) miss(what, reason string) int {
	records.mu.Lock()
	defer records.mu.Unlock()
	if records.missed == nil {
		records.missed = make(map[missedRecord]int)
	}
	missed := missedRecord{what: what, reason: reason}
	records.missed[missed]++
	return records.missed[missed]
}
