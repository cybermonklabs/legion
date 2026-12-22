# Rolling back idle release

Re-pinning the earlier image is not the whole rollback: a released claim and its saved bundle are two things the earlier release cannot act on.
An earlier daemon (`legion-v19.0.0`, or any release at daemon API contract 47 or below) knows four suspension sources and not `released`, and its `SuspendSource.ByRule` names `daemon` and `exit` alone (`internal/supervise/machine.go` at `legion-v19.0.0`), so:

- its boot resumes no released claim either (`booted`, `internal/workflow/resume.go` at that tag, which acts on a `ByRule` source), and it has no idle-release loop and no listener report of its own, so nothing of its own ever wakes one: a released claim waits for a phase start or a delivery that may never come;

- its stranded-claim report lists every released phase worker of a running tree, since that report passes over a suspended claim only for a `ByRule` source (`stranded.go` at that tag), so an operator reading it after the rollback meets one line per released claim;

- its launcher knows neither `launcher_bundle` frame (they arrive at daemon API contract 48), so no pod it starts restores a saved bundle.

A release since the workspace check (migration `20261123050533`) took only pods whose workspace held no commit on a working copy or a bookmark that origin does not hold and no working-copy change, so a pod it released holds no such work to lose.
A pod an earlier release took may have left its work in a saved bundle; such a bundle is gone with `workspace_bundles` once this release has migrated ([Rolling back the release that keeps no saved workspace](20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace) says how to copy one out first).

Then stop this release's daemon: the way back in the header of `20261101201850_claim_suspended_by_released.up.sql` leaves the claims in a state the earlier release acts on.

The `update` hands each released claim to the earlier release's own resume by rule, which starts a claim that owns its issue's current phase at the next boot and leaves the rest suspended until their next start, each on its own session.
A release before the workspace check also deleted its saved bundles from `workspace_bundles` at rollback; that table is gone since `20261123050533`, whose way back makes it again, empty.

The database needs no restore for this step.
This release's migrations change no table the earlier release reads, beyond one: `20261101201850_claim_suspended_by_released.up.sql` only widens the `claims_suspended_by_check` constraint to allow `released`, which the earlier release never writes, and `20261123050533_idle_release_keeps_no_workspace.up.sql` drops `workspace_bundles`, whose way back is run first ([Rolling back the release that keeps no saved workspace](20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace)).
The data-only idle-release ways back keep the `schema_version` rows for `20261101201850_claim_suspended_by_released`, `20261111001612_issue_release_kind` and `20261126001514_pod_release_give_ups`.
A later upgrade does not rerun those migrations.
When a rollback also crosses all four saved-workspace migrations, their ways back delete all four version rows.
A later upgrade reapplies those forward migrations, as [Rolling back the release that keeps no saved workspace](20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace) describes.
Nothing in the namespace is deleted for this rollback: a released issue has no Sandbox and no pod, and a resumed one has the pod this release gave it, which the earlier release treats as any other issue pod.

An Envoy listener rolled back on its own, with this daemon left in place, stops two of the wakes: the daemon then releases no pod that has a live claim, and a claim already released wakes only on a daemon task or notice, a CI settlement or its backstop.
It goes on releasing a pod no claim owns, which reads no listener.
Roll the listener back with the daemon, or set `idle_minutes: 0` and wait out the released claims first.
This section adds the released claims and the saved bundles to a rollback and replaces no step of another: this release changes neither the pod layout nor the volume layout, so [Rolling back this release](sections/rolling-back-this-release.md#rolling-back-this-release) and [Rolling back the upgrade](sections/rolling-back-the-upgrade.md#rolling-back-the-upgrade) stand as written for the releases they name.
A release of a pod no claim owns adds one step of its own, for such a release in flight when the daemon goes back.
Its mark carries the rule that wrote it (`issue_releases.kind`) and no build before this change reads that column (`readReleaseMark`, `internal/store/issue_release.go`), so an earlier daemon runs the idle teardown over it:
it logs that the issue's roles resume in the same sessions although every claim of the issue is stopped, and it arms backstops, which deletes every wake mark and every open backstop of the issue and arms at most one again, for the open phase role alone.
A claim an earlier idle release left `released` under any other role then loses its backstop and gets none in its place, so only a delivery, a start or an operator's resume brings that claim back.
The window is the gap between the pass that marks such a release and its teardown row running, which is seconds, so leave no release of this kind in it:
let the releases in flight finish before you stop this release's daemon; the way back in the header of `20261111001612_issue_release_kind.up.sql` then clears any mark still standing.

The teardown row of a mark this deletes finds no mark and finishes without acting, which costs nothing: that release suspends no claim, so the pod it would have taken stands, and the earlier release has no rule that releases a pod no claim owns.
An issue whose pod this rule has already released stands with no Sandbox and no pod, which the earlier release builds again at the next start of a claim of that issue.

The release that lets a wake run while its release stands (cybermonklabs/legion#4194) adds one step too.
Each wake's start that it queues carries the wake's detail beside its kind (`wakeDetail`, `record.SuperviseRequest.WakeDetail`).
A release before it decodes an outbox row strictly (`record.DecodeOutboxPayload`) and refuses an unknown key, so a start that still carries `wakeDetail` is a row that release retries for ever.
Stop this release's daemon and run the way back in the header of `20261126001514_pod_release_give_ups.up.sql`, in its place among [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), before the earlier image starts.

Each start keeps its task, its wake kind and the rest of its payload, which the earlier release reads.
A later upgrade back needs no step: this release reads a start with no detail too, and keeps that start's task as it is where a cancel or a release's record would tell it again (`retellStarts`, `internal/store/release_records.go`).
