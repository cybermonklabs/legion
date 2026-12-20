# ToolsC report: W4 tools at 3bd920b6 (source done; generation and negative controls not run)

Main told me to stop before any further compile, test, vet, formatter or `go run`. The source of all three tools is written. **No overlay has been generated, and no negative control has run.** `data/mutations.tsv` and `mutations/` do not exist yet. The exact commands for each pending step are below.

## What was built (paths under /legion/scratch/tmp/i8446/r4ctl/i8446-controls/tools)
- `w4mut/generate.go`: finds each statement in `packages/envoy/internal/bus` at the head that calls `checkEnvelopePayload` or `checkPayload`. For each site it builds the mutations by rule:
  - **move-before:** move the check before the nearest earlier gate. A gate is a call whose error returns: an `if` with a return, an assignment plus its `if err != nil` return, or `return call(...)`. The move is written as a `blocked` row (no overlay, with a reason such as "msg defined at async.go:244") when a statement between the gate and the check assigns a name the check reads.
  - **move-after:** move the check after the nearest later gate. A gate that is a `return call(...)` is split into `mutationResultN := call(...)`, then the check, then `return mutationResultN...`. A subscribe crossed by the move (`ChanSubscribe`, `SubscribeSync`, `Subscribe`) is released on the moved check's error path with `_ = <sub>.Unsubscribe()`, synchronously.
  - **swap-deadline:** a deadline read is `expired()` or a callee that returns `ErrWindowDeadline` itself (not `pinToSend`).
    - A later deadline read: move the check after it.
    - An earlier deadline read: insert the size check into that read's refusal branch, guarded by `<recv>.lifeEnded() != nil` (pinned; read under the pinning lock), after copies of the statements that define the message (the `plant-sizefirst` form).
    - Inside `window.checkPayload`, once its body saves the verdict and reads the deadline after it, the swap returns the saved verdict before that read.
  - **drop-header:** weigh a copy of the message without one header key. The keys come from the message's `nats.Header` literals, from `.Set(<..Hdr|..Header>, ...)`, and from parameters traced through their callers, which is how `Keep.header()`'s keep headers are found.
  - Each overlay is checked as the head file plus its declared edits only (`verify`), and it must parse.
- `w4mut/main.go`: `w4mut -repo <dir> -head <sha> -out <controls tree> [-tree <checkout at head>]`.
  - Writes `data/mutations.tsv` (header: `id kind head file line file_sha256 mutant_sha256 test failure_text test_file test_file_sha256 outcome change`).
  - Writes `mutations/<id>/{<file>.go,overlay.json,edits.json}`.
  - A rerun keeps the test, failure_text and test_file values a person filled in. It keeps the outcome only when the head, mutant_sha256 and test_file_sha256 are unchanged.
  - It prints the count by kind.
  - ToolsB was told this header and the outcome words (`caught` counts only).
- `w4mut/run.go`: `-run <id> -tests named|window-request|<TestName> -lock <file>`.
  - Before the run, it generates the mutation again from the head and fails on a stale overlay, a stale hash, or a checkout file that differs from the head.
  - It writes `overlay.json` for the checkout.
  - Under the lock it runs `go test -race -c -p=1 -overlay=<abs json> -o $TMPDIR/w4mut-<id>.test ./internal/bus/`, then `-test.list '^Test'`, then each test alone with `-test.run '^Name$' -test.count=1 -test.v -test.parallel=2 -test.timeout=3m`.
  - Each result is one of: invalid (race report or panic), caught (the failure text is in the output), failed, skipped, passed, error.
  - It writes the outcome column and `mutations/<id>/runs-<selection>.tsv`. The logs go to `$TMPDIR/w4mut-<id>-<Test>.log`. It prints the compile time.
  - `window-request` selects the Test functions in the bus test files that call a three-argument `.Request`/`.request`, directly or through test helpers. `rooms.Request` takes five arguments, so it is left out.
- `w4claims/main.go`: `-repo -head -base [-mutations ../data/mutations.tsv]`.
  - Lists each comment group and each `Error/Errorf/Fatal/Fatalf` message in a changed `_test.go` file that touches a line the diff adds, with its head line, its enclosing or documented function, and `caught_plants`.
  - `caught_plants` holds the rows at this head whose test is that function and whose outcome starts with `caught`, or `none`.
  - It lists every changed comment rather than filtering by English keywords, so the review sees all claims.
- `w4clock/main.go`: `-repo -head -base`.
  - Lists, on added lines of changed `.go` files: `time.Sleep/After/AfterFunc/NewTimer/NewTicker/Tick`, a bare `.Flush()`, `testwait.Eventually/Pause`, and fixed duration literals that are arguments of a `*Timeout*/*Deadline*/*Bound*`/`NextMsg` call or the values of fields, vars or consts so named.
- Tests: `w4mut/main_test.go`, `w4claims/main_test.go`, `w4clock/main_test.go`.

## Commands run and results
- `flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go test -p=1 ./w4mut -run '^TestMutationRules$' -count=1`
  - First run: failed to build with undefined symbols (red).
  - Then `ok i8446controls/tools/w4mut 0.013s`.
  - Its source changed after that pass and has not been compiled since. The changes: release-line trim, header `.Set` filter, guarded-copy order, shared-precedence rule, the runner, and table hash ordering.
