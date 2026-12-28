# Review of #13417 at 459594208370b26f5612a66b392cef2b341a69d7

Status: DONE. Decision: **APPROVE at 459594208370b26f5612a66b392cef2b341a69d7**, posted as a comment (below).
First version written 2026-12-25T15:11:01Z (clock read), when `git ls-remote origin` still showed the branch at 3d98dc47884e082c3a0cc88e78f343c02282830d. Commits: none. Posted comment text: `/work/.tmp/rev13417-4595.HQ4sr40k/comment.md`.

**Posted 2026-12-25T15:45:55Z (GitHub `created_at`):** https://github.com/cybermonklabs/legion/pull/13417#issuecomment-8070250003 (`Verdict: APPROVE at 459594208370b26f5612a66b392cef2b341a69d7`, with the Ratchet line). Before posting, at 15:41:30Z: `git ls-remote` gave the branch at 45959420 and main at 1ea46dc5. `git merge-tree --write-tree 1ea46dc5 45959420` exited 0 with tree `5b3d8509`; the old head 3d98dc47 exited 1, as a control. I read the published body (2,817 bytes): the earlier body findings are fixed. `ghx pr review --approve` was refused with `Can not approve your own pull request`, so I posted the verdict as a comment, as the earlier review did.

Pull request: https://github.com/cybermonklabs/legion/pull/13417, "fix(test): the Go case cap counts a parallel case's own work, not its wait for slots (INFRA-9347)". Prior approval at 3d98dc47: https://github.com/cybermonklabs/legion/pull/13417#issuecomment-8058827780.

## Scope of this round

- Range: the merge 3d98dc47..45959420 (`git show --remerge-diff 45959420`), what it can affect, and the open items of the prior approval (`--full-index` index lines; body). I read spec v1 and plan v48: #ratchet, #case-cap "What this does not stop", #tightening-pr, and the Go case clock text at lines 116–122. I read the guides `AGENTS.md`, `CONTRIBUTING.md` and `docs/testing/running-tests-with-bazel.md` at 39ea9d36. No pull request template exists at 39ea9d36: a case-insensitive search of all 43,053 paths found none, so no heading is required.
- No requirement, correctness, security or structure finding. The smaller findings are about the body text (below). The parent owns the body.

## Evidence (all at head 45959420 unless named)

1. **Remerge diff.** It changes one file, `patches/rules_go-case-cap.patch`. `git diff -U0 3d98dc47 45959420 -- patches/rules_go-case-cap.patch` changes exactly 8 `index` lines. Each new id is the 7-hex prefix of the old 40-hex id. `git diff 39ea9d36 45959420` touches 3 files. For `bazel/go/testdata/wrapped/case_cap_test.go` and `docs/testing/running-tests-with-bazel.md`, its hunks are identical to those of `git diff fd9344b1 3d98dc47`. Main's #13380 squash `dc0c42cd` has the same `patches/rules_go-case-cap.patch` and `bazel/go/testdata/case_cap_reexec_test.go` as `85f46fa5`.
2. **Independent regeneration.** Script: `/work/.tmp/rev13417-4595.HQ4sr40k/regen.sh`. Work tree: `/work/.tmp/rev13417-4595.HQ4sr40k/regen.LSegOU9L`.
   - The archive's sha256 `d4a6e93d…f0e5` equals the BCR `source.json` integrity `sha256-1KbpPcY5RBcrw7kVoRv6jXORyfH9wR1+Q3JPSXYX8OU=`.
   - `rules_go-action-memory.patch` is identical at fd9344b1, 3d98dc47 and 39ea9d36.
   - Three trees are the same, `69f8b959`: the tree from the head patch, the tree from the 3d98dc47 patch, and the `git merge-tree --merge-base=<fd9344b1 tree>` result of the 3d98dc47 and 39ea9d36 patched trees.
   - Plain `git diff` of that tree has sha256 `6f5996ed…7e47`. It is byte-identical to the head file and to the implementer's `parallel.patch` and `parallel.repeat.patch`.
   - Control: `git diff --full-index` of the same tree differs from the head file, and it equals the 3d98dc47 bytes.
   - GNU `patch -F0` gives the same tree.
   - The 12 patches after this one in `MODULE.bazel` (11 under `//patches`, plus `//bazel/patches:rules_go-test-binary.patch`) touch no file that this patch touches. In my GNU `-F0` chain, `rules_go-nogo-cgo-line-paths.patch` does not apply to `nogo_main.go`; that file is outside this patch, so the result does not depend on it.
   - All three main versions of the case-cap patch use 7-hex `index` lines: #12568 `d5d79825`, `b4d9d574` and #13380 `dc0c42cd`.
