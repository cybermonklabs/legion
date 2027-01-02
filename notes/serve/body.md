**Outcome:** The test of the stop that a Serve failure begins no longer fails because the database is slow to commit.

**Why:** `TestAStopAServeFailureBeganEndsItsWriteByTheFailureWithStandardErrorHeld` counted the latest exit from the Serve failure alone, and that stop waits for a write that the test holds. In [one run of `ci`](https://github.com/cybermonklabs/legion/actions/runs/53262901736/job/164945741825) the database took 2.3 s to commit that write, so the stop ended 7.0 s and 7.1 s after the failure and two cases went past the bound of 7 s, though Dispatch exited within 0.05 s of the end of its stop (INFRA-7364).

**Change:** the tests only.
- The latest exit counts from the end that the failure and the signal set, or from the end of the stop where that comes later.
- The stop may go on for at most 3 s after the write it waits for. The old bound allowed 3 s to 4 s for the write and the rest of the stop together.
- In the test of the signalled stop, the case that reads standard error had a bound of the same kind: Dispatch must exit before its log's deadline, or within 1.5 s of the end of its stop where that comes later.