- `flock ... go test -p=1 ./w4claims ./w4clock -run '^TestLists' -count=1` → `ok i8446controls/tools/w4claims 0.012s`, `ok i8446controls/tools/w4clock 0.008s`.
- Main's run of the whole w4mut package (after Main applied gofmt) failed: `TestMutationRules: window-request-move-after-871d3fbe: x.go:13:25: expected ';', found 'return'`. Cause: when the moved check's error block was on one line (`{ return nil,err }`), the synchronous release `_ = sub.Unsubscribe()` was inserted with no line break before `return`. Fix in `checkText` (`w4mut/generate.go`): the release keeps its line break when the text after `{` does not start with a newline.
- After the fix: `flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go test -p=1 -count=1 ./w4mut` → `ok  	i8446controls/tools/w4mut	0.013s` (`TestMutationRules` and `TestRejectsExtraOverlayChange`).
- Not run by me: `go vet`, any generation, any negative control.

## Pending commands (in this order, one at a time)
Do not wrap the w4mut binary in `flock`. It takes the lock itself for each compile and each test, so an outer flock would deadlock.

```sh
cd /legion/scratch/tmp/i8446/r4ctl/i8446-controls/tools
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go test -p=1 -count=1 ./w4mut ./w4claims ./w4clock
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go build -p=1 -o "$TMPDIR/w4mut" ./w4mut
"$TMPDIR/w4mut" -repo /legion/workspaces/cybermonklabs/legion/infra-8446 -head 3bd920b6ae84f565708dcfc68ed80822b90c9d49 -out .. -tree /legion/scratch/tmp/i8446-r4-bus
```

The last command generates the list and prints the count by kind. The rows for `window.request` (line 530 of `async.go`) have ids that start with `window-request-`. I expect these rows (not seen, since nothing was generated):
- `window-request-move-after-*`: the move after `ChanSubscribe`, with `_ = inboxSub.Unsubscribe()`.
- Two `window-request-drop-header-*` rows: `nats.ExpectedStreamHdr` and `nats.MsgIdHdr`.
- `window-request-swap-deadline-*`: the guarded check in the refusal branch of `expired` at line 501.
- `window-request-blocked-*`: the move before `pinToSend`, with its reason.

Before the runs, fill these cells in `../data/mutations.tsv`, then run the generate command again so test_file_sha256 is filled:
- In the move-after row: test `TestAWindowRequestPastThePhysicalLimitIsRefusedBeforeItsHandshakeWait`, failure_text `a window request past the max payload subscribed its reply inbox before refusing the message`, test_file `packages/envoy/internal/bus/window_size_check_test.go`.
- In both drop rows: the same test and test_file, failure_text `a window request past the max payload: want ErrTooLarge, got %v`.

The negative controls (replace `<id>` with the ids from the table):

```sh
L=/legion/scratch/tmp/i8446/compile.lock; R=/legion/workspaces/cybermonklabs/legion/infra-8446; H=3bd920b6ae84f565708dcfc68ed80822b90c9d49; T=/legion/scratch/tmp/i8446-r4-bus
"$TMPDIR/w4mut" -repo $R -head $H -out .. -tree $T -lock $L -run <window-request-move-after-id> -tests window-request
"$TMPDIR/w4mut" -repo $R -head $H -out .. -tree $T -lock $L -run <window-request-drop-header-id-1> -tests named
"$TMPDIR/w4mut" -repo $R -head $H -out .. -tree $T -lock $L -run <window-request-drop-header-id-2> -tests named
"$TMPDIR/w4mut" -repo $R -head $H -out .. -tree $T -lock $L -run <window-request-swap-deadline-id> -tests window-request
flock $L env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w4claims -repo $R -head $H -base 055ea8883d68512432aa89faf5919e96b39781fa -mutations ../data/mutations.tsv
flock $L env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w4clock -repo $R -head $H -base 055ea8883d68512432aa89faf5919e96b39781fa
```

What each control must show:
- **Move after `ChanSubscribe`:** survived, every window-request test passing.
- **Header drops:** survived on the request test.
- **Swap with the deadline read:** survived, every window-request test passing.
- **Claim listing:** `window_size_check_test.go:18` (comment) and `:68` (failure) with `caught_plants` = `none`.

The first `compile` line of the first run is the first run's time. I estimate about 50 window-request tests per selection (the tester's set at `plant-sizefirst/names.txt`). If the total passes 15 minutes, send the remaining ids to the implementer as a list.

## Not done, and what I am unsure of
- No overlay generated, no count by kind, no control outcome, and no first-run time. All of these are pending per Main's stop.
- Every named test in the table is `TBD` until W1's table exists. ProdBus says W1's rows are keyed `Client.publishStoredEnvelope`, `window.request`, and so on; the row ids use the same keys as a prefix.
- The generator has not been run against the real head, so the expected rows above are a design expectation, not observed. A generator error would stop at the generate command.
- The guarded swap's copied statements and the split `return` are not gofmt-aligned; they only need to parse and compile.
