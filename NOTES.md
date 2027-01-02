# Working notes of the task small-texts

Scratch: scripts that make commits without a working copy, and the texts of the pull requests to come. Not for review, never merged.

To use them again: put these files into `$TMPDIR/st/`. `gitw.py` and `carry.py` read `up.out` (the heads of the six stacked branches), `fz.head` (the loop's branch on origin) and `lp.head` (the loop's newest head).

- `carry.py`, `push6.py`, `lp8.py`: change the six branches, push them, make the loop's next head.
- `rtq.sh`, `rt1.sh`: start one cluster run at a time. `loop.sh` is the loop, `wide.sh 1|2 <commit>` the wide suites, `q5.sh` the run of #23517.
- `pushl.sh`: a push with a small pack step. `mini.sh <commit> <parent on origin> <branch> [old head]`: a push from a small repository.
- `bq.py`: the text of #23517 with its results. `body3.md` to `body7.md`, `bodyP.md`: the texts of the pull requests to come.
- `m.bazel`: `packages/envoy/internal/dispatch/itemblocks/BUILD.bazel` after #22218 and #22224 are both in.

Order: #22218, then main into #22224, then `Places` (after #22611 too), then checks, references, excerpts, names, stored. The run at the top of the stack after the newest repair has not been made.

Runs: #23517 at 8da8e76e19: `20270102T115631Z-8da8e76e1999-2453`. #23517 at 7368aa9079: see `q5.run`.

## State at 13:53 UTC, 2 January 2027

- #22218 at 1a891fde38, #22224 at ea4dd16729, both approved. After #22218 lands: merge main into #22224 once (`m.bazel` is the resolved file), run `itemblocks_test`, `refs_test` and `//:gazelle_test`, push once, tell the architect.
- #23517 at 7368aa9079: run `20270102T124842Z-7368aa9079ca-6068`, Job `legion-rt-kwzkz`. Red and green parts and `docs` are in its text. Left: the four API packages and `pmdoc`, each `ok` line; its log is `gs://theorem-build-io/out/legion/<run>/pod.log` when it has ended. Then `python3 bq.py <head> <run> pass`, `legion gh pr edit 23517`, and the full head to the architect. reviewer-4 has the answers of its 20 forms.
- Heads of the six branches are in `up.out`; the loop's head is in `lp.head` and on origin. `fz.head` must be set to the loop's head on origin before the next `lp8.py`. The loop Job and `wide.sh 1|2` have not run at the top yet.
