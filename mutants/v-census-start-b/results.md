# v-census-start, part B: Servers, Gated and Credentials negative controls

Tree: `$M/tree` at `b4c246ab615819600b5c66a0a0b1f39a15b66c95`.
Each patch was cut against that commit's files (`git show b4c246ab…:<path>`), not against `$M/tree`, which carries other agents' mutants while they run.
Every run went through `$M/run-mutant.sh` (module `packages/envoy/infra`, package `./census`, no environment words: none of these tests reads a database).
Mutant 01 ran alone; mutants 02–16 and the second baseline ran in one fair-lock batch (`$M/fair-lock.sh $W/batch.sh a`), 17–22 and the follow-up runs in a second (`batch.sh b`); `W=$M/v-census-start-b`.

The command for both baselines and every mutant, with `R` the regex below:

```
$M/run-mutant.sh <patch|-> packages/envoy/infra -- ./census -run "$R"        # baselines add -v
R='^(TestStartJudgesEveryDeclaredServerAndGatedPod|TestCensusBuildRequiresTheExactTeardownMember|TestCensusEvaluatorMatchesOnlyAuthorizedKindsAndUsers|TestCensusEvaluatorUsesTheFullMonotonicWindow|TestCensusCompletenessPrecedesOldRowFiltering|TestStartMeasuresGuardThroughJobEndedBeforeLogRead|TestCensusMintsForEachReadWithoutChangingApplyIdentity|TestCensusCredentialConstructorsRequireExplicitInputs|TestCensusCommandRejectsMissingOrAmbientInputs)$'
```

The Bazel label that holds these tests is `//packages/envoy/infra/census:census_test`.
No control in this part needs pulumi, helm or docker, so every mutant ran here.

## Baseline

`$M/run-mutant.sh - packages/envoy/infra -- ./census -run "$R" -v`, run before the first mutant (`logs/baseline.log`, 21:13, through `run-all.sh`) and again at the head of batch A (`logs/baseline2.log`, 22:26), after a fair-lock job copied the workspace's `internal/censusfixture/fixture.go`, `census/command.go` and two `cmd/envoy-infra` files into the tree (their only change for these tests: `Env()` clears `NO_PROXY`, and `command.go` moves the usage text into `Usage`; the four files these mutants patch, and the seven test files `R` selects from, are byte-equal in the workspace and the commit).
Both: exit 0, 9 top-level tests and 69 `--- PASS` lines, no FAIL.

```
--- PASS: TestStartJudgesEveryDeclaredServerAndGatedPod (0.38s)
--- PASS: TestCensusMintsForEachReadWithoutChangingApplyIdentity (0.14s)
ok  	github.com/sjawhar/envoy/infra/census	0.731s
run-mutant: patch=- status=0
```

## Servers

### 01-ignore-reload-and-start.patch — KILLED
Control: "ignore config_load_time and start (reload)". `evaluate.go` drops the check that the server's `start` and `configLoadTime` lie before `now - lookback - 1m`.
Command: `$M/run-mutant.sh $W/01-ignore-reload-and-start.patch packages/envoy/infra -- ./census -run "$R"`; exit 1.

```
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/recent_start (0.02s)
        start_test.go:440: 
            	Error:      	Not equal: 
            	            	expected: "server_recent_change"
            	            	actual  : "closed_window"
```

The kill rests on the reason code: with the start check gone, the `recent_start` fixture (start 11:59:30, closed window still `since` 10:00) is refused by the closed-window rule instead, so it still gives no reading but under the wrong reason.
`recent_reload` did not fail: it changes only `varzAfter.configLoadTime`, which the before/after identity check refuses first (see probe 22).

### 02-check-only-servers-present.patch — SURVIVED
Control: "check only the servers present (reload)". `start.go` drops `len(observed) != len(declared)`, so a declared server missing from the output is not refused by the inventory.
Command: `$M/run-mutant.sh $W/02-check-only-servers-present.patch packages/envoy/infra -- ./census -run "$R"`; exit 0.

