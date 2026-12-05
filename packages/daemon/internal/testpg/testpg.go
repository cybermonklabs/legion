// Package testpg gives a test a Postgres database carrying the daemon's schema on the devbox and
// CI Postgres that LEGION_TEST_PG_DSN names: Clone, ClonePool and CloneStore use testdb.Template
// to copy a schema this process migrated once. Each clone is dropped when its test ends. The
// package whose tests call any of them returns Main from its TestMain, which drops the template.
// A test is skipped without that server, since there is nothing to run against, and fails without
// it on GitHub Actions, whose jobs give it one (testdb.SkipOutsideCI).
//
// Migrating the template needs internal/store, so this package imports it, and a test binary of
// internal/store cannot import this one back. The half of the fixture that needs no schema is
// internal/testpg/testdb, which imports no package of this module except internal/testwait, which
// imports none, and so is open to every package, internal/store among them. Its package comment
// says what it holds; every clone of this package's template, and the template itself, is dropped
// through its Drop. ClonePool keeps the pool_max_conns its cloned DSN names; a pool a test builds
// itself takes Envoy's public testpool, whose one rule keeps a pool_max_conns the DSN names and
// gives testpool.PoolConns where it names none, and which both Go modules import.
package testpg
