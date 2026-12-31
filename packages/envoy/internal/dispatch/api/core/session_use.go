package core

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	sessionUseTimeout = time.Second
	sessionUseBegin   = `begin isolation level read committed; set local lock_timeout = '200ms'`
	sessionTieRetry   = `select set_config('lock_timeout', ceil(extract(epoch from current_setting('transaction_timeout')::interval) * 800)::text, true)
		where current_setting('lock_timeout')::interval not between interval '1 ms' and current_setting('transaction_timeout')::interval * 0.8`
)

type missedRecord struct{ what, reason string }

func heldToOneProject(caller ciphertoken.Caller) bool {
	return (caller.ProjectScope == ciphertoken.ProjectScopeNamed || caller.ResultsOnly) && len(caller.Projects) == 1
}

func (s *Server) recordProvenSession(ctx context.Context, caller ciphertoken.Caller) error {
	use := store.SessionUse{Session: caller.Session, Person: caller.Person, Projects: caller.Projects, Broker: true}
	if heldToOneProject(caller) {
		use.Project = caller.Projects[0]
	}
	return s.recordSessionUse(asof.WithoutCut(ctx), use)
}

func (s *Server) recordNamedSession(ctx context.Context, caller model.Actor, session string) error {
	if _, past := asof.CutFrom(ctx); past || CredentialProvesSession(caller) {
		return nil
	}
	use := store.SessionUse{Session: session}
	if caller.Owner != nil {
		use.Person = model.CanonicalLogin(*caller.Owner)
	}
	if caller.Credential != nil {
		use.Projects = caller.Credential.Projects
	}
	return s.recordSessionUse(ctx, use)
}

func (s *Server) writeAsSession(r *http.Request, caller model.Actor, session string, supplied *model.Actor) error {
	NoteActorSession(r, session, supplied)
	return s.recordNamedSession(r.Context(), caller, session)
}

func (s *Server) actThroughSession(r *http.Request, caller model.Actor, session string) error {
	accesslog.NoteActingSession(r.Context(), session)
	return s.recordNamedSession(r.Context(), caller, session)
}

// recordSessionUse records the session's use before the request writes anything, because a row that names the session
// takes its project from that record. While nobody is a limited member, a request whose session's use is not recorded
// within 200 ms of waiting for a lock, or within a second in all, goes on without the record, and the session's next use
// makes it. What that request writes can keep the session alone as its owner, so each case is a warning with its reason
// (lock, time or error) and the count of such cases with that reason since the server started. Once a person is a limited
// member, such a request is refused instead, unless a second try within the server's transaction bound records the use.
// It is refused too, after the same second try, while the token lists a project that is not public and the session's
// record lacks that project, because the record alone places an agent in a project, and without it the agent shows to a
// reader who may not see that project (access.SessionUseRequired). Every other request goes on beside a private project,
// so a record that cannot be written holds up no agent of another project.
func (s *Server) recordSessionUse(ctx context.Context, use store.SessionUse) error {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil
	}
	if use.Session == "" || len(use.Session) > store.MaxSessionIDBytes || s.SessionRecords.recorded(use) {
		return nil
	}
	ctx = store.WithSystemWork(store.WithoutBeforeCommit(ctx))
	settled, err := s.writeSessionUseBriefly(ctx, use)
	if err != nil {
		if s.mayGoUnrecorded(ctx, s.Deps.Store.Pool, use) {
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
	case state.Is(pgerrcode.QueryCanceled, "25P04"), errors.Is(err, context.DeadlineExceeded):
		return "time"
	}
	return "error"
}

func (s *Server) mayGoUnrecorded(ctx context.Context, q store.Queryer, use store.SessionUse) bool {
	ctx, cancel := s.Clock().WithTimeout(ctx, sessionUseTimeout)
	defer cancel()
	required, err := access.SessionUseRequired(ctx, q, use.Session, use.Projects)
	return err == nil && !required
}

func (s *Server) writeSessionUseBriefly(ctx context.Context, use store.SessionUse) (bool, error) {
	ctx, cancel := s.Clock().WithTimeout(ctx, sessionUseTimeout)
	defer cancel()
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: sessionUseBegin})
	if err != nil {
		return false, err
	}
	return s.writeSessionUse(ctx, tx, use)
}

func (s *Server) writeSessionUseBounded(ctx context.Context, use store.SessionUse) (bool, error) {
	ctx, cancel := BoundedTransaction(ctx)
	defer cancel()
	tx, err := s.Begin(ctx)
	settled := false
	if err == nil {
		settled, err = s.writeSessionUse(ctx, tx, use)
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

func (s *Server) tieSession(ctx context.Context, pool *store.Pool, session, person string) error {
	ctx = store.WithoutBeforeCommit(asof.WithoutCut(ctx))
	err := writeSessionTie(ctx, pool, pgx.TxOptions{BeginQuery: sessionUseBegin}, session, person)
	if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return err
	}
	ctx, cancel := BoundedTransaction(ctx)
	defer cancel()
	err = writeSessionTie(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, session, person)
	if stoppedBeforeCommit(ctx, err) {
		return Errorf(apicode.TransactionTimeout,
			"the session's person could not be recorded within %s, so the request was not applied; retry the request",
			ServerTransactionBound)
	}
	return err
}

func writeSessionTie(ctx context.Context, pool *store.Pool, options pgx.TxOptions, session, person string) error {
	tx, err := pool.BeginTx(ctx, options)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := limitToTransactionBound(ctx, tx); err != nil {
		return err
	}
	if underTransactionBound(ctx) {
		if _, err := tx.Exec(ctx, sessionTieRetry); err != nil {
			return err
		}
	}
	if err := access.TieSessionIn(ctx, tx, session, person); err != nil {
		return err
	}
	return tx.Commit(ctx)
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
		last.Broker == use.Broker && slices.Equal(last.Projects, use.Projects)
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
