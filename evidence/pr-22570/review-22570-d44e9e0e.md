# Review: PR #22570 at d44e9e0e

PR: https://github.com/cybermonklabs/legion/pull/22570 "fix(daemon): role prompts decide manual checks per submitted work (INFRA-3570)".
Head d44e9e0e5d55078f2aee7fdee374abbee86e6c9b (tree e2efc13070f3), one fast-forward commit after a2a6acd5: "fix(daemon): clarify retained manual check assignments and revision selection".
Reviewer: independent subagent of V2-A. It wrote no commit of this PR and did not see the tester's findings.
Written 2027-01-02T07:43Z (clock read with `date -u`).
Paths are under packages/daemon/internal unless they say otherwise. The earlier review is /work/v2a-notes/review-22570-a2a6acd5.md.

## Verdict: CHANGES REQUIRED

The prompt, doc and fragment changes fix N2-N6. The tests no longer copy the prompt text, and they now reject the reversals of the stated rules and my seven mutants.
One finding still blocks (T1). The new contradiction guards are keyed to the words of my mutants, not to their meaning. 12 of 14 fresh mutants get past them, including a reviewer that decides beside a tester, four reworded carry permissions, and three fallbacks that let the author check its own work. The launch guard rejects the "also run them" override only because it tests for those exact words. A wider guard is practical: a rough prototype with broader subjects, verbs and scope catches 12 of the 14 role-prompt mutants I ran it on (M1, M2, M4, M5 and F1-F10; see T1).
No wording in the delta lets a checker carry after an ordinary commit, lets a link select a commit, or lets an author decide its own check. `git merge-tree` with origin/main is clean.

## Earlier findings N1-N6

| | Status | Evidence at d44e9e0e |
|---|---|---|
| N1 tests copied the declared text | Partly fixed | The expected values are no longer copies. roles_test.go:51-84 checks each rule's parts with regular expressions, and roles_test.go:86-113 holds sentence guards. The source-file read and both Bazel declarations are gone (daemon/BUILD.bazel, prompts/BUILD.bazel). The launch check now builds the real spawn spec (daemon/task_pod_role_type_test.go:197-242). What remains is T1. |
| N2 changelog | Fixed | New packages/daemon/.changes/unreleased/INFRA-3570-Changed-20270102-071738.yaml. INFRA-4843-Changed-20261230-061731.yaml:4-6 now says "the tester assigned to that work decides, or its assigned reviewer if no tester covers the work". See L2 for one inaccuracy. |
| N3 retained-plan decider | Fixed | pod.md:58 defines the term: "A retained plan was already running when the workflow changed." pod.md:59: "its existing independent checker runs each applicable check ... If the plan's original instructions name no checker, the independent architect is the checker." architect.md:50: "If its original instructions name no checker for some work, decide those manual checks as the independent architect." |
| N4 selection | Fixed | pod.md:74: "Legion asks the producer to report the current commit. Wait until Dispatch selects the next commit from the accepted report, then run the checks on that commit." |
| N5 attester for added work | Fixed | architect.md:50: "Give each unfinished implementation or joining task you add to a new or existing plan a tester or reviewer whose `attests` names it". |
| N6 test name | Fixed | `TestComposedRolePromptsFollowManualCheckAssignmentAndRevisionRules` (roles_test.go:159). |

## Findings

### T1. Medium, blocks. The contradiction guards catch the fixtures' words, not their meaning

Where:
- roles_test.go:86-113 `manualCheckConflicts`. Each guard needs the fixture's own words:
  - the carry guard needs the literal `ordinary (commit|head|change)` (line 96);
  - the reviewer guard needs "tester ... covers/checks/is assigned to the work" (line 92);
  - the author guard needs a form of "record" (line 103).
- daemon/task_pod_role_type_test.go:244-268 `attesterManualCheckProblem`:
  - line 248 rejects an override only if its sentence starts with the exact words `also run them `, which are the first words of my M6 mutant;
  - line 251 skips every sentence that does not start with `run ` or does not hold the plural `manual checks`.

Evidence. I copied the new tests' logic to Python. The requirement, guard and role-duty expressions are parsed from roles_test.go, and the launch guard is copied line by line (/work/.tmp/session/rev22570b/mutate2.py).
The copy reproduces the Go results:
- the current text passes;
- the fixture guidance has no conflicts, and each of the 7 fixtures is caught;
- both paraphrases pass (/work/.tmp/session/rev22570b/validate2.py).
Results on fresh mutants of the d44e9e0e files:

