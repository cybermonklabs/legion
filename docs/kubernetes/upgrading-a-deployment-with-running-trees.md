# Upgrading a deployment with running trees

This section is for a deployment that runs the release before issue pods (`legion-v10.0.0`), whose every role runs in a Sandbox of its own.
Issue pods (LEGION-462, sjawhar/legion#1752) and per-issue volumes (LEGION-632) land in this one release, so one drained cutover takes a deployment from per-claim Sandboxes to independent issue pods;
a deployment that ran an issue-pod build on one tree volume (a build of #1752's branch before this release) drains the same way, and its Sandboxes are refused the same way.
A daemon at this release refuses to boot while either layout's work is still in place:

- **A per-claim Sandbox** in its namespace, running or suspended, is refused by the census before the store opens (`rejectLegacyIssueSandboxes` in `internal/runtime/sandbox/install.go`, run by `run` in `internal/daemon/daemon.go` before `store.Open`).

- **A Sandbox of the tree-volume layout that owns a volume**
  — one whose claim template is named `tree`, not `issue` (the tree root's own Sandbox, or that layout's controller Sandbox), or a controller Sandbox of that layout owning no template at all
  — is refused by the same census (`treeVolumeLayout` in `install.go`), each named with its reason: `Sandbox <name> owns no volume;
  it is of the tree-volume layout before per-issue volumes, so drain and remove it as
  docs/kubernetes/upgrading-a-deployment-with-running-trees.md's "Upgrading a deployment with running trees" says`, or `Sandbox <name> owns a
  volume claim template named "tree", not "issue"; it is of the tree-volume layout …`.
  Such a Sandbox is never adopted: a root's volume holds every clone and workspace of its tree, which only this drain may take apart.
  That layout's *issue* Sandboxes own no template, which is this release's own shape, so the census passes over them by their volumes;
  the root's Sandbox is refused all the same, so no daemon of this release boots on that layout, and the drain below deletes every Sandbox of a tree, children first.

- **A per-claim locator** on any claim is refused once the store has connected and before it migrates (`HasLegacySandboxClaims` in `internal/store/claims.go`).

Nothing is written before either refusal: `store.Open` only connects and pings; the first thing after it is the project's hold ([One daemon of a project on a database](one-daemon-of-a-project-on-a-database.md#one-daemon-of-a-project-on-a-database)), a lock taken on a session of its own, which writes no row; and the first write is `Migrate`, after both checks.
So a refused boot leaves the database as the earlier release left it, and re-pinning the earlier release's image recovers.
Before re-pinning a daemon that will use the same database, complete both [independent pass preflight checks](the-ways-back-a-rollback-runs.md#independent-pass-preflight) with the current release.
In the cluster a refused boot is a crash-looping Deployment: the earlier release's pods keep running, but nothing supervises them.

**Every rollout of this release turns on a store that keeps sessions in a database**, since the loader accepts no other ([Selecting the store](selecting-the-store.md#selecting-the-store)), so the copy is part of this upgrade rather than an option beside it:
steps 1 to 3 below are replaced by steps 1 to 5 of [Copying file sessions before turning it on](copying-file-sessions-before-turning-it-on.md#copying-file-sessions-before-turning-it-on), which keep every tree's volume until its sessions are in the table.
When `controller: daemon` ran, step 3 below runs before copy step 1: the earlier release resumes a suspended controller within a minute, so it cannot be held still for the copy, and copy step 6 accounts for its claim.
Copy step 5 deletes the per-claim Sandboxes and their volumes and hands back to steps 4, 5 and 6 below: the two checks, the dump, and the rollout, whose `legion.yaml` names the store and that store's own key: `session_dsn_secret` under `postgres`, and `session_database` under `cloudsql-iam`.
Once that rollout's daemon runs, copy step 6 clears the missing sessions and retries the failed architects.
The copy itself runs the same way under either, since `legion sessions import` takes the database as a `--dsn-file` URL the machine running it can reach, which under `cloudsql-iam` is the operator's to supply: no pod holds one.

No migration turns a per-claim Sandbox or locator into an issue pod's, and nothing on a tree volume of either earlier layout carries over (below), so the upgrade drains the deployment while it still runs the earlier release:

1. **Drain every tree.**
   Move each tree's root issue out of the workflow on Dispatch (`done`, `backlog`, `icebox` or `triage`) and let its linger expire, which closes the tree.
   A tree no workflow issue backs, one an operator spawned, is closed with `legion claims close` on its root claim;
   the earlier release refuses that for a workflow issue's tree, which the workflow closes.
   Each claim of a closed tree is released and retires, and a retired claim records no locator.

2. **Let the cleanup finish.**
   On the earlier release, releasing a claim deletes its Sandbox by name, and the root's Sandbox takes the tree volume with it (`Release` in `internal/runtime/sandbox/sandbox.go` at `legion-v10.0.0`;
   on an issue-pod build on a tree volume, the tree's close deletes each child's Sandbox and then the root's, the volume with it).
   Wait until every Sandbox is gone, or delete one left behind once no claim of it runs.

3. **Clear the controller's claim, if `controller: daemon` ran.**
   Set `controller: operator` and boot the build that ran it once.
   It stops the controller its earlier boot launched, logging `controller: stopping the controller an earlier boot under controller: daemon launched; this
   daemon leaves the controller to its operator`:
   The stop deletes the claim's Sandbox, and with it the controller's volume and session, and retires the claim.
   Read the retired claim by token as described under [Switching back](daemon-launched-controller.md#daemon-launched-controller).
   That removes the controller Sandbox of either earlier layout, the per-claim one and the one owning a `tree` template, both of which the census refuses.
   In the cluster each of these boots is a configuration change of its own through the deploy path.

4. **Check that nothing is left.**
   `<project>` below is `legion.yaml`'s `project` lowercased with every non-alphanumeric removed (`claim.ProjectToken`), the value of every Sandbox's `legion.dev/project` label and of the `claims.project` column.
   Both of these must come back empty:

   ```sh
   kubectl -n <namespace> get sandboxes -l 'legion.dev/project=<project>,!legion.dev/probe'
   ```

   ```sql
   -- connected as the daemon is, as "Reaching the daemon's database by hand" says
   select token, state from claims where project = '<project>' and locator->>'runtime' = 'sandbox';
   ```

   The query lists every claim that records a Sandbox locator at all, which is stricter than the boot check:
   on the earlier release every such locator is a per-claim one.

5. **Dump the database**, `PGPASSFILE=<pgpass file> pg_dump -Fc -T omp_session_files -T omp_session_files_parts -f <dump
   file> '<postgres_url>'`, with the daemon's database as [Reaching the daemon's database by hand](reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand) gives it.
   It is the only way back ([Rolling back](../rollbacks/sections/rolling-back-the-upgrade.md#rolling-back-the-upgrade)).
   The two `-T` options leave out Oh My Pi's session tables:
   where they share the daemon's database under a login of their own, the daemon's login cannot read them and a `pg_dump` that names them exits 1 with `permission denied for table
   omp_session_files`.
   A rollback restores the dump into a new database, so the session tables in this one are left as they stand.

6. **Roll this release out in one step:**

   - the daemon at this release, with its `legion.yaml` at this release's shape:
     `runtime.kubernetes.issue_volume` where the file set `tree_volume`, one `resources.issue` entry where it set a `resources.<role>` entry per workflow role, and `resources.controller` as `{cpu, memory}` (with `cpu_request` and `memory_request` below them where the requests were lower) where it set that entry's `requests` and `limits`, and a store that keeps sessions in a database with that store's key, both required
     — for a deployment today `session_store:
     postgres` with the `session_dsn_secret` key the providers Secret holds the database's URL under ([Configuration](configuration.md#configuration) and [Selecting the store](selecting-the-store.md#selecting-the-store) name each refusal);
     keep a copy of the whole file as it was, since the earlier release refuses this release's shape key by key and a rollback puts that copy back ([Rolling back](../rollbacks/sections/rolling-back-the-upgrade.md#rolling-back-the-upgrade) names every refused key);

   - `runtime.kubernetes.image` pinned to a worker image built from it, since the image probe refuses a worker image whose `pi-legion` declares another daemon API contract (`ProbeImage` in `internal/runtime/sandbox/probe.go`); and

   - for an operator-launched controller, every operator's `legion` and `pi-legion` at this release's daemon API contract, the number on the first line of `legion version --contracts` of this release's `legion`.
     `legion controller start` refuses a `pi-legion` speaking another contract (`probeAndMint` in `internal/app/admincmd/controller.go`), and the daemon refuses a `legion` or `pi-legion` of another contract with 409 (`internal/api/controller.go`).
     That `pi-legion` release must be published before the rollout.
     Contract 20 adds the controller's credential route (`POST /legion/v1/controller/github-credential`) and the controller pod's `GH_*` environment variables (LEGION-668).

**Why deleting a live tree's Sandboxes loses its work.**
On the earlier release the tree volume is the root Sandbox's `volumeClaimTemplates` entry, so Agent Sandbox creates the volume's claim with that Sandbox as its owner, and deleting the root Sandbox deletes the volume (`sandboxManifest` in `internal/runtime/sandbox/manifest.go` and `Release` in `sandbox.go`, both at `legion-v10.0.0`).
That loses every change in its working copies that was not pushed and, where that release kept sessions as files on the volume (its own `session_store: pvc`, a value this release's loader refuses), every session recorded on it.
Where it kept them in the table (`postgres`), a session copied there first ([Copying file sessions before turning it on](copying-file-sessions-before-turning-it-on.md#copying-file-sessions-before-turning-it-on)) is kept, and its agent resumes it in a workspace provisioned from its issue's pushed branch.
A volume kept anyway is never mounted again:
the earlier release names a tree's claim `tree-legion-<project>-<root issue>-architect`, from the root architect's own Sandbox (`SandboxName` and `TreeClaimName` in `names.go` at `legion-v10.0.0`), and an issue-pod build on a tree volume `tree-legion-<project>-<root issue>`, from the root issue's Sandbox, where this release gives an issue no claim of either name:
its pod's disk is the pod's own ephemeral volume, named `<pod>-issue` and created with the pod ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), or, for a non-virtual microVM pod under `keep_volume`, the claim `issue-legion-<project>-<issue>` of the issue's own Sandbox ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)), a name that `IssueClaimName` (`internal/runtime/sandbox/names.go`) gives the project controller's claim too.
So no pod of this release ever mounts a claim of either earlier layout.
Suspending the tree's claims on the earlier release instead (`legion claims suspend`) keeps their Sandboxes, `Suspended`, and the census refuses a suspended per-claim or tree-volume Sandbox all the same.
