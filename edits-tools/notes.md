# Notes of the edits tasks (scratch, never merged)

Put these files back with `git archive origin/infra-8402/edits-tools edits-tools | tar x -C "$TMPDIR"`.

- `small.sh <tip> <branch> <old head or "new"> <base>...` pushes from a small repository. Each base must be the head of a branch on origin now. A merge whose second parent is no such head fails with `unable to read`.
- `launch2.sh` starts a `--sh` Job and tries again only where no Job started.
- `rows/*.jq` make the recorded rows of the decisions, `take-rows.pl <log> <answers.jsonl>` takes the `@@recorded` rows of a log back.
- `page-accept.ts.txt` is the browser test that accepts "31. May" for "30. May"; it goes at the end of `packages/dispatch/e2e/margin.e2e.ts`, label `//packages/dispatch:e2e_full_shard_1074`.
- No limits on git's pack windows: `core.packedGitWindowSize=1m` made each command take minutes here.

## Facts

- The page, with today's Go rules (`e2e_full_shard_1074` at `3f39fbb72a`): accepting "31. May" for "30. May" in "Due 30. May at noon." stores `Due&#32;\n\n31. May\n\n&#32;at noon.`, and the page shows a numbered list that starts at 31. The fault of INFRA-10605 is real there. Still to do: the same with a server that has V8 and `DISPATCH_EDITOR_CODE=on`, on the branch that holds both `edits-path` and `edits-suggestion`.
- The spacing of a list item's blocks is INFRA-10563's (`quoted-list-spacing.ts`, pull request #23184, implementer-7 there). Until it lands, `step3.sh` lays their file over ours and runs the comparison both ways (`alone` and `joined`).
- `items-check.sh <checkout>` writes 12 shapes of list item and says which ones do not read back.
- `join-rows.pl <mine> <theirs> <changed by theirs>` joins two sides of `answers.jsonl` in a merge.
- `blockcut.OfEdit` stands on `infra-8402/uploads-real` (`490a2b5c90`); implementer-6 explains it in their message of 13:09.
- `v8-tests.sh` runs list 3 with the editor's code in V8, with plain `go test` and no change that merges: it gives every service without a codec the editor's code, and counts the answers for each test. Set `V8_PACKAGE` (such as `internal/dispatch/docs`) and `V8_TESTS` (names joined by `|`). `list3.tsv` holds the package, the label, the test and the way of each row.
- `path-step.sh` runs in the loop of `infra-8402/path-loop` (`path-loop.sh`), `step3.sh` in the loop of `infra-8402/suggestion-loop`.
- `small.sh` failed for a merge with three bases (the remote hung up). Plain `git push` is the way for a merge.

Test owed to edits-pieces (architect, 13:38): two equal cells and two equal list items, a comment on one, a change to the other; compare marks and block ids, not only the text. implementer-6 sends the commit that takes the marks of comments and suggestions off a block (dispatch://INFRA-8402/comment/f4c1727a-0c62-4dcd-b735-3e0ce1a31c0d).

## Where the work stood at 13:55 UTC, 2027-01-02, before the pod was replaced

Put the clone back: `git clone --filter=blob:none --no-checkout https://github.com/cybermonklabs/legion repo`, then one worktree for each of `infra-8402/edits-suggestion-wip` (`sugg`), `infra-8402/edits-path-wip` (`path`) and `legion/INFRA-8402` (`repo`, #23275). The scripts have `/legion/scratch/tmp/edits` in them.

- Steps: `LOOP_BRANCH=infra-8402/path-loop bash push-step.sh <worktree> <script> <head on origin>` (without `LOOP_BRANCH`: `infra-8402/suggestion-loop`). `step6.sh` is the newest step for decisions, `path-step.sh` the one for `edits-path`.
- Jobs, context `gke_theorem-agent-infra_us-central1_theorem-us-central1`, namespace `builds`: `legion-rt-tnj4v` (suggestion-loop, ends about 14:30) and `legion-rt-t4q5b` (path-loop, ran all docs tests of an old commit from 13:37, takes `b51b04084d` after it: vet, callers, `@@@ pieces`, docs). Read them with `kubectl --context ... -n builds logs <pod> -c test`.
- `merge-rows.pl <base> <ours> <theirs> <out>` merges three versions of `answers.jsonl` by name (it takes the place of `join-rows.pl`).

Step 6 (`9a40b32501`, that is `9b5178a831`), `joined`, 400 accepts of seed 840203, 300 rejects of 840204, 200 replaces of 840215. What is left:

- Edit 12 and edit 122 (one cell of a table of 45 rows and more; Go accepts): ours refuses with `a paragraph reads back holding "one", not "one "` (122: the emoji of "one " + emoji goes) and `"x  w570"`, not `"x  w570"` (12: `x <span> w570` in the place of a bold word). Not explained: see whether Go reads the changed row at all.
- Edit 132: a header row with no cell left. Repaired in `placing.ts` after the step; not run yet, and it has no recorded row. Make one: two header cells, a suggestion over the whole first and a part of the second, accepted with two blocks.
- Edit 142 and the rows `suggestion-empties-a-paragraph-of-an-item`, `suggestion-empties-the-text-of-a-task`, `suggestion-with-blocks-at-the-start-of-a-task`: the page's writer. Asked INFRA-10563's implementer-7 at 13:43.
- Edit 200: Go has the words as text now; the new kind of its difference was not read.
- Edits 217, 246, 249, 30, 357, 53 (accept) and 115 (reject, an empty refusal of the field "op"): new in step 6, not read. Seeds 840215, edits 42, 139, 182 (replace): a find that crosses a span.
- The 32 rows that step 6 recorded again are not taken.

`infra-8402/edits-suggestion-wip` also has the merge of `edits-rules-wip` at `fc6cdb192f`; no step ran on it yet.

Record the merge first in the next pod: on `edits-suggestion-wip` (`0732ba2b71`), `git merge -s ours fc6cdb192f`. A push of a merge was cut off five times here, so the tree went up as one plain commit.

INFRA-10563's implementer-7 answered at 13:54: build nothing for the page's writer. #23184 (`legion/INFRA-10563.editor-lists-next`, `9d86ab5c44`) writes an item of an empty paragraph and "two" as `* two`, and the blank line between a quote and a paragraph in a tight list. #23382 (`db878f951e`) writes an empty task over a code block or a quote as `* [ ] []()` with its block, and changes Go to write the same. Both change `src/empty-list-paragraph.ts`: keep #23382's version. So the rows `suggestion-empties-a-paragraph-of-an-item`, `suggestion-empties-the-text-of-a-task`, `suggestion-with-blocks-at-the-start-of-a-task` and `accept-with-blocks-at-the-start-of-an-item` go into `STILL_DIFFER`, and the overlay of the steps takes the files of both pull requests.

## The last state before the pod went (14:01 UTC)

- `infra-8402/edits-path-wip` is `2533fade51`, `infra-8402/edits-suggestion-wip` is `0732ba2b71`. Both Jobs run on with no local runner, and nobody deletes them: `legion-rt-t4q5b` (pod `legion-rt-t4q5b-54lqj`, 10,800 s from 13:30) takes `f2265609fa` of `path-loop`, `legion-rt-tnj4v` (pod `legion-rt-tnj4v-76fgl`, 10,800 s from 12:38) takes `b09eafc9a7` of `suggestion-loop`. Read each with `kubectl ... logs <pod> -c test --since-time=2027-01-02T13:59:00Z`.
- The docs tests of `edits-path` (old head): each failure was `go test`'s limit of 10 minutes, or a wait that saw it coming. The new step has `-timeout 90m`.
- `TestAPieceAnswersAsTheWhole`, 400 edits of seed 840210, first run at 13:48: 14 edits answer otherwise from pieces. Most are one crash of the editor's code, `undefined is not an object (evaluating 'child.nodeSize')`. Others: the counts of the document (`known:true`, two elements and three nodes too many, so the count of the first answer is kept after the second), new blocks at another place (`new1` in a list), and once `a text of 72 bytes with starts at [0 72] does not fit its 2 blocks`. The test prints no edit: make it print the edit's JSON. The table of that run: most edits are answered without the whole document, more than half in one call.
