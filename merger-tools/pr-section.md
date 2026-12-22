### Current integration head `9bb91a64`

`9bb91a64` is `aa4e1dd6` plus two commits. `b53e7697` merged the merge train's sg4 head `cb34e9bf` into `c7ebaf4d`, and `aa4e1dd6` merged its sg5 head `ba8e1c2c`; `git merge-tree` reads `9bb91a64` clean against the train's sg6 rehearsal `19382d14`. This pull request no longer stacks on #6960.

- `7419fa7f` fixes what the sg5 merge made of R1. sg5 put `recordSessionToken` between `Verify` and admission in `brokerTokenActor`, and its `access.TieSession` waits on the person's session-owner lock, so a token revoked during that wait was admitted after its answer's send plus `valid_for` (https://github.com/cybermonklabs/legion/pull/7530#issuecomment-7959010021). `ciphertoken.Verifier` gains `VerifyHeld` and `Recheck`: Dispatch verifies, ties, then holds the caller to the exact answer it was decided on, asks the broker once more where that answer ran out during the tie, and never a third time in one request. A socket upgrade counts its first check from that answer. The same commit deletes a sentence of `broker/concepts.md` that sg5 made false behind the airlock, and makes two `credential_check_test.go` loops wait for each socket check to return before moving a clock.
- `9bb91a64` registers the new test's cleanup through `testcleanup.Add`, as `internal/testcleanup`'s guard requires.

Every Verification v16 result ran fresh at `9bb91a64`: RUNS_LINE

Dispatch's wiring of the re-check is in no v16 label, and GitHub runs no pull-request CI at a head that conflicts with `main`, so it ran on the external build route at `9bb91a64`: WIRING_LINE

The current check lines below supersede the earlier-head evidence retained in this body.
