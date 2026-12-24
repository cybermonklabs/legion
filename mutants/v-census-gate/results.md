# v-census-gate: negative-control mutants

Tree: `$M/tree` at commit `b4c246ab615819600b5c66a0a0b1f39a15b66c95`, plus three files Main copied in from the live workspace: `provider/provider_test.go` (type `schemaProperty`), `internal/censusfixture/fixture.go` (`Env()` clears `NO_PROXY`/`no_proxy`) and `census/command.go` (`census.Usage`).
The runs went in two batches, each under one `fair-lock.sh` ticket (`run-all.sh a`, then `run-all.sh b`), and each batch ran its own baselines first.
Before running anything, batch a checked with `cmp` that the tree's copies of `fixture.go`, `provider_test.go` and `census/{command,gate,evaluate,start}.go` matched the workspace.
Batch b checked only the four patch bases (`census/{command,gate,evaluate,start}.go`), because the workspace had since renamed the fixture's tokens in `fixture.go` and that change was not yet in the tree.
Batch b recorded the sha256 of every census, provider, censusfixture and cmd/envoy-infra Go file it ran on in `logs/tree-b.sha256`.
Each patch's base is the workspace file (`make-patches.sh`).
Every run goes through `$M/run-mutant.sh`, and `run.sh` writes each run's full output to `logs/<patch>.<command>.log` (the baselines are `logs/baseline.*` for batch a and `logs/baseline-b.*` for batch b).

All paths are relative to `packages/envoy/infra`. `$M=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants`.

## Commands

| id | Bazel target it stands for | runner arguments (module `packages/envoy/infra`) |
|---|---|---|
| census | `//packages/envoy/infra/census:census_test` (the gate and command tests) | `-- ./census/ -run '^(TestCensusGateCheckValidatesOnlyLocalBranchShape\|TestCensusGatePreviewKeepsIdentityAndNoPayload\|TestCensusCommandRejectsMissingOrAmbientInputs\|TestCensusCommandHelpAndMalformedArgumentsStillReportOneReason\|TestCensusCommandBrokenOutputStillExitsZero)$' -v` |
| hubrule | `//packages/envoy/infra/provider:provider_hubruletest_test`, which also runs all of `provider_test`'s files and so `census_gate_test.go` | `'ENVOY_TEST_HUB_RULE={"Marks":[{"Build":{"GitCommit":"abc1234","Version":"2.15.4"},"Members":["fix-closed-client-teardown"]}],"Patched":[{"GitCommit":"abc1234","Version":"2.15.4"}]}' -- ./provider/ -run '^TestCensusGate' -tags hubruletest -v` (the env value is the BUILD target's `env`) |
| cli | `//packages/envoy/infra/cmd/envoy-infra` census test | `-- ./cmd/envoy-infra/ -run '^TestCensusCommandAlwaysReportsAReadingOrReason$' -v` |
| automation | `//packages/envoy/infra/provider:provider_automation_test` (tag `censusautomation`) | **not runnable here**: it needs the `pulumi` CLI, the prebuilt plugin runfiles and the Docker-provider plugin, which the pod lacks. Run it with `bazel test --config=ci //packages/envoy/infra/provider:provider_automation_test` |

## Baselines (unmutated tree)

```
$ $M/run-mutant.sh - packages/envoy/infra -- ./census/ -run '<census regex>' -v
ok  	github.com/sjawhar/envoy/infra/census	0.083s
run-mutant: patch=- status=0

$ $M/run-mutant.sh - packages/envoy/infra 'ENVOY_TEST_HUB_RULE=<rule>' -- ./provider/ -run '^TestCensusGate' -tags hubruletest -v
--- PASS: TestCensusGateBindsExternalReadingToRunAttemptCommit (0.02s)
--- PASS: TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs (1.40s)
--- PASS: TestCensusGateServesAnInputOnlyPayloadAndSecretLiveObject (0.03s)
--- PASS: TestCensusGatePreviewsAndDiffReadNothing (0.00s)
--- PASS: TestCensusGateRefusesEveryExternalNoReading (0.01s)
ok  	github.com/sjawhar/envoy/infra/provider	1.571s
run-mutant: patch=- status=0

$ $M/run-mutant.sh - packages/envoy/infra -- ./cmd/envoy-infra/ -run '^TestCensusCommandAlwaysReportsAReadingOrReason$' -v
--- PASS: TestCensusCommandAlwaysReportsAReadingOrReason (16.39s)
ok  	github.com/sjawhar/envoy/infra/cmd/envoy-infra	16.553s
run-mutant: patch=- status=0
```