```
ok  	github.com/sjawhar/envoy/infra/census	1.055s
run-mutant: patch=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/v-census-start-b/02-check-only-servers-present.patch status=0
```

Why it lives: every fixture declares one server (`replicas: 1`, ordinal 2), so the one "missing server" case leaves the output empty, and `evaluateServers` refuses an empty server list with the same `server_missing` code.
No test declares two servers and omits one.
Proposed test: `proposed-tests/start_test.go.snippet`, subtest `two declared servers` (see "Survivors").

### 03-withhold-health-within-minute.patch — KILLED
Control: "withhold a server's answer within the minute from a census that asks only for it (health)". `start.go` returns no `Health` with a `server_recent_change` refusal.
Command: `… $W/03-withhold-health-within-minute.patch …`; exit 1.

```
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/changed_server (0.02s)
        start_test.go:442: 
            	Error:      	Should be true
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/recent_start (0.02s)
        start_test.go:442: 
            	Error:      	Should be true
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/recent_reload (0.02s)
        start_test.go:442: 
            	Error:      	Should be true
```

`start_test.go:442` is `require.True(t, result.Health["hub-2"].OK)`.

### 04-ignore-closed-window.patch — KILLED
Control: "ignore the closed window (lame-duck)". `evaluate.go` judges only open connections of a dropped kind or user (`matched && connection.State == "open"`), so a closed one inside the guarded window passes.
Command: `… $W/04-ignore-closed-window.patch …`; exit 1.

```
    --- FAIL: TestCensusEvaluatorMatchesOnlyAuthorizedKindsAndUsers/actual_kind_closed (0.00s)
        evaluator_test.go:42: 
            	Error:      	Expected value not to be nil.
    (also members_session_closed, listed_static_closed, literal_static_closed at evaluator_test.go:42)
    --- FAIL: TestCensusEvaluatorUsesTheFullMonotonicWindow/2026-12-23T12:00:00Z (0.00s)
        reading_test.go:116: 
            	Error:      	Expected value not to be nil.
--- FAIL: TestStartMeasuresGuardThroughJobEndedBeforeLogRead (0.02s)
    windows_test.go:85: 
        	Error:      	Expected value not to be nil.
```

No test builds the Verification's lame-duck case itself (two servers, clients moved to the one already read); the mutant dies on the single-server closed-connection assertions, which hold the same rule.

### 05-build-by-version-alone.patch — KILLED
Control: "judge builds by version alone (build)". `evaluate.go` passes a build when any mark of its version names `fix-closed-client-teardown`, whatever the commit.
Command: `… $W/05-build-by-version-alone.patch …`; exit 1.

```
    --- FAIL: TestCensusBuildRequiresTheExactTeardownMember/wrong_commit (0.00s)
        codec_bound_test.go:70: 
            	Error:      	Expected value not to be nil.
    --- FAIL: TestCensusBuildRequiresTheExactTeardownMember/missing_commit (0.00s)
        codec_bound_test.go:70: 
            	Error:      	Expected value not to be nil.
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/stock_build (0.03s)
        start_test.go:440: 
            	Error:      	Expected nil, but got: &census.Reading{…
    (also wrong_commit at start_test.go:440 and gated_answering_stock at start_test.go:504)
```

### 06-build-through-passes.patch — KILLED
Control: "judge builds through Passes (build)". `evaluate.go` calls `rule.Passes(build)` in place of `rule.Carries(build, "fix-closed-client-teardown")`.
Command: `… $W/06-build-through-passes.patch …`; exit 1.

```
    --- FAIL: TestCensusBuildRequiresTheExactTeardownMember/minimum (0.00s)
        codec_bound_test.go:70: 
            	Error:      	Expected value not to be nil.
    --- FAIL: TestCensusBuildRequiresTheExactTeardownMember/patched_without_mark (0.00s)
        codec_bound_test.go:70: 
            	Error:      	Expected value not to be nil.
    (also different_member and higher_release at codec_bound_test.go:70)
```

