# What the joiner of `final-drops` needs to know about these deletions

- The branch stands on `unused-writes` and holds six migrations. Number them again above the newest file of `main`.
- Put the release of `unused-writes` in the place of `@RELEASE@` in each comment `legion-envoy-v@RELEASE@ stopped using …`.
- `20270102060004` and `20270102060005` use the lock form that `floor-drops` (#20221) brings: first the busy table alone for half a second, then the tables that go with `nowait`. The tests of the lock forms refuse them until #20221 is on `main`.
- Write `comments_row_security_propagate` again with the renderer, once the other files that change it are on `main`: `-run '^TestContentRowSecurityMigrationMatchesRegistry$' -update-content-row-security`.
- Open pull requests whose files name `comment_fallback_copies` on 2 January: #6814, #20579, #21345, #21432, #22191, #22435, #20575, #21870, #22160. #21574 names `workflow_step_fill`, and #22191 names `outbox_role_undelivered_notes`. Look at each again before the merge.
- `theorem-labs/agent-infra` reads `server_process_session_recording` in `legion/key-fill.sh` (`servers_sql`, `records_sessions`) and in `legion/key_fill_integration_test.go`. While the table stands, the trigger keeps the rows that it asks for. Without the table it refuses to start the key fill ("is not there"), so take that condition out there before the drop.
- Files that `main` gained with #11493 and that named a table of the drops are already changed on the branch: `dropped_schema.sql`, `dropped_schema_test.go`, `release_one_capture.go`, `message_shapes.go`, `twobuild_release_one_private_test.go` and `packages/dispatch/e2e/reset.ts`.
- `cmd/dispatch-side-by-side/db.go` still lists two of the tables: it compares two builds, and the older one can have them.
