# Brief: block mm-restore, items 13 to 28 continued (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then `brief-mm-restore.md` and `brief-mm-restore-2.md` (your block, the split, files and checks), then `report-mm-restore.md` (the first worker: built code, decisions, its "Where to resume" items 13 to 28), then `report-mm-restore-c.md` whole (the worker before you on items 13 to 28: tests, controls, departures and readings, and its "Where to resume" list). Its scratch copy and scripts are in `/legion/scratch/tmp/impl9512/mmrestoreC.8Mje/` (its `batch2.sh` first run was void: it ran old files).

Your work, in its "Where to resume" order, with these changes:
- Run the tests and controls one at a time yourself (each by name, `-tags natslive -parallel 1 -count=1`), not as one hour-long script, and record each result as it lands, so a stop loses nothing.
- Item 23's `TestACrashBetweenHeldDeleteAndMarkheldPurge` passes on the current code and has no named control: write `mm-restore-held-purge-twice` (the restart purges `markheld.<sid>` again, or counts the session unsettled) and show the test failing with it.
- Item 3's unwritten rows and controls, the re-proofs for moved lines, the re-timing of rows over 25 s (shorten their waits where they stay over), and the final by-name run of every test of items 13 to 28 in the shared tree.

Each test or row is written first and seen failing (on the current code or through its named control), each row at most 25 s. Where a row needs code that is not there, write it in `scan/marks_restore.go` (MmRestoreD edits it too: re-read before each edit, keep edits to your lines). Other writers: MmRestoreD, MmZero (`scan/marks_zero.go`), MmEndsC (the mm-ends files: tell it before adding rows to its tests), MmMoveback (`scan/marks_moveback.go`); ask a file's owner by `write agent://<name>`.

Checks: `go -C /legion/workspaces/cybermonklabs/legion/infra-9512/packages/envoy vet -tags natslive ./internal/fanout/...`, `gofmt -l` on your files, every patch under `controls/` applies.

Report path: `/legion/scratch/tmp/impl9512/report-mm-restore-c.md` (append a "Third worker" section; keep it current, ending with its own "Where to resume").
