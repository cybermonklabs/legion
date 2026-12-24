package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const brokerCredentialWriteBudget = cipher.CallTimeout

type personCredentialWrite struct {
	ctx    context.Context
	tx     pgx.Tx
	cancel context.CancelFunc
}

func (w personCredentialWrite) close() {
	_ = w.tx.Rollback(w.ctx)
	w.stop()
}

func (w personCredentialWrite) stop() {
	if w.cancel != nil {
		w.cancel()
	}
}

func (w personCredentialWrite) failure(err error) error {
	var pgErr *pgconn.PgError
	if w.cancel != nil && (errors.Is(w.ctx.Err(), context.DeadlineExceeded) ||
		errors.Is(err, context.DeadlineExceeded) || errors.As(err, &pgErr) && pgErr.Code == "25P04") {
		return fmt.Errorf("credential write budget expired: %w", context.DeadlineExceeded)
	}
	return err
}

// beginPersonCredentialWrite is the final authorization of a credential-creating or
// widening action. Refresh and introspection can call back into Dispatch, so they
// must finish before the person row is locked. Local writers retain that lock until
// commit; relays release it before contacting the broker, which checks hold on receipt.
func (s *server) beginPersonCredentialWrite(r *http.Request, actor model.Actor, outgoingScopes []string, target string, relay bool) (personCredentialWrite, error) {
	person := model.CanonicalLogin(actor.ID)
	presented, token := s.credentialOf(r)
	ctx := r.Context()
	write := personCredentialWrite{ctx: ctx}
	if presented == credentialBrokerToken {
		// The broker reads liveness before sending its answer. That exchange
		// must spend the same budget as the lock, commit and decision relay.
		ctx, write.cancel = context.WithTimeout(ctx, brokerCredentialWriteBudget)
		write.ctx = ctx
	}
	pre, err := s.preparePersonCredential(ctx, r, presented, person)
	if err != nil {
		err = write.failure(err)
		write.stop()
		return personCredentialWrite{}, err
	}

	// The relay's check commits no local action and must not complete a keyed write.
	if relay {
		ctx = store.WithoutBeforeCommit(ctx)
	}
	tx, err := s.begin(ctx)
	write.ctx, write.tx = ctx, tx
	if err != nil {
		err = write.failure(err)
		write.stop()
		return personCredentialWrite{}, err
	}
	refuse := func(err error) (personCredentialWrite, error) {
		err = write.failure(err)
		write.close()
		return personCredentialWrite{}, err
	}
	if write.cancel != nil {
		deadline, _ := ctx.Deadline()
		left := time.Until(deadline).Milliseconds()
		if left <= 0 {
			return refuse(context.DeadlineExceeded)
		}
		if _, err := tx.Exec(ctx, `select set_config('transaction_timeout', $1, true)`, fmt.Sprintf("%dms", left)); err != nil {
			return refuse(fmt.Errorf("bound the broker-authenticated write: %w", err))
		}
	}

	var facts identity.RowFacts
	if s.holdsPeople() {
		if s.deps.People != nil {
			m, err := s.deps.People.LockForShare(ctx, tx, person)
			if err != nil {
				if failure := write.failure(err); errors.Is(failure, context.DeadlineExceeded) {
					return refuse(failure)
				}
				return refuse(identityUnavailable(err))
			}
			facts = identity.RowFacts{Held: m.Held, EarlierAccount: m.HeldEarlierSub != "", TokenStored: m.TokenRead != "", Unopenable: m.Unopenable, ConfirmedAge: m.ConfirmedAge, ReadAt: m.ReadAt}
		} else if err := tx.QueryRow(ctx, `select `+personRowColumns+` from
			(select * from people where email = $1 for share) people right join (select) asked on true`, person).
			Scan(&facts.Held, &facts.EarlierAccount, &facts.TokenStored, &facts.ConfirmedAge, &facts.ReadAt); err != nil {
			if failure := write.failure(err); errors.Is(failure, context.DeadlineExceeded) {
				return refuse(failure)
			}
			return refuse(identityUnavailable(err))
		}
	}
	if pre.signedBrowser {
		var valid bool
		err := tx.QueryRow(ctx, `select exists (
			select 1 from user_sessions where login = $1 and generation = $2 for share
		)`, pre.browser.Login, pre.browser.Generation).Scan(&valid)
		if err != nil {
			return refuse(fmt.Errorf("read the writer's browser session: %w", err))
		}
		if !valid {
			return refuse(identity.ErrNoIdentity)
		}
	}
	if presented == credentialPersonalToken {
		current, err := lockPresentingPersonalToken(ctx, tx, token, person, target)
		if err != nil {
			return refuse(err)
		}
		if err := recheckCredentialRouteScopes(r, current); err != nil {
			return refuse(err)
		}
		for _, scope := range outgoingScopes {
			if scope != model.ScopeRead && !slices.Contains(current, scope) {
				return refuse(missingCredentialWriteScope(scope))
			}
		}
	}
	if facts.Held {
		standing, _ := identity.DecideFromRow(true, facts)
		return refuse(heldRefusal(person, standing))
	}
	if pre.brokerHeld {
		return refuse(brokerReportedHold(person))
	}
	if presented == credentialPersonalToken && s.holdsPeople() {
		if latest, decided := identity.DecideFromRow(true, facts); decided {
			if latest.Held {
				return refuse(heldRefusal(person, latest))
			}
		} else if pre.observationErr != nil {
			return refuse(pre.observationErr)
		} else if pre.observed.Held {
			return refuse(heldRefusal(person, pre.observed))
		}
	}
	return write, nil
}

