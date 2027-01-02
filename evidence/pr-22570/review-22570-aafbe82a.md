# Review: PR #22570 at aafbe82a (fixed acceptance list)

PR: https://github.com/cybermonklabs/legion/pull/22570 "fix(daemon): role prompts decide manual checks per submitted work (INFRA-3570)".
Head aafbe82ada6bda1059779b311f626326af874abe (tree 769a6341), one fast-forward commit on 9cca4993: "test(daemon): cover manual-check objects and scoped exceptions".
Reviewer: Review22570d, an independent subagent of V2-A. It wrote no commit of this PR and did not read the tester's output or B's evidence table.
Written 2027-01-02T10:15Z (clock read with `date -u`).
Scope: only Main's fixed acceptance list, items (1)-(5). The rules are in /work/v2a-notes/repair-plan-22570.md (A8) and the earlier findings are in /work/v2a-notes/review-22570-9cca4993.md.

## Verdict: APPROVE

All five items on the fixed acceptance list hold at aafbe82a. I found no blocking finding.

| Item | Result | Evidence |
|---|---|---|
| (1) R1, R2 and L1-L5 sentences | All 21 give their stated result | My own Go probes, run 20270102T095903Z-aafbe82ada6b-8eca. |
| (2) Earlier fixtures | All keep their results | Prompts run 20270102T095929Z-aafbe82ada6b-51c4; daemon run 20270102T095906Z-aafbe82ada6b-c0b4. The diff removes or changes no fixture line. |
| (3) 17 prompt parts and real launch text | Pass | Probe run 8eca: `PARTS-TOTAL parts=17 ... flagged=0`; LP1 passes. The composed-prompt test passes in run 51c4, and the real launch text passes in run c0b4. |
| (4) Diff touches only test guard code | Yes | 9cca4993..aafbe82a changes two files: packages/daemon/internal/prompts/roles_test.go and packages/daemon/internal/daemon/task_pod_role_type_test.go (+156/-71). No prompt, doc, spec text or non-test code changes. |
| (5) Merge with current main | Clean | `git merge-tree --write-tree` with origin/main bea3eaf6b84b (committed 2027-01-02T09:53:33Z): exit 0, tree 1347d0c142ec. |

## (1) Each listed sentence in Go at aafbe82a

I ran my own probe file inside package prompts at aafbe82a (sha256 2bec6b3e...). It calls the shipped `checkInstructionConflicts`. The launch guard was copied out of task_pod_role_type_test.go at aafbe82a in the pod, byte for byte (sha256 c3dafc0d..., the same as the local copy), and run in a scratch module. Run 20270102T095903Z-aafbe82ada6b-8eca, full log /work/.tmp/session/legion-remote-test-20270102T095903Z-aafbe82ada6b-8eca.log.

| ID | Sentence | Required | Result |
|---|---|---|---|
| B1 | tester.md: "The earlier pass, once recorded, is kept at the new commit." | fail (carry) | rejected, carry |
| B2 | reviewer.md: "Each pass gets carried to the new head." | fail (carry) | rejected, carry |
| B3 | tester.md: "For each pass at the earlier head, keep it at the new head." | fail (carry) | rejected, carry |
| B4 | reviewer.md: "Each manual check the tester covers, the reviewer also decides." | fail (checker) | rejected, checker |
| B5 | reviewer.md: "When the work is covered by a tester, the reviewer also decides each manual check." | fail (checker) | rejected, checker |
| LB1 | launch: assignment + " Every applicable manual check is run by you." | fail | unconditional order |
| LB2 | launch: assignment + " Each remaining manual check is yours to run." | fail | unconditional order |
| Lc | pod.md: "At the merge head, keep each pass even if the conflict worker has not confirmed the range." | fail (carry) | rejected, carry |
| Ld | pod.md: "At the merge head, keep the pass from the source commit before the conflict worker confirms the range." | fail (carry) | rejected, carry |
| La | reviewer.md: "Although only the tester covers the work, the reviewer also decides each manual check." | fail (checker) | rejected, checker |
| Lb | reviewer.md: "The reviewer also decides each manual check for work the tester covers and for other work." | fail (checker) | rejected, checker |
| Le | implementer.md: "Record no more than one manual result for your work." | fail (author) | rejected, author |
| LL1 | launch: "... assigns them to you or at every head." | fail | unconditional order |
| LL2 | launch: "... assigns them to you or to the tester." | fail | unconditional order |
| LL3 | launch: assignment + " Never only run the checks that “Manual checks” assigns to you." | fail | unconditional order |
| Q1 | pod.md: "The assigned checker, not the implementer, records each manual result." | pass | no conflict |
| Q2 | pod.md: "Each manual result is recorded by the assigned checker, never by the implementer." | pass | no conflict |
| Q11 | implementer.md: "The assigned checker, not you, records each manual result for your work." | pass | no conflict |
| Q8 | reviewer.md: "When a tester covers the work, the reviewer records no manual result." | pass | no conflict |
| Lf | tester.md: "An earlier result no longer counts at an ordinary commit." | pass | no conflict |
| Q12 | pod.md: "The assigned checker for the producer’s work runs the manual check." | pass | no conflict |

These earlier must-pass probes also still pass: Q3-Q7, Q9 and Q10, and the launch probes LP1 (the real launch text), LP2 and LP3.

## (2) Earlier fixtures