## Mutants

Every mutant below compiled.
Each failure is a named assertion, never a build error.
Exit status 1 is the runner's (`go test`) status.

### 01-diff-reports-no-change.patch: "let the gate's diff report no change, and the second update runs no read, which fails the fresh-read assertion"

`Gate.Diff` returns `HasChanges: false`. **Killed.**

census, exit 1:
```
gate_test.go:106: Error Trace: .../census/gate_test.go:106      require.True(t, diff.HasChanges)
              Error:       Should be true
--- FAIL: TestCensusGatePreviewKeepsIdentityAndNoPayload (0.00s)
```
hubrule, exit 1:
```
census_gate_hubruletest_test.go:172 (parent run("create")), child output:
    --- FAIL: TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs (0.00s)
        census_gate_hubruletest_test.go:129: Error: Should be true      require.True(t, diff.HasChanges)
--- FAIL: TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs (0.09s)
census_gate_test.go:69: Error: Should be true      require.True(t, diff.HasChanges)
--- FAIL: TestCensusGatePreviewsAndDiffReadNothing (0.00s)
```
The RPC tests call `Update` directly, so here the mutant fails the "identical Diff has changes" assertion that precedes each update.
The assertion the control names, a second engine update that starts no Job, is in `automation_test.go`, `TestCensusGateEnginePreviewsWithoutReadingAndRepeatsUpdate`, `require.Equal(t, (iteration + 1), fixture.Effects().Jobs)`: not runnable here (automation row above).

### 02-preview-runs-census.patch: "let a preview run the census, and the preview's fixture sees a Job create, which fails the preview assertion"

`Create` and `Update` run `acceptGate` whatever `DryRun` says. **Killed.**

census, exit 1:
```
gate_test.go:97: Error: Received unexpected error: invalid_input: runId must be decimal text      require.NoError after the DryRun Create
--- FAIL: TestCensusGatePreviewKeepsIdentityAndNoPayload (0.00s)
```
hubrule, exit 1:
```
census_gate_test.go:64: Error: Received unexpected error: invalid_input: runId must be decimal text      require.NoError after the DryRun Create
--- FAIL: TestCensusGatePreviewsAndDiffReadNothing (0.00s)
```
Here the preview fails before it could reach a Job, since a given-mode preview has no provenance.
The Job-count assertion the control names (`require.Equal(t, censusfixture.Effects{}, fixture.Effects())` after each engine preview) is in `automation_test.go`: not runnable here.

### 03a-judge-in-check.patch and 03b-judge-in-diff.patch: "let the gate judge in its check or diff, and the preview of a drop given no reading fails, which fails the given-preview assertion"

03a: `Check` runs `acceptGate` and turns its error into a check failure on `censusOutput`. **Killed.**

census, exit 1:
```
gate_test.go:52: Error: Should be empty, but was [{censusOutput invalid_input: runId must be decimal text}]
    Test: TestCensusGateCheckValidatesOnlyLocalBranchShape/output_preview_without_payload_or_provenance
--- FAIL: TestCensusGateCheckValidatesOnlyLocalBranchShape/output_preview_without_payload_or_provenance (0.00s)
gate_test.go:68: Error: Should be empty, but was [{censusOutput read_failed: census read: kubeconfig must contain a usable explicit Kubernetes configuration}]
```
hubrule, exit 1:
```
census_gate_test.go:62: Error: Should be empty, but was [{censusOutput invalid_input: runId must be decimal text}]      require.Empty(t, checked.Failures)
--- FAIL: TestCensusGatePreviewsAndDiffReadNothing (0.00s)
census_gate_hubruletest_test.go:173: Error: Not equal:
    expected: censusfixture.Effects{Jobs:1, Mints:2, HoldReads:2, Deletes:1}
    actual  : censusfixture.Effects{Jobs:2, Mints:4, HoldReads:4, Deletes:2}
--- FAIL: TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs (0.32s)
```
03b: `Diff` runs `acceptGate` and returns its error. **Killed.**

