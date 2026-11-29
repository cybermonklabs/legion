package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

var (
	ErrSignInApproveCodeMismatch   = errors.New("store: confirmation code does not match the sign-in's approve request")
	ErrSignInApproveAlreadyDecided = errors.New("store: the sign-in's approve request has already been decided")
	ErrSignInApproveExpired        = errors.New("store: the sign-in's approve request expired before it was decided")
)

// ApproveRequest is a box sign-in's request for approve. State reads as expired if the deadline
// has passed while the request is still pending. A trade learns the Code only when it opens the
// request. LookupSignInApprove also reads the sign-in's revocation time, if revoked.
type ApproveRequest struct {
	ID             string
	Person         string
	Thumbprint     string
	MachineAccount string
	Code           string
	State          string
	CreatedAt      time.Time
	ExpiresAt      time.Time
	DecidedAt      *time.Time
	DecidedBy      *string
	RevokedAt      *time.Time
}

const approveRequestStateSQL = `case when r.state = 'pending' and r.expires_at <= clock_timestamp() then 'expired' else r.state end`

func openSignInApprove(ctx context.Context, tx pgx.Tx, in SignInTrade) (*ApproveRequest, error) {
	if in.NewCode == nil {
		return nil, errors.New("store: opening a sign-in approve request requires a code generator")
	}
	var id [32]byte
	rand.Read(id[:])
	r := &ApproveRequest{
		ID: hex.EncodeToString(id[:]), Person: in.Person, Thumbprint: in.Thumbprint,
		State: oauthwire.ApproveRequestPending,
	}
	for range 5 {
		code, err := in.NewCode()
		if err != nil {
			return nil, err
		}
		// Skip a code held by a machine-login record. The unique index handles concurrent
		// inserts into the approve requests table without aborting the trade on a collision.
		err = tx.QueryRow(ctx, `insert into person_signin_approve_requests (id, person, thumbprint, code, expires_at)
			select $1, $2, $3, $4, now() + interval '1 hour'
			where not exists (select 1 from credential_requests where code = $4)
			on conflict (code) do nothing returning created_at, expires_at`,
			r.ID, r.Person, r.Thumbprint, code).Scan(&r.CreatedAt, &r.ExpiresAt)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		r.Code = code
		return r, nil
	}
	return nil, errors.New("store: could not draw an unused sign-in approve code in five attempts")
}

// signInApproveForTrade reads the existing request without its code, while the trade holds the
// sign-in row lock. A sign-in made without an approve request has no request to read.
func signInApproveForTrade(ctx context.Context, tx pgx.Tx, person, thumbprint string) (*ApproveRequest, error) {
	r := &ApproveRequest{Person: person, Thumbprint: thumbprint}
	err := tx.QueryRow(ctx, `select r.id, `+approveRequestStateSQL+`, r.created_at, r.expires_at, r.decided_at, r.decided_by
		from person_signin_approve_requests r where r.person = $1 and r.thumbprint = $2`, person, thumbprint).
		Scan(&r.ID, &r.State, &r.CreatedAt, &r.ExpiresAt, &r.DecidedAt, &r.DecidedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return r, nil
}

// LookupSignInApprove reads an approve request by its normalized code and joins the sign-in it
// belongs to, including when the code is no longer decidable. An unknown code is pgx.ErrNoRows.
func (s *Store) LookupSignInApprove(ctx context.Context, code string) (*ApproveRequest, error) {
	var r ApproveRequest
	err := s.Pool.QueryRow(ctx, `select r.id, r.person, r.thumbprint, s.machine_account, s.revoked_at,
		`+approveRequestStateSQL+`, r.created_at, r.expires_at, r.decided_at, r.decided_by
		from person_signin_approve_requests r join person_signins s using (person, thumbprint) where r.code = $1`, code).
		Scan(&r.ID, &r.Person, &r.Thumbprint, &r.MachineAccount, &r.RevokedAt,
			&r.State, &r.CreatedAt, &r.ExpiresAt, &r.DecidedAt, &r.DecidedBy)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// DecideSignInApproveTx decides the request for id in the caller's transaction and returns its
// stored state. The caller supplies a normalized code and rolls back on error. The sign-in
// lock serializes the decision with a revoke and comes first in case a legacy sign-in deletion
// cascades to the request. A second decision reads the first one's state under the request lock.
// The optional check runs under both locks after the binding and state checks, before any write.
func DecideSignInApproveTx(ctx context.Context, tx pgx.Tx, id, approver, code string, approve bool, check func() error) (string, error) {
	var revoked bool
	if err := tx.QueryRow(ctx, `select revoked_at is not null from person_signins
		where (person, thumbprint) = (select person, thumbprint from person_signin_approve_requests where id = $1)
		for no key update`, id).Scan(&revoked); err != nil {
		return "", err
	}
	var person, thumbprint, storedCode, state string
	var expired bool
	if err := tx.QueryRow(ctx, `select person, thumbprint, code, state, expires_at <= clock_timestamp()
		from person_signin_approve_requests where id = $1 for update`, id).
		Scan(&person, &thumbprint, &storedCode, &state, &expired); err != nil {
		return "", err
	}
	approver = record.CanonicalLogin(approver)
	switch {
	case code != storedCode:
		return "", ErrSignInApproveCodeMismatch
	case approver != person:
		return "", record.ErrNotApprover
	case state != oauthwire.ApproveRequestPending:
		return "", ErrSignInApproveAlreadyDecided
	case expired:
		return "", ErrSignInApproveExpired
	case revoked:
		return "", ErrSignInRevoked
	}
	if check != nil {
		if err := check(); err != nil {
			return "", err
		}
	}
	state = oauthwire.ApproveRequestRefused
	if approve {
		state = oauthwire.ApproveRequestApproved
	}
	if _, err := tx.Exec(ctx, `update person_signin_approve_requests
		set state = $2, decided_at = clock_timestamp(), decided_by = $3, decided_xact = pg_current_xact_id()
		where id = $1`, id, state, approver); err != nil {
		return "", err
	}
	if approve {
		if _, err := tx.Exec(ctx, `update person_signins set approve = true where person = $1 and thumbprint = $2`, person, thumbprint); err != nil {
			return "", err
		}
	}
	return state, nil
}
