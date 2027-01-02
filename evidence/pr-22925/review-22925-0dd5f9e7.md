# Review of #22925 at 0dd5f9e7 (delta from 349c9a5b)

PR: https://github.com/cybermonklabs/legion/pull/22925. Head 0dd5f9e77b91a96c03720a4883876658ea324511 (tree 2f74426c0e28c2a9d4678739d3be53d5f5f9fcb9). It is one fast-forward on 349c9a5b: "test: the cancellation help gate checks the tool's facts in each place that tells them (INFRA-3570)".
Earlier pass: /work/v2a-notes/review-22925-349c9a5b.md. Written 2027-01-02T10:55Z (clock read).

## Verdict: APPROVE

## Head and merge
- The delta changes only packages/pi-legion/src/register-plan-cancellation-help.test.ts (+50/-8). packages/pi-legion/BUILD.bazel is unchanged.
- Current origin/main is 1f224b40e2e30ec981d43f4cf1d0952512148c41. `git merge-tree --write-tree` is clean, with tree 85a69e890534fe99db9a424702db76849574df56. My local merge commit has the same tree, and its test file is the same as the head's.
- Main moved past c3f0dbe6. In the files that matter here, it changes only bazel/casecap/fragments/packages/envoy/internal/dispatch/api/tests/checks/checks_test.tsv, which does not concern this test.

## Questions

| Question | Answer | Evidence |
|---|---|---|
| Is it a positive per-place check with no cross-sentence scan? | Yes | `untold(said, places)` (:200-207): for each place, it keeps the sentences with the place's label, or all sentences when the place has no label. It then reports each fact of the place that no kept sentence `tells`. Contradictions are read only inside `tells`, on one sentence. Nothing reads other sentences for contradictions. |
| Are the tool's places right? | Yes | The item (label "", 77 sentences) holds holder, zero tasks, archive needed, remote tag, pull request head and no-report commit. The `cancellations:` field holds ID and reason, and zero tasks. The `archives:` field holds workflow key, remote tag and pull request head. These are exactly the facts each place told at 5c5f1752 and 349c9a5b (probe11.ts). The CLI help and the guide keep one place with all eight facts. Each fact there has one telling sentence, so no second place can hide an edit. |
| Do the 18 true sentences still pass in every place? | Yes | probe13.ts section 4: 18 sentences × 7 labels = 126 runs, and none is refused. |
| Do the current places still tell their facts? | Yes | probe13.ts section 1: `untold` is `[]` for the tool (by place), the CLI and the guide. |
| Does an edit in one place show now? | Yes | probe13.ts section 2 edits one place of the tool and leaves the other place that tells the same fact. Each edit is caught, with its place named. Under the 349c9a5b gate code, 4 of the 5 would pass: zero tasks and remote tag in the item, remote tag and pull request head in the `archives:` field, and zero tasks in the `cancellations:` field. |
| Are the 95 listed contradictions still caught? | Yes | probe13.ts section 3: 285 runs, none missed. |
| No comments; Biome passes | Yes | No added line holds `//` or `/*`. Biome 2.5.15, run from the merge worktree root: exit 0. The timeout scanner finds a hook at :15 and computed rows at :358, :844 and :875, with no literal timeout (scan5-out.json). |

## Note (no change needed)

- A fact counts in a place only if a sentence there tells it. The item says "Use the workflow task key in `task`.", but the workflow key fact needs the word "archive" in the same sentence, so it is checked only in the `archives:` field. An edit of that item sentence alone still passes (D9 in review-22925-5c5f1752.md). This follows the agreed rule.

## Not covered

- I did not run the Bazel target or the inventory. The Acceptance gives those to the tester.
- Scratch in place:
  - worktree /work/src/legion-22925-review, at 0dd5f9e7;
  - worktree /work/src/legion-22925-review-merge, a local merge commit on 1f224b40, not pushed;
  - /work/.tmp/session/tmp.XU15XBXHtw: gate5.ts (the head's gate code, contradictions, controls and tool places, copied by awk), probe13.ts, scan5-in.json, scan5-out.json.
