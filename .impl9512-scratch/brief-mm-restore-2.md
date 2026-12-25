# Brief: block mm-restore, the reconcile's remaining tests (INFRA-9512), two workers

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then `brief-mm-restore.md` (the first worker's brief: your block, the split with MmZero, files and checks), then the first worker's report `report-mm-restore.md` whole: what is built, every test and control proven, the architect's decisions (plain-start unreadable copy held in memory only, 707f5348; undecodable mark at a plain start held in `markheld.<sid>` under change `none` and `held.<sid>`, 576873f1), the departures, and its "Where to resume" list of 28 items with the block text each rests on.

Two fresh workers continue that list in the same shared workspace:
- MmRestoreB takes items 1 to 12 (the plain-start and pending-view paths and the write-backs).
- MmRestoreC takes items 13 to 28 (the identity-change paths: the fence, a full bucket, the gate's opening, the repairs, Decision 4's rule (1), a held session's settle and end (c), unreadable identity records, the kept connection, the held crash, CR21, the sweep, undecodable keys, CR52, and the CR71/CR72 rows in mm-ends' tests).

Each test or row is written first and seen failing (on the current code, or through its named control), each at most 25 s; each named control is proven in a scratch copy and reversed. Where a row needs code that is not there, write the code in `scan/marks_restore.go` (both of you edit it: re-read it just before each edit, keep each edit to the lines you change, never reformat or move another's lines) or ask the owner of another file: MmZero (`scan/marks_zero.go`, `internal/fanout/marksobject`), MmEndsB (`scan/marks_ends.go`, `marks_removals.go`, `store/end_reader.go`), MmMoveback (`scan/marks_moveback.go`), each by `write agent://<name>`. MmRestoreB and MmRestoreC may message each other the same way when one's change reaches the other's rows.

Test size: a row of a table test, and a top-level test without rows, at most 25 s measured. The first worker's `TestAPlainRestartGatesNothing` (62.7 s over its rows) and `TestARepairLosesNoAppliedMark` (32.7 s) stay as they are; do not grow a top-level test past what its rows need.

Checks: each test by name, one at a time, `-tags natslive -parallel 1 -count=1`; `go -C /legion/workspaces/cybermonklabs/legion/infra-9512/packages/envoy vet -tags natslive ./internal/fanout/...`; `gofmt -l` on your files; every patch under `controls/` applies (`git apply --check`), re-cutting any control your edits moved. If another worker's half-written file breaks the build, run in a scratch copy (`cp -a` of `packages/envoy` under `mktemp -d`, `GOWORK=off`) and re-run in the shared tree once it builds.

Report paths: MmRestoreB `/legion/scratch/tmp/impl9512/report-mm-restore-b.md`, MmRestoreC `/legion/scratch/tmp/impl9512/report-mm-restore-c.md`, each kept current, each ending with its own "Where to resume".