3. **Merge route.**
   - `git merge-tree --write-tree e34b3db9 45959420` exits 0 with tree `21b3786b24672a703e1f21e1e28b764683aed668`, the same as the parent's number.
   - Against main `1ea46dc5` (remote main when I read it), it exits 0 with tree `5b3d85096c74df2a79ebbc8145912c41ac094953`.
   - Control: 3d98dc47 against e34b3db9 exits 1 with a conflict in the patch.
   - Main fd9344b1..1ea46dc5 changes none of these: `.bazelrc`, `bazel/go/wrapper.sh`, `bazel/go/defs.bzl`, `bazel/casecap/check.go`, `bazel/casecap/graph.py`, `bazel/size_ratchet.py`, `bazel/check-inventory.sh`, `rules_go-action-memory.patch`, and the rules_go, patch and override lines of `MODULE.bazel`. `bazel/test-inventory.sh` gets one new untagged-path note.
4. **Native controls at head.** Script: `/work/.tmp/rev13417-4595.HQ4sr40k/controls.sh`. It uses the real `bazel/go/wrapper.sh` of the head checkout, a `caprunner` built from the patched tree, the head's `bazel/casecap/check.go`, and the probe `/work/infra9347/reviews/rev13417-3d98dc47/q/queue_test.go`.

   | Variant | Scenario | Record | Wrapper exit | Expected |
   | --- | --- | --- | --- | --- |
   | head | 4×50 ms leaves beside 4×1 s neighbours, `-parallel 2`, cap 1 s | 0.159571016 s | 0 | 0 |
   | plant | same | 2.106924293 s, `["TestCase"] took 2.106924293 s; cap 1 s` | 1 | 1 |
   | head | same, neighbours doing no work (`BUSY` unset) | 0.100958919 s | 0 | 0 |
   | head | 2×31 s leaves, `-parallel 1`, default cap | 62.068256564 s, `["TestCase"] took 62.068256564 s; cap 60 s (default)` | 1 | 1 |

   Each run's record ends with `{"complete":true}` and has a passing `TestCase` row. The script prints UNKNOWN when it does not find exactly one record. Run directories under `/work/.tmp/rev13417-4595.HQ4sr40k/`: `run-head-busy.a67paWJW`, `run-plant-busy.qCtsGxzQ`, `run-head-idle.XDHnsv8Y`, `run-head-own62.mxBUJcdh`.
   - What the plant does: `total` returns `beforePause + now.Sub(start)`. `start` is reset at the case's own `CONT`, so the plant still leaves out the top-level pause, but it charges the subtests' slot waits after the case resumes.
   - The 62 s case runs on the intact converter. It is a planted slow test, not a planted fault.
