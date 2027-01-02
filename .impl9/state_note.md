# Where `unused-writes` stands (2 January 2027, 08:45Z)

**Heads, all on GitHub**
- The work, with `main` at `96c9a9aeadf` (it holds #11493) merged in: the newest commit "Merge main" in branch `scratch/INFRA-10507-implementer-9` (an ancestor of its head). All 19 conflicts are solved (`.impl9/m1.py`, `.impl9/m2.py` show how: both are applied, never run them again). **It was never compiled.** It descends from `legion/INFRA-10507.unused-writes`, which still stands at the old drafts (`dd349e0dc3`). No pull request is open yet.
- The three migrations have new numbers above the newest file of `main`: `20270102055100`, `20270102055200`, `20270102055300`. No migration of #11493 writes a function that they write.
- The deletions for `final-drops`: `20c337a96e` in `scratch/INFRA-10507-w2-writes`, without #11493. Notes for the joiner: `.impl9/uw_notes_final.md`.
- The drivers: `.impl9/` in the scratch branch.

**The job that builds each push**
- Run `20270102T083207Z-b28f92d7191c-a4c2`, pod `legion-rt-g4875-9wn57` on `theorem-us-central1`, namespace `builds`. It runs `.impl9/step.sh` at each push of the scratch branch, until one hour passes without one. Read it with `kubectl --context theorem-us-central1 -n builds logs -c test legion-rt-g4875-9wn57`.

**What the merge still needs**
- Files that #11493 brought or changed and that name what this branch removes. Search `main`'s changed files for the names in `.impl9/pat.txt` again. Seen so far: seeds of `session_projects_filled` in `cmd/dispatch-seed/inbox_reader.go`, `cmd/dispatch/dropped_schema_test.go`, `cmd/dispatch/twobuild_release_one_private_test.go`, `access/access_test.go`, `api/apitest/testserver/direct_post_ownerless_bounds.go`, `api/tests/conversations/agent_comments_test.go` (the rows still work while the table stands; the two-build tests need them for the older build); the line on `asks.RespellAnchor` in `packages/envoy/ARCHITECTURE.md`; `docs/site/.../running-dispatch.md` on `workflow_step_order` (that table stays).
- `uuid` in `api/apitest/testserver/post_writers.go` has one use left: check that the import is still needed.

**What the last finished round said**
- At `f8f3af084c`, `go build` of `packages/envoy` failed in one place (`cmd/dispatch/startup_database.go`), and `go vet` named that place and four test files. `c2c94bea4b` changes all five. No run has shown yet that they compile.

**What is not proven**
- Nothing ran to its end after `c2c94bea4b`: no build, no vet, no test, no Gazelle. The round at `449267b597` ended with its job, and its output is lost. The first step is a new round.
- The deletions were never compiled.
- `c-values-kept` has no result for this branch.

**Next**
1. Finish the merge (above). Leave `docs/moved_window_marks.go` alone, because #20148 changes `movedWindowsOwed`.
2. Run `step_full.sh` in a loop job (`loop_job.sh`): build, vet (also with the tag `multiprocess`), generated files, and the tests of `tests.txt`. Repair, and repeat until it is clean.
3. Push `legion/INFRA-10507.unused-writes`, open the draft pull request with `uw_body.md`, and link it on the issue.
4. Run `step_two.sh` for `c-values-kept`. Take the release that production runs then, and the newest one.
5. Run `w2_step.sh` for the deletions, and write their commit in the thread of comment `3750fafb`.

**It merges only** when the release with #21032 and the release with #22156 have each run alone in production, and `events_write_id` is valid there.

**For the architect**
- `dispatch_session_recorded` counts a session's event as a record, so a session with an event and no project pair passes for a full member, before and after this change. An act on an issue, a project or a document cannot cause it, because triggers write the pair in the same transaction. The rule stays.
- `legion/key-fill.sh` in `theorem-labs/agent-infra` asks for `server_process_session_recording`. Take that out there before the drop.
