package natshold

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
)

const ReadDeadline = 500 * time.Millisecond

type Reading struct {
	Gen      uint64
	Phase    string
	HoldID   string
	SignedAt time.Time
	Sig      string
}

func (s Store) selectReading() string {
	return `select ` + rowColumns + ` from ` + s.table("nats_hold") + ` where id OPERATOR(pg_catalog.=) 1`
}

// PrepareRead prepares the statement of Read on conn, so that a read waits for one answer on it: pgx
// finds a statement again that was prepared with its text as its name. Only the row of today's servers is
// worth it: the connections are those of today's sign-ins too, and none would open while a table of another
// set is not there.
func (s Store) PrepareRead(ctx context.Context, conn *pgx.Conn) error {
	statement := s.selectReading()
	if _, err := conn.Prepare(ctx, statement, statement); err != nil {
		return fmt.Errorf("natshold: prepare the read of the hold row: %w", err)
	}
	return nil
}

// Read reads the row in one statement of its own, since every login waits for it: a transaction costs
// three answers more. So it runs under the connection's own search_path, and names the schema of its
// operator too.
func (s Store) Read(ctx context.Context) (Reading, bool, error) { return s.readOn(ctx, s.Pool) }

func (s Store) readOn(ctx context.Context, from interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}) (Reading, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, ReadDeadline)
	defer cancel()
	row, err := scanRow(from.QueryRow(ctx, s.selectReading()))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Reading{}, false, nil
	case err != nil:
		return Reading{}, false, fmt.Errorf("natshold: read the hold row: %w", err)
	}
	return Reading{Gen: row.Gen, Phase: row.Phase, HoldID: row.HoldID, SignedAt: row.SignedAt, Sig: row.Sig}, true, nil
}

// ReadTogether is Read for the logins of one process: those that ask at the same moment share one read
// (logindb.Together), and at most atOnce reads are under way at a time. Each login waits for ReadDeadline at
// most, whenever its read began.
func (s Store) ReadTogether(atOnce int) func(ctx context.Context) (Reading, bool, error) {
	type row struct {
		Reading
		found bool
	}
	rows := logindb.NewTogether(s.Pool, atOnce, func(ctx context.Context, conn *pgxpool.Conn, logins []struct{}) ([]row, error) {
		reading, found, err := s.readOn(ctx, conn)
		return slices.Repeat([]row{{reading, found}}, len(logins)), err
	})
	return func(ctx context.Context) (Reading, bool, error) {
		ctx, cancel := context.WithTimeout(ctx, ReadDeadline)
		defer cancel()
		got, err := rows.Ask(ctx, struct{}{})
		return got.Reading, got.found, err
	}
}
