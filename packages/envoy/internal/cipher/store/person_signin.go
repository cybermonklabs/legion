package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

var ErrSignInRevoked = errors.New("store: the person has revoked this machine's sign-in")

var ErrSignInMachineChanged = errors.New("store: this sign-in was made on another machine")

var ErrNoSignIn = errors.New("store: no sign-in of this person has that id")

var ErrSignInSubjectChanged = errors.New("store: this sign-in was made by another account")

var ErrApproveNeedsNewSignIn = errors.New("store: this sign-in did not ask for approve; sign in again with a new box key")

type SignInTrade struct {
	Person         string
	Thumbprint     string
	MachineAccount string
	Account        IssuerSubject
	EndUnrecorded  bool
	AskApprove     bool
	NewCode        func() (string, error)
}

type PersonSignIn struct {
	ID             string
	Person         string
	Thumbprint     string
	MachineAccount string
	CreatedAt      time.Time
	LastUsedAt     time.Time
	Approve        bool
}

type SignInState struct {
	Ended   bool
	Approve bool
	Request *ApproveRequest
}

func RecordPersonSignIn(ctx context.Context, tx pgx.Tx, in SignInTrade) (SignInState, error) {
	if err := LockPersonAs(ctx, tx, in.Person, in.Account); err != nil {
		return SignInState{}, err
	}
	var state SignInState
	if in.EndUnrecorded {
		deleted, err := tx.Exec(ctx, `delete from person_signins
			where person = $1 and thumbprint = $2 and revoked_at is null and subject is null and machine_account = lower($3)`,
			in.Person, in.Thumbprint, in.MachineAccount)
		if err != nil {
			return SignInState{}, err
		}
		state.Ended = deleted.RowsAffected() > 0
	}
	if state.Ended {
		if _, err := tx.Exec(ctx, endSignInTokensSQL, in.Person, in.Thumbprint); err != nil {
			return SignInState{}, err
		}
	}
	var inserted bool
	err := tx.QueryRow(ctx, `insert into person_signins (person, thumbprint, machine_account, issuer, subject)
		values ($1, $2, lower($3), $4, $5)
		on conflict (person, thumbprint) do update
			set last_used_at = now()
			where person_signins.revoked_at is null
				and person_signins.machine_account = excluded.machine_account
				and ((person_signins.issuer, person_signins.subject) = (excluded.issuer, excluded.subject)
					or (not $6 and person_signins.subject is null))
		returning xmax = 0, approve`, in.Person, in.Thumbprint, in.MachineAccount, in.Account.Issuer, in.Account.Subject, in.EndUnrecorded).
		Scan(&inserted, &state.Approve)
	if err == nil {
		switch {
		case inserted && in.AskApprove:
			state.Request, err = openSignInApprove(ctx, tx, in)
		case !inserted && state.Approve:
			state.Request = &ApproveRequest{Person: in.Person, Thumbprint: in.Thumbprint, State: oauthwire.ApproveRequestApproved}
		case !inserted:
			state.Request, err = signInApproveForTrade(ctx, tx, in.Person, in.Thumbprint)
			if err == nil && state.Request == nil && in.AskApprove {
				err = ErrApproveNeedsNewSignIn
			}
		}
		if err != nil {
			return SignInState{}, err
		}
		return state, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return SignInState{}, err
	}
	var revoked, moved bool
	if err := tx.QueryRow(ctx, `select revoked_at is not null, machine_account <> lower($3) from person_signins
		where person = $1 and thumbprint = $2`, in.Person, in.Thumbprint, in.MachineAccount).Scan(&revoked, &moved); err != nil {
		return SignInState{}, err
	}
	switch {
	case revoked:
		return SignInState{}, ErrSignInRevoked
	case moved:
		return SignInState{}, ErrSignInMachineChanged
	}
	return SignInState{}, ErrSignInSubjectChanged
}

