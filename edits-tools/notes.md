# Notes of the edits tasks (scratch, never merged)

Put these files back with `git archive origin/infra-8402/edits-tools edits-tools | tar x -C "$TMPDIR"`.

- `small.sh <tip> <branch> <old head or "new"> <base>...` pushes from a small repository. Each base must be the head of a branch on origin now. A merge whose second parent is no such head fails with `unable to read`.
- `push-step.sh <worktree> <script> <base>` puts the files of a worktree with the lines of a script on `infra-8402/suggestion-loop`. The Job that `loop.sh` starts (`launch2.sh <head> loop.sh <log> 10800`) runs each new head there. `step.sh` is the script for the decisions, `path-step.sh` the one for `edits-path`.
- `launch2.sh` starts a `--sh` Job and tries again only where no Job started.
- `rows/*.jq` make the recorded rows of the decisions, `take-rows.pl <log> <answers.jsonl>` takes the `@@recorded` rows of a log back.
- `page-accept.ts.txt` is the browser test that accepts "31. May" for "30. May"; it goes at the end of `packages/dispatch/e2e/margin.e2e.ts`, label `//packages/dispatch:e2e_full_shard_1074`.
- No limits on git's pack windows: `core.packedGitWindowSize=1m` made each command take minutes here.
