# reviewer-11, INFRA-10507, task step-values, #20252

- Head under review: 12beca156b6d0536faecaab175ec4ed746991c8f, base 3ebb3a0cd4b1bbeca92ed38bd6216f2d10700a0f. The whole change is read. No finding holds the merge.
- Only `ci` at that head is open (run 53260867707). When it is green: put it in place of @@CI@@ in review-draft.md, submit_review approve with comments.json, tell the architect, handoff_complete.
- All cluster runs are read in their logs. c-values-kept is carried to this head by the architect (49975d60).
- q.sql: the read-only count of production.

## 2 January, 07:40Z

Approved at 12beca156b6d0536faecaab175ec4ed746991c8f, review 6588843656. Both ci attempts red, each on one other target; the architect asked for the approval on that and takes the green ci.

## 2 January, 07:45Z, before the pod change

- My part of the step is done: review 6588843656, and the review handoff version 4 (07:38:28Z). `declare_wait` answers `WAIT_NOT_OPEN_PHASE: completed`.
- At 07:41Z the task still stood in `reviewing`: the daemon's reading of 07:38:31Z had `mergeState: blocked` and `checkRuns: 0`. The architect knows.
- A new head comes from implementer-4: one commit that gives `dispatch_settings_readers_test` enough room for its databases. No merge of `main`, no program code, no migration.
- To do then: read that one commit, `git diff 12beca156b6d0536faecaab175ec4ed746991c8f <new head>`. If it is as described, the approval stands and no new review is needed. If it is more, write to the architect.
- I follow `notifications.github.cybermonklabs.legion.pr.20252`.
- The scripts `gcs.sh`, `own.py`, `stm.py`, `hunks.py` and `names.py` are beside this file.
