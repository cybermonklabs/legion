# ToolsA report

Source for the three listing tools is written. Final compilation, formatting, data-file generation, and negative-control runs remain with Main, as requested in Main's messages. No product files, notes, shared git reader, commits, branches, tags, or remote jobs were changed.

## Files written

Relative to `/legion/scratch/tmp/i8446/r4ctl/i8446-controls/`:

- `tools/w2tests/main.go`: reads the spec as given, keeps every matching test-name occurrence (repeated spec line numbers included), scans all `_test.go` files under `packages/` through one `gitobj` batch reader, and prints one row per distinct name, its definitions and nearest module, or `absent`.
- `tools/w2tests/main_test.go`: checks repeated occurrences, the literal `TestName` placeholder, and nearest-module selection.
- `tools/w5edges/main.go`: computes affected components from note edits, changed production-file owners at both revisions, changed-owner package imports, and parent/dependency references to changed owners or deleted notes. Prints affected reasons, reference rows, missing-owner candidates, and summaries.
- `tools/w5edges/notes.go`: reads the front-matter flow and block lists used by the notes and applies longest segment-prefix ownership; equal longest prefixes in different components give no owner.
- `tools/w5edges/references.go`: parses Go imports with `parser.ImportsOnly`, scans Go comments and string literals for package paths, reads BUILD `deps` and `load` labels, and reads Dockerfile COPY sources (including JSON form; stage copies excluded).
- `tools/w5edges/main_test.go`: exercises owner ties and prefix boundaries, block/flow front matter, Go references, BUILD deps/load labels, and Docker COPY sources.
- `tools/w7joins/main.go`: reads changed head-side test ranges, groups Go files by package, and lists changed cleanup joins with full cleanup extent, registration line, exact wait lines and W7-form verdict.
- `tools/w7joins/analyze.go`: follows direct cleanups, named local closures, `sync.OnceFunc`, package functions and locally resolved methods; distinguishes failed-only `CleanupShare` branches from passing-path `Receive`/`Received` waits.
- `tools/w7joins/main_test.go`: exercises an indirect helper wait, a failed-only share, and the reversed-condition wrong input.

The three assigned `data/*.tsv` files have not been generated. Main must capture the final tool runs below. No output was invented for those files.

## Observed commands and outputs

### W2 at the round-3 head (before final source edits)

From `.../i8446-controls/tools/`:

```sh
gofmt -l ./w2tests/
time flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w2tests -repo /legion/workspaces/cybermonklabs/legion/infra-8446 -head 3bd920b6ae84f565708dcfc68ed80822b90c9d49 -spec /legion/scratch/tmp/i8446/r4/spec-v19.md
```

Exit 0; no gofmt filename was printed. Last output:

