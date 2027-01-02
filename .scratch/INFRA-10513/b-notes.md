# What I know about change B (INFRA-10513's implementer, 2 January, 03:30Z)

A: pull request #22160, branch `INFRA-10513-leave-the-key-fill`, head d8d25e5e8c5e9effd381d9122987ee4ad1d811bd, on main ff24ebd1a99.
`INFRA-10513-leaves-the-fill` is the old branch. Everything of mine for B is in `$TMPDIR/r3/b`, uncommitted and never compiled. I change nothing there any more.

## Done in the worktree
- `store/storetest/thread_follows.go`: FollowThreads stores the event, the session's node and the link by SQL. It cannot import `graphstore` (a cycle).
- `api/tests/inbox/thread_followers_test.go`, `api/tests/sight/ownerless_comment_guard_test.go`, `store/person_nodes_test.go`, `store/owner_run_functions_test.go`, `store/table_statements.txt`, `store/testdata/standing_tables.txt`, `packages/envoy/ARCHITECTURE.md` (two places).
- Store tests without the table: `content_surface_test.go` (three places), `row_security_content_test.go`, `row_security_direct_posts_test.go` (two), `row_security_generated_functions_test.go`, `row_security_helpers_test.go` and `content_policy_probe_test.go` (`contentSeedEvents` served only this table, so the map and both uses are gone).
- `store/migration_locks_test.go` (fourth argument, `droppedRelations`, our entry) and `store/testdata/lock_form_migrations.txt`.
- `store/migrations/20270102200000_drop_comment_thread_follows.up.sql`. `RELEASE_WITHOUT_THE_TABLE` in it is a placeholder for the tag of the release with #21934.
- `store/thread_follows_dropped_test.go`: a draft of two tests. The second uses `holdKeyFillOf`, which comes with A.

## Not done
- Registry. Take the table's line out of `row_security_classes.go`, its name out of `contentRelations` (`row_security_content.go`) and `tablesOfOneComment` (`row_security_direct_posts.go`), and put its entry, `Leaving` included, into `droppedTables` (`row_security_migrations.go`).
  `contentInstalledRegistry` copies `droppedTables` in only after `beforeDirectPosts`, so the stages from the direct posts on would miss the table. My idea: `leftThrough` (`row_security_leaving_migrations.go`) adds each dropped table that has `Leaving` back first. Each older migration, A's included, must render as before.
- `row_security_below_comment_test.go` is new on main (#22106) and names the table in `belowAComment`.
- Delete `store/comment_thread_follow_links_test.go` and A's `store/key_fill_leaves_thread_follows_test.go` (it uses `seedFollowedComments` and `followedBefore` of the first). A's entries in `row_security_materialize_test.go` and `row_security_generated_functions_test.go` name the constant `threadFollows` of that file.
- The names in `migrations_written_once_test.go` and `row_security_one_plan.go:72` stay, because the older migration files stay.
- `sqlfunctions_generated.go`: `go generate`.
- The row of the table in `key_fills`. A leaves it, ended, because v102.3.0 adds a missing one again at each start. No such server runs when B comes, so B can delete the row, and then take `where table_name <> 'comment_thread_follows'` and the sentence after it out of `running-dispatch.md` (the restore statement).
- Floor and pins, once the release with #21934 and A has its tag: `packages/envoy/scripts/dispatch-build-pins.txt`, `rollbackFloorRelease` in `cmd/dispatch/twobuild_step_test.go`, `release_floor` in `scripts/build-dispatch-build.sh`, `floorTag` in `packages/dispatch/e2e/tools/retention-pair.ts`, `running-dispatch.md` (about 2670), `server/processes.md` (18, 19, 23). Until then `dispatch_previous_schema_test` can be red.
- Proof: #21934's build beside B through the migration under load (`twobuild_thread_follows_test.go`, limit 3 s), and B's migration while the fill is at another step beside a server with A: the fill goes on and does not stop with 42P01. My test for A has the pieces for that: `$TMPDIR/r3/proof/twobuild_thread_follows_leave_proof_test.go`.
- The owner's yes for the drop, to cite: dispatch://INFRA-6722/ask/a3f3a043-6ec0-49f3-979e-ef17e5e32c70

## Traps
- `-update-content-row-security` also writes migrations that main already holds if an older stage still sees `Leaving`. After each render look at `git status` under `migrations/`: only your own file may change.
- `$TMPDIR/r3/b` is a sparse checkout, so Go needs `GOWORK=off` there.
- The lock rule (7d71b2b4804) is a copy from #20221. INFRA-10507 lands it in a small pull request of its own. Merge main then, so that B holds only our lines.
- Send B's migration to the architects of INFRA-10019 and INFRA-8862 when its pull request is open.
