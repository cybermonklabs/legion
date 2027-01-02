package oauthstore

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// EndedRight is a right that was revoked: a token by its request id, a credential or a binding by its own.
// Record has PostgreSQL's spelling of a UUID, since the label of a connection is a hash of that text and a
// caller can spell the id in capitals.
type EndedRight struct {
	Number              int64
	Kind, Record, Cause string
}

func writeEndedRight(ctx context.Context, db Querier, kind, record, cause string) error {
	if _, err := db.Exec(ctx, `insert into ended_rights (kind, record, cause) values ($1, $2, $3)`, kind, record, cause); err != nil {
		return fmt.Errorf("write the ended right: %w", err)
	}
	return nil
}

func writeEndedCredential(ctx context.Context, tx pgx.Tx, credentialID, cause string) error {
	id, err := uuid.Parse(credentialID)
	if err != nil {
		return fmt.Errorf("read the ended credential's id: %w", err)
	}
	return writeEndedRight(ctx, tx, "credential", id.String(), cause)
}

// HandOnEndedRights gives write the newest revoked rights whose connections no copy of the broker has asked
// yet to be cut, at most limit of them, and forgets them once write has stored the end of each in the
// login's database. It answers how many they were. Two copies that ask at the same time get different
// rights. Where it fails, the rights stay for the next one, also those whose end write has stored.
// It fails too where the database hears nothing from it for two seconds, so a copy that freezes keeps its
// rights from no other one, and write has to end in less.
func (s *Store) HandOnEndedRights(ctx context.Context, limit int, write func(context.Context, []EndedRight) error) (int, error) {
	var rights []EndedRight
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local idle_in_transaction_session_timeout = '2s'`); err != nil {
			return fmt.Errorf("limit the hold on the revoked rights: %w", err)
		}
		rows, err := tx.Query(ctx, `select number, kind, record, cause from ended_rights order by number desc limit $1 for update skip locked`, limit)
		if err != nil {
			return fmt.Errorf("read the revoked rights: %w", err)
		}
		rights, err = pgx.CollectRows(rows, pgx.RowToStructByPos[EndedRight])
		if err != nil {
			return fmt.Errorf("read the revoked rights: %w", err)
		}
		if len(rights) == 0 {
			return nil
		}
		if err := write(ctx, rights); err != nil {
			return err
		}
		numbers := make([]int64, len(rights))
		for i, right := range rights {
			numbers[i] = right.Number
		}
		if _, err := tx.Exec(ctx, `delete from ended_rights where number = any($1)`, numbers); err != nil {
			return fmt.Errorf("forget the revoked rights: %w", err)
		}
		return nil
	})
	return len(rights), err
}