```text
# w2tests	head=3bd920b6ae84f565708dcfc68ed80822b90c9d49	spec=/legion/scratch/tmp/i8446/r4/spec-v19.md	9385 test files under packages/
name	status	at	spec_lines
TestMessageHandlersAnswerAMessageNATSCannotTakeWholeWith413	found	packages/envoy/cmd/listener/api_test.go:3387 (module packages/envoy)	54,58,112,118
TestAMessageNATSCannotTakeWholeIs413BeforeTheRouteDoesAnyBusWork	absent	-	54,58
TestSendAnswersServiceUnavailableWhenTheBusRefusesThePublish	found	packages/envoy/cmd/listener/send_route_acceptance_test.go:457 (module packages/envoy)	58,119
TestTooLargeToPublishRefusesWhatThePublishWouldWithoutSendingIt	found	packages/envoy/internal/bus/publish_too_large_test.go:102 (module packages/envoy)	58
TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext	absent	-	58
TestARefusalNatsGoMakesIsTheSameErrTooLargeHeadersIncluded	absent	-	58
TestAClientThatHasNotConnectedRefusesNoMessageForItsSize	absent	-	58
TestTheSizeChecksAnswerWhileAReconnectHoldsTheConnectionLock	absent	-	58
TestABackgroundStartInstallsWithoutWaitingForAHeldReconnect	absent	-	58
TestHTTPPublisherTellsARefusalOfTheMessageItselfApart	found	packages/daemon/internal/notify/notify_test.go:61 (module packages/daemon)	58
TestOutboxRoleMessageTheListenerRefusesForItsSizeEnds	found	packages/daemon/internal/daemon/outbox_test.go:1489 (module packages/daemon)	58
TestOutboxRoleMessageTheListenerRefusesForItsSizeIsFinishedByTheRun	absent	-	58
TestTheRigsStopTheWatchersOfTheStoresTheyOpen	absent	-	62,74
TestTheListenerOpensV1AndPicksUpTheBucketItMayNotOpenYet	found	packages/envoy/cmd/listener/startup_test.go:825 (module packages/envoy)	64,122
TestName	absent	-	97
TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt	found	packages/envoy/cmd/listener/session_relay_reply_session_test.go:297 (module packages/envoy)	121
TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace	found	packages/envoy/cmd/listener/relay_socket_test.go:510 (module packages/envoy)	123
TestAPlainRolePublishWithNoLiveHolderMakesNoLeaderRead	found	packages/envoy/cmd/listener/plain_role_handoff_reads_test.go:72 (module packages/envoy)	124
TestAPublishOnALaneNoConsumerFiltersOnCountsNoRecipient	found	packages/envoy/cmd/listener/recipients_lost_lane_test.go:202 (module packages/envoy)	126
TestAPublishForwardStoredPastItsFenceIsAnsweredByWhatItsWithdrawalFinds	found	packages/envoy/cmd/listener/role_publish_stored_late_test.go:46 (module packages/envoy)	127
TestTheOutboxHandsACopyOverPastTheCursorTheListenersDrainWrote	found	packages/envoy/cmd/listener/dispatch_kept_role_test.go:434 (module packages/envoy)	128
TestTheFilteredRoutesEqualTheListenersSubjectMatchOverTenThousandCases	found	packages/envoy/cmd/listener/filtered_queries_property_test.go:104 (module packages/envoy)	129
# 22 names: 13 found, 9 absent

real 3m7.127s
user 1m51.030s
sys 0m32.120s
```

This reproduces the eight required missing tests and the two required daemon definitions. The ninth absent name is the spec's literal `<TestName>` placeholder, not an additional promised test. The 187.20-second wall time includes the lock and initial compilation; no tool-only runtime was measured. Final source now also scans testdata files, removes the identifier-boundary exception, and preserves repeated occurrences on the same spec line. That final source has not been rerun.

