package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// slackLoginChainIdleBound is how long a chain's transaction may sit idle on its connection, as it
// does while the use decides under the chain's row lock, before the server ends it and frees the
// row: well above any decision, so only a connection that went half-open, as on a node's loss,
// reaches it.
var slackLoginChainIdleBound = 75 * time.Second

// slackLoginRefreshInFlight is how long a refresh a use claimed counts as still at Slack, unless the
// use ended it: twice the minter's one-minute bound on a chain's work (secrets.SlackLogin). The
// refresh itself is cut slackLoginRefreshInFlight/4 before that end, a margin for the clocks of the
// broker pod and the database, so a record past its end is one whose use stopped or lost the
// database, and the next use may claim the chain again.
var slackLoginRefreshInFlight = 2 * time.Minute

// slackLoginWaitPoll is how often a use that waits for another use's refresh reads the chain again.
const slackLoginWaitPoll = 250 * time.Millisecond

// slackLoginChainStale is how long a chain goes unseeded and unrefreshed before a use of another
// chain by a secret that used it takes that secret off it, and retires it once no secret is left
// on it. An older sign-in's chain is not retired at once: a pod that has not yet read the new stored
// value still uses it.
const slackLoginChainStale = 24 * time.Hour

// errSlackLoginRefreshNotStored is a refresh's answer the store did not store: its record of the
// refresh was taken over by another use, or the chain is no longer the one the use read.
var errSlackLoginRefreshNotStored = errors.New("the chain is no longer the one the refresh was claimed over")

// slackLoginWaited, where set, runs each time a use waits for another use's refresh in flight
// (export_test.go).
var slackLoginWaited func()

