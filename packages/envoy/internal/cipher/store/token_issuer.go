package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// RecordFirstIssuer writes issuer, the URL of the first issuer of BROKER_K8S_OIDC_ISSUER, into the
// issuer of every Kubernetes row that records none (migration 0058), in one transaction, and
// answers how many rows of each table it wrote: the launcher credentials of Kubernetes token
// logins, whose subject is a ServiceAccount's (oauthwire.AccountSubjectPrefix), and the
// enrollments of pods. A row a broker from before migration 0058 wrote records none, and it is
// read as the first issuer's (idtoken.IssuerName); once it records that issuer's URL, a later reorder
// of the list leaves the issuer it is read as where it was. Every other credential, a Google
// machine's, a person's sign-in's or a machine login's, and every enrollment of another kind keep
// recording none. A row that records an issuer is left as it is.
func (s *Store) RecordFirstIssuer(ctx context.Context, issuer string) (credentials, enrollments int64, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		written, err := tx.Exec(ctx, `update launcher_credentials set issuer = $1
			where issuer is null and starts_with(subject, $2)`, issuer, oauthwire.AccountSubjectPrefix)
		if err != nil {
			return err
		}
		credentials = written.RowsAffected()
		written, err = tx.Exec(ctx, `update enrollments set issuer = $1 where issuer is null and kind = 'pod'`, issuer)
		if err != nil {
			return err
		}
		enrollments = written.RowsAffected()
		return nil
	})
	if err != nil {
		return 0, 0, err
	}
	return credentials, enrollments, nil
}
