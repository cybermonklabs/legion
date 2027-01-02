package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) recordProvenSession(ctx context.Context, caller ciphertoken.Caller) error {
	return s.recordSessionUse(ctx, provenSessionUse(caller), nil)
}

func provenSessionUse(caller ciphertoken.Caller) store.SessionUse {
	actor := BrokerSessionActor(caller)
	use := namedSessionUse(actor, caller.Session)
	use.Project, use.Broker = Deref(actor.Project), true
	return use
}

// RecordIssuedLogin records the use and the person that the first request under login will, so that the agent's row
// names the login's projects, and the agent is its person's, before the agent can send or get a word. It tries once,
// and for no longer than a request waits for such a record: its caller tells Dispatch again.
//
// A session that is another person's stays theirs. Only the broker says whether its name went to somebody else,
// and the first request asks it.
func (s *Server) RecordIssuedLogin(ctx context.Context, login cipheroauth.IssuedLogin) error {
	caller := ciphertoken.Caller{
		Session: login.Session, Person: login.Person, Projects: login.Projects, ProjectScope: login.ProjectScope,
		ResultsOnly: login.ProjectScope == cipheroauth.ProjectScopeResults,
	}
	ctx = store.WithSystemWork(store.AsideFromRequest(asof.WithoutCut(ctx)))
	_, err := s.recordSessionUseOnce(ctx, provenSessionUse(caller))
	if err == nil {
		err = s.recordSessionPerson(caller, func() (bool, error) {
			newest, err := writeSessionTie(ctx, s.Deps.Store.Pool, sessionUseSettings, caller.Session, caller.Person, access.ProofUnasked)
			if errors.Is(err, access.ErrSessionHolderUnasked) {
				return false, nil
			}
			return newest, err
		})
	}
	if recordHeldUp(err) {
		return fmt.Errorf("%w: %w", Errorf(apicode.TransactionTimeout, "the login could not be recorded in time; send it again"), err)
	}
	return err
}

func (s *Server) rememberSessionUse(use store.SessionUse, since uint64) {
	s.SessionRecords.Mu.Lock()
	defer s.SessionRecords.Mu.Unlock()
	if s.SessionRecords.Forgotten == since {
		s.SessionRecords.Remember(use.Session).Use = use
	}
}

func (s *Server) recordNamedSession(ctx context.Context, caller model.Actor, session string) error {
	if CredentialProvesSession(caller) {
		return nil
	}
	return s.recordSessionUse(ctx, namedSessionUse(caller, session), nil)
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

// ActAsSoleSession records the use of session by the request's personal token, and refuses the request, with nothing recorded,
// where Dispatch knows the session as another person's, full members among each other too. It writes each use, because what this
// process wrote before says nothing of who has used the session since.
func (s *Server) ActAsSoleSession(r *http.Request, session string) error {
	caller, _, ok := AdmittedCallerOf(r)
	if !ok {
		return ErrNoAdmittedCaller
	}
	supplied := &model.Actor{Kind: "session", ID: session}
	_, named, err := s.ResolveBearerSession(r, caller, supplied)
	if err != nil {
		return err
	}
	NoteActorSession(r, named, supplied)
	ctx, cancel := BoundedTransaction(store.WithSystemWork(store.AsideFromRequest(asof.WithoutCut(r.Context()))))
	defer cancel()
	err = s.recordSoleUse(ctx, namedSessionUse(caller, named))
	if errors.Is(err, store.ErrSessionClosed) {
		return closedSessionError()
	}
	if stoppedBeforeCommit(ctx, err) {
		return Errorf(apicode.TransactionTimeout,
			"the session's use could not be recorded within %s, so the request was not applied; retry the request",
			ServerTransactionBound)
	}
	return err
}

func (s *Server) recordSoleUse(ctx context.Context, use store.SessionUse) error {
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := limitToTransactionBound(ctx, tx); err != nil {
		return err
	}
	if err := store.AsOwner(ctx, tx, store.OwnerRecordsSessionUse, func(tx pgx.Tx) error {
		return store.RecordSoleUse(ctx, tx, use)
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReadThroughSession records a read that names session as a use of it: only where a personal token
// makes the read, and only where session is not known to act for another person and is no Legion
// daemon's.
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

func (s *Server) recordSessionUse(ctx context.Context, use store.SessionUse, wholeUnrecorded func(context.Context) (bool, error)) error {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil
	}
	if use.Session == "" || len(use.Session) > store.MaxSessionIDBytes {
		return nil
	}
	request := ctx
	ctx = store.WithSystemWork(store.AsideFromRequest(asof.WithoutCut(ctx)))
	since, err := s.recordSessionUseOnce(ctx, use)
	if err == nil {
		return nil
	}
	if _, stale := errors.AsType[*legion.StaleEpochError](err); stale {
		return err
	}
	if _, refused := errors.AsType[*apicode.Refused](err); refused {
		return err
	}
	_, heldByFence := errors.AsType[*store.BeforeCommitError](err)
	if !heldByFence && s.mayGoUnrecorded(ctx, s.Deps.Store.Pool, use) && s.readsWhole(request, wholeUnrecorded) {
		reason := missedRecordReason(err)
		s.Log().Warn("dispatch: a session's use was not recorded, so the request goes on without the record",
			"session", use.Session, "reason", reason, "count", s.SessionRecords.Miss("use", reason), "error", err)
		return nil
	}
	settled, err := s.writeSessionUseBounded(ctx, use)
	if err == nil && settled {
		s.rememberSessionUse(use, since)
	}
	return err
}

func (s *Server) recordSessionUseOnce(ctx context.Context, use store.SessionUse) (since uint64, err error) {
	recorded, since := s.SessionRecords.Recorded(use)
	if recorded {
		return since, nil
	}
	settled, err := s.writeSessionUseBriefly(ctx, use)
	if err == nil && settled {
		s.rememberSessionUse(use, since)
	}
	return since, err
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
	}); errors.Is(err, store.ErrSessionClosed) {
		return false, closedSessionError()
	} else if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return settled, nil
}

func (s *Server) tieSession(ctx context.Context, pool *store.Pool, session, person string, proof access.SessionProof) (bool, error) {
	ctx = store.WithSystemWork(store.AsideFromRequest(asof.WithoutCut(ctx)))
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
