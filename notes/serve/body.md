**Outcome:** The tests of Dispatch's stop with standard error held no longer fail because the database is slow to commit.

**Why:** `TestAStopAServeFailureBeganEndsItsWriteByTheFailureWithStandardErrorHeld` counted the latest exit from the Serve failure alone, and that stop waits for a write that the test holds. In [one run of `ci`](https://github.com/cybermonklabs/legion/actions/runs/53262901736/job/164945741825) the database took 2.3 s to commit that write. The stop ended 7.0 s and 7.1 s after the failure, past the bound of 7 s in two cases, though Dispatch exited within 0.05 s of the end of its stop (INFRA-7364).

**Change:** the tests only.
- The latest exit counts from the end that the failure and the signal set, or from the end of the stop where that comes later.
- The stop may go on for at most 3 s after the write it waits for.
- The test of the signalled stop had a bound of the same kind, in the case that reads standard error once the stop has ended. That case now runs with the runtime's grace of 30 s, not 6 s, since a stop that ends after the log's deadline leaves the waiting lines unwritten. Its exit must come within 1.5 s of the end of the stop.

**Proven by:** two Jobs on the built server, `servestop1` at b5f5a42b15af51a8fd053b5ce26928170fbd9191 for the first test and `servestop2` at the head for the second, whose code is the only difference between the two commits.
- Both tests are green, and green again six times each with three runs side by side and twelve busy loops on eight cores.
- Both are green where the write ends 3.5 s to 5 s later. The tests of `main` are red there.
- The first test is red with each of three broken programs: a log that counts its wait from the end of the stop (also where the stop ends late), a stop that ignores the kill of a shorter grace, and a stop that goes on for 3.5 s after the write.
- The second is red with each of two: a log that waits for its deadline although it is empty, and a log that waits for nobody.

**Not proven:** where the write is so slow that the stop with the grace of 2 s ends more than 3 s after the failure, that case cannot tell a log that ignores the shorter grace from a right one. The old test was red there for both.

## Verification

- `go vet -tags testhooks ./cmd/dispatch`: clean.
- The failures under load in `ci` did not come back with the old tests in the Job, so the late write was made by a longer hold.

Checks: `dispatch results --issue INFRA-7364`, head f6031745af6298ffc00b64bab4de211ea09f6cec