5. **Converter unit tests.** `go test -count=1 -v ./go/tools/bzltestutil` passes on the head (`unit-head.log`: `ok`). With the plant it fails 15 of the 22 rows of `TestCaseClockParallelSubtests` (`unit-plant.log`). For example: `TestOne took 72 s (over 60 s cap: true); want 2.06 s (over cap: false)`.
6. **Size ratchet plant.** Directory: `/work/.tmp/rev13417-4595.HQ4sr40k/sizeplant.qjFsGihl`. It holds the head's `size_ratchet.py`, `size_ratchet_test.py`, `bazel_patterns.py` and `change-base.sh`, plus `/work/infra9347/reviews/rev13417-3d98dc47/planted_size_test.py`. All 41 tests pass. This is the test harness's synthetic rule graph, not a live `bazel query`:
   - `//bazel/go:case_cap_reexec_test` as declared (`small`) passes.
   - Declared `medium`, it fails with `//bazel/go:case_cap_reexec_test: unlisted test budget (medium, moderate, -)`.
   - An exception row for it fails with `exception added after the change base`.
   - Blind control: `planted_size_blind_test.py` expects that refusal for the `small` declaration, and it fails with `AssertionError: 0 != 1`.
7. **Tests the change adds.** Rule: blocking if the expected value copies what the implementation declares. The merge adds and changes no test. The PR's tests are unchanged since 3d98dc47: in the patch, `TestCaseClockParallelSubtests`, `TestCaseClockUnlocatedCleanup` and 3 rows of `TestCaseClockRequiresRunnerCompletion`, plus the fixture `bazel/go/testdata/wrapped/case_cap_test.go`. Their expected charges follow by hand from each row's frame times or, for `TestCaseClockUnlocatedCleanup`, its spans:
   - "own work overlaps": [0.01, 60.01] ∪ [10.01, 70.01] = 70 s.
   - "idle again between children": 1 s + 1 s = 2 s.
   - "cleanup after last child": RUN at 0 to PASS at 62 s = 62 s.
   - `TestCaseClockUnlocatedCleanup`: spans of 34 + 1 + 34 s, plus a 34 s cleanup budget that fits in 51 s of gaps, give 103 s.
   - Values such as 2.06 s add a 0.06 s bound on the parent's own body: Go's printed `0.00s`, its 10 ms resolution, and the 50 ms latency allowance.
   No finding.
8. **Rows, caps, comments.** `git diff 39ea9d36 45959420` touches no exception list, no `bazel/casecap/` file, and no size, timeout or deadline. The merge adds no source line.
9. **Structure audit** (`thermonuclear-code-quality`). The first run, Structure13417, ended on `PostgresError: client_login_timeout` with no report. The second, CapStackUpdate.Review13417.Structure13417b, returned `Verdict: APPROVE at 45959420` with no finding. It found that framing cleanup stays in the generated test entry point, that the clock does not read the framing flag or decide the cap, and that the merge adds no dependency between them.
10. **Deep review** (`thermonuclear-deep-review`). Two runs, DeepReview13417 and DeepReview13417b, ended on session-store errors (`PostgresError: client_login_timeout` and `idle-in-transaction timeout`) with no report. The third, CapStackUpdate.Review13417.DeepReview13417c, returned `Verdict: APPROVE at 45959420` with no finding. It found:
    - The hunks of `generate_test_main.go`, both `BUILD.bazel` files, `caprunner/main.go` and `wrap.go` are byte-identical to main's.
    - A three-way merge of the applied fd9344b1, main and head patches has 0 conflicts, and its tree equals the head tree. Control: with `EndCaseFraming` removed from a copy, the merge conflicts.
    - `git apply -R --check` passes for all 8 files, and each 7-hex id names the right blob. The patch has no binary hunk.
    - Main's moves only remove case rows or rename them at the same cap, remove one size row, and raise the `pipeline_test.go` floor. All are tightenings.
    - It did not read Bazel's patch reader source. [INFERENCE] Main has applied 7-hex `index` lines from this file in every build since #12568.
    - It did not check `MODULE.bazel.lock`. I checked: at the head, `git grep rules_go-case-cap` names only `MODULE.bazel`.
11. **Fresh read of this verdict** (CapStackUpdate.Review13417.VerdictFreshRead13417, `fresh-reader`): "Keep the code approval". I made its corrections in this report and in the comment: the idle run's neighbours, what the plant charges, the unit-test receipt, the 12 later patches, the merge-tree base named instead of "current main", the 105 count and the eternal deadlines. Its strongest alternative was to hold approval for a timing control near the cap under contention. I do not hold for it, for the reason under "Planted-control semantics".

