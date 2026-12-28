# Task: LastCopySweep (INFRA-9347)

Read `/work/infra9347/briefs/implement-now.txt` first and follow it. Then read this task.

## Goal
The pod is to move, and `/work` is NOT kept. Before that, no work of ours may exist only in `/work`. DiskClean (report `/work/infra9347/reports/disk-clean-0500.md`, section on kept paths) kept these paths because they may hold the last copy of work. Find out for each one whether it does. Where it does, put that work on a remote.

## Paths (as named in the report; confirm each exists)
1. `/work/.tmp/infra9347-mp-phases.wEPEMDV3` and `/work/.tmp/infra9347-mp-gomax.buPMvxjM`: uncommitted changes in `tree/`, HEAD on no remote. This is the shared multiprocess start work. INFRA-8489 took the files at 21:50Z on 2026-12-27 (architect session `01a2547c-4724-713e-b7f6-a563414b33c6`). Compare with INFRA-8489's open branches and PRs on `cybermonklabs/legion` (search by `INFRA-8489` and by the changed file paths).
2. Worktree `infra-9347-rm-removal`: HEAD is only under `refs/remotes/review/` (a local ref, no configured remote).
3. Eight orphaned trees in `/work/src/legion-wt`, and `infra-9347-scanner-codex`: their git admin directory is gone.
4. `ci-memory-observability`: no `.git`.
5. Nested git checkouts in `/work/.tmp/tmp.0U6JGA3aWX` (2.8 GB) and `/work/.tmp/cap-stack.X6LKC1GY` (1.05 GB), and the about 14 smaller `/work/.tmp` dirs the report lists as not checked.

## Method
- Size and list every entry first, name-agnostic. Print UNKNOWN for anything you cannot read; never print "clean" for a set you did not enumerate.
- `.git` may be a file (linked worktree), a directory, or empty. Test it as a path.
- For each checkout: `git status --porcelain --ignored` (only a modified TRACKED path, or a commit, can be a last copy; `??`/`!!` build output is not), stash list, and whether HEAD and each local branch tip is in `origin` after `git fetch` (`git branch -r --contains`).
- For a tree with no usable git: take the file list and content hashes, and compare each source file with the same path at `origin/main` and at the nearest matching remote branch. Report files that match no remote blob.
- Control: run your detector on one tree you know is pushed (expect nothing) and on a copy where you changed one tracked file (expect that file). Show both.

## Change
- For each change found nowhere on a remote: commit it on a scratch branch named `scratch/infra-9347-lastcopy-<slug>` in a fresh workspace made with `agent-workspace` (never `git clone`, never `/tmp`), and push it to `origin`. Do not open a PR. Do not delete anything.
- If a change belongs to another issue's open work (for example INFRA-8489), still push the scratch branch, and name the issue in the report so I can tell its owner.

## Acceptance
DONE with a table: path, size, kind (checkout / orphan tree / no git), finding (pushed already / last copy / build output only / UNKNOWN + why), scratch branch and commit if pushed. Plus the control output. Report file: `/work/infra9347/reports/last-copy-sweep.md`.

## Limits
- Delete nothing. Do not touch `/work/.wif-cutover.*` or `/work/.omp-sessions`.
- No Bazel. Disk stop line: 16 GiB free on `/work`.
- Bash blocks `grep`, `rg`, `cat`, `find`, `head`, `tail` and redirection: use the read/grep/glob tools or Python (`python3 -I`).
- Same-family (Claude) review only is available; say so.
