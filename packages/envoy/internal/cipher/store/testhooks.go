package store

import "github.com/sjawhar/envoy/internal/clock"

// SetLockingClockForTest sets the Clock of s's lock discipline (Store.locking) to c, a nil c being
// the real clock, as Open leaves it: the clock of migrate's pause between attempts and of its lock
// watch. No deployment calls it; it is for a test outside the package, which cannot reach the
// field.
//
// storetest's set-and-unset scenarios (packages/envoy/testdbcost/setunset) give the store of each
// template build their copies migrate a clocktest.Fake that nothing moves, on which the runner's
// lock watch never reads and so never dials, in either mode. On the real clock the watch opens a
// connection of its own only once a statement outlasts its first tick (200 ms, 80 ms for the first
// lock), and reads lock waits on it until the statement returns: whether it dials, and what it
// reads, depends on timing, which the recorder moves. pgmigrate's own tests cover the watch
// instead, as internal/dispatch/store's SetLockingClockForTest lists them. On that fake each lock
// wait is still bounded by the lock_timeout Postgres counts, but the pause after a timed-out
// attempt (RetryLockTimeouts, RetryVersionTableLockTimeouts) ends only with migrate's context, so a
// copy that met one would wait until its test binary's -timeout ends it; a build is a database of
// its own, where nothing else holds a lock, and a retry would make the two modes differ on the real
// clock as well.
func SetLockingClockForTest(s *Store, c clock.Clock) { s.locking.Clock = c }
