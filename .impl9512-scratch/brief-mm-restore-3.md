# Brief: block mm-restore, items 4 to 12 continued (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then `brief-mm-restore.md` and `brief-mm-restore-2.md` (your block, the split, files and checks), then `report-mm-restore.md` (the first worker: built code, decisions, its "Where to resume" items 1 to 12 with the block text each rests on), then `report-mm-restore-b.md` whole (the worker before you: items 1 to 6 passing, items 1 to 3 proven red, its departures and its "To resume" list).

Your work, in order:
1. Prove the controls written for items 4, 5 and 6 (row patterns are in report-mm-restore-b.md), each in a scratch copy and reversed.
2. Item 5's CR44 row: add the part it lacks, the "while wakes are stored" clause of the block's CR44 text, test first.
3. Run items 7 and 8, then prove their controls: the existing `mm-vcopy-cr15-writeback-after-repair` on item 7, and write `mm-vcopy-ignore-copy`, `mm-vcopy-prior-higher-version` and `mm-vcopy-prior-dropped` as the block names them.
4. Items 9 to 12 with their controls (plans in report-mm-restore-b.md), including the takeover row of `TestARefusedEndWriteIsRetriedInTheBackground` agreed with the mm-ends worker (the existing body becomes a named function called from a row "the owner that refused it", lines kept near where they are).

Each test or row is written first and seen failing (on the current code or through its named control), each row at most 25 s. Where a row needs code that is not there, write it in `scan/marks_restore.go` (MmRestoreC edits it too: re-read before each edit, keep edits to your lines). Other writers: MmRestoreC, MmZero (`scan/marks_zero.go`), MmEndsC (`scan/marks_ends.go` and the mm-ends files), MmMoveback (`scan/marks_moveback.go`); ask a file's owner by `write agent://<name>`.

Checks: `go -C /legion/workspaces/cybermonklabs/legion/infra-9512/packages/envoy vet -tags natslive ./internal/fanout/...`, `gofmt -l` on your files, every patch under `controls/` applies.

Report path: `/legion/scratch/tmp/impl9512/report-mm-restore-b.md` (append a "Third worker" section; keep it current, ending with its own "To resume").