census, exit 1:
```
gate_test.go:105: Error: Received unexpected error: invalid_input: runId must be decimal text      require.NoError after gate.Diff
--- FAIL: TestCensusGatePreviewKeepsIdentityAndNoPayload (0.00s)
```
hubrule, exit 1:
```
census_gate_test.go:68: Error: Received unexpected error: invalid_input: runId must be decimal text      require.NoError after server.Diff
--- FAIL: TestCensusGatePreviewsAndDiffReadNothing (0.00s)
census_gate_hubruletest_test.go:173: Error: Not equal:
    expected: censusfixture.Effects{Jobs:1, Mints:2, HoldReads:2, Deletes:1}
    actual  : censusfixture.Effects{Jobs:3, Mints:6, HoldReads:6, Deletes:3}
--- FAIL: TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs (0.36s)
```
The engine form of the given-preview assertion, `require.NoError(t, err)` after the output-mode `stack.Preview` in `automation_test.go`, is not runnable here.

### 04a/04b/04c-binding-ignores-{run,attempt,commit}.patch: "let the given mode accept a reading of another run, attempt or commit, and the rerun's reused reading passes, which fails the binding assertion"

Each mutant skips the equality check of one provenance field (`field.name != "<field>" && field.actual != field.expected`). The plan also lists these as "bypass each provenance equality". **All three killed**, each on its own row:

04a, hubrule, exit 1:
```
census_gate_hubruletest_test.go:55: Error: An error is expected but got nil.      require.ErrorContains(t, createErr, row.want)
    Test: TestCensusGateBindsExternalReadingToRunAttemptCommit/different_run
--- FAIL: TestCensusGateBindsExternalReadingToRunAttemptCommit/different_run (0.00s)
```
04b, hubrule, exit 1:
```
census_gate_hubruletest_test.go:55: Error: An error is expected but got nil.
    Test: TestCensusGateBindsExternalReadingToRunAttemptCommit/earlier_attempt
--- FAIL: TestCensusGateBindsExternalReadingToRunAttemptCommit/earlier_attempt (0.00s)
```
04c, hubrule, exit 1:
```
census_gate_hubruletest_test.go:55: Error: An error is expected but got nil.
    Test: TestCensusGateBindsExternalReadingToRunAttemptCommit/different_commit
--- FAIL: TestCensusGateBindsExternalReadingToRunAttemptCommit/different_commit (0.00s)
```

### 05-pass-with-no-output.patch: "let the gate pass with no output, and the update with no reading succeeds, which fails the missing-reading assertion"

With `source=output` and an empty `censusOutput`, `acceptGate` returns nil. **Killed.**

hubrule, exit 1:
```
census_gate_test.go:101: Error: An error is expected but got nil.      require.Error(t, err) over outputs {"", "not JSON", `{}`, ...}
--- FAIL: TestCensusGateRefusesEveryExternalNoReading (0.01s)
```
The mutant changes only the empty-`censusOutput` branch, so `""` is the only one of those outputs that reaches it.
The engine form, `require.ErrorContains(t, err, "censusOutput")` after the saved-plan up and the plain output-mode up in `automation_test.go`, is not runnable here.

### Batch b baselines (same three commands, unmutated tree, run before 06a–11)

```
census:  ok  	github.com/sjawhar/envoy/infra/census	0.077s              run-mutant: patch=- status=0
hubrule: ok  	github.com/sjawhar/envoy/infra/provider	1.692s             run-mutant: patch=- status=0
cli:     ok  	github.com/sjawhar/envoy/infra/cmd/envoy-infra	12.678s    run-mutant: patch=- status=0
```

### 06a-gate-ignores-hold-during-job.patch and 06b-start-skips-after-job-hold-compare.patch: "let the gate ignore a hold that starts during its Job, and the update passes, which fails the gate-hold assertion"

06a, in `gate.go`: `acceptGate` passes when the starter answers `layout_changed` or `hold_changed`. **Killed.**
06b, in `start.go`: `finish` drops its after-Job comparison of the layout resourceVersion and the hold generation. It is the same control, applied in the starter that the gate calls. **Killed.**