## Planted-control semantics in the implementer's evidence

- **The 1 s-cap plant, refused at 2.104 s, is sound.** The plant charges the subtests' slot waits behind the 1 s neighbours. Its refusal shows that the busy fixture can fail, and the head's pass shows the fix. I reproduced it at 2.107 s.
- **The 62.030 s own-work refusal is sound.** It is a planted slow test on the intact converter, so it shows that the union clock still charges real work. I reproduced it at 62.068 s.
- **The "clean" 0.081 s is not sound evidence for this head.** It comes from `/work/.tmp/cap-stack.X6LKC1GY/native.fifbJMgr` (log 14:12:53Z): `{"case":"TestCase","status":"pass","seconds":0.080756946}`. In `queue_test.go` each of the 4 leaves calls `t.Parallel()` and then sleeps 50 ms. With 2 slots, at most two sleeps can run at once, so their union is at least 0.100 s. The clock therefore charged less than the work done.
  - `casecap.go` stamps a frame when it processes it (`now: time.Now`). A delay in reading frames can therefore make an observed interval shorter. [INFERENCE] That is a possible cause. The run did not measure read delay or machine load.
  - The implementer's report gives 0.081 s for #13417. The 0.161 s it reports comes from the #13379 stack.
  - Exact-head numbers to cite: this review, 0.160 s (`run-head-busy.a67paWJW`). The independent tester (per the fresh reader) reports 0.129 s.
  - Smaller: under load the clock can undercount by about the frame-read delay. Here that was at least 19 ms. No run shows a case over 60 s passing. Main's clock stamps frames the same way. Plan v48 (#case-cap) makes each cap "a safety bound that no normal run reaches, never a speed gate", so a few tens of milliseconds at the boundary do not change what the ratchet refuses. I ask for no code change.

## Body (current `body-13417.md`, 2,883 bytes, 14:42:49Z, identical to the live GitHub body except for one trailing blank line)

I first read an earlier version without the diff: 2.5 KB, which cited the earlier review for the native controls. The parent then said the 873/303 attribution was corrected to the plan's baseline, and that the published seed has 971/115 in those categories. The findings below are on the current text.

- **What failed:** clear. INFRA-7828 reported a cap failure in `TestLaunchProfileTracksActualRuns` although the Go tests passed. INFRA-7799 traced it to parallel subtests waiting after their parent returned. The body gives no measured number. Suggested addition, from plan v48: "CI run [51563922934](https://github.com/cybermonklabs/legion/actions/runs/51563922934) charged the repository-cache sweep 60.559 s although its subtests took about 0.05 s."
- **What changed:** clear. The clock charges the union of work intervals. A fallback applies when no frame marks the end of the parent's body. The patch is regenerated with #13380.
- **Observation that supports it:** the native numbers under Verification. Replace 0.081 s (see above).

Smaller findings (body text; none blocks the verdict):

