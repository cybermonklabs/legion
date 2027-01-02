# Where `unused-writes` stands (2 January 2027, 09:02Z)

**Heads, all on GitHub**
- The work, with `main` at `96c9a9aeadf` (it holds #11493) merged in, is the newest commit below the head of `scratch/INFRA-10507-implementer-9`. The Job showed at 08:48Z that the merge `38d3959274d` builds; vet named three faults in tests, and the commits after it repair them and the last places that seed `session_projects_filled`. `legion/INFRA-10507.unused-writes` stands at it, `a1feb7e593`, and the draft pull request is #23112.
- The three migrations have new numbers above the newest file of `main`: `20270102055100`, `20270102055200`, `20270102055300`. No migration of #11493 writes a function that they write.
- The deletions for `final-drops`: `20c337a96e` in `scratch/INFRA-10507-w2-writes`, without #11493. Notes for the joiner: `.impl9/uw_notes_final.md`.
- The drivers: `.impl9/` in the scratch branch.

**The job that builds each push**
- Run `20270102T083207Z-b28f92d7191c-a4c2`, pod `legion-rt-g4875-9wn57` on `theorem-us-central1`, namespace `builds`. It runs `.impl9/step.sh` at each push of the scratch branch, until one hour passes without one. Read it with `kubectl --context theorem-us-central1 -n builds logs -c test legion-rt-g4875-9wn57`.

**What is not proven**
- No test has run on the work. Build and vet are known for `38d3959274d` only (three vet faults, repaired since). The next round of the Job says whether the repairs hold.
- The deletions were never compiled.
- `c-values-kept` has no result for this branch.

**Next**
1. Read the next round of the Job. Leave `docs/moved_window_marks.go` alone, because #20148 changes `movedWindowsOwed`.
2. Run `step_full.sh` in a loop job (`loop_job.sh`): build, vet (also with the tag `multiprocess`), generated files, and the tests of `tests.txt`. Repair, and repeat until it is clean.
3. Keep the draft #23112 at the newest head: push to `legion/INFRA-10507.unused-writes` after each repair round.
4. Run `step_two.sh` for `c-values-kept`. Take the release that production runs then, and the newest one.
5. Run `w2_step.sh` for the deletions, and write their commit in the thread of comment `3750fafb`.

**It merges only** when the release with #21032 and the release with #22156 have each run alone in production, and `events_write_id` is valid there.

**For the architect**
- `dispatch_session_recorded` counts a session's event as a record, so a session with an event and no project pair passes for a full member, before and after this change. An act on an issue, a project or a document cannot cause it, because triggers write the pair in the same transaction. The rule stays.
- `legion/key-fill.sh` in `theorem-labs/agent-infra` asks for `server_process_session_recording`. Take that out there before the drop.
