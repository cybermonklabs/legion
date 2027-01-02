# project-writes: what is left
- Outages: merge the head of #22782 that comes at about 08:20 UTC on 2 January (main joined, KeepNoRecoveryPoint gone), not bb6fdcb9e820. The two writes fit routing.ReplaysLost; every success keeps a point. Test a lost answer at the old and at the new address.
- After 4 Jan 20:00 the other four calls merge without the outages.
- The kit's next head: Policy.Internal becomes `Programs []Program`. Two refusals at the server's start: an operation with SharedKeysOf states the same AuthorizeStoredSuccess and the same SessionOwnsKey as the address whose keys it shares.
- #21731 (INFRA-7308) lands at about 11:00 UTC on 2 January: from then on `ci` fails for a server function that nothing in production calls. Text: dispatch://INFRA-2946/comment/c652231b-1022-4739-b5dd-e9dfd328f704
  - It moves routing.Recover to recover_testhooks.go (`//go:build testhooks`). Our outages call it: unless another operation with a Recovery landed first, rename that file to recover.go and take the line out of it and of its tests. That exact name.
  - After joining it: run //packages/envoy/checks/dead-code:deadcode_test on the cluster, for #22664 too if it is still open.
  - A function that stands before its first caller goes into <name>_testhooks.go with that first line, and its tests too.

# project-callers: the rule for an issue in `unread`
- Architect, 2 January: an issue in `unread` keeps the place that the daemon gives it today without an order from Dispatch, and never drops out of admission.
- `lineOf` (packages/daemon/internal/dispatch/project_work.go) already answers the whole line as unread when one issue of it stands in `ranks.unread`, as `POST delivery-rank` does today. So the line keeps its stored order. Still to write: a test of the daemon in which an issue of the line stands in `unread` after the 64 reads and is still admitted.

# The kit's `Programs`
- Join #22696's final head alone, never bdf04354942a (#22493) or 52c0db549213. Then `python3 -I programs.py <clone>` edits dispatchops. Check that the head holds a81f3478b34d.

# project-callers: the Codex tests (2 January 09:45)
- `codex_child_shell_test` and `codex_guard_routing_test` (`//packages/daemon/cmd/legion`) both have the tag `requires-userns`. On a build pod the first says `bwrap: Failed to make / slave: Permission denied`; the second runs a command through Codex's shell and gets no output. My branch changes no Codex file. They are red in `d-8` for the machine, and will be in `d-9`.
- Before the handover of `project-callers`: run `codex_guard_routing_test_shard_1..3` with `"$LEGION_REMOTE_TEST" --bazel ... --grade-docker` (without it the tool refuses the tag with exit 78), or cite CI at that head.

