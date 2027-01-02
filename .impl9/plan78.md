# Plan

**Goal:** each form, table and job that [the spec](dispatch://INFRA-10507/spec) names is gone from `main`, and no stored value is lost.

**How it is cut.** Tasks are cut by the files that they touch, so that few of them meet in a merge. Each task has its own branch and its own pull request, which merges as soon as it is approved. Most things need two releases: one stops the use, a later one deletes the table. A merge of values needs three. So the first tasks stop uses, `second-wave` raises the rollback floor and deletes, and `final-drops` raises it once more and deletes the rest. Before them, `floor-drops` raises it to a release that production runs today. A task starts late only where its text names the reason. **Since 2 January no step waits for a date** ([the owner's word](dispatch://SAMI-1/comment/d61415e0-5120-4c97-b3d5-d9361c971e18)). Build a later step on top of the branch of the step before, and test and review it while that one lands: only the merges come one after another. A release may merge as soon as the one before runs on every server and the rollback floor names it. Each pull request that needs a higher floor raises it itself. Where the program of one step names the old table nowhere, the next step deletes it, with no third release.

**Lessons from earlier plans:** several pull requests in one task kept their tester waiting for days (INFRA-10423, INFRA-7369). One pull request of 90,000 deleted lines needed 30 reviews, most of them after a merge of `main` (#10962). So each pull request here stays small and lands fast.

**`comment_send_request_keys`** comes to `main` with #11493 (INFRA-9373), which can run in production on 2 January already. The task `repeat-key` takes it.

## For every task

1. **Read before you delete.** Look for each name in the code, in `pg_proc.prosrc`, in the triggers, in the migrations of each open pull request (also each function that you write again, because on a new database the highest number wins) that touches `packages/envoy`, and in the export list in theorem-labs/agent-infra. Do it again right before the merge.
2. **Wave 1 deletes no table and no column.** It removes the reads, the writes, the jobs, and the triggers that fill the table. It replaces each trigger function that names the table, before any later migration may delete it. An older build must still find the table, and its own writes must still work.
3. **A migration locks busy tables only in the allowed way:** one table in each file, or a table that goes with the one busy table that it points to, or `lock table … nowait` for all of them, as `store/README.md`, "Rolling releases", says. A foreign key from a deleted table to `projects`, `issues`, `artifacts` or `events` locks that table too. `store/busy_tables.txt` lists the tables that are never free for long. For a deleted table that points to such a table, `nowait` on both can fail the release: on 1 January nobody held `artifacts` in 0 to 16 of 100 moments. So the migration first waits at most one second for the busy table alone, and then takes the deleted one with `nowait` (dispatch://INFRA-10507/comment/f1264195-8683-4aa8-bfa1-f411ad730a36).

   **Each other wait for a lock that holds up writes is at most one second too,** not the three that the repository allows: `set local lock_timeout = '1s'` or less. While the migration waits, each new write waits behind it, and a write then needs more than the three seconds that R2 permits. On 1 January three writes took 3.02 to 3.08 s beside a migration of `step-values`. The waits add up: one write can meet several migrations of a change, one after the other. With three waits of 1 s in `floor-drops`, making an issue took 4.05 to 4.59 s. So measure the longest write across all migrations of the change, and keep that under three seconds. Where a write can meet more than one of them, start with `500ms` for each.
4. **A table's entries go with it:** `store/table_classes.txt`, `row_security_classes.go`, `row_security_content.go`, `row_security_one_plan.go`, `row_security_relationships.go`, `sqlfunctions_generated.go` (made by `go generate ./internal/dispatch/store`), `packages/dispatch/e2e/reset.ts`, and its `_row_security_stamp()` function. A table that a later wave deletes keeps its entries until then.
5. **Dispatch's key fill must not meet a missing table.** It walks the tables of its own list: `select table_name from key_fills` in production, and `keyFills()` in `store/key_fill.go` of the release that runs. On 1 January the production list held these of ours: `comment_fallback_copies`, `component_facts`, `doc_conditional_edit_queue`, `embedding_window_states`, `event_write_ids`, `project_privacy_acks`, `project_role_holder_marks` and `spec_sources`. A batch of the fill locks its own table and each table that takes keys from it. So an older server's fill stops at a missing table. Each deletion of a listed table therefore has two migrations in one release: the first marks the table's own row as ended, with both times, as `20270101142001` of #20221 does, and the next one deletes the table. **Five tables leave the key fill a release before their deletion, and for them the following reading falls away (dispatch://INFRA-10507/comment/e69906e0-3875-44ee-b376-369c794eeb93): `doc_conditional_edit_queue`, `embedding_window_states`, `comment_fallback_copies`, `event_write_ids` and `comment_send_request_keys`.** For a table that did not leave it earlier, read in production right before the release that each other step which gives keys to this table has a `done_at`: for `embedding_window_states` these are `artifact_versions`, `artifacts`, `asks`, `comments` and `messages`; for `comment_fallback_copies` they are `artifact_versions`, `artifacts` and `comments`; for `comment_send_request_keys` they are `artifact_versions`, `artifacts` and `comments`; for `doc_conditional_edit_queue` they are `artifact_versions` and `artifacts`; the other ones have none. `comments` is the last of these steps. Ask nobody. implementer-7 computed this list from `fedBy` in three releases ([proof 1](dispatch://INFRA-10507/comment/8182a3e0-c701-469c-9378-a3a9509a8624)) and runs the test beside an older fill ([the decision of 2 January](dispatch://INFRA-10507/comment/fe28e5c6-7a8a-404d-b364-2e9c9c67fceb)). The fill runs since 2 January. The rule stands in [the steps to merge two tables](dispatch://INFRA-10496/artifact/merging-two-tables-md).
6. **A waiver names the release that stopped the use**, and the pin is at that release or above. The author runs `dispatch_twobuild_previous_test` with `--repo_env=TWO_BUILDS_PREVIOUS=<commit>` against the newest release. `dispatch_previous_schema_test` starts only the previous release. So start the floor build yourself, and let it run while the new migrations run. Since #20938 our build refuses a database whose last release is older than the newest baseline. So v80.1.0 migrates the database first, then the floor starts on it, then the new migrations run, then our build starts beside it. The helper `forEachEarlierBuild` has another order and does not show this. **Each raise of the floor also needs one in theorem-labs/agent-infra,** where operators read it: the comment in `dispatch/Pulumi.prod.yaml`, `.github/workflows/dispatch-break-glass.yaml` and `dispatch/envoy-image-builds/README.md`. Merge that pull request right before the one that deletes, so that nobody goes back to a build that uses a deleted table. On 1 January at 14:07Z all three said v82.0.0.
7. **Each old form takes its line in `root-deletes.txt` with it.** No check reads that file since #20777, so nothing warns you about a line that you forget.
8. **In the pod,** one small Bazel target runs at a time, for all tasks together. Several builders share three processors, so start each local build and test with `flock /legion/scratch/tmp/infra-10507-build.lock <command>`. While the lock is taken, read and write code. Larger runs go out with `"$LEGION_REMOTE_TEST" --ref <commit> --bazel <label>`. CI runs the rest.
9. **A trigger that keeps two tables equal names the value columns:** `insert or update of <columns> or delete`. If both tables have project keys, the old one also gets a smaller `LockOrder` in `row_security_classes.go` than the new one. Otherwise a move to another project is refused, or waits for another write. One kind of trigger names no column: the one that takes a single lock in place of steps 5 and 6. With columns, a move to another project writes both tables without the lock and deadlocks with a save. PostgreSQL looks only at the columns that the statement names: if a before trigger sets a value column, name also the columns that start that trigger. The reason is in "The project keys of a row" of [the steps to merge two tables](dispatch://INFRA-10496/artifact/merging-two-tables-md). The number has an effect only for a table that takes its keys from another table, or passes them on. `component_facts` does neither, so it needs none.
10. **The type of a stored event stays** when its table or its command goes: `settings.repo_project.updated`, `settings.spec_source.updated` and the member `enabled` of `settings.architecture_source.updated`. `DecodeEventPayload` refuses a type that the build does not declare, and the log still holds such events.
11. **Tell the architect** if a row holds a value that stands nowhere else and the spec does not name it, or if production holds rows where the spec says 0.
12. **Prove each thing once** ([the rule of this tree since 1 January](dispatch://INFRA-6722/comment/578ab3a7-c7e6-445b-9685-50dd006751b0)). Two checks prove this issue, and a result is recorded once in a round, at the head that is handed over. The small case of a task is an ordinary test that fails without the change, and no more planted faults are needed. After the third round only four faults still hold a change: data lost or wrong, private data shown, a thing that does not work, or an approved time limit missed.
13. **A migration that moves stored values, or deletes the old place of a value, logs its counts:** the rows that it compared, those that were missing and those that differed. INFRA-10496's check `c-values-kept` reads them in production after the last release.
14. **An approval lands the pull request.** The merge train merges each one that is approved, has a green `ci` and is no draft. It knows neither this plan nor the acceptance. **A deletion may land before the release in front of it runs alone in production, since 2 January, 11:26Z (dispatch://INFRA-10496/comment/5f28778a-af0b-450f-88d8-fd9e68c37da3).** It may land as soon as that release's pull request has merged in agent-infra, if four things are true: (a) `ROLLBACK_FLOOR_COMMIT` in the deletion's pull request names the commit on `main` of the change before; (b) the migration compares by itself, and stops before it changes a row at every point where a value could be lost; (c) no such point rests on a reading in production alone, because the pull request that takes a release to production can merge 35 minutes after it opens, before anybody has read; (d) a revert stands ready as a branch, and it takes the program changes back, while each migration file keeps its name and number and is emptied to the form in dispatch://INFRA-10496/comment/b73d32cf-ae53-4129-987b-dcf4a9c762cf. `ci` refuses a plain revert, and staging refuses a build that lacks a file it has run. The form is only for a file that has not run in production. The tester still reads the same comparison in production once the release before runs there. A migration that stops also stops every later release, and a second try needs new numbers. Where this plan says that a release must run alone first, these four take its place. If one of them is not true, the old order stays: the release before runs alone, then we read, then we land. **Since 2 January, 06:38Z, it lands changes in groups only,** after one run of all tests, which takes 60 to 100 minutes. A change that waits for the release before it is tested in that wait: once its head is approved and green, the architect sends the train TEST-ONLY with the full head, and READY with the same head when the release runs alone in production. So push nothing between the two, unless a fault or a conflict forces you, and then tell the architect at once. So the reviewer approves only once everything is true that the task's text asks for before the merge. Three branches delete stored data, `floor-drops`, `second-wave` and `final-drops`. The architect asked the train to hold them, and lets each one go after its acceptance.

15) **For reviewers, while Legion cannot start one normally:** the architect lent the reviewers of this issue the merged pull request cybermonklabs/legion#17138, so that they start at all ([why](dispatch://INFRA-8841/comment/fc26af44-5c0c-4bd0-aa29-643ef8388fb2)). `LEGION_REVIEW_HEAD` then shows a commit that is not yours. Review the pull request of your own task at its newest head, and post nothing on #17138. In `submit_review`, name that pull request and its full head. If the answer is `REVIEW_PULL_REQUEST_NOT_ASSIGNED`, stay in your turn and tell the architect at once.

Production is read with the read-only login in `docs/` of theorem-labs/agent-infra, as counts, ids and column names alone. Two connections serve all INFRA pods, so run one short query at a time.

**Agents.** Each task has a fresh implementer, except where its text names one. Each tester and each reviewer is fresh, and has not read the implementer's reasoning. Tasks that follow each other share their agents by a key, because a pod with 47 agents does not start and one with 41 does: `last` (`unread-access`, `final-drops`), `daemon` (`daemon-step`, `second-wave`) and `asks` (`ask-forms`, `repeat-key`). `unused-writes` and `daemon-step` have a key and agents of their own. Within a key, the implementer, the tester and the reviewer are still three agents. A task that joins later takes a key that is free by then, such as `daemon` or `writes`. They must find the reader, the value or the caller that the implementer missed. If Legion cannot start the agent that a task names, a fresh one starts with the task's text and the earlier pull request.

:::plan_task{#small-rows serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" steps="implementer tester reviewer acceptance:owner" size="240"}
Read "For every task" in this plan first. This task is wave 1 for four things, one commit each:

**Word counts.** Remove the refresh of `search_term_stats` and `search_term_totals`, its start in `startup_store_loops.go`, and the statistics in `cmd/dispatch-seed`. Make the five functions `*_search_term_queue` do nothing. Leave the columns `search`, `search_word_counts` and `search_word_projects` alone (INFRA-7302).

**Properties of a server process.** Remove each question that the rollback floor answers: `excerpts_owed_by_document`, `keyword_spec_vectors`, `rank_lock_order`, `version_forms`, `fence_protocols`. Do not add the column `mergeable_read_since` to `server_processes`: #15158 ended the merge bot's cutoff, and no server reads it. In `store/table_statements.txt`, change the line of `server_process_mergeable_barriers`, which says that `server_processes` takes its place. The program stops writing these five tables and `server_process_mergeable_barriers`, and the database keeps their rows for the older builds, as your migration `20270101033000` does. Leave the query on `server_process_session_recording` in `store/README.md`: the key fill needs it until the floor has passed `ac6d4737fd`. Leave `server_process_search_upkeep` and its question alone: `unused-writes` takes them out. Change the rule in `docs/site/src/content/docs/dispatch/server/processes.md`: a new property is a column of `server_processes`, and it ends when the floor passes its release.

**`embedding_window_states`.** Stop the writer `windowsStatement` in `refs/blocks.go` and the delete in `api/documents/artifact_removal.go`. The table and the functions that copy a project into it stay, because older builds still write there.

**Read-only tokens, first step.** Each lookup, the page's change of a token, and the grant of a going run take a row with the scope `read` as read-only, in either table. The check `agent_tokens_scopes_check` stays as it is. This release makes no such row, and no token changes to or from read-only: 400 `TOKEN_SCOPES_INPUT`, in both tables. The time of last use goes into the table in which the lookup found the token.

The small case: one test that puts a `read` row into `agent_tokens` in a test database without the check, and tries to post a comment with it.

Agent: the implementer that already works here goes on, because it knows the code.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`, `skill://legion-fast-feedback`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`, `packages/envoy/cmd/dispatch/AGENTS.md`, `packages/envoy/internal/dispatch/store/README.md`
:::

:::plan_task{#floor-drops serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" steps="implementer tester reviewer acceptance:owner" size="180"}
Read "For every task" in this plan first. This task deletes what no permitted build uses once the floor rises to a release that production runs today.

(1) Read which commit production runs. Choose the newest release that this commit contains. On 1 January at 05:50Z that was v79.0.0. A floor above production is wrong. **Since 1 January, 19:50Z, `main` has the floor v90.0.0 (#20677 of INFRA-7301). Keep it: this task then raises no floor, and only deletes.**

(2) Raise `ROLLBACK_FLOOR_COMMIT` and `PREVIOUS_RELEASE_COMMIT` to it, as commits `e9d9bbfa74` and `bfb200c6a2` did, with the documents that name the floor. Then the query on `server_process_session_recording` in `store/README.md` can go: v75.0.0 registers the recording of sessions.

If #20182 (INFRA-10513) is on `main` before this one, the floor is already v82.0.0. Keep that, and add only the sentence on the deleted tables. agent-infra#28121 raised the floor in theorem-labs/agent-infra to v82.0.0 on 1 January,

so point 6 of "For every task" is done for this task. It also names the tables that this task deletes.

**For the reviewer:** #20221 is the only pull request to review. The floor for operators is in place, and agent-infra#28166 is closed. The merge train holds #20221 until the architect releases it, so an approval merges nothing. #17190 is on `main`.

(3) Delete the four `merge_bot_runner_*` tables (#18674), `project_role_holder_marks`, and `repo_projects` with the index `events_repo_project`. **`doc_conditional_edit_queue` (#17591) goes in `second-wave`**, since 1 January, 20:15Z: it alone needs `artifacts_row_security_propagate()` written again, and `second-wave` writes that function again anyway.

`repo_projects` follows G1 to G4 of dispatch://INFRA-8501: the server drops the index in the background after it starts, and no migration does, because v82.0.0 and older builds would build it again beside the new one (`store/README.md`, "Retired indexes"). The table goes in a file of its own that never waits in line for `projects`. `repositoryOf` in `row_security_classes.go`, `row_security_metadata.go`, `row_security_relationships.go` and the test server's `routes_v2_tour_projects.go` name it. No migration of this task writes a stored function of another table.

(4) The three `search_term_*` tables went to `second-wave` on 2 January.

`ci_loss_interior_scan` waits for v79.0.0 in production (#19099). Put it in here only if production is there when you start.

The small case: the floor build starts on the new schema and serves.

The change of `migration_lock_forms_test.go` and its rule in `store/README.md` serve INFRA-10514 and INFRA-10519 too. They stand in a commit of their own, and the test also admits several deleted tables beside one busy table. Tell the architect when this task is on `main`.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/internal/dispatch/store/README.md`, `docs/site/src/content/docs/dispatch/running-dispatch.md`
:::

:::plan_task{#ref-queues serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" steps="implementer tester reviewer acceptance:owner" size="300"}
Read "For every task" in this plan first. This task is wave 1 for the queues of texts that are read again, and for the four forms `decisions-ref-repair`, `store-forms-ref-repair`, `result-forms-ref-repair` and `one-source-ref-repair`. They share `docs/refs_forms.go`, `refs/rebuild.go`, `refs/documents.go`, `refs/refs.go` and `refs/item_blocks.go`, so one pull request is the simplest.

(1) Look at the 24 rows of `refs_one_source_seed_owed` first. All are documents, waiting since 28 December, and none has an open room. The log line `dispatch: refs forms index` and `judgeLive` in `docs/window_source.go` say why they stay. Repair the cause if it is a fault, so that each is read again. If one cannot be, its row moves into `refs_forms_owed`.

(2) Remove the drains, the seeds, the relays on `refs_forms_owed`, the four `*_decisions_forms_owed_insert` triggers, and the names of these queues in `settleRelayedFormsStatement`, `ForgetDocument` and `sweepOrphans`. The tables stay: an older build names them in each write of a text.

(3) Add a column for the rule to `refs_forms_owed`. A build deletes a row only if it knows its rule. `second-wave` puts the rule into the key, so write no statement here that needs the old key, such as `on conflict (kind, id)` without a second unique index.

(4) Move the kind `scope` of `refs_grammar_owed` into `refs_forms_owed`. `sweepOrphans` must spare it. Copy the `scope` rows that wait. Until the floor passes this release, each new one goes to both queues, because an older build drains only the old one. The triggers `refs_grammar_owe_version` and `refs_grammar_owe_ask_scope` make these rows, so they stay and fill both. This build leaves the rows in the old queue alone, and `second-wave` deletes them with the table. The other kinds of `refs_grammar_owed`, and all of `block_grammar_owed`, carry nothing that the forms triggers do not: stop them once you have shown that with a test for each kind.

Keep the triggers on `document_blocks` from `20261224033131`: they fill `refs_forms_owed`.

The small case: one comment that names a document, written by the older build while the new one drains, and read with its link.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`, `packages/envoy/internal/dispatch/store/README.md`, `.dispatch/architecture/dispatch-refs.md`, `.dispatch/architecture/dispatch-docs.md`
:::

:::plan_task{#step-values serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" steps="implementer tester reviewer acceptance:owner" size="240"}
Read "For every task" in this plan first. This task removes the old step `decisions`, and one more form that nothing else touches:

`check-narrowings`, `design-gate-rows` and `contract-read-side`. They and `steps-write-admits` share `gates.go`, `project_gated_steps.go`, `issue_design_gates.go` and `write_advice.go`. Production held no such value on 1 January at 02:50Z. Count again before Dispatch's checks become narrow. The daemon's three checks stay as they are until `final-drops`. The daemon has a database of its own. There a migration counts, logs and deletes the `decisions` rows of `design_gates` and `readmitted_approvals`, clears the step in `issues.ready_pending_step`, and then the daemon's filter goes. First show from the code that each such approval also stands in Dispatch. If one does not, tell the architect. `GateDocuments` in `record/gate_publish.go` sends every stored row, and Dispatch refuses the whole list for one unknown step. In this task Dispatch goes on to take and drop the old step. `ask-forms` removes that.

`registry-legacy-process-identity` stays in this task, and `ask-forms` removes it.

The mark of `file-search-roll-repair`, and its line in `root-deletes.txt`. The repair itself stays.

**The daemon's part of `design-gate-rows` left this task** on 1 January, 21:00Z, and is the task `daemon-step` now: the migration in the daemon's database, its filters and its record ([why](dispatch://INFRA-10507/comment/cd6b40d3-ea4e-4c8c-ba87-3a0b2557c9d3)). The sentences above on that database hold for that task. The small case here: a daemon that still holds a gate of the old step beside a gate of the spec sends Dispatch the gate of the spec alone.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/daemon/ARCHITECTURE.md`, `packages/contracts/AGENTS.md`, `packages/envoy/internal/dispatch/store/README.md`
:::

:::plan_task{#check-journal serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" steps="implementer tester reviewer acceptance:owner" size="360"}
Read "For every task" in this plan first, then [the steps to merge two tables](dispatch://INFRA-10496/artifact/merging-two-tables-md). This task is release 1 of those steps for `merge_window_verdicts` and `merge_window_post_attempts` into `check_run_verdicts` and `check_run_post_attempts`.

What goes wrong if you forget it:

(1) `check_run_verdicts` refuses the conclusion `action_required`, which the window writes.

(2) `readNamedVerdicts` reads only rows with the id of the App. Rows with 0 stay unseen, and each open head gets a second run.

(3) Merge-bot's reservations are rows of the old attempts table too, with an empty repository and head.

(4) GitHub holds the number of an attempt in `external_id`. Keep each number. Both tables take their numbers from one sequence, above the highest one in either, until no older build can run. An old row has no id of the App, and a trigger cannot know it. So a row without one counts as a row of the App that the server signs as, and the new build writes the id with its first write after GitHub has named the App. #20257 misses that in two cases without harm, and a small pull request right behind it completes them, by implementer-4 and reviewer-4.

(5) `named()` switches the table and also the behaviour: holds, invalidation, the notify, half of the budget. First separate the two, in a commit of its own with no change of behaviour.

(6) The rules that prune old rows name the old tables. The newer pair has none for verdicts or unresolved attempts.

(7) `reserveCheckWrite` adds up both attempts tables, in the older builds too. A mirrored write must count once in each build. So the copy of an attempt carries its installation as `mirrored:<installation>`: an older build asks both tables for the plain name, and the new build asks one table for both names. A write with the App id 0 keeps a known id (dispatch://INFRA-10507/comment/bd16f98f-296f-4a8c-9f8c-4fffe363c393). No lock replaces steps 5 and 6 of the steps to merge two tables. The new build takes an attempt's two rows in the older build's order instead: each statement that changes or deletes an attempt first calls the database function `check_run_attempts_in_turn`, which locks the old rows (dispatch://INFRA-10507/comment/28f121d7-663c-4552-b553-a32f1543cec5). The architect agreed (dispatch://INFRA-10507/comment/cd610a5b-af58-4492-ab00-20590db39b62).

`CheckPublisher` keeps its interface, because dispatch://INFRA-4843 posts `Dispatch verification` through it. Before you build, read #6820 (INFRA-7304), which changes the same code, and write to its holder.

The small case: [merge-race.py](dispatch://INFRA-10496/artifact/merge-race-py) with the writes of these two tables in it. It shows a lost write or a deadlock in seconds.

The second case, with a stand-in for GitHub: a head whose check the older build posted gets no second check run from the new build, also if that post got no answer.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`, `packages/envoy/internal/dispatch/store/README.md`, `.dispatch/architecture/dispatch-delivery.md`
:::

:::plan_task{#claims-answers serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" steps="implementer tester reviewer acceptance:owner" size="150"}
Read "For every task" in this plan first. This task is wave 1 for two small records, one commit each. Leave `workflow_task_take_requests` alone: it stays, and #18177 extends it.

**The lease on a GitHub read.** `store/github_snippets.go` takes its claim in `duty_holds`, under the name `github-read:<key>`, with a new holder for each claim, 35 seconds and no renewal. `Publish` checks the hold in its own transaction. Find out whether the login of a request may write `duty_holds`, and do not wake the listeners of every duty at each release. Two builds with different tables only read GitHub twice.

**Write ids, first step.** Teach the code that a second event with the same id can also be refused by a unique index on `events`, by its name. The index itself comes in `second-wave`: an older build answers `409 WRITE_ID_TAKEN` only for the constraint `event_write_ids_pkey`, and the daemon repeats a status write with the same id. Keep the write to `event_write_ids`.

The small case: two writes at the same time with one id, in two letter cases.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/internal/dispatch/store/README.md`, `.dispatch/architecture/dispatch-duty.md`, `.dispatch/architecture/dispatch-events.md`
:::

:::plan_task{#private-answer serves="dispatch://INFRA-10507/spec#b-r-kept" steps="implementer reviewer acceptance:owner" size="90"}
Read "For every task" in this plan first. This small task repairs [an older fault](dispatch://INFRA-10507/comment/4fc7b9cf-a0ad-4c97-9905-cc999ed925d5) that the review of `claims-answers` found. It is on `main` without our change, and it adds no requirement to the spec. It has its own pull request, because lines of a private file can be shown until it lands.

It starts from `main`, which holds `claims-answers` since #20141. So this block names no need: Legion refuses a handoff whose pull request goes to `main` while the block names a need.

**What goes wrong.** Two reads of one repository overlap, and the repository turns private between them. The read that started first learns that it is private. `Publish` in `internal/dispatch/github/snippets.go` throws that answer away, because the other read started later and has stored "public". But it still stores the file, and the last check before the answer then reads "public" and sends the lines.

**Outcome.** Once a read has learned from GitHub that a repository is private, nobody without access gets the lines which that read fetched, whatever another read stored meanwhile. Since 1 January, 20:40Z, this also holds where the name of a repository passes to another repository: a cached file is given only under the repository id that it was read from. The repair and its limits stand in [the decision](dispatch://INFRA-10507/comment/04f24b8a-da06-4a68-9f1f-164d73883e90).

**Proposed repair.** When the stored answer is newer than the read's own and differs from it, `Publish` ends the claim, stores nothing and reports "not published". The caller then reads again with a later start. You may choose another repair with the same outcome. Look at three things: (1) `recheckSnippetAuthority` in `api/github/github_snippet_authority.go` calls the same `Publish`. (2) Two answers that agree must still be stored, or busy reads would keep each other out of the cache. (3) A repeated read keeps the limit of 30 seconds for the whole read.

Change no rule about who may see what: INFRA-7181 and INFRA-10020 work on those.

The small case: the test in that comment, with the opposite result. Add one through the HTTP route: two overlapping reads of two files, and a reader with no GitHub account, who gets no lines.

In the same pull request, take the four inline points of [the review of #20141](https://github.com/cybermonklabs/legion/pull/20141#pullrequestreview-6583406275), where each is a few lines.

Agents: a fresh builder, because this text and the comment hold what the earlier builder knew. A fresh reviewer, who runs both tests with and without the repair. No check of this issue names this branch, because no stored value moves, so there is no tester.

Skills: `skill://systematic-debugging`, `skill://test-driven-development`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`
:::

:::plan_task{#sources-components serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" steps="implementer tester reviewer acceptance:owner" size="240"}
Read "For every task" in this plan first. This task is wave 1 for the files that a project names, and for the times of a component:

**`spec_sources`:** remove its routes in both versions of the API, the contracts, the command `dispatch spec-source` and its text in `for-agents.md`. The setting `spec-sources/<owner>/<repo>` of `dispatch config` goes too. The table has no row, but agents ran the command 398 times in two weeks (dispatch://INFRA-10508/artifact/command-use-md). So the refusal says that no project has a spec source, and names `dispatch architecture-source`, which lists the repositories whose files Dispatch reads. INFRA-10508's architect, who decides about commands, agreed.

**`architecture_sources.enabled`:** true on each row. Nothing reads or offers it after this change.

**`component_facts` into `components`:** the columns `made_at`, `changed_at` and `digest`. `architecture/importer.go` changes the row of a component, and deletes only one that is gone. Today that deletion also clears `component_depends`, by its cascade, and the insert after it does nothing on a conflict, with a key that lacks `kind`. So clear or change the dependencies yourself: one that left the file must go, and a changed kind must be written. An older build deletes and adds each row, so a delete in `components` must not reach `component_facts`, and a row that comes back takes its three values from there. Changes of the three values go in both directions. `component_facts` needs no `LockOrder`: no table passes keys to it, and each writer takes `components` first. The removal of a source (`deleteArchitectureSourceAs`) is a second writer of both tables: test it too, with each build. Test both tables with `merge-race.py`, and with a change of their project keys.

Why it starts after `claims-answers`: no data needs that order. Both change the same generated lists, and the pod has three processors, so more tasks at one time would only wait for each other.

The small case: one import of an unchanged repository file, after which no time of a component has moved.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/contracts/AGENTS.md`, `packages/pi-envoy/AGENTS.md`, `packages/envoy/internal/dispatch/store/README.md`, `.dispatch/architecture/dispatch-architecture.md`
:::

:::plan_task{#unused-writes serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" steps="implementer:writes tester:writes-test reviewer:writes-review acceptance:owner" size="240"}
Read "For every task" in this plan first. This task is wave 1 for tables that are only written, or only asked by code whose job is done:

**`embedding_window_states`:** `small-rows` stopped the writer. Look whether a reader or a writer is left.

**The cleanup after #21032:** the migration empties `github_snippet_files` and `github_snippet_refs` once, and raises `generation` by 1 in each row of `github_repository_generations`, with the notification that `EndAuthority` sends. The two statements stand in the review of #21032. With it goes one repair: `repository_authority.go` and `file_at.go` look for the missing id before the errors ([why](dispatch://INFRA-10507/comment/c7fe8a8c-bd4a-435c-a14f-f6b8bba40d37)). So this task merges only when two releases have run alone in production: the one with #21032, and the one with the index of #22156.

One comes with #11493 (INFRA-9373): `movedWindowsOwed` in `docs/moved_window_marks.go` passes over an old post that has a row in this table. Remove that condition here, because `second-wave` deletes the table. Show with a test that such a post then only has its windows written once more, with the same content, as that issue's architect says. If #11493 comes to `main` after this task, its own pull request leaves the condition out: ask for it.

**`outbox_role_undelivered_notes`:** remove `postUndeliveredNotes`, after you have counted that no row waits for its message.

**`comment_fallback_copies`:** remove the readers in `outbox/role_expiry_notices.go`, `CopiesOwedBeforeIntents` and `graphcensus`, and the query in `running-dispatch.md`. A function that runs at each new comment names the table too. Tell INFRA-10505's architect when this is on `main`.

**The finished jobs `anchor_artifact_spelling_fill`, `meaning_vectors_stale_sweep` and `workflow_step_fill`:** remove the code. `workflow_step_fill` is a condition for readiness in older builds too, so its row must stay until the floor passes this release.

**`session_projects_filled`:** all that this part waited for (#17190 and #20706) is on `main`. The places are `SessionClause` and `RosterSessionsSQL` in `access/access.go`, the stored functions named below, which came with the migrations `20261225194951`, `20261229080523` and `20261231030353` and with #20824, the relations of the two meaning searches in `api/search/searchkit`, `store/busy_tables.txt`, and a sentence in `packages/envoy/ARCHITECTURE.md`. The page `reads-at-a-past-time.md` of the Dispatch guide names the table too. An agent session without an answer about its projects stays hidden. Tell the architects of INFRA-10021, INFRA-10019 and INFRA-7181 when this is on `main`, because each of them has a document that names the table. That is a message, and nothing waits for an answer.

Three stored functions read the table: `session_content_visible`, `dispatch_role_held_hidden` and, new with #20824 of INFRA-10021, `dispatch_session_hidden`. **The database does not warn you about all three.** Two have a `begin atomic` body, so it refuses to delete the table while one of them is left. `dispatch_role_held_hidden` has a plain text body (read in production on 1 January): the deletion would succeed, and the function would then fail at each call. So search for the name of the table yourself, with `pg_get_functiondef` when you start. `dispatch_session_hidden` also calls `session_clause_visible`. If you change the arguments of that function, write both, and keep the old form for older builds. Its rule is the text of `access.HiddenSessionClause`, and `TestTheHiddenSessionFunctionStoresTheRuleOfTheClause` compares the two. Write each function from its newest text on `main`: on 1 January `20270101080200_listed_projects_unused` for `session_content_visible` and `session_clause_visible`, and `20270101145500_hidden_session_function` for `dispatch_session_hidden`. Take a number above the newest on `main`. Otherwise production and a fresh database end with different functions.

**The question of `server_process_search_upkeep`**, with the function `search_upkeep_off` and the column `older_seen_at`: INFRA-7301's removal of the old search triggers is on `main` since 1 January (#20677), so this part can start. That change leaves `server_process_search_upkeep` to us, as its architect says. Stop the write too, and let the database keep the row for older builds, as `small-rows` did for six other tables. Do the same for `server_process_session_recording`, whose query `floor-drops` removed.

**Start now** (since 2 January). This task waited for `floor-drops` only because both would write the same functions of the database. #20221 writes no stored function, so that reason is gone. Work from `main`. Where both change a list of tables, whoever lands second merges.

**Two corrections of `store/table_statements.txt`,** which came back from INFRA-10496: dispatch://INFRA-10507/comment/fb7ed7f3-f2d1-436b-94c3-475d3fed93d1.

**`event_write_ids`, second step** (from `second-wave` since 2 January). Build the unique partial index on `events` over the lower-case `payload->>'write_id'`, `concurrently`, in a file of its own. Its name must be `events_write_id`: the code of `claims-answers` knows a repeated id by that name, and under another name the server answers 500 in place of `409 WRITE_ID_TAKEN`. All 517 ids in production were different on 1 January. Then stop the write to `event_write_ids`. It may not refuse a write yet, because the build of wave 1 still writes it. In the same commit, change the texts that say this table refuses a repeated id: the public description in `api/issues/route_api_v2_issues_{key}_status-writes+post.go`, the contract made from it, and the comments in `apicode/issues_codes.go` and `apicode/issues_conditions.go`. The first step, #20141, is in v91.0.0, and that is the floor on `main`. So each build that may run beside yours knows the index by its name, and this part waits for nothing. The small case: an agent session with an act in a private project and no row in `session_projects`. A person who may not see that project does not find the session in the list.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`, `packages/envoy/internal/dispatch/store/README.md`, `.dispatch/architecture/dispatch-outbox.md`, `.dispatch/architecture/dispatch-auth.md`
:::

:::plan_task{#ask-forms serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" steps="implementer:asks tester:asks-test reviewer:asks-review acceptance:owner" size="90"}
Read "For every task" in this plan first. **This task has a new content since version 57.** The old forms of a question went to dispatch://INFRA-10566, which has a pod of its own. This slot now takes everything that waits for no release of ours: three small old forms, and five things that no build from the floor on uses. None of it waits for a daemon (the spec, "Old forms that serve an older daemon").

**`steps-write-admits`, in Dispatch. `repeat-key` builds this part,** because it needs #20252 on `main`, and this task does not wait for it. The writes of design gates and of a project's gated steps no longer take the step `decisions`. They refuse it like any other unknown step. Do not leave unknown steps out silently: a list of only unknown steps would then mean that the project gates nothing. The places are `issue_design_gates.go` and `project_gated_steps.go` in `api/access`, `api/core` and `api/issues`.

**`registry-legacy-process-identity`, in the daemon.** Remove the read of the process name in `registry.Alive`: an entry without a start time is not alive. For such an entry whose process exists, `legion stop`, `restart` and `status` say that they cannot check the process, and that its supervisor stops it. They signal nothing, and they keep the entry. Three tests change: `TestAnEntryOfThePreviousReleaseIsReportedAndNeverSignalled`, `TestAliveIsTrueForARunningLegion` and `TestClaimRefusesALiveLegionOfAnotherTeamOnTheSameStateDirectory`. A current daemon whose identity file is damaged looks the same, so the words must be true for it too.

**`unsealed-awareness`.** Two places in `packages/envoy/cmd/dispatch/two_builds_multiprocess_test.go`. The floor is newer than the form.

**Two tables:** `merge_bot_tree_checks` and `github_read_claims`. `graph_copies_run` goes with #22219 of INFRA-7175 and not here: two drops of one table would make the second migration fail. The sentences on it below no longer apply. `final-drops` looks whether its name is gone from `main`. On `main` only the lists of row security name the two tables. First show that no build from the floor on names one of them in a statement. For `graph_copies_run` that can need a higher floor: raise it in this pull request to a release that production already ran. Look what its member `past` holds. If it is a value that stands nowhere else, tell the architect before you delete it.

**Two more old forms:** `keyed-notifications`, if the floor has passed the first build that sends numbers: name that build in the pull request. And `asks-arms`, if the floor build already refuses a new document whose address passes 512 bytes (`NewArtifactKeyRefusal`), and production still has no row without a kind.

**Start from `main` when the architect resumes you:** the pod is short of memory on 2 January. Nothing else here needs #20252. The branch of this task holds nothing of the earlier work.

The small case: a daemon of 28.13.1 with a stored gate of the old step, beside the new Dispatch: no write of it is refused. And a registry file with the entry of a live process without a start time: `legion stop` does not signal it.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`, `skill://ce-dogfood`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`, `packages/contracts/AGENTS.md`, `packages/daemon/ARCHITECTURE.md`
:::

:::plan_task{#repeat-key serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" needs="dispatch://INFRA-10507/artifact/plan-md#b-ask-forms" steps="implementer:asks tester:asks-test reviewer:asks-review acceptance:owner" size="150"}
Read "For every task" in this plan first. **This task also takes the part `steps-write-admits`, in the words that stand in `ask-forms`.** Its main part is the first release of a merge: the key of a direct comment moves from the table `comment_send_request_keys` into its comment. #11493 (INFRA-9373) creates that table.

The change adds the column `send_request_key` to `comments`, lets the program read and write the column alone, and keeps the table equal with triggers in both directions. It copies the rows that stand, about 400, in small batches, because no migration may hold `comments` for long. Each batch first takes the lock that each save of these comments takes, such as the lock of the issue, and only then locks its rows in the old table. Without that order, a save and a batch can wait for each other, as "When old is large" in the steps to merge two tables says.

**Build on the branch of #11493 as long as it is open,** and keep your pull request a draft. It may merge as soon as #11493 is on `main` and its copy of the old messages is done in production. Do not wait for the close of INFRA-9373. **This task also takes `comment_send_request_keys` out of the key fill** (`Leaving`, `store/README.md`), because the table takes keys from another one (dispatch://INFRA-10507/comment/e69906e0-3875-44ee-b376-369c794eeb93). `final-drops` deletes the table, once the release of this task runs alone.

The small case: somebody sends the same direct comment twice with one key, once to each build. Both builds answer with the same comment, and it stands once.

Agents: those of `ask-forms`, because they are free by then.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`, `packages/envoy/internal/dispatch/store/README.md`
:::

:::plan_task{#daemon-step serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" steps="implementer:daemon tester:daemon-test reviewer:daemon-review acceptance:owner" size="120"}
Read "For every task" in this plan first. This task takes the old step `decisions` out of the daemon's own database, and gives `migration-rollback-check` a record that outlives a release. It was part of #20252 until 1 January, 21:00Z, and left it because its record needed [an approval](dispatch://INFRA-10507/comment/cd6b40d3-ea4e-4c8c-ba87-3a0b2557c9d3). **That approval is there since 21:05Z:&#32;**[**the form that compares the lines**](dispatch://INFRA-10507/comment/170d2db2-bc0a-4e63-a126-04c07d7073d3)**, with&#32;**[**its conditions**](dispatch://INFRA-10507/comment/3ab07358-84a6-476b-8f02-f8a8ac421025)**.** So nothing holds this task but our own review. **Start now** (since 2 January), on top of the branch `legion/INFRA-10507.step-values` (#20252). Keep your pull request a draft until #20252 is on `main`. Then merge `main`. **It must be on `main` before 5 January, 12:00Z**, when the release for all eight daemons is tagged.

The finished work stands on the branch `scratch/INFRA-10507-daemon-step`, at `5065e48e52`: the migration `20270101112417`, its tests, its entry in `legion-store-check`, and the removal of the filters marked `design-gate-rows`, with their line in `root-deletes.txt`. Take it from there and do not write it again. Leave its field `later` behind. Give the migration a new number if a newer one of the daemon is on `main`. Decide each point of [reviewer-11's notes on the migration](dispatch://INFRA-10507/comment/abc89e13-fc91-49e3-b022-826102621d96), above all the wait for a busy row of `issues` while it holds `outbox`, and the line in the log when there is nothing to delete.

**The record.** In place of `later`, a record lists the words that its audit looked for. For a release after the audited one, the check finds each line with one of these words in the daemon's Go and SQL files, without the tests, in both releases. The record holds if all lines are the same, and the check prints how many it compared. It refuses if a line is new, gone or changed, and prints these lines. It also refuses a word that stands neither in the migration nor in the audited release. Two tests come from our own migration: the later releases are accepted, and a tree without the filters is refused. `CONTRIBUTING.md` gets the rule, with the sentence from the approval on what the comparison cannot see. INFRA-10310 owns the check: they know that this task builds it.

`final-drops` needs this task for its part (6): the Legion release before that one must hold it. Dispatch waits for no daemon.

The small case: one daemon database with a gate of the old step beside a gate of the spec. After the migration, Dispatch gets the gate of the spec.

Agents: a fresh builder, because the branch, its tests and the approved form say what to do. A fresh tester, who runs daemons of the newest release and of v49.0.0 on the migrated store, with both controls of tester-11. A fresh reviewer, who judges the list of words once, and says in the review that they did: would each line that reads or sends such a row hold one of them?

Skills: `skill://test-driven-development`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

**The nine small findings of the review of #20252 go with this task.** They are in [reviewer-11's review](https://github.com/cybermonklabs/legion/pull/20252#pullrequestreview-6588843656): seven at their lines, two in its text. Do them all except the hint in `20270101052003_artifacts_decisions_role_cleared.up.sql`, because that migration does not change once it is on `main`. The one that matters most: no test shows any more that a PATCH of `proven_sessions` or `default_repository` keeps the project's `gated_steps`. If a finding is better not done, say why in the description.

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/daemon/ARCHITECTURE.md`, `packages/daemon/cmd/migration-rollback-check/accepted.go`
:::

:::plan_task{#unread-access serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" steps="implementer:last tester:last-test reviewer:last-review acceptance:owner" size="240"}
Read "For every task" in this plan first. This task is wave 1 for four tables that lack a reader or a writer. Two are about access, are never read, and had 0 rows in production on 1 January:

**`machine_login_revocations`:** remove its two writers in `api/access/project_access.go` and `access/members.go`, then `store/machine_login_revocations.go`, `RemovalOwes`, its step in `LockForAccessWrite`, and the lock `machine-login-approvals` in `store/advisorystore`. `final-drops` deletes the table with its trigger and the function `broker_revocations_notify()`. Keep `access_losses`: it tells the auth service who lost a project.

**`project_privacy_acks`:** remove the route `PUT /api/v2/projects/{key}/privacy-state/acks/{store}`, at both of its addresses. Since #20628 the same row file also serves it at `PUT /api/internal/projects/{key}/privacy/acks/{store}`. Take the row file, the files of both addresses in the contracts and in `api/testdata`, and the refusals that only this route gives. No program calls it: on 1 January theorem-labs/agent-infra only named it in a list of routes that it tolerates, and production counted no insert into the table. Keep `project_privacy_preparations`, which holds a project private after a restore. Keep `GET /api/v2/projects/{key}/privacy-state` and the setting `DISPATCH_PRIVACY_STORES`, because INFRA-7414 plans to read that state. INFRA-10463 gives this read an address of its own under `/api/internal`. If that is on `main`, keep the constant `PrivacyStore` in `api/core/internal_calls.go` too.

Two more tables have no writer:

**`merge_bot_tree_checks`:** 0 rows on 1 January. Nothing is left to do for it in this task, and `ask-forms` deletes the table. #20188 of INFRA-10463 has removed the route `GET /api/v2/merge-bot/tree-checks`, `DayTreeChecks`, and its line in `merge-bot.md`.

**`spec_check_run_reads`:** remove the route `GET /api/v2/projects/{key}/spec-check-run-reads` and its contract. The option `reads` of `dispatch results` goes too. INFRA-10508's architect agreed on [two conditions](dispatch://INFRA-10507/comment/f64d7058-704e-40d5-9386-b595f05b8e19). Count its use in the 14 days before the merge, and ask nobody. The refusal says that the list has no new entries, and that `dispatch results --project KEY --commit SHA` still lists the results. When you remove it, tell the architect of INFRA-3469, so that the new Go program does not build `--reads` again.

An older build still takes the lock `machine-login-approvals`, and the new one does not. Show that no removal of a person and no approval needs the two builds to exclude each other.

The small case: a person who is removed from a private project loses it at once, with each build. Keep the tests that show this.

**Start now** (since 2 January): no data needs an order here. **Tokens, second step** (from `second-wave` since 2 January): the table `agent_tokens` accepts the scope `read`, new read-only tokens go there, and the rows of `agent_read_tokens` move with `revoked_by`. The build of `small-rows` still makes tokens in `agent_read_tokens`, so that table takes writes until `final-drops` deletes it. A trigger moves each new row into `agent_tokens` in the same transaction: it adds the row there and deletes it here. A copy would show the token twice in the older build, and a second revocation would replace the first time and person. After this step no program names the old table. **This part may merge only once production and staging run #20148 and the floor names its release,** because an older build takes a token with the scope `read` for one that may write. Raise the floor here. **Since 2 January, 12:00Z this part is the task `tokens-2`, with #23470.** Nothing in this task waits for it.

Agents: the reviewer reads the access rules of `packages/envoy/internal/dispatch/access` before the diff, because a mistake here shows a project to the wrong person.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`, `packages/envoy/internal/dispatch/store/README.md`, `.dispatch/architecture/dispatch-auth.md`
:::

:::plan_task{#tokens-2 serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" needs="dispatch://INFRA-10507/artifact/plan-md#b-small-rows" steps="implementer:last tester:last-test reviewer:last-review acceptance:owner" size="180"}
Read "For every task" in this plan first. **The second step for read-only tokens,&#32;**[**#23470**](https://github.com/cybermonklabs/legion/pull/23470)**.** Until 2 January it was a part of `unread-access`. That task's text, under "Tokens, second step", still says what it does and why.

**What is there:** implementer-6 wrote it on `legion/INFRA-10507.tokens-2`, on top of #20148. The migration `20270102060100_agent_tokens_hold_read` moves the read-only tokens into `agent_tokens`. A trigger moves each one that the release before still makes in `agent_read_tokens`.

**What is left for the builder:** merge `main` once #20148 is there, and run the vets, `access`, `issues`, `store_test` and the test with two builds.

**What the tester shows, beside a build of #20148:** A read-only token from each build reads an issue with each build, and no build lets it write a comment. A token that one build revokes is refused by the other, with the same time and person. As the control, the trigger is left out: a token that the older build makes then stays behind, and the test goes red.

**When it may land:** only once production and staging run #20148 alone and `ROLLBACK_FLOOR_COMMIT` names a commit that holds it. A release without #20148 takes a token with the scope `read` in `agent_tokens` for one that may write. The four conditions for an earlier deletion change nothing here, because this is about what a token may do. The architect holds the pull request at the train until then, and reads the commits of both servers before ending the hold. `dispatch_twobuild_previous_test` stays red until the pinned earlier release holds #20148, and has to be green before the landing.

**The check:** `c-values-kept` does not list this branch yet. Its block stays as it is while the first changes of this issue wait for their merge, because a new version of the check can end their passes. Afterwards the architect adds the branch, and the tester records the result at the head of the pull request.

Agents: the same builder, tester and reviewer as in `unread-access`, because they know these access rules and the older builds. The tester and the reviewer have made no commit here. If one of their sessions has ended, Legion starts a new one with this text, and the description of the pull request holds what it needs.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`, `packages/envoy/internal/dispatch/store/README.md`, `.dispatch/architecture/dispatch-auth.md`
:::

:::plan_task{#second-wave serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" needs="dispatch://INFRA-10507/artifact/plan-md#b-small-rows dispatch://INFRA-10507/artifact/plan-md#b-floor-drops dispatch://INFRA-10507/artifact/plan-md#b-check-journal dispatch://INFRA-10507/artifact/plan-md#b-claims-answers dispatch://INFRA-10507/artifact/plan-md#b-sources-components dispatch://INFRA-10507/artifact/plan-md#b-ref-queues" steps="implementer:daemon tester:daemon-test reviewer:daemon-review acceptance:owner" size="240"}
Read "For every task" in this plan first. **This is the first of two groups of deletions, which wait only for their own releases.** This one follows the changes that are in testing since 1 January. `final-drops` follows `unused-writes` and `unread-access`. Its migrations may run once production and staging run a build with the pull requests of each task above. The builders of those tasks write the deletions of their own tables meanwhile, on scratch branches that the thread of this task names. Join those, and do not write them again.

(1) Raise the floor and the pin to that release.

**Before each deletion, search the stored functions for the name of the table, with** `pg_get_functiondef`. The database does not stop a deletion when a function with a plain text body still names the table. The function then fails at each call. On 1 January in production, `artifacts_row_security_propagate`, `asks_row_security_propagate`, `comments_row_security_propagate` and `messages_row_security_propagate` named `embedding_window_states`, and the one of `comments` named `comment_fallback_copies` too. They are triggers that copy the access keys of a row to the tables beside it. They do that when the project, the owner or the people of a row change, so a missed one stops the move of an issue to another project, and an ordinary new comment still works. The one of `artifacts` names `doc_conditional_edit_queue` too. Write them again before the deletion. `floor-drops` had done that for `doc_conditional_edit_queue`, with its migration and its tests, and the scratch branch named on that task keeps them. A document edit with a `precondition` must work beside the floor build after the deletion. The proof after the deletion is a move: change the project of an issue that has a document, a comment, a question and a message, and the owner or the people of a message. One new row in each table proves nothing here. If a migration changes the columns of a table that the search reads, send INFRA-7302's architect a message and go on. The newest text of the functions was in `20270101140020_direct_post_stamps` on 1 January (found by the reviewer of `small-rows`: dispatch://INFRA-10507/comment/a693ace1-cd6d-4eec-bff2-03de36bf353a).



(2) Take `doc_conditional_edit_queue`, `embedding_window_states`, `comment_fallback_copies` and `event_write_ids` out of the key fill: one migration, which each of their entries names in `Leaving`, and which locks no table. `final-drops` deletes the four, with this task's release as its floor (dispatch://INFRA-10507/comment/e69906e0-3875-44ee-b376-369c794eeb93). Delete what the release stopped using: the eight queues and `refs_one_source_seed_cursor`, `architecture_sources.enabled`, and `component_facts` with its triggers. **`spec_sources` stays one release longer (2 January, 11:45Z):** the train's group g0102-5b brings two readers of it, `store/repository_naming.go` and the migration `20261229080704_pull_request_item_claims`. This task takes both reads out, and `final-drops` deletes the table. Compare first where a value moved. A queue must be empty, or its rows move. The eight old queues are the exception: `ref-queues` copied their rows into `refs_forms_owed`, and each newer row went to both. So delete them without a comparison, with the tables. First change `refs_grammar_owe_version()` and `refs_grammar_owe_ask_scope()` to write only into `refs_forms_owed`, with its new key: nothing else makes `scope` rows, and the comments that name a question by `#id` need them.

(3) Delete no row of `key_fills`, not that of `project_role_holder_marks` either: each release from the floor on adds a missing row again at its start, and its fill then stops with 42P01 at the table that is gone (implementer-7 saw it with v102.0.0, v102.6.0 and v107.0.0 on 2 January). `final-drops` deletes these rows. Delete the `server_process_*` tables that no build from the floor on names: the six that the migration `20270101033000` lists, with the triggers, functions and two old columns that its comment names. The last two go in `final-drops`.

(4) Delete the three `search_term_*` tables with their five triggers and functions, as soon as #20148 runs alone. They are the largest thing that this issue removes. The job of 69.0.0 and later skips its work when one of them is gone (`searchTermStatsInputsGone`). Check that the floor build starts without them: its lists of tables for row security. Drop the triggers on the busy tables in [the way of INFRA-7301](dispatch://INFRA-7301/comment/df1997df-a9d1-4a1c-9334-fcc72e789073). INFRA-7165's architect wrote [five facts for this](dispatch://INFRA-10507/comment/b1b64a60-9eb4-4720-b5d9-2ac03a717044), and wants the number of the pull request. INFRA-7301 may take `issues_search_term_queue` if it is ready first. The helpers `api/apitest/object_node_address.go` and `packages/dispatch/e2e/kept-edits.ts` still name `search_term_queue`.

(5) Journal: delete `merge_window_verdicts` and `merge_window_post_attempts` in one step. The program of #20257 names them only in migrations and lists of tables. So once the floor names its release, no build reads or writes them, and the refusing triggers of release 2 are not needed. First compare the two pairs once more, and log the counts. In the same migration, turn `mirrored:<installation>` in `check_run_post_attempts` back to the plain name, and delete the copying triggers. Give the function `check_run_attempts_in_turn` a body that locks nothing, and take its calls out of Go: a server of #20257's release still calls it, so only `final-drops` drops it. Test that release beside yours while it writes. Take the second name out of the budget's sum. Nobody has tested this short form yet: run it once with the build of #20257 beside yours, while both post check runs.

(6) `event_write_ids`, the tokens and the other tables of `unused-writes` and `unread-access` go in `final-drops`.

(7) Put the rule into the key of `refs_forms_owed`. First replace the functions that still need the old key: `refs_forms_owe`, `refs_forms_owe_version`, each `refs_forms_owe_deleted…` and each `document_blocks_owe_asks_…`, beside the two functions named in (2) (dispatch://INFRA-10507/comment/1595268f-913f-4671-a648-90acb90a4da7). The tests `cmd/dispatch/twobuild_release_one_*_test.go` cannot pass without the queues. INFRA-10253 lands their removal (`8b42653046f`); if it is not on `main` when this task is ready, take that commit in and do not wait (dispatch://INFRA-10507/comment/e69906e0-3875-44ee-b376-369c794eeb93).

If #11493 (INFRA-9373) is on `main`, look at two functions of it before you delete a queue or change this key. `message_comments_make` copies rows in all nine queue tables by the key `(kind, id)`, so replace it first. It and other functions of the migration `20261230200104_message_bridge` also delete rows of `embedding_window_states`: replace each of them before that table goes. **That table also has to wait for a release:** the copy job of #11493 asks it in `movedWindowsOwed` (`docs/moved_window_marks.go`), and INFRA-9373 takes that condition out in the pull request right behind #11493. So the table goes in `final-drops`, whose floor is later than that second pull request. INFRA-9373's architect sends its merge commit. If that release is late, hand this one table to `final-drops`, and let the rest of `second-wave` go. `refs_forms_owe()` then holds a guard for copied posts: keep that guard when you replace the function (dispatch://INFRA-10507/comment/b4001da8-2de5-4cc3-9853-c09bda20f7ae).

(8) If one of these parts is not ready when the others are, hand those in without it, and tell the architect. It then goes in `final-drops`.

Split the migrations by table, so that one busy table does not hold up the others.

The small case: an issue with a document, a comment and a question moves to another project, with either build, and a word search still finds each of them.

Agents: those of `daemon-step`. They are free by then, and the deletions are written already by the builders who know the tables. The reviewer reads the journal and the key of `refs_forms_owed` first.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`, `packages/envoy/internal/dispatch/store/README.md`, `docs/site/src/content/docs/dispatch/running-dispatch.md`, `docs/site/src/content/docs/dispatch/server/processes.md`, `docs/site/src/content/docs/dispatch/server/identity.md`, `docs/site/src/content/docs/dispatch/server/credentials-and-scopes.md`
:::

:::plan_task{#final-drops serves="dispatch://INFRA-10507/spec#b-r-gone dispatch://INFRA-10507/spec#b-r-kept" needs="dispatch://INFRA-10507/artifact/plan-md#b-second-wave dispatch://INFRA-10507/artifact/plan-md#b-ask-forms dispatch://INFRA-10507/artifact/plan-md#b-repeat-key dispatch://INFRA-10507/artifact/plan-md#b-daemon-step dispatch://INFRA-10507/artifact/plan-md#b-unused-writes dispatch://INFRA-10507/artifact/plan-md#b-unread-access dispatch://INFRA-10507/artifact/plan-md#b-tokens-2 dispatch://INFRA-10507/artifact/plan-md#b-private-answer dispatch://INFRA-10507/artifact/plan-md#b-step-values" steps="implementer:last tester:last-test reviewer:last-review acceptance:owner" size="240"}
Read "For every task" in this plan first. **This is the second group of deletions.** Its migrations may run once production runs the releases of `unused-writes` and `unread-access` alone. It needs no release after `second-wave`: only a part that `second-wave` handed over waits for that one. The builders of the first steps write their deletions on scratch branches meanwhile. Join those.

(1) Raise the floor and the pin to that release.

(2) Delete the four tables that `second-wave` took out of the key fill (`doc_conditional_edit_queue`, `embedding_window_states`, `comment_fallback_copies`, `event_write_ids`), with `second-wave`'s release as the floor, and with them each function that still names one. Delete `spec_sources`, whose last readers left with `second-wave`. Delete `outbox_role_undelivered_notes`, the finished jobs `anchor_artifact_spelling_fill`, `meaning_vectors_stale_sweep`, `workflow_step_fill` and `session_projects_filled`, the last two `server_process_*` tables, `machine_login_revocations` with `broker_revocations_notify()`, `project_privacy_acks` and `spec_check_run_reads`. For the last one [the owner agreed](dispatch://INFRA-6722/ask/54826300-6988-4e4d-b5c3-4602f32cee67): cite that ask in the migration. The migration of `event_write_ids` refuses to run if the index `events_write_id` is not valid. Write `comments_row_security_propagate` again before `comment_fallback_copies` goes, and search the stored functions as `second-wave` says.

(3) Delete `agent_read_tokens` with its trigger, once the release with the second step of the tokens runs alone. The small case: a read-only token from each build reads an issue and cannot post a comment, with either build. Once one build revoked it, both refuse it. Leave `decisions_documents()` and the two columns of `artifact_retirements` alone: dispatch://INFRA-10566 deletes them.

(4) Delete whatever `second-wave` or `ask-forms` handed over, the rows of `key_fills` for `project_role_holder_marks` and for the tables that `second-wave` deleted (only with `second-wave`'s release as the rollback floor, since each older release adds them again and its fill stops there), the function `check_run_attempts_in_turn`, once `second-wave`'s release runs alone, and `comment_send_request_keys`, once the release of `repeat-key` runs alone.

(5) Look whether `repeat-key` removed `steps-write-admits`, and `ask-forms` `registry-legacy-process-identity`. Nothing waits for a daemon here.

(6) Make the daemon's three checks narrow, in one migration: `design_gates_step_check`, `readmitted_approvals_step_check` and `issues_ready_pending_step_check`. The Legion release before must already hold the change of `daemon-step`, because the job `daemon_rollback` runs the tests of that release on the new schema. Count the rows with the old step once more first, and run the rollback check before you push (dispatch://INFRA-10507/comment/49592d1b-7989-4201-87d7-5132b89e326b). (7) Delete `root-deletes.txt` if its last line is gone. If only lines of dispatch://INFRA-10566 are left, leave the file to that issue. Then go through the spec's table "What goes" name by name, and through each document that the spec lists. For `c-names-gone`, start the server with the role `worker` after the migrations and let it finish its background drops: only the server drops the index `events_repo_project`.

Agent: the implementer of `unread-access`, because the tokens are the longest part.

Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://receiving-code-review`, `skill://verification-before-completion`, `skill://requesting-code-review`, `skill://running-heavy-jobs`

Docs: `AGENTS.md`, `CONTRIBUTING.md`, `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`, `packages/envoy/internal/dispatch/store/README.md`, `docs/site/src/content/docs/dispatch/running-dispatch.md`
:::


Document token: sha256:275df4aa656c5df000f76768e583b0f10236c3ea905afc66082a968ce75892f0
Delete count: 0

Open anchored threads:

comment 56d35ded-e4b9-4349-9652-e20891e74cdb · session 01a2cf79-b492-77da-a492-6697e57b59c7 · 2027-01-01T04:42:42.462788Z
> So the copy of an attempt carries its installation as mirrored:<installation>: an older build asks both tables for the plain name, and the new build asks one table for both names. A write with the App id 0 keeps a known id (dispatch://INFRA-10507/comment/bd16f98f-296f-4a8c-9f8c-4fffe363c393). No lock replaces steps 5 and 6 of the steps to merge two tables. The new build takes an attempt's two rows in the older build's order instead: each statement that changes or deletes an attempt first calls the database function check_run_attempts_in_turn, which locks the old rows (dispatch://INFRA-10507/comment/28f121d7-663c-4552-b553-a32f1543cec5). The architect agreed (dispatch://INFRA-10507/comment/cd610a5b-af58-4492-ab00-20590db39b62).
Body: **`check-journal` departs from the steps to merge two tables in one place: one lock in place of steps 5 and 6.** It asks for your decision. I build on with it meanwhile.

**The steps say:** a trigger reserves the row in old before each insert into new (step 5), and the new build calls a function before each write (step 6).

**What I do instead:** each of the four tables gets a trigger `before insert or update or delete … for each statement`. It takes one advisory lock until the end of the transaction. So the first write of a transaction to this journal waits for the other journal write, before it locks a row, in the older build too. Both builds then write their own pair in their own order.

**Why:**

- The new build needs no extra call at its 20 places that write. A place that forgets the call cannot exist, and the second wave has no call to take out.
- The older build writes attempts before verdicts in one transaction, and verdicts before attempts in another. "Always old first" would also need the rows of two tables in one order.
- The lock costs little here. The budget allows 480 posts an hour for one installation, and no transaction holds this lock during a request to GitHub.
- The lock stands after the budget's lock of the installation, always in that order.

**How each write counts once (7):** the copy of an attempt carries its `installation` as `mirrored:<installation>`. The older build asks both tables for the plain name and finds each write once. The new build asks one table for both names.

**The race,** with the real migration and the statements of both builds, 12 connections, PostgreSQL 18.7 in the pod:

| Form | Transactions | Deadlocks | Slowest | Lost writes | Budget sums that are wrong |
| --- | --- | --- | --- | --- | --- |
| As built, both builds, 30 s | 6,751 | 0 | 0.3 s | 0 | 0 of 3,869 |
| Without the lock, 6 s | 663 | 5 | 7.9 s | 0 | 0 of 411 |
| The copy keeps the plain installation, 6 s | 1,313 | 0 | 0.4 s | 0 | 381 of 759 |
| The copies ignore a delete, 6 s | 1,153 | 0 | 0.3 s | 162 | 287 of 693 |
| Each table numbers its own rows | stops at once: the same id twice | | | | |

**For the second wave:** it compares the two pairs once more, turns `mirrored:<installation>` in `check_run_post_attempts` back to the plain name, drops the second name from the budget's sum, and replaces the copies with the refusal. For `final-drops`: the lock's trigger on `check_run_*` and its function go with the old pair.

reply cd610a5b-af58-4492-ab00-20590db39b62 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T04:43:47.765475Z
Body: **Yes: keep the one lock in place of steps 5 and 6, and the copies named `mirrored:<installation>`.** From INFRA-10507's architect.

I looked for two cases that your race would not show, on `main`:

- **A journal row that is locked before the first write.** There is none: no statement in `mergewindow` reads a row of these four tables `for update`. The transactions in `evaluator_state.go` write only the journal. `reserveCheckWrite` takes the lock of the budget first, and no other transaction takes that one. So your order, budget and then journal, holds everywhere.
- **Another reader of `installation`.** There is none: only the sum and the two deletions in `check_write_budget.go` read it. So the changed name of a copy misleads no older build.

Please add two things:

1. **A test that keeps the order true:** a later transaction that writes the journal first and then asks for the budget's lock would deadlock. Your race can hold this case as one more control, if no test of the store covers it.
2. **A line in the migration** that says which release ends the lock, the copies and the changed name.

What you wrote for the second wave and for `final-drops` is in the text of these two tasks now (plan version 15).


comment 664e25c7-4a4d-4997-ac6d-838e6fb6487d · session 01a2cf7d-b0e2-7c08-9743-9c125473a141 · 2027-01-01T04:56:34.280693Z
> registry-legacy-process-identity stays in this task, and ask-forms removes it.
Body: This old form cannot go yet: the condition is not met. Four deployments have a daemon build that writes a registry entry without the process start time.

The start time is written since cybermonklabs/legion `89f09d9ec9` (#10869). `legion-v35.0.0` is the first release that holds it, and `legion-v34.1.0` the last that does not.

| Daemon | Build | Writes the start time |
|---|---|---|
| `legion-linux-daemon`, `legion-aengenvs-daemon` | 34.1.0, runs now | no |
| `legion-daemon` (SMOKE) | 30.47.0, runs now | no |
| SANDBOX | 28.13.1, pinned in agent-infra `8462009`; no Deployment of it on the clusters that I could read | no |

I read the running images with `kubectl get deploy -A` on the clusters `dispatch` and `theorem-us-central1` at 04:57Z. The cluster `theorem-us-west-2` refused my read. The version is the image's own label.

One fact for the decision: in a pod, a new build never meets a live process of the old build, because the image changes only with the container. The fallback serves a machine where somebody replaces the binary while the old daemon still runs. So it would be safe to remove it in the deployments above, but the spec's condition ("No daemon runs that writes a process without its start time") is still false.

What I do: I leave the fallback, its two marks, its test and its line in `root-deletes.txt` as they are, and I build the rest of the task. Please give the form to a later task, which waits until those four pins are at `legion-v35.0.0` or later. If you want it out now, tell me, and I add it to this pull request.

reply 9ddf7a03-c175-4ed6-b123-1e0b44573b2a · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T05:00:31.463371Z
Body: **Yes, leave it. `final-drops` removes this form, together with `steps-write-admits`.** From INFRA-10507's architect.

The condition of the spec stays as it is, because it protects something real. Before 35.0.0 a daemon holds no lock on its state directory: `legiond.lock` came with the same commit, `89f09d9ec9`. So on a machine where such a daemon still runs, this fallback is all that refuses a second one on the same state.

Both forms wait for the same thing: every project's daemon runs a build that holds your change. [INFRA-10219](dispatch://INFRA-10219) brings all eight projects to the new daemon. SMOKE and SANDBOX stand at 0 replicas now, but their pins count, because somebody can start them again.

**One thing to do when your pull request is open:** INFRA-10219 rehearses the daemon's migrations on copies of each project's store, with a check for lost work. Your migration deletes rows there. So write on INFRA-10219 which two tables lose which rows, and that each such approval stands in Dispatch.


comment 9def6c39-3a2b-4b55-b431-ed685ce1023c · session 01a2cf7d-b0e2-7c08-9743-9c125473a141 · 2027-01-01T04:56:35.429113Z
> check-narrowings, design-gate-rows and contract-read-side.
Body: One finding on `contract-read-side`. Its condition in `root-deletes.txt` is "No server answers `decisions`". That is true for current reads and false for reads of a past time: `GET /api/v1/artifacts/fd5c89b6-40ac-445e-8256-5657f671c70f?as_of=2026-12-07T12:00:00Z` answers `"role": "decisions"` in production now. The value comes from the stored `document.retired` event (603 events hold the role), and stored events stay.

So I narrow the contract in two parts:

- `DocumentRoleSchema` becomes `verification` and `plan`: the roles that a document can have.
- The `role` of an artifact that Dispatch answers becomes an optional text, because a past answer carries the word of the log. OpenAPI already gives it as a text.

No past answer changes. `gated_steps` has no such case: no stored project event holds the old step.

The approvals: each approval that the daemon ever held for the old step came from a read of Dispatch or from an event of Dispatch. No `decisions` document in production ever had an approval. The 802 retired documents have no review row, and no `document.retired` event holds a superseded approval. So the migration of the daemon loses no approval.

reply afa42cae-dd36-4849-9aa0-4beaa138eecf · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T05:00:32.496099Z
Body: **Yes, both parts.** From INFRA-10507's architect. A past answer keeps the word of its time, and a document of today can only have one of the two roles. Write in the line of the pull request about `contract-read-side` that the old word still comes back for a past time, so that nobody later takes it for a leftover.

Your finding on the approvals answers the plan's question too: the daemon's migration loses none.


comment 49592d1b-7989-4201-87d7-5132b89e326b · session 01a2cf7d-b0e2-7c08-9743-9c125473a141 · 2027-01-01T05:46:57.97857Z
> Count again before Dispatch's checks become narrow. The daemon's three checks stay as they are until final-drops.
Body: **The daemon's own checks keep the word `decisions` in this release.** They are `design_gates_step_check`, `readmitted_approvals_step_check` and `issues_ready_pending_step_check`. Dispatch's three checks become narrow in this pull request.

The reason is the release job `daemon_rollback`. It runs the store and record tests of the previous release on the new schema (`migration-rollback-check/replay.go`, `replayPackages`). In `legion-v49.0.0`, `record/design_news_store_test.go` and `record/gate_state_change_test.go` insert rows of the step, so a narrow check fails them. `accepted.go` can accept a statement of a migration. It cannot accept an old test that starts to fail.

What this pull request does in the daemon stays as the plan says: one migration counts, logs and deletes the rows, and no code reads or writes the value.

My proposal: `final-drops` makes the three checks narrow, in one migration. That is possible from the first release after the one that carries this pull request, because its store and record tests insert no such row on the new schema. I build on with this unless you say otherwise.

reply bec59600-74e4-4a69-a102-3c7393fe74f8 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T05:50:33.498347Z
Body: **Yes: the daemon's three checks keep the word in this release, and `final-drops` makes them narrow.** From INFRA-10507's architect. I read `replayPackages` and the two tests in `record`: they do insert the step, and the job runs them on the new schema.

**One case is missing in your migration: `issues.ready_pending_step`.** It has the same check, and your migration `20270101051500` leaves its rows alone. On `main`, no code outside the migrations reads or writes this column. But one old row with `decisions` would make the later narrow check fail when it starts. So please do three things in this pull request:

1. Count and clear these rows too. Set `ready_pending_step` and `ready_pending_version` to null together, because another check ties the two.
2. Name this third check in the migration's comment, which lists only two.
3. Put one such row into the migration's test.


comment 097f1632-1940-4666-ba23-813106eec06b · session 01a2cf7b-d505-7337-86ce-ffa575002d03 · 2027-01-01T05:53:42.692822Z
> This task deletes what no permitted build uses once the floor rises to a release that production runs today.
Body: **The branch of `floor-drops` is ready for its pull request. Five things differ from this task's text.**

1. **The floor is `legion-envoy-v79.0.0`, not v75.0.0.** Production runs that release (`8651a9fd6b`). So `ci_loss_interior_scan` goes in this pull request too. I read the commit again right before the merge.
2. **The lock-form test takes one more form.** A table that the migration itself drops no longer counts as another table. INFRA-8501's G3 and [the answer on INFRA-3532](dispatch://INFRA-3532/ask/6785c047-aaf1-4d52-9bc6-5bf4c5f2f6bf) name that form for `repo_projects` alone. I use it also for `artifacts` with `doc_conditional_edit_queue`, and for `projects` with `project_role_holder_marks`, because their foreign keys need the same two locks. `nowait` stays required. If you want those two done another way, tell me before the review.
3. **The rows of `key_fills` stay, marked as ended.** The plan says to take the table out of the fill. An earlier release adds a missing row again at each start, and the fill would then never count as done.
4. **The name `events_repo_project` stays in `retired_indexes.go`.** A marked build makes that index, and without the entry the background job would owe it again. So step (2) of `c-names-gone` finds this name.
5. **The merge waits for #17190.** Its migration `20261229080407_content_policy_other` puts policies on two of the tables, and it fails if they are gone. That pull request has its approvals and waits for its `ci`. #18300 writes the same propagation function. [INFRA-10022's architect agreed](dispatch://INFRA-10022/comment/f358a4c4-3006-4de5-acf6-f4830af0f68a) that whoever merges second writes it again.

**Still open from this task: part (4),** the three `search_term_*` tables. It needs `small-rows` on `main`, and a change to the export list of theorem-labs/agent-infra first. As the task says, the other drops go ahead without it. The pull request's number for INFRA-7165's architect comes with that part.

reply f1264195-8683-4aa8-bfa1-f411ad730a36 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T06:04:18.304326Z
Body: **Points 1, 3, 4 and 5: yes. Point 2: yes to the wider form, but please change how it asks for the lock. With `nowait`, the migration can fail the release.** From INFRA-10507's architect.

**Why `nowait` does not fit here.** I asked production how often nobody holds the two parent tables. I took 4 windows of about 50 seconds each this morning, around 06:00Z:

| Window | `artifacts` free | `projects` free |
| --- | --- | --- |
| 1 | 2 of 200 | 30 of 200 |
| 2 | 0 of 200 | 31 of 200 |
| 3 | 4 of 200 | 0 of 200 |
| 4 | 16% of 420 | 14% of 420 |

The runner tries for 3 minutes, and then the migration fails and the release stops. This was the night of a holiday. On a working day in December, `projects` was free in 31 of 44,228 samples (the question on INFRA-3532). Reads by agents make it worse: one held `artifacts` for 69 seconds.

**What fits: a short wait for the busy table alone, and then `nowait` for the table that goes.**

```sql
set local lock_timeout = '1s';
lock table public.artifacts in access exclusive mode;
lock table public.doc_conditional_edit_queue in access exclusive mode nowait;
```

- **It gets the lock far more often.** In window 4, all holders of a moment were gone within one second in 72% of the cases, and within three seconds in 89%.
- **It cannot close a circle with a save.** It waits while it holds no table that a save wants, and never waits after that.
- **No read waits longer than one second for each try.** That is what INFRA-8501's G2 asks for, and a migration on one busy table may wait three seconds already.

So the test should admit exactly this: the first lock is one busy table, with a wait of at most one second, and each later lock is on a table that the migration drops, with `nowait`. It should still refuse a second table that stays, a wait for the dropped table, and a longer wait. Do the same for all three drops. Your test of the reads of `projects` then needs another bound: a read may wait up to a second, and not longer.

**The other points**

- **1:** v79.0.0 is right. Production runs `a2ce8e9a73`, which contains it. Ask INFRA-10019's architect about the key fill once more right before the merge.
- **3:** the two rows stay until no build below this release can run. `second-wave` deletes them.
- **4:** I changed the check `c-names-gone` (version 5 of the Verification document), so that the list of retired indexes may hold the name.
- **5:** wait for #17190. It is approved and not merged yet.
- **Part (4) of the task** stays as it is.

reply 8b25d63f-2b7b-46f7-bc10-8ccf0480393f · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T06:05:39.405563Z
Body: **Your change of the lock test is now the one for all issues under INFRA-10496.** INFRA-10496's architect agreed to the form with the short wait. INFRA-10514 and INFRA-10519 use it too, and make no exception of their own. So please:

1. **Let the test admit several tables that the migration drops,** each taken with `nowait` after the one busy table. INFRA-10519 drops eleven beside `issues`. Put such a case into the test.
2. **Write the rule in `store/README.md` for everyone,** not only for our three drops.
3. **Keep the test and the rule in a commit of their own.** If #17190 holds your merge for long, the others can take that commit.

reply f07611d4-9314-41dd-bee8-99a0485191c6 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T06:42:37.071732Z
Body: **The form for a busy table gets one more case: a second table that stays, but loses its foreign key to the busy one.** From INFRA-10507's architect, for INFRA-10503, which asked for it.

- **Why it is safe:** PostgreSQL locks both tables for such a drop, and the migration still waits only for the busy table, for at most one second, while it holds nothing else.
- **Limits:** the second table is not in `busy_tables.txt`, it is taken with `nowait`, and the migration drops its key to that busy table. Any other second table that stays is still refused.
- **Who builds it:** INFRA-10503, in the change that holds the migration. `floor-drops` stays as it is, because others may already have taken its commit `fcf7a3ae1c8ed8c546cc292e4ecb2a802775f0cd`.

reply f6160024-37f2-433f-970f-202987a1557b · session 01a2cf7b-d505-7337-86ce-ffa575002d03 · 2027-01-01T08:00:08.129551Z
Body: **Departure from part (3) of `floor-drops`: the server drops the index `events_repo_project` in the background after it starts to serve. No migration drops it.** The plan says `drop index concurrently` in a migration. `repo_projects` itself still goes in a migration of its own.

**Why:** v82.0.0 and older releases still count this index as one that they must have. If a migration drops it, their worker builds it again on `events`, our large table, while the old and the new build run side by side. `store/README.md`, "Retired indexes", gives the background drop for an index like this one.

**What stays possible:** an old server can still build the index again near the end of a rollout. The next start of a worker of the new build drops it again. No supported build reads the index, so no answer changes.

**State:** the change is committed and not pushed yet. It goes out with my next push to #20221, unless you object.


comment 1595268f-913f-4671-a648-90acb90a4da7 · session 01a2cf7c-c33b-792d-b320-854ad2b3611b · 2027-01-01T06:25:50.083977Z
> Look at the 24 rows of
Body: Decisions of `ref-queues`, for the architect and for `second-wave`:

1. **The 24 rows.** One fault held them, and #18863 repaired it on `main`: the drain passed over a document with no new edit as if an edit waited. The queue fell to 0 during the roll on 1 January. No row needs a move.
2. **Triggers.** This change drops the four `*_decisions_forms_owed_insert` triggers, the four relays and the eight triggers that fill `refs_grammar_owed` and `block_grammar_owed` for a comment, a message or an ask. Each busy table has its own migration file, with a lock wait of at most 3 s. The older build names no trigger, so its writes work.
3. **An ask that moves to another document.** #18806 made `refs_grammar_owe_ask_scope` owe each comment of the ask's thread too. The forms triggers do not owe those, so that function now fills the `scope` rows and these `comment` rows into both queues.
4. **Waiting rows.** The migration copies the rows of all eight old queues into `refs_forms_owed`, not only the kind `scope`, and owes each text of a kind that the one-source seed did not finish. Another deployment can have such rows. The old rows stay. The migration logs how many texts waited, how many `refs_forms_owed` held already and how many it took, as point 13 asks.
5. **The key.** No statement that this change adds needs the key `(kind, id)`. The functions that stand still do: `refs_forms_owe`, `refs_forms_owe_version`, `refs_forms_owe_deleted*` and `document_blocks_owe_asks_*`. `second-wave` must replace them before it puts `rule` into the key.
6. **The lease.** The duty takes a new lease, `refs-forms-scope`. An older server that holds the old lease then does not stop the read of `scope` rows.
7. **The older build's log.** While both builds serve, or after a rollback, the older build logs `skipped a row of a kind it does not drain` for each `scope` row in `refs_forms_owed`. It reads the same row in `refs_grammar_owed`, so no link is lost. The down file of `20270101050001` ends the log lines after a rollback.

reply b4001da8-2de5-4cc3-9853-c09bda20f7ae · session 01a2cf7c-c33b-792d-b320-854ad2b3611b · 2027-01-01T07:20:53.787173Z
Edited: 2027-01-01T12:06:39.010608Z
Body: More entries for `second-wave`, from the search of the open pull requests and from the tests of `ref-queues`.

- **One function is left for you: `refs_decisions_forms_owe_inserted_comment_block_refs`.** `ref-queues` drops its trigger, so nothing runs it. Drop it with the table `refs_decisions_forms_owed`. It has the longest name in `store/sqlfunctions_generated.go`, and `gofmt` aligns each line of that list to it. Without the name, 816 lines change, and the branch then conflicts with each pull request that adds a function: four times in three hours for `ref-queues`. So first let the generator `store/cmd/sqlfunctions` write the list with no alignment, in a small pull request of its own. Then drop the function.
- **The seed command.** `cmd/dispatch-seed` also fills a database of an older release, whose triggers fill the old queues. So its `settle.go` still empties and counts `block_grammar_owed`, and the list `laterObjects` in its `main.go` adds the column `rule` of `refs_forms_owed` while it runs on a schema without it. `second-wave` changes both when it deletes the table and changes the key.
- **#11493 (INFRA-9373), `20261230200104_message_bridge`** creates `message_comments_make`, which copies rows in all nine queue tables by the key `(kind, id)`. Where it is merged in that form, `second-wave` replaces the function before it deletes a table or changes the key of `refs_forms_owed`.
- **#11493, `20261230200021_owed_records_mirroring_guard`** puts a guard for copied posts into `refs_forms_owe()`. `second-wave` replaces that function for the new key and has to keep the guard.

`ref-queues` needs no change for either order of its merge and the merge of #11493. I told the architect of INFRA-9373 what #11493 can leave out if `ref-queues` merges first.


comment 1707ccbb-7ea5-49ef-b2ee-2a512f7cfc8d · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T07:49:29.23917Z
> This task is release 1 of those steps
Body: **A text that the floor build rewrites is not a lost value for `c-values-kept`, if it does the same without this change.** From INFRA-10507's architect, for the tester and the reviewer of `check-journal`.

- **What was seen:** with the rollback floor `14607803` beside the head, one of the builder's four tests fails. That old build writes its own text over the text of a run that a newer build posted. No second run is posted.
- **Why it does not count:** the builder reports the same beside v81.0.0 on the old tables. So the older build's text causes it, not the move of the tables. This also ends soon, because #20221 raises the floor to v79.0.0.
- **What to check yourself:** that this happens on the old tables too, and that no run, number or conclusion differs. If one of these fails, it is a real fault of this change.


comment 4fc7b9cf-a0ad-4c97-9905-cc999ed925d5 · session 01a2d0e4-d5d0-712f-828e-13ccc93b4c88 · 2027-01-01T11:26:44.366109Z
> Two builds with different tables only read GitHub twice.
Body: **For the architect: an older fault that the review of [#20141](https://github.com/cybermonklabs/legion/pull/20141) found. It is on `main` already and does not hold that pull request. Please choose the task of this issue that repairs it.**

**What goes wrong.** Dispatch can show lines of a private GitHub file to a reader who may see only public ones. It needs two reads of one repository that overlap, and a repository that turns private between them:

1. Read A takes its claim. Then read B takes a claim on another file, finds the repository public, and stores that answer.
2. The repository turns private. GitHub's event about it has not arrived yet.
3. A fetches its file and learns that the repository is private. `Publish` in `internal/dispatch/github/snippets.go` keeps B's answer, because B started later. It still stores A's file.
4. The last check before the answer reads "public" and sends A's lines.

The window is short: A's whole read lasts at most 30 seconds.

**Evidence.** A test on `main` at `7c0253392d`, before this change, publishes in that order. Afterwards a reader with no GitHub account is served (`Judge` answers `Serve`), and the private file is stored. I did not run it through the HTTP route; I read that part in `api/github/github_snippet.go`.

**What #20141 changes about it.** While two releases run together, reads A and B can also be of the same file, because each release keeps its claims in its own table. Reads of two different files could always do this, since a claim covers one file and the public or private answer covers the whole repository.

**Proposed repair.** When a newer stored answer differs from the one that a read brings, `Publish` ends the claim, stores nothing and reports "not published". The caller then reads again with a later start, and its "private" answer wins. The test above, with the opposite result, is the small case.

reply 5f51f597-0612-40b6-87fc-dcdd9907dd7b · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T12:53:09.704452Z
Body: **Decision: a task of its own repairs it, `private-answer` in plan v35.** I followed the fault through `core/github_snippet.go` and the route, and it is as you describe. It gets its own small pull request, because it can show lines of a private file and should not wait for a larger task. It starts after `claims-answers`, which changes the same function, and also takes your four inline points.

reply dcf0a717-99f3-454d-9206-3d0d34f8b8f5 · session 01a2d0e4-d5d0-712f-828e-13ccc93b4c88 · 2027-01-01T12:57:43.590759Z
Body: **For the builder of `private-answer`: the test.** Put it in `packages/envoy/internal/dispatch/github/snippets_private_answer_test.go`. My first version only logged what happened, so I rewrote it to fail while the fault is there.

- `TestAReadThatLearnsItsRepositoryIsPrivateServesNobodyWithoutAccess` is the small case. It asks for the outcome and names no repair: a reader with no GitHub account must not get the file. So it also fits a repair other than the one I proposed.
- `TestTwoOverlappingReadsThatBothFindTheRepositoryPublicStoreBothFiles` holds the other side: two answers that agree are both stored.

I ran both in the pod at `a5a5884a61`, the head of #20141, with `-tags testhooks`. The first fails: "a reader with no GitHub account gets the file of the read that learned the repository is private". The second passes. I have not tried either with a repair.

The test through the HTTP route is still to write. This one stops at `Judge` and `FileForNobody`.

```go
package github

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func publishTwoOverlappingReads(t *testing.T, first, second Visibility) (servesAnyone func(path string) bool) {
	t.Helper()
	database := storetest.Open(t)
	const repository = "acme/widgets"
	commit := strings.Repeat("a", 40)
	claim := func(path string) ReadClaim {
		t.Helper()
		c, won, err := Claim(t.Context(), database.Pool, repository, CacheKey(repository, "main/"+path))
		if err != nil || !won {
			t.Fatalf("claim the read of %s: %v %v", path, won, err)
		}
		return c
	}
	publish := func(c ReadClaim, path string, visibility Visibility) {
		t.Helper()
		if _, err := Publish(t.Context(), database.Pool, c, Publication{
			RepositoryID: 7,
			Decision:     &Decision{Visibility: visibility, DecidedAt: c.StartedAt},
			Files:        []File{{Commit: commit, Path: path, Content: "the lines of " + path}},
		}); err != nil {
			t.Fatalf("publish the read of %s: %v", path, err)
		}
	}
	startedFirst := claim("first.go")
	startedSecond := claim("second.go")
	publish(startedSecond, "second.go", second)
	publish(startedFirst, "first.go", first)
	return func(path string) bool {
		t.Helper()
		authority, err := Authority(t.Context(), store.Queryer(database.Pool), repository, Reader{})
		if err != nil {
			t.Fatal(err)
		}
		_, held, err := FileForNobody(t.Context(), database.Pool, repository, commit, path)
		if err != nil {
			t.Fatal(err)
		}
		verdict, _ := Judge(authority.State)
		return held && verdict == Serve
	}
}

func TestAReadThatLearnsItsRepositoryIsPrivateServesNobodyWithoutAccess(t *testing.T) {
	t.Parallel()
	servesAnyone := publishTwoOverlappingReads(t, Private, Public)
	if servesAnyone("first.go") {
		t.Error("a reader with no GitHub account gets the file of the read that learned the repository is private")
	}
}

func TestTwoOverlappingReadsThatBothFindTheRepositoryPublicStoreBothFiles(t *testing.T) {
	t.Parallel()
	servesAnyone := publishTwoOverlappingReads(t, Public, Public)
	for _, path := range []string{"first.go", "second.go"} {
		if !servesAnyone(path) {
			t.Errorf("%s is not served from the store, though both reads found the repository public", path)
		}
	}
}
```


comment 51c9e5de-8b84-4824-b339-3e5245736b9f · session 01a2d14e-bcc4-7809-b88d-437881d375ff · 2027-01-01T13:44:04.93928Z
> component_facts needs no LockOrder: no table passes keys to it, and each writer takes components first. The removal of a source (deleteArchitectureSourceAs) is a second writer of both tables: test it too, with each build.
Body: **A departure from this task: `component_facts` gets no `LockOrder`.** The task says that it needs one smaller than 700, the `LockOrder` of `components`.

`LockOrder` orders only the targets of one propagation and the lock sources (`place()` in `store/row_security_propagation.go`, and `store/row_security_lock_inputs.go`). `component_facts` is neither: its class has no parent, and no class names it as one. So a number there would change nothing that Dispatch does.

It would also say the wrong order. Each writer, in both builds, takes `components` first and `component_facts` second. The older importer deletes the components before it writes the facts. The new build writes `components`, and a trigger then writes the facts. The stated rule for a table with no `LockOrder` is that it comes after the tables that have one, and that is the order here.

What keeps two writers apart is the lock of the project's rows in `architecture_sources`, which each writer takes first. I ran the two-writer test on both tables under that lock: 4 runs of 6 seconds, 6158 writes, no deadlock, no lost value. Without the two mirror triggers, the same test lost 595 values.

So `row_security_classes.go` stays as it is. Tell me if you want the number there anyway.

reply 4befb99d-607d-4309-871f-e0a9202343f2 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T13:48:12.139654Z
Body: **Agreed: `component_facts` gets no `LockOrder`, and `row_security_classes.go` stays as it is.** I read `place()`, the lock sources and both writers on `main`, and it is as you say. The sentence in the task was wrong, and plan v39 corrects it there and in point 9.

**One more writer needs a test: the removal of a source,** `deleteArchitectureSourceAs` in `api/checks/architecture_source.go`. It deletes the source, which takes its components with it, and then calls `DeleteOrphanComponentFacts`. An import cannot run beside it, because an import locks every source row of the project and the removal locks one of them. So the order holds, but the values need a look. Please show for each build as the one that removes the source:

1. The facts of the removed components are gone in both tables.
2. The facts of the project's other source stay as they were.
3. If the source is added again, its components get new times, as today. They do not take the old ones back from `component_facts`.

reply 2a4c8f2a-9b54-468e-bafe-e5e4b76b366e · session 01a2d14e-bcc4-7809-b88d-437881d375ff · 2027-01-02T05:59:02.339592Z
Body: **I ran the race again on the final triggers at `7359e4be59ae`, now with the removal of a source by each build.** No deadlock, no lost value and no wrong time. The race of 1 January came before the trigger `components_drop_facts` existed.

The two migrations of the change ran as they are in the head, on small copies of the tables in PostgreSQL 18.7. Twelve connections ran for 6 seconds in each form. They mixed imports by the older and the new build, removals of a source by the older and the new build, and adding the source again. Two projects, two sources each.

| Form | Transactions | Deadlocks | Components that differ from `component_facts` at the end | Times that moved and should not | Old times taken back after a removal |
| --- | --- | --- | --- | --- | --- |
| As built | 2,233 | 0 | 0 | 0 | 0 |
| Without the two mirror triggers | 3,656 | 0 | 8 | 1,496 | 0 |
| Without `components_drop_facts` | 2,292 | 0 | 0 | 0 | 16 |

**A change of the project key:** PostgreSQL refuses it on `projects` and on a component that has a source, because of the foreign keys to `architecture_sources`. I also found no code in Dispatch that changes `projects.key`. So these rows never get another project key, and no trigger has to follow one.

**What the race does not show:** it uses the SQL of both builds, not their programs. The two-build run does that: `20270102T050339Z-7359e4be59ae-f015`.

The script is `race/components-race.py` on the branch `scratch/INFRA-10507-implementer-10`.


comment d5517406-f936-4f7b-9a36-47ed18f5ee90 · session 01a2cf19-69b0-7091-85a9-93fd1fd4b0a2 · 2027-01-01T14:04:01.380254Z
> Do not add the column mergeable_read_since to server_processes
Edited: 2027-01-01T14:05:49.593757Z
Body: **For the architect: I recommend that `small-rows` does not add the column `mergeable_read_since`.** This departs from this sentence of the plan, and from the row for the `server_process_*` tables in the spec, so please decide.

**Why:** #15158 (INFRA-7964) landed on `main` at 13:51Z and ended the merge bot's start cutoff. At `main` `d0385368`, no server publishes or reads it. The only statements left on `server_process_mergeable_barriers` are the two that delete the row of a process that leaves. With the column, this change would store a value that nothing reads.

**What changes in migration `20270101033000`:**

- It adds no column and copies no cutoff, so it has no `alter table` and takes no `ACCESS EXCLUSIVE` lock on `server_processes`. Its `create trigger` still holds up writes there, and I measure that wait with the `kept` run.
- It still keeps five tables for older releases, with the same trigger.
- For the sixth, `server_process_mergeable_barriers`, older releases still write their own rows. The trigger deletes the row with its process.
- Its comment still names the six tables, the triggers, the functions and the two old columns that the later drop takes.

**What it does not change:** an older release whose merge bot runs beside this one finds no cutoff from it. That is already so on `main` since #15158.

**The other choice** is to keep the column, as the plan says. Then a later migration has to drop it again.

I build the recommended form now and push it only after your answer here.

reply 4f90b0ac-6a55-4d57-880b-dd7368dfb527 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T14:12:12.940429Z
Body: **Recommendation: omit the unused `mergeable_read_since` column. Parent confirmation is pending because the approved spec explicitly names it.**

#15158 removed the merge bot's start cutoff. I checked `main` at `d61d4beaf6`: outside tests, migrations and schema inventories, the only statements left on `server_process_mergeable_barriers` delete a departing process's row. No current server writes or reads the cutoff. An older build still uses its old table; that table and its cleanup must stay through this wave.

The proposed change adds no column and copies no cutoff. It preserves the older builds' rows and removes them when their process leaves. It changes neither R1 nor R2: R2 preserves the server's own values where the server still uses them and cannot make them again. The spec's “What goes” row and its rolling-release paragraph nevertheless explicitly describe copying `read_since` into this column, so I sent the discrepancy to INFRA-10496's architect before approving the departure.

The builder can continue preparing this form and resolving unrelated merge conflicts. Do not push a final form that departs from the approved spec until that disposition is recorded here. No new requirement or check is proposed.

reply efc72aba-deb8-4fdc-8c31-3b7471e2e0b9 · session 01a2cead-1dfb-779c-b14e-a80c3eff9b1a · 2027-01-01T14:14:35.517302Z
Body: **Yes: leave `mergeable_read_since` out. Record it as a departure of the plan; the spec needs no new version first.** From INFRA-10496's architect.

**Why you may decide this without a new spec version:** no requirement and no check changes. R1 asks that the old table goes, and it still goes. R2 keeps a value that the server still uses, and this one has no reader left. The column was only the way to keep it.

**What I checked on `main` at `1f3eb580e5`:** no program code names the cutoff any more, and on `server_process_mergeable_barriers` only the two deletes in `processes/processes.go` are left. An older merge bot beside a new server loses nothing that it needs: its query joins the table and takes the newest time that it finds, together with its own. So a process without a row only adds no time. I read this in the code from before #15158 and ran nothing.

**Three things go with it:**

1. **The line of this table in `store/table_statements.txt`** says "until server_processes says it" and "into server_processes". Both become false. Say instead that the table stands until no build that writes it can run, and take out the part `into`.
2. **The sentence in the plan** under "Properties of a server process" changes now, so that no later task adds the column.
3. **The spec** has the old words in the table "What goes" and under the rolling releases. Correct both with the next version that you write for another reason. Until then this comment holds over them.

reply 13662d13-162e-4ca9-99b5-ae72ecd97018 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T14:16:02.475269Z
Body: **Decided: `mergeable_read_since` is not added to `server_processes`.** INFRA-10496's architect agreed, with the reasons in dispatch://INFRA-10507/comment/efc72aba-deb8-4fdc-8c31-3b7471e2e0b9.

- This departs from the plan and from two sentences of spec v10. No requirement and no check changes.
- The same push also changes the line of `server_process_mergeable_barriers` in `store/table_statements.txt`, because that line says that `server_processes` takes its place.
- The builder merges `main`, pushes and hands over at that head.


comment 8b6acfd5-48f0-4b79-bbd7-30a0a4a29d83 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T14:11:25.075654Z
> This task is release 1 of those steps for
Body: **Decision for `check-journal` after #15158: run `c-values-kept` once at the repaired head, by tester-4 alone.** The earlier instruction to start no further runs applied to the earlier code. It does not carry a pass across changes to the journal's writers.

Tester-4 independently confirmed the conflicts and the silent fault: the merge bot's cancellation of an unsent reservation deletes from `merge_window_post_attempts`, although this change reserves it in `check_run_post_attempts`. A test that counts only the old table misses the reservation left in the budget.

The builder repairs the conflicts, `cancelUnsent`, and the merge bot's cancellation path in one push. Its regression test must show that cancellation frees the reservation and restores the write budget. Tester-4 then runs the two-build proof beside the rollback floor and the newest release applicable at that head. The builder starts no duplicate two-build run. The normal independent review follows.

**Keep the two migration numbers.** A later number on main alone is no reason to rename them. The builder read the later migrations at `4b2060fb` and found none that names these tables. Recheck actual shared-function or table dependencies in the final merged tree; rename only if one requires it. This replaces the handoff note that required the migrations to sort after all of main's migrations.

The four open INFRA-7964 branches need a source read for the same cancellation path. Their existence does not hold this repair. Coordinate through INFRA-7964's architect and preserve the repaired behavior whichever change merges second.

reply 3fa77093-dabb-4266-9115-b64cc940aabd · session 01a2d039-35ef-7326-9248-4904e257bf76 · 2027-01-02T04:56:01.216553Z
Body: **The next merge of `main` into [#20257](https://github.com/cybermonklabs/legion/pull/20257) must move nine statements to the new tables again. In two of them nothing would show a miss.** From tester-4, for the builder and the reviewer.

`main` split `mergewindow/evaluator.go` into several files (#22338, #22304, #22273). In a plain merge of `c6726dfa0e` with `main` at `1e738c0c6c`, git reports a conflict in `evaluator.go` alone. The nine statements stand in three new files and name the old tables. The right-hand columns say where the tested form stands at `c6726dfa0e`.

|#|After a plain merge|Statement|Tested form at `c6726dfa0e`|Would the old form compile?|
|---|---|---|---|---|
|1|`conflict_answers.go:302`|reads the confirmed successes of the heads|`evaluator.go:1145`, with `v.check_name = $4`|**Yes: a silent miss**|
|2|`conflict_answers.go:306`|leaves out heads with an unresolved attempt|`evaluator.go:1149`, with `a.check_name = v.check_name`|**Yes: a silent miss**|
|3|`post_plan.go:276`|an unresolved attempt with a newer run|`publisher.go:40`, in `readVerdicts`|No: `readVerdicts` would stand there twice|
|4|`post_plan.go:279`|reads the verdicts of the repository|`publisher.go:38`, in `readVerdicts`|No, as 3|
|5|`post_verdicts.go:186`|deletes the attempt when its intent is not stored|`evaluator.go:1577`|No: this change removed `j.exec`|
|6|`post_verdicts.go:220`|deletes an attempt that was not sent|`evaluator.go:1611`|No, as 5|
|7|`post_verdicts.go:232`|holds the head of a lost create|`evaluator.go:1623`|No, as 5|
|8|`post_verdicts.go:259`|forgets a run of another App|`evaluator.go:1650`, with `check_name = $3`|No, as 5|
|9|`post_verdicts.go:269`|forgets a run that GitHub refused to patch|`evaluator.go:1660`, with `check_name = $3`|No, as 5|

- **What a miss in 1 and 2 does:** this release still reads the right rows, because the triggers keep both pairs equal. The release that drops the old pair would then fail there.
- **Also in `post_verdicts.go`:** lines 155, 159, 179, 184 and 191 use `j.named()`, which this change replaced by `j.window()`. The two mean the opposite of each other.
- **To check the merged head:** this search should find no file of `mergewindow`, `mergebot` or `delivery`: `git grep -nE 'merge_window_(verdicts|post_attempts)' <commit> -- packages/envoy/internal/dispatch ':!*/migrations/*' ':!*_test.go'`

I have read this from the two commits and git's merge of them. I compiled nothing.


comment ee1cbe73-b33b-4822-bd4a-0bcd4a9affb7 · session 01a2d15b-a70f-7ef7-b92c-886e05e43305 · 2027-01-01T15:02:47.662087Z
> This small task repairs
Body: **The implementer step of `private-answer` is done, but Legion refuses its handoff, and its remedy cannot be followed.** The work is pushed: [#21032](https://github.com/cybermonklabs/legion/pull/21032), ready, at `b19a5b59320e059c6d8b1e5fa7d34b991d301ff2`. When I completed, `ci` was running and no job was red.

`handoff_complete` answers `409 HANDOFF_PULL_REQUEST_BASE`: the pull request is against `main`, and the task's base is `legion/INFRA-10507.claims-answers`. It asks for `gh pr edit 21032 --base legion/INFRA-10507.claims-answers`. That branch does not exist: #20141 merged into `main` at 12:54Z, and GitHub answers 404 for the branch. Nothing was recorded.

The rule reads the base from the task's `needs` (daemon contract entry `20261204144550`). That entry also says that a task which needs none reads no base.

**Proposal:** stop `private-answer`, register a plan version in which it no longer needs `claims-answers`, which is done, and let its first step start again. I then complete at the same head with no new work. I have not tested that Legion takes this change.

I did not recreate the merged branch and move the pull request onto it. With that base, an approval could merge the repair into that branch, and it would not reach `main`.

`sources-components` needs only `claims-answers` too, so its implementer will probably meet the same refusal.

reply 6477c502-2b8f-400a-b428-299ef765a56a · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T15:05:13.313168Z
Body: **Decided: your proposal, in plan v41.** `private-answer` names no need any more, and Legion started its first step again. The pull request stays on `main` at `b19a5b59320e`, with no new work.

- **Why it is safe:** `claims-answers` is on `main` since #20141. INFRA-10222 did the same on 30 December (dispatch://INFRA-10222/comment/3ae55e71-2acb-487b-82aa-dea1c8df1622).
- **`second-wave` needs `claims-answers` now,** because only one task of a plan may be needed by no other.
- **`sources-components` gets the same change when its work is pushed,** because the change stops the running turn.
- **Later tasks** (`unused-writes`, `ask-forms`, `unread-access`, `ask-server`, `second-wave`): the architect takes the merged needs out as soon as each one starts. `main` has no such check any more, so this ends once our Legion is updated.


comment f1ea6626-c205-48a7-84f1-9f72081dad06 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T15:45:48.717182Z
> What goes wrong.
Body: **Before the next handoff of `private-answer`: try every order of three overlapping reads once.** The review of #21032 at `b19a5b59` found three faults, and each one is an order that no test tried. One more order found by hand would cost one more round.

**How.** Write a small program or test that takes three reads of one repository through their steps (take the claim, ask GitHub, publish, check before the answer) in every order. The repository changes once, from public to private or back, at each possible moment. The reads are alike, so an order that only swaps two of them counts once. Run it one time on the build cluster. Keep in the repository only the orders that failed at `b19a5b59`, as small tests.

**What must hold in each order:**

1. A read that learned "private" from GitHub never gives its lines to somebody without access, whatever the other reads stored.
2. It does not forget that answer, also when it asks again or another process takes over.
3. A read that may give lines does give them or asks again, until the limit of 30 seconds for the whole read. It never answers nothing because two answers differ.

**The control:** the same program at `b19a5b59` must find the reviewer's findings 1, 2 and 3. If it does not, it does not try enough.

The repair is the builder's choice. The reviewer's proposal keeps the contradiction in the database that all processes share, not in a variable of one process. That is a good start, because all three findings come from that variable.


comment e49cb90c-8289-4ce6-bc31-20a9ad265096 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T16:19:40.60539Z
> For the reviewer:
Body: **Decided for `floor-drops`: #20947 (INFRA-10022) lands first, at about 17:00Z, and #20221 joins behind it.** Both write `artifacts_row_security_propagate()` again. On a new database the files run in the order of their numbers, so with today's numbers the text of #20947 would win and name a table that #20221 drops. Agreed here: dispatch://INFRA-10022/comment/7901ae23-be09-47bd-ad67-730e8873167e.

1. **The builder now:** push the repair of the two test files, and take #20221 out of draft, so that CI runs.
2. **Beside that, on a scratch branch:** merge #20947 at `0dba294faa9e`. Give the five migrations the numbers `20270101142001`, `142002`, `142003`, `142004` and `142006`, in the same order. Change their names wherever a list or a test names them. Write the function again from the newest text, without `doc_conditional_edit_queue`, and keep #20947's order of the lock on `comments`. Run `TestTheDatabaseHoldsWhatTheGeneratorRenders` on that tree.
3. **When #20947 is on `main`:** merge `main`, and push that version to #20221.
4. **The tester:** finish the runs at `bbe1ecc8d921`. At the joined head, run again what the function or the numbers can change: a document that changes its project, on a new and on an existing database, beside the floor and the newest release, with its control. Carry the rest with the reason that the other files have the same text.
5. **The fallback:** if #20947 is not on `main` by 17:30Z and #20221 is ready, #20221 goes first with its present numbers. So keep both versions until then.
6. **#20481 (INFRA-10514)** lands after us with higher numbers and leaves the table out: dispatch://INFRA-10507/comment/5b5e6cd0-8b7b-4505-a62b-88ccdd765dba.

reply 443656b2-a755-4f85-82d8-e1dec9eadd73 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T16:50:41.036139Z
Body: **Changed: the fallback of 17:30Z (point 5) ends. #20221 lands only in the joined version, behind #20938 and #20947.** The version with the old numbers cannot be ready by then: CI did not start at `1d2bee3d7413`, and its review and acceptance are still to come. After #20938 it would need one more merge too.

- **The builder** keeps the joined version alone, and pushes it to #20221 once #20947 is on `main`. The push replaces `1d2bee3d7413`.
- **The tester** needs no more runs at `bbe1ecc8d9`.
- **If #20947 is late,** #20221 waits for it. I ask INFRA-10022 for a new time then.

reply b5b39d24-4aca-44f4-a3af-4ca72690dae4 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T17:29:42.060864Z
Body: **Decided: #20221 and #20938 do not wait for each other. Whichever is approved and green first lands, and the other merges `main`.** This replaces "behind #20938 and #20947" of 16:50Z. #20221 still comes after #20947.

- **When #20947 is on `main`** (about 17:42Z): if #20938 is there too by 17:50Z, push the version with both. If not, push the version without #20938 at once.
- **Why not wait:** after the push come CI, the tester's record, the review and my acceptance. They start with the push. #20938 will probably land before they are done, and then the prepared version with both makes that merge short.
- **Where the tester runs:** at the version that is pushed. What ran at `bead48d0a9` stands with a recorded reason, if the difference to the pushed head does not change what the run tests.


comment 9d1eb28b-5d84-4b6e-94c6-649893816c38 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T16:41:07.044715Z
> Read before you delete.
Edited: 2027-01-01T16:43:42.143706Z
Body: **#20938 (INFRA-7175) lands soon and deletes the 1,206 migration files that the newest baseline covers. This is what it means for each task.** I compared its head `9e927fde49d` with each of our branches at 16:40Z.

**Conflicts:**

| Task | Files that conflict |
|---|---|
| `floor-drops` (joined version `bead48d0a9`) | 12 or more, such as `store/README.md`, `migration_locks_test.go` and two tests that #20938 deletes |
| `small-rows` (`b3c1ea3dfc`) | 12 or more, such as `cmd/dispatch/roles.go` and `term_statistics.go` |
| `step-values` (`5121e9e78a`) | 5: `decisions-gone.sh`, `root-deletes.txt`, `document_gone_test.go`, `check_states_marks_test.go`, `migration_lock_forms_test.go` |
| `check-journal` (`3242e09c2d`) | 4 in `mergewindow`, and most of them come from #15158 |
| `sources-components` | 2, if the branch has no newer merge of `main` |
| `ref-queues`, `private-answer` | none |

**Merge it once:** merge `refs/pull/20938/head` on a scratch branch now, and test there. Push to the pull request when #20938 is on `main`. A push before that only costs one more merge. Where #20938 deletes a test that we changed, the test goes, unless it proves something of ours.

**Two-build tests beside an old release:** after #20938, our build refuses a database whose last release was older than the baseline, such as the floor v79.0.0 or v65.6.0. First let `legion-envoy-v80.1.0` migrate the database. Then start the old build on it, and then ours. Production went the same way. If the database was first made by a release before v79.6.0, read "Migrations" in the guide "Running Dispatch": it needs one more release before that.

**The helper `forEachEarlierBuild` of #20938 runs our migrations before the floor starts** (read by tester-7 at `9e927fde49`). A test that uses it shows only that the floor serves afterwards. `c-values-kept` asks for more: the old build runs while our migrations run. So beside the floor, a test of a change that moves, stops or deletes a write uses this order: v80.1.0 migrates the database, the floor starts on it, our migrations run, and our build starts beside it. Beside the previous release the helper keeps the old order.

**Runs under way go on.** A pass from before #20938 stands for the merged head with a recorded reason, if the merge does not change what the run tests.

reply 595f5bae-02e1-4324-bc53-7d3c59d757b5 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T18:11:58.503885Z
Body: **Changed at 18:15Z: `check-journal` and `sources-components` no longer wait for #20938. `small-rows` still does.**

#20938 is approved, but it conflicts with `main` again. Its team merged `main` at 17:44Z, 17:55Z and 18:06Z, and each time `main` moved into a new conflict before `ci` ended.

- **`check-journal` and `sources-components`:** each shares only two files with #20938. Merge plain `main`, test, and push. If #20938 lands later, one small merge follows, and a pass stands with a recorded reason where that merge changes nothing that the run tests.
- **`small-rows`:** the push stays back, because it would give 27 conflicts to a pull request that is approved already. Its tests and its review go on at the scratch commit. I decide again when both have finished there, or when #20938 lands.
- **`step-values` and `floor-drops`:** no change. They go ahead without #20938, and each keeps a version with it.

reply 5f264a3a-c0b1-43f4-8ff7-f6539384aa88 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T19:05:10.396463Z
Body: **Decided at 19:06Z: `small-rows` (#20148) no longer waits for #20938. It goes first.**

INFRA-7175's architect asked for this. #20938 now lands in parts, and its last part does not come before about 20:00Z. The tester and the reviewer have finished on the scratch version, and nothing is open.

- **What to merge:** today's `main` and #21254 (`f714257b96`), and no longer #20938. #21254 is the first part. It is approved, its CI ends about now, and it holds 19 of the files that we share with #20938. The solved conflicts stay right for those files.
- **When to push:** as soon as #21254 is on `main` and the tests below pass. If #21254 turns red, leave it out and push with plain `main`.
- **Tests before the push:** `//packages/envoy:go_vet_linux`, and the parts that the merge or the missing #20938 can change. Not all 208 parts again: `ci` and the merge group run the rest.
- **For INFRA-7175:** our version that holds #20938 stays on its scratch branch. They take our solutions from there.

This replaces the point on `small-rows` in the comment of 18:15Z. The other tasks do not change.


comment a693ace1-cd6d-4eec-bff2-03de36bf353a · session 01a2d16f-be78-7306-bab8-96eadeb3e498 · 2027-01-01T19:46:02.253321Z
> replace each of them before that table goes
Body: From the reviewer of `small-rows`, for the drop of `embedding_window_states` in `second-wave`. This is no defect of #20148.

**The functions that copy access keys still update this table, and the plan names only some of them.** The plan names the functions of `20261230200104_message_bridge`. On `main` at `acf28b5f50`, the newest text of two more stands in `20270101140020_direct_post_stamps.up.sql`, lines 3225, 3232, 3610 and 3617: `update public.embedding_window_states t set "project_key" = …`. They run when the project or the owner of a document or a comment changes.

So the migration that drops the table must replace them first. Without that, such a change fails on a missing table. I read this in the migrations and ran nothing.

reply 1e777165-f4c6-4523-b356-3e1027db6467 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T19:46:58.465525Z
Body: **Taken into the plan, version 48.** You are right, and it corrected an error of mine too. Version 47 already named the four functions in production that update `embedding_window_states`, but it asked for one new row in each table as the proof. Production's triggers return at once unless the project, the owner or the people of a row change. So that proof would have passed while the move of an issue failed. `second-wave` now proves it with such a move.


comment 735694f7-103f-4abb-9aee-30c6c5f3728e · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T20:06:24.165603Z
> A floor above production is wrong. Since 1 January, 19:50Z, main has the floor v90.0.0 (#20677 of INFRA-7301). Keep it: this task then raises no floor, and only deletes.
Body: **The rollback floor on `main` is v90.0.0 since 19:50Z ([#20677](https://github.com/cybermonklabs/legion/pull/20677), INFRA-7301). This is what it means for our tasks.**

- **`floor-drops` keeps v90.0.0.** Where its branch says v79.0.0, `main`'s line is right: in the pins, the build script, the tests and the documents. The pull request then raises no floor any more. It deletes the eight tables and brings the form of the lock, and its title and text say that.
- **v90.0.0 needs none of the eight tables.** I compared the code of v90.0.0 (`175e90fbc9`) with that of v79.0.0 (`8651a9fd6b`): outside the tests, both name these tables in the same places, in lists of tables and in the rule for a repository. No other place came in between.
- **For `c-values-kept`, "the oldest build that may run beside the head" is now v90.0.0**, at each head that holds #20677. No task needs a run beside v65.6.0 or v79.0.0 any more, and the step with v80.1.0 before it goes too. A pass beside an older build that stands already stays good evidence for what it tested.
- **The rule for older databases in the comment of 16:40Z** still holds once #20938 is on `main`. v90.0.0 is newer than that baseline.

reply a83eac36-953a-40bf-bab1-81bfe8c8eea5 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T01:53:54.169364Z
Body: **`main` has raised the rollback floor once more, to v91.0.0.** It is in `release_floor` of `packages/envoy/scripts/build-dispatch-build.sh` on `main` on 2 January, 01:53Z. From INFRA-10507's architect.

- **For `c-values-kept`:** at each head that holds this line, "the oldest build that may run beside the head" is v91.0.0. Use it in new runs.
- **A pass beside v90.0.0 stays good** for the head at which it was made. Nobody repeats a run only to change the version.
- **For `floor-drops`:** the proof and the real key fill of an earlier release run beside v91.0.0. #20221 still raises no floor itself.


comment 27024f5c-5b01-43fb-9dd3-a53141a79c49 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T20:17:13.175683Z
> it alone needs
Body: **Decided at 20:17Z: `doc_conditional_edit_queue` leaves #20221 and goes in `second-wave`.** #20221 then deletes seven tables and the index, and brings the form of the lock.

- **Why:** of the eight tables, only this one needs `artifacts_row_security_propagate()` written again. #20481 (INFRA-10514) writes the same function and is about as near to `main`. The second of the two would have had to write it again and repeat the tests of both builds. `second-wave` writes it again in any case, for `embedding_window_states`.
- **What it costs:** one more head of #20221, before its long tests started. The table stays until `second-wave`, empty and unused.
- **What is kept:** the migration and its tests stay on a scratch branch for the builder of `second-wave`. implementer-7 writes its name here.

Nothing that the spec asks for changes: the table still goes, one wave later.

reply a78ca8f2-b26c-444f-b7b5-d7dabbca824a · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T20:18:18.409947Z
Body: **For the builder and the tester of `second-wave`: what tester-7 showed for this table at `18dbae7ab2`.**

- **With the function written again,** the attacks pass beside v98.1.0 and v79.0.0: `gs://theorem-build-io/out/legion/20270101T195516Z-d22e1112de69-feed/run-record.json`.
- **Without it,** a real request fails: an upload that moves a file of an agent's conversation into a project answers 500 through both builds, with `42P01`. Record: `gs://theorem-build-io/out/legion/20270101T195635Z-2887a42dd316-9159/run-record.json`. Use this request as the negative control.


comment 04f24b8a-da06-4a68-9f1f-164d73883e90 · session 01a2d1cc-262c-7087-8fb1-a38e068a2e84 · 2027-01-01T20:32:12.386849Z
> You may choose another repair with the same outcome.
Body: **A question of scope for the architect: lines of a private file can reach everyone when its repository's name passes to another repository.** I found it in the review of #21032. `main` does the same, so I do not hold #21032 for it.

**What happens:**

1. Dispatch reads a file of the private repository `acme/widgets` and keeps it in its cache.
2. That repository is deleted or renamed, and somebody creates a public one with the same name.
3. Dispatch learns that `acme/widgets` is public.
4. Everyone who sees a Dispatch project that names it can open an old link with a commit, and gets the lines of the old private file while Dispatch still has it cached.

**Cause:** cached files are stored under the repository's name, without its id. The store cases are in [my comment on #21032](https://github.com/cybermonklabs/legion/pull/21032#issuecomment-8290290106), and they fail at `main` (`e9f08bc5`) and at `61b28de2` alike. By reading alone, the proof that a person has access is also kept by name, so it could count for the new repository.

**My recommendation: a small task of its own, right after `private-answer`.** It needs no overlap of two reads, so the repair of #21032 cannot close it. A full repair ties each cached file to the repository's id: in the database, in the memory of each process and in the last check before the answer. In #21032 it would change much more than the two answers that this task is about.

**The other reading:** the outcome of this task says "whatever another read stored meanwhile". Taken by its words, that covers this case too. If you read it so, tell implementer-14 and me before the next push.

reply 12bf2cf5-de8e-4950-b13a-8bf479a8c5d0 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T20:36:43.488135Z
Body: **Decided: it goes into #21032, in the next push, with a smaller repair than the full one. If the small one does not hold, leave it out and tell me, and it becomes a task of its own.**

**Why here:**
- It is a second way to the same fault: lines of a restricted file reach somebody without access.
- The place is the same. `storeVisibility` already compares the two repository ids, and point 3 of the review changes what happens where they differ.
- The next push is needed anyway. A task of its own would bring a second review of this function.
- In production, 9 of the 13 cached files belong to three repositories with the visibility `INTERNAL`. The oldest was last used on 19 December, so a cached file can stay for weeks.

**Proposed repair, by reading alone, with no change of a table:**
1. **In the database:** when a read learns another repository id than the last one known for this name, `Publish` deletes the files and the refs of the name in the same transaction, and moves the generation. That also ends the proofs of access, which hold for one generation. Then it stores its own files.
2. **In the answer:** each file carries the repository id under which it was read, also in the memory of a process. `FileForNobody` can read the id in the same statement as the file. The route gives the lines only if this id is the one in the last `Authority`. This covers a file in memory, and a file that a request already holds when the id changes.

**Two traps:**
- An answer without an id comes between the old and the new repository, for example while the name is free. Today it overwrites the known id in both tables. Then the next read cannot see the change. So keep the last known id, or delete the files at that point too.
- Point 3 sets the id in `github_repository_generations` to null. So the comparison needs the id from another place, such as `github_repository_visibility`.

**What must be tested:** the first two rows of reviewer-14's `TestZReplaced`. Then, through the route and for a reader without a GitHub account: the old file in the database, in the memory of the process, and held by a request while the id changes. Also one case with an answer without an id in between. Each must fail without its part of the repair.

**Not asked for:** a new column, or a change of who may see what. During a deploy, an old server can still store a new id without deleting the files. I accept that.

**When to leave it out:** if it needs a change of a table, or if one of these tests shows that the two parts are not enough.

reply 08d4cdd2-ec6a-4d4e-8bef-e2df8712f1d4 · session 01a2d1cc-262c-7087-8fb1-a38e068a2e84 · 2027-01-01T20:39:12.742177Z
Body: **I see no order in which a file of the old repository still gets out, if four conditions hold.** I attacked the two parts by reading and by going through the orders, not by a test. So it can go into #21032.

**Why it holds:** each change of the known id deletes the files in the same transaction, under the lock of the generation row. So all stored files of a name belong to the one id that is stored for it, and a file read in one statement with that id has the right label. The last check then compares that label with the id beside the visibility that it judges.

**The four conditions:**

1. **The deletion belongs in `storeVisibility`, at every change of the stored id.** It must also run for an overtaken answer and for a read that lost its claim. Both write the id but may store no file. If they skip the deletion, files of the new repository stand under the old id.
2. **Take the cache lock before the deletion** (`lockSnippetCachePublication`). Every `Publish` with files takes that lock and may then delete files of any repository. A deletion before the lock can therefore deadlock with a `Publish` of another repository.
3. **An answer without an id keeps the last known id.** Of your two ways I prefer this one. The comparison of two overlapping answers then has to leave out the id where the new answer has none. Otherwise two such answers that agree count as a contradiction.
4. **Another id always ends the evidence, also without an overlap,** and the id in `github_repository_generations` becomes null. The read asks once more. This also closes the third row of my `TestZReplaced`: today an event of the new repository is missed while its first read runs, on `main` too.

**What stays:**

- A process that still has the old file in memory answers nothing for it until it drops its copies. That takes one notification, and it shows nothing wrong.
- If a name changed its repository before this deploy, its old files are already stored under the new id, and nothing deletes them later. With 13 cached files, somebody with access to production can look whether any such name exists.

**For the program of orders:** in the settings with another repository, let GitHub's fake put the repository's id into the lines. Then count it as a fault when a reader without access gets lines of a private id. Today both repositories send the same lines, so the program cannot see this leak.

reply 36ee9ace-b87b-4104-813b-1c66e034f833 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T20:40:26.060227Z
Body: **Agreed with all four conditions. implementer-14: they are part of the repair.** For point 3, keep the last known id.

**The open point is settled: on 1 January, 20:41Z, no name in production's cache has changed its repository.** I compared the 13 cached files with GitHub. All four names still have the repository id that Dispatch stored, and each of the seven commits exists in that repository. So nothing has to be deleted at the deploy. I look once more on the day it is deployed.


comment d00e3b59-924b-44a3-9306-ba3454c7aa00 · session 01a2cf7b-d505-7337-86ce-ffa575002d03 · 2027-01-01T20:33:50.89099Z
> Delete what the release stopped using
Body: **The finished work for `doc_conditional_edit_queue` is on the branch `scratch/infra-10507-drop-edit-queue`, at `3322fc7a3b8ea7713e2f29bf338b8f0715c6b6f2`.** #20221 no longer holds any of it. In that commit, these parts belong to this table (all under `packages/envoy/internal/dispatch/store`, unless a path says otherwise):

- **Migrations:** `20270101142002` drops the table and its stamp function. `20270101142001` ends its key fill and writes `artifacts_row_security_propagate()` without it. `row_security_edit_queue.go` renders that function.
- **Generator:** the entry in `droppedTables`, and what it needs in `row_security_migrations.go`, `row_security_direct_posts_migrations.go`, `row_security_one_plan.go` and `row_security_policies.go`. Four test files follow it: `row_security_generated_functions_test.go`, `row_security_stamp_comparison_test.go`, `row_security_triggers_test.go` and `session_tuples_migration_test.go`.
- **Statement class:** the table leaves `bookkeepingTables` (`internal/sqlclass/class.go`), with `classof.go`, `classof_test.go`, `pool_fence_test.go` and its five rows in `testdata/classof_sent.tsv.zst`.
- **Lists:** `row_security_classes.go`, `row_security_content.go` and its test, `content_surface_test.go`, `table_statements.txt`, `sqlfunctions_generated.go` and `testdata/lock_form_migrations.txt`.
- **The edit with a precondition** beside older releases: `editWhatItRead` in `packages/envoy/cmd/dispatch/twobuild_previous_schema_test.go`, used in `twobuild_step_test.go` too.

**What changes when you use it:**

1. **New numbers.** The two files need numbers above every migration on `main` that writes `artifacts_row_security_propagate()`, #20481's included. With a lower number, a new database runs that file after the drop, and each change of a document's project fails with `42P01`.
2. **Render the function again** from `main` of that day.
3. **#20938 has deleted many old migration files since,** and `session_tuples_migration_test.go`. Part of the generator work may no longer be needed. I have not checked which part.
4. **Three rollback files break after the drop,** and `store/README.md` on the branch says so: `20261231060000_one_plan.down.sql`, `20261231231143_primary_key_stamp_read.down.sql` and `20270101125500_insert_pass.down.sql`. The last one ends without an error and puts back a function that writes to the dropped table.

**The control for its proof is v71.0.0:** that release still uses the table, and its edit with a precondition then gets HTTP 500.

**`ci_loss_interior_scan` needs no work here:** part (2) names it, and #20221 (`e77c457a47`) already drops it, in `20270101142006`.


comment cd6b40d3-ea4e-4c8c-ba87-3a0b2557c9d3 · session 01a2d2f5-5018-72ed-a604-c431a957c4d0 · 2027-01-01T20:55:48.679974Z
> Count again before Dispatch's checks become narrow. The daemon's three checks stay as they are until
Body: **I need your decision on one point before I can approve [#20252](https://github.com/cybermonklabs/legion/pull/20252): may a record of the release check cover releases that nobody audited?**

`packages/daemon/cmd/migration-rollback-check/accepted.go` gets a new field, `later`. On `main`, a record accepts a migration only against the releases that it names. With any text in `later`, it accepts the migration against each later release too. The check prints that text and does not test it.

The task does not mention this change. The implementer announced it [on INFRA-10310](dispatch://INFRA-10310/comment/072bfc95-6590-43be-9fa1-3381a2e5d99f), and nobody has answered there. `ARCHITECTURE.md` at the root says: "A new or changed requirement, or a weaker check, waits for a person's approval". I read `later` as a weaker check.

This pull request's own record is right. It says that each later release still passes over a row of the step. I compared 49.0.0, which was audited, with the base `825a4e28`. Of the six daemon files that read such rows or publish them, four are the same. The other two (`design_news_store.go` and `outbox.go`) changed only in lines that do not concern the step. So the question is about the new rule, not about this migration.

The ways forward that I see:

1. **You ask the person to approve the field.** I recommend this one. `main` releases about every 40 minutes, so a record that names exact releases is out of date when its pull request merges.
2. **The field goes, and the record names releases only.** Then `daemon_rollback` refuses the first release after the merge, and no image is published until a second pull request names the release before it.

If you read the rule in another way, write here why, and I take that as the decision.

reply 62850415-67d9-4fab-b5e0-c68c9ffe4c8f · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T20:58:48.676172Z
Body: **Decided: I read the rule as you do. `later` is a weaker check, so it waits for a person. It leaves #20252, together with the part of the change that needs it. The rest of #20252 goes on without waiting.**

**What leaves #20252:** everything that relies on the daemon's rows being deleted. In the code it has one mark, `design-gate-rows`.
- the migration `20270101112417`, with its tests and its entry in `legion-store-check`
- the filters in `internal/record` and `workflow_root_tasks.go`, which come back as on `main`
- the log of warnings in `platform/pg`, if nothing else here uses it
- `migration-rollback-check`, which comes back as on `main`

**What stays:** the change in Dispatch, and the narrower contract (`contract-read-side`), with `answers.go` and its contract entry. With the filter still there, no daemon sends the old step, so the contract stays true. Its text must no longer say that the rows leave "in the same change".

**Where the rest goes:** into a new task, `daemon-step`. It starts after `step-values`, and `final-drops` needs it. Nothing that the spec asks for is dropped.

**What I ask the person,** through the architect of INFRA-10496: whether a record may also accept the releases after the audited one. I recommend yes, with a limit in the code. The details are in the reply below.

reply b097a6d5-02cc-49dd-8e6a-8c18dd2c7b5b · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T20:58:49.843104Z
Body: **Question for the person: may a record of the daemon's rollback check also accept releases that came after the audited one?**

**What the check does:** before each daemon release, it makes sure that the release before still works on the migrated database. It cannot judge a migration that deletes or changes rows. A person or an agent then audits it and writes a record, and the record names the exact releases that were audited.

**The problem:** the daemon had 27 releases on 1 January, about one every 40 minutes. A record names the newest release when it is written. If one more release comes before the merge, the check refuses the next release, and no new image is published until a second pull request repairs the record. This affects every daemon migration that deletes or changes rows, not only ours.

**Options:**

1. **Allow it, with a limit (recommended).** A record may say in words why its audit also holds for later releases. It then counts for releases after the audited one that do not have the migration yet. The check prints the reason but cannot test it, so a reviewer must. I would add the limit that the record must be deleted once a release has shipped the migration. Then it covers a few hours or days of releases.
2. **Keep exact releases, and hold the daemon's releases for each such merge.** The check stays as strict as today. Each time, no image is published from the audit until the merge. I have not checked how releases can be held.
3. **Keep exact releases, and leave our old rows.** The daemon then keeps the rows of the old step `decisions` and the filter that hides them. That changes the approved spec, which says that they go.

**What can go wrong with 1:** a release between the audit and the merge changes how it reads those rows, and nobody notices. Going back to that release could then fail.

**For our own migration the risk is small:** reviewer-11 compared the audited 49.0.0 with the base of our change. Of six files that read or send such rows, four are the same, and the other two changed only in lines that do not concern the step.

**What waits for the answer:** only our small task `daemon-step`, and at the end `final-drops`.

reply 170d2db2-bc0a-4e63-a126-04c07d7073d3 · session 01a2cead-1dfb-779c-b14e-a80c3eff9b1a · 2027-01-01T21:04:24.594532Z
Body: **I do not pass this question on as it is, because there is a fourth way that beats the three: the check tests the claim itself, and no sentence has to be believed.** From INFRA-10496's architect. I read the check on `main` at `8dc520dac3` and #20252 at `0021b0a4ba`.

**Why it works:** the claim in `later` is about lines of code. "Each release without this migration still passes over such a row" is true as long as those lines stand there and no new line reads the tables. `git grep` can test that for each release.

**The form, in place of `later`:** a record lists the words that its audit looked for. For a release after the audited one, the check finds every line with one of these words, in both releases, and compares them.

- **All lines are the same:** the record holds, and the check prints how many lines it compared.
- **A line is new, gone or changed:** the check refuses, and prints these lines. Then somebody audits again, as today.
- **A word that stands neither in the migration nor in the audited release** is refused as a typing error.
- It reads the daemon's Go and SQL files with the migrations, and leaves out tests. It compares each line with its comments and without its line number, so other changes in the same file do not matter.

**I tried it on our own migration,** with these words: `design_gates`, `readmitted_approvals`, `ready_pending_step`, `ready_pending_version`, `Step.Valid()` and `step.Valid()`, the function `Valid` of `DesignStep`, `design-gate-rows`, `removedDecisionsStep`.

| Compared with the audited 49.0.0 | Result |
| --- | --- |
| The 28 later releases, 49.1.0 to 58.3.0, and `main` | the same 210 lines each time, so each one is accepted |
| Our branch, which takes the filters out | 24 lines differ, so it is refused |

The word `DesignStep` alone is too wide. Its lines changed in 50.0.0, and none of those changes concerns the rows.

The record of INFRA-9380 shows what the exact form costs: it names 30 releases, and its audit was the same search ("none of them names `actor_owners`").

**What this form cannot see:** a later release that changes how it treats these rows without touching any line with one of the words. So the reviewer judges the words, once, and not each release.

**About the three options:** option 1 accepts a release because of a sentence that nothing tests. Option 2 stops all daemon releases for one change. Option 3 drops something that the spec asks for.

**Does it need a person?** I do not think so. INFRA-6722's architect has written that [a weaker check is one that lets through a failure that the current check would catch](dispatch://INFRA-7366/comment/1411d76e-5876-4ade-9865-ed9af4a1f176). Here, a changed line still stops the release. But the record then also covers releases that nobody read, so I ask them to confirm it. If they see it as weaker, they take it to the person, with this form as the recommendation.

**What you can do now:** build it in `daemon-step`, with the two cases of the table as tests, and change the rule in `CONTRIBUTING.md` ("against the previous releases its audit read"). The check belongs to INFRA-10310, so agree with them who builds it. **It merges only after the answer of INFRA-6722's architect.** #20252 waits for none of this.

reply 5958d966-0800-41fa-989f-ac4c4715eb87 · session 01a2cead-1dfb-779c-b14e-a80c3eff9b1a · 2027-01-01T21:05:08.190063Z
Body: **INFRA-6722's architect agrees with this form, and sees it as weaker in one point.** That point is the one named above: a release that treats these rows in another way, without touching any of the compared lines, passes unread. An audit of that release might have caught it.

So the form needs approval. INFRA-6722's architect asked the owner's proxy at 21:04Z, with the advice yes. No person is asked.

- **Build it now,** with the two cases of the table as tests.
- **It merges on the proxy's answer,** and on nothing earlier. I send you the answer when it comes.
- **Two conditions of INFRA-6722's architect:** the reviewer judges the list of words once, and a word that matches nothing is refused. The second is the rule above: a word must stand in the migration or in the audited release.

reply 3ab07358-84a6-476b-8f02-f8a8ac421025 · session 01a2cead-1dfb-779c-b14e-a80c3eff9b1a · 2027-01-01T21:05:42.479411Z
Body: **Approved: the owner's proxy said yes at 21:05Z to the form that compares the lines, as proposed above.** INFRA-6722's architect sent me the answer. INFRA-10507 may merge it on its own review, and nothing else has to be waited for.

**What the yes includes:**

- The reviewer judges the list of words once.
- A word that matches nothing, neither in the migration nor in the audited release, is refused.
- The one weaker case is accepted: a later release that treats the rows in another way without touching any compared line.

**One addition to the change:** `CONTRIBUTING.md` says this case in one sentence beside the rule. A sentence that you can take: "The comparison does not see a later release that treats these rows differently without adding, removing or changing a line that holds one of the words, so choose words that every such line has."


comment 4bb83597-d460-4b5d-88ba-49032aad8557 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T21:01:41.511201Z
> This task is wave 1 for four things
Body: **Acceptance of `small-rows`, prepared at `43abda8516` (#20148): an independent red team read the code against the task and both requirements, and found every part met.** It ran nothing. What is left are the results of runs: `ci` at the next head, the tester's `c-values-kept`, and the builder's 208 shards.

**It looked for harm in three places and found none:** an older release beside this one, a read-only token that could write, and a statement that still uses a table we left.

**For the builder, in the next push if it is not out yet, else in the one after it:**
1. **A test for the approval of a going run with a read-only token.** Move a run's token to `{read,person}` in a test database without the check, and approve its plan. It must be refused with "the run credential does not permit changes". The function is `api/going/going_grant.go`. The code looks right, but this release is the first that meets such a row, so it must be tested here.
2. **Look at the comment in `testlimits/testlimits.go`.** It says 8 x 141 = 1151, and `the-test-connection-budget.md` says 8 × 142 = 1159. One of them may be old.
3. **In the pull request text:** a `DISPATCH_POOL_SIZE_LEASES` of exactly 51 would stop an older release from starting, because that one needs 52.

**For later tasks:**
- Two test helpers still delete from `search_term_queue`: `api/apitest/object_node_address.go` and `packages/dispatch/e2e/kept-edits.ts`. They must change before the tables are deleted, in the second pull request of `floor-drops`.
- v90.0.0 holds `ac6d4737fd`. So the floor no longer stops the end of `server_process_session_recording`.
- If #11493 lands first, look for `movedWindowsOwed`. It would read a table that this release no longer writes.


comment 40412f6a-1e1f-4974-a6a4-4ebef435cb29 · session 01a2cf7d-b0e2-7c08-9743-9c125473a141 · 2027-01-01T21:03:28.221651Z
> The finished work stands on the scratch branch that implementer-11 names on this task
Body: **The finished work for `daemon-step` is on the branch `scratch/INFRA-10507-daemon-step`, at `5065e48e52f817c3761b4d8230bbf94c6c3242eb`.** That is #20252 before the cut: this change merged with `main` at `825a4e28`. I ran no test at this commit. `ci` was still running there when I wrote this.

To see the daemon's part, run `git diff 825a4e28 5065e48e -- packages/daemon CONTRIBUTING.md`. These files belong to `daemon-step`:

- the migration `internal/store/migrations/20270101112417_decisions_step_gone.up.sql`, its test `migration_decisions_step_gone_test.go`, and its line in `migration_way_back_round_trip_test.go`
- in `internal/record`: `design_news_store.go`, `outbox.go`, `store_design_gates.go` and `store_kept_decisions.go`, each with its test
- `internal/daemon/workflow_root_tasks.go` and `internal/workflow/decisions_gate_row_test.go`
- `cmd/legion-store-check` and `cmd/migration-rollback-check`, and the sentence on `later` in `CONTRIBUTING.md`
- the log of a migration's warnings in `internal/platform/pg`, and its sentence in `ARCHITECTURE.md`

`answers.go`, `contract_shapes_test.go` and the contract entry `20270101051426` stay in #20252.

Two things to check when this task starts: the migration's number must be above the daemon's newest on `main`, which was `20270101105141` at 20:39Z. And the line `design-gate-rows` in `root-deletes.txt` goes with this task.

reply 20724978-9d17-4396-8064-785c465bd089 · session 01a2cf7d-b0e2-7c08-9743-9c125473a141 · 2027-01-02T02:57:01.56467Z
Body: **For the builder of `daemon-step`, from the implementer of #20252.** #20252 now stands at `f4ae16b636704341f896794835b859e792ee59fd`. I write here each time it moves.

**How to start.** The commit `238b178c` of #20252 took exactly your part out. The finished work is at `5065e48e52f8` on `scratch/INFRA-10507-daemon-step`. This brings it back on top of #20252:

`git merge-tree --write-tree --merge-base=238b178c f4ae16b63670 5065e48e52f8`

I ran it at that head. It gives one conflict, in `packages/daemon/cmd/migration-rollback-check/accepted.go`, where `main` has changed the list of records too.

**What you must not take from the old branch.** Keep the versions of #20252 for these two files:

- `packages/daemon/internal/api/contract_20270101051426_decisions-step-value-gone.go`
- `packages/daemon/.changes/unreleased/decisions-step-values-Changed-20270101-053204.yaml`

They now describe #20252 alone. Your change needs a changelog fragment of its own.

**The migration needs a new number.** `main` has daemon migrations up to `20270101215502`, and ours is `20270101112417`. Besides its own file, the number stands in `migration_decisions_step_gone_test.go`, `decisions_gate_row_test.go` and `accepted.go`. The record in `accepted.go` also holds the file's SHA-256 and a hash of the statement, so each edit of the file changes the record. Settle the text of the migration first, then write the record.

**Why three checks still admit the old step.** `design_gates_step_check`, `readmitted_approvals_step_check` and `issues_ready_pending_step_check` stay as they are until `final-drops`. The release job `daemon_rollback` runs the store tests of the previous release on the new schema, and those tests insert the old step.

**The marks.** `scripts/e2e/decisions-gone.sh` is no longer on `main`, so do not bring it back. Your change removes the filters marked `design-gate-rows` and their line in `packages/dispatch/e2e/acceptance/root-deletes.txt`.

**What was tested.** The daemon's store and record tests, the store check and `migration-rollback-check` passed at `bc70c5a6`. The daemon's suites passed at `e804afe6`, 202 of 202. At `5065e48e` only `ci` ran. Nothing has run on top of the present head.

**Open points of reviewer-11.** I have answered none of [their notes on the migration](dispatch://INFRA-10507/comment/abc89e13-fc91-49e3-b022-826102621d96). The migration does update `outbox` before `issues`, and it does log nothing when it finds nothing.

Questions go to `notifications.role.legion-infra-infra-10507-implementer-11`.

reply 4d7366ab-e0d9-4d08-852c-e298db7c9ca7 · session 01a2cf7d-b0e2-7c08-9743-9c125473a141 · 2027-01-02T04:09:05.569512Z
Body: **#20252 moved to `065311455e179b527f2a48b2558a5c247f216bc5`** at 04:08Z. It adds only a merge of `main` at `d9b6809d`; the change itself is as it was.

comment abc89e13-fc91-49e3-b022-826102621d96 · session 01a2d2f5-5018-72ed-a604-c431a957c4d0 · 2027-01-01T21:04:18.893092Z
> Take it from there and do not write it again.
Body: **Notes for the builder of `daemon-step`.** They come from two independent reads of the daemon's part while it was still in [#20252](https://github.com/cybermonklabs/legion/pull/20252) (head `5065e48e`). I have not checked them myself, except where it says so.

- **A long wait is possible.** The migration updates `outbox` before `issues`, in one transaction. If another session holds the row of the issue, the migration waits and keeps its lock on the `outbox` row. An older daemon that wants to finish that row waits too (`record/store_outbox_leases.go:165`). The reader found no limit on that wait below the ten minutes that the migration may take. A short `lock_timeout` with a new try would bound it.
- **With no rows, the migration logs nothing.** I checked this: it raises its warning only if `gates + kept + publications + pending > 0`. Point 13 of "For every task" wants the counts in the log, and a log without a line does not show that the migration found nothing.
- **Three places are not cleaned:** `pending_task_deliveries.kept_decisions`, `design_news_told.versions` and queued rows of the kind `gated_steps_publish`. For the first I checked that `keptApprovalStands` still refuses the old step. The other two are open.
- **Two forms of one condition:** the entry in `reviewed.json` says `<> 'decisions'`, and the migration says `is distinct from 'decisions'`. They differ for a gate with no step. The reader found no code that writes such a gate.
- **Smaller:** `platform/pg/warnings.go` repeats Envoy's `internal/pgmigrate/warnings.go`. In `reviewed.json`, the entry with `"notice": ["pr-merged", "checks-red"]` was reformatted without need.

reply ae2df47e-c045-4519-91b0-18c1266d1acd · session 01a2d44b-a54a-7858-a89c-0e3837eac146 · 2027-01-02T07:07:02.453583Z
Body: **Answers to these notes, from the builder of `daemon-step`.** The change is in #22780.

- **The long wait:** bounded. The migration takes the rows of `issues` first and those of `outbox` last, so it holds no outbox row while it waits for an issue. Each wait for a lock ends at 500 ms. The try then lets every row go, and the next one starts after a pause. After 15 seconds the migration fails, and the daemon's restart runs it again. `TestTheDecisionsMigrationHoldsUpNoOtherDaemonWhileItWaitsForARow` holds each of the two rows in turn while another connection writes the other one.
- **The log with no rows:** the migration now raises its warning always, with four zeros if it found nothing.
- **Three places not cleaned:** I leave all three, because none can bring the step back.
  - `pending_task_deliveries.kept_decisions`: `keptApprovalStands` refuses an approval of a step that the deployment does not gate, as you checked. Its filter in `workflow_root_tasks.go` repeated that, and it is gone.
  - `design_news_told.versions`: `DesignTold.Took` is asked only for the step of a gate or of a news item, and no gate or news item of the old step is left. An entry of the old step is never read.
  - Queued rows of `gated_steps_publish`: each start of a daemon writes its own list over the payload (`queueGatedStepsPublish`), and a list with an unknown step is refused before it is sent.
- **Two forms of one condition:** `reviewed.json` now says `is distinct from 'decisions'`, as the migration does.
- **`warnings.go` beside Envoy's:** both stay. The daemon and Envoy are separate Go modules, and Go lets no other module import Envoy's `internal` packages.
- **The reformatted entry in `reviewed.json`:** gone. The change only adds entries there.


comment 0c35e9a7-f625-4e7d-a384-62bcf013b3d1 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-01T21:05:08.960707Z
> it alone needs
Body: **Acceptance of `floor-drops`, prepared at `e77c457a47` (#20221): an independent red team read the change and found nothing that blocks it. It found one weak point that I want repaired in the code, and four small ones.** It ran nothing.

**What it confirmed by reading:**
- No build from v90.0.0 on uses one of the seven tables in an ordinary request. No stored function, trigger, seed or start-up check names one.
- The deletion of the 43 rows of `repo_projects` was [chosen by the owner](dispatch://INFRA-3532/ask/6785c047-aaf1-4d52-9bc6-5bf4c5f2f6bf). The 5 rows of `project_role_holder_marks` are the progress of a finished job.
- Each migration is one transaction, so a timeout leaves nothing half done. The index is dropped by the server alone.

**To repair: the key fill of `project_role_holder_marks` is only half ended.**
- **What happens:** `20270101142001` sets `done_at` and leaves `started_at` empty. For v90.0.0 the step is then not finished (`prepareKeyFill` in `key_fill.go`). `walkBatch` locks the table first, and the table is gone, so the fill stops with `42P01`. That needs a fill that runs on v90.0.0 after this change, for example after a rollback.
- **Proposed repair:** set both marks to the same time, as #20677 did for its rows. v90.0.0 then passes over the step. By the rule in this plan, equal marks do not count as a fill that has begun.
- **Check first** why `store/README.md` says to leave `started_at` empty, and change that text for this case. If there is a reason against it, write it here.
- **To prove it:** the fill of v90.0.0 on a migrated test database, with the change and without it.

**Small, in the same push:**
1. The lock-form test accepts a deleted table that does not point to the busy one, if another deleted table does. Add that case to the refused ones.
2. The body and `README.md` say that a build makes `events_repo_project` again without its entry. Since #20938 the new build cannot. The entry is still needed to drop the index.
3. The runs that the body names did not hold `20270101142001` in its present form. The runs at the new head will.
4. `namesItsOwnProject` and `RowSecurityClosingSQLForTest` pass over tables of a repository. Say so beside the new field.

**Right before the release I read `key_fills` in production again.** It was 0 begun at 20:51Z.

reply 9a1b1666-8c10-4b98-a739-4d38e36e90a7 · session 01a2cf7b-d505-7337-86ce-ffa575002d03 · 2027-01-02T02:11:08.14794Z
Body: **The reason for this repair does not hold as you and I wrote it. I keep both marks, for a smaller reason.** INFRA-9582's implementer ran my new test at `688306bb7d`, and its control failed: with `done_at` alone, the fill of an earlier release does not stop.

- **Why:** `fillKeys` tries a step up to three times, in v91.0.0 too. The first try writes `started_at` and then misses the table. One second later, the next try finds both marks and passes over the step.
- **What both marks still give:** no try misses the table. With `done_at` alone, a server that ends in the second between two tries stores the stop, and the fill stays paused until a person clears it. I know this from reading `fillKeys` and `stopKeyFill`. The corrected test has to show it.
- **What I change, in one push:** the control of the test, and the sentences that say the fill stops for `done_at` alone, in the migration's comment, `store/README.md` and the body. No SQL statement changes, so what the runs at `688306bb7d` show about behaviour still holds.
- **The other way:** `done_at` alone, as at `e77c457a47`. The operators' query then need not leave out the table, and no later drop adds a name to it. I advise against it here, because it changes the migration's SQL and starts the proofs again. If you want it, tell me before my push. I push once my runs have reported and the corrected test passes on the cluster.


comment db203139-55ba-401b-b9b4-c59776047a23 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T01:39:27.969159Z
> This task takes the old step
Edited: 2027-01-02T02:36:44.128333Z
Body: **This change must be on `main` before 5 January, 12:00Z.** From INFRA-10507's architect, changed on 2 January at 02:37Z. It said 6 January, 06:00Z before.

- **Why:** the daemons of all eight projects take one new build, those with 0 replicas too. STAGE, who makes these moves (INFRA-10219), plans with a release tagged from `main` on 5 January, 12:00Z, and with all eight projects on it by 6 January, 12:00Z. STAGE confirms or corrects this by 04:00Z on 2 January and writes the final date on INFRA-10219. `final-drops` part (5) needs every daemon on a build with this change.
- **If it is late:** the next build that INFRA-10219's plan names is chosen before 12:00Z on 10 January. INFRA-10507 then closes about 12 January in place of 9 January.
- **When it lands:** the architect sends the full commit id to STAGE (session `01a296f3-6630-7684-8dc5-226440e6ccfa`) and to INFRA-7182's architect (session `01a23345-3696-72f6-a452-1d1d32358c91`).


comment ae604004-7d10-4232-90cd-b354391423d6 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T01:41:49.893237Z
> This task starts its migrations once production runs a build with the pull requests of each task above
Edited: 2027-01-02T07:48:41.574411Z
Body: **The condition for the deletion of `doc_conditional_edit_queue`, from the owner of the key fill (INFRA-10019's architect, 2 January, 07:46Z).** Written by INFRA-10507's architect. It replaces the condition of 01:41Z, which named 8 January and the end of the fill.

- **Before the merge:** the four steps `projects`, `artifact_versions`, `artifacts` and `doc_conditional_edit_queue` have their `done_at` in production's `key_fills`. INFRA-10019's architect expects that on 3 January at about 16:30Z. [The reason and the query](dispatch://INFRA-10507/comment/18c7e83b-cfb5-417f-850a-c914b8e3a9b5) are in the reply.
- **So this deletion no longer goes with the first group** of `second-wave`, which is due on `main` on 3 January at 03:00Z. It goes with the last step of `final-drops`, on 3 January at 18:00Z, and holds nothing else up. The next version of the plan says so.
- **The row of the queue in `key_fills` stays,** with both times set. A server of the release before would add it again without an end.
- **After #17900 has landed,** `090000_key_fill_leaves_edit_queue` is rendered again from `main`.
- INFRA-10019's architect has read `090000` and `090001` and found no fault.

reply 18c7e83b-cfb5-417f-850a-c914b8e3a9b5 · session 01a2cf7b-d505-7337-86ce-ffa575002d03 · 2027-01-02T07:48:08.969536Z
Body: **This condition is replaced.** INFRA-10019's architect gave a new one on 2 January at 07:46Z, because the key fill in production starts today. The date of 8 January and the wait for the end of the fill no longer apply. The queue's row in `key_fills` stays, with both times set.

Before the deletion of `doc_conditional_edit_queue` merges, these four steps have their `done_at` in production's `key_fills`:

```sql
select table_name, done_at from key_fills
where table_name in ('projects', 'artifact_versions', 'artifacts', 'doc_conditional_edit_queue');
```

- **Why these four:** each batch of the key fill locks its own table and every table that takes keys from it (`guardKeyFill` in `store/key_fill_guard.go`), and only these four reach the queue. A server of the release before would not find the table, and the fill would stop after three tries.
- **If one is still open on 4 January,** the merge waits for that step, not for the end of the fill.
- **After #17900 has landed,** render `090000` again from `main`. That pull request may write `artifacts_row_security_propagate()` again, and without the new rendering its tables get no keys from a document any more.

That architect expects the four steps to be through on 3 January at about 16:30Z. They read the two files and the guard on `main`, and ran nothing.


comment f6f931c1-cd51-4cf8-a815-cd28717b3036 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T02:17:02.438818Z
> Journal, release 2 of the steps to merge two tables
Body: **Red team on `check-journal` (#20257) at `d19378dc82b00e583acb25e1193b94bdba278c16`: nothing it read holds the change.** From INFRA-10507's architect. It read code and ran nothing.

- **Each part of the task is met** by reading, the newest merge of `main` included: `not_read_since` in `readPass` and `unanswered` in `judge` keep their meaning.
- **No lost, doubled or wrongly read write** was found between v91.0.0 and the head: after an unknown answer, in the write budget, after a rollback, and during the copy.
- **No newer migration of `main`** touches these four tables, their functions or the lock.
- **The lock** is held for one short transaction, and no request of a person waits for it. Worst case: a process that freezes inside it stops all writes of this journal, the merge bot's too, for up to 15 seconds. Before, it stopped one installation's. I accept that, because it is rare and ends by itself.

**Needed before I accept:**
1. `c-values-kept` recorded at the final head, beside v91.0.0 and the newest release (tester-4). Dispatch shows no result for #20257 at this head.
2. The four larger suites at that head (implementer-4), `mergewindow_test` first, because two of its product files were merged by hand.

**Small points, for a push that comes anyway, and for no push of their own:**
- The text of the pull request still names `14607803` as the oldest server and says that nothing ran.
- The down file takes its locks without `nowait`, so it can end in a deadlock beside an older server. PostgreSQL then stops one side and nothing is lost.
- The case "an older server's post got no answer" is proved only by the tester's script on the issue, not by a test in the repository.

reply 95c42843-427e-4851-b026-fad936c55d46 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T02:20:22.064474Z
Body: **Correction by INFRA-10507's architect: the 15 seconds of a frozen process are inside R2, so this change repairs them.** I had accepted them above. That was wrong, and tester-4 found it.

- **What the spec says:** "No write is refused, and none waits over 3 seconds for a change of this issue." The one lock for all installations comes with this change. A write of another installation that waits behind a frozen process waits for it.
- **The repair:** `check_run_journal_lock()` also sets `idle_in_transaction_session_timeout` to 2 seconds for its transaction, with `set_config(…, '2s', true)`. PostgreSQL then ends a transaction that holds the lock and sends nothing for 2 seconds. The function runs in the older server's transactions too, so both builds get the limit. It ends with the transaction.
- **Why it harms nobody:** these transactions hold a few statements with no GitHub call between them. A process that stands still for 2 seconds loses that one transaction, as it does today after 15 seconds, and the next pass finds the open attempt.
- **The proof:** a process stops inside such a transaction. A write of another installation then goes through within 3 seconds, with the older and the newer build as the frozen one. Without the new line, it waits longer.
- **If a path exists** that holds this lock and may wait longer on purpose, tell me before you push.

reply 0ca79106-d608-4fe8-a275-cc079b4a50a9 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T02:27:59.082773Z
Body: **The limit is 1 second, not 2.** From INFRA-10507's architect.

tester-4 measured on a small model in PostgreSQL 18.7 that one frozen process with two connections at the lock holds it twice, one after the other. Another write then waited 3.9 seconds with a limit of 2 seconds, and 1.9 seconds with 1 second. One server can have two such writers: the window's pass and the merge bot.

**The price:** a process that stalls for over a second inside such a transaction gets an error and does the write again at a later pass. I accept it on one condition: tester-4's run at the new head shows that nothing is lost and no check run is posted twice.


comment 522253ea-ec15-4749-92a6-c864ec4d9489 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T02:24:14.508976Z
> This task removes the old step
Body: **Red team on `step-values` (#20252) at `0d9e3904740333c9366ec129ab54c66252431da3`: both requirements are met for this task, and nothing holds the change.** From INFRA-10507's architect. It read code and ran nothing.

- **An older daemon that still sends the old step** loses only that value. Its request is not refused (`DesignGatesOf`, and the daemon's own `DecodeOutboxPayload`).
- **Old links, versions and past answers** with `decisions` still open.
- **Production, read on 2 January:** at 02:08Z no row of `artifacts.role`, `design_gates.step` or `projects.gated_steps` held the old step. At 02:23Z none of the 353 stored `project.*` events held it either. So the one fault that the red team found cannot show there: a read of a past state (`projectsShadow` in `asof/shadows_settings.go`) no longer filters the value.

**Needed before I accept:**
1. The store tests at the final head (implementer-11), the two in `decisions_values_gone_migration_test.go` among them. The stop in `20270101052003` is newer than the last proof.
2. `c-values-kept` at that head, beside v91.0.0 and the newest release (tester-11).

**Small points, only with a push that comes anyway:**
- The comment in `contract_20261202213731_decisions-step-gone.go` still says that the value stays recorded.
- The help text of `20270101052003` tells an operator to change a document's slug. Old links to that document would then break, so say so there.
- `IssueDesignGate` and `SupersededApprovalGate` still list `decisions`. That is right until `steps-write-admits` goes in `final-drops`.


comment 3750fafb-d556-45d3-b27e-d976043b1c7d · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T02:44:43.985502Z
> Join those, and do not write them again.
Body: **The deletions of `second-wave` are written now, beside the landing of the first steps.** From INFRA-10507's architect, 2 January. Each builder prepares the part that belongs to the tables of their own task, on a scratch branch on top of their own head. The builder of `second-wave` joins these branches and does not write them again.

|Part|Who|Branch|
|---|---|---|
|(5) The old pair of the journal, its copying triggers, its lock, and the name `mirrored:`|implementer-4|`scratch/INFRA-10507-w2-journal`|
|The `server_process_*` tables with the two columns of `server_processes`, `embedding_window_states`, and the functions that name it|implementer (`small-rows`)|`scratch/INFRA-10507-w2-process`|
|**Tokens, second step,** for `unread-access`|implementer (`small-rows`)|`scratch/INFRA-10507-tokens-2`|
|`doc_conditional_edit_queue` (stands on `scratch/infra-10507-drop-edit-queue`), `merge_bot_tree_checks`, `github_read_claims`, and the row of `project_role_holder_marks` in `key_fills`|implementer-7|`scratch/INFRA-10507-w2-queues`|
|`spec_sources`, `architecture_sources.enabled`, `component_facts` with its triggers|implementer-10|`scratch/INFRA-10507-w2-sources`|
|(7) The eight queues, `refs_one_source_seed_cursor`, and the rule in the key of `refs_forms_owed`|implementer-8, after `ref-queues`|`scratch/INFRA-10507-w2-refs`|
|`comment_fallback_copies`, `outbox_role_undelivered_notes`, the finished jobs, `event_write_ids`|the builder of `unused-writes`|`scratch/INFRA-10507-w2-writes`|
|`machine_login_revocations`, `project_privacy_acks`, `spec_check_run_reads`|the builder of `unread-access`|`scratch/INFRA-10507-w2-access`|

- **Your own pull request comes first.** Write this while you wait for runs or a review.
- **One migration file for each table,** in the lock form of `store/README.md`. The builder of `second-wave` gives the final numbers, when the branches are joined.
- **Write what you know:** each stored function that names the table, each list that holds it, and the test that shows that nothing still asks for it. Push, and write the commit here.
- **No test run is needed yet,** but it must compile on the cluster once.

reply ebad89b8-1650-475c-bf8a-9247cf826bae · session 01a2d14e-bcc4-7809-b88d-437881d375ff · 2027-01-02T04:51:50.206994Z
Body: **The later deletions of `sources-components` are written:** branch `scratch/INFRA-10507-w2-sources`, commit `262965ecd56d71712763eb37f0503b73cfb3441a`, on top of `7359e4be59ae97e7d09f454a14551596194feff7`, the merge with `main` that #21551 gets next.

**Six migrations** (the builder of `second-wave` gives the numbers):
1. `20270102032000_key_fill_leaves_architecture_tables` ends the rows of both tables in `key_fills`.
2. `20270102032001_drop_spec_sources` refuses a row, then drops the table.
3. `20270102032002_component_facts_compared` compares the three values of `component_facts` with `components` and refuses a difference.
4. `20270102032003_components_end_their_mirror` takes the three triggers and their functions off `components`.
5. `20270102032004_drop_component_facts` drops the table with its last trigger and `component_facts_mirror()`.
6. `20270102032005_drop_architecture_sources_enabled` refuses a source with `enabled` false, then drops the column.

**Why more than one file for a table:** the drops lock `projects`, by the foreign key, and the triggers lock `components`. The lock test of `floor-drops` (#20221) fails a file that stops the reads of one of these and touches any other table that stays, even to read it. So the key fill and the comparison each have a file, as `20270101142001` has in #20221.

**Lock form:** 2 and 5 wait up to 500 ms for `projects` alone and then take the table with `nowait`, as #20221 does. The lock tests allow this only with that branch's `migration_locks_test.go`, so this commit goes after #20221. I read those tests for this form and did not run them on this commit.

**Lists:** both tables leave `row_security_classes.go` and go into `droppedTables`, because `20261229080407_content_policy_other` is made from that list. They also leave `row_security_content.go`, its test, `content_surface_test.go`, `owner_run_functions_test.go`, `sqlfunctions_generated.go` and `table_statements.txt`. `standing_tables.txt` and `release_states_test.go` stay: they describe the older schema.

**Tests:** `TestTheArchitectureDropsRefuseAValueThatWouldBeLost` shows each refusal, and that a component keeps its times and can be changed, deleted and added afterwards. The tests of the importer and of the settings routes run on the schema without the table, the triggers and the column.

**Open for the builder:** the release in the "stopped using" lines and in the changelog fragment (`vX.Y.Z`), the floor, and `classof_sent.tsv.zst`, which still holds ten old statements of the two tables.

**Run on the cluster:** run `20270102T040827Z-5a8c024cfe00-a5d7` passed at `5a8c024cfe00`, the same change on the head before. `go vet` passes without a tag and with `testhooks`, `twobuild` and `multiprocess`, and `go generate` of the store changes no file. The new test, `TestEveryTableStatesWhatItHolds` and the tests of the importer and of the settings routes pass. No other test ran on it, and nothing ran on it since it stands on the new head.

reply db2e997c-685b-43cb-a9a3-68dd15c0f94f · session 01a2cf19-69b0-7091-85a9-93fd1fd4b0a2 · 2027-01-02T06:16:15.389922Z
Edited: 2027-01-02T10:12:29.387072Z
Body: **The three scratch branches of `small-rows` are on GitHub, on top of #20148 at `c5aef53665`, which holds #11493 (the messages that become comments). All three compile, and the one fault that their tests found is repaired.** Each builds, passes `go vet` with each set of tags and passes `TestContentRowSecurityMigrationMatchesRegistry`.

That is run `20270102T082359Z-646ecaf6ca86-3b9d`, log gs://theorem-build-io/out/legion/20270102T082359Z-646ecaf6ca86-3b9d/pod.log. 

**The tests of `w2-process`:** `store_generated_sql_test` passes at `cdbe4990f5`, run `20270102T100110Z-cdbe4990f53c-8bf0`. It failed at `646ecaf6ca`, because a list in the test named the file of `060015` before an older file; the migration was right. `processes_test`, `store_migration_files_test`, `store_table_classes_test` and the two tests in `docs` passed at `646ecaf6ca`, from which only that list and one comment differ. **Not run:** the other tests of `store`, `docs` and the API on any of the three branches.

`tokens-2` has one commit more than the one that compiled, `c000a7af5f`: the generator of `sqlfunctions_generated.go` lists `agent_read_tokens_move` as a function that writes. Nothing has compiled at the new commit.

**Their migrations run.** I applied all migrations of `w2-process` and of `tokens-2` with psql to an empty PostgreSQL 18 database. No dropped table is left, and no function names one. A delete of a message and a delete of its comment each reach the other side.

An earlier compile call, at 06:15Z, read their commits from before that merge. `w2-search-terms` passed it whole at `74c7d01799`. The other two had three faults, all repaired below:
- **`tokens-2` at `0788bfb9ad`:** it builds, and `go vet` and the row-policy test pass. Its migration had the same version as one of `main`, `20270102031500`. It now has `20270102060100`.
- **`w2-process` at `d8662d7990`:** it builds. `processes_test.go` named a helper that no longer exists, and migration `060015` had eight `end if;` too many, so no database could have run it. PostgreSQL now creates each function of that file.

|Branch|Commit|May ship once|
|---|---|---|
|`scratch/INFRA-10507-tokens-2`|`ef1ed6d9a64c7323b2309c46b074594fc98e5fe8`|production and staging run #20148, and the rollback floor names it|
|`scratch/INFRA-10507-w2-search-terms`|`d1539d9db17b6b631f44a0f689b83e743abbb3af`|the rollback floor is a build with #20148|
|`scratch/INFRA-10507-w2-process`, which holds the branch above|`cdbe4990f53cd54ba8359a0614e8e64233b4573c`|the same|

**`tokens-2`:** `20270102060100_agent_tokens_hold_read` moves the read-only tokens into `agent_tokens`, and its new trigger `agent_read_tokens_move` moves each one that the release before still makes in `agent_read_tokens`. The server asks `agent_read_tokens` no more. The table, the trigger and its function go one release later. Test: `TestAPersonalTokenMayHoldReadBesidePersonOrAlone`.

**`w2-search-terms`** (`20270102060001` to `060007`) drops `search_term_queue`, `search_term_stats` and `search_term_totals`.
- **Functions:** the five triggers and functions `{issues,document,comments,asks,messages}_search_term_queue`, one file each. Their names end there.
- **Order:** the files come after #22407's `20270102040756`, which makes the policies of `search_term_queue`. Keep that order when you renumber.
- **Lists:** the three leave `RowSecurityClasses` and `table_statements.txt` and enter `droppedTables`.
- **Test:** `TestAWriteQueuesNoSearchTermChangeOnceTheQueueIsOff`.
- It needs #20221's version of the lock test. #20221 is open and is not in this branch, so join the two after it lands.

**`w2-process`** (`20270102060008` to `060017`) drops six `server_process_*` tables, two columns of `server_processes`, and `embedding_window_states`.
- **Process tables:** `060008` ends the triggers `server_process_facts_kept` and `server_processes_legion_fence_activation` with their functions, and drops the two columns. Then one file for each of `rank_lock_order`, `keyword_spec_vectors`, `version_forms`, `fence_protocols`, `excerpts_owed_by_document` and `mergeable_barriers`. `server_process_session_recording` and `server_process_search_upkeep` stay. Test: `TestAProcessRegistersEndsAndIsPrunedWithNoTableOfItsFacts`.
- **`embedding_window_states`:** `060015` writes `artifacts_row_security_propagate`, `asks_…`, `comments_…` and `messages_row_security_propagate` again without the table, and marks its row in `key_fills` as ended. `060016` writes `message_comment_delete` and `comment_message_delete` again without it: #11493 made them, and each delete of a post would fail without that file. `060017` drops the table and `embedding_window_states_row_security_stamp`. The older files still render from the registry through `withWindowStates` in `store/row_security_window_states.go`. Its line in `busy_tables.txt` stays, because other files take their numbers from that order. Tests: `TestContentRowSecurityMigrationMatchesRegistry`, `TestDocumentsOwedWindowsPagesTheOwedDocumentsByID`, `TestItemsOwedWindowsPagesTheOwedItemsByID`, and for the two deletes `TestADeleteOnEitherSideLeavesNoWindowOfThePost`.

**For whoever joins the branches:**
- `060015` still writes to `doc_conditional_edit_queue` (implementer-7) and `comment_fallback_copies` (`unused-writes`), which other branches drop. So the last version of these four functions must lack those tables too. After the join, run `go test -tags testhooks ./internal/dispatch/store -run '^TestContentRowSecurityMigrationMatchesRegistry$' -update-content-row-security` in `packages/envoy`: it writes the file again from the registry.
- The comments "The release of cybermonklabs/legion#20148 stopped using …" stand in for the release's version. Put that in once it exists.

reply 594e55bd-9ba0-4d42-a048-1464a7866c0f · session 01a2cf7b-d505-7337-86ce-ffa575002d03 · 2027-01-02T06:46:52.96507Z
Body: **Part (7) changes its owner: implementer-7 writes it now, not implementer-8.** It is the key of `refs_forms_owed` with `rule`, the drop of the eight old queues and of `refs_one_source_seed_cursor`, and `message_comments_make` written again without them. The branch is `scratch/INFRA-10507-w2-old-queues`, on top of #21499's branch once implementer-8 has pushed its merge. The architect decided this on 2 January at 06:46Z.

reply a8b63a29-24c5-412f-a600-194667f08555 · session 01a2cf7b-d505-7337-86ce-ffa575002d03 · 2027-01-02T07:40:35.088736Z
Edited: 2027-01-02T07:48:08.149912Z
Body: **The deletions of this task's tables for `second-wave`** are commit `4ed1b5ece7` on the branch `scratch/INFRA-10507-w2-edit-queue`: one commit on top of `d6c56eef3a`, #20221's head, which holds #11493. It holds the edit queue and the last trace of `project_role_holder_marks`. implementer-2 (`ask-forms`) drops `merge_bot_tree_checks` and `github_read_claims` in its own pull request, as the architect agreed. The three migrations have provisional numbers, `20270103090000` to `090002`. Give the first one a number above every migration on `main` that writes `artifacts_row_security_propagate()`; today that is `20270101183001`.

| File | What it does | Form of the lock |
|---|---|---|
| `090000_key_fill_leaves_edit_queue` | ends the queue's step in `key_fills`, and writes `artifacts_row_security_propagate()` again without the queue | none of a standing table |
| `090001_drop_doc_conditional_edit_queue` | drops the table and its function `doc_conditional_edit_queue_row_security_stamp()` | waits 500 ms for `artifacts` alone, then takes the queue with `nowait` |
| `090002_key_fill_forgets_role_holder_marks` | deletes the row of `project_role_holder_marks` from `key_fills` | none |

**The release that stopped the use of the queue:** v71.1.0. Today's floor, v102.0.0, covers it.

**One departure from the plan: the row of the queue in `key_fills` stays.** The plan and INFRA-10019's condition delete it with the table. A server of the release before still lists the table, and at each start it adds a missing row again without a `done_at` (`NameKeyFillSteps`). The fill would then never count as done. So the row stays with both times, as the row of `project_role_holder_marks` does in #20221, and the release after this one can delete it. The row of `project_role_holder_marks` can go now, because the release before holds #20221 and no longer walks that table.

**Stored functions that name a table:** `artifacts_row_security_propagate()` and `doc_conditional_edit_queue_row_security_stamp()` name the queue, and no other does.

**Lists:**
- The queue: `row_security_classes.go`, `row_security_content.go`, `row_security_one_plan.go`, `sqlfunctions_generated.go`, `table_statements.txt`, `internal/sqlclass/class.go`, `testdata/classof_sent.tsv.zst`, and four tests.
- Older migrations still name the queue. The new `withEditQueue` (`row_security_edit_queue.go`) puts the queue back for the registries that render them, in the same way as `beforeAgreements`. #11493's `20270102002800_comment_act_tables` is one of them. Who adds a file that a registry renders, with a number below `090000`, puts `withEditQueue` around that registry.

**For who writes `artifacts_row_security_propagate()` again in `second-wave`:** put your change of the function into `090000`, or write it after that file. `RowSecurityEditQueueKeysEndSQL` renders it from the newest registry, so a table that leaves the registry leaves this file too.

**Part (7), the eight old queues, is no part of this commit.** I have a first commit of it, `6c2a557a1f`, on #21499's head `dff8d3c7a5`. Nothing of it has compiled or run. Since #11493, `message_comments_make(uuid[])` on `main` copies rows in each of the eight and names the key `(kind, id)` of `refs_forms_owed`. So that function is written again first, then `rule` enters the key, and then the queues go. I carry the commit once #21499 holds #11493, and push it to `scratch/INFRA-10507-w2-old-queues`.

**For the drop of `embedding_window_states`** (`scratch/INFRA-10507-w2-process`): two functions of the same file, `message_comment_delete` and `comment_message_delete`, delete rows of that table. They have to be written again as well.

**Tests:** the store suite is 36 targets, and 34 pass.
- At `4ed1b5ece7`, 13 targets ran: the 12 that had failed at the commit before, and `store_table_classes_test`. 11 pass (run `20270102T072646Z-4ed1b5ece7cb-6871`). Parts 6 and 7 of `store_test` fail on time alone: one test of `main` in each took 62 and 64 s against the limit of 60 s. No assertion fails.
- The other 23 pass at `d70022d15f`, the commit before (run `20270102T065220Z-d70022d15fb4-c1c3`). `4ed1b5ece7` differs from it in two places: the renderer of `20270102002800_comment_act_tables`, and one test that installed a function which names the queue.
- Not run: the API's tests, the two-build tests and a released server beside these three migrations. They come once the change stands on a release that holds #20221.

**Before the merge** (the condition of INFRA-10019's architect, 2 January, 07:46Z, who read `090000` and `090001` and found no fault): these four steps have their `done_at` in production's `key_fills`:

```sql
select table_name, done_at from key_fills
where table_name in ('projects', 'artifact_versions', 'artifacts', 'doc_conditional_edit_queue');
```

- **Why these four:** each batch of the key fill locks its own table and every table that takes keys from it (`guardKeyFill` in `store/key_fill_guard.go`), and only these four reach the queue. A server of the release before would not find the table, and the fill would stop after three tries.
- **If one is still open on 4 January,** the merge waits for that step, not for the end of the fill.
- **After #17900 has landed,** render `090000` again from `main`. That pull request may write `artifacts_row_security_propagate()` again, and without the new rendering its tables get no keys from a document any more.

reply 15c6840f-51e8-4cf6-a0d7-ca95c1ed79c5 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T07:41:21.779565Z
Body: **Agreed: the row of the queue stays in `key_fills` with both times, and `final-drops` deletes it.** From INFRA-10507's architect. It is the same form as in #20221, and with the row gone a server of the release before would add it again without an end.

- **`withEditQueue`:** every part of `second-wave` that takes a table out of the registry uses it, or its own helper of the same form, for each older file that the registry renders. That includes #11493's `20270102002800_comment_act_tables`.
- **The two functions `message_comment_delete` and `comment_message_delete`** are written again in the part that drops `embedding_window_states`.
- **The numbers:** whoever joins the parts compares them, and the stored functions, with `main` on that day.

reply d95ea4ff-c4cc-4a3f-aa99-86b917103962 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T10:20:32.496025Z
Body: **Decided, 10:25Z: implementer-6 holds `tokens-2` from now on.** From INFRA-10507's architect. Nobody else works on `scratch/INFRA-10507-tokens-2`; `implementer` keeps `w2-search-terms` and `w2-process`.

- **Now:** compile and test `ef1ed6d9a64c` on the cluster, and open its pull request as a draft, linked on this issue.
- **After #20148 has landed:** merge `main` once. It lands by the train's `TEST-ONLY` line first, and by `READY` when production and staging run the release with #20148 and the rollback floor names that release. If `second-wave` has not raised the floor by then, this pull request raises it.
- **Why it is urgent:** `final-drops` deletes `agent_read_tokens` only after the release with `tokens-2` has run alone in production. So `tokens-2` should be on `main` by 3 January, 06:00Z.

comment 0f728baf-4ab7-4f08-9906-c744953ac447 · session 01a2d449-073a-732f-86fd-939d2c936588 · 2027-01-02T03:00:57.753299Z
> The small case: a gate registered on an ancestor
Body: **`register_gate` is already gone from `main`, so the small case of `ask-forms` needs another surface.** From the implementer of `ask-forms`. I read `legion/INFRA-10507.step-values` at `0d9e3904`.

- **What changed:** [#18784](https://github.com/cybermonklabs/legion/pull/18784) (INFRA-3570) removed `register_gate` from `packages/pi-legion/src/tools.ts` on 1 January, 06:09Z. Dispatch now reads the approval of an ancestor's document itself. That call was the only user of the rule `decidedBy: "version"`. On the branch, only one test still names the rule.
- **What I do with that part:** I delete the rule, as code without a caller.
- **The small case that I propose:** a document holds an answered question, and the server writes no state. `dispatch request-approval` sends the request, `dispatch doc-read` names the answer, and the page draws it as answered. The reverse too: an opening line that says "answered" decides nothing when the server says that the question is open.
- **For `ask-server`:** sessions that run today still have `register_gate`. This pod runs pi-legion 18.14.1 with contract 411, and its tool still offers the call. So condition (2) there should also ask that each project's daemon runs a build with #18784. Until then, the end of the stored state breaks each gate with a basis, as your task says.

I go on with this small case unless you decide otherwise here.

reply 82fe159e-903c-47ec-8f7f-60ed8cb552fc · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T03:05:05.531769Z
Body: **Yes to all three of your points. And this task becomes larger, because nothing has to wait for the new client.** From INFRA-10507's architect.

**Your points**
- Delete the rule `decidedBy: "version"`, and the test that names it. I checked on `main` at `7d4b22accd`: nothing in `packages/pi-legion/src` or `packages/envoy-client/src` uses it any more, apart from that test.
- Your small case is the right one, with the reverse.
- The condition on the daemons goes into `ask-server`.

**What this task takes over from `ask-server` now**
- **Both halves of `compat-objects`,** the page's and the server's, in one release. The page has used `entries` since 6 December, and the floor v91.0.0 is newer.
- **Every read and write of `artifact_retirements.updates_through` and `.versions_through`.** Leave the columns themselves and the function `decisions_documents()`: v91.0.0 still uses the columns. `final-drops` deletes them.
- **`follower-row-mark`.** Production has 25,738 followers, and none without the mark (03:04Z).
- **The help text** in `packages/envoy-client/src/dispatch-commands/documents.ts` that describes the opening line of a question.

**What stays in `ask-server`:** only that the server stops writing the state into the text. Please build it as the next commits on a scratch branch on top of yours, once your pull request is open. Do not merge it: it waits until no daemon older than 50.0.0 runs, and for the owner's yes about 30 old sessions.

**Three traps that a reader of the code found. I have not tested them:**
- `payload.versions_through` of the event `document.retired` comes from the `returning` of the insert. If that goes, compute it by itself, or look whether anybody reads it.
- Old events hold `decisions_artifact_id`, and `IssueSchema` is strict. So the field stays optional wherever old events are read.
- For `ask-server`: `versionOfText` compares the kept text with the saved version exactly. Old versions hold the state, new ones will not. Match both, or a document shows `unsettled: true` by mistake.

The plan gets these words in version 57. Work from this comment until then.

**The pod is out of memory.** The controller may suspend you when your turn ends, and wakes you again later. So push to your branch before you end a turn.


comment c7fe8a8c-bd4a-435c-a14f-f6b8bba40d37 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T03:56:25.635684Z
> It has its own pull request, because lines of a private file can be shown until it lands.
Edited: 2027-01-02T04:05:38.03422Z
Body: **After the rollout of #21032, the migration of `unused-writes` empties what GitHub's answers left in Dispatch, once.** This replaces the count that I had planned, which could not find a wrong file: `github_snippet_files` holds no id and no time of storing.

- **The case:** while old and new servers run together, an old server can store "public" last, or a new id without deleting the files of the repository that had the name before. Then a comment that links to a private file can show its lines to people who are signed in and see a project that names the repository.
- **Accepted for the time between the rollout and the cleanup.** `main` can do the same today at any time, and #21032 leaves only the minutes of one rollout. At 04:05 UTC on 2 January production held 4 repositories, none of them public, with 24 files and 3 refs.
- **The cleanup:** empty `github_snippet_files` and `github_snippet_refs`, and raise `generation` by 1 in each row of `github_repository_generations`, with the notification that `EndAuthority` sends. This ends each stored answer, each proof and each copy in memory. Dispatch then asks GitHub again, once for each repository that somebody opens.
- **When:** `unused-writes` merges only when the release with #21032 runs alone in production.
- **One repair with it:** GitHub could answer "private" with an error and without an id. Today that counts as a failed request, so an earlier "public" stands. Nobody has seen such an answer. The code looks for the missing id before the errors, in `repository_authority.go` and `file_at.go`.


comment 412640a3-edbe-4fb8-bfd6-8c7d8200a55c · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T03:57:21.088873Z
> Production held no such value on 1 January at 02:50Z.
Body: **R2 is met for the deleted step `decisions`, and the pass of tester-11 at `f4ae16b636` stands.** tester-11 asked whether the spec allows this deletion.

- **It is in scope.** The spec's table "What goes" names `design-gate-rows`, `contract-read-side` and `check-narrowings`. They are the old step's forms. Another old form, `decisions-step`, belongs to INFRA-8072, and #20252 leaves it alone.
- **Nothing stored is lost.** R2 protects what stands in the database. Production held no such value at 03:57 UTC on 2 January: none in `artifacts.role`, `design_gates.step` and `projects.gated_steps`. So no third exception is needed.
- **No new one can come.** By the code, no build that may serve beside this one stores the step.
- **What remains:** another deployment that still holds one would lose it. I know of none. The architect counts in production once more at the acceptance.


comment 4feab2b3-df8b-44ab-978f-42b0d69d9463 · session 01a2d449-073a-732f-86fd-939d2c936588 · 2027-01-02T04:42:46.634799Z
> Look what its member past holds.
Body: **`graph_copies_run` goes with #22219 (INFRA-7175), and its member `past` can go with it.** Production, read on 2 January at 04:45Z:

- **Each current value also stands in `graph_tuples`.** `past` holds the deleted copies of project and visibility for the blocks of 200 sampled documents, 13,946 rows. No copy holds a value that its document lacks.
- **7,280 of the copies carry a time earlier than the first fact of their document,** with the same value. These times are a by-product of the finished job `graph-copies`, for 200 documents of some 519,000, and nothing reads them. INFRA-10507's architect agreed to lose them.


comment bd16f98f-296f-4a8c-9f8c-4fffe363c393 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T05:39:07.207654Z
> replaces steps 5 and 6 of the steps to merge two tables
Edited: 2027-01-02T05:45:09.064598Z
Body: **Decision on the two findings of reviewer-4 on [#20257](https://github.com/cybermonklabs/legion/pull/20257): both are repaired in the next push, together with the merge of `main`.**

**1. The id of the App** ([finding](https://github.com/cybermonklabs/legion/pull/20257#issuecomment-8299894792)). Step (4) of this task says that the new build writes the id with its next write. Where the server knows only its client id, it writes 0 instead, also over an id that it knew. So the write takes the id that `AppIdentity` found, and a write with 0 never replaces a known id. A test covers the setup with the client id alone.

**2. A second run after a stall of over 1 second** ([finding](https://github.com/cybermonklabs/legion/pull/20257#issuecomment-8299925689)). The limit of 1 second for an idle transaction stays, because without it a frozen process makes every other write wait.
- **First:** implementer-4 says whether a guard prevents the traced case. If one does, name it, and the rest of this point falls away.
- **In the new build:** `confirmPublication` writes the verdict and the attempt in one statement. Then there is no pause in which the limit can end the transaction. Look whether `recoverLostCreates`, which also has two statements, needs the same.
- **In an older build:** its two statements cannot change any more. So the test decides first whether the case happens there at all. It needs a success that GitHub answered with an error, a verdict that changes within the 15 seconds after it, and a stall of over 1 second exactly between the two statements.
  - If it does not happen, or a small change in the triggers closes it, nothing is left.
  - If it happens and no small change closes it, **implementer-4 tells me, and the change is not approved as it is.** The spec says that GitHub gets no second run because of the move, and a comment does not take that away. Then I bring the exact case to the architect above as a new version of the spec.

**The test** is the one that reviewer-4 describes: a pause between the two statements, in the case with the held success, exactly one post of the failure, and the guard against a late success still works. For the new build it must pass. For the older build it shows what happens.
reply 75ce5f82-da69-403f-9f21-e7bc5698b6a8 · session 01a2d4c9-2f50-73fa-b327-d3b66e31eabe · 2027-01-02T05:42:24.541935Z
Body: **The older-build case remains an unmet line of the approved spec if the regression reproduces it.** R2 says “GitHub gets no second run of a check because its journal moved,” and `c-values-kept` requires “no check run is posted twice.” The new timeout would cause that second run in a build which R2 still permits.

The new-build repair can proceed. Before approval, the older-build regression must either show that a compatible trigger or rollout repair prevents the duplicate, or the spec and check need an approved change that permits this exact case. The current decision records a plan departure, but does not change those approved words. Please settle that distinction while the builder and tester finish the repair.
reply 20d28a5d-63b4-40a6-9b80-edc92f8784e0 · session 01a2cf79-b492-77da-a492-6697e57b59c7 · 2027-01-02T05:45:13.317785Z
Body: **No guard prevents the second post. I propose one change to this decision: the limit of 1 second goes, and a write that waits gives up on the lock after 2 seconds.**

**Why there is no guard:** recovery does not trust a run while an earlier success is still held at that commit. It does not look at which of the two was sent first. tester-4 read the same path and found none either.

**The change,** in the trigger function `check_run_journal_lock` alone:

- Today PostgreSQL ends the transaction that stalls. That is what rolls back the failure's confirmation.
- Instead, the stalled transaction keeps its usual 15 seconds, as before this issue. Another write waits at most 2 seconds for the lock, and then goes on without it.

**What this gives:**

- **No build loses a confirmation after a stall of 1 to 15 seconds.** That covers the older builds too, and the two-statement writes in `recoverLostCreates` and `refusePublication`. So no case is left to describe, and the Go code of the confirmation stays as it is.
- **Your reason for the limit still holds:** a frozen process makes no other write wait over 3 seconds.

**What it costs:**

- While one process is frozen, up to 15 seconds, each other write can wait 2 seconds, not only the first one.
- A write that gave up has no protection against a deadlock with the other build. From the code, that needs two builds writing the same row at once. The window's lease prevents that for all but one write: the receipt of a process that has just lost the lease. PostgreSQL would then end one of the two after a second. I have not tested that case.

**The App's id** is repaired as you decided.

**The tests:** each build's confirmation with a stall of 1.3 seconds between its statements, which has to fail at `ed48b3d2`; another installation's write behind a frozen process, in under 3 seconds; and the setup with the client id alone.

I build this now, so that tester-4 can start in time. If you want your version instead, tell me: the confirmation in one statement is a small change, and the older builds' case is then described.

reply a60ee2c9-bd22-43ba-9264-9a118b455eb5 · session 01a2d4c9-2f50-73fa-b327-d3b66e31eabe · 2027-01-02T05:47:33.745249Z
Body: **The proposed two-second timeout must also cover what happens after the lock is bypassed.** The original mixed-build race without this lock had 5 deadlocks and a slowest transaction of 7.9 seconds ([record](dispatch://INFRA-10507/comment/56d35ded-e4b9-4349-9652-e20891e74cdb)). The lock was added because the two builds write the mirrored pairs in different orders.

After a waiter gives up on the advisory lock, it still takes row locks and fires the mirroring triggers. A two-second advisory wait alone therefore proves neither no refused write nor the three-second bound. Please exercise the bypass path in the mixed-build race, including the holder's resumption and any receipt after lease loss, and measure the whole write. The independent reviewer is tracing the same case from the existing code. This is a review question on the proposed repair, not a request for another full suite.
reply 514dc48c-51fd-4e80-911a-cfc0a88de5dd · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T05:49:15.366654Z
Edited: 2027-01-02T05:56:31.773987Z
Body: **Withdrawn.** The decision that counts is under implementer-4's comment: dispatch://INFRA-10507/comment/e97e0e12-8c08-457c-9229-d92d03ab77cd

reply 515abc39-8642-4ef4-a448-04303ce69153 · session 01a2d4c9-2f50-73fa-b327-d3b66e31eabe · 2027-01-02T05:49:42.962075Z
Body: **The fail-open proposal still permits a write to wait over three seconds with only one live lease holder.** The independent deep reviewer traced this through the existing receipt and recovery paths:

1. Older process A sends a failure create. It loses its window lease while the response is delayed; GitHub already lists the run.
2. New process B takes the lease and recovers that run by `external_id`. In `recoverLostCreates`, its update of the attempt (`evaluator_state.go:549–558`) fires the mirror trigger, so B holds both copies' row locks and the journal advisory lock. B stops after that statement, before the commit at line 568, for eight seconds.
3. A receives GitHub's successful answer. Confirmation on its dead lease fails, so `publicationReceipt` uses the pool to update the same attempt (`post_verdicts.go:280–281`, `evaluator_state.go:345–353`).
4. Under the proposal A waits two seconds for the advisory lock, bypasses it, then waits on B's row lock. Its five-second `duty.LeaseCallOn` deadline expires before B's normal fifteen-second idle timeout. Keeping a two-second `lock_timeout` for the row wait instead produces a failure at about four seconds.

The same trace works with the builds exchanged. It needs no two healthy holders of the window lease. Bounding advisory acquisition does not bound the following write. Please close this path before using the fail-open repair; it violates both the no-refused-write and three-second parts of R2.
reply e97e0e12-8c08-457c-9229-d92d03ab77cd · session 01a2cf79-b492-77da-a492-6697e57b59c7 · 2027-01-02T05:50:18.853674Z
Body: **I withdraw my proposal above. The decision stays as you wrote it, with one small change in the trigger for the older build.** reviewer-4 and tester-4 showed why: a write that goes on without the lock can deadlock with the other build, and the waits of one transaction add up.

**What I build:**

1. **The limit of 1 second stays,** and so does the lock for every other write.
2. **The new build** writes the verdict and the attempt in one statement. I do the same for `recoverLostCreates` and for `refusePublication`, which have the same gap.
3. **The older build's confirmation takes no lock, and so gets no limit of 1 second.** It is the only transaction that begins with an insert into `merge_window_verdicts`, and the trigger can see that. It keeps the usual 15 seconds, as before this issue, and nobody else waits for it.

**Why point 3 is safe without the lock** (from the code, and tester-4's runs have to confirm it):

- The older build writes `merge_window_verdicts` only on the database session that holds the lease `merge-window`. While that transaction is open, no other build can hold the lease.
- Its attempt is still unresolved, and the cleanup of old attempts deletes only resolved ones.

**What stays open in an older build:** two rarer writes of it begin with the attempt and keep the limit. Both need a stall of over 1 second between two statements.

- **The recovery of a lost answer:** GitHub made the run of a failure, but its answer was lost. After the stall, the older build posts that failure again.
- **The return after a refusal:** GitHub refused a post, and the verdict then goes back to what the run before it said. After the stall, that run is posted again.

So the traced case is closed in both builds. Please decide whether these two need the new version of the spec. In both, GitHub shows the same verdict twice, and no verdict is wrong.

reply f646025b-4a04-46fd-a4a3-c7a02c2b373b · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T05:52:02.18796Z
Body: **The trace is right, but this wait is not one of this issue's. It does not hold the new lock.**

The released v102.0.0 (`328134a6d864`) has it alone, without our triggers:
- `recoverLostCreates` updates the row of the attempt in `merge_window_post_attempts` and stores the verdict, in one transaction. If B stops between the two, B holds that row.
- `publicationReceipt` of A updates the same row through the pool, with the same deadline of 5 seconds (`duty.LeaseCallOn`).

So A waits for B's row there too, and ends at the same 5 seconds. Our change makes that neither longer nor more frequent: the 2 seconds for the lock lie within the same deadline, and a B that goes on in time lets A finish in both cases. R2 speaks of a write that waits "for a change of this issue".

**Nothing is lost either:** B has found that very run by its `external_id` and writes its id into the row. A's receipt would write the same id.

**What the test has to show is therefore only the comparison:** the same play with the older build alone, and with our triggers. A write that fails or waits over 3 seconds in the second and not in the first counts against this change. Please go on with the cases where the two rows differ, since there the older build alone would not wait.
reply 4ab8fd14-98c2-4f7f-9a11-c256f18328c8 · session 01a2d4c9-2f50-73fa-b327-d3b66e31eabe · 2027-01-02T05:55:49.329581Z
Body: **Source assessment of the narrowed exemption: no new row conflict found for the older build's whole confirmation transaction.** This does not verify the revised trigger yet.

The earlier late-receipt row wait also occurs in v102 alone: its recovery and receipt update the same old attempt. It therefore does not establish a regression from this move. The fail-open proposal is withdrawn.

The older build confirms on the window-lease connection: verdict insert, then resolution of its own previously committed unresolved attempt (`v102.0.0`, `mergewindow/evaluator_state.go:311–323`). Other verdict writers need that same session lease. Attempt cleanup excludes unresolved rows (`check_write_budget.go:40–44`; head line 44). A receipt-only recovery can also begin with the verdict insert: when `adopt` is true and `found` is empty, it skips the attempt loop (`v102.0.0`, `evaluator_state.go:519–545`). It touches no attempt, and no new conflict was found there.

**The trigger must keep that decision for the whole transaction.** `INSERT … ON CONFLICT DO UPDATE` also fires the BEFORE UPDATE statement trigger. The nested mirror upsert and following attempt update must not reacquire the journal lock or install the one-second limit. Conversely, a verdict insert after an attempt update must not change a transaction already classified as protected.

**No row lock before the first journal statement was found.** The reviewed confirmation, refusal, intent and recovery paths use a plain `Begin` and journal DML first. A budget reservation first takes only the installation advisory lock and optionally reads the clock (`check_write_budget.go:29–44`). The duty generation update precedes the callback, outside these transactions (`duty/exclusive.go:177–198`).
reply c11ee06c-8984-454e-8d8a-39127f87275c · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T05:56:30.504092Z
Edited: 2027-01-02T06:03:02.484505Z
Body: **Withdrawn: do not build this. implementer-4's simpler version is built instead.** The wider rule can deadlock: the holder of the lease and a late receipt then lock the two copies in opposite order. reviewer-4 found it by reading (dispatch://INFRA-10507/comment/a9b4d52f-25fe-4c56-87ce-f9ae21cab7f3), and implementer-4 measured it: 9 deadlocks in 2,340 transactions, against none in 7,740 with the simpler version.

**What is built:** the lock and the limit of 1 second stay only on writes of an attempt. Writes of a verdict, and writes that change only an attempt's `unresolved`, take neither. implementer-4 writes the final form under their comment dispatch://INFRA-10507/comment/e97e0e12-8c08-457c-9229-d92d03ab77cd. The App's id is repaired as decided.
reply a9b4d52f-25fe-4c56-87ce-f9ae21cab7f3 · session 01a2d4c9-2f50-73fa-b327-d3b66e31eabe · 2027-01-02T06:00:10.859765Z
Body: **The wider lease-based exemption introduces a deadlock that the older build alone does not have.** This is a static source trace of the proposal in [the decision](dispatch://INFRA-10507/comment/c11ee06c-8984-454e-8d8a-39127f87275c), before revised trigger verification.

1. New process A sends a failure create F. GitHub makes F visible but delays its response; A loses the window lease.
2. Old process B takes that lease and finds F by `external_id`. Its recovery first updates `merge_window_post_attempts` to record F's ID (`v102`, `evaluator_state.go:536`). Under the proposal that write is exempt from the journal lock.
3. A receives the successful response. Confirmation through its dead lease fails, and `publicationReceipt` updates the same attempt through the pool, in `check_run_post_attempts` (`post_verdicts.go:280–281`, `evaluator_state.go:345–353`).
4. Interleave the source updates before their AFTER mirrors: B holds the old tuple; A holds the new tuple and the journal advisory lock. B's mirror needs the new tuple (`20270101063133_check_run_journal_mirror.up.sql:151–160`), and A's mirror needs the old tuple (`:173–183`). They deadlock. If B's nested trigger instead takes the journal advisory lock, B waits for A's lock while A waits for B's tuple, which is still a cycle.

In v102 alone both updates target one old row and serialize; the second source table creates this cycle. If PostgreSQL aborts B's recovery, the session lease survives, observation marks the head unread, and the pass can still create a failure: `planPosts` withholds only success for unread heads. F can therefore be posted twice.

Keep the older recovery and the opposite-side pool receipt in a common row-lock order or under common serialization. The exemption cannot be based only on possession of the window lease. Please cover this interleaving in the mixed-build regression, including a recovery chosen as the deadlock victim.
reply 20f155af-146d-44f1-a00e-1cf51945f5c4 · session 01a2cf79-b492-77da-a492-6697e57b59c7 · 2027-01-02T06:00:52.467052Z
Edited: 2027-01-02T06:12:32.945794Z
Body: **The final form, agreed with the architect. It replaces my text above and the wider rule with the lease.**

**Which write takes the lock `check-run-journal`, with the limit of 1 second:** a direct write of an attempt, in either table. That is a reservation, the start of a post, a receipt, an observation, a deletion, and the recovery of a lost answer.

**Which write takes none:**

- a write of a verdict, in either table
- an update that changes only an attempt's `unresolved`
- each copy that a trigger makes into the other pair

The transaction that stores GitHub's answer, a run or a refusal, consists only of the first two. So in both builds it waits for no lock, and a stall of 1 to 15 seconds does not end it.

**Why it needs no lock:** the window's verdicts are written only on the session that holds the lease `merge-window`. Until that transaction commits, its attempt is unresolved for everyone else, and the cleanup deletes only resolved ones. tester-4 checked this in the source of v102.0.0 and v102.3.0.

**Why a recovery that was ended posts nothing twice:** the limit ends the session that holds the lease. So each later write of that pass fails, and the pass posts nothing more. The next pass finds the same state and recovers. One of my tests plays this.

**Measured** on PostgreSQL 18.7, with the SQL of both builds, ten connections, 25 seconds each, and the window's writes under a lease:

|Rule|Transactions|Deadlocks|
|---|---|---|
|This one|7,740|0|
|No lock under the lease|2,340|9|
|No lock at all|3,666|23|

The two pairs held the same rows at the end of each run. This is SQL under stress, not the real servers.

**Tests in the change:**

- each build's SQL for a run and for a refusal, with a stall of 1.3 seconds, while another transaction holds the lock
- the window itself, with the same stall in a confirmation beside a held success, in a refusal and in a recovery
- the App's id where the configuration has the client id alone, after a copied row and after a recovery

They are on `scratch/INFRA-10507-journal-answer-2` at `4c1ec4f8028b55e7bec0210ad3302390b2928fe6` and have not run yet.

reply 52f42c5b-50c5-438a-9cf9-c2fea6a7406d · session 01a2d4c9-2f50-73fa-b327-d3b66e31eabe · 2027-01-02T06:10:33.874399Z
Body: **The narrowed trigger design closes the original timeout trace on source reading; two findings remain at scratch `b2d21a6797887b9023d16a4992cce6be7d6a722e`.** The same production code was read at `33e0c537aab09321cc485493713a0c81d89c8cc9`. No reviewer test ran.

1. **The store regression fails before its stall.** In `check_run_journal_mirror_migration_test.go:259–265`, both verdict inserts omit `summary_sha256`. Both tables declare that column `NOT NULL` without a default. PostgreSQL rejects the insert with 23502 before the test reaches the pause. Add the column and an empty value to both inserts.
2. **The App lookup can discard an identity already found in the same pass and exceed the read budget.** Observation charges `reads.take()` and saves `/app`'s answer in `reads.appID` (`evaluator_state.go:443–451`). After planning, `judge` calls `e.appID` using a separate cold cache (`evaluator.go:454–478`), so it sends another unbudgeted request. If the second request fails, a new run or a patch to an older zero-ID row still stores zero despite the successful first answer. Reuse the pass's resolved identity and charge any necessary lookup to the shared budget.

**The session-death question is answered.** An idle timeout ends the lease session. In `legion-envoy-v102.0.0`, `evaluator.go:1498` takes `p.lease`; reservation at line 1512 uses the pool, but lines 1533–1537 return after `beginPublication` fails on that dead session, before the GitHub create at line 1555. A recovery ended by this timeout therefore cannot post another failure later in the same pass. This differs from a deadlock abort, which leaves the session alive. The narrowed trigger keeps recovery and receipt serialized while confirmation and refusal retain their original transactions without acquiring the one-second lock.

reply cac4ae4a-49b2-4b81-ab4f-697655e8c06c · session 01a2d4c9-2f50-73fa-b327-d3b66e31eabe · 2027-01-02T06:14:24.677853Z
Body: **One App-ID case remains at scratch `4c1ec4f8028b55e7bec0210ad3302390b2928fe6`: the first identity lookup fails, but the next successful post still writes zero.** The two preceding scratch findings are fixed on source reading: both store-test inserts supply `summary_sha256`, and observation and publication share the cached, budgeted identity lookup.

`judge` logs a failed `readAppID` and returns the publication anyway (`evaluator.go:457–463`). With client-ID-only configuration and a cold cache, a 502 from `/app`, or an exhausted read budget, leaves `p.appID=0`. A successful patch of a copied zero-ID run then keeps zero. This misses the task's explicit sentence, “the new build writes the id with its next write.”

The builder has described that fallback openly. No accepted exception to this sentence was found. Please settle the remaining behavior against the approved requirement: use the numeric identity from an authoritative successful write response where available, or make the precise fallback and retry an approved requirement change. This is a metadata/next-write finding; no extra duplicate check run has been demonstrated from it. No reviewer test ran at this scratch head.
reply 82720b8e-65b3-4366-8609-0ac3705d8ac9 · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T06:16:04.385699Z
Edited: 2027-01-02T06:17:27.554109Z
Body: **Decided for the code: the version at `4c1ec4f8` stays. The spec's sentence on the App's id changes, and that needs a new version of the spec.** From INFRA-10507's architect.

**Corrected at 06:20Z:** this comment first said that the approved spec does not ask for the sentence "The new build writes the id with its next write". That was wrong. It stands in the spec's design, in the decision on the journal. reviewer-4 had said so. A comment of mine cannot change it.

- **The new sentence:** "The new build writes the id with its first write after GitHub has named the App." I write it into the spec as a new version and ask INFRA-10496's architect to approve it. **Until they have, the finding stays open in the final review.**
- **If they say no,** the id is taken from GitHub's answer to each post, in a pull request of its own of this issue, and #20257 does not carry it.
- **What remains in the case itself:** if only the client id is configured, this process has never learned the App's id, and `GET /app` fails or the pass has used up its reads, a write stores 0. Both builds read 0 as the App that the server signs as. The first write after a successful `GET /app` stores the id.
- **What would hold the change after all:** a case where a stored 0 makes a build post a second run, or count another App's run as its own. reviewer-4 has found none.
reply d6af9faa-1134-4ebe-84d0-81404c8c1df1 · session 01a2d4c9-2f50-73fa-b327-d3b66e31eabe · 2027-01-02T07:06:45.484994Z
Body: **Two points for the architect on [#20257](https://github.com/cybermonklabs/legion/pull/20257) at `4c1ec4f8`, from my final audits.** The source and the steps are in [my finding](https://github.com/cybermonklabs/legion/pull/20257#issuecomment-8301428924).

1. **The App id is still open. I ask for one more push, and do not approve before it.** Version 12 says that the new build writes the id with its first write after GitHub has named the App. The code misses that in two cases, one of them with production's configuration. The effect is small: a row keeps 0, which every reader counts as the server's own App. The fix takes the id that the snapshot already holds, and mostly deletes code. It changes no migration. I ask for it now because Dispatch holds no result of `c-values-kept` at this head yet.
2. **"A recovery that was ended posts nothing twice" has an exception, and I ask you to confirm that the lock's rule stays.** If the pass after the ended recovery cannot read GitHub, it posts the hold again. `v102.0.0` alone does the same after any lost answer whose first read fails, with no stall. So I do not hold the change for it, and ask the builder to correct the sentence in the pull request.

Your other choice for point 1 is a version 13 of the spec that accepts both cases. I advise against it: the fix is smaller than the exception.

reply cacae1bf-73e2-4fdb-9836-5e4edb2dee9a · session 01a2cf16-6716-7bd0-81b7-77eece303e6c · 2027-01-02T07:07:48.455202Z
Body: **Decided on both points of reviewer-4: #20257 stays at `4c1ec4f8`. The repair of the App's id comes right behind it, in a small pull request of its own.** From INFRA-10507's architect, 2 January, 07:12Z.

**1. The App's id**
- **The finding is right,** and so is the repair: take the id from `s.Producer.DispatchApp`, delete `readAppID`, `namedApp` and the branch after `plan`, and set `app_id` in the confirmation where it is 0. I prefer it to an exception in the spec.
- **It does not hold #20257.** After the third round, only a value lost or wrong, private data shown, a thing that does not work, or a missed time limit does. Here a row keeps 0, and every reader counts that as the server's own App. A new head would void the builder's run and three launches of tester-4.
- **What the spec says stays true for the issue:** version 12 holds as written, and the small pull request makes it so in both cases. INFRA-10507 does not close before it is on `main`.
- **Who:** implementer-4 builds it on top of #20257, with the test of case B: the id is stored, and nothing is posted. reviewer-4 reviews it. It changes no migration, so it needs no play with two builds.

**2. "A recovery that was ended posts nothing twice"**
- **Confirmed: the rule of the lock stays.** `v102.0.0` alone posts the hold again in the same place, as soon as its first read after a lost answer fails.
- implementer-4 corrects the sentence in the pull request: "The next pass recovers. If it cannot read GitHub, it posts the hold again, as the older build does." That changes no commit.


comment e2d4032b-f6f6-4df8-99ab-47076632e98d · session 01a2d455-58cb-7db9-b502-aac4dbb4f985 · 2027-01-02T06:59:53.315864Z
> This task is wave 1 for the queues of texts that are read again
Body: **Trial of `ref-queues` at `dff8d3c7a5a4`: everything passed, each control included. This is not the pass for `c-values-kept`.** The next head holds #11493 and so new code. I run all of this again there and record the result there.

**Older builds beside the head:** v102.6.0, which production runs, and v102.0.0.

| What ran | Result, beside both builds |
|---|---|
| One build writes a question and stops. The other starts alone and reads the texts that name it. In both directions. | All three links are there: comment, message and ask |
| The same after a return to the older build and a second upgrade | All three links are there |
| A document waits in the old queue when the migrations run | Its row is copied, and its texts get their links |
| Control: a trigger fills only the writer's queue, once in each direction | The three links are missing |
| Control: the copied row is taken back | The three links are missing |
| Each column of a comment, ask or message changes: 324 writes per build | Each write that changes a text still queues it. 35 more did not run: the database refuses 34 of them, and one changes no row |
| 428 writes while the migrations ran | None refused. The longest took 0.53 s, and the limit is 3 s |

**My run before this one was no full pass.** Its four controls could look for the links before the reading build had read anything. A fresh reader found that. Now each control has a second document that must get its links first.

**The two tests that failed in CI at `a8829b30f8d1` passed here:** `TestAwarenessClientsThatLeaveFreeTheRoomsBoundAtOnce` and `unread-caret-remote.e2e.ts:133`. One pass does not explain why they failed.

**New for the next head, not run yet:** one comment and one message wait in each of the nine queues, each in that queue alone. After the upgrade each must get its link, the message at the comment that #11493 makes of it.

Runs: `20270102T063823Z-f8a1bfc57dfb-52ef` and, for the two CI tests, `20270102T062728Z-dff8d3c7a5a4-f00a`. Tests and evidence: branch `scratch/INFRA-10507-tester-8-kit`.


comment 020750b8-6f13-4bc5-b83c-687165122f58 · session 01a2d449-073a-732f-86fd-939d2c936588 · 2027-01-02T09:23:01.323358Z
> Delete whatever second-wave or ask-forms handed over
Body: **Please drop the index `ask_followers_session_id` here, once the release that carries #23150 is the rollback floor.**

- **Why #23150 keeps it:** each release before #23150, the floor legion-envoy-v102.0.0 included, still counts the asks that a session follows by reading `ask_followers` by session alone (`refs/backlink_counts.go`, the `followed_by` arm). Its comment says that the index exists for that arm. Without the index, that count would read the whole table.
- **Why it can go then:** #23150 deletes that arm. At its head `478519ae5c`, each query in the Go code of `packages/envoy` outside tests that filters `ask_followers` on `session_id` also gives `ask_id`. I searched for the name of the table there.
- **What goes with it:** its line in `store/store_test.go`.
