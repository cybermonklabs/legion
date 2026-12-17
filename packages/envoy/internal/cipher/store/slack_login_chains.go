package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// slackLoginChainIdleBound is how long a chain's transaction may sit idle on its connection, as it
// does while the use calls Slack, before the server ends it and frees the chain's row: a little
// above the minter's one-minute bound on that work (secrets.SlackLogin), so only a connection that
// went half-open, as on a node's loss, reaches it.
var slackLoginChainIdleBound = 75 * time.Second

// slackLoginChainStale is how long a secret's other chain goes unseeded and unrefreshed before a
// use of the secret deletes it. An older sign-in's chain is not deleted at once: a pod that has not
// yet read the new stored value still uses it, and would seed it again from a refresh token Slack
// has since replaced.
const slackLoginChainStale = 24 * time.Hour

// WithSlackLoginChain is secrets.SlackLoginChains over slack_login_chains (migration 0064), in one
// transaction: it stores seed as the chain of source and chain where no row holds one, takes the
// row's lock (select … for update), runs use on the sealed chain it read, writes the chain use
// answers in its place, and commits, so the lock is held from the read through the write. A use of
// the same chain on any other connection, another broker pod's among them, waits for the commit
// and reads what was written. A seed brought by a chain that is already stored is dropped: only
// the first use stores one. A use that answers nil leaves the chain as it read it, the seed it
// stored included; a use that fails writes nothing, the seed included, and its error is returned
// as it is. The use also deletes the secret's other chains that nothing has seeded or refreshed for
// slackLoginChainStale, so an older sign-in's live refresh token does not stay here.
//
// The transaction names READ COMMITTED: under REPEATABLE READ, which a deployment's database may
// default to, the insert or the select that waited on another pod's commit fails with 40001 in
// place of reading what that pod stored.
func (s *Store) WithSlackLoginChain(ctx context.Context, source, chain string, seed []byte, use func(sealed []byte) ([]byte, error)) error {
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('idle_in_transaction_session_timeout', $1, true)`,
			fmt.Sprintf("%dms", slackLoginChainIdleBound.Milliseconds())); err != nil {
			return fmt.Errorf("bound the Slack login chain's transaction: %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into slack_login_chains (source, chain, sealed) values ($1, $2, $3)
			on conflict (source, chain) do nothing`, source, chain, seed); err != nil {
			return fmt.Errorf("seed the Slack login chain: %w", err)
		}
		var sealed []byte
		if err := tx.QueryRow(ctx, `select sealed from slack_login_chains where source = $1 and chain = $2 for update`, source, chain).Scan(&sealed); err != nil {
			return fmt.Errorf("lock the Slack login chain: %w", err)
		}
		if _, err := tx.Exec(ctx, `delete from slack_login_chains where source = $1 and chain <> $2
			and coalesce(refreshed_at, created_at) < now() - make_interval(secs => $3)`, source, chain, slackLoginChainStale.Seconds()); err != nil {
			return fmt.Errorf("delete the Slack login's stale chains: %w", err)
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