06a, hubrule, exit 1:
```
census_gate_hubruletest_test.go:199 (parent run("update", "layout_changed") after fixture.SetLayoutDuringJob), child output:
    --- FAIL: TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs (0.03s)
        census_gate_hubruletest_test.go:144: Error: An error is expected but got nil.      require.ErrorContains(t, err, want)
--- FAIL: TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs (1.15s)
census_gate_test.go:94: Error: An error is expected but got nil.   Test: TestCensusGateRefusesEveryExternalNoReading/layout_changed
census_gate_test.go:94: Error: An error is expected but got nil.   Test: TestCensusGateRefusesEveryExternalNoReading/hold_changed
```
06b, hubrule, exit 1:
```
census_gate_hubruletest_test.go:199, child output:
    --- FAIL: TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs (0.05s)
        census_gate_hubruletest_test.go:144: Error: An error is expected but got nil.
--- FAIL: TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs (1.22s)
```

### 07-judge-open-connections-only.patch: "let the gate judge open connections only, and the reading whose dropped kind closed inside the minute passes, which fails the closed-connection assertion"

`evaluateServers` refuses a matched connection only while it is open. **Killed.**

hubrule, exit 1:
```
census_gate_hubruletest_test.go:55: Error: An error is expected but got nil.      require.ErrorContains(t, createErr, row.want)
    Test: TestCensusGateBindsExternalReadingToRunAttemptCommit/callout_closed_in_guarded_minute
--- FAIL: TestCensusGateBindsExternalReadingToRunAttemptCommit/callout_closed_in_guarded_minute (0.00s)
--- FAIL: TestCensusGateBindsExternalReadingToRunAttemptCommit/session_closed_during_job (0.00s)
--- FAIL: TestCensusGateBindsExternalReadingToRunAttemptCommit/static_closed_at_inclusive_cutoff (0.00s)
--- FAIL: TestCensusGateBindsExternalReadingToRunAttemptCommit/lookback_subtracts_collection_time (0.00s)
```

### 08-drop-users-static-only.patch: "let the gate match dropped users only against the static-user class, and the members session user passes, which fails the dropped-user assertion"

A dropped user now matches only when `connection.Class == "static-user"`. **Killed.**

hubrule, exit 1:
```
census_gate_hubruletest_test.go:55: Error: An error is expected but got nil.
    Test: TestCensusGateBindsExternalReadingToRunAttemptCommit/open_session_members
--- FAIL: TestCensusGateBindsExternalReadingToRunAttemptCommit/open_session_members (0.00s)
--- FAIL: TestCensusGateBindsExternalReadingToRunAttemptCommit/session_closed_during_job (0.00s)
census_gate_hubruletest_test.go:187 (parent run("update", "members")), child output:
        census_gate_hubruletest_test.go:144: Error: An error is expected but got nil.
    --- FAIL: TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs/members (0.14s)
```

### 09a-reading-in-outputs.patch: "let the gate put its reading in its outputs, which fails the state assertion"

`GateState` gains `reading`, which `acceptGate` fills with the accepted reading's JSON in both modes. **Killed.**

hubrule, exit 1:
```
automation_rpc_fixtures_test.go:50 (assertCensusState) via census_gate_hubruletest_test.go:51: Error: Should be false   Messages: output contains reading
    Test: TestCensusGateBindsExternalReadingToRunAttemptCommit/current_reading
census_gate_hubruletest_test.go:172, child: automation_rpc_fixtures_test.go:50 via census_gate_hubruletest_test.go:139: Error: Should be false   Messages: output contains reading
--- FAIL: TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs (0.32s)
census_gate_test.go:23: Error: elements differ   extra elements in list B   (served gate.Properties)
--- FAIL: TestCensusGateServesAnInputOnlyPayloadAndSecretLiveObject (0.03s)
```
The checkpoint form, `assertCensusCheckpoint`'s `require.NotContains(t, item.Outputs, "reading")` in `automation_test.go`, is not runnable here.

### Plan-listed state mutants: 09b-census-output-in-outputs.patch and 09c-kubeconfig-not-secret.patch

The plan's words for these: "Negative controls copy the reading into outputs, copy censusOutput into outputs, or erase secret marking; each must fail the state assertion."

09b: `GateState` gains `censusOutput`, copied from the input. **Killed.**