// WithSlackLoginChain is secrets.SlackLoginChains over slack_login_chains, slack_login_refreshes and
// slack_login_chain_sources (migration 0067).
//
// It reads the chain in a transaction that takes the row's lock (select … for update), having
// first stored seed as the chain where no row holds one, and runs decide on the sealed chain it
// read. The row is the chain's alone, whichever source brings it: two stored secrets that hold one
// sign-in share it. A seed brought by a chain that is already stored is dropped: only the first use
// stores one. A decision of no refresh commits, leaving the chain as it read it, the seed it stored
// included; a decision that fails writes nothing, the seed included, and its error is returned as
// it is.
//
// A decision to refresh claims the chain in that same transaction: it records the refresh in
// slack_login_refreshes, under the row's lock and on the connection that holds it, and commits.
// Only then does the refresh run, outside any transaction and holding no connection, so a use that
// lost its lock before the commit, as one whose session the server ended does, sends nothing, and
// the pool never waits on itself. The refresh is cut before its record can be taken over. Its answer
// is stored in a transaction of its own, under the row's lock again, only while the record is still
// this use's and the chain is still the one the use read; the record ends with it, or once the
// refresh ended without an answer. An answer the store could not store is returned as an error.
//
// A use that finds another use's refresh in flight waits for it, reading the chain again, for half
// of what is left of ctx's time (30 seconds under a ctx with no deadline), and then reads the chain
// that refresh stored; past that wait it runs decide with refreshElsewhere set, and its decision
// may not refresh.
//
// A source joins a chain only while the chain is still its seed, never refreshed: the seed's
// refresh token is then still Slack's live one, which a source holding it may spend. Once the
// chain has been refreshed, its seed is a refresh token Slack has replaced, which proves nothing
// of holding the chain, so a source not already on it reads nil and is not put on it: its secret
// needs a new sign-in. Each use takes its source off its other chains that nothing has seeded or
// refreshed for slackLoginChainStale, and RetireSlackLoginSources takes off the sources the policy
// no longer lists. A chain with no source left is retired, so an older sign-in's live refresh
// token does not stay here: the row loses its sealed chain and stays, and a later use of that
// chain reads nil. A chain another source still holds is not retired.
//
// Each transaction names READ COMMITTED: under REPEATABLE READ, which a deployment's database may
// default to, the insert or the select that waited on another pod's commit fails with 40001 in
// place of reading what that pod stored.
func (s *Store) WithSlackLoginChain(ctx context.Context, source, chain string, seed []byte, decide func(sealed []byte, refreshElsewhere bool) (refresh func(context.Context) ([]byte, error), err error)) error {
	holder := rand.Text()
	waitUntil := time.Now().Add(30 * time.Second)
	if deadline, ok := ctx.Deadline(); ok {
		waitUntil = time.Now().Add(time.Until(deadline) / 2)
	}
	var read []byte
	var refresh func(context.Context) ([]byte, error)
	var claimed time.Time
	for {
		wait := false
		// Read before the transaction begins, so no later than the record's started_at, which is
		// the transaction's now().
		claimed = time.Now()
		err := pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			sealed, elsewhere, err := lockSlackLoginChain(ctx, tx, source, chain, seed)
			if err != nil {
				return err
			}
			if elsewhere && time.Now().Before(waitUntil) {
				wait = true
				return nil
			}
			r, err := decide(sealed, elsewhere)
			if err != nil || r == nil {
				return err
			}
			if elsewhere {
				return errors.New("a decision to refresh a Slack login chain while another use's refresh is in flight")
			}
			tag, err := tx.Exec(ctx, `insert into slack_login_refreshes (chain, holder) values ($1, $2)
				on conflict (chain) do update set holder = excluded.holder, started_at = now()
				where slack_login_refreshes.started_at < now() - make_interval(secs => $3)`, chain, holder, slackLoginRefreshInFlight.Seconds())
			if err != nil {
				return fmt.Errorf("record the Slack login chain's refresh: %w", err)
			}
			if tag.RowsAffected() != 1 {
				return errors.New("record the Slack login chain's refresh: another use's record holds it")
			}
			read, refresh = sealed, r
			return nil
		})
		if err != nil {
			return err
		}
		if !wait {
			break
		}
		if slackLoginWaited != nil {
			slackLoginWaited()
		}
		timer := time.NewTimer(slackLoginWaitPoll)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("wait for another use's refresh of the Slack login chain: %w", ctx.Err())
		}
	}
	if refresh == nil {
		return nil
	}
	sending, stop := context.WithDeadline(ctx, claimed.Add(slackLoginRefreshInFlight-slackLoginRefreshInFlight/4))
	next, err := refresh(sending)
	stop()
	if err != nil {
		next = nil
	}
	ended := s.endSlackLoginRefresh(ctx, chain, holder, read, next)
	if err != nil && ended != nil {
		return errors.Join(err, ended)
	}
	if err != nil {
		return err
	}
	return ended
}

