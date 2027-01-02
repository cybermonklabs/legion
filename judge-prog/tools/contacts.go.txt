package envoylogin

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// contacts is what the copies of the program tell each other about the address at which each asks the broker. Its times
// are those of the login's database, since the clocks of two copies can be minutes apart.
type contacts struct {
	pool   *pgxpool.Pool
	table  string
	broker string
}

// answered stores that the broker answered this copy now.
func (c contacts) answered(ctx context.Context) error {
	if _, err := c.pool.Exec(ctx, `insert into `+c.table+` (broker_url, answered_at) values ($1, clock_timestamp())
		on conflict (broker_url) do update set answered_at = excluded.answered_at`, c.broker); err != nil {
		return fmt.Errorf("store that the broker answered: %w", err)
	}
	return nil
}

// passed stores that a copy with this address has passed all its looks with the broker's part in them.
func (c contacts) passed(ctx context.Context) error {
	if _, err := c.pool.Exec(ctx, `update `+c.table+` set passed_at = clock_timestamp() where broker_url = $1 and passed_at is null`, c.broker); err != nil {
		return fmt.Errorf("store that the looks passed with this address of the broker: %w", err)
	}
	return nil
}

// read answers whether a copy with this address has passed all its looks before, and whether the broker answered any copy,
// at any address, in the last ten seconds.
func (c contacts) read(ctx context.Context) (known, answering bool, err error) {
	err = c.pool.QueryRow(ctx, `select coalesce(bool_or(broker_url = $1 and passed_at is not null), false),
		coalesce(bool_or(answered_at > clock_timestamp() - interval '10 seconds'), false) from `+c.table, c.broker).Scan(&known, &answering)
	if err != nil {
		return false, false, fmt.Errorf("read when the broker last answered: %w", err)
	}
	return known, answering, nil
}
