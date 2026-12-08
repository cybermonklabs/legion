package testdb

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PingEveryAcquireForTest is the change both copies of a set-and-unset scenario
// (packages/envoy/testdbcost/setunset) make to the configuration of each pool they open for the
// helpers the scenario compares, before the pool opens: a ShouldPing that answers true, so the pool
// pings each connection it hands out on every acquire, a connection just made and a bounded
// transaction's included. Under pgxpool's own policy (ShouldPing nil), and under the daemon store's
// (internal/store's PoolConfig: no ping for a bounded transaction, a ping after a second idle for
// every other acquire), whether an acquire sends a ping (`-- ping`) turns on how long its
// connection waited, which each copy's timing decides and the recorder's work can move. With every
// acquire pinging, the pings follow the acquires, which the helpers' work decides, in both copies
// alike. The comparison still reads each ping: none is left out or collapsed. Every pool outside
// the copies keeps its own policy: nil stays nil, and the daemon store's stays as PoolConfig sets
// it.
func PingEveryAcquireForTest(config *pgxpool.Config) {
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return true }
}

// NewPoolConfiguredForTest is pgxpool.New on dsn with configure's change to the configuration made
// before the pool opens, and so before its first acquire; with a nil configure it is pgxpool.New.
// A set-and-unset copy opens a plain pool of its helpers with it (PingEveryAcquireForTest).
func NewPoolConfiguredForTest(ctx context.Context, dsn string, configure func(*pgxpool.Config)) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	if configure != nil {
		configure(config)
	}
	return pgxpool.NewWithConfig(ctx, config)
}

// SetCopyPolicy gives the pools of s the change configure makes to each one's configuration before
// it opens: the admin pool prepare opens (Clone's first call), and, through CopyPolicy, the pools
// its caller opens on its databases (testpg's migrate, CloneStore and ClonePool). A harness calls
// it once, before Main, from the copy mark only setunset sets in its copies (setunset.InCopy), so
// both copies of a scenario take the same policy from their first pool and every other run keeps
// nil. It refuses a second call, and a call once Main has started, since a pool opened under one
// policy would then stand beside one opened under another.
func (s *Template) SetCopyPolicy(configure func(*pgxpool.Config)) error {
	switch {
	case s.migrate != nil:
		return errors.New("testdb: the copy policy is set once Template.Main has started; set it before Main")
	case s.policySet:
		return errors.New("testdb: the copy policy is set a second time; set it once, before Main")
	}
	s.pools, s.policySet = configure, true
	return nil
}

// CopyPolicy is the change SetCopyPolicy gave s's pools, nil where none was set: the policy a
// helper passes the pools it opens for the tests s's Main encloses (store.OpenConfiguredForTest).
func (s *Template) CopyPolicy() func(*pgxpool.Config) { return s.pools }