// lockSlackLoginChain is the first steps of a chain's use in tx: it seeds the chain where no row
// holds one, takes the row's lock and reads it, records that source holds it and takes source off
// its stale chains, retiring each that no source holds any more, and reports whether another use's
// refresh of it is in flight.
func lockSlackLoginChain(ctx context.Context, tx pgx.Tx, source, chain string, seed []byte) (sealed []byte, elsewhere bool, err error) {
	if _, err := tx.Exec(ctx, `select set_config('idle_in_transaction_session_timeout', $1, true)`,
		fmt.Sprintf("%dms", slackLoginChainIdleBound.Milliseconds())); err != nil {
		return nil, false, fmt.Errorf("bound the Slack login chain's transaction: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into slack_login_chains (chain, sealed) values ($1, $2)
		on conflict (chain) do nothing`, chain, seed); err != nil {
		return nil, false, fmt.Errorf("seed the Slack login chain: %w", err)
	}
	var refreshed, onIt bool
	if err := tx.QueryRow(ctx, `select sealed, refreshed_at is not null from slack_login_chains where chain = $1 for update`, chain).Scan(&sealed, &refreshed); err != nil {
		return nil, false, fmt.Errorf("lock the Slack login chain: %w", err)
	}
	// A statement of its own, after the lock: under READ COMMITTED it reads what the use that held
	// the lock before committed, its source included.
	if err := tx.QueryRow(ctx, `select exists (select 1 from slack_login_chain_sources where chain = $1 and source = $2)`, chain, source).Scan(&onIt); err != nil {
		return nil, false, fmt.Errorf("read the Slack login chain's sources: %w", err)
	}
	switch {
	case onIt:
		// The use's own stamp: a source used within slackLoginChainStale keeps its chain whatever a
		// lagging pod's policy says (RetireSlackLoginSources).
		if _, err := tx.Exec(ctx, `update slack_login_chain_sources set used_at = now() where chain = $1 and source = $2`, chain, source); err != nil {
			return nil, false, fmt.Errorf("record the Slack login chain's use: %w", err)
		}
	case refreshed:
		// The seed this source brings is a refresh token Slack has replaced: it opens nothing.
		sealed = nil
	default:
		if _, err := tx.Exec(ctx, `insert into slack_login_chain_sources (chain, source) values ($1, $2)
			on conflict (chain, source) do update set used_at = now()`, chain, source); err != nil {
			return nil, false, fmt.Errorf("record the Slack login chain's source: %w", err)
		}
	}
	// The sweep locks each of source's stale chains before it reads who holds it, and skips one
	// another use holds: that use is registering a source on it or using it, and its registration,
	// made under the same lock, is visible to the statements after the lock, each of which reads a
	// snapshot of its own under READ COMMITTED.
	rows, err := tx.Query(ctx, `select c.chain from slack_login_chain_sources s join slack_login_chains c on c.chain = s.chain
		where s.source = $1 and s.chain <> $2
		and coalesce(c.refreshed_at, c.created_at) < now() - make_interval(secs => $3)
		order by c.chain for update of c skip locked`, source, chain, slackLoginChainStale.Seconds())
	if err != nil {
		return nil, false, fmt.Errorf("lock the Slack login's stale chains: %w", err)
	}
	stale, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, false, fmt.Errorf("lock the Slack login's stale chains: %w", err)
	}
	if len(stale) > 0 {
		if _, err := tx.Exec(ctx, `delete from slack_login_chain_sources where source = $1 and chain = any($2)`, source, stale); err != nil {
			return nil, false, fmt.Errorf("take the source off its stale Slack login chains: %w", err)
		}
		// A chain whose refresh is still in flight keeps its sealed chain; the broker's sweep
		// (RetireSlackLoginSources) retires it once that refresh has ended.
		if _, err := tx.Exec(ctx, `update slack_login_chains c set sealed = null, retired_at = now()
			where c.chain = any($1) and c.retired_at is null
			and not exists (select 1 from slack_login_chain_sources o where o.chain = c.chain)
			and not exists (select 1 from slack_login_refreshes r where r.chain = c.chain
				and r.started_at >= now() - make_interval(secs => $2))`, stale, slackLoginRefreshInFlight.Seconds()); err != nil {
			return nil, false, fmt.Errorf("retire the Slack login's stale chains: %w", err)
		}
	}
	if err := tx.QueryRow(ctx, `select exists (select 1 from slack_login_refreshes where chain = $1
		and started_at >= now() - make_interval(secs => $2))`, chain, slackLoginRefreshInFlight.Seconds()).Scan(&elsewhere); err != nil {
		return nil, false, fmt.Errorf("read the Slack login chain's refresh in flight: %w", err)
	}
	return sealed, elsewhere, nil
}

// endSlackLoginRefresh ends holder's refresh of chain, under the row's lock: it stores next, where
// the refresh answered one, while the record is still holder's and the chain still read, and ends
// the record. A chain that already holds next, as one does whose commit was lost on its way back,
// is stored. A transaction that fails for another reason is made once more on a connection of its
// own.
func (s *Store) endSlackLoginRefresh(ctx context.Context, chain, holder string, read, next []byte) error {
	var err error
	for range 2 {
		err = pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			var sealed []byte
			if err := tx.QueryRow(ctx, `select sealed from slack_login_chains where chain = $1 for update`, chain).Scan(&sealed); err != nil {
				return fmt.Errorf("lock the Slack login chain: %w", err)
			}
			var held bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from slack_login_refreshes where chain = $1 and holder = $2)`, chain, holder).Scan(&held); err != nil {
				return fmt.Errorf("read the Slack login chain's refresh: %w", err)
			}
			if next != nil && !bytes.Equal(sealed, next) {
				if !held || !bytes.Equal(sealed, read) {
					return errSlackLoginRefreshNotStored
				}
				if _, err := tx.Exec(ctx, `update slack_login_chains set sealed = $2, refreshed_at = now() where chain = $1`, chain, next); err != nil {
					return fmt.Errorf("store the Slack login chain: %w", err)
				}
			}
			if _, err := tx.Exec(ctx, `delete from slack_login_refreshes where chain = $1 and holder = $2`, chain, holder); err != nil {
				return fmt.Errorf("end the Slack login chain's refresh: %w", err)
			}
			return nil
		})
		if err == nil || errors.Is(err, errSlackLoginRefreshNotStored) || ctx.Err() != nil {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("store the Slack login chain: %w", err)
	}
	return nil
}

