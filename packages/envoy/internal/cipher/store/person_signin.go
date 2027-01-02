package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

var ErrSignInRevoked = errors.New("store: the person's sign-in on this machine was revoked")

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
	// CredentialSubject is the subject of the login that ends with the sign-in, where EndUnrecorded ends one.
	CredentialSubject string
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

type SignInRevoked struct {
	Thumbprint string
	Ended      bool
	Tokens     int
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
		// The trade makes a login with this key once it has ended the old one.
		if err := oauthstore.LockKey(ctx, tx, in.Thumbprint); err != nil {
			return SignInState{}, err
		}
		if err := lockSignInEnds(ctx, tx, in.Person, in.Thumbprint, &in.CredentialSubject); err != nil {
			return SignInState{}, err
		}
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

const signInTokens = `(request #>> '{session,extra,person}', request #>> '{session,jwk_thumbprint}') = ($1, $2)`

var endSignInTokensSQL = oauthstore.EndTokensSQL(signInTokens)

// lockSignInEnds locks the live login with the key of a sign-in, of subject if that is not nil, and then
// the live tokens of the sign-in and of the login together. The caller ends them one after the other, the
// tokens of the sign-in first, so without it the caller and another end of the login, or a loss, which
// locks a person's tokens by signature, could wait for each other.
func lockSignInEnds(ctx context.Context, tx pgx.Tx, person, thumbprint string, subject *string) error {
	var login *string
	err := tx.QueryRow(ctx, `select id::text from launcher_credentials
		where key_thumbprint = $1 and ($2::text is null or subject = $2) and revoked_at is null for no key update`, thumbprint, subject).Scan(&login)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	_, err = tx.Exec(ctx, oauthstore.LockTokensSQL(`(`+signInTokens+` or credential_id = $3)`), person, thumbprint, login)
	return err
}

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

// SubjectSignInsTx locks the live sign-ins of person that account made, and those with no recorded
// account, in the order of their ids, and answers the ids.
func SubjectSignInsTx(ctx context.Context, tx pgx.Tx, person string, account IssuerSubject) ([]string, error) {
	rows, err := tx.Query(ctx, `select id::text from person_signins
		where person = $1 and revoked_at is null and (subject is null or (issuer, subject) = ($2, $3))
		order by id for no key update`, person, account.Issuer, account.Subject)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// RevokePersonSignInTx also names the key of a sign-in that an earlier call ended. Once the database is
// restored from a backup, the log is the only list of the sign-ins revoked since, and the line of the
// call that ended one can be lost.
func RevokePersonSignInTx(ctx context.Context, tx pgx.Tx, id, person string) (SignInRevoked, error) {
	var revoked SignInRevoked
	err := tx.QueryRow(ctx, `with target as (
			select id, thumbprint from person_signins where id = $1 and person = $2 for no key update
		), revoked as (
			update person_signins set revoked_at = clock_timestamp()
			where id in (select id from target) and revoked_at is null
			returning 1
		)
		select thumbprint, exists (select from revoked) from target`, id, person).Scan(&revoked.Thumbprint, &revoked.Ended)
	if errors.Is(err, pgx.ErrNoRows) {
		return SignInRevoked{}, ErrNoSignIn
	}
	if err != nil {
		return SignInRevoked{}, err
	}
	if !revoked.Ended {
		return revoked, nil
	}
	if err := lockSignInEnds(ctx, tx, person, revoked.Thumbprint, nil); err != nil {
		return SignInRevoked{}, err
	}
	if err := tx.QueryRow(ctx, `with tokens as (`+endSignInTokensSQL+` returning 1)
		select (select count(*) from tokens) + (select count(*) from oauth_narrowed_access_tokens n
			join launcher_credentials credential on credential.id = n.credential_id
			where credential.key_thumbprint = $2 and `+oauthstore.NarrowedLive+`)`, person, revoked.Thumbprint).Scan(&revoked.Tokens); err != nil {
		return SignInRevoked{}, err
	}
	return revoked, nil
}
