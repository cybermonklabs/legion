# Review of #22925 at 63e0eff7 (delta from f1d0e2e1)

PR: https://github.com/cybermonklabs/legion/pull/22925. Head 63e0eff70e1e68837880c839ce6c69ddd7001d44 (tree d038e4517eb46aebe0ddae3e6f5e0680273b6195): "test: the cancellation help gate reads only the CLI help and the guide (INFRA-3570)". GitHub reports the same head.
Parent f1d0e2e1008838e3cb230a8148b694768522640c merges 71c65a87 and main 1e1ab4c3c49bd3edaa46c1ddca3e76d3e7b6d131. The carry is destination-only: its tree 5ec1b118 equals `git merge-tree --write-tree 1e1ab4c3 71c65a87`, and its test file equals the one at 71c65a87.
Earlier pass: /work/v2a-notes/review-22925-71c65a87.md. Written 2027-01-02T11:44Z (clock read).

## Verdict: APPROVE for the code at 63e0eff7. The PR body is stale and must be updated; no new commit is needed.

## Head and merge
- The delta changes only packages/pi-legion/src/register-plan-cancellation-help.test.ts (+14/-134).
- Current origin/main is f93ce8bcf82d1f9cf26cc48c68de27a303edc8bd. `git merge-tree --write-tree` is clean, with tree 32cc84a35ab51d13a371898f455ad693c4ef8e5b. At my local merge commit, the test file, the command list and the guide are the same as at the head.
- Main changes between 1e1ab4c3 and f93ce8bc touch none of: envoy-client dispatch sources, scripts or BUILD; pi-legion BUILD, bunfig or package; docs/site BUILD; the guide; the case-cap checker; the inventory; docs/testing.

## Checks

| Check | Result | Evidence |
|---|---|---|
| Every check of the tool text is gone, with the code only it used | Yes | The delta deletes: the tool source; `createLegionTool`, `pi`, `refused`, `legionToolRegisterPlanHelp`, `REGISTER_PLAN_FIELDS`; `Place`, the tool places, `WORKFLOW_KEY_IN_ITEM`, the `MOVED_KEY` case; `inTool` and `Source.tool`; the `PiApi`, `zod` and `./tools` imports. `untold` and `withContradiction` go back to their one-place forms. A grep of the file for tool, Legion, PiApi, zod, createLegion, Place, inTool, MOVED_KEY, WORKFLOW_KEY_IN_ITEM and REGISTER_PLAN_FIELDS finds none of them, only "in place of" and "replace" inside regexes. |
| The CLI and guide checks, contradictions and controls are kept | Yes | There are 2 sources. The 8 facts are unchanged, and all 95 contradictions and all 18 true sentences remain. Script /work/.tmp/session/tmp.XU15XBXHtw/probe15.ts runs the head's gate code (gate7.ts, copied by awk) on the head CLI help and guide. Both report no missing fact. The contradictions give 190 runs with none missed. The controls run 18 sentences under the CLI labels "", `--cancellations`, `--archives` and the guide label "": 72 runs, none refused. |
| The positive tests name only the two texts | Yes | :264 uses `source.title`: "the shipped dispatch plan register --help" and "the troubleshooting guide". Each missing entry is "<source name>: <fact>". |
| No comments; Biome is clean | Yes | No added line holds `//` or `/*`. Biome 2.5.15, run from the merge worktree root: exit 0. The timeout scanner finds a hook at :11 and computed rows at :264, :746 and :777, with no literal timeout (scan7-out.json). |
| The rule on words of a prompt part | Kept | The test reads only the `--help` output and the guide paragraph. Neither is a prompt part, a skill or an agent definition. |

## PR body (required edit, text only)

The body read at head 63e0eff7 is stale:
- "It adds a test that reads all three texts". The test now reads two texts.
- "requires each of the five facts". The test requires eight: those five, plus three more. The archive's task field holds the workflow task key. The tag also reaches the head of the task's pull request. With no report, the archive's commit names that head.
- "Each text alone is a control: removing the tool help, ... makes the test fail". This is false now, because the test does not read the tool help.
- "passes (1305 cases)". The count is from an earlier head. This file now has 264 cases: 2 positive cases, 190 contradiction cases and 72 control cases.
- The body says "changelog entries for the three packages that ship the text". It does not name the tools.ts change, or the fourth entry, packages/pi-legion/.changes/unreleased/INFRA-3570-register-plan-archive-help-Fixed-20270102-081008.yaml.

Proposed text for paragraph 2 and the Verification list:
> This change adds those facts to the command help and to the guide. It also makes the Legion tool's archive text name the head of the task's pull request (packages/pi-legion/src/tools.ts). It adds changelog entries for the four packages that ship the changed text: pi-envoy, claude-envoy and pi-dispatch for the command help, and pi-legion for the tool help. It adds a test that reads the shipped `dispatch plan register --help` and the guide paragraph. The test requires eight facts: only the plan holder amends; a cancellation gives the task ID and the reason; the new version can have zero tasks; unmerged work needs an archive; the archive is a remote tag that reaches the reported revision; the archive's task field holds the workflow task key; the tag also reaches the head of the task's pull request; with no report, the archive's commit names that head. The test does not read the Legion tool's help, because docs/testing/no-test-reads-the-words-of-a-prompt-a-skill-or-an-agent-definition.md forbids word tests of a prompt part.
>
> - At this head, `//packages/pi-legion:bun_test_plugin` passes (<count from the tester's run> cases).
> - Each text alone is a control: reverting the command help or reverting the guide makes the test fail with the name of that text.

## Note (advisory, unchanged from F6)
- The test now reads no pi-legion file. It reads the envoy-client CLI and a docs page, but still lives in //packages/pi-legion:bun_test_plugin. The guide is a data dependency there (packages/pi-legion/BUILD.bazel, export in docs/site/BUILD.bazel). Moving the test next to the CLI in envoy-client would be a cleaner home, but this pass does not ask for it.

## Not covered
- I did not run the Bazel target or the inventory. I made one GitHub call, for the PR body and head.
- Scratch in place:
  - worktree /work/src/legion-22925-review, at 63e0eff7;
  - worktree /work/src/legion-22925-review-merge, a local merge commit on f93ce8bc, not pushed;
  - /work/.tmp/session/tmp.XU15XBXHtw: gate7.ts, probe15.ts, scan7-in.json, scan7-out.json, pr-body-63e0.txt.
