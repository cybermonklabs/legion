Verdict: APPROVE at cc6c4e6f31abfede2dbe00739279278d4668ed04

This approval is a source review of the merge from `main`. Independent acceptance at this commit is pending: the build-cluster run of the 74 `lastseqfault_*` targets at cc6c4e6f (seed, cached replay and one-input invalidation phases) has not returned, and this comment claims no result from it. No run at this commit has yet built the listener's hooked test binary; the cluster run does.

Scope: I reviewed how cc6c4e6f resolved the conflicts, what the merged tree changes compared with `main`, and what `main` changed in files the 74 targets use. The merge parents are 542b7483 (the commit I approved) and 39ea9d36 (`main`, where #13475 merged as the squash commit d49c115a). I did not repeat the review of 542b7483.

## What each side kept

- The patch from #13475 is the same on both sides. `git patch-id --stable` gives 3b0b631d for `git diff 3df16c01 b839b35c` (#13475's head) and for `git diff d49c115a^ d49c115a` (its squash commit on `main`). So the two conflicts are only where #13650 edited lines that #13475 added.
- `lastseqfault.go`: the merge takes #13650's lines in both conflict hunks. In `start()`, the four memory-store trials put their stores under `/dev/shm` only when `TEST_TMPDIR` is empty. `runOnce` reads the commit from `LASTSEQFAULT_HEAD` and runs no `git rev-parse`. #13475's `memoryStore` parameter and its 2 s wait that starts when the harness sees the held publish are unchanged. The package is the same as at 542b7483: `git diff 542b7483 cc6c4e6f -- packages/envoy/internal/lastseqfault` is empty. So are `lastseqfault.bzl`, `forced-order.sh`, `hooked_binaries.bzl` and the listener's three `lastseqfault_*_test.go` files.
- `scripts/README.md`: the merged paragraph keeps #13475's statements (the 2 s wait and when it starts, every copy's block file made unreadable and the harms checked after every copy recovers, `/dev/shm` outside Bazel). It keeps #13650's statements (stores under `TEST_TMPDIR`, declared runfiles, network blocked except loopback, an empty `head` on cacheable runs, the `--test_env=LASTSEQFAULT_HEAD=<commit>` run). The diff against `main` changes only lines 1125 to 1134, so `main`'s other edits of this file stay.
- `git diff 39ea9d36 cc6c4e6f` has the same 6 files as #13650's own diff (`b839b35c..542b7483`). The Go, shell and Starlark hunks are identical. Only the README differs, by the resolution above.
- No path is deleted compared with `main`. `git diff 39ea9d36 cc6c4e6f -- bazel .bazelrc .github patches` is empty, so no size, case-cap, timeout or deadline entry changes. The merge adds no test.
- The one test row this PR adds, `two runs that name no head` (approved at 542b7483), checks that `seenProblem` refuses report lines that name no commit. Its expected text selects that refusal among the table's refusals; the row fails when the behaviour goes. With the empty-head check removed from `seenProblem`, the test fails with `seenProblem answered <nil>`. With the check, it passes. So I do not count it as a test whose expected value copies the code.
- `git merge-tree --write-tree 1ea46dc5 cc6c4e6f` (current `main`) exits 0. The same command with 542b7483 exits 1, with conflicts in the two files.

## What `main` changed in files the 74 targets use

- `internal/testwait`: `Margin` now returns the lesser of 30 s and a quarter of `-test.timeout`. `forced-order.sh` gives each trial `-test.timeout=60s` (the `TEST_TIMEOUT` of a small target). So a wait now stops 15 s before go test's alarm, at 45 s and not at 30 s, and `CleanupShare()` gives each server's cleanup 5 s and not 10 s. The README's new timing sentence agrees. No lastseqfault trial file reads `Margin`.
- `internal/testnats`: mostly deleted doc comments; the cleanup code now calls `CleanupShare()`. `bazel/sh/defs.bzl`, `bazel/tools/defs.bzl` and `with-tools.sh`: doc text, new tool entries and one error message. None changes the targets' tags, size or cacheability.
- These files are inputs of the 74 targets. The exact-commit cluster run is the proof that the trials still pass, within the shorter cleanup share, and that Bazel reuses their results. It is pending.

## Checks I ran at cc6c4e6f

- In `packages/envoy`, `go test -count=1 ./internal/lastseqfault/...` (the build without `odatrace`): `asks` and `lastseqfault` pass. This runs no fault trial; the trials need the hooked build that the cluster job makes.
- The empty-head control above.

Ratchet: at cc6c4e6f31abfede2dbe00739279278d4668ed04 the size and case ratchets still refuse a new slow test: a planted `medium` target and a planted 61 s Go case each fail, and their clean controls pass.

- Size: I ran `check()` of this commit's `bazel/size_ratchet.py` without Bazel, with this commit's `.bazelrc`, `.github/workflows/ci.yaml` and `bazel/test-size-exceptions.tsv`. The rule graph holds the 74 targets as `lastseqfault.bzl` declares them with the case lists of `scripts/BUILD.bazel` (`sh_test`, size `small`, tags `block-network` and `merge-group-placement`); I got them by running `lastseqfault.bzl` with a stand-in for `with_tools_test` that records its arguments. With `LEGION_BASE_SHA=39ea9d3668e9c8d0b9e4feb621363d3bd65f56dc` and a base graph made the same way from `main`'s `lastseqfault.bzl`:
  - the 74 targets alone: 0 problems (clean control);
  - with `//packages/envoy/scripts:lastseqfault_planted_medium_test` (size `medium`) added: 1 problem, `//packages/envoy/scripts:lastseqfault_planted_medium_test: unlisted test budget (medium, moderate, -): set size = "small" and use timeout "short" (60 s maximum). See CONTRIBUTING.md.`;
  - with `lastseqfault_role_claim_transient_envoy_test` changed to `medium`: 1 problem, the same text for that label.
  - Without a base, the clean and planted runs give the same 0 and 1. Each run also gives 1,117 warnings: they are the rows of `bazel/test-size-exceptions.tsv` whose targets are not in this 74-target graph.
- Case: I built this commit's checker (`bazel/casecap/check.go`) and the `caprunner` of rules_go v0.65.0 with this commit's `patches/rules_go-case-cap.patch`. I ran this commit's `bazel/go/wrapper.sh` with `LEGION_CASE_CAPS=default` and `LEGION_GO_CASE_ADAPTER=caprunner` on a `go test -c` binary with two cases.
  - `-test.run '^TestPlantedSixtyOneSecondCase$'` (it sleeps 61 s): the Go test passed in 61.00 s, the wrapper exited 1, and the checker printed `//packages/envoy/scripts:planted_go_case_test: ["TestPlantedSixtyOneSecondCase"] took 61.0012952 s; cap 60 s (default)`.
  - `-test.run '^TestPlantedQuickCase$'` (clean control): the wrapper exited 0, with the record `{"case":"TestPlantedQuickCase","status":"pass","seconds":0.000205908}`.
  - This ran through `caprunner`. It did not run a Bazel `go_test`, which writes the same records from the test main that rules_go generates.
- The 74 fault targets are shell tests (`with_tools_test` runs `forced-order.sh`), not Go test targets, so the Go case wrapper does not limit their trials. Bazel's `small` timeout does: 60 s under `--config=ci` (`.bazelrc` line 30), and `forced-order.sh` sets go test's `-test.timeout` from it. The size control above shows that the checker refuses a change of one of them to `medium`.

## Deep review and structure audit

A deep review of this round approved with no blocking finding. It found one more README point, listed under smaller findings.

A structure audit of the merged diff against `main` reported four blocking items. The first three are in code I approved at 542b7483 that this merge does not change, and none lets a slow test, a missing trial or unstamped evidence through, so I count them as smaller:

- `lastseqfault.go:619` lets a run under Bazel write an explicit `LASTSEQFAULT_REPORT` with no commit. `seenProblem` refuses such lines as evidence ("names no head"), so no wrong evidence is accepted. Choosing the report file and its commit together in `Run` would make the rule visible in one place.
- `lastseqfault.go:167` reads `TEST_TMPDIR`, which `testnats` also reads to place server directories (`nats.go` line 654). This is my earlier note that the code finds Bazel by two variables; the author keeps it on purpose.
- `forced-order.sh:132` lets an operator's `--test_env=GO_TEST_TIMEOUT` set go test's alarm past the target's 60 s. No target sets it (the `GO_TEST_TIMEOUT=10m` targets run `forced-order-run.sh`), and Bazel still ends the test at 60 s.
- `asks_test.go:118` (its expected text copies the refusal message): this does not stand, for the reason in the test-row item above.

## Smaller findings (no new round)

- The PR body still says "Merge after #13475" and lists the cluster run at 542b7483 as pending. It does not name the merge or the evidence at this commit.
- At this commit only `lastseqfault.bzl` writes the tag `merge-group-placement`, and nothing reads it (`git grep merge-group-placement cc6c4e6f`). The README no longer says what it does. Remove the tag, or name what reads it.
- README line 1131 says the targets run "with the network blocked except for the sandbox's loopback". The `block-network` tag does that only under a sandbox that enforces it, such as `linux-sandbox`; Bazel's `processwrapper-sandbox`, which the earlier cluster run used, does not. Say where it holds, or drop the clause. The trials use only loopback, so no result changes.
- The first three structure items above.

CI, read once at 15:01Z: `ci` in progress; `merge-window` completed with "Not judged: the checks of #13650 at cc6c4e6" (it did not read the checks); `private-names` and `.github/dependabot.yml` passed.