### W5 initial red case

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go test -p=1 -run '^TestReferencesAndLongestOwner$' -count=1 ./w5edges
```

Exit 1, before the implementation existed:

```text
# i8446controls/tools/w5edges [i8446controls/tools/w5edges.test]
w5edges/main_test.go:9:22: undefined: note
w5edges/main_test.go:14:10: undefined: owner
w5edges/main_test.go:15:10: undefined: owner
w5edges/main_test.go:16:17: undefined: note
w5edges/main_test.go:17:10: undefined: owner
w5edges/main_test.go:18:9: undefined: parseNote
w5edges/main_test.go:21:10: undefined: module
w5edges/main_test.go:23:12: undefined: goReferences
w5edges/main_test.go:26:11: undefined: buildReferences
w5edges/main_test.go:28:11: undefined: dockerReferences
w5edges/main_test.go:28:11: too many errors
FAIL i8446controls/tools/w5edges [build failed]
FAIL
```

This invocation used `go test` directly, not the brief's compile-once/test-binary form. No later compilation, test, vet, formatter or tool run was launched after Main reserved those runs.

### Source evidence for the W2 wrong-head control

A read-only `git grep` at closed PR head `940ad3a2b1fb` found seven of the eight names missing at the round-3 head:

```text
packages/daemon/internal/daemon/outbox_test.go:1404 TestOutboxRoleMessageTheListenerRefusesForItsSizeIsFinishedByTheRun
packages/envoy/cmd/listener/too_large_route_test.go:170 TestAMessageNATSCannotTakeWholeIs413BeforeTheRouteDoesAnyBusWork
packages/envoy/internal/bus/publish_too_large_test.go:222 TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext
packages/envoy/internal/bus/publish_too_large_test.go:356 TestARefusalNatsGoMakesIsTheSameErrTooLargeHeadersIncluded
packages/envoy/internal/bus/publish_too_large_test.go:386 TestAClientThatHasNotConnectedRefusesNoMessageForItsSize
packages/envoy/internal/bus/size_check_lock_test.go:36 TestTheSizeChecksAnswerWhileAReconnectHoldsTheConnectionLock
packages/envoy/internal/bus/size_check_lock_test.go:85 TestABackgroundStartInstallsWithoutWaitingForAHeldReconnect
```

The tool has not yet been run against that wrong input.

## Exact commands Main still needs to run

Working directory for every command below:

```text
/legion/scratch/tmp/i8446/r4ctl/i8446-controls/tools
```

First format the three owned directories, then compile the named test binaries and run one named test per binary. Select a fresh scratch directory with `mktemp -d` and replace `$CHECKDIR` with it, or set that variable in Main's shell.

```sh
flock /legion/scratch/tmp/i8446/compile.lock gofmt -w ./w2tests ./w5edges ./w7joins
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go test -p=1 -c -o "$CHECKDIR/w2tests.test" ./w2tests
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 "$CHECKDIR/w2tests.test" -test.run '^TestEverySpecOccurrenceIsKept$' -test.count=1 -test.v -test.parallel=2 -test.timeout=3m
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go test -p=1 -c -o "$CHECKDIR/w5edges.test" ./w5edges
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 "$CHECKDIR/w5edges.test" -test.run '^TestReferencesAndLongestOwner$' -test.count=1 -test.v -test.parallel=2 -test.timeout=3m
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go test -p=1 -c -o "$CHECKDIR/w7joins.test" ./w7joins
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 "$CHECKDIR/w7joins.test" -test.run '^TestCleanupWaitsAndFailedOnlyShare$' -test.count=1 -test.v -test.parallel=2 -test.timeout=3m
```

Round-3 listings (capture stdout to the assigned data files):

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w2tests -repo /legion/workspaces/cybermonklabs/legion/infra-8446 -head 3bd920b6ae84f565708dcfc68ed80822b90c9d49 -spec /legion/scratch/tmp/i8446/r4/spec-v19.md | tee ../data/w2-spec-tests.tsv
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w5edges -repo /legion/workspaces/cybermonklabs/legion/infra-8446 -head 3bd920b6ae84f565708dcfc68ed80822b90c9d49 -base 055ea8883d68512432aa89faf5919e96b39781fa | tee ../data/w5-edges.tsv
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w7joins -repo /legion/workspaces/cybermonklabs/legion/infra-8446 -head 3bd920b6ae84f565708dcfc68ed80822b90c9d49 -base 055ea8883d68512432aa89faf5919e96b39781fa | tee ../data/w7-joins.tsv
```

Read `${PIPESTATUS[0]}` after each capture; `tee`'s exit is not the tool's exit.

