package enroll

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

// RestoredActor is the actor of each end that EndRestoredRights makes.
const RestoredActor = "broker:end-restored-rights"

const restoredReason = "the operator ended every right of a restored backup"

// RevokedKey is the key of a person's sign-in that the person revoked.
type RevokedKey struct {
	Person     string
	Thumbprint string
}

// RestoredRights is how many rights of each kind EndRestoredRights ended.
type RestoredRights struct {
	oauthstore.RestoredEnds
	Enrollments   int
	Grants        int
	Requests      int
	MachineLogins int
	SignIns       int
	// UnknownKeys is how many of the revoked keys the database did not know.
	UnknownKeys     int
	BrowserSessions int
	// Ends are the ends that the database did not have, or had with a time that does not count: a pod's later one
	// or an account's earlier one.
	Ends []serviceends.End
}

// ServingCopy is a broker whose last beat on the database still counts.
type ServingCopy struct {
	Process string
	// Counts is for how long that beat goes on to count.
	Counts time.Duration
}

// StillServingError is RefuseBesideServing's refusal.
type StillServingError struct {
	Copies []ServingCopy
}

func (e *StillServingError) Error() string {
	copies := make([]string, len(e.Copies))
	for i, c := range e.Copies {
		copies[i] = fmt.Sprintf("%s for another %s", c.Process, c.Counts)
	}
	return "enroll: brokers count as serving on the database: " + strings.Join(copies, ", ")
}

const lockRestoredRights = `lock table browser_sessions, person_signins, launcher_credentials, oauth_device_codes,
	oauth_actor_bindings, oauth_refresh_tokens, oauth_access_tokens, oauth_narrowed_access_tokens,
	enrollments, grants, requests, oauth_pod_sessions, oauth_pane_sessions, result_grants in exclusive mode`

// EndRestoredRights ends every right that the database holds, for a database that was restored from a backup: a
// right that was revoked since the backup is live in it again, and no record says which. It stores what the log
// alone knows since then: since, the ends of pods and accounts, and each key of revoked that the database does
// not know, as a revoked sign-in, so that its machine cannot sign in with it by itself. It leaves the commit to
// its caller. tx is read committed and begins with it: it waits for each writer of a right, and then has to see
// what that writer wrote. The locks stand in an order in which each end of the running broker takes them, so
// that the two cannot wait for each other. While a broker serves on the database it changes nothing and returns
// a StillServingError.
//
// An end of since takes no right by itself, since every right of the backup ends beside it.
func (s *Service) EndRestoredRights(ctx context.Context, tx pgx.Tx, revoked []RevokedKey, since []serviceends.End) (RestoredRights, error) {
	if err := RefuseBesideServing(ctx, tx); err != nil {
		return RestoredRights{}, err
	}
	var ended RestoredRights
	var err error
	if ended.Ends, err = serviceends.StoreEnds(ctx, tx, since); err != nil {
		return RestoredRights{}, fmt.Errorf("enroll: store the ends since the backup: %w", err)
	}
	if _, err := tx.Exec(ctx, lockRestoredRights); err != nil {
		return RestoredRights{}, fmt.Errorf("enroll: lock the rights: %w", err)
	}
	for _, key := range revoked {
		unknown, err := store.StoreRevokedSignInTx(ctx, tx, key.Person, key.Thumbprint)
		if err != nil {
			return RestoredRights{}, fmt.Errorf("enroll: store a revoked sign-in: %w", err)
		}
		if unknown {
			ended.UnknownKeys++
		}
	}
	if ended.RestoredEnds, err = oauthstore.New(s.Store.Pool).EndRestored(oauthstore.WithTx(ctx, tx)); err != nil {
		return RestoredRights{}, err
	}
	if err := s.endRestoredEnrollments(ctx, tx, &ended); err != nil {
		return RestoredRights{}, fmt.Errorf("enroll: end the enrollments: %w", err)
	}
	if ended.MachineLogins, err = s.endRestoredLogins(ctx, tx); err != nil {
		return RestoredRights{}, fmt.Errorf("enroll: end the machine logins: %w", err)
	}
	if ended.SignIns, err = store.RevokeAllPersonSignInsTx(ctx, tx); err != nil {
		return RestoredRights{}, fmt.Errorf("enroll: end the sign-ins: %w", err)
	}
	if ended.BrowserSessions, err = store.DeleteAllBrowserSessionsTx(ctx, tx); err != nil {
		return RestoredRights{}, fmt.Errorf("enroll: end the browser sessions: %w", err)
	}
	return ended, nil
}

const undefinedTable = "42P01"

// RefuseBesideServing returns a StillServingError while a broker counts as serving on the database of db, by its
// beats there.
func RefuseBesideServing(ctx context.Context, db interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}) error {
	rows, err := db.Query(ctx, `select process, not_serving_after - (clock_timestamp() - last_serving_at) from broker_serving
		where clock_timestamp() - last_serving_at <= not_serving_after order by process`)
	var copies []ServingCopy
	if err == nil {
		copies, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ServingCopy])
	}
	var refused *pgconn.PgError
	switch {
	case errors.As(err, &refused) && refused.Code == undefinedTable:
		return fmt.Errorf("enroll: a backup from before migration 0019 is not supported, since it has no record of the brokers that serve on it: %w", err)
	case err != nil:
		return fmt.Errorf("enroll: read which brokers serve: %w", err)
	case len(copies) != 0:
		return &StillServingError{Copies: copies}
	}
	return nil
}

func (s *Service) endRestoredEnrollments(ctx context.Context, tx pgx.Tx, ended *RestoredRights) error {
	rows, err := tx.Query(ctx, `select id::text from enrollments where revoked_at is null or dormant_since is not null order by id`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		enrollment, err := s.endEnrollment(ctx, tx, id, RestoredActor, "enrollment.revoked", restoredReason, endTerminal)
		if err != nil {
			return err
		}
		ended.Grants += int(enrollment.GrantsRevoked)
		ended.Requests += enrollment.RequestsCancelled
	}
	ended.Enrollments = len(ids)
	return nil
}

func (s *Service) endRestoredLogins(ctx context.Context, tx pgx.Tx) (int, error) {
	rows, err := tx.Query(ctx, `select id::text, host, service from launcher_credentials where revoked_at is null order by id`)
	if err != nil {
		return 0, err
	}
	type login struct {
		ID, Host string
		Service  *string
	}
	logins, err := pgx.CollectRows(rows, pgx.RowToStructByPos[login])
	if err != nil {
		return 0, err
	}
	for _, l := range logins {
		if err := s.endLogin(ctx, tx, l.ID, l.Host, l.Service, RestoredActor, restoredReason); err != nil {
			return 0, err
		}
	}
	return len(logins), nil
}
