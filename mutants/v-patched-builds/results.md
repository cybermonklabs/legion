# v-patched-builds: negative-control mutants

Snapshot: `$M/tree` at commit `b4c246ab615819600b5c66a0a0b1f39a15b66c95` (`$M/tree-commit`); `M=/legion/scratch/tmp/infra-9626-implement-qYCFyZWP/mutants`.
Every run went through `$M/run-mutant.sh`, which runs `go test -p 1 -count=1` with `GOMAXPROCS=2` in the module directory.
Each run's whole output is in `$M/v-patched-builds/logs/<name>.log`.
The check's `run` names `bazel test --config=ci`; BRIEF.md allows only the runner here, so every result below is `go test`, not Bazel.
Scripts that made the runs: `baselines.sh` (B1 to B4), `mutants.sh` (01 only; it was stopped when the runner moved to fair-lock tickets), and `$M/v-callout-timeout/batch.sh` (02 to 07, under one fair-lock ticket). `mkpatch.sh` wrote each patch from `work/NN/` against the snapshot commit's blob.

Bazel labels of these tests: `//packages/envoy/natsversion:natsversion_test` (untagged) and `//packages/envoy/natsversion:natsversion_hubruletest_test` (`go_tagged_test` with `tag = "hubruletest"`, which runs only the tests of the files constrained `//go:build hubruletest`, here `hubrule_testbuild_test.go`).
Neither target sets `ENVOY_TEST_HUB_RULE`: each test that needs it sets it on a child copy of its own test binary (`hubRuleOfAChild` in `hubbuild_test.go`).

## #11358's natsversion tests at the snapshot

#11358's head is `b6e4b7a1f0ad360ee5fa66d6722f8fe867dabe5e` (branch `legion/INFRA-7052.loadlastseq`); the snapshot commit's parents are main `73fe6e2f65`, `cc5ebbd0df` and `b6e4b7a1f0`.
Compared with `git show <commit>:<path>`:

| test file at #11358's head | at the snapshot |
| --- | --- |
| `hubbuild_test.go` | byte-identical |
| `hubrule_untagged_test.go` | byte-identical |
| `hubrule_testbuild_test.go` | identical, plus one appended test, `TestATestBuildCopiesMarkedMembers`; #11358's two tests are unchanged |
| `natsversion_test.go`, `natsversion_connected_test.go` | byte-identical to main `73fe6e2f65`. #11358 did not change them (`git diff 0b42e195 b6e4b7a1` is empty for both, `0b42e195` being #11358's merge base); they differ from #11358's head only by main's own later commits |
| `parallel_rule_test.go` | absent: main's `32c9046f59` (#8271) deleted it with `packages/envoy/testparallel`, which it imports |

## Baselines

B1, `./natsversion` whole, untagged (the `natsversion_test` build):

```
$M/run-mutant.sh - packages/envoy -- ./natsversion -run '^Test' -v
```
All 12 top-level tests PASS (`logs/B1-untagged-whole.log`), among them each #11358 test: `TestAHubRuleOrdersVersionsBySemver`, `TestAHubRuleRefusesWithErrHubNotFixedOrErrHubUnread`, `TestAHeldServiceIsCheckedAheadOfTheMinimum`, `TestARuleNoReleaseMayCarryIsInvalid`, `TestABuildWithoutTheTestTagKeepsItsCompiledHubRule`, and main's `TestConnectedRefusal*`, `TestRefusal*`, `TestParseReadsCompleteServerVersions`.
```
ok  	github.com/sjawhar/envoy/natsversion	0.221s
run-mutant: patch=- status=0
```

B2, `./natsversion` whole with `-tags hubruletest`, as assigned:

```
$M/run-mutant.sh - packages/envoy -- -tags hubruletest ./natsversion -run '^Test' -v
```
Every test passes except `TestABuildWithoutTheTestTagKeepsItsCompiledHubRule` (`logs/B2-tagged-whole.log`):
```
    hubrule_untagged_test.go:21: a child with ENVOY_TEST_HUB_RULE set ran with the hub rule "{\"Minimum\":\"\",\"Patched\":[{\"Version\":\"2.15.4-envoy.1\",\"GitCommit\":\"abc1234\"}],\"Marks\":null,...,\"Hold\":[\"catch-up\",\"fan-out\"]}" (<nil>), want the compiled {"Minimum":"","Patched":null,"Marks":null,"Refused":null,"General":false,"Hold":null}: ...
--- FAIL: TestABuildWithoutTheTestTagKeepsItsCompiledHubRule (0.01s)
FAIL	github.com/sjawhar/envoy/natsversion	0.234s
run-mutant: patch=- status=1
```
That failure is the test's design, not a regression: its file is byte-identical to #11358's, and its doc comment says it "runs in natsversion_test's untagged build alone", since `natsversion_hubruletest_test` runs only the tests of the files tagged `hubruletest`.
A tagged build takes `ENVOY_TEST_HUB_RULE`, which is what this test proves an untagged build does not.