hubrule, exit 1:
```
automation_rpc_fixtures_test.go:50 via census_gate_hubruletest_test.go:51: Error: Should be false   Messages: output contains censusOutput
    Test: TestCensusGateBindsExternalReadingToRunAttemptCommit/current_reading
census_gate_test.go:23: Error: elements differ
--- FAIL: TestCensusGateServesAnInputOnlyPayloadAndSecretLiveObject (0.02s)
automation_rpc_fixtures_test.go:50 via census_gate_test.go:65: Error: Should be false   Messages: output contains censusOutput
--- FAIL: TestCensusGatePreviewsAndDiffReadNothing (0.00s)
```
09c: `CensusLive.Kubeconfig` loses `provider:"secret"`. **Killed.**

hubrule, exit 1:
```
census_gate_test.go:35: Error: Should be true      require.True(t, live.Properties["kubeconfig"].Secret)
--- FAIL: TestCensusGateServesAnInputOnlyPayloadAndSecretLiveObject (0.02s)
```
Only the served-schema assertion caught 09c.
`assertCensusState` in the RPC tests still passed under it (observed: `TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs` passed in this run).
[INFERENCE] The provider carries the caller's secret marking on the `kubeconfig` input over to the output, so state still looks secret without the schema tag.

### 10-exit-nonzero-on-no-reading.patch: "let the command exit non-zero on no reading, and the no-reading case exits 1, which fails the exit assertion"

`Command`'s `writeResult` returns 1 for a no-reading result. **Killed.**

census, exit 1:
```
command_test.go:45: Error: Should be zero, but was 1      require.Zero(t, Command(t.Context(), args, &stdout, &stderr))
    Test: TestCensusCommandRejectsMissingOrAmbientInputs/--kubeconfig   (and each other missing flag)
```
cli, exit 1:
```
census_test.go:91 via census_test.go:128: Error: Received unexpected error: exit status 1      require.NoError(t, command.Run(), ...)
    Messages: stdout {"schemaVersion":1,...,"reading":null,"reason":{"code":"invalid_input","message":"--kubeconfig is required and has no default"}}
--- FAIL: TestCensusCommandAlwaysReportsAReadingOrReason/missing_--kubeconfig (0.07s)
```

### Plan-listed: 11-no-reading-judged-clean.patch

The plan's words: "Negative controls bypass each provenance equality and return clean empty reading on a failure; each must turn a named refusal test red." (The bypasses are 04a–04c.)
In this mutant, `acceptGate` passes, as if on a clean reading, when the census gives no reading. **Killed.**

hubrule, exit 1:
```
census_gate_test.go:94: Error: An error is expected but got nil.      require.ErrorContains(t, err, code)
    Test: TestCensusGateRefusesEveryExternalNoReading/invalid_input   (and read_failed, running_census, job_failed, job_deadline, layout_unreadable, ...)
census_gate_hubruletest_test.go:187, child: census_gate_hubruletest_test.go:144: Error: An error is expected but got nil.
    --- FAIL: TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs/daemon (0.13s)
```

## Summary

| control | mutant(s) | result |
|---|---|---|
| fresh-read | 01 | killed (Diff `HasChanges` assertions); named engine assertion not runnable here |
| preview | 02 | killed (DryRun `NoError` assertions); named engine Job-count assertion not runnable here |
| given-preview | 03a, 03b | both killed |
| binding | 04a, 04b, 04c | all killed, each on its own row |
| missing-reading | 05 | killed |
| gate-hold | 06a, 06b | both killed |
| closed-connection | 07 | killed |
| dropped-user | 08 | killed |
| state | 09a (+ plan-listed 09b, 09c) | all killed |
| exit | 10 | killed (census and cli) |
| plan-listed no-reading-clean | 11 | killed |

I made 17 mutants: 17 were killed, none survived, and none was runnable only through the automation target.
`automation_test.go`, with tag `censusautomation` and target `//packages/envoy/infra/provider:provider_automation_test`, is not runnable here: it needs pulumi, the prebuilt plugins and the Docker-provider plugin.
Its engine-level assertions for 01, 02, 03a/03b, 05 and 09a are listed in `manifest.tsv` with their Bazel label, and have not been run.
No test is proposed, since none survived. `proposed-tests/` is empty.
