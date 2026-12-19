package enroll

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// TradedEnrollments is oauth.ExchangeConfig.Enrollments over the enrollment service: the
// enrollment a box's assertion names (oauthwire.SubjectTokenTypeEnrollment). The broker command and
// the test rig (ciphertest) both install it.
//
// An enrollment is live here while it is not revoked and its lease runs past the statement's own
// moment (clock_timestamp, not the transaction's start). That is stricter than Lookup, which also
// takes a lease that ran out while no broker was serving (enrollment_lease_live): a token traded
// for an enrollment ends by its lease, so a lease already past would mint a token born expired.
// Such a box renews its lease, which Renew takes, and trades again.
//
// An id is read in its canonical spelling, the one the broker issues: any other spelling of a UUID
// is ErrEnrollmentNotLive, as an id no enrollment has is.
//
// The operator it answers is the person namePrincipal holds the enrollment's session name under:
// that of a session's enrollment under a credential that carries one. A pod's enrollment, whose
// name is held under its account, and a machine's own session answer none.
func (s *Service) TradedEnrollments() oauth.Enrollments { return tradedEnrollments{s} }

type tradedEnrollments struct{ s *Service }

// Enrollment reads the live enrollment id names, in the transaction ctx carries when it carries
// one, and takes no lock.
func (t tradedEnrollments) Enrollment(ctx context.Context, id string) (oauth.Enrollment, error) {
	if !canonicalID(id) {
		return oauth.Enrollment{}, oauth.ErrEnrollmentNotLive
	}
	var db oauthstore.Querier = t.s.Store.Pool
	if tx, ok := oauthstore.TxFrom(ctx); ok {
		db = tx
	}
	var enrollment oauth.Enrollment
	var kind string
	var session, operator *string
	err := db.QueryRow(ctx, `select e.thumbprint, e.kind, e.session_id, c.operator, e.launcher_credential_id::text, e.lease_expires_at
		from enrollments e join launcher_credentials c on c.id = e.launcher_credential_id
		where e.id = $1 and e.revoked_at is null and e.lease_expires_at > clock_timestamp()`, id).
		Scan(&enrollment.Thumbprint, &kind, &session, &operator, &enrollment.Credential, &enrollment.LeaseExpires)
	if errors.Is(err, pgx.ErrNoRows) {
		return oauth.Enrollment{}, oauth.ErrEnrollmentNotLive
	}
	if err != nil {
		return oauth.Enrollment{}, err
	}
	enrollment.ID = id
	if session != nil {
		enrollment.Session = *session
	}
	if kind == "session" && operator != nil {
		enrollment.Operator = *operator
	}
	return enrollment, nil
}

// Hold takes the live enrollment id's row for share in the transaction ctx carries and answers the
// end of its lease. Every end of an enrollment writes revoked_at, which takes the row before
// migration 0064's trigger deactivates the enrollment's tokens, so under read committed an end that
// commits first makes this read find no live row, and one that comes after waits for the caller's
// commit and the trigger's statements then see the token the caller stored.
func (t tradedEnrollments) Hold(ctx context.Context, id string) (time.Time, error) {
	tx, ok := oauthstore.TxFrom(ctx)
	if !ok {
		return time.Time{}, errors.New("enroll: an enrollment is held only in the exchange's transaction")
	}
	if !canonicalID(id) {
		return time.Time{}, oauth.ErrEnrollmentNotLive
	}
	var lease time.Time
	err := tx.QueryRow(ctx, `select lease_expires_at from enrollments
		where id = $1 and revoked_at is null and lease_expires_at > clock_timestamp() for share`, id).Scan(&lease)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, oauth.ErrEnrollmentNotLive
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("enroll: hold the enrollment: %w", err)
	}
	return lease, nil
}

// canonicalID is whether id is a UUID in the spelling the broker issues.
func canonicalID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}
