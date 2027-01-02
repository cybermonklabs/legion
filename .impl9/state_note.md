# Where `unused-writes` stands (2 January 2027, 08:20Z)

**Heads, all on GitHub**
- The work: `f817688b67` in branch `scratch/INFRA-10507-implementer-9` (an ancestor of its head). It holds `main` at `a57d659dc1` and descends from `legion/INFRA-10507.unused-writes`, which still stands at the old drafts (`dd349e0dc3`). No pull request is open yet.
- The deletions for `final-drops`: `20c337a96e` in `scratch/INFRA-10507-w2-writes`, with the work merged in. Notes for the joiner: `.impl9/uw_notes_final.md`.
- The drivers: `.impl9/` in the scratch branch.

**What the last finished round said**
- At `f8f3af084c`, `go build` of `packages/envoy` failed in one place (`cmd/dispatch/startup_database.go`), and `go vet` named that place and four test files. `c2c94bea4b` changes all five. No run has shown yet that they compile.

**What is not proven**
- Nothing ran to its end after `c2c94bea4b`: no build, no vet, no test, no Gazelle. The round at `449267b597` ended with its job, and its output is lost. The first step is a new round.
- The deletions were never compiled.
- `c-values-kept` has no result for this branch.

**Next**
1. Merge `main`. It holds #11493 (`1fa43df4aa`) now. Compare the migration numbers, and the functions, triggers and views that both sides write: git shows neither. Leave `docs/moved_window_marks.go` alone, because #20148 changes `movedWindowsOwed`.
2. Run `step_full.sh` in a loop job (`loop_job.sh`): build, vet (also with the tag `multiprocess`), generated files, and the tests of `tests.txt`. Repair, and repeat until it is clean.
3. Push `legion/INFRA-10507.unused-writes`, open the draft pull request with `uw_body.md`, and link it on the issue.
4. Run `step_two.sh` for `c-values-kept`. Take the release that production runs then, and the newest one.
5. Run `w2_step.sh` for the deletions, and write their commit in the thread of comment `3750fafb`.

**It merges only** when the release with #21032 and the release with #22156 have each run alone in production, and `events_write_id` is valid there.

**For the architect**
- `dispatch_session_recorded` counts a session's event as a record, so a session with an event and no project pair passes for a full member, before and after this change. An act on an issue, a project or a document cannot cause it, because triggers write the pair in the same transaction. The rule stays.
- `legion/key-fill.sh` in `theorem-labs/agent-infra` asks for `server_process_session_recording`. Take that out there before the drop.
