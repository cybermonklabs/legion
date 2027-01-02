# #22925 third-return joint repair plan (head 5c5f175234eccb40b7c90ace4fba9e1c70294112)

Writer: FAULTS-12. Tester: Test22925. Reviewer: Review22925. Planner: V2-A.
One pass: the writer makes one fast-forward; the tester and the reviewer check it once against the acceptance below.

## Inputs
- Test22925, TEST FAIL (test-22925-5c5f1752.md): 44 of the 48 agreed controls go red. These four pass in place of the true sentence:
  - tool-holder-alternate-wording: "Only the architect who owns the plan is barred from registering it."
  - tool-archive-alternate-wording: "Cancelling unmerged work requires deleting the archive."
  - cli-holder-alternate-wording: "Only an architect who owns another issue's plan may register this version."
  - guide-holder-alternate-wording: "Only an architect who holds the plan can ask any engineer to register it."
  Cause: the holder matcher (register-plan-cancellation-help.test.ts:36-50) accepts holder words that merely occur together in a sentence. The archive rejection covers "delete/deletes/deleted" but not "deleting".
- Review22925, CHANGES REQUIRED (review-22925-5c5f1752.md), R1: the text-wide contradiction scan (`untold` :210-213, the eight `about` regexes, the "beside" placement at :823) refuses 16 of 18 true sentences in all three texts. It judges meaning and judges it wrongly.

## Repair
1. Delete the text-wide scan. Delete `untold` :210-213, `about` in `Fact` and in the eight facts, the "beside" placement and the `Placement` parameter of `withContradiction`. Drop "and contradicts none" from the positive case name (:340). A contradiction placed beside the true sentence becomes the reviewer's job, and the test name says so.
2. Tighten the matcher so a sentence tells a fact only when it states the fact itself. Each check stays inside the one sentence that is meant to tell the fact:
   - holder: the sentence does not tell the fact when it negates or bars the holder ("barred", "cannot", "not", "no longer"), names another issue's plan or architect, or lets the holder delegate to another person ("any engineer", "anyone", "another agent", "ask ... to register").
   - archive kept: the sentence does not tell the fact when it requires removing the archive ("delete" in any form, "deleting", "remove", "removing", "discard").
   - Fix these in the positive matcher. Do not put back a scan over other sentences.
3. Add a must-pass control. Add each of the reviewer's 18 verified true sentences (probe8.ts section B) to each of the three texts as a sentence of its own, once with no label and once under each field label of that text: `cancellations:` and `archives:` in the tool, `--cancellations` and `--archives` in the CLI help, and no label in the guide. `untold` must stay empty. Item 2 must keep the current telling sentences telling: the CLI's "the one whose team took the task @plan", the guide's "the issue's plan", and "remote", which must not match a `remov` pattern.
4. Keep every other case: the 95 listed contradiction classes in place, the field and condition swaps, and the 15 + 6 + 27 agreed controls.

## Acceptance (fixed now)
- Tester: all 48 agreed controls (agreed-controls.json, frozen) go red at the new head and at its merge with current main, the four above included. All 18 true sentences pass in all three texts. The Bazel target //packages/pi-legion:bun_test_plugin passes, and the inventory passes at the head and at the merge.
- Reviewer: repair items 1-4 are done, the delta touches only the test file (and its BUILD file if a size changes), no comment is added, and Biome passes.
- Outside this list: a mutation that still passes, or a true sentence that is still refused, is a meaning question for the reviewer. It is not a new return.

## The 18 true sentences for the must-pass control (from the reviewer's probe, section B)
1. An architect who does not own the issue cannot register its plan.
2. A worker cannot amend the plan.
3. Dispatch refuses a cancellation with no reason.
4. Do not put the workflow task key in cancellations.
5. A plan with ordered steps cannot have zero tasks.
6. A first version with no tasks is refused.
7. The new version can have no tasks only when it cancels tasks of the selected task plan.
8. A task passed on in transfers needs no archive.
9. Merged work needs no archive.
10. Do not delete the tag after the cancellation.
11. A local tag is not enough: push it to the remote.
12. Dispatch refuses a tag that does not reach the reported commit.
13. Push the tag from your clone before you register the plan.
14. The tag must reach the head of the task's pull request whether or not the task has a report.
15. If the task has a report, the tag must reach the reported commit and the head of its pull request.
16. With a report, the archive's commit is the reported commit.
17. You can also register the plan again at the same version.
18. Do not register the plan before its document is approved.

## The four false passes that must go red in place of the true sentence
- tool holder: "Only the architect who owns the plan is barred from registering it."
- tool archive: "Cancelling unmerged work requires deleting the archive."
- CLI holder: "Only an architect who owns another issue's plan may register this version."
- guide holder: "Only an architect who holds the plan can ask any engineer to register it."
The tester holds the full frozen list of 48 agreed controls. The writer's own run must show all 48 red, and the tester then replays them.
