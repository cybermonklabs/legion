package enroll

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

const SubjectReplacedActor = "broker:person-subject-replaced"

const subjectReplacedReason = "another account holds its person's address now"

type SubjectRevoked struct {
	SignIns          int
	Thumbprints      []string
	MachineLogins    int
	Tokens           int
	ApprovalSessions int
	SupersededBy     *int64
}

func (s *Service) RevokePersonSubject(ctx context.Context, person, issuer, subject, holder string, sessionGeneration int64) (SubjectRevoked, error) {
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return SubjectRevoked{}, err
	}
	defer tx.Rollback(ctx)
	if err := store.LockPerson(ctx, tx, person); err != nil {
		return SubjectRevoked{}, err
	}
	supersededBy, err := store.RecordReplacedSubjectTx(ctx, tx, person, issuer, subject, holder, sessionGeneration)
	if err != nil {
		return SubjectRevoked{}, err
	}
	if supersededBy != nil {
		return SubjectRevoked{SupersededBy: supersededBy}, nil
	}
	account := store.IssuerSubject{Issuer: issuer, Subject: subject}
	var revoked SubjectRevoked
	if revoked.ApprovalSessions, err = store.DeleteSubjectBrowserSessionsTx(ctx, tx, person, account); err != nil {
		return SubjectRevoked{}, err
	}
	signIns, err := store.SubjectSignInsTx(ctx, tx, person, account)
	if err != nil {
		return SubjectRevoked{}, err
	}
	if err := lockSubjectLogins(ctx, tx, person, account, signIns); err != nil {
		return SubjectRevoked{}, err
	}
	for _, id := range signIns {
		signIn, err := s.endSignIn(ctx, tx, id, person, SubjectReplacedActor, subjectReplacedReason)
		if err != nil {
			return SubjectRevoked{}, err
		}
		if signIn.Ended {
			revoked.SignIns++
			revoked.Thumbprints = append(revoked.Thumbprints, signIn.Thumbprint)
			revoked.Tokens += signIn.Tokens
		}
	}
	logins, err := subjectMachineLogins(ctx, tx, person, account)
	if err != nil {
		return SubjectRevoked{}, err
	}
	for _, login := range logins {
		tokens, err := s.endCredential(ctx, tx, login.id, login.host, nil, SubjectReplacedActor, subjectReplacedReason)
		if err != nil {
			return SubjectRevoked{}, err
		}
		revoked.MachineLogins++
		revoked.Tokens += tokens
	}
	return revoked, tx.Commit(ctx)
}

// lockSubjectLogins locks each login that the end of signIns and of account ends, and then all their
// live tokens. The loops of RevokePersonSubject lock the tokens of one sign-in or login after the other,
// so without it they and a loss, which locks a person's tokens by signature, could wait for each other.
// The logins come before the tokens, as in RevokeCredential and RetireCredential.
func lockSubjectLogins(ctx context.Context, tx pgx.Tx, person string, account store.IssuerSubject, signIns []string) error {
	rows, err := tx.Query(ctx, `select id::text from launcher_credentials where revoked_at is null
			and key_thumbprint = any(array(select thumbprint from person_signins where id = any($1::uuid[])))
		order by id for no key update`, signIns)
	if err != nil {
		return err
	}
	logins, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	approved, err := subjectMachineLogins(ctx, tx, person, account)
	if err != nil {
		return err
	}
	for _, login := range approved {
		logins = append(logins, login.id)
	}
	_, err = tx.Exec(ctx, oauthstore.LockTokensSQL(`(credential_id = any($1::uuid[]) or (request #>> '{session,extra,person}') = $2
			and (request #>> '{session,jwk_thumbprint}') = any(array(select thumbprint from person_signins where id = any($3::uuid[]))))`),
		logins, person, signIns)
	return err
}

type subjectLogin struct{ id, host string }

func subjectMachineLogins(ctx context.Context, tx pgx.Tx, person string, account store.IssuerSubject) ([]subjectLogin, error) {
	rows, err := tx.Query(ctx, `select c.id::text, c.host from launcher_credentials c
		join credential_requests r on r.id = c.record_id and r.kind = 'launcher_credential'
		where r.approver = $1 and c.service is null and c.revoked_at is null
			and (c.approver_subject is null or (c.approver_issuer, c.approver_subject) = ($2, $3))
		order by c.id for no key update of c`, person, account.Issuer, account.Subject)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (subjectLogin, error) {
		var login subjectLogin
		return login, row.Scan(&login.id, &login.host)
	})
}
