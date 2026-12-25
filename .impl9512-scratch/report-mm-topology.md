# Report: block mm-topology (INFRA-9512, plan v52)

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. I made no commit and no jj or git write. The only git commands I ran were `git apply` (for the controls, each reversed after its run), `git show`, `git archive` (to read 7d0968b63b) and `git status`/`git diff`.

## Files changed

- `packages/envoy/topology/fanout_marks_infra-9512.go` (new):
  - Five new `FanoutCount` constants, each with a doc comment that names its term:
    - `FanoutPerMarkRecord`: R = M + D.
    - `FanoutPerMarkTombstone`: T.
    - `FanoutPerMarkHeld`: R + T.
    - `FanoutPerAnsweredEndKey`: 2 × O × D for each end-key form. This is EndKeysMaxCount for each form, so 2 × EndKeysMaxCount over both forms.
    - `FanoutPerMarkPurgeMarker`: P, the purge markers within their one-second Nats-TTL.
  - `fanoutMarkPersistedKinds() []FanoutPersistedKind`, with 10 rows, all `Store: FanoutStateBucket`. Each `Form` is built from native's generated key names.

    | Form | Count | Counts | MaxBytes |
    | --- | --- | --- | --- |
    | `markcopy.<sid>` | R | copy: R, tombstone: T, purge marker: P | `native.MarkCopyMaxBytes` |
    | `markheld.<sid>` | R + T | markheld key: R + T, purge marker: P | `native.MarkHeldMaxBytes` |
    | `answered.<owner>.<sid>` | FanoutPerAnsweredEndKey | answered key: FanoutPerAnsweredEndKey, purge marker: P | `native.EndAnsweredMaxBytes` |
    | `answered.<owner>.<sid>.op` | FanoutPerAnsweredEndKey | answered key: FanoutPerAnsweredEndKey, purge marker: P | `native.EndAnsweredMaxBytes` |
    | `marks-repair.<partition>` | `FanoutPerPartition` | none | `native.MarksRepairPartitionMaxBytes` |
    | `marks-repair` | `FanoutOne` | none | `native.MarksRepairMaxBytes` |
    | `marks-identity` | `FanoutOne` | none | `native.IdentityRecordMaxBytes` |
    | `ends-identity` | `FanoutOne` | none | `native.IdentityRecordMaxBytes` |
    | `marks-reconciled` | `FanoutOne` | none | `native.MarksReconciledMaxBytes` |
    | `wake-key` | `FanoutOne` | none | `native.WakeKeyValueMaxBytes` |

    Each `Source` names `TestMarkRecordMaxBytesIsTheLargestVector` (listenerwire/native) as the test that measures MaxBytes. Where a row has a count term, its Source also names the count vector test. The Sources state that L and S (INFRA-7049's figures), P and O are not yet measured.
- `packages/envoy/topology/fanout_marks_infra-9512_test.go` (new, plain, `package topology_test`): `TestTheFanoutMarkRowsCountTheirTerms` (starts with `t.Parallel()`). For each mark form, it checks:
  - exactly one envoy_fanout row
  - its MaxBytes against the native constant
  - its `Count`
  - its set of term constants, with the purge-marker term on each purged row

  It also checks, over every population of `markCountVectors` and with 1 and 64 partitions, that the rows' terms other than the purge markers equal `FanoutMarkTermsBytes`. Each row is sized at its form's longest key, using `stateBatchHeader`/`storedBytes` from INFRA-9901's test file. Every figure comes from functions and constants: `MarkRecordsMaxCount`, `MarkTombstonesMaxCount`, `EndKeysMaxCount`, `FanoutMarkTermsBytes` and `native.*MaxBytes`. No figure is a literal number.
- `packages/envoy/topology/fixed_infra-8633.go`: the join. `return []FanoutPersistedKind{` becomes `return append([]FanoutPersistedKind{`, and the closing `}` becomes `}, fanoutMarkPersistedKinds()...)`.
- `packages/envoy/topology/fixed_infra-8633_live_test.go`: the built keys only. Ten literal mark keys were added under the comment "The store package does not export the mark core's key builders.":
  - `markcopy.ses_a`, `markheld.ses_a`
  - `answered.legion.ses_a`, `answered.legion.ses_a.op`
  - `marks-repair.3`, `marks-repair`
  - `marks-identity`, `ends-identity`, `marks-reconciled`, `wake-key`
- Control patches, each new in `packages/envoy/internal/fanout/controls/`:
  - `mm-topology-markcopy-no-tombstone-term.patch`: the markcopy row loses its tombstone term.
  - `mm-vstorage-kind-unlisted.patch`: the markcopy row is left out of the list.
  - `mm-vstorage-500-marks.patch`: `SessionMarksNeedBytes` uses `records := uint64(500)`.
  - `mm-vstorage-end-key-per-mark.patch`: `SessionEndsNeedBytes` counts `MarkStandingMax` end keys.
  - `mm-vstorage-120h-window.patch`: `MarkWindowMinutes = 7_200`.
  - `mm-vstorage-21700-copies.patch`: the copy term of `FanoutMarkTermsBytes` counts `MarkStandingMax` copies.
  - `mm-vstorage-starts-alone.patch`: `markEndedSessions` returns `MarkWindowMinutes * starts`.
  - `mm-vstorage-no-marked-at-opening.patch`: `markEndedSessions` returns `live + MarkWindowMinutes*starts`.
- Outside the tree, for after the rebase: `/legion/scratch/tmp/impl9512/mm-topology-rebased/mm-vstorage-end-key-per-mark.patch`. See "The rebase onto INFRA-9901's 7d0968b63b" below.

No BUILD file was touched; Gazelle must still add the two new Go files.

## Tests written first, and their runs

RED, before any row existed:
- `TestEveryPersistedFanoutKindHasACapacityTerm` with the new built keys: `--- FAIL`. For each of the 10 keys it printed, for example, `markcopy.ses_a of envoy_fanout matches 0 persisted kinds, want one: a kind fan-out persists with no capacity term`.
- `TestTheFanoutMarkRowsCountTheirTerms`, with the constants and an empty `fanoutMarkPersistedKinds`: `--- FAIL`. It printed `envoy_fanout has no row of the mark form markcopy.<sid>` (×10 forms), and the sum did not match on every vector.

GREEN, on the final edits:

`go -C packages/envoy test -parallel 1 -count=1 -v ./topology -run '^(TestTheFanoutMarkRowsCountTheirTerms|TestMarkRecordsMaxCountVectors|TestTombstonesMaxCountVectors|TestEndKeysMaxCountVectors|TestTheMarkStoresNeedCoversTheirTerms|TestFanoutMarkTermsVectors)$'`
```
--- PASS: TestTheFanoutMarkRowsCountTheirTerms (0.00s)
--- PASS: TestFanoutMarkTermsVectors (0.00s)
--- PASS: TestTheMarkStoresNeedCoversTheirTerms (0.00s)
--- PASS: TestTombstonesMaxCountVectors (0.00s)
--- PASS: TestEndKeysMaxCountVectors (0.00s)
--- PASS: TestMarkRecordsMaxCountVectors (0.00s)
ok  	github.com/sjawhar/envoy/topology	0.018s
```
`go -C packages/envoy test -tags natslive -parallel 1 -count=1 -v ./topology -run '^TestEveryPersistedFanoutKindHasACapacityTerm$'`
```
--- PASS: TestEveryPersistedFanoutKindHasACapacityTerm (0.00s)
ok  	github.com/sjawhar/envoy/topology	0.025s
```
`go -C packages/envoy vet -tags natslive ./topology/` exited 0. `gofmt -l` on the four changed Go files printed nothing and exited 0.

I also ran, once, the store test that reads `FanoutPersistedKinds()`, by name in the pod: `go -C packages/envoy test -tags natslive -parallel 1 -count=1 -v ./internal/fanout/store/ -run '^TestEveryStoredFanoutMarkerHasAnEmptyBodyWithinItsCapacity$'`
```
--- PASS: TestEveryStoredFanoutMarkerHasAnEmptyBodyWithinItsCapacity (3.60s)
ok  	github.com/sjawhar/envoy/internal/fanout/store	3.641s
```
INFRA-8633's three controls that patch `fixed_infra-8633.go` still pass `git apply --check` after the join: `no-gap-marker-count`, `no-marker-capacity` and `stored-size-omits-header-length`.

## Controls

For each control I ran `git apply --check`, then `git apply`, then the named test, then `git apply -R`. Each control was reversed, and `git status` shows `fixed_infra-9512.go` unmodified. The failing lines:

| Control | Test | First failing line |
| --- | --- | --- |
| mm-topology-markcopy-no-tombstone-term | TestTheFanoutMarkRowsCountTheirTerms | `--- FAIL: TestTheFanoutMarkRowsCountTheirTerms`; `the row markcopy.<sid> counts the terms ["P: …" "R = M + D: …"], want ["P: …" "R = M + D: …" "T = L + M + (W + 5,760) × S: …"]`; `… the mark rows' terms sum to 818939482 bytes, FanoutMarkTermsBytes(0, 0, 1, 1) to 1030123882` |
| mm-vstorage-kind-unlisted (natslive) | TestEveryPersistedFanoutKindHasACapacityTerm | `--- FAIL: TestEveryPersistedFanoutKindHasACapacityTerm`; `markcopy.ses_a of envoy_fanout matches 0 persisted kinds, want one: a kind fan-out persists with no capacity term` |
| mm-vstorage-500-marks | TestTheMarkStoresNeedCoversTheirTerms | `--- FAIL`; `SessionMarksNeedBytes(0, 0) = 50408257, want 496010557: 43400 records at 6265 bytes, 65100 held keys and the single keys` |
| mm-vstorage-end-key-per-mark | TestTheMarkStoresNeedCoversTheirTerms | `--- FAIL`; `SessionEndsNeedBytes(0, 0, 1) = 56789256, want 113578156: 43400 end keys and hold.barrier` |
| mm-vstorage-120h-window | TestTheMarkStoresNeedCoversTheirTerms | `--- FAIL`; `SessionMarksNeedBytes(0, 1) = 597792637, want 669619837: 56360 records at 6265 bytes, 96780 held keys and the single keys` |
| mm-vstorage-21700-copies | TestFanoutMarkTermsVectors | `--- FAIL`; `FanoutMarkTermsBytes(0, 0, 1, 1) = 818939482, want 1030123882: 43400 copies and 21700 tombstones at V = 7431 bytes, …` |
| mm-vstorage-starts-alone | TestMarkRecordsMaxCountVectors | `--- FAIL`; `MarkRecordsMaxCount(0, 0) = 21700, want R = M + D = 21,700 + 21700 = 43400`; `MarkRecordsMaxCount(1, 0) = 21700, want … 43401` |
| mm-vstorage-no-marked-at-opening | TestMarkRecordsMaxCountVectors | `--- FAIL`; `MarkRecordsMaxCount(0, 0) = 21700, want … 43400`; `MarkRecordsMaxCount(1, 0) = 21701, want … 43401` |

Note on one slip: I once started the starts-alone and no-marked-at-opening runs in the same tool batch, so they ran at the same time. The second run's `git apply` was refused, so it changed nothing, and its `git apply -R` was refused too. `git status` then showed `fixed_infra-9512.go` clean, and I ran no-marked-at-opening again on its own. That run is the one recorded above.

## The rebase onto INFRA-9901's 7d0968b63b

I read that commit with `git show` and `git archive`, and ran against its four topology files without changing the tree. I used `go test -overlay` to replace `fixed_infra-9512.go`, `fixed_infra-9512_test.go` and `fixed_infra-9512_live_test.go` with the commit's versions and to add its `export_test.go`. `go list -overlay` confirmed that `export_test.go` was included. Results:
- Both of my tests pass there with no edit: the plain fast loop gave six `--- PASS` lines, and the natslive `TestEveryPersistedFanoutKindHasACapacityTerm` gave `--- PASS`.
- Five INFRA-9901 controls apply there (`git apply --check` ok) and each fails its test:
  - 500-marks: `SessionMarksNeedBytes(0, 0) = 50385551, want 495902051`
  - 120h-window: `SessionMarksNeedBytes(0, 1) = 597656771, want 669466691`
  - 21700-copies: `FanoutMarkTermsBytes(0, 0, 1, 1) = 818548870, want 1029689870`
  - starts-alone and no-marked-at-opening: `MarkRecordsMaxCount(0, 0) = 21700, want … 43400`
- **`mm-vstorage-end-key-per-mark.patch` does not apply after the rebase**, because 7d0968b63b rewrites the body of `SessionEndsNeedBytes`. A replacement is at `/legion/scratch/tmp/impl9512/mm-topology-rebased/mm-vstorage-end-key-per-mark.patch`. It returns `MarkStandingMax*sessionEndsOperatorKeyBytes() + …` in place of the owner and operator terms. On the rebased files it applies and fails: `SessionEndsNeedBytes(0, 0, 1) = 50344355, want 100384555: 21700 owner keys, 21700 operator keys and hold.barrier`. After the rebase, copy it over the file in `controls/`.
- Neither mm-topology control is affected, because both patch only my file.

## Departures from the block text, with reasons

1. **The join changes two lines, not one.** A Go composite literal cannot be followed by a spread without wrapping it, so `append(` opens it and `, fanoutMarkPersistedKinds()...)` closes it.
2. **The sum check carries a known gap.** Each row is sized at its own form's longest key. `FanoutMarkTermsBytes` sizes every answered key at the operator form's key, which is `len(".op")` longer. So the test asserts that the rows' terms plus `EndKeysMaxCount × len(native.EndOperatorSuffix)` equal `FanoutMarkTermsBytes`. The block says the terms simply sum to it. A comment in the test states the reason.
3. **The constants are not exactly the block's list.** The block asks for one constant of 2 × EndKeysMaxCount. Its answered keys need two rows, because the inventory test's form matcher compares token counts. So I made one constant, `FanoutPerAnsweredEndKey`: each answered row counts EndKeysMaxCount (2 × O × D for its form), so both rows together count 2 × EndKeysMaxCount. Likewise one purge-marker constant, `FanoutPerMarkPurgeMarker`, serves the markcopy, markheld and two answered rows.
4. **Unmeasured inputs are in `Source`, not `Unresolved`.** INFRA-8633's inventory test requires exactly one of `MaxBytes` and `Unresolved`, and INFRA-8633's nonce row also states its unmeasured inputs in `Source`.
5. **My readings of the `marks-v-storage` controls.** The Verification says only "a need for 500 marks", "a 120-hour window" and so on:
   - 500-marks: R = 500 in `SessionMarksNeedBytes`.
   - 120h-window: W = 7,200 minutes. This also breaks the count vectors and `TestTheMarkPopulationConstantsNameTheirTerms`, but its named test is among those that fail.
   - end-key-per-mark: M end keys.
   - 21700-copies: the copy term at M.
   - starts-alone: D = W × S.
   - no-marked-at-opening: D = L + W × S.
6. **Built keys are raw string literals with owner `legion`**, as the block says, not native's prefix constants. This keeps the test independent of the forms that the rows build from native.

## Not done, and points I am not sure of

- **Doc comments in `fixed_infra-8633.go` are out of scope.** My writable scope there was the join alone, so I did not change `FanoutPersistedKinds`' doc comment or `FanoutStateBucket`'s constant doc. Both list envoy_fanout's kinds and now leave out the mark kinds. INFRA-8633's owner or you may want a phrase there.
- **The block's issue comments are left to you.** I did not tell INFRA-8633's architect the rows' names, or INFRA-7052's architect the functions' names and that they are INFRA-9901's.
- **Not run in the pod, by design:** Gazelle and BUILD files, and every Bazel label of the confirm sets: the shared-library set with `infra:go_vet_live`, and `store_natslive_test`. I ran only the store Go test by name, shown above.
- **The second test of `mm-vstorage-kind-unlisted` does not exist yet.** That test is `TestMarksVStorageFanoutKeysHaveForms`, which mm-vstorage adds.
- **P may change.** The purge-marker count P is stated as unmeasured. If the design gives a bound for it, the constant's text should change.