### 07-build-skips-gated-servers.patch — KILLED
Control: "judge builds ... only over the servers gated does not name (build)". `evaluateServers` takes the own-hold `gated` list and skips the build check for a server it names.
Command: `… $W/07-build-skips-gated-servers.patch …`; exit 1.

```
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/gated_answering_stock (0.02s)
        start_test.go:504: 
            	Error:      	Expected nil, but got: &census.Reading{…
```

`start_test.go:504` is `noReading(t, result, "server_build")`, whose first check (`require.Nil(t, result.Reading)`, start_test.go:83) fails.

## Gated

### 08-count-gated-servers.patch — KILLED
Control: "count the servers gated names". `start.go` drops the exemption, so a gated server with a silent `varz` is counted as missing.
Command: `… $W/08-count-gated-servers.patch …`; exit 1.

```
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/gated_plain (0.02s)
        start_test.go:501: 
            	Error:      	Expected value not to be nil.
```

### 09-leave-out-answering-gated-server.patch — KILLED
Control: "leave out a listed server whose varz answers". `start.go` exempts a server that `gated` names under the caller's hold even when its `varz` answers.
Command: `… $W/09-leave-out-answering-gated-server.patch …`; exit 1.

```
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/gated_answering_stock (0.02s)
        start_test.go:504: 
            	Error:      	Expected nil, but got: &census.Reading{…
```

### 10-trust-silent-varz-without-sign.patch — KILLED
Control: "trust a silent varz without the pod's gate sign". `start.go` exempts a silent gated server without `stableGate`.
Command: `… $W/10-trust-silent-varz-without-sign.patch …`; exit 1.

```
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/gated_sidecar (0.02s)
        start_test.go:506: 
            	Error:      	Expected nil, but got: &census.Reading{…
    (also gated_crash_loop, gated_passed, gated_uid_changes, gated_init_restarts, gated_nats_restarts at start_test.go:506)
```

`start_test.go:506` is `require.Nil(t, result.Reading)`.

### 11-read-gate-sign-once.patch — SURVIVED
Control: "read the sign once". `stableGate` checks the sign (plain `start-gate` running, `nats` waiting with `PodInitializing`) on the first list's pod only; it still compares UID and restart counts across the two lists, and both lists are still made.
Command: `… $W/11-read-gate-sign-once.patch …`; exit 0.

```
ok  	github.com/sjawhar/envoy/infra/census	0.564s
run-mutant: patch=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/v-census-start-b/11-read-gate-sign-once.patch status=0
```

Why it lives: the Verification names "a pod that shows the sign at the first list and has passed its gate by the second", but the `gated passed` variant sets the passed gate at both lists, and every variant that changes between the lists changes the UID or a restart count, which the mutant still compares.
Proposed test: `proposed-tests/start_test.go.snippet`, subtest `gated pod passed its gate by the second list`.

### 12-read-only-two-states.patch — KILLED
Control: "read only the two states, so the sidecar-form gate with a crash-looping nats is left out". `stableGate` keeps only `start-gate` running and `nats` waiting: no plain-form check and no `PodInitializing` reason.
Command: `… $W/12-read-only-two-states.patch …`; exit 1.

```
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/gated_sidecar (0.02s)
        start_test.go:506: 
            	Error:      	Expected nil, but got: &census.Reading{…
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/gated_crash_loop (0.01s)
        start_test.go:506: 
            	Error:      	Expected nil, but got: &census.Reading{…
```

### 13-ignore-restart-counts.patch — KILLED
Control: "compare only the states and the reason, so a start-gate restart between the lists is missed". `stableGate` returns true without comparing the `start-gate` and `nats` restart counts.
Command: `… $W/13-ignore-restart-counts.patch …`; exit 1.

```
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/gated_init_restarts (0.02s)
        start_test.go:506: 
            	Error:      	Expected nil, but got: &census.Reading{…
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/gated_nats_restarts (0.02s)
        start_test.go:506: 
            	Error:      	Expected nil, but got: &census.Reading{…
```