type missingCredentialWriteScope string

func (scope missingCredentialWriteScope) Error() string {
	return fmt.Sprintf("the presenting token no longer holds the %s scope", string(scope))
}

func (s *server) writeCredentialGuardError(w http.ResponseWriter, r *http.Request, err error) {
	var missing missingCredentialWriteScope
	if errors.As(err, &missing) {
		refuseMissingScope(w, r, string(missing), missing.Error())
		return
	}
	s.writeAuthenticationError(w, r, err)
}

// Reuse the mounted declaration and the same decoded request that admission used.
// In particular a v2 credential decision requires the scopes for its state, not
// the scopes that suffice to enter the state route or to dismiss a request.
func recheckCredentialRouteScopes(r *http.Request, current []string) error {
	route, mounted := mountedRoute(r.Context())
	if !mounted {
		return errors.New("no mounted route for the personal token's credential write")
	}
	for _, scope := range route.OAuthScopes {
		if !slices.Contains(current, scope) {
			return missingCredentialWriteScope(scope)
		}
	}
	if len(route.Authorities) == 0 {
		return nil
	}
	decoded, ok := decodedV2(r)
	if !ok {
		return errors.New("no decoded request for the personal token's credential authority")
	}
	for _, rule := range route.Authorities {
		if !rule.holdsFor(decoded) {
			continue
		}
		for _, scope := range rule.Scopes {
			if !slices.Contains(current, scope) {
				return missingCredentialWriteScope(scope)
			}
		}
	}
	return nil
}

type personCredentialPrecheck struct {
	observed       identity.Standing
	observationErr error
	browser        auth.Session
	signedBrowser  bool
	brokerHeld     bool
}

// Refresh and broker introspection run before opening a local transaction.
func (s *server) preparePersonCredential(ctx context.Context, r *http.Request, presented credentialKind, person string) (personCredentialPrecheck, error) {
	var pre personCredentialPrecheck
	switch presented {
	case credentialBrokerToken:
		if s.deps.BrokerTokens == nil {
			return pre, errNoBrokerConfigured()
		}
		caller, err := s.deps.BrokerTokens.FreshCaller(ctx, r)
		if err != nil {
			return pre, s.brokerTokenRefusal(err)
		}
		if model.CanonicalLogin(caller.Person) != person {
			return pre, errorf(apicode.Unauthorized, "the broker token no longer names this person")
		}
		pre.brokerHeld = caller.Held
	case credentialPersonalToken:
		if s.holdsPeople() {
			facts, err := s.personRowFacts(ctx, person)
			if err != nil {
				pre.observationErr = identityUnavailable(err)
			} else {
				pre.observed, pre.observationErr = s.personHold(ctx, person, facts)
			}
		}
	case credentialSignIn:
		if _, err := s.deps.Identity.Login(r); err != nil {
			return pre, err
		}
		if cookie, ok := s.deps.Identity.(identity.CookieIdentity); ok {
			pre.browser, pre.signedBrowser = auth.SessionFromRequest(r, cookie.SigningKey)
			if !pre.signedBrowser || model.CanonicalLogin(pre.browser.Login) != person {
				return pre, identity.ErrNoIdentity
			}
		}
	default:
		return pre, errorf(apicode.Unauthorized, "the request no longer names a person")
	}
	return pre, nil
}

// Lock in ID order so revocation and narrowing cannot race the action. The presenting
// token must still be live when the locks are acquired, even if it passed admission.
func lockPresentingPersonalToken(ctx context.Context, tx pgx.Tx, token, person, target string) ([]string, error) {
	hash := sha256.Sum256([]byte(token))
	rows, err := tx.Query(ctx, `select owner, revoked_at is not null, scopes, token_hash = $1, expires_at
		from agent_tokens where token_hash = $1 or (owner = $2 and id = nullif($3, '')::uuid)
		order by id for no key update`, hash[:], person, target)
	if err != nil {
		return nil, fmt.Errorf("lock the presenting personal token: %w", err)
	}
	defer rows.Close()
	var current []string
	var found, revoked bool
	var expiry *time.Time
	for rows.Next() {
		var owner string
		var thisRevoked, presenting bool
		var scopes []string
		var thisExpiry *time.Time
		if err := rows.Scan(&owner, &thisRevoked, &scopes, &presenting, &thisExpiry); err != nil {
			return nil, fmt.Errorf("read the presenting personal token: %w", err)
		}
		if presenting && model.CanonicalLogin(owner) == person {
			found, revoked, current, expiry = true, thisRevoked, scopes, thisExpiry
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the presenting personal token: %w", err)
	}
	if !found {
		return nil, errorf(apicode.Unauthorized, "invalid bearer token")
	}
	if revoked {
		return nil, errorf(apicode.TokenRevoked, "agent token has been revoked")
	}
	if expiry != nil {
		// A lock wait can outlive the token. now() is the start of this transaction.
		rows.Close()
		var expired bool
		if err := tx.QueryRow(ctx, `select clock_timestamp() >= $1`, *expiry).Scan(&expired); err != nil {
			return nil, fmt.Errorf("recheck the presenting personal token's expiry: %w", err)
		}
		if expired {
			return nil, errorf(apicode.TokenExpired,
				"agent token expired at %s; its owner mints a new one in Settings", expiry.UTC().Format(time.RFC3339Nano))
		}
	}
	return current, nil
}
