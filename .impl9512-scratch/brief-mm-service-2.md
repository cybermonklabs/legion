# Brief: block mm-service, second worker (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then `brief-mm-service.md` (the first worker's brief: block, files, checks), the block `blocks/mm-service.md`, `blocks/rows-mm-service.md`, and the first worker's report `report-mm-service.md` whole, ending with "Where to resume".

Goal: finish block mm-service from the report's state. Its settings, Options (with `AbsenceBound`), Bind, hooks, series, served-series list, the sender test against part (11), and `TestAMarkDuringTheGateHoldsNoCopy` are done and proven. What remains (the report's "Remaining in step 3", then step 5):
1. The scan rows with part (2) bound through `MarksLoopConfig.Bind`, as the service binds it: `TestTheCheckpointNeverPassesAnUnwrittenMark` (control `mm-vcopy-checkpoint-past-mark`), `TestAPendingMarkHoldsTheCheckpointNotTheCopies`, `TestTheCheckpointStaysBelowAPendingMark` with the CR36 row (`mm-vcopy-cr36-hold-past-bound`), `TestTheEndsFrontierTakesTheLowestHeldSource` (`mm-vlongstop-skip-held-at-start`, `-skip-held-later`), `TestAMarkWritePendingPastTheBoundHoldsEnds` (`mm-vlongstop-no-markpending-hold`), the held-source row of `TestAFailedOwedReadTakesTheLastAnsweredRead`, and the replay rows the block names in the four existing tests (`mm-restore`'s replay at P rows among them: read the block's text for each). Where a test exists, add its row; where a control exists, reuse it and show it failing the row; where neither exists, write both, test first.
2. A named control for each new row that has none (the block's controls first; where the block names none, a control that breaks the rule the row proves), each proven in a scratch copy and reversed.
3. Step 5: the full `git apply --check` sweep over `controls/`, `go vet -tags natslive -p 2` on service and scan (and any package you touch), `gofmt -l` on your files. Do not write the changelog fragment: list in your report what it must say beyond the first worker's list.

Files: `internal/fanout/service/` and the scan test files of the rows above (mm-apply's, mm-frontier's and mm-restore's test files: those blocks are finished; MmRestoreF still works in `scan/marks_restore*` and its tests, so coordinate by `write agent://MmRestoreF` before touching those). Production code changes only where a row proves the code wrong; say each in the report. Re-read each file before each edit. MmVmail writes `internal/fanout/markcheck/`; MmAlerts writes `alerts/` and `alertrules/`.

Pod limits: one go process at a time, every go command with `-p 2`, tests by name, `-parallel 1`, no Bazel. Each row under 25 s measured.

Report path: `/legion/scratch/tmp/impl9512/report-mm-service.md` (append a "Second worker (MmServiceB)" section; keep it current, ending with "Where to resume").
