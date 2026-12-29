package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
)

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
