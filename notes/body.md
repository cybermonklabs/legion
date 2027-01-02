**Outcome:** The edits of a document that wait for an earlier one are restored in the order in which they were stored, and they still land together.

**Why:** A load joined all edits that wait for an earlier one into one update before it restored them. It now restores them one after the other, so the size of the joined update sets no limit (INFRA-7364).

**Change:**
- A load restores waiting edits in the order of their rows. It joins only neighbours that have at most 1 MiB together (`joinSmallUpdates`).
- None of them lands before the last one is restored, so edits that wait together are judged together, as before, and only once (`applyGuardedUpdates`).
- A copy in which an update waits for a missing one keeps its deleted text apart (`joinedCopy`).
- No field, route or refusal changes.

**Proven by:** a real PostgreSQL server. The commit that ran has the same Go code for this change as this head.

| Run | Commit | Result |
| --- | --- | --- |
| The whole `docs` package with the test hooks, the document API tests and the new tests, on `main` at `81a9b21091d0` with #17019 on it | `af104b8602ac` | passed |
| `TestWaitingEditsOfSeveralPartsLandAtAnOpening`, `TestWaitingEditsOfSeveralPartsLandOnceTheMissingOnesArrive`, `TestReadyPartsAreJudgedInOneLanding`, all new, twice each | `d24ca0af8de4` | passed |
| `TestAWaitingPasteAndItsReplacementAreJudgedTogether`, new, twice, at an opening, in a stored copy and in an open document | `d24ca0af8de4` | passed |
| `TestACopyJoinsDeletedTextOnlyWhereItStillHoldsTooManyItems`, with a new case, twice | `0640c7d120a9` | passed |
| Control: only the first part is restored | `d24ca0af8de4` | the test of the opening fails |
| Control: the parts land one by one | `d24ca0af8de4` | the paste test fails in all three places, and the count of landings fails |
| Control: the copy joins its deleted text in each case | `0640c7d120a9` | the new case fails |
| `go vet` of `internal/dispatch/...` with the test hooks, and of the `docs` package without them | `af104b8602ac` | clean |

Checks: `dispatch results --issue INFRA-7364` at `HEAD_COMMIT`.
