package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// WithSlackLoginChain is secrets.SlackLoginChains over slack_login_chains (migration 0064), in one
// transaction: it stores seed as the chain of source and chain where no row holds one, takes the
// row's lock (select … for update), runs use on the sealed chain it read, writes the chain use
// answers in its place, and commits, so the lock is held from the read through the write. A use of
// the same chain on any other connection, another broker pod's among them, waits for the commit
// and reads what was written. A seed brought by a chain that is already stored is dropped: only
// the first use stores one. A use that answers nil leaves the chain as it read it, the seed it
// stored included; a use that fails writes nothing, the seed included, and its error is returned
// as it is.
func (s *Store) WithSlackLoginChain(ctx context.Context, source, chain string, seed []byte, use func(sealed []byte) ([]byte, error)) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into slack_login_chains (source, chain, sealed) values ($1, $2, $3)
			on conflict (source, chain) do nothing`, source, chain, seed); err != nil {
			return fmt.Errorf("seed the Slack login chain: %w", err)
		}
		var sealed []byte
		if err := tx.QueryRow(ctx, `select sealed from slack_login_chains where source = $1 and chain = $2 for update`, source, chain).Scan(&sealed); err != nil {
			return fmt.Errorf("lock the Slack login chain: %w", err)
		}
		next, err := use(sealed)
		if err != nil || next == nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update slack_login_chains set sealed = $3, refreshed_at = now() where source = $1 and chain = $2`, source, chain, next); err != nil {
			return fmt.Errorf("store the Slack login chain: %w", err)
		}
		return nil
	})
}