// RetireSlackLoginSources takes each source that listed reports false for, and that has gone
// slackLoginChainStale without a use of the chain, off that chain, and retires each chain no source
// is left on, as lockSlackLoginChain's sweep does: the row loses its sealed chain and stays, so the
// seed of a deleted secret, whose refresh token Slack has replaced, opens nothing and seeds
// nothing. It runs in tx, a READ COMMITTED transaction its caller commits: the sweep's, fenced to
// the committed policy head that listed reads, so a pod whose policy is behind retires nothing
// (requests.Machine.retireSlackLoginChains). The day's grace, which each use renews, is a second
// bound beside that fence: a secret in use keeps its chain whatever any policy says. It locks each
// chain before it reads the chain's sources, and skips a chain another use holds, or whose
// refresh is in flight, sources included: that refresh's answer is stored for its source. It
// answers how many chains it retired.
func (s *Store) RetireSlackLoginSources(ctx context.Context, tx pgx.Tx, listed func(source string) bool) (int, error) {
	rows, err := tx.Query(ctx, `select c.chain from slack_login_chains c where c.retired_at is null
		and not exists (select 1 from slack_login_refreshes r where r.chain = c.chain
			and r.started_at >= now() - make_interval(secs => $1))
		order by c.chain for update of c skip locked`, slackLoginRefreshInFlight.Seconds())
	if err != nil {
		return 0, fmt.Errorf("lock the Slack login chains: %w", err)
	}
	chains, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(chains) == 0 {
		return 0, err
	}
	rows, err = tx.Query(ctx, `select chain, source from slack_login_chain_sources where chain = any($1)
		and used_at < now() - make_interval(secs => $2)`, chains, slackLoginChainStale.Seconds())
	if err != nil {
		return 0, fmt.Errorf("read the Slack login chains' sources: %w", err)
	}
	type held struct{ chain, source string }
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (held, error) {
		var h held
		return h, row.Scan(&h.chain, &h.source)
	})
	if err != nil {
		return 0, fmt.Errorf("read the Slack login chains' sources: %w", err)
	}
	var goneChains, goneSources []string
	for _, h := range sources {
		if !listed(h.source) {
			goneChains, goneSources = append(goneChains, h.chain), append(goneSources, h.source)
		}
	}
	if len(goneChains) > 0 {
		if _, err := tx.Exec(ctx, `delete from slack_login_chain_sources s using unnest($1::text[], $2::text[]) as g(chain, source)
			where s.chain = g.chain and s.source = g.source`, goneChains, goneSources); err != nil {
			return 0, fmt.Errorf("take the sources the policy no longer lists off their Slack login chains: %w", err)
		}
	}
	tag, err := tx.Exec(ctx, `update slack_login_chains c set sealed = null, retired_at = now()
		where c.chain = any($1)
		and not exists (select 1 from slack_login_chain_sources o where o.chain = c.chain)`, chains)
	if err != nil {
		return 0, fmt.Errorf("retire the Slack login chains no source holds: %w", err)
	}
	return int(tag.RowsAffected()), nil
}
