# Brief: block mm-restore, items 13 to 28, closing worker (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then `brief-mm-restore.md`, `brief-mm-restore-2.md` and `brief-mm-restore-4.md` (the block, the split, files and checks), then `report-mm-restore-c.md` whole, through its "Third worker (MmRestoreE)" section and its last "Where to resume". Its control helper is `/legion/scratch/tmp/impl9512/mmrestoreE.M7S1/ctl2.sh` (`-p 2`).

Your work, in order:
1. Prove the last 11 controls the report lists (`mm-vcopy-cr22-no-held-listing`, the three undecodable ones with the re-cut `undecodable-answered`, the four `cr29`/`cr30` ones, `mm-vcopy-purge-marks-bucket-identity`, the two gate controls, the re-cut `mm-restore-plain-undecodable-no-held`), each in a scratch copy, failing its named row, then reversed. A control that passes its row means the row or the control is wrong: find which, as the previous workers did (an owner stopped or idle before the act under test passes a row with nothing exercised).
2. Bring every row of items 13 to 28 to at most 25 s: the three CR71 rows (40-49 s), two rows of `TestAnUnreadableSessionKeyHoldsOnlyItsSession` (32.2, 29.8 s) and one of `TestAHeldSessionsSettlingDerivesEndCAgain` (26.9 s). Measure where each row's time goes first (the world's start is about 5-7 s; its teardown now about 1 s after a rig change); then cut the row's own waits: move a product timer on the test's clock, shorten a keep or bound through the Options field that exists for tests, split a row that tests two things. Never weaken what a row asserts.
3. The final by-name run of every test of items 13 to 28 in the shared tree (one at a time, `-tags natslive -parallel 1 -count=1 -p 2`), with each row's time; then `go vet -tags natslive -p 2 ./internal/fanout/scan/` and `git apply --check` over `controls/`.

Other writers: MmZero (`scan/marks_zero.go`), MmFrontier (`scan/marks_frontier.go`), MmService (`service/`, a `Bind` field in `scan/marks_loop.go`). `scan/marks_restore.go` is yours now. Re-read each file just before each edit; ask a file's owner by `write agent://<name>`. If the shared tree does not build because of another worker's file, run in a scratch copy and re-run in the shared tree once it builds.

Report path: `/legion/scratch/tmp/impl9512/report-mm-restore-c.md` (append a "Fourth worker" section; keep it current).