const endSignInTokensSQL = `update oauth_access_tokens set active = false
	where active and (request #>> '{session,extra,person}', request #>> '{session,jwk_thumbprint}') = ($1, $2)`

func (s *Store) PersonSignIns(ctx context.Context, person string) ([]PersonSignIn, error) {
	rows, err := s.Pool.Query(ctx, `select id::text, person, thumbprint, machine_account, created_at, last_used_at, approve
		from person_signins where person = $1 and revoked_at is null order by created_at desc, id`, person)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PersonSignIn
	for rows.Next() {
		var in PersonSignIn
		if err := rows.Scan(&in.ID, &in.Person, &in.Thumbprint, &in.MachineAccount, &in.CreatedAt, &in.LastUsedAt, &in.Approve); err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, rows.Err()
}

func SubjectSignInsTx(ctx context.Context, tx pgx.Tx, person string, account IssuerSubject) ([]string, error) {
	rows, err := tx.Query(ctx, `select id::text from person_signins
		where person = $1 and revoked_at is null and (subject is null or (issuer, subject) = ($2, $3))
		order by id`, person, account.Issuer, account.Subject)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// RevokedSignIn is what RevokePersonSignInTx met.
type RevokedSignIn struct {
	Thumbprint string
	// Now is false for a sign-in that was revoked before.
	Now bool
	// Tokens is how many live tokens ended with it.
	Tokens int
}

// RevokePersonSignInTx revokes person's sign-in id in tx and ends its tokens. A sign-in of anyone else is
// ErrNoSignIn.
func RevokePersonSignInTx(ctx context.Context, tx pgx.Tx, id, person string) (RevokedSignIn, error) {
	var revoked RevokedSignIn
	err := tx.QueryRow(ctx, `with target as (
			select id, thumbprint from person_signins where id = $1 and person = $2 for no key update
		), revoked as (
			update person_signins set revoked_at = clock_timestamp()
			where id in (select id from target) and revoked_at is null
			returning id
		)
		select thumbprint, exists (select 1 from revoked) from target`, id, person).Scan(&revoked.Thumbprint, &revoked.Now)
	if errors.Is(err, pgx.ErrNoRows) {
		return RevokedSignIn{}, ErrNoSignIn
	}
	if err != nil || !revoked.Now {
		return revoked, err
	}
	if err := tx.QueryRow(ctx, `with tokens as (`+endSignInTokensSQL+` returning 1)
		select (select count(*) from tokens) + (select count(*) from oauth_narrowed_access_tokens n
			join launcher_credentials credential on credential.id = n.credential_id
			where credential.key_thumbprint = $2 and `+oauthstore.NarrowedLive+`)`, person, revoked.Thumbprint).Scan(&revoked.Tokens); err != nil {
		return RevokedSignIn{}, err
	}
	return revoked, nil
}

// RevokeAllPersonSignInsTx revokes every live sign-in in tx and answers how many. Their tokens and machine
// logins are its caller's to end.
func RevokeAllPersonSignInsTx(ctx context.Context, tx pgx.Tx) (int, error) {
	tag, err := tx.Exec(ctx, `update person_signins set revoked_at = clock_timestamp() where revoked_at is null`)
	return int(tag.RowsAffected()), err
}

const restoredMachine = "restored"

// StoreRevokedSignInTx stores the key thumbprint of person as a revoked sign-in in tx, and answers false and
// changes nothing where the database knows that key already. The machine that held it is unknown, and no trade
// reads the machine of a revoked sign-in.
func StoreRevokedSignInTx(ctx context.Context, tx pgx.Tx, person, thumbprint string) (stored bool, err error) {
	tag, err := tx.Exec(ctx, `insert into person_signins (person, thumbprint, machine_account, created_at, revoked_at)
		values ($1, $2, $3, now(), now()) on conflict (person, thumbprint) do nothing`, person, thumbprint, restoredMachine)
	return tag.RowsAffected() == 1, err
}