### 14-honour-gated-under-other-hold.patch — KILLED
Control: "honour a gated entry under another hold id (gated)". `start.go` drops `layout.Hold == req.HoldID` from the pod list and from the exemption, so a caller with any hold id honours `gated`.
Command: `… $W/14-honour-gated-under-other-hold.patch …`; exit 1.

```
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/gated_foreign_hold (0.02s)
        start_test.go:506: 
            	Error:      	Expected nil, but got: &census.Reading{…
```

## Credentials

### 15-credential-from-environment.patch — KILLED
Control: "read a credential from the environment". `credential.go`: an empty credential counts as valid when `GOOGLE_APPLICATION_CREDENTIALS` is set, and `mint` reads that file when the credential names none.
Command: `… $W/15-credential-from-environment.patch …`; exit 1.

```
    --- FAIL: TestCensusMintsForEachReadWithoutChangingApplyIdentity/explicit_credentials_required (0.01s)
        credential_test.go:69: 
            	Error:      	Not equal: 
            	            	expected: "invalid_input"
            	            	actual  : "token_mint"
```

The kill rests on the reason code: the mutant passed the input check and reached the mint (`token_mint`, not `invalid_input`), and still ended with no reading; that the fixture's IAM refused the empty service account is [INFERENCE] from `censusfixture.serveIAM`, since the test prints only the code.

### 16-mint-without-email.patch — KILLED
Control: "mint without the email claim". `credential.go` sends `"includeEmail": false` to `generateIdToken`.
Command: `… $W/16-mint-without-email.patch …`; exit 1.

```
    --- FAIL: TestCensusMintsForEachReadWithoutChangingApplyIdentity/operator=false (0.02s)
        credential_test.go:48: 
            	Error:      	Expected value not to be nil.
```

Every `newStartWorld` test uses the applier's form, so the whole `TestStartJudgesEveryDeclaredServerAndGatedPod` table fails too (`actual: "token_mint"`).

### 17-mint-once-per-step.patch — KILLED
Control: "mint one token for each step in place of each read, so the census 40 minutes after the first fails". `hold.go` keeps the first token minted for a credential in a package map and presents it at every later read.
Command: `… $W/17-mint-once-per-step.patch …`; exit 1.

```
    --- FAIL: TestCensusMintsForEachReadWithoutChangingApplyIdentity/operator=false (0.04s)
        credential_test.go:50: 
            	Error:      	Not equal: 
            	            	expected: 4
            	            	actual  : 1
    --- FAIL: TestCensusMintsForEachReadWithoutChangingApplyIdentity/operator=true (0.05s)
        credential_test.go:50: 
            	Error:      	Not equal: 
            	            	expected: 4
            	            	actual  : 1
```

It dies on the mint count, before the 40-minute census.
The 40-minute census would not have caught it [INFERENCE from the fixture, not a run]: the fixture stamps its tokens' `exp` from the wall clock (`time.Now().Add(time.Hour)` in `censusfixture.jwt` and in the test's TokenRequest hook), while the starter judges them on the injected clock at 2026-12-23T12:00Z, so on the day these ran (about 23:00 UTC, 2026-12-23) a cached token still looks hours from expiry 40 injected minutes later.

### 18-operator-token-600s.patch — KILLED
Control: "mint the operator's token for 600 seconds". `credential.go` asks the TokenRequest for `expirationSeconds: 600`.
Command: `… $W/18-operator-token-600s.patch …`; exit 1.

```
    --- FAIL: TestCensusMintsForEachReadWithoutChangingApplyIdentity/operator=true (0.01s)
        credential_test.go:36: 
            	Error:      	Not equal: 
            	            	expected: int(3600)
            	            	actual  : int64(600)
        credential_test.go:48: 
            	Error:      	Expected value not to be nil.
```