1. **"Not proven" leaves out the longer bounds.** The body says: "The test plan's baseline counts 873 targets with a 300 s bound and 303 with a 900 s bound." The attribution is now right. But the same baseline (plan v48 line 88, main `7c0c3c94`) also counts 37 large/long targets at 900 s and 189 eternal targets at up to 4,200 s. So a reader takes 900 s as the worst case.
   - At main `1ea46dc5`, which has the same list as this head, `bazel/test-size-exceptions.tsv` has 1,040 moderate rows (300 s), 32 long rows (900 s; 18 of them have deadlines of 480–840 s) and 34 eternal rows (4,200 s in CI). Of the eternal rows, 31 have an 1,800 s deadline, one 1,500 s and one 3,600 s; one has no deadline.
   - Suggested sentence: "Only the whole-target timeout bounds that work: 60 s for a new small target, and the target's deadline or CI timeout for a listed one. At main `1ea46dc5`, `bazel/test-size-exceptions.tsv` lists 1,040 targets with a 300 s timeout, 32 with 900 s and 34 with 4,200 s, and deadlines lower many of these."
   - The published seed (#12499, `cd2f05b5`), across all sizes: 973 moderate, 153 long, 78 eternal. The parent's 971/115 counts medium only. Both agree.
2. **"105 Python graph, seed, Bun timeout and size-ratchet tests"** is 105 executions, not 105 tests. The implementer's command, `python3 -m unittest casecap.graph_test casecap.seed_test casecap.bun_timeouts_test size_ratchet_test planted_size_test`, runs `size_ratchet_test`'s 38 tests twice, because `planted_size_test` subclasses `SizeRatchetTest`. The four modules collect 64 tests (`graph_test` 10, `seed_test` 3, `bun_timeouts_test` 13, `size_ratchet_test` 38), and the plant adds 3, so 67 distinct tests ran. Say "67 tests, including 3 planted size controls", or give the command. The pull request changes none of these files.
3. **Undefined terms:**
   - "frame": a line that Go's test runner writes, such as `=== RUN` or `--- PASS`.
   - "Go test slot": a `-test.parallel` slot.
   - "parent's body" and "top-level body".
   - "unpaused interval".
   - "the planted parallel-clock fault": say what it does, which is to charge the subtests' slot waits after the case resumes.
   - "the framing flag".
   - "completion footer".
4. **Change bullet 3 is an instruction** ("Regenerate …"). Write what changed instead: "`patches/rules_go-case-cap.patch` is generated again with plain `git diff` from sources that hold this clock and #13380's framing …". "Its output format" is unclear next to a patch whose `index` lines changed. Say "the case record format", or cut it.
5. **"Two independent runs generated identical patch bytes"** should name what ran: the regeneration from the merged sources with plain `git diff`. The link "The previous review records the original controls" is optional. It points to a record that holds them.

## Prior approval's open items

- `--full-index`: fixed (evidence 2).
- Body: the "as on main" sentence is now the "Not proven" paragraph (see smaller finding 1). The #13380 description is replaced.

## Ready-to-post comment (`/work/.tmp/rev13417-4595.HQ4sr40k/comment.md`)

Post it only after the remote head is 459594208370b26f5612a66b392cef2b341a69d7. At that time, re-read the live body and re-run the merge-tree against the then-current main.

Ratchet line: `Ratchet: at 459594208370b26f5612a66b392cef2b341a69d7 the size and case ratchets still refuse a new slow test: a planted case whose two parallel subtests each do 31 s of their own work (`-test.parallel 1`) records 62.068 s through this head's `bazel/go/wrapper.sh`, the patched converter and the case checker, and fails the default 60 s cap with `["TestCase"] took 62.068256564 s; cap 60 s (default)`.`

## What I did not run

- No Bazel, no CodeGraph, no CI read, no cluster trial.
- I did not run the #13380 re-exec controls (frame-unset, frame-end) again. The applied source is identical to 3d98dc47 (tree `69f8b959`), where the prior review ran them. The implementer's runs `native.RawxByK7` and `native.fCoqay3c` (`no framed package PASS`), `native.uYKDG4Ww` and `native.m08i2TUi` (`unfinished Go cases: TestHelperSharesTheRunsOutput`) and `native.6sT9p0wY` (three rows and `{"complete":true}`) support the body's claim.
- I ran no Python test except `size_ratchet_test` with the plants (41).
- I did not run `go vet`, `gofmt` or `-race` again on the identical tree.

## Written outside my private scratch

Only this report, `/work/.tmp/cap-stack.X6LKC1GY/reviewer-13417.md`, and the GitHub comment above. Scratch: `/work/.tmp/rev13417-4595.HQ4sr40k/`, left in place. No repository write. GitHub: only `ghx pr view` and API reads, one refused `ghx pr review --approve`, and the one verdict comment. No contact with the train or the proxy.
