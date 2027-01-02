Fixed in `@@HEAD@@`, in the form that the review and the architect agreed to.

- The lock `check-run-journal`, with its limit of one second, is now only on direct writes of an attempt.
- A write of a verdict takes none, and neither does an update that changes only `unresolved`. The transaction that stores GitHub's answer consists of these two, in both builds. So a stall of 1 to 15 seconds no longer undoes it.
- A recovery begins with the attempt, so it keeps the lock. If the limit ends it, the session with the lease ends too, and that pass posts nothing more. The next pass recovers.

Tests: `TestTheAnswerToAPostWaitsForNoLockAndOutlastsAStall` with each build's SQL, and `TestAStallWhileTheWindowStoresAnAnswerPostsNothingTwice` with the window itself. @@STALL@@