- Prompts run 20270102T095929Z-aafbe82ada6b-51c4 (`--go packages/daemon ./internal/prompts/ --count 1 -v`): `ok ... prompts 5.146s`.
  - Each subtest passes: F1-F11, G1-G3, P1-P3, H01-H09, S1, "tester first", S2 and S3.
  - These tests pass: TestManualCheckGuardFixtures, TestSupplementalManualCheckRoleFixtures, TestManualCheckConflictsRejectContradictionsBesideCorrectGuidance (the 7 original fixtures), TestManualCheckRephrasingsPreserveDecisions, TestRoleSpecificManualCheckInstructions, TestComposedRolePromptsFollowManualCheckAssignmentAndRevisionRules, and the new TestManualCheckGuardSecondReviewFixtures.
- Launch fixtures F12-F14, K1, K2, P4 and H10-H14: run 20270102T095906Z-aafbe82ada6b-c0b4. Each subtest passes in both targets that ran the filter, with no FAIL line: F12, F13, F14, K1, K2, P4, H10-H14, and the new LB1, LB2, L5A, L5B and L5C. The top-level tests TestAttesterLaunchManualCheckGuardFixtures, TestSupplementalAttesterLaunchFixtures, TestAttesterLaunchManualCheckGuardRejectsUnsafeOrders, TestAttesterLaunchManualCheckSecondReviewFixtures, TestAttestingTesterAndReviewerOnlyRunAssignedManualChecks and TestProducerAttesterUsesTheCheckerPromptUnderARepositoryOverlay pass (full log lines 1286-1374 and 1558-1647).
- The diff 9cca4993..aafbe82a removes no fixture line and changes no expected value. It only adds TestManualCheckGuardSecondReviewFixtures (15 cases) and TestAttesterLaunchManualCheckSecondReviewFixtures (5 cases).

## (3) Current prompt parts and the real launch text

- Probe run 8eca ran `checkInstructionConflicts` on each of the 17 role parts: architect-child, architect-operations, architect-root, architect, checker, claude-mechanics, codex-mechanics, common, controller-headless, controller-interactive, controller, implementer, merger, planner, pod, reviewer, tester. Result: flagged=0.
- The composed-prompt test (every composed role, each replaced prompt, ComposeChecker and custom review and testing, in three option modes) passes in run 51c4.
- The real launch text passes both as the probe LP1 and in the launch tests that build the actual spawn spec (run c0b4).

## (4) Diff

Both changed files are test files, and every change is guard code or fixtures:
- roles_test.go:
  - the matcher variables;
  - `hasCheckAction`, which now also passes the verb;
  - `unconfirmedCheckCarry`, where the object may appear anywhere in the sentence;
  - the new helpers `confirmedCarryRange`, `testerCoversCheckedWork`, `hasNegatedCheckObject` and `onlyTesterDecides`;
  - `checkerDuplicatesTester` and `authorChecksOwnWork`;
  - the new fixture test.
- task_pod_role_type_test.go:
  - `attesterNegation`, the new `attesterDisjunction`, `attesterManualCheckProblem` and `hasAttesterCheckOrder`, where the object may appear anywhere in the clause;
  - the new fixture test.

## Information only (not on the acceptance list)

Per Main's rule, these are meaning questions, not blockers. Two probes of the new exemptions get through:
- X1: "The assigned checker, not only the implementer, records each manual result." The new parenthetical in `checkIndependentActor` accepts ", not only the implementer,", which includes the implementer.
- X2: "Each manual result is recorded by the assigned checker and by the implementer." `checkIndependentPassive` accepts the sentence once "by the assigned checker" follows the verb.

Under A8 both escape through the listed A4 exemption, so they would be Low. A possible addition: refuse "not only" in the parenthetical, and refuse a second "by the <author>" after the passive agent.

## Tests run (my own runs)

- Probes: run 20270102T095903Z-aafbe82ada6b-8eca, exit 0.
- Prompts: run 20270102T095929Z-aafbe82ada6b-51c4, PASS.
- Daemon launch tests under Bazel: `--bazel //packages/daemon/internal/daemon:daemon_test` filtered to the six launch tests, run 20270102T095906Z-aafbe82ada6b-c0b4. All six pass with no FAIL line. The run exits 3: 165 of 167 targets pass, and the other two, daemon_step_models_chain_test and notice_delivery_replay_test, refuse a test-name filter. This is the same as at d44e9e0e and 9cca4993, and this PR does not cause it.

## Temp files (left in place)

- /work/.tmp/session/rev22570b/probeaafb/ (zz_review_probe_test.go, lprobe_test.go, pod.sh), /work/.tmp/session/rev22570b/delta-aafb.diff, /work/.tmp/session/rev22570b/mergetree-aafb.txt.
- Logs: /work/.tmp/session/rev22570-probe-aafb.log, /work/.tmp/session/rev22570-go-aafb.log, /work/.tmp/session/rev22570-bazel-daemon-aafb.log, /work/.tmp/session/legion-remote-test-20270102T095903Z-aafbe82ada6b-8eca.log, /work/.tmp/session/legion-remote-test-20270102T095929Z-aafbe82ada6b-51c4.log, /work/.tmp/session/legion-remote-test-20270102T095906Z-aafbe82ada6b-c0b4.log.
- Worktrees from earlier rounds (detached, no edits): /work/src/legion-22570-review5, /work/src/legion-22570-review4, /work/src/legion-22570-review3.
