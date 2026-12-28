# Last-copy sweep of /work (INFRA-9347, LastCopySweep)

Status: NOT DONE. The pod restarts at 08:15Z. Work stopped at 08:10Z. See "Resume" at the end.

Scope: the paths that DiskClean kept (`/work/infra9347/reports/disk-clean-0500.md`, "Large paths kept" and "Worktrees kept"). Scripts and raw outputs: `/work/infra9347/last-copy-sweep/` (`scripts/`, `out/`).

Review: same-family (Claude) review only is available. No review was run yet.

## Corrections to the brief

- Item 3 says "Eight orphaned trees in `/work/src/legion-wt`, and `infra-9347-scanner-codex`". The count is 7 in `/work/src/legion-wt` plus `infra-9347-scanner-codex`, so 8 in total (`out/` check of each `.git` file against its admin dir). Two more trees have the same fault: `/work/worktrees/legion/.agent-workspace-rm.search-cut-2a` (names the missing `worktrees/search-cut-2a`) and `/work/.tmp/search-cut.oaZZRgDC/interrupted-checkout` (names the missing `worktrees/infra9347-search-cut`). I added both to the orphan check.
- The Method line "only a modified TRACKED path, or a commit, can be a last copy; `??`/`!!` build output is not" is wrong for some legion worktrees. Untracked, not-ignored files there are new source files that go with tracked edits, for example `packages/test-fixtures/src/temporary-directories.test.ts` in `/work/worktrees/legion/infra9347-temp-cleanup` and `packages/test-fixtures/src/remove-trees-client.ts` in `infra9347-dispatch-io-shared`. Ignored (`!!`) files are build output.
- The mp trees are not ordinary worktrees. Their index has only 8 (mp-phases) and 6 (mp-gomax) entries, and the tree holds only those files. So `git status` reports about 43,000 `D ` lines for files that were never checked out. Only the ` M` lines are changes.

## Table

Sizes are `du -sB1` from 06:47Z to 06:51Z (`out/sizes.tsv`).