# The side-by-side run of project-writes
- BASE=add6ffa9a1cb7062b96f32bae714168e48bde5b7 (the kit's final head), HEAD_COMMIT=the head of INFRA-10582/project-writes-build. Send it when one of the two cluster places is free.

## From the first whole comparison (sbs3, 10:18 UTC on 2 January)

- Name in the pull request: a person's `PUT …/controller` with a `revision` that is no number was taken (200) and is now refused (400 `INVALID_INPUT`). In this repository only the daemon writes it (`packages/daemon/internal/dispatch/client.go`, `git grep` over packages/, plugins/ and scripts/), with a number, and the old code already refused another value of a daemon.
- `Vary` on a refusal: the same names; the new code sends the first two on one line. No caller reads a difference.
- A refused request at a second address: the key is inserted and deleted again inside the request, so no row stays.
- The world 10 entry with no difference is a pair whose times differ in form alone (`time_form`).
- Scratch base: d81c036da44741330d256b2e7bb1583d5b430cfe. The tool's pairing of `txid_current()` columns is in the writes' branch with its test, and belongs in the pull request of the writes.

## The second whole comparison (sbs4, 10:34 UTC on 2 January; report in pr/side-by-side-sbs4.md)

1157 requests in 14 worlds (11 with requests), base d81c036da4, head 45c54838e4. 43 requests differ:
- 37 are refused with 400 by both, with another code or text, or with another use of the request key (no row stays).
- 4 get 403 `PROJECT_SCOPE` where the base gives 400 `QUERY_KEY_UNKNOWN`: a session of another project with an unknown query key.
- 2 (requests 209 and 210) come from the scratch base's own refusal at the old address; 8be6fca640 takes that away.
So no request that the base accepts differs, but for the `revision` that is no number, which the scratch base refuses on purpose: the pull request states it beside the run.
Run it once more at the final head of the writes, with the new scratch base.

## After the callers' handover (2 January, 10:50 UTC)

- `writes7` passes: the lost answer of an outage, with both controls red, tests/legion:all and the side-by-side program's tests.
- The callers (1312523ae3) are joined into the writes without a conflict: df66ce9fd6 on INFRA-10582/project-writes-build. Not built yet. The next run on the cluster builds and vets it, best after the kit's new head is in.
- The draft of the description: pr/writes.md. Open places: @@SBS@@, @@NOT@@, @@CHAIN@@, @@RUNS@@, @@HEAD@@.
- #22782 has a new head, a3eead785c5050e15c29bf492f085f4e66ec0740 (11:10 UTC): it holds #22841, which checks a module's keyed write before its run. It joins the writes without a conflict (`git merge-tree` at df66ce9fd6). Join it with the kit's new head, in one run on the cluster. It does not hold #21731 yet: `recovery.go` stands without a build line.
- #22605: the three planted patches (issue-create-receiver-v1-only, -scope-no-refusal, -scope-skip-v1) are written anew at d8ecda75af on the train's g0102-5b; take that commit into #22605 if it joins main once more (g5b/make.sh <checkout> writes them).

## #22605, when the architect says that #22164 and #22814 are both on main (architect, 2 January 13:25 UTC)

Push nothing to #22605 before that. 4330ab2c1199 comes to main inside #22164; only the three planted patches of d8ecda75af57 are left. Then:
1. Join main into INFRA-10582/issue-create-returns; in a conflict take main's side.
2. Add the three files exactly as in d8ecda75af57: issue-create-receiver-v1-only.patch, issue-create-scope-no-refusal.patch, issue-create-scope-skip-v1.patch under scripts/e2e/testdata. The difference to main is these three files and nothing else.
3. Each applies to that tree with `patch --batch --forward --fuzz=0 -p1`.
4. Change title and description to what is left, push once, tell the architect the head. It is reviewed again. Then `READY #22605 <full head>` to the train.

## Dates of #23335 (architect, 2 January 13:11 UTC)
Aim: on main by 4 January 02:00 UTC. Last date: 4 January 23:30 UTC (the release is cut at 00:00). INFRA moves to the new daemon on 5 January between 03:00 and 08:00; the pod's disk is lost then.

## #23335 and the merge bot (architect, 2 January 13:33 UTC, plan version 30)
The merge bot takes over from the train on 3 January at the earliest and does not read the train's holds. Once #23335 is approved and has main as its base, and production does not serve /work, /held-tasks and /admission-block yet: make it a draft. When production serves them: mark it ready (this starts ci again) and send the READY.

## The three planted patches (architect, 2 January 14:01 UTC, plan version 31): replaces the section on #22605 above
#22605 is closed: its head is on main inside #22164. Push nothing to its branch. The three patches of d8ecda75af57 go into the pull request of project-writes, as a commit of their own. They fit once #22814 is on main too. issuekit.CreateIssue is on main, edited by INFRA-10403: read it there for the outages call.

## The slow daemon test, for the callers' description (2 January 14:15 UTC)
TestBlockedIssuesAreNotStartedAgainstScratchDispatch without a listener: in the failed run (fin3, ESC full.log) every other tree closed within milliseconds of "tree lingers"; the tree of -3 lingered at 13:44:39.702 and never closed, because its task-end notices (rows 356, 357) waited behind row 87, which no listener took. A notice that waits behind another keeps the close held (record/store.go taskFinishedHoldsClose; the files are those of the base). diag1: 25 of 25 passed without the listener, so the race is rare alone on a machine.
Checked at main 32c139cd9a4 (14:20 UTC): -scope-no-refusal and -scope-skip-v1 fit; -receiver-v1-only does not (route_api_v2_issues+post.go, hunk 1 at line 18), as #22814 (head d7af274045ed) is still open. Check again with `patch`'s own exit code once it landed.

## #22782 at e3db337bd27b (2 January 14:33 UTC)
Its only new commit joins main; its own change is as in a3eead785c, which the writes hold. So nothing to take from it. It shows what the next join of main costs the writes: conflicts in issuekit/issue_create.go, route_api_v2_projects_{key}_rank-order+get.go, legion_outage.go, route_api_v2_projects_{key}_legion-outages+post.go, issue_key_census/legion.txt and tests/legion/legion_outage_test.go (the create of #22605 as INFRA-10403 edited it: take main's create, keep the outage's operation). #21731 is not on main yet.

## What may differ (architect, 2 January 14:52 UTC; spec version 6, R3; plan from version 34)
Only four things; each with an example in the pull request; what a caller is told about a closed project goes on the issue alone.
1. A fault in the reading that gets 400 today becomes INVALID_INPUT, same status, and the text names the field. To check: the draft names CAP_EXCEEDED and QUERY_KEY_UNKNOWN too; each must be today's code for that fault, or go.
2. POST /api/v2/projects/{key}/delivery-rank: INVALID_INPUT in place of INVALID_BODY. Its file in routes/v2/refusalfaults/ goes with it. The change note names the new code.
3. Refused now: a member given twice; a member in the wrong letter case (INFRA-10470 builds it); a person's controller `revision` that is no whole number FROM 0 and not null (check that a negative number is refused, and that null is taken). The text says what it expects. Name it in the change note.
4. Of two faults, another may be named, where nothing is stored either way.
A handler's refusal after the reading keeps its code (INVALID_BODY at the outages, INVALID_PROJECT at the controller). Each refusal at the outages needs a `code`: the daemon drops an outage at a 400 with a code, and sends it again without one or at a 403.
