# Round 4, worker ToolsC: W4, the mutation list, the claim listing and the real-clock listing, with their negative controls at `3bd920b6`

Read `/legion/scratch/tmp/i8446/r4/common.md` first: its limits, paths and rules are part of this brief.

## Requirements (read whole, raw)
- W4: `/legion/scratch/tmp/i8446/r4/l20.txt` (generation by rule, the synchronous release, invalid mutants, the row fields, the run command, the claim listing, the real-clock listing). W1's cells, which W4's list covers once W1 exists: `l10.txt`, `l12.txt`, `l14.txt`.
- Its small cases: `l28.txt` ("W4's list, ..." and "W4's claim listing, ...").
- The tester's plants at `3bd920b6` for reference (do not copy them blindly; generate by rule and compare): `/legion/scratch/tmp/i8446/r4/tester-r3/plant-sizefirst/`, `plant-aftersub/`, `plant-hdr/` (each with `plant.diff` and `overlay.json`).

## Writable paths
`tools/w4mut/`, `tools/w4claims/`, `tools/w4clock/`, the data file `data/mutations.tsv` and the overlay directory `mutations/` in the controls tree. Nothing else; no repository edits.

## What to build
1. **w4mut** `-repo <dir> -head <sha> -out <dir>`: for each size-check call site at the head (each call of `checkEnvelopePayload` and `checkPayload`) and each deadline read beside it, the mutations `l20.txt` generates by rule (move before and after each neighbouring call it is ordered against, never across a statement defining a value the check reads; drop each header input the check weighs; swap with the deadline read keeping the pin; a move past an acquiring statement releases it synchronously on the moved check's error path), each written as an overlay of the production file from the head plus one row of `mutations.tsv`: id, head, file, the mutated file's sha256, the named test that must fail and its failure text (or `TBD` until W1's table exists), that test's file's sha256, and the outcome column. A generated overlay must differ from the head's file by its one change only (the tool checks that).
2. **w4claims** `-repo <dir> -head <sha> -base <merge base>`: each comment or failure message the diff adds or rewrites in a `_test.go` file and that claims what the test catches, with file and line at the head.
3. **w4clock** `-repo <dir> -head <sha> -base <merge base>`: each real-clock wait or bound the diff adds (`time.Sleep`, `time.After`, a bare `Flush()`, `testwait.Eventually`, a fixed timeout literal), with file and line.

## Negative controls at `3bd920b6` (REQUIRED)
Run in the pod, each mutation as `GOGC=20 GOMAXPROCS=2 go test -race -p=1 -count=1 -parallel=2 -timeout 3m -overlay=<json, absolute> -run '^<Test>$' ./internal/bus/` from `packages/envoy` of a tree at `3bd920b6` (use the jj workspace `/legion/scratch/tmp/i8446-r4-bus`, which is at `3bd920b6`; read-only: change no file in it, compile into `$TMPDIR`), or compile once per mutation with `go test -race -c -overlay=...` and run that binary once per test name; one compile at a time under the lock; time the first and write the count and time in your report:
- moving `window.request`'s check after `ChanSubscribe`, with the synchronous release, survives each window-request test (list them with `-test.list` on the compiled binary and run each alone, by name);
- dropping its header weight survives the request test;
- swapping it with the deadline read on a window pinned while live and then spent survives every window-`Request` test.
- w4claims lists the claim of `window_size_check_test.go:18` that the request "answers ErrTooLarge before it subscribes its reply inbox" and its failure message at `:68`, each with no plant that fails it.
A run over 15 minutes in total goes to the implementer as a list instead (say so); do not start a Job.

## Report
`/legion/scratch/tmp/i8446/r4/toolsC-report.md`, with the generated list's count by kind, each control run's command and outcome line, and the first run's time. Skills: `skill://legion-fast-feedback`, `skill://verification-before-completion`, `skill://test-driven-development`.