### 19-operator-presents-google-id-token.patch — KILLED
Control: "present the operator's Google ID token to the route". `credential.go` takes the applier's branch for the operator's form too (`if true` in place of `if !credential.operator`), so it mints a Google ID token for the operator's Google service account and presents that, with no TokenRequest.
Command: `… $W/19-operator-presents-google-id-token.patch …`; exit 1.

```
    --- FAIL: TestCensusMintsForEachReadWithoutChangingApplyIdentity/operator=true (0.03s)
        credential_test.go:53: 
            	Error:      	Not equal: 
            	            	expected: 4
            	            	actual  : 0
```

It dies on the count of TokenRequests the test's hook served (`requests`), not on the route: the fixture's `/v1/nats-hold` admits any `Bearer eyJ…` token, so the Verification's "which the fixture route's operator entry accepts" is held by that count alone.

### 20-hold-id-picks-reader.patch — KILLED
Control: "let the hold id pick the reader". `hold.go` mints with the operator's form when the request has a hold id and the applier's form when it has none, whatever credential the caller gave.
Command: `… $W/20-hold-id-picks-reader.patch …`; exit 1.

```
    --- FAIL: TestCensusMintsForEachReadWithoutChangingApplyIdentity/operator=false (0.03s)
        credential_test.go:48: 
            	Error:      	Expected value not to be nil.
    --- FAIL: TestCensusMintsForEachReadWithoutChangingApplyIdentity/operator=true (0.03s)
        credential_test.go:53: 
            	Error:      	Not equal: 
            	            	expected: 4
            	            	actual  : 2
```

The gated rows of `TestStartJudgesEveryDeclaredServerAndGatedPod`, which carry hold id `own` with the applier's credential, fail too (`start_test.go:501`, `:512`).

### 21-accept-token-within-30m.patch — KILLED
Control: "accept a token that expires within 30 minutes (credential)". `hold.go` refuses only an already expired token (`<= 0` in place of `< 30*time.Minute`).
Command: `… $W/21-accept-token-within-30m.patch …`; exit 1.

```
    --- FAIL: TestCensusMintsForEachReadWithoutChangingApplyIdentity/initial_token_29m0s (0.01s)
        credential_test.go:107: 
            	Error:      	Expected nil, but got: &census.Reading{…
```

## Probe beside the reload control

### 22-probe-ignore-reload-alone.patch — SURVIVED (not a named control)
Mutant 01 removes the start and reload checks together, as its control says, and dies only through the closed-window side effect of the `recent_start` fixture.
This probe removes only the `configLoadTime` half (`if !start.Before(cutoff)`), to see whether any test holds "No reading within a minute of a fixture reload ... judged on that server's `now`" on its own.
Command: `… $W/22-probe-ignore-reload-alone.patch …`; exit 0.

```
ok  	github.com/sjawhar/envoy/infra/census	0.703s
run-mutant: patch=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants/v-census-start-b/22-probe-ignore-reload-alone.patch status=0
```

Why it lives: `recent_reload` sets only `varzAfter.configLoadTime`, so the before/after identity check refuses it; no case has a server that reloaded inside the minute before the first `varz` and kept that time through both reads.
Proposed test: `proposed-tests/start_test.go.snippet`, subtest `reloaded before collection`.

## Survivors against the whole census_test package

Each survivor was run again against every test in `./census` (the whole `//packages/envoy/infra/census:census_test` target): `$M/run-mutant.sh <patch|-> packages/envoy/infra -- ./census -run '^Test' -v`.

| run | exit | `--- PASS` | `--- FAIL` | `--- SKIP` | last line |
| --- | --- | --- | --- | --- | --- |
| baseline (`logs/full-baseline.log`) | 0 | 205 | 0 | 0 | `ok  github.com/sjawhar/envoy/infra/census 5.908s` |
| 02 (`logs/full-02.log`) | 0 | 205 | 0 | 0 | `ok  github.com/sjawhar/envoy/infra/census 6.418s` |
| 11 (`logs/full-11.log`) | 0 | 205 | 0 | 0 | `ok  github.com/sjawhar/envoy/infra/census 5.431s` |
| 22 (`logs/full-22.log`) | 0 | 205 | 0 | 0 | `ok  github.com/sjawhar/envoy/infra/census 5.919s` |