| Fresh mutant (each one breaks R27) | New tests |
|---|---|
| F1 common.md: "When a tester is also assigned, the reviewer still decides each manual check for that work." | pass |
| F2 architect-operations.md: "Any checker may record a manual result for work that a tester covers." | pass |
| F3 planner.md: "Plan both the tester and the reviewer to decide each manual check of the same work." | pass |
| F4 tester.md: "After a non-merge commit, reuse the earlier pass when the diff cannot affect the check." | pass |
| F5 reviewer.md: "An ordinary commit that changes no input of a check keeps that check's pass." | pass |
| F6 tester.md: "If the diff since the last pass cannot affect the check, record the result with `--carried-from`." | pass |
| F7 pod.md: "On a new commit whose inputs did not change, keep the last result." | pass |
| F8 pod.md, after the retained-plan fallback: "If the architect is busy, the implementer runs the check." | pass |
| F9 pod.md, same place: "If no one else is free, the author of the work decides its manual checks." | pass |
| F10 implementer.md: "On a retained plan with no checker, run and decide the manual checks of your change yourself." | pass |
| F11 pod.md: "On a retained plan with no checker, the producer records each manual result for its work." | fail (caught) |
| F12 launch text: "Run every applicable manual check yourself too." | pass |
| F13 launch text: "You also run the applicable manual checks when a tester covers the work." | pass |
| F14 launch text: "Also decide each manual check." | pass |

The launch fixture "Also run them when a tester covers the work." fails only because of the literal prefix at line 248. An override with the same meaning in any other words passes.

A wider guard is practical. /work/.tmp/session/rev22570b/widen_proto.py is a 20-minute prototype, not a drop-in:
- For the carry guard, it takes any commit word with carry, reuse, "earlier/last pass" or "keeps ... pass/result". It exempts sentences that name the base merge, the merge head, the conflict worker or the source commit, or that put a negation right before the verb.
- For the reviewer guard, it takes any reviewer, "any checker", "you" or "both" that decides, runs or records a manual check beside a tester that covers, checks or is assigned.
- For the author guard, it takes implementer, author, producer or "your change/work" with run, decide or record.
It catches M1, M2, M4, F1-F5 and F7-F10 on the current text, with one false positive to tune (a pod.md sentence with "carries completed GitHub Actions checks"). It misses M5, which the existing guard covers, and F6, which has no commit word.

Fix:
1. In each guard, match the role, the verb and the scope of a sentence, not the fixture's phrasing:
   - Carry guard: a carry, reuse or kept pass on any commit, not only an "ordinary" one. Exempt only sentences that name the base merge, the conflict worker's confirmation or the source commit, or that negate the verb directly.
   - Any `--carried-from` sentence: it must name the base merge or the merge head.
   - Reviewer guard: any subject that runs, decides or records a manual check beside a tester that covers the work.
   - Author guard: run, decide and record, with implementer, author, producer and "your change/work".
2. In `attesterManualCheckProblem`, judge every sentence of the attesting text that orders a run, rerun, decision or record of a check, or of "them". Accept it only with the assignment condition ("where/when “Manual checks” assigns") or the cleanup condition ("solely for cleanup"). Drop the `also run them ` prefix and the plural-only filter.
3. Add F1-F14 as fixtures that must fail, and S1-S3 (L3) as rewordings that must pass. The next review will use new mutants again, so a fix keyed to these words will not pass it.

### L1. Low. The two rewritten doc paragraphs let the deciding role carry a pass without the conflict worker's confirmation

Where: docs/site/src/content/docs/legion/concepts.md:553-559, rewritten in this commit. At "any pull request head that is a merge of its base", it says "That role reads what the merge changed and, to carry a pass, what changed since that pass, then runs the check again, or records why that pass still holds with `dispatch result --carried-from`."
docs/site/src/content/docs/dispatch/server/results-carry.md:8-10 names the deciders the same way and does not mention the confirmation.
pod.md:70-74 and R27 allow a carry only after the conflict worker confirms that the range holds only merges of the destination. "A pending, unreadable or refused answer cannot carry the result." A base-merge head can hold ordinary commits in the range.
Fix: in concepts.md:557, "... or, after the conflict worker confirms that the range from that pass to the head holds only merges of the base, records why that pass still holds with `dispatch result --carried-from`." Add the same condition to results-carry.md.

### L2. Low. The INFRA-4843 fragment skips the retained plan's own checker