| Path | Size | Kind | Finding | Scratch branch and commit |
| --- | ---: | --- | --- | --- |
| `/work/.tmp/infra9347-mp-phases.wEPEMDV3` (`tree/`) | 1.56 GB | checkout (linked worktree, minimal index) | LAST COPY: 8 uncommitted tracked changes (106 insertions, 4 deletions; mp_phase timing logs in Dispatch start and tests). None of the 8 blobs is at origin/main or in the history of any live origin branch. HEAD `ec03d2d9` is in PR #14037 (merged 2026-12-26), so it is pushed. Parent dir: 35 authored text files (scripts, logs, PR body, test variants); 7 built binaries of 222.8 MB each are build output. | `scratch/infra-9347-lastcopy-mp-phases` at `d1d859adc77fca08c62c1473e2dfa785bfc2bc8c` (`e801a20f` = the 8 files on `ec03d2d9`; `d1d859ad` = the notes under `lastcopy/infra9347-mp-phases.wEPEMDV3/`) |
| `/work/.tmp/infra9347-mp-gomax.buPMvxjM` (`tree/`) | 0.22 GB | checkout (linked worktree, minimal index) | LAST COPY: 6 uncommitted tracked changes (202 insertions, 4 deletions; mp_phase and GOMAXPROCS logs). No blob on origin. HEAD `25042bf0` is in PR #14037, so it is pushed. Parent dir: 9 authored text files; 1 binary (222.8 MB) is build output. | `scratch/infra-9347-lastcopy-mp-gomax` at `e1b613b1f3b3078d3f19e5279f99ef51d7fd996c` (`a9f44323` = the 6 files on `25042bf0`; `e1b613b1` = the notes) |
| `/work/worktrees/legion/infra-9347-rm-removal` | 0.57 GB | checkout (linked worktree) | PUSHED ALREADY: HEAD `170d4aa6` is the head of PR #14659 (merged 2026-12-27T16:14:53Z per GitHub; refs/pull/14659/head = `170d4aa6`). Status: 0 tracked changes, 0 untracked, 0 ignored, stash empty. | none needed |
| `/work/src/legion-wt/ci-leg-retire` | 0.04 GB | orphan tree | UNKNOWN: content check running at 08:10Z (3,204 files to check, 3 ignored) | not yet |
| `/work/src/legion-wt/infra-9347-merge-13367` | 0.17 GB | orphan tree | UNKNOWN: content check running (15,794 files). Name-matching local branch `infra-9347-merge-13367` at `41f5f50e8b7`. | not yet |
| `/work/src/legion-wt/infra9347-full-margin-index` | 0.26 GB | orphan tree | UNKNOWN: content check running (22,836 files). Matching local branch `fix/infra-9347-full-margin-index` at `686d29cccf8`. | not yet |
| `/work/src/legion-wt/infra9347-telemetry-state-helpers` | 0.36 GB | orphan tree | UNKNOWN: content check running (29,835 files). Matching local branch `chore/infra-9347-telemetry-state-helpers` at `ef3503a3` (not in any live ref; pushed as scratch, see the commit list below). | not yet |
| `/work/src/legion-wt/repro9347-clickhouse-integration` | 0.32 GB | orphan tree | UNKNOWN: content check running (27,193 files) | not yet |
| `/work/src/legion-wt/rig-rpc-jq` | 0.14 GB | orphan tree | UNKNOWN: content check running (14,443 files). Matching local branch `fix/infra-9347-rig-rpc-jq` at `5c9291ee9d9`. | not yet |
| `/work/src/legion-wt/volume-memory-9347` | 0.13 GB | orphan tree | UNKNOWN: content check running (11,976 files). Matching local branch `fix/infra-9347-volume-memory` at `c538be202cb`. | not yet |
| `/work/worktrees/legion/infra-9347-scanner-codex` | 0.36 GB | orphan tree | UNKNOWN: content check running (30,524 files) | not yet |
| `/work/worktrees/legion/.agent-workspace-rm.search-cut-2a` | 0.10 GB | orphan tree | UNKNOWN: content check running (9,981 files) | not yet |
| `/work/.tmp/search-cut.oaZZRgDC/interrupted-checkout` | (in 0.30 GB parent) | orphan tree | UNKNOWN: content check running (6,966 files) | not yet |
| `/work/src/legion-wt/ci-memory-observability` | 0.48 GB | no git | UNKNOWN: content check running (39,122 files, no root `.gitignore`; origin/main's `.gitignore` used). Matching local branch `fix/infra-9347-ci-memory-observability` at `a23ebb31d34`. | not yet |
| `/work/.tmp/tmp.0U6JGA3aWX` | 2.80 GB | 1 nested checkout `tmpgaryiymq` | UNKNOWN for content. `tmpgaryiymq` has no commit and no remote; 13 index entries (`AD`: added, then deleted from disk) under `.dispatch/architecture/` and `packages/envoy/cmd/dispatch-modules/`, so a test fixture repo. The rest is Bazel output (`pmdoc-base-bazel` 1.1 GB, `pmdoc-base-bazel-fixed` 0.66 GB, `gazelle-head` 0.27 GB). The 13 index blobs are not yet compared with origin. | not yet |
| `/work/.tmp/cap-stack.X6LKC1GY` | 1.05 GB | 14 nested checkouts | UNKNOWN for content. All are rules_go copies with no remote: 7 trees on commit `3136a8b` "rules_go v0.65.0 after action-memory" (author `Patch generator <generator@example.invalid>`) with 8 staged or unstaged changes each, and 7 `regen-*` trees with 1,085 staged files and no commit. They are patch-application runs for `patches/rules_go-*.patch`. Not yet compared with the patch files on origin. | not yet |
| 14 smaller `/work/.tmp` dirs from DiskClean's list (`rev13379-0a4601dd.hEbWuL` 0.43 GB, `capmultirun.CocVsX` 0.40, `review-lastseq.iH5rRKPu` 0.35, `search-cut.oaZZRgDC` 0.30, `tester-13417.6eBC1NYI` 0.25, `cap-dispatch.HLROZbl7` 0.19, `rev13417-4595.HQ4sr40k` 0.14, `slotwait-rebase.1oXKjM` 0.13, `parallel-clock.HqVWQ9UD` 0.12, `cap-after-13417.*` 0.07 and 0.09, `capslot.QqxoSh` 0.08, `rev13379.74eQbl` 0.07, `bunrat2.8uJNdk` 0.05, `session/bun-test.TZFo8e` 0.03) | 2.8 GB together | nested checkouts | UNKNOWN for content. Census (`out/census-summary.txt`): every one is a rules_go copy, a probe fixture repo or a test workspace. None has a legion remote. Commit authors are test identities (`r <r@x>`, `x <x@x>`, `probe@example.invalid`, `fixture@example.invalid`, `legion-test@example.invalid`) or upstream rules_go (`fb591bc`). The probe repos hold copies of `bazel/casecap/bun_timeouts.py`; those copies are not yet compared with origin. | not yet |

### Commits that existed only in /work

`git rev-list` against every live origin branch (31,136 heads from `git ls-remote` at 06:50Z), then GitHub (`commits/<sha>` and `commits/<sha>/pulls` with an ancestor check against each PR head) for 120 commits: 82 are in a PR head, so they are durable. 27 are unknown to GitHub ("No commit found"). 11 exist on GitHub but are in no PR head and in no live ref (heads, train, carry, scratch). All 38 are tips of local branches in `/work/src/legion`, or HEADs of worktrees that share those commits. The control sha `0123…4567` answered "No commit found", as expected.

I pushed each one to `scratch/infra-9347-lastcopy-<local branch name>`, one push at a time, with a create-only lease. Each push is read back with `ls-remote`. Results: `out/absent-push-out.tsv` and `out/exists-push-out.tsv` (sha, ref, remote sha, status, source). These include:
- `be3d24b47ebb` (`fix/bun-case-timeout-guards`, #14668) and `c36210be953d` (`infra9347-13367-mainguard`, #13367). Main dropped both on purpose. The scratch copies only keep them.
- Commits of live workers: kind3 trees (`38636b73`, `210d1142`, `bcf734bd`, `e1517f78`, `61440da5`; Kind3Deletions) and `d9a4822d` (`chore/infra-9347-ratchet-ci-step`, the `ratchet-replace-step` tree; RatchetReplace). These are snapshots. The owners still push their own branches.

## Controls

Checkout detector (`scripts/check_checkout.py`), 07:50Z:

```
/work/worktrees/legion/kind3-mainref head fd07553dc0e7 tracked_changes= [] untracked= 0 tips= {'HEAD': 0}
/work/worktrees/legion/infra-9347-lastcopy head e1b613b1f3b3 tracked_changes= [' M README.md'] untracked= 0 tips= {'HEAD': 4}
```

The first line is a tree on origin, and the detector reports nothing. The second line is my workspace with one tracked file changed on purpose, and the detector reports that file. The change was reverted afterwards (0 changes). `HEAD: 4` is correct: the live tip list was read at 06:50Z, before I pushed those 4 commits.

Content detector (`scripts/blobcheck.py`; reads trees only, so it works in the blob:none clone), on the same run as the mp files:

```
CONTROL-main         README.md  6f7ca9ff  main 6f7ca9ff  MAIN
CONTROL-modified     README.md  5bb90317  main 6f7ca9ff  NOT_ON_REMOTE
CONTROL-live-branch  packages/envoy/internal/dispatch/api/search_as_of_reads_test.go  40bd0e1e  main 4434ac0f  ON_REMOTE  history 738d5718
```

The first version of this detector was blind. It used `cat-file --batch-check` with `%(objecttype)`, which reports a blob that is not downloaded as missing, and it reported `storetest.go` as ABSENT at origin/main. The third control (a live-branch blob that is not on main) catches that fault. The rewrite reads `ls-tree` and `log --raw`, and it passes all three controls.

GitHub checker: the fake sha answered ABSENT, and `170d4aa6` answered DURABLE via the PR #14659 head.

## INFRA-8489

The 4 open INFRA-8489 PRs (#14608, #14997, #14706, #8145) touch none of the 8 mp paths (`gh pr view --json files`; #8145 lists 100 files, which can be the API's cap). No live origin branch has any of the 14 mp blobs. I could not finish a search for the strings `mpChildPhase`/`mp_phase` in post-image blobs from 2026-12-25T15:00Z: it timed out fetching 325 blobs. The two mp scratch branches belong to the shared multiprocess start work. Tell INFRA-8489's owner (architect session `01a2547c-4724-713e-b7f6-a563414b33c6`) about `scratch/infra-9347-lastcopy-mp-phases` and `scratch/infra-9347-lastcopy-mp-gomax`.

## Also found (outside the brief's list; not checked, by Main's no-wide-scan order of 07:4xZ)

- Registered legion worktrees with uncommitted tracked edits, not yet compared with origin: `/work/worktrees/legion/infra9347-dispatch-io-shared` (7 ` M` + 3 untracked source files), `infra9347-dispatch-io161` (7 ` M` + 2), `infra9347-temp-cleanup` (4 ` M` + 2), `/work/src/legion/infra-9347-issue-slots` (1 ` M`, a `.patch` testdata file). `/work/src/legion-wt/infra9347-replay-ratchet-live` has an emptied index (44,189 `D `, 23,285 untracked), so its files must be compared with HEAD `d79b5b82`. `/work/src/legion-wt/legionagents-role-warning` has 53 untracked Go files. Deletion-only trees (nothing to save): `infra9347-tighten-after-replay`, `volume-memory-23f5c102`.
- More nested checkouts that the name-agnostic walk found in `/work/.tmp` beyond DiskClean's list (all test fixtures or harness copies by author and file names; content not compared): `Test*` dirs, `ci-leg-retire.pxL2KZ`, `graph-checks.1wHREBJurG`, `label-features-label-*`, `mergewindow-*`, `outside-case-patch.A9HOuXzK`, `probe.*`, `revprobe.*`, `ratchet-controls-60e1ztmi`, `ratchet-split-budget.reTIog`, `reach-v3.1sKpsJJ3`, `search-review.thSWfFgT`, `session/tmp*`, `session/bun-test.*`, `tmp.dFIQcplHTW`, `tmp.pdk1Ly8sQA`, `tmp7ldk7zhm`. Full list: `out/git-paths.tsv` (318 `.git` paths; 31 unreadable dirs, 29 of which vanished during the walk and 2 are sealed test dirs).
- `/work/infra9347` itself (briefs, reports, DiskClean's salvage tarballs) is in /work only.

## Resume (written 2026-12-28T08:01:16Z)

Branches pushed (sha read back from origin):
- `scratch/infra-9347-lastcopy-mp-phases` `d1d859adc77fca08c62c1473e2dfa785bfc2bc8c`
- `scratch/infra-9347-lastcopy-mp-gomax` `e1b613b1f3b3078d3f19e5279f99ef51d7fd996c`
- 38 commit scratch branches, all PUSHED and read back with `ls-remote` (27 in `/work/infra9347/last-copy-sweep/out/absent-push-out.tsv`, 11 in `out/exists-push-out.tsv`; columns: sha, ref, remote sha, status, source checkout and ref).
- `scratch/infra-9347-lastcopysweep-wip`: the scripts, this report and the small inputs, under `lastcopy/last-copy-sweep/` (first push `08e7dabc95027b6e81c5013d029c2e915466c06a`; see the wip line below for the latest).

Done: items 1 and 2; the 38 commits; the controls.

Exact next step: the orphan content check (items 3 and 4). Job `bg_5586` (`blobcheck.py out/live-tips.txt out/orphan2-in.tsv out/orphan2-out.tsv`) was still running and ends with the restart. Run it again one orphan at a time, as Main asked: filter `out/orphan2-in.tsv` by label (column 1) into one file per orphan, keep the 3 CONTROL rows in each, and run `blobcheck.py` on each. For each NOT_ON_REMOTE row whose path is on origin, or which is a new file of the tree: in the workspace `/work/worktrees/legion/infra-9347-lastcopy`, branch from the name-matching local branch listed in the table (or origin/main if none), copy the files, commit, and push to `scratch/infra-9347-lastcopy-<orphan>` right away. Then do item 5, one dir at a time: `scripts/nonlegion_input.py` limited to one dir's checkouts (filter `out/checkouts-all.jsonl` by path prefix) + `blobcheck.py`; for the rules_go copies, compare the added lines with every origin version of `patches/rules_go-*.patch` and `bazel/patches/rules_go-*.patch`.

Files needed: `/work/infra9347/last-copy-sweep/scripts/*.py`, `out/live-tips.txt` (live origin tips at 06:50Z; rebuild from `git ls-remote origin` if stale), `out/orphan2-in.tsv`, `out/controls.tsv`, `out/controls/`, `out/checkouts-all.jsonl`, `out/census-summary.txt`, `out/gh-commits.jsonl`, `out/main.gitignore`, `out/sizes.tsv`, `out/git-paths.tsv`.

Jobs running when this was written: `bg_5586` (all orphans, `out/orphan2-out.tsv`) and `bg_5758` (ci-leg-retire alone, `out/orphan-ci-leg-retire-out.tsv`); both local, both end with the restart. If either output file exists after the restart, check that it ends with the last input row before you use it. No hosted runs.

Workspace: `/work/worktrees/legion/infra-9347-lastcopy` (made with `agent-workspace`; remove with `agent-workspace rm legion infra-9347-lastcopy` when the sweep ends). Nothing was deleted.
