package enroll

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

const SubjectReplacedActor = "broker:person-subject-replaced"

const subjectReplacedReason = "another account holds its person's address now"

type SubjectRevoked struct {
	SignIns          int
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
	for _, id := range signIns {
		ended, tokens, err := s.endSignIn(ctx, tx, id, person, SubjectReplacedActor, subjectReplacedReason)
		if err != nil {
			return SubjectRevoked{}, err
		}
		if ended {
			revoked.SignIns++
			revoked.Tokens += tokens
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
