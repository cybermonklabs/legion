# Copying file sessions before turning it on

This runbook copies only from the release before issue pods, `legion-v10.0.0`, whose every role runs in a Sandbox of its own and keeps its session on its tree's volume.
A deployment on `legion-v10.1.0` to `legion-v10.2.x`, which runs one pod per issue, has no copy path: its switch to `postgres` is a drain at a pushed boundary, every tree closed, and the sessions on those volumes are lost.
There is no way back either, and nothing to go back to: this release has no second store, and nothing copies a row out to a file.

Before it reaps a Sandbox-owned volume, including a disk-shape replacement, an issue or tree cleanup, an orphan cleanup, or a controller cleanup, the daemon reads the retiring Sandbox's pod template.
Under `postgres`, the providers volume's `OMP_SESSION_SQL_DSN` item proves the Sandbox stored sessions in a database; under `cloudsql-iam`, the launcher command's `--session-instance`, `--session-database`, and `--session-user` flags do.
Either marker permits the reap.
Without a database marker, the daemon refuses when a matching claim records a session; it has no providers-Secret read permission or session-store connection, so it cannot inspect the session database.
Its refusal names the claim, session, and volume.
To keep the session's contents, run the import procedure below first, then [clear the stopped claim's recorded session](starting-fresh-when-a-session-is-lost-or-wedged.md#starting-fresh-when-a-session-is-lost-or-wedged).
When `issue_close` already cleared its resume path, the importer searches `<tree-volume>/sessions/*/*_<session>.jsonl` by the retained session id; exactly one match imports, no match reports the claim and id, and several matches are refused.
Only clearing that record permits the reap.
The next generation starts fresh, while the imported session row remains in the database.

On `legion-v10.0.0`, a deployment whose sessions are files on its tree volumes copies each one into the table once, while those volumes still exist, after the last write to any of them and before any agent writes the same session under SQL storage.
The order below is what keeps a copy current: nothing checks, at a resume, that a row still matches the file it was copied from, so a session written after its copy would resume from the older row without a word.
Do not drain the deployment by lowering the linger instead: a closed tree's cleanup deletes its volume, and with it any session not yet copied.
Steps 1 to 5 below take the place of steps 1 to 3 of [Upgrading a deployment with running trees](upgrading-a-deployment-with-running-trees.md#upgrading-a-deployment-with-running-trees): its steps 1 and 2 drain every tree and so delete its volume, and its step 3 runs before step 1 here (below).
Step 6 here hands back to that section.

**A daemon-launched controller is cleared first.**
Under `controller: daemon` the earlier release resumes a suspended controller at its next look, within a minute (`keep` in `internal/daemon/controller.go` at `legion-v10.0.0`), so the controller cannot be held still for the copy.
Clear its claim before step 1 with step 3 of the upgrade section.
Its Sandbox goes, and its volume and session go with it, so step 5 clears the session its claim still records and the controller this release launches starts a fresh session.

1. **Stop every writer, keeping the linger as it is.**
   Tell every agent to push its work, then suspend every claim (`legion claims suspend`) until each tree is at a pushed boundary: no pod running and no claim recording a locator (`legion claims list --json`, every `locator` absent).

2. **Save the claims and stop the daemon at once.**
   `legion claims list --json --operator-token-file <file> > claims.json` (the daemon of any release prints the list this command reads), then scale the daemon to 0 straight away, so nothing launches, resumes, or cleans up a tree from here on.

3. **Copy every tree.**
   Copy one tree at a time, in the pod of [A shell on an issue's disk](a-shell-on-an-issues-disk.md#a-shell-on-an-issues-disk) with that tree's claim: a pod of the worker image, under gVisor, with the tree's volume read-only at `/legion` and nothing else mounted.
   The import reads two more files, and both come from your machine after the pod is `Ready`.
   `claims.json` from step 2 goes to the import's standard input (`--claims -`).
   `<url file>` is a file of mode 0600 on your machine that holds the session database's `postgres://` URL, one that a Legion pod can reach; under `postgres` it is the value of the providers Secret's `session_dsn_secret` key.
   The URL goes into the pod on standard input, into a file of mode 0600 in a directory of mode 0700, so no command line holds it:

   ```sh
   kubectl -n legion apply -f legion-tree-shell.yaml    # its claimName is this tree's claim
   kubectl -n legion wait --for=condition=Ready pod/legion-tree-shell --timeout=300s
   kubectl -n legion exec -i legion-tree-shell -- sh -c 'umask 077 && mkdir /tmp/import && cat > /tmp/import/dsn' < <url file>
   kubectl -n legion exec -i legion-tree-shell -- sh -c 'legion sessions import --dsn-file /tmp/import/dsn --claims - --tree <ROOT ISSUE> --tree-volume /legion; rc=$?; rm -rf /tmp/import; exit $rc' < claims.json
   kubectl -n legion delete pod legion-tree-shell
   ```

   The second `exec` removes the URL's directory whatever the import's exit, and it exits with the import's own status.
   The pod's own files go when the pod is deleted.

   For each claim with a recorded session file the import reads that file from the volume (its path below the agents' sessions directory, below `<tree-volume>/sessions`; without `--tree-volume` it reads the recorded path itself) and writes it as one row keyed by that recorded path: the whole file as `content`, `byte_len` its size, `mtime_ms` the file's, no title and no parts, which is how Oh My Pi reads a row an older release of it wrote.
   When `issue_close` already cleared a claim's resume path, the importer finds `*_<session>.jsonl` below the volume's sessions directory from the retained session id; exactly one match imports, none names the claim and session as missing, and several are refused by name.
   It creates the two tables with Oh My Pi's statements for them, each table named `public.<table>` as Oh My Pi names it, when the database has none.
   It prints one line per claim of the tree — `copied`, `copied before (identical …)`, `recorded no session`, `failed` (a file or retained session the volume does not hold) or `refused` (several files for one retained session id, or a table row with other content, which it leaves as it is) — then a `missing` line for every claim of the whole list, any tree's, whose recorded session the table does not hold, then a count of each.
   It exits 1 on any `failed` or `refused`, on a `missing` of the claims it was asked to copy (another tree's is reported only), and when `--tree` selects no claim of the list, which is a mistyped key.

   - Every statement it runs, like every statement of the launcher's session lookups and Claude Code saves, runs in a transaction that one simple-protocol message opens: `OpenRead` for a read, `OpenWrite` for a write (`packages/daemon/internal/ompsessions/open.go`).
     That message names `ISOLATION LEVEL READ COMMITTED` and `READ ONLY` or `READ WRITE`, sets `application_name` to `legion-session-client` for the transaction, so that the server's log names each statement of the client, pins `search_path = pg_catalog, pg_temp`, sets `restrict_nonsystem_relation_kind` to `'view, foreign-table'`, sets `row_security` off in a read, and sets back each other setting that the list `LeftSettings` (`leftsettings.go`) marks, which another client can leave on a pooled server connection; each statement names each table `public.<table>`.
     So no function, operator or table that another login planted in `public`, or in a schema named for the login, resolves in those statements; a view another login made at a table's own name fails the statement rather than runs in it, and the import refuses a relation at either name that is no table; and a row-security policy on the tables fails a read rather than runs in it.
     The pin covers name lookup and those relations alone: a trigger, a rule, a default or a constraint that the tables' owner attaches still runs as whoever writes.
     It is set in each transaction because a PgBouncer pool in transaction mode refuses `search_path` as a startup parameter and gives a server connection, with the session settings another client left on it, to the next client.
     When the server refuses the opening, refuses a statement with SQLSTATE `25006` or `42501`, or ends the connection before the client sent `COMMIT`, the client closes the connection with no `ROLLBACK`, so that the pool closes that server connection too, opens a new connection and runs the whole transaction again, at most 3 times; it runs nothing again once it sent `COMMIT`.
     A write under a read-only default of the login or the database (`default_transaction_read_only = on`) refuses and writes nothing.

4. **Copy every tree again.**
   Each run must print only `copied before` or `recorded no session` for its tree's claims, and its `missing` lines may name only claims step 5 is to clear: one whose volume was gone before step 3 (the cleared controller's, or a claim of a tree closed earlier), or a `failed` you cannot fix.
   A `refused` here means a writer was still running: the session grew on its volume after step 3 copied it, and the import never overwrites a row it already holds, so it refuses the file it now finds.
   Going on would resume the agent from the older row and lose every turn after it.
   Go back to step 1 instead: scale the earlier daemon back up, suspend whatever runs, save the list again, and scale it to 0 at once (step 2); then delete that row and its parts in one transaction opened as the import's own are, on one `psql` connection: `-c` with the text of `OpenWrite` (`packages/daemon/internal/ompsessions/open.go`) as it stands, then `-c "DELETE FROM public.omp_session_files_parts WHERE path = '<path>'"`, `-c "DELETE FROM public.omp_session_files WHERE path = '<path>'"` and `-c COMMIT`, and copy again.
   Nothing writes a row under SQL storage before the switch, so in this runbook a `refused` has no other cause.

5. **Roll out the new daemon, then clear only sessions the import reported missing.**
   For every `missing` line from step 4, take that claim's recorded session from `claims.json` and run:

   ```sh
   legion claims forget-session --config legion.yaml --operator-token-file <file> --claim <token> --session <recorded session id>
   ```

   The command does not read the session database.
   It clears only the matching session record from the claim, and an old row in the session database stays there.
   A refusal naming a different recorded session means the saved list is stale: suspend writers, save the list again, and copy again before deciding whether to clear it.
   A live or launch-uncertain claim is refused; suspend it, or wait for it to reach queued, failed, or retired before running the command.

   Retry each failed architect with `legion claims retry --claim <token> --operator-token-file <file>`.
   A daemon-launched controller is retried by its keeper; a retired workflow claim starts fresh when the workflow starts it.
   Each fresh launch provisions its workspace from the issue's branch.

6. **Only then delete the old Sandboxes and their volumes, then finish the post-rollout checks and dump in [Upgrading a deployment with running trees](upgrading-a-deployment-with-running-trees.md#upgrading-a-deployment-with-running-trees).**
