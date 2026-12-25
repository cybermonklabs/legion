# Brief: block mm-ends, third worker (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then `brief-mm-ends.md` (the block, files and checks) and `brief-mm-ends-2.md` (the second worker's assignment), then `report-mm-ends.md` whole, its "Second worker" sections included: what is built, every test and control proven, the accepted departure (the refused-retirement test counts the owner's sends), and the last "Still to do".

Your work, in order:
1. Rows: the echo test's "(a) held, replaced by (b)" row; the op-key test's restore row; the ended-record test's restore row where an `.op` key is lost; the crash test's identity and replaced-answer rows, with `mm-ends-delete-without-reread`. Each written first and seen failing (on the current code or through its named control), each at most 25 s.
2. Controls, each proven in a scratch copy and reversed, each breaking only the rule it names (read the block's and Verification v17's text for each): the 8 `mm-vowner-op-*` and 2 `mm-vowner-owner-end-*` controls, `mm-vmail-takeover-waits`, `mm-vmail-stop-on-end-refusal`, `mm-vcopy-delete-before-key`, `mm-vcopy-delete-before-keep`, `mm-vcopy-delete-on-absent-key`, `mm-vcopy-keep-lost-op`. MmRestoreB has split `TestARefusedEndWriteIsRetriedInTheBackground` into two rows; narrow `mm-vmail-drop-refused-end`'s run command to the first row if its header names the whole test.
3. Run every mm-ends test by name in the shared tree (one at a time, `-tags natslive -parallel 1 -count=1`) and record each pass line and time.

Other writers: MmRestoreB and MmRestoreC (`scan/marks_restore.go` and its tests), MmZero (`scan/marks_zero.go`, `internal/fanout/marksobject`), MmMoveback (`scan/marks_moveback.go`). Your files are the mm-ends files; keep edits to shared files to the lines you add and re-read before each edit; ask another file's owner by `write agent://<name>`. If the shared tree does not build because of another worker's file, run in a scratch copy and re-run in the shared tree once it builds.

Checks: `go -C /legion/workspaces/cybermonklabs/legion/infra-9512/packages/envoy vet -tags natslive ./internal/fanout/...`, `gofmt -l` on your files, every patch under `controls/` applies.

Report path: `/legion/scratch/tmp/impl9512/report-mm-ends.md` (append a "Third worker" section; keep it current).