Wrong-input runs:

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w2tests -repo /legion/workspaces/cybermonklabs/legion/infra-8446 -head 940ad3a2b1fb -spec /legion/scratch/tmp/i8446/r4/spec-v19.md
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w5edges -repo /legion/workspaces/cybermonklabs/legion/infra-8446 -head 3bd920b6ae84f565708dcfc68ed80822b90c9d49 -base 3bd920b6ae84f565708dcfc68ed80822b90c9d49
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w7joins -repo /legion/workspaces/cybermonklabs/legion/infra-8446 -head 3bd920b6ae84f565708dcfc68ed80822b90c9d49 -base 3bd920b6ae84f565708dcfc68ed80822b90c9d49
```

Expected changes, not observed results: W2 should find the seven definitions listed above; W5 should print zero affected components for the empty comparison; W7 should print zero changed cleanup joins for the empty comparison. The W7 named parser test also reverses the Failed condition and requires its verdict to change.

## Required result reading and limitations

- W5 has not run on the real notes. The four known missing edges must appear before acceptance: envoy-listener to daemon-workflow and daemon-api, and envoy to design and proof-editor. Every additional missing candidate and each reference must be retained in the report for the architect, not silently accepted as a needed metadata edit. It deliberately reports parent/child candidates too when they are absent from `depends_on`.
- W5 chooses affected components from production ownership but includes their Go test references in its listing, excluding testdata fixtures. Its default reference kinds distinguish Go imports, comments, strings, BUILD deps/load, and Docker COPY. It does not infer protocol edges without a written package path. BUILD dependency expressions referenced only through variable names are not evaluated as Starlark. Docker COPY sources are interpreted from the repo-root build context used by these Dockerfiles.
- The notes parser supports the flow and block front-matter lists observed at the required head. It is not a general YAML parser and rejects unsupported list forms rather than substituting an owner.
- W7 has not run on the required diff. Main must confirm the six known sites, all `w7_form=no`. Full function/registration extents include closing lines, unlike some abbreviated plan ranges; exact wait lines are separate in the output.
- W7 follows same-package source functions and methods that `go/types` can resolve without building dependencies. Imports are represented as empty type-check packages. This avoids compiling product code, but unresolved imported types can prevent some selector resolutions. Literal cleanup waits and named local closures have an AST binding path as well. It does not follow helper bodies in imported packages.
- W7 recognizes direct calls to Context and GiveUpAt as give-up-bounded waits. It does not perform general data-flow tracking when a context was created outside the cleanup and only a later context-using call appears inside it.
- The W7 form verdict is a syntactic check, made in each function that holds a give-up wait (the cleanup closure or a helper it calls): every `CleanupShare` reference sits on the failed path, and a `Receive`, `Received` or `Returns` sits on the passing path. Both `if t.Failed() {bounded} else {give-up}` and `if !t.Failed() {give-up; return}` followed by the bounded wait count. It is not a proof that arbitrary helper code bounds its wait correctly.
- Final source has not been compiled or formatted since the parent reserved verification. W2's observed head run predates its small final scanner changes. The assignment's full acceptance is therefore not claimed in this worker report.

## W7 form fix for helper joins (after Main's runs)

Main's run at candidate head `bc04f996d97c785ac1e430e0bfafa1e18fb64d72` (base `c2d5629723e750109bab17842fb8af5263079aa8`) reported all 36 rows `no`. The joins wait through `joinWorker` (`relay_socket_fixture_test.go:512-527`) and `closeClient` (`internal/bus/keeper_test.go:85-106`), which use the early-return shape `if !t.Failed() { give-up wait; return }` followed by the `CleanupShare` select. The old check marked only the `if` and `else` bodies, so the select after the return counted as unconditional; it also accepted only `Receive`/`Received`, not `Returns`.

Changes in `tools/w7joins/analyze.go`: an `if` on `Failed()` with no `else` whose body ends in `return` now marks the rest of its block as the opposite outcome, and `Returns` counts as a passing-path give-up wait. New unit test `TestAHelperThatReturnsBeforeItsFailedOnlyWaitTakesTheForm` in `tools/w7joins/main_test.go`: the early-return helper must be `yes`; the same helper with its `return` removed (no failed-only branch) must stay `no`.

Red, before the fix (`flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go test -p=1 -count=1 ./w7joins` from `tools/`), exit 1:

```text
--- FAIL: TestAHelperThatReturnsBeforeItsFailedOnlyWaitTakesTheForm (0.00s)
    main_test.go:92: early-return helper = main.cleanupRow{file:"sample_test.go", first:23, last:23, register:23, waits:"closeClient -> sample_test.go:9 Returns", reason:"no failed-only CleanupShare branch with a passing-path give-up wait", form:false}
FAIL
FAIL	i8446controls/tools/w7joins	0.009s
FAIL
```

Green, after the fix, same command, exit 0:

```text
ok  	i8446controls/tools/w7joins	0.010s
```

Candidate run, exit 0, output `/legion/scratch/tmp/i8446/r4/tools-out/w7joins-candidate-fixed.out`:

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOWORK=off GOGC=20 GOMAXPROCS=2 go run -p=1 ./w7joins -repo /legion/workspaces/cybermonklabs/legion/infra-8446 -head bc04f996d97c785ac1e430e0bfafa1e18fb64d72 -base c2d5629723e750109bab17842fb8af5263079aa8 > /legion/scratch/tmp/i8446/r4/tools-out/w7joins-candidate-fixed.out
```

Its last line: `# 36 changed cleanup joins; 36 in W7 form, 0 not`. No row stays `no`. The `3bd920b6` listing was not run again after this fix.
