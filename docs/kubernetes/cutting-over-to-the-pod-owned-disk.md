# Cutting over to the pod-owned disk

This section is for a deployment already running issue pods of the release before this one (`legion-v10.1.0` to `legion-v10.2.x`), where each issue's Sandbox owned an `issue` volume claim that outlived its pods.
Nothing is migrated in place: `spec.volumeClaimTemplates` is immutable in the CRD, so an issue's Sandbox is deleted and made afresh, and the claim it owned is reaped with it ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).

**The database and its secret come first, and are not part of the cutover.**
This release's loader refuses a `runtime.kubernetes` block that does not name a store that keeps sessions in a database, with that store's key
— for a deployment today `session_store: postgres` and `session_dsn_secret` — so the deployment's `legion.yaml` names both, and the providers Secret holds that key, before this release boots at all ([Selecting the store](selecting-the-store.md#selecting-the-store)).
A deployment still on the file store copies its sessions into the table first
— but only one on `legion-v10.0.0` can: a deployment on `legion-v10.1.0` to `legion-v10.2.x` has **no copy path at all**, and its switch is a drain at a pushed boundary with every tree closed and the sessions on those volumes lost ([Copying file sessions before turning it on](copying-file-sessions-before-turning-it-on.md#copying-file-sessions-before-turning-it-on)).
A sessions table behind is a deployment every issue's next launch fails on, not something the cutover repairs.

**Every running issue is pushed and stopped while the earlier daemon still runs, because the first boot of this release cuts over every live claim by itself.**
This release raises the daemon's plugin contract to 37, and every claim of a deployment on the release before it recorded 36.
The boot posts `StalePlugin` to each restored claim whose process has registered and whose recorded contract is not the daemon's (`refreshStalePlugins`, `internal/daemon/daemon_reconciliation.go`), and the supervisor answers it by replacing that process, mid-turn if a turn is running (`refreshPlugin`, `internal/supervise/plugin.go`).
That relaunch finds the issue's Sandbox of the previous disk shape and replaces it (`replaceSupersededSandbox`, `internal/runtime/sandbox/relaunch.go`), deleting it together with the volume that holds the issue's whole workspace.
A role keeps its process until its issue leaves the workflow, idle between phases or not, so every issue still in the workflow when this release boots is cut over by that boot, all at once, and whatever it had not pushed is gone before the operator can read a line of the log.
The last moment an agent can be asked to push is while the earlier daemon still supervises it, and the steps below are ordered to take it.

The order is the runbook's to keep, not a hold in the daemon.
Holding the migrating relaunch until an operator chose to start the issue would give the daemon a new kind of control over work, and this project keeps the daemon to moving work through its phases and keeping its pods running, adding to that only when the person who owns the daemon says so.
A hold would not save anything this change has not already given up either:
its approved specification is that work nobody pushed dies with its pod, and the cutover's loss is that rule applied once, to every issue at the same moment.
Nor does the order ask the operator for anything new:
the earlier daemon has to be stopped before the image is applied regardless (step 4), and the push and the stop the runbook already asked for simply come before it.

The cutover, in this order:

1. **Have every running issue's work pushed, and confirm it.**
   Under the earlier daemon, still running, list the issues it has pods for: `kubectl -n legion get pods -l
   'legion.dev/project=<project>,legion.dev/issue' -L legion.dev/issue`.
   Each one holds a live claim, so each is one the boot would cut over.
   Ask each role with work in hand, through Dispatch, to finish its turn and push its own deliverable changes to its assigned branch when safe and permitted.
   If it cannot, have it save only its own work from a separate checkout on a new recovery branch.
   Have the role record each pushed copy's repository, full branch ref and exact commit on the Dispatch task.
   Verify each receipt with `git fetch --no-tags https://github.com/<owner>/<repo> refs/heads/<branch>` in any clone of that repository.
   For an assigned branch, `git merge-base --is-ancestor <commit> FETCH_HEAD` must exit 0.
   For a recovery branch, `git rev-parse FETCH_HEAD` must print the exact recorded commit.

2. **Stop those issues.**
   A person moves each out of the workflow (`backlog`, from the Dispatch dashboard or with that earlier release's own `legion issue status <KEY> backlog --operator-token-file <file>`, since the earlier daemon refuses the `expectedSequence` that a later `legion issue status --sequence` sends);
   for a root that takes its tree out, whose cleanup deletes every issue Sandbox of the tree, volumes and all, which is why its children's pushes are confirmed first.
   The earlier daemon ends the issue's processes and leaves its Sandbox `Suspended`, owning its volume, with no pod.
   A claim with no running process is not one the boot replaces, so the issue waits, disk intact, for the launch the operator chooses in step 7.

3. **Leave none running.**
   Step 1's listing prints no pod before the next step, unless it is the pod of an issue whose loss you have chosen to accept.
   An issue nobody stops still cuts over, and when depends on its claims.
   One whose claims were stopped in step 2 or before the upgrade cuts over at its next launch, whenever that launch comes, since any launch replaces a Sandbox of the previous shape.
   One whose claims are live has no such grace:
   its launch is the boot itself, which replaces its Sandbox and deletes the volume, taking whatever was unpushed, before step 6's census can be read.
   The census logs before anything is relaunched, so it still names that Sandbox, as work to do, when the Sandbox and its disk are already gone;
   an operator who waits for that list to learn what is at risk learns it from a census of disks that no longer exist.
   Steps 1 and 2 are how the loss is chosen rather than met.

4. **Stop the earlier daemon.**
   Scale its Deployment to 0 and wait for its pod to go, as the session copy does ([Copying file sessions before turning it on](copying-file-sessions-before-turning-it-on.md#copying-file-sessions-before-turning-it-on), step 2), rather than rolling one image onto the other:
   a daemon of the earlier release takes no hold on its project ([One daemon of a project on a database](one-daemon-of-a-project-on-a-database.md#one-daemon-of-a-project-on-a-database)), so nothing refuses this release's daemon beside it, and a daemon that is restarting or refusing its configuration leaves the earlier release's issue pods running with nobody supervising them ([Upgrading a deployment with running trees](upgrading-a-deployment-with-running-trees.md#upgrading-a-deployment-with-running-trees)).
   Migration 0051 strips the `release` key from every `issue_suspend` row still queued, because this release decodes that payload strictly and no longer has the field;
   an earlier daemon still running after the strip, closing a child as done during the overlap, queues the key again, and the new daemon's decode then stalls that issue's lifecycle lane on a row no retry can finish
   — the very failure the migration exists to prevent.

5. **Apply this release.**
   Pin the daemon's image and `runtime.kubernetes.image` to this release through the deploy path, with the `legion.yaml` that names the database and its secret (above).

6. **Read the boot log for the issues still to cut over.**
   The census accepts an issue Sandbox that still owns the `issue` template and logs one line for each, `sandbox runtime: the issue
   Sandbox does not have the disk shape its launch renders, so the issue's next launch that starts a
   pod replaces it`, which names the Sandbox in the line's `sandbox` attribute, not in its text, and gives `a Sandbox of the release before the pod-owned disk` as its `reason`, so grep the message and read the names off the attribute.
   With every issue stopped first, each name is a `Suspended` Sandbox whose volume still exists, and the list is the work.

7. **Start each stopped issue again.**
   A person moves it back into the workflow (`todo`, the same two ways).
   Its launch deletes the Sandbox of the previous shape and the volume it owns, creates a Sandbox of the new shape, and provisions the new pod's disk from the issue branch on origin, or the default branch if the issue branch is absent.
   Fetch each recovery ref separately from the repository in its receipt and verify its exact commit before using the saved work.

8. **Delete the old-shape Sandboxes no issue will start again.**
   A `Suspended` Sandbox whose issue nobody launches keeps its volume indefinitely, so the operator deletes each by name once its issue is one no person intends to resume:
   `kubectl -n legion delete sandbox <name>`, which takes the volume it owns with it.
   Step 6's list names them.

9. **Audit the namespace.**
   The cutover is done when every claim in the namespace is a pod's own or one of four exceptions.
   Legion sets no label on a generic ephemeral issue disk's claim.
   Legion's labelled claims are exceptions, including kept volumes.
   So no label selector answers the audit: read every claim and judge it by its owner.

   ```sh
   kubectl -n legion get pvc -o json | jq -r --arg controller 'issue-legion-<project>-controller' --arg state '<the daemon state claim>' '
     .items[]
     | select(.metadata.name | startswith("cache-legion-") | not)
     | select(.metadata.name != $controller and .metadata.name != $state)
     | [.metadata.name,
        ((.metadata.ownerReferences // [] | map(select(.controller == true)) | first | .kind + "/" + .name) // "none")]
     | @tsv' |
     awk -F'\t' '$2 !~ /^Pod\// { print }'
   ```

   The script prints nothing when the cutover is complete and no issue keeps its volume under `keep_volume` or `codex_issues`.
   Where an issue keeps its volume, it also prints each kept-volume claim, which is right as it is.
   Every printed line names a claim no pod owns.
   It is an old-shape issue volume (step 8), a valid kept-volume claim, or something that is not Legion's.
   The three names it passes over are exceptions, each owned by a Sandbox or by nothing and each right as it is:
   every repository cache's claim, `cache-legion-<project>-cache-<owner>-<repo>-<hash>` ([The repository cache](the-repository-cache.md#the-repository-cache));
   the project controller's, `issue-legion-<project>-controller` ([Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller)), which is there only under `controller: daemon`;
   and the claim the daemon's own Deployment mounts for its `state_dir`, whose name is the deployment's own.
   Under `keep_volume`, or for an issue admitted under `codex_issues`, `issue-legion-<project>-<issue>` is the fourth valid exception.
   The script prints it because its issue's Sandbox owns it, not a Pod.
   It carries `legion.dev/volume=kept` ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
   That label distinguishes a valid kept-volume claim from an old-shape issue volume with the same name and owner.
   Name no other exception.
   A claim outside these four kinds that has no Pod owner is the finding this audit exists for.