Not run for the survivors: `//packages/envoy/infra/cmd/envoy-infra:envoy-infra_test` (`TestCensusCommandAlwaysReportsAReadingOrReason`) and `//packages/envoy/infra/census/integration:integration_test`.
Both drive the built CLI, which takes no hold id, against `censusfixture`'s StatefulSet of one server with `start` and `configLoadTime` two hours old, so none of the three changed branches can decide their outcome [INFERENCE from the fixture and `command.go`, not a run].

## Survivors and the proposed tests

`proposed-tests/start_test.go.snippet` holds three `t.Run` blocks to append inside `TestStartJudgesEveryDeclaredServerAndGatedPod` in `packages/envoy/infra/census/start_test.go`, after the subtest `no hold never lists hub pods`; they use only that file's helpers and imports.

| survivor | added subtest | assertion it adds |
| --- | --- | --- |
| 02 check only the servers present | `two declared servers/1 present` (with `2 present` as the passing pair) | a StatefulSet of two (`hub-2`, `hub-3`) whose census holds only `hub-2` gives `server_missing`; with both present it gives a reading of two servers |
| 11 read the sign once | `gated pod passed its gate by the second list` | own hold, `gated: hub-2`, silent `varz`; the first pod list shows the gate's sign, the second shows `start-gate` terminated and `nats` running, same UID and restart counts: `server_missing`, two pod lists |
| 22 (probe) reload before collection | `reloaded before collection` | both `varz` reads carry `configLoadTime` 11:59:30 against `now` 12:00:00: `server_recent_change`, and `Health["hub-2"].OK` still set |

The snippet was checked through the runner with `proposed-tests/verify-start_test.patch` (the snippet placed there) alone and combined with each survivor (`proposed-tests/verify-NN.patch` = `NN-*.patch` + that patch):
`$M/run-mutant.sh <patch> packages/envoy/infra -- ./census -run '^TestStartJudgesEveryDeclaredServerAndGatedPod$' -v`.

```
verify-baseline (unmutated tree + snippet): exit 0
    --- PASS: TestStartJudgesEveryDeclaredServerAndGatedPod/two_declared_servers (0.04s)
        --- PASS: TestStartJudgesEveryDeclaredServerAndGatedPod/two_declared_servers/2_present (0.02s)
        --- PASS: TestStartJudgesEveryDeclaredServerAndGatedPod/two_declared_servers/1_present (0.02s)
    --- PASS: TestStartJudgesEveryDeclaredServerAndGatedPod/gated_pod_passed_its_gate_by_the_second_list (0.01s)
    --- PASS: TestStartJudgesEveryDeclaredServerAndGatedPod/reloaded_before_collection (0.02s)
ok  	github.com/sjawhar/envoy/infra/census	0.670s

verify-02: exit 1
    start_test.go:544: 
        	Error:      	Expected nil, but got: &census.Reading{…
        --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/two_declared_servers/1_present (0.02s)

verify-11: exit 1
    start_test.go:576: 
        	Error:      	Expected nil, but got: &census.Reading{StartedAt:"2026-12-23T11:59:58Z", FinishedAt:"2026-12-23T12:00:00Z", GuardLookbackNanos:"0", Servers:[]census.ServerReading{}}
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/gated_pod_passed_its_gate_by_the_second_list (0.02s)

verify-22: exit 1
    start_test.go:586: 
        	Error:      	Expected nil, but got: &census.Reading{…
    --- FAIL: TestStartJudgesEveryDeclaredServerAndGatedPod/reloaded_before_collection (0.02s)
```

Lines 544, 576 and 586 of the patched `start_test.go` are the `noReading(...)` call of each added subtest.

## Count

21 mutants for the 21 named alternatives (Servers 7, Gated 7, Credentials 7), plus one probe (22).
Killed 19; survived 2 named (02, 11) and the probe (22); not runnable here 0.