B3, the tests `natsversion_hubruletest_test` runs (the `//go:build hubruletest` file's three tests), with the tag:

```
$M/run-mutant.sh - packages/envoy -- -tags hubruletest ./natsversion -run '^(TestATestBuildTakesTheHubRuleItsEnvironmentNames|TestATestBuildStopsOnAHubRuleItCannotRead|TestATestBuildCopiesMarkedMembers)$' -v
```
```
--- PASS: TestATestBuildTakesTheHubRuleItsEnvironmentNames (0.02s)
--- PASS: TestATestBuildCopiesMarkedMembers (0.02s)
--- PASS: TestATestBuildStopsOnAHubRuleItCannotRead (0.08s)
ok  	github.com/sjawhar/envoy/natsversion	0.118s
run-mutant: patch=- status=0
```

B4, the plan's named test alone, the command of mutants 01 to 06:

```
$M/run-mutant.sh - packages/envoy -- ./natsversion -run '^TestHubRuleCarriesOnlyMarkedPatchedBuilds$'
```
```
ok  	github.com/sjawhar/envoy/natsversion	0.014s
run-mutant: patch=- status=0
```

## Mutants

Seven patches for the five controls: the Invalid control ("an unlisted build, an empty name or a duplicate one") is three patches, one refusal each.
Each patch compiles; each run below ends in a test failure, never a build error.

| patch | control | result |
| --- | --- | --- |
| 01-carries-version-only | mark | killed |
| 02-carries-from-minimum | release | killed |
| 03-carries-no-commit | commit | killed |
| 04-invalid-accepts-unlisted-mark | invalid (unlisted build) | killed |
| 05-invalid-accepts-empty-member | invalid (empty name) | killed |
| 06-invalid-accepts-duplicate-member | invalid (duplicate name) | killed |
| 07-current-hub-rule-drops-marks | copy | killed by the hubruletest build only |

### 01-carries-version-only: let Carries read the version alone (mark)

`Carries` becomes `return slices.ContainsFunc(r.Patched, func(p HubBuild) bool { return p.Version == build.Version })`.
```
$M/run-mutant.sh $M/v-patched-builds/01-carries-version-only.patch packages/envoy -- ./natsversion -run '^TestHubRuleCarriesOnlyMarkedPatchedBuilds$'
```
Exit status 1 (`logs/01-carries-version-only.log`). The mark assertion is the `unmarked listed build` row (a listed build with no mark):
```
    --- FAIL: TestHubRuleCarriesOnlyMarkedPatchedBuilds/unmarked_listed_build (0.00s)
        hubbuild_members_test.go:34: Carries({Version:2.15.4-envoy.1 GitCommit:abc1234}, "fix-closed-client-teardown") = true, want false
    --- FAIL: TestHubRuleCarriesOnlyMarkedPatchedBuilds/another_member (0.00s)
        hubbuild_members_test.go:34: Carries({Version:2.15.4-envoy.1 GitCommit:abc1234}, "fix-closed-client-teardown") = true, want false
```
The rows `missing_commit`, `wrong_commit`, `another_build's_mark` and `empty_member` fail too, each with the same `= true, want false` line.

### 02-carries-from-minimum: let Carries pass a build from Minimum on (release)

`Carries` first answers `true` when `r.Minimum != "" && r.Passes(build)`.
```
$M/run-mutant.sh $M/v-patched-builds/02-carries-from-minimum.patch packages/envoy -- ./natsversion -run '^TestHubRuleCarriesOnlyMarkedPatchedBuilds$'
```
Exit status 1 (`logs/02-carries-from-minimum.log`):
```
    --- FAIL: TestHubRuleCarriesOnlyMarkedPatchedBuilds/minimum (0.00s)
        hubbuild_members_test.go:34: Carries({Version:2.15.5 GitCommit:123abcd}, "fix-closed-client-teardown") = true, want false
    --- FAIL: TestHubRuleCarriesOnlyMarkedPatchedBuilds/higher_upstream_release (0.00s)
        hubbuild_members_test.go:34: Carries({Version:3.0.0 GitCommit:123abcd}, "fix-closed-client-teardown") = true, want false
```

### 03-carries-no-commit: let Carries accept a build that names no commit (commit)

`build.GitCommit == "" ||` is removed from `Carries`' first refusal.
```
$M/run-mutant.sh $M/v-patched-builds/03-carries-no-commit.patch packages/envoy -- ./natsversion -run '^TestHubRuleCarriesOnlyMarkedPatchedBuilds$'
```
Exit status 1 (`logs/03-carries-no-commit.log`):
```
    --- FAIL: TestHubRuleCarriesOnlyMarkedPatchedBuilds/missing_commit (0.00s)
        hubbuild_members_test.go:34: Carries({Version:2.15.4-envoy.1 GitCommit:}, "fix-closed-client-teardown") = true, want false
```

### 04, 05, 06: let Invalid accept a mark of an unlisted build, an empty name or a duplicate one (invalid)

Each patch removes one of `Invalid`'s mark refusals: 04 the unlisted-build check, 05 the empty-member check, 06 the duplicate-member check (06 also renames the loop index `j` to `_`, which the removed check alone used, so the package compiles).
```
$M/run-mutant.sh $M/v-patched-builds/<patch> packages/envoy -- ./natsversion -run '^TestHubRuleCarriesOnlyMarkedPatchedBuilds$'
```
Each exits with status 1 (`logs/04-invalid-accepts-unlisted-mark.log`, `logs/05-invalid-accepts-empty-member.log`, `logs/06-invalid-accepts-duplicate-member.log`), each on its own row alone:
```
    --- FAIL: TestHubRuleCarriesOnlyMarkedPatchedBuilds/invalid/unlisted_build (0.00s)
        hubbuild_members_test.go:53: Invalid() = <nil>, want invalid true
```
```
    --- FAIL: TestHubRuleCarriesOnlyMarkedPatchedBuilds/invalid/empty_member (0.00s)
        hubbuild_members_test.go:53: Invalid() = <nil>, want invalid true
```
```
    --- FAIL: TestHubRuleCarriesOnlyMarkedPatchedBuilds/invalid/duplicate_member (0.00s)
        hubbuild_members_test.go:53: Invalid() = <nil>, want invalid true
```

### 07-current-hub-rule-drops-marks: let CurrentHubRule drop the marks (copy)

`CurrentHubRule` returns `hubRule.clone()` with `Marks` set to nil.
```
$M/run-mutant.sh $M/v-patched-builds/07-current-hub-rule-drops-marks.patch packages/envoy -- -tags hubruletest ./natsversion -run '^(TestATestBuildTakesTheHubRuleItsEnvironmentNames|TestATestBuildStopsOnAHubRuleItCannotRead|TestATestBuildCopiesMarkedMembers)$' -v
```
Exit status 1 (`logs/07-current-hub-rule-drops-marks.log`). The child, built with `hubruletest` and started with `ENVOY_TEST_HUB_RULE` naming the marked build, logs that it took the rule, prints it without its mark, and fails; the parent then fails:
```
    hubrule_testbuild_test.go:73: the marked test rule failed: exit status 1
        2026/12/23 22:36:46 WARN natsversion: test build, hub rule from ENVOY_TEST_HUB_RULE rule="{\"Patched\":[{\"Version\":\"2.15.4-envoy.1\",\"GitCommit\":\"abc1234\"}],\"Marks\":[{\"Build\":{\"Version\":\"2.15.4-envoy.1\",\"GitCommit\":\"abc1234\"},\"Members\":[\"fix-closed-client-teardown\"]}]}"
        HUBRULE {"Minimum":"","Patched":[{"Version":"2.15.4-envoy.1","GitCommit":"abc1234"}],"Marks":null,"Refused":null,"General":false,"Hold":null}
            hubrule_testbuild_test.go:63: the test build did not decode its member mark
        --- FAIL: TestATestBuildCopiesMarkedMembers (0.00s)
--- FAIL: TestATestBuildCopiesMarkedMembers (0.04s)
```
The same patch under the untagged command passes (`logs/07-current-hub-rule-drops-marks-untagged.log`: `ok  github.com/sjawhar/envoy/natsversion 0.011s`, status 0).
That is expected: the compiled rule marks no build, so the untagged `CurrentHubRule().Carries(...)` row is false with or without the marks.
Only `//packages/envoy/natsversion:natsversion_hubruletest_test` holds the copy assertion.

## Count

7 mutants made for 5 controls; 7 killed, 0 survived, 0 not runnable here.
No proposed tests: no mutant survived.
