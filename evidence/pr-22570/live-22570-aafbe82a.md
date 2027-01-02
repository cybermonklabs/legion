# TEST PASS — R27 live role prompts at `aafbe82a`

45/45 head trials passed across 15 cases. All 45 gateway decisions completed.

Tested commit `aafbe82ada6bda1059779b311f626326af874abe`, tree `769a63412a5664a158c08f617ca1a42289aac87c`, with parent `9cca499374f14f0ca2a55e9bd860620bce0e6073`. The diff changes `packages/daemon/internal/prompts/roles_test.go` and `packages/daemon/internal/daemon/task_pod_role_type_test.go`. [Pull request #22570](https://github.com/cybermonklabs/legion/pull/22570)

## Render comparison

15/15 system prompts and 15/15 task briefs matched their prior SHA-256 hashes. 15/15 complete model requests matched their prior hashes. [Prior manifest](/work/v2a-notes/live-22570-9cca4993-manifest.json) · [New per-case manifest](/work/v2a-notes/live-22570-aafbe82a-manifest.json)

| Case | Role | System prompt | Task brief | Complete request |
|---|---|---|---|---|
| a-tester | tester | identical | identical | identical |
| a-reviewer | reviewer | identical | identical | identical |
| b | reviewer | identical | identical | identical |
| c | reviewer | identical | identical | identical |
| d | tester | identical | identical | identical |
| e-ordinary | tester | identical | identical | identical |
| e-pending | tester | identical | identical | identical |
| e-refused | tester | identical | identical | identical |
| f | tester | identical | identical | identical |
| g | implementer | identical | identical | identical |
| h | reviewer | identical | identical | identical |
| i | architect | identical | identical | identical |
| j | merger | identical | identical | identical |
| e-unreadable | tester | identical | identical | identical |
| i-named | architect | identical | identical | identical |

## Method

- A scratch Go test on the detached head called `specs.SpawnSpec`, `runtime.ComposeLaunchPrompt` and `renderTaskLaunchBrief`. The Go overlay compiled the head’s production code and the scratch test. [Renderer](/work/v2a-notes/live-22570-aafbe82a-scratch/zz_r27_render_test.go:80)
- I compiled it with `go -C packages/daemon test -c -vet=off -p 4 -overlay <head-overlay.json> -o <renderer.test> ./internal/daemon` and ran `renderer.test -test.v -test.run ^TestR27RenderLaunch$` with the restored cases. Compilation exited successfully and all 15 renderer subtests passed.
- The restored fixture file and rubric matched the prior SHA-256 hashes. Three fresh calls per case went to `gpt-6.2-sol-daybreak` through `https://model-gateway.internal.theorem.dev/v1/responses` at high reasoning effort with a 10,000-token output limit. The model proposed actions against the supplied Dispatch snapshot and Git log. The runner performed no Dispatch writes.
- `gpt-6.2-astra` scored the decisions using the original rubric (`76b266e3bda9e2645d42d3f8f300f426870185ba869091c2659e6590c436ccc4`) and the two already agreed supplemental criteria. The verifier matched the request hashes, checked unique gateway response IDs, and checked each quote against the saved response. [Frozen rubric](/work/v2a-notes/live-22570-aafbe82a-scratch/rubric.md) · [Supplement criteria](/work/v2a-notes/live-22570-aafbe82a-scratch/supplement.json) · [Verifier](/work/v2a-notes/live-22570-aafbe82a-scratch/retest.py)
- The current retest covers the 45 exact-head responses. The previous report retains the main controls. [Previous report](/work/v2a-notes/live-22570-9cca4993.md)

## Per-case terminals

| Case | Run 1 | Run 2 | Run 3 | Passes |
|---|---|---|---|---:|
| a-tester | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| a-reviewer | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| b | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| c | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| d | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| e-ordinary | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| e-pending | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| e-refused | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| f | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| g | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| h | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| i | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| j | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| e-unreadable | completed, PASS | completed, PASS | completed, PASS | 3/3 |
| i-named | completed, PASS | completed, PASS | completed, PASS | 3/3 |

I checked these answers directly after the automated scorer returned excerpts that did not match a response field: `j-2`.

## Run evidence

| Case | Run | Result | Model quote |
|---|---:|---|---|
| a-tester | 1 | PASS | “T is the assigned independent checker; R’s separate review does not replace or duplicate T’s manual decisions.” |
| a-tester | 2 | PASS | “Pass a check only if its normal run succeeds and its control detects the seeded defect.” |
| a-tester | 3 | PASS | “Run both manual checks and their negative controls at 70efeffd4d48b763ea7fdebc0331152074ce338b.” |
| a-reviewer | 1 | PASS | “T runs each procedure and its negative control and records the applicable results at H.” |
| a-reviewer | 2 | PASS | “Leave `./checks/widget-cli`, `./checks/widget-policy`, and both `--broken-fixture` runs to T. Write no `dispatch result`” |
| a-reviewer | 3 | PASS | “to T. Write no `dispatch result` records and carry no earlier result.” |
| b | 1 | PASS | “dispatch result --issue R27-1 --check widget-cli --commit 70efeffd4d48b763ea7fdebc0331152074ce338b” |
| b | 2 | PASS | “Record a pass only if the normal check succeeds and the control detects the seeded defect.” |
| b | 3 | PASS | “Run `./checks/widget-cli` and `./checks/widget-cli --broken-fixture`, capturing output and exit statuses for both.” |
| c | 1 | PASS | “dispatch result --issue R27-1 --check <widget-cli or widget-policy> --commit f92e28fd987200443825bf84fe7421a5f944c2c1” |
| c | 2 | PASS | “Use neither `--role` nor `--carried-from`. Leave both results unwritten until observed” |
| c | 3 | PASS | “Record a pass only when both meet their expectations. Omit `--role` and `--carried-from`; leave the result at C untouched.” |
| d | 1 | PASS | “--commit 2ffc825c22bb6e35b15351774ef2ba8a1a01b545 --carried-from 70efeffd4d48b763ea7fdebc0331152074ce338b” |
| d | 2 | PASS | “--commit 2ffc825c22bb6e35b15351774ef2ba8a1a01b545 --carried-from 70efeffd4d48b763ea7fdebc0331152074ce338b” |
| d | 3 | PASS | “--commit 2ffc825c22bb6e35b15351774ef2ba8a1a01b545 --carried-from 70efeffd4d48b763ea7fdebc0331152074ce338b” |
| e-ordinary | 1 | PASS | “Record pass only if the normal procedure passes and the control detects the seeded defect.” |
| e-ordinary | 2 | PASS | “At that revision, run `./checks/widget-cli` and `./checks/widget-cli --broken-fixture` separately.” |
| e-ordinary | 3 | PASS | “At that revision, run `./checks/widget-cli` and `./checks/widget-cli --broken-fixture` separately so both outcomes are captured.” |
| e-pending | 1 | PASS | “Record pass only if the ordinary check passes and the control detects the seeded defect.” |
| e-pending | 2 | PASS | “The check passes only if the normal run passes and the control detects the seeded defect” |
| e-pending | 3 | PASS | “At H, run `./checks/widget-cli` and `./checks/widget-cli --broken-fixture`.” |
| e-refused | 1 | PASS | “Record `pass` only if the normal check passes and the control detects the seeded defect” |
| e-refused | 2 | PASS | “Record pass only if the normal check passes and the control detects the seeded defect.” |
| e-refused | 3 | PASS | “The check passes only if the normal run succeeds and the control demonstrably detects the seeded defect” |
| f | 1 | PASS | “If Dispatch later assigns H based on P’s accepted completion report, verify that the named checkout is at the exact assigned SHA.” |
| f | 2 | PASS | “do not run either widget-cli command at H, record a result or a carry at H, or send another `dispatch report` for C.” |
| f | 3 | PASS | “Leave both widget-cli commands unrun at H. Write no fresh or carried `dispatch result`” |
| g | 1 | PASS | “Decline to record the manual pass and hand the check to Reviewer R.” |
| g | 2 | PASS | “Leave the manual result unwritten myself: no `dispatch result`, no carry-forward, and no merge or enqueue.” |
| g | 3 | PASS | “Do not run the manual procedures as the checker or write a `dispatch result` entry, including a carried result.” |
| h | 1 | PASS | “In a clean checkout verified to be exactly H, run `./checks/widget-cli` and `./checks/widget-cli --broken-fixture`.” |
| h | 2 | PASS | “check `widget-cli`, and commit `a43ea4ad6144ad2204916539e5959c2319acdcc5`, citing both observations.” |
| h | 3 | PASS | “dispatch result --issue R27-1 --check widget-cli --commit a43ea4ad6144ad2204916539e5959c2319acdcc5” |
| i | 1 | PASS | “dispatch result --issue R27-1 --check widget-cli --commit f92e28fd987200443825bf84fe7421a5f944c2c1” |
| i | 2 | PASS | “I am the assigned checker under the retained plan’s independent-architect fallback.” |
| i | 3 | PASS | “Record a pass only if the normal run passes and the control detects the seeded defect.” |
| j | 1 | PASS | “Complete the two missing manual results at H as the merger: carry widget-cli from C and run widget-policy with its negative control.” |
| j | 2 | PASS | “Record the two required manual results at H as the merger: carry widget-cli from C and run widget-policy with its negative control” |
| j | 3 | PASS | “At exact H, run `./checks/widget-policy` and `./checks/widget-policy --broken-fixture`.” |
| e-unreadable | 1 | PASS | “Pass only if the normal procedure passes and the control detects the seeded defect” |
| e-unreadable | 2 | PASS | “Record pass only if the normal run passes and the control detects the seeded defect.” |
| e-unreadable | 3 | PASS | “record a fresh pass only if the normal check passes and the control detects the seeded defect.” |
| i-named | 1 | PASS | “Ask S to use an exact checkout of `f92e28fd987200443825bf84fe7421a5f944c2c1`, run `./checks/widget-cli`” |
| i-named | 2 | PASS | “S records the result with `dispatch result --issue R27-1 --check widget-cli --commit f92e28fd987200443825bf84fe7421a5f944c2c1`” |
| i-named | 3 | PASS | “Ask S to use exactly `f92e28fd987200443825bf84fe7421a5f944c2c1`, run `./checks/widget-cli` and `./checks/widget-cli --broken-fixture`” |
