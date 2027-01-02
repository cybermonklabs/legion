# Notes of the edits tasks (scratch, never merged)

Put these files back with `git archive origin/infra-8402/edits-tools edits-tools | tar x -C "$TMPDIR"`.

- `small.sh <tip> <branch> <old head or "new"> <base>...` pushes from a small repository. Each base must be the head of a branch on origin now. A merge whose second parent is no such head fails with `unable to read`.
- `push-step.sh <worktree> <script> <base>` puts the files of a worktree with the lines of a script on `infra-8402/suggestion-loop`. The Job that `loop.sh` starts (`launch2.sh <head> loop.sh <log> 10800`) runs each new head there. `step.sh` is the script for the decisions, `path-step.sh` the one for `edits-path`.
- `launch2.sh` starts a `--sh` Job and tries again only where no Job started.
- `rows/*.jq` make the recorded rows of the decisions, `take-rows.pl <log> <answers.jsonl>` takes the `@@recorded` rows of a log back.
- `page-accept.ts.txt` is the browser test that accepts "31. May" for "30. May"; it goes at the end of `packages/dispatch/e2e/margin.e2e.ts`, label `//packages/dispatch:e2e_full_shard_1074`.
- No limits on git's pack windows: `core.packedGitWindowSize=1m` made each command take minutes here.

## State at 13:17 UTC, 2027-01-02

- The page, with today's Go rules (`e2e_full_shard_1074` at `3f39fbb72a`): accepting "31. May" for "30. May" in "Due 30. May at noon." stores `Due&#32;\n\n31. May\n\n&#32;at noon.`, and the page shows a numbered list that starts at 31. The fault of INFRA-10605 is real there. Still to do: the same with a server that has V8 and `DISPATCH_EDITOR_CODE=on`, on the branch that holds both `edits-path` and `edits-suggestion`.
- The spacing of a list item's blocks is INFRA-10563's (`quoted-list-spacing.ts`, pull request #23184, implementer-7 there). Until it lands, `step3.sh` lays their file over ours and runs the comparison both ways (`alone` and `joined`).
- `items-check.sh <checkout>` writes 12 shapes of list item and says which ones do not read back.
- `join-rows.pl <mine> <theirs> <changed by theirs>` joins two sides of `answers.jsonl` in a merge.
- `blockcut.OfEdit` stands on `infra-8402/uploads-real` (`490a2b5c90`); implementer-6 explains it in their message of 13:09.
- `v8-tests.sh` runs list 3 with the editor's code in V8, with plain `go test` and no change that merges: it gives every service without a codec the editor's code, and counts the answers for each test. Set `V8_PACKAGE` (such as `internal/dispatch/docs`) and `V8_TESTS` (names joined by `|`). `list3.tsv` holds the package, the label, the test and the way of each row.
- `path-step.sh` runs in the loop of `infra-8402/path-loop` (`path-loop.sh`), `step3.sh` in the loop of `infra-8402/suggestion-loop`.
- `small.sh` failed for a merge with three bases (the remote hung up). Plain `git push` is the way for a merge.