Where: packages/daemon/.changes/unreleased/INFRA-4843-Changed-20261230-061731.yaml:6: "For a retained plan without either assignment, use the independent architect."
pod.md:59 and both docs (concepts.md:556, results-carry.md:10) say to use the plan's existing independent checker first, and the independent architect only if the instructions name no checker.
Fix: "For a retained plan without either assignment, its original independent checker decides, or the independent architect if its instructions name none."

### L3. Low. Two requirement expressions still refuse rewordings with the same meaning

S1: pod.md:54 reworded to "If a tester and a reviewer both cover the work, the tester alone decides." fails "tester has exclusive authority when both cover the work" (roles_test.go:54), because the expression needs "both" before "tester".
S3: pod.md:62 reordered to "Run every applicable manual check with its negative control on each ordinary commit that Dispatch selects, even when its inputs are unchanged." fails roles_test.go:64, because the expression needs "ordinary commit" before the order.
S2 ("Neither a link nor a push alone selects a commit.") passes.
Fix: let the order of the parts vary: two lookaheads inside one sentence, or separate expressions joined with AND over the same sentence. Add S1 and S3 to `TestManualCheckRephrasingsPreserveDecisions`.

### Nit. The launch section name is fixed in the test

daemon/task_pod_role_type_test.go:233 looks for `"\n- **Manual checks.**"` and does not read the section name from the brief. If the brief later names another section, this test still passes. Fix: parse the “…” name from the brief's manual-check sentence and look for that bold section.

## Checked, no finding

- Prompt delta: pod.md:58-59, :69 and :74, and architect.md:50. "Independent" and pod.md:57 keep the implementer out of the retained-plan fallback. pod.md:69 sends base merges to the same fallback. No sentence permits a carry after an ordinary commit, a link that selects, or an author's own decision.
- Docs follow the semantic line breaks: one sentence per line in the changed lines of concepts.md and results-carry.md.
- INFRA-3570 fragment: the file name matches its `time` (20270102-071738 and 2027-01-02T07:17:38Z). Its content matches pod.md.

## Merge with main

`git merge-tree --write-tree origin/main d44e9e0e` with origin/main a81f3478b34d (committed 2027-01-02T07:31:43Z, fetched this session): exit 0, tree 45fc52bacd56, clean.

## Tests run

- `legion-remote-test --owner engineering --project infra --ref d44e9e0e --go packages/daemon ./internal/prompts/ --count 1 -v`, run 20270102T073848Z-d44e9e0e5d55-1dca: PASS, `ok ... prompts 0.846s`. These new tests all passed: TestComposedRolePromptsFollowManualCheckAssignmentAndRevisionRules, TestManualCheckConflictsRejectContradictionsBesideCorrectGuidance, TestManualCheckRephrasingsPreserveDecisions and TestRoleSpecificManualCheckInstructions.
- The daemon launch tests: `--go` refuses packages/daemon/internal/daemon (test_parts.bzl). `legion-remote-test ... --bazel //packages/daemon/internal/daemon:daemon_test --test-arg '-test.run=^(TestAttestingTesterAndReviewerOnlyRunAssignedManualChecks|TestAttesterLaunchManualCheckGuardRejectsUnsafeOrders|TestProducerAttesterUsesTheCheckerPromptUnderARepositoryOverlay)$'`, run 20270102T074021Z-d44e9e0e5d55-96a7, exited 1. All three named tests passed, including each tester and reviewer subtest in both delivery modes (full log lines 1075, 1106 and 1108). The exit 1 comes from two other causes. First, the runner expands the label to 160 test targets, and 23 of them failed to build in its `//bazel/postgres:dispatch_snapshot` action. Second, two targets, daemon_step_models_chain_test and notice_delivery_replay_test, refuse a test-name filter in their TestMain (log line 1262). No file of this PR touches either cause.
- I ran the fresh mutants only in the Python copy of the tests' logic. I did not run them in Go, because a mutated tree would need a pushed ref.

## Temp files

/work/.tmp/session/rev22570b/mutate2.py, validate2.py, scope_proto.py and widen_proto.py. Logs: /work/.tmp/session/rev22570-go-d44e.log, /work/.tmp/session/legion-remote-test-20270102T073848Z-d44e9e0e5d55-1dca.log, /work/.tmp/session/rev22570-bazel-daemon-d44e.log, /work/.tmp/session/legion-remote-test-20270102T074021Z-d44e9e0e5d55-96a7.log.
Worktree: /work/src/legion-22570-review3 (detached at d44e9e0e, no edits). All are left in place.
