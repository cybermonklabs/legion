package sightkit

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	SessionUseTimeout  = time.Second
	SessionUseSettings = `set local lock_timeout = '200ms'`
	sessionTieRetry    = `select set_config('lock_timeout', ceil(extract(epoch from current_setting('transaction_timeout')::interval) * 800)::text, true)
		where current_setting('lock_timeout')::interval not between interval '1 ms' and current_setting('transaction_timeout')::interval * 0.8`
)

type missedRecord struct{ what, reason string }

func heldToOneProject(caller ciphertoken.Caller) bool {
	return boundToItsList(caller.ProjectScope, caller.ResultsOnly) && len(caller.Projects) == 1
}

func NamedSessionUse(caller model.Actor, session string) store.SessionUse {
	use := store.SessionUse{Session: session}
	if caller.Owner != nil {
		use.Person = model.CanonicalLogin(*caller.Owner)
	}
	if caller.Credential != nil {
		use.Projects, use.Lost = caller.Credential.Projects, caller.Credential.LostProjects
	}
	return use
}

// HoldsPersonalToken is whether caller's credential is a personal token.
func HoldsPersonalToken(caller model.Actor) bool {
	return caller.Credential != nil && caller.Credential.TokenID != ""
}

// RefusesAnotherPerson is whether err is the refusal of a session that acts for another person or is
// a Legion daemon's, and no failure to read its owner.
func RefusesAnotherPerson(err error) bool {
	var refused *apicode.Refused
	return errors.As(err, &refused) && refused.Code == apicode.ActorSessionMismatch
}

func MissedRecordReason(err error) string {
	state := store.ReadSQLState(err)
	switch {
	case state.Is(pgerrcode.LockNotAvailable, pgerrcode.DeadlockDetected):
		return "lock"
	case state.Is(pgerrcode.QueryCanceled, store.TransactionTimeout), errors.Is(err, context.DeadlineExceeded):
		return "time"
	}
	return "error"
}

func WriteSessionTie(ctx context.Context, pool *store.Pool, settings, session, person string, proof access.SessionProof) (bool, error) {
	tx, err := pool.BeginSet(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, settings)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := wirekit.LimitToTransactionBound(ctx, tx); err != nil {
		return false, err
	}
	if wirekit.UnderTransactionBound(ctx) {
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

func (records *SessionRecords) Recorded(use store.SessionUse) bool {
	records.Mu.Lock()
	defer records.Mu.Unlock()
	element, held := records.Items[use.Session]
	if !held {
		return false
	}
	records.Order.MoveToFront(element)
	last := element.Value.(*SessionRecord).Use
	return last.Session == use.Session && last.Person == use.Person && last.Project == use.Project &&
		last.Broker == use.Broker && slices.Equal(last.Projects, use.Projects) && slices.Equal(last.Lost, use.Lost)
}

func (records *SessionRecords) Miss(what, reason string) int {
	records.Mu.Lock()
	defer records.Mu.Unlock()
	if records.missed == nil {
		records.missed = make(map[missedRecord]int)
	}
	missed := missedRecord{what: what, reason: reason}
	records.missed[missed]++
	return records.missed[missed]
}
