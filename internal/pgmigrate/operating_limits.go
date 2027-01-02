package pgmigrate

import "github.com/cybermonklabs/legion/packages/envoy/oplimit"

var _ = oplimit.Declare(
	oplimit.Duration("LockTimeout", LockTimeout, "Default maximum wait for each Postgres lock a transactional migration or the migration runner's own statements need. The runner uses separate limits for the first lock that can wait on autovacuum and for concurrent index changes."),
	oplimit.Duration("IndexBuildStatementTimeout", IndexBuildStatementTimeout, "Default maximum statement time for a concurrent index drop. A migration's statement-timeout declaration takes precedence over Locking.StatementTimeout, which replaces this default for a bounded caller; the session's previous bound is restored afterward. A concurrent index build, and the drop of its leftover, run with no statement bound, and a build that declares one is refused."),
)
