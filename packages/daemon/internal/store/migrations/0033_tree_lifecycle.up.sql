-- 0033_tree_lifecycle.up.sql - each tree's durable admission and cleanup barrier. Claims and starts
-- bind the open epoch; a cleanup reservation refuses them until API-confirmed
-- release, and only a fresh root admission opens the next epoch. Keyed by the normalized project
-- token claims and runtime labels use (claim.ProjectToken), not the issue row's Dispatch key. The
-- project controller's claim (0032, tree '') belongs to no tree and binds no lifecycle.
--
-- A daemon of this release refuses to boot while a Sandbox of a layout before per-issue volumes is
-- still in place (`rejectLegacyIssueSandboxes` in internal/runtime/sandbox/install.go), and the
-- drain below is what that Sandbox needs, whichever of the census's tests refuses it. The volume
-- tests name this header in their own refusal (`treeVolumeLayout`): a Sandbox owning a claim
-- template named `tree`, not `issue`, one owning no template where the labels name the project
-- controller, and one whose template cannot be read. The tests before them refuse by name alone
-- and name no text: a Sandbox whose containers are not the one container its labels name
-- (`legacyIssueSandbox`), a cache Sandbox of another shape (`cacheSandboxShape` in repocache.go),
-- and a Sandbox whose labels name neither an issue nor the project controller (`podKindOf` in
-- podkind.go). An operator who meets one of those reaches this header through this one: it is the
-- same drain. Such a Sandbox is never adopted: a root's volume holds every clone and workspace of
-- its tree, which only this drain may take apart.
-- Nothing is written before the refusal, so a refused boot leaves the database as the earlier
-- release left it, and re-pinning the earlier release's image recovers. Drain the deployment while
-- it still runs the earlier release, in this order:
--
-- 0. Which branch you are on, and where it rejoins. Where the earlier release kept its sessions in
--    the table (its own `session_store: postgres`), take steps 1 to 6 as they are numbered, and
--    read on at step 1. Where it kept them as files on its tree volumes (its own `session_store:
--    pvc`, a value this release's loader refuses), take the copy branch (a) to (f) below INSTEAD
--    of steps 1, 2 and 3: those steps close each tree, whose cleanup deletes its volume and with
--    it any session not yet copied, while (a) to (e) keep every tree's volume until its sessions
--    are in the table. That branch rejoins the numbered steps at (e), which hands to step 4, and
--    its (f) runs after step 6. An operator on it runs no part of steps 1, 2 and 3, and so waits
--    at neither for a workflow close or a cleanup that the stopped daemon cannot drive. Step 3 is
--    the one exception: where `controller: daemon` ran, it runs BEFORE copy (a), since the
--    earlier release resumes a suspended controller within a minute, so it cannot be held still
--    for the copy, and (f) accounts for its claim.
--
--    The copy is part of this upgrade rather than an option beside it: every rollout of this
--    release turns on a store that keeps sessions in a database, since the loader accepts no
--    other, and step 5's dump cannot bring a lost session back, because sessions on a volume are
--    files, not rows. Do not drain the deployment by lowering the linger instead, for the same
--    reason. Copy each session into the table while those volumes still exist, after the last
--    write to any of them and before any agent writes the same session under SQL storage: nothing
--    checks, at a resume, that a row still matches the file it was copied from, so a session
--    written after its copy would resume from the older row without a word. The copy path exists
--    only from the release before issue pods (`legion-v10.0.0`): a deployment running one pod per
--    issue on a tree volume has none, and its switch is a drain at a pushed boundary with those
--    sessions lost.
--
--    a. Stop every writer, keeping the linger as it is. Tell every agent to push its work, then
--       suspend every claim with the earlier release's own `legion claims suspend` until each tree
--       is at a pushed boundary: no pod running and no claim recording a locator
--       (`legion claims list --json`, every `locator` absent).
--
--    b. Save the claims and stop the daemon at once:
--       `legion claims list --json --operator-token-file <file> > claims.json`, then scale the
--       daemon to 0 straight away, so nothing launches, resumes or cleans up a tree from here on.
--       It stays at 0 through (e) and through steps 4 and 5.
--
--    c. Copy every tree, one tree at a time, from a pod of the worker image with that tree's
--       volume read-only at /legion and nothing else mounted. `claims.json` from (b) goes to the
--       import's standard input, and the session database's postgres:// URL goes in on standard
--       input as a file of mode 0600 in a directory of mode 0700, so no command line holds it.
--       Under `postgres` that URL is the value of the providers Secret's `session_dsn_secret` key;
--       under `cloudsql-iam` it is the operator's to supply, since no pod holds one, and the
--       import takes it the same way under either, as a `--dsn-file` the machine can reach.
--       The import, whose own usage is
--       `legion sessions import --dsn-file <file> --claims <file|-> [--tree <KEY>] [--tree-volume <dir>]`
--       (packages/daemon/cmd/legion/sessions.go), runs in that pod as
--       `legion sessions import --dsn-file /tmp/import/dsn --claims - --tree <ROOT ISSUE> --tree-volume /legion`.
--       It prints one line per claim of the tree and a `missing` line for every claim of the whole
--       list whose recorded session the table does not hold, and exits 1 on any `failed` or
--       `refused`, on a `missing` of the claims it was asked to copy, and where `--tree` selects
--       no claim of the list.
--
--    d. Copy every tree again. Each run must print only `copied before` or `recorded no session`
--       for its tree's claims, except a `failed` line for a claim whose file or retained session
--       the volume does not hold and you cannot fix (the run exits 1 on it), and its `missing`
--       lines may name only claims that start fresh at (f): one whose volume was gone before (c),
--       the cleared controller's or a claim of a tree closed earlier, or that failed claim. A
--       `refused` for a table row with other content means a writer was still running: the session
--       grew on its volume after (c) copied it, and the import never overwrites a row it already
--       holds, so it refuses the file it now finds. Going on would resume the agent from the older
--       row and lose every turn after it. Go back to (a) instead: scale the earlier daemon back
--       up, stop every writer again as (a) does, save the list again, and scale it to 0 at once.
--       First read the server's version on that same database,
--       `psql '<session database URL>' -X -At -c 'SHOW server_version'`, and select the complete
--       write message from packages/daemon/internal/ompsessions/open.go by its major:
--       `OpenWrite16` below 17, `OpenWrite17` on 17 and later. Then delete that row and its parts
--       in one transaction opened as the import's own are, on one `psql` connection: `-c` with
--       that whole message as it stands, then
--       `-c "DELETE FROM public.omp_session_files_parts WHERE path = '<path>'"`,
--       `-c "DELETE FROM public.omp_session_files WHERE path = '<path>'"` and `-c COMMIT`, and
--       copy again. A `refused` for several files of one retained session id means the volume
--       holds several `*_<session>.jsonl` files for that id, which the import names.
--
--    e. Delete the old Sandboxes and their volumes, the daemon still at 0 from (b). Do this only
--       once (d) shows every session copied and every `missing` line accounted for. Then go
--       straight to step 4 and complete steps 4, 5 and 6 — the two checks, the dump and the
--       rollout — before (f). Steps 1, 2 and 3 are not run on this branch, (e) having done what
--       they do.
--
--    f. After the new daemon runs, retry the failed architects. A claim whose recorded session (d)
--       reported `missing` starts a fresh agent at its next launch: its launcher finds no row of
--       that session, and the daemon posts the loss on the issue. Retry each failed architect with
--       `legion claims retry --claim <token> --operator-token-file <file>`. A daemon-launched
--       controller is retried by its keeper, and a workflow claim a stop left queued starts fresh
--       when the workflow starts it. Each fresh launch provisions its workspace from the issue's
--       branch.
--
--    For either branch: before the daemon reaps a Sandbox-owned volume it reads the retiring
--    Sandbox's pod template, and without a database marker in it the daemon refuses while a
--    matching claim records a session, naming the claim, session and volume. To keep that
--    session's contents, save the claim's issue with
--    `legion claims list --issue <ISSUE> --json --operator-token-file <file> > claims.json`,
--    import it as (c) does, then clear the claim's recorded session with
--    `legion claims retry --claim <token> --fresh-session --operator-token-file <file>`. Only
--    clearing that record permits the reap; the imported row stays in the database, and the
--    claim's next agent starts fresh.
--
-- 1. Drain every tree. Move each tree's root issue out of the workflow on Dispatch (`done`,
--    `backlog`, `icebox` or `triage`) and let its linger expire, which closes the tree. A tree no
--    workflow issue backs, one an operator spawned, is closed with `legion claims close` on its
--    root claim; the earlier release refuses that for a workflow issue's tree, which the workflow
--    closes. Each claim of a closed tree is released and retires, and a retired claim records no
--    locator.
--
-- 2. Let the cleanup finish. On the earlier release, releasing a claim deletes its Sandbox by name,
--    and the root's Sandbox takes the tree volume with it. Wait until every Sandbox is gone, or
--    delete one left behind once no claim of it runs.
--
-- 3. Clear the controller's claim, if `controller: daemon` ran. Set `controller: operator` and boot
--    the build that ran it once. It stops the controller its earlier boot launched; the stop
--    deletes the claim's Sandbox, and with it the controller's volume and session, and retires the
--    claim. That removes the controller Sandbox of either earlier layout, the per-claim one and
--    the one owning a `tree` template, both of which the census refuses.
--
-- Before step 4, stop the earlier release's daemon, and keep it stopped through step 5. This is a
-- condition the procedure requires, added here, not recovered from the page. The new release's
-- census refuses before any store write, so that refusal holds nothing still: by this point the
-- operator has re-pinned the earlier release's image and its daemon runs and writes freely. On the
-- numbered branch, scale its Deployment to 0 after step 3; on the copy branch it is already at 0
-- from (b) and stays there, so there is nothing to stop and nothing to start. Either way, from
-- here on nothing admits a claim, launches a pod, resumes a session or cleans up a tree. Only then
-- do step 4's two checks read a store nothing is changing, and only then is step 5's dump a dump
-- of that same store. Taken while that daemon runs, a check can pass a second before it writes the
-- Sandbox or claim row that the next boot refuses, and the dump can hold a tree the cleanup was in
-- the middle of.
--
-- 4. Check that nothing is left. `<project>` is legion.yaml's `project` lowercased with every
--    non-alphanumeric character removed (claim.ProjectToken), the value of every Sandbox's
--    `legion.dev/project` label and of the `claims.project` column. Both of these must come back
--    empty:
--
--      kubectl -n <namespace> get sandboxes -l 'legion.dev/project=<project>,!legion.dev/probe'
--
--      select token, state from claims
--       where project = '<project>' and locator->>'runtime' = 'sandbox'
--
--    The query lists every claim that records a Sandbox locator at all, which is stricter than the
--    boot check: on the earlier release every such locator is a per-claim one.
--
-- 5. Dump the database, PGPASSFILE=<pgpass file> pg_dump -Fc -T omp_session_files
--    -T omp_session_files_parts -f <dump file> '<postgres_url>'. It is the only way back. The two
--    -T options leave out Oh My Pi's session tables: where they share the daemon's database under a
--    login of their own, the daemon's login cannot read them and a pg_dump that names them exits 1
--    with `permission denied for table omp_session_files`. A rollback restores the dump into a new
--    database, so the session tables in this one are left as they stand.
--
-- 6. Roll this release out in one step: the daemon at this release, with its legion.yaml at this
--    release's shape (`runtime.kubernetes.issue_volume` where the file set `tree_volume`, one
--    `resources.issue` entry where it set a `resources.<role>` entry per workflow role, and
--    `resources.controller` as `{cpu, memory}`, and a store that keeps sessions in a database with
--    that store's own key, which for a deployment today is `session_store: postgres` with the
--    `session_dsn_secret` key the providers Secret holds the database's URL under, and under
--    `cloudsql-iam` is `session_database`) — keep a copy of the whole file as it was, since the
--    earlier release refuses this release's shape key by key and a rollback puts that copy back;
--    `runtime.kubernetes.image` pinned to a worker image built from it, since the image probe
--    refuses a worker image whose pi-legion declares another daemon API contract; and, for an
--    operator-launched controller, every operator's `legion` and `pi-legion` at this release's
--    daemon API contract, the number on the first line of `legion version --contracts`.
--
-- Deleting a live tree's Sandboxes loses its work. The tree volume is the root Sandbox's
-- `volumeClaimTemplates` entry, so deleting the root Sandbox deletes the volume, with every change
-- in its working copies that was not pushed and, where that release kept its sessions as files on
-- the volume (its own `session_store: pvc`, a value this release's loader refuses), every session
-- recorded on it. Where it kept them in the table, a session copied there first by step 0's copy
-- branch is kept, and its agent resumes it in a workspace provisioned from its issue's pushed
-- branch. A volume kept anyway is never mounted again: no pod of this release mounts a claim of
-- either earlier layout. Suspending the tree's claims instead (`legion claims suspend`) keeps
-- their Sandboxes, Suspended, and the census refuses a suspended per-claim or tree-volume Sandbox
-- all the same.
--
-- It carries no way back.
create table tree_lifecycles (
    project text not null,
    tree text not null,
    epoch bigint not null check (epoch > 0),
    authority text not null check (authority in ('workflow', 'operator')),
    cleanup_started boolean not null default false,
    cleanup_confirmed_at timestamptz,
    updated_at timestamptz not null default now(),
    primary key (project, tree)
);

alter table claims add column tree_epoch bigint not null default 0 check (tree_epoch >= 0);

-- Trees admitted before the barrier existed stay runnable at epoch one: workflow roots from their
-- issue rows, operator trees from the claims no workflow issue backs. Their claims bind it.
insert into tree_lifecycles (project, tree, epoch, authority)
select distinct regexp_replace(lower(i.project), '[^a-z0-9]', '', 'g'), i.key, 1, 'workflow'
from issues i
where i.key = i.tree
on conflict do nothing;

insert into tree_lifecycles (project, tree, epoch, authority)
select distinct c.project, c.tree, 1, 'operator'
from claims c
where c.tree <> '' and not exists (select 1 from issues i where i.key = c.tree)
on conflict do nothing;

update claims c set tree_epoch = 1
where exists (select 1 from tree_lifecycles l where l.project = c.project and l.tree = c.tree);
