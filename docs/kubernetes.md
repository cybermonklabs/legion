# Legion on Kubernetes

This runbook covers the worker image, the session store, the Kubernetes runtime, the operator-launched controller, and the one thing in it a role does for itself:
running a workload in the cluster from a role ([Running a workload in the cluster from a role](kubernetes/running-a-workload-in-the-cluster-from-a-role.md#running-a-workload-in-the-cluster-from-a-role)).

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
`bun scripts/semantic-line-breaks.ts docs/kubernetes.md docs/kubernetes/*.md` checks the layout, and `--write` fixes it.

Each migration carries its rollback SQL in its own header ([The ways back a rollback runs](kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs)).
Moved `Rolling back …` sections and supplemental instructions are in [Rollback files](rollbacks/README.md).
Historical guide headings preserve existing anchors and link to moved procedures.
[`docs/rollbacks/README.md`](rollbacks/README.md) says where instructions that no migration header holds belong.

The Go coordinator (`packages/daemon`, LEGION-208) runs each process as an Agent Sandbox.
The TypeScript daemon no longer runs on Kubernetes:
it refuses `runtime: kubernetes` at config load and names the Go daemon (LEGION-286), and its sources were deleted on 2026-10-03.
Its runtime's section below is kept for reference until someone removes it (LEGION-223).

Operational sections are in [`docs/kubernetes/`](kubernetes/).
Add a new operational section in a new file under `docs/kubernetes/`, rather than in this compatibility index.
Each heading below keeps its public anchor and links to the page that holds its text.

## Worker image

Moved to [`docs/kubernetes/worker-image.md`](kubernetes/worker-image.md#worker-image).

### The tools a role's own work needs

Moved to [`docs/kubernetes/the-tools-a-roles-own-work-needs.md`](kubernetes/the-tools-a-roles-own-work-needs.md#the-tools-a-roles-own-work-needs).

### A test database in the pod

Moved to [`docs/kubernetes/a-test-database-in-the-pod.md`](kubernetes/a-test-database-in-the-pod.md#a-test-database-in-the-pod).

### Image size and pull time

Moved to [`docs/kubernetes/image-size-and-pull-time.md`](kubernetes/image-size-and-pull-time.md#image-size-and-pull-time).

### The image is probed before it publishes

Moved to [`docs/kubernetes/the-image-is-probed-before-it-publishes.md`](kubernetes/the-image-is-probed-before-it-publishes.md#the-image-is-probed-before-it-publishes).

### Pin by digest, never by tag

Moved to [`docs/kubernetes/pin-by-digest-never-by-tag.md`](kubernetes/pin-by-digest-never-by-tag.md#pin-by-digest-never-by-tag).

### How it is built — and the iteration rule

Moved to [`docs/kubernetes/how-it-is-built--and-the-iteration-rule.md`](kubernetes/how-it-is-built--and-the-iteration-rule.md#how-it-is-built--and-the-iteration-rule).

### Per-deployment toolchains layer on top

Moved to [`docs/kubernetes/per-deployment-toolchains-layer-on-top.md`](kubernetes/per-deployment-toolchains-layer-on-top.md#per-deployment-toolchains-layer-on-top).

### Entrypoint

Moved to [`docs/kubernetes/entrypoint.md`](kubernetes/entrypoint.md#entrypoint).

## Session store

Moved to [`docs/kubernetes/session-store.md`](kubernetes/session-store.md#session-store).

### The two variables

Moved to [`docs/kubernetes/session-store.md`](kubernetes/session-store.md#the-two-variables).

### What Oh My Pi creates

Moved to [`docs/kubernetes/session-store.md`](kubernetes/session-store.md#what-oh-my-pi-creates).

### Resume

Moved to [`docs/kubernetes/session-store.md`](kubernetes/session-store.md#resume).

### Refusals

Moved to [`docs/kubernetes/session-store.md`](kubernetes/session-store.md#refusals).

### What stays on the pod's disk

Moved to [`docs/kubernetes/session-store.md`](kubernetes/session-store.md#what-stays-on-the-pods-disk).

### The extension under SQL storage

Moved to [`docs/kubernetes/session-store.md`](kubernetes/session-store.md#the-extension-under-sql-storage).

### Selecting the store

Moved to [`docs/kubernetes/selecting-the-store.md`](kubernetes/selecting-the-store.md#selecting-the-store).

### What `cloudsql-iam` puts in a pod

Moved to [`docs/kubernetes/what-cloudsql-iam-puts-in-a-pod.md`](kubernetes/what-cloudsql-iam-puts-in-a-pod.md#what-cloudsql-iam-puts-in-a-pod).

### Starting fresh when a session is lost or wedged

Moved to [`docs/kubernetes/starting-fresh-when-a-session-is-lost-or-wedged.md`](kubernetes/starting-fresh-when-a-session-is-lost-or-wedged.md#starting-fresh-when-a-session-is-lost-or-wedged).

### Copying file sessions before turning it on

Moved to [`docs/kubernetes/copying-file-sessions-before-turning-it-on.md`](kubernetes/copying-file-sessions-before-turning-it-on.md#copying-file-sessions-before-turning-it-on).

### The image guard

Moved to [`docs/kubernetes/the-image-guard.md`](kubernetes/the-image-guard.md#the-image-guard).

## Kubernetes runtime: the Go daemon on Agent Sandbox

Moved to [`docs/kubernetes/kubernetes-runtime-the-go-daemon-on-agent-sandbox.md`](kubernetes/kubernetes-runtime-the-go-daemon-on-agent-sandbox.md#kubernetes-runtime-the-go-daemon-on-agent-sandbox).

### Reviewing the controller's requests for new work

Moved to [`docs/kubernetes/reviewing-the-controllers-requests-for-new-work.md`](kubernetes/reviewing-the-controllers-requests-for-new-work.md#reviewing-the-controllers-requests-for-new-work).

### Reaching the daemon's database by hand

Moved to [`docs/kubernetes/reaching-the-daemons-database-by-hand.md`](kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand).

### Counting each issue's merge history

Moved to [`docs/kubernetes/counting-each-issues-merge-history.md`](kubernetes/counting-each-issues-merge-history.md#counting-each-issues-merge-history).

### Daemon migration identifiers and release order

Moved to [`docs/kubernetes/daemon-migration-identifiers-and-release-order.md`](kubernetes/daemon-migration-identifiers-and-release-order.md#daemon-migration-identifiers-and-release-order).

### The ways back a rollback runs

Moved to [`docs/kubernetes/the-ways-back-a-rollback-runs.md`](kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs).

### One daemon of a project on a database

Moved to [`docs/kubernetes/one-daemon-of-a-project-on-a-database.md`](kubernetes/one-daemon-of-a-project-on-a-database.md#one-daemon-of-a-project-on-a-database).

#### Clearing a hold a vanished daemon left

Moved to [`docs/kubernetes/one-daemon-of-a-project-on-a-database.md`](kubernetes/one-daemon-of-a-project-on-a-database.md#clearing-a-hold-a-vanished-daemon-left).

### Upgrading a deployment with running trees

Moved to [`docs/kubernetes/upgrading-a-deployment-with-running-trees.md`](kubernetes/upgrading-a-deployment-with-running-trees.md#upgrading-a-deployment-with-running-trees).

#### Rolling back the upgrade

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-upgrade.md`](rollbacks/sections/rolling-back-the-upgrade.md#rolling-back-the-upgrade).

#### Rolling back below the release that guards an issue pod's memory

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-below-the-release-that-guards-an-issue-pods-memory.md`](rollbacks/sections/rolling-back-below-the-release-that-guards-an-issue-pods-memory.md#rolling-back-below-the-release-that-guards-an-issue-pods-memory).

#### Rolling back below the release that guards the controller's pod's memory

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-below-the-release-that-guards-the-controllers-pods-memory.md`](rollbacks/sections/rolling-back-below-the-release-that-guards-the-controllers-pods-memory.md#rolling-back-below-the-release-that-guards-the-controllers-pods-memory).

#### Rolling back below the release that ends an issue pod's grown agent

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-below-the-release-that-ends-an-issue-pods-grown-agent.md`](rollbacks/sections/rolling-back-below-the-release-that-ends-an-issue-pods-grown-agent.md#rolling-back-below-the-release-that-ends-an-issue-pods-grown-agent).

#### Rolling back below the release that sets each session's GitHub REST budget

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-below-the-release-that-sets-each-sessions-github-rest-budget.md`](rollbacks/sections/rolling-back-below-the-release-that-sets-each-sessions-github-rest-budget.md#rolling-back-below-the-release-that-sets-each-sessions-github-rest-budget).

### Cutting over to the pod-owned disk

Moved to [`docs/kubernetes/cutting-over-to-the-pod-owned-disk.md`](kubernetes/cutting-over-to-the-pod-owned-disk.md#cutting-over-to-the-pod-owned-disk).

#### Rolling back this release

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-this-release.md`](rollbacks/sections/rolling-back-this-release.md#rolling-back-this-release).

#### Rolling back the release that lists a head's checks in its CI wake

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-lists-a-heads-checks-in-its-ci-wake.md`](rollbacks/sections/rolling-back-the-release-that-lists-a-heads-checks-in-its-ci-wake.md#rolling-back-the-release-that-lists-a-heads-checks-in-its-ci-wake).

#### Rolling back the release whose check report names its check

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-whose-check-report-names-its-check.md`](rollbacks/sections/rolling-back-the-release-whose-check-report-names-its-check.md#rolling-back-the-release-whose-check-report-names-its-check).

#### Rolling back the release whose look report gives its look id

This section is a file of its own: [`docs/rollbacks/20261127171352_production_check_look_id.md`](rollbacks/20261127171352_production_check_look_id.md#rolling-back-the-release-whose-look-report-gives-its-look-id).

#### Rolling back the release whose cap counts issues

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-whose-cap-counts-issues.md`](rollbacks/sections/rolling-back-the-release-whose-cap-counts-issues.md#rolling-back-the-release-whose-cap-counts-issues).

#### Rolling back the release that keeps a slot to the merge

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-keeps-a-slot-to-the-merge.md`](rollbacks/sections/rolling-back-the-release-that-keeps-a-slot-to-the-merge.md#rolling-back-the-release-that-keeps-a-slot-to-the-merge).

#### Rolling back the release that keeps the commit a reviewer last read

This section is a file of its own: [`docs/rollbacks/20261116234034_phase_reviewed_head.md`](rollbacks/20261116234034_phase_reviewed_head.md#rolling-back-the-release-that-keeps-the-commit-a-reviewer-last-read).

#### Rolling back the release that tells the merger of a merge-queue removal

This section is a file of its own: [`docs/rollbacks/20261114031356_merge_queue_removal.md`](rollbacks/20261114031356_merge_queue_removal.md#rolling-back-the-release-that-tells-the-merger-of-a-merge-queue-removal).

#### Rolling back the release that asks the merger to merge the base forward

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-asks-the-merger-to-merge-the-base-forward.md`](rollbacks/sections/rolling-back-the-release-that-asks-the-merger-to-merge-the-base-forward.md#rolling-back-the-release-that-asks-the-merger-to-merge-the-base-forward).

#### Rolling back the release that removes the project merge holds

This section is a file of its own: [`docs/rollbacks/20261129041016_drop_merge_holds.md`](rollbacks/20261129041016_drop_merge_holds.md#rolling-back-the-release-that-removes-the-project-merge-holds).

#### Rolling back the release whose controller acts on agents and whose daemon tells a held role of a merge hold

This section is a file of its own: [`docs/rollbacks/20261115060739_claim_suspended_by_controller.md`](rollbacks/20261115060739_claim_suspended_by_controller.md#rolling-back-the-release-whose-controller-acts-on-agents-and-whose-daemon-tells-a-held-role-of-a-merge-hold).

#### Rolling back the release that reads a claim again after the store refuses its write

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-reads-a-claim-again-after-the-store-refuses-its-write.md`](rollbacks/sections/rolling-back-the-release-that-reads-a-claim-again-after-the-store-refuses-its-write.md#rolling-back-the-release-that-reads-a-claim-again-after-the-store-refuses-its-write).

#### Rolling back the release that merges a conflicting head forward in its phase

This section is a file of its own: [`docs/rollbacks/20261119003157_conflict_reads_and_merge_forward.md`](rollbacks/20261119003157_conflict_reads_and_merge_forward.md#rolling-back-the-release-that-merges-a-conflicting-head-forward-in-its-phase).

#### Rolling back the release that gives up on intake messages

This section is a file of its own: [`docs/rollbacks/20261120144241_intake_failures.md`](rollbacks/20261120144241_intake_failures.md#rolling-back-the-release-that-gives-up-on-intake-messages).

#### Rolling back the release that tells the controller of a start that waits for its pod

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-tells-the-controller-of-a-start-that-waits-for-its-pod.md`](rollbacks/sections/rolling-back-the-release-that-tells-the-controller-of-a-start-that-waits-for-its-pod.md#rolling-back-the-release-that-tells-the-controller-of-a-start-that-waits-for-its-pod).

#### Rolling back the release that publishes each issue's role sessions to Dispatch

This section is a file of its own: [`docs/rollbacks/20261116165926_role_holders_publish.md`](rollbacks/20261116165926_role_holders_publish.md#rolling-back-the-release-that-publishes-each-issues-role-sessions-to-dispatch).

#### Rolling back the release that takes the role of a result from its session

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-takes-the-role-of-a-result-from-its-session.md`](rollbacks/sections/rolling-back-the-release-that-takes-the-role-of-a-result-from-its-session.md#rolling-back-the-release-that-takes-the-role-of-a-result-from-its-session).

#### Rolling out and rolling back the release that publishes the daemon's state events

This section is a file of its own: [`docs/rollbacks/20261126163320_state_events.md`](rollbacks/20261126163320_state_events.md#rolling-out-and-rolling-back-the-release-that-publishes-the-daemons-state-events).

#### Rolling back the release that releases a left session's claim

This section is a file of its own: [`docs/rollbacks/20261127193428_claim_left.md`](rollbacks/20261127193428_claim_left.md#rolling-back-the-release-that-releases-a-left-sessions-claim).

#### Rolling back below the release whose owner does a step

This section is a file of its own: [`docs/rollbacks/20261128211638_step_owner_told.md`](rollbacks/20261128211638_step_owner_told.md#rolling-back-below-the-release-whose-owner-does-a-step).

#### Rolling back the release that tells an architect its base merged

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-tells-an-architect-its-base-merged.md`](rollbacks/sections/rolling-back-the-release-that-tells-an-architect-its-base-merged.md#rolling-back-the-release-that-tells-an-architect-its-base-merged).

#### Rolling back the broker release that holds a pod's grants to the daemon that enrolled it

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-broker-release-that-holds-a-pods-grants-to-the-daemon-that-enrolled-it.md`](rollbacks/sections/rolling-back-the-broker-release-that-holds-a-pods-grants-to-the-daemon-that-enrolled-it.md#rolling-back-the-broker-release-that-holds-a-pods-grants-to-the-daemon-that-enrolled-it).

#### Rolling back the release that records each step

This section is a file of its own: [`docs/rollbacks/20261117000528_outbox_kinds_with_the_step_record.md`](rollbacks/20261117000528_outbox_kinds_with_the_step_record.md#rolling-back-the-release-that-records-each-step).

#### Rolling back the release that rates each plan

This section is a file of its own: [`docs/rollbacks/20261117023932_outbox_kinds_with_the_plan_record.md`](rollbacks/20261117023932_outbox_kinds_with_the_plan_record.md#rolling-back-the-release-that-rates-each-plan).

#### Rolling back the release that binds an admission slot to a review approval

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-binds-an-admission-slot-to-a-review-approval.md`](rollbacks/sections/rolling-back-the-release-that-binds-an-admission-slot-to-a-review-approval.md#rolling-back-the-release-that-binds-an-admission-slot-to-a-review-approval).

#### Rolling back the release that runs a task's steps in any order

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-runs-a-tasks-steps-in-any-order.md`](rollbacks/sections/rolling-back-the-release-that-runs-a-tasks-steps-in-any-order.md#rolling-back-the-release-that-runs-a-tasks-steps-in-any-order).

#### Rolling back the release that counts each step's models

This section is a file of its own: [`docs/rollbacks/20261125171320_launch_model_totals.md`](rollbacks/20261125171320_launch_model_totals.md#rolling-back-the-release-that-counts-each-steps-models).

#### Rolling back the release that holds every worker while a merge forward is owed

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-holds-every-worker-while-a-merge-forward-is-owed.md`](rollbacks/sections/rolling-back-the-release-that-holds-every-worker-while-a-merge-forward-is-owed.md#rolling-back-the-release-that-holds-every-worker-while-a-merge-forward-is-owed).

#### Rolling back the release that names the checks a merge forward waits on

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-names-the-checks-a-merge-forward-waits-on.md`](rollbacks/sections/rolling-back-the-release-that-names-the-checks-a-merge-forward-waits-on.md#rolling-back-the-release-that-names-the-checks-a-merge-forward-waits-on).

#### Rolling back the release whose owner's plan picks the steps

This section is a file of its own: [`docs/rollbacks/20261117034837_issue_plans.md`](rollbacks/20261117034837_issue_plans.md#rolling-back-the-release-whose-owners-plan-picks-the-steps).
Where the store also recorded the companion step-wait migrations, follow [`docs/rollbacks/20261204000201_waited_starts.md`](rollbacks/20261204000201_waited_starts.md) before [`docs/rollbacks/20261204000200_step_wait.md`](rollbacks/20261204000200_step_wait.md) in recorded application order.

#### Rolling back the release that gives each owner the deployment's plan guidance

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-gives-each-owner-the-deployments-plan-guidance.md`](rollbacks/sections/rolling-back-the-release-that-gives-each-owner-the-deployments-plan-guidance.md#rolling-back-the-release-that-gives-each-owner-the-deployments-plan-guidance).

#### Rolling back the release that records each task's needs

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-records-each-tasks-needs.md`](rollbacks/sections/rolling-back-the-release-that-records-each-tasks-needs.md#rolling-back-the-release-that-records-each-tasks-needs).

#### Rolling back the release that wakes a role on a followed topic

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-wakes-a-role-on-a-followed-topic.md`](rollbacks/sections/rolling-back-the-release-that-wakes-a-role-on-a-followed-topic.md#rolling-back-the-release-that-wakes-a-role-on-a-followed-topic).

#### Rolling back the release that wakes a root architect its own exit stopped

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-wakes-a-root-architect-its-own-exit-stopped.md`](rollbacks/sections/rolling-back-the-release-that-wakes-a-root-architect-its-own-exit-stopped.md#rolling-back-the-release-that-wakes-a-root-architect-its-own-exit-stopped).

#### Rolling back the release whose experiment sets how each issue is done

This section is a file of its own: [`docs/rollbacks/20261123165139_experiment_assignment_plan.md`](rollbacks/20261123165139_experiment_assignment_plan.md#rolling-back-the-release-whose-experiment-sets-how-each-issue-is-done).

#### Rolling back the release that adds the request kind, the merge read kind and the never-merged column

This section is a file of its own: [`docs/rollbacks/20261201223438_merged_new_work.md`](rollbacks/20261201223438_merged_new_work.md#rolling-back-the-release-that-adds-the-request-kind-the-merge-read-kind-and-the-never-merged-column).

#### Rolling back the release that closes an issue when its checks pass

This section is a file of its own: [`docs/rollbacks/20261201223437_done_by_checks.md`](rollbacks/20261201223437_done_by_checks.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass).

#### Rolling back the release whose deployment defines roles

This section is a file of its own: [`docs/rollbacks/20261130141605_deployment_roles.md`](rollbacks/20261130141605_deployment_roles.md#rolling-back-the-release-whose-deployment-defines-roles).

#### Rolling back the release that names the variant on each step record

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-names-the-variant-on-each-step-record.md`](rollbacks/sections/rolling-back-the-release-that-names-the-variant-on-each-step-record.md#rolling-back-the-release-that-names-the-variant-on-each-step-record).

#### Rolling back the release that lets the owning architect's status stand

This section is a file of its own: [`docs/rollbacks/20261120012547_set_back_observed_seq.md`](rollbacks/20261120012547_set_back_observed_seq.md#rolling-back-the-release-that-lets-the-owning-architects-status-stand).

#### Rolling back the release that writes an acceptance before it records it

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-writes-an-acceptance-before-it-records-it.md`](rollbacks/sections/rolling-back-the-release-that-writes-an-acceptance-before-it-records-it.md#rolling-back-the-release-that-writes-an-acceptance-before-it-records-it).

#### Rolling back the release that tells a holder of an approved new version

This section is a file of its own: [`docs/rollbacks/20261119203047_design_news.md`](rollbacks/20261119203047_design_news.md#rolling-back-the-release-that-tells-a-holder-of-an-approved-new-version).

#### Rolling back the release whose update round ends at its bound

This section is a file of its own: [`docs/rollbacks/20261113082214_outbox_kinds_with_the_update_ask.md`](rollbacks/20261113082214_outbox_kinds_with_the_update_ask.md#rolling-back-the-release-whose-update-round-ends-at-its-bound).

#### Rolling back the release that names what nothing starts

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-names-what-nothing-starts.md`](rollbacks/sections/rolling-back-the-release-that-names-what-nothing-starts.md#rolling-back-the-release-that-names-what-nothing-starts).

#### Rolling back the release that names undelivered hook prompts on the issue

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-names-undelivered-hook-prompts-on-the-issue.md`](rollbacks/sections/rolling-back-the-release-that-names-undelivered-hook-prompts-on-the-issue.md#rolling-back-the-release-that-names-undelivered-hook-prompts-on-the-issue).

#### Rolling back the release that frees the slot past review

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-frees-the-slot-past-review.md`](rollbacks/sections/rolling-back-the-release-that-frees-the-slot-past-review.md#rolling-back-the-release-that-frees-the-slot-past-review).

#### Rolling back the release that fences each value of the copy of Dispatch's issues

This section is a file of its own: [`docs/rollbacks/20261120055717_dispatch_issue_value_sequences.md`](rollbacks/20261120055717_dispatch_issue_value_sequences.md#rolling-back-the-release-that-fences-each-value-of-the-copy-of-dispatchs-issues).

#### Rolling back the release that runs a closed issue's retro after its close

This section is a file of its own: [`docs/rollbacks/20261126164240_run_retros.md`](rollbacks/20261126164240_run_retros.md#rolling-back-the-release-that-runs-a-closed-issues-retro-after-its-close).

#### Rolling back the release that holds a parent's start while a child of it is open

This section is a file of its own: [`docs/rollbacks/20261114064234_design_gate_basis.md`](rollbacks/20261114064234_design_gate_basis.md#rolling-back-the-release-that-holds-a-parents-start-while-a-child-of-it-is-open).

#### Rolling back the release that reads the slots

This section is a file of its own: [`docs/rollbacks/20261121103000_slots_reading_times.md`](rollbacks/20261121103000_slots_reading_times.md#rolling-back-the-release-that-reads-the-slots).

#### Rolling back the release whose design gate follows Dispatch's approval verdict

This section is a file of its own: [`docs/rollbacks/20261127204213_design_gate_verdict.md`](rollbacks/20261127204213_design_gate_verdict.md#rolling-back-the-release-whose-design-gate-follows-dispatchs-approval-verdict).

#### Rolling out and rolling back the release whose status writes name their reading

This section is a file of its own: [`docs/rollbacks/sections/rolling-out-and-rolling-back-the-release-whose-status-writes-name-their-reading.md`](rollbacks/sections/rolling-out-and-rolling-back-the-release-whose-status-writes-name-their-reading.md#rolling-out-and-rolling-back-the-release-whose-status-writes-name-their-reading).

#### Rolling back below the release that trims an issue pod's volume

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-below-the-release-that-trims-an-issue-pods-volume.md`](rollbacks/sections/rolling-back-below-the-release-that-trims-an-issue-pods-volume.md#rolling-back-below-the-release-that-trims-an-issue-pods-volume).

### Pinning a release that drops what a running pod still uses

Moved to [`docs/kubernetes/pinning-a-release-that-drops-what-a-running-pod-still-uses.md`](kubernetes/pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses).

### Contract discipline

Moved to [`docs/kubernetes/contract-discipline.md`](kubernetes/contract-discipline.md#contract-discipline).

### Configuration

Moved to [`docs/kubernetes/configuration.md`](kubernetes/configuration.md#configuration).

### The deployment's private-name rules

Moved to [`docs/kubernetes/the-deployments-private-name-rules.md`](kubernetes/the-deployments-private-name-rules.md#the-deployments-private-name-rules).

### The leak check's credentials form

Moved to [`docs/kubernetes/the-leak-checks-credentials-form.md`](kubernetes/the-leak-checks-credentials-form.md#the-leak-checks-credentials-form).

### The deployment's git server

Moved to [`docs/kubernetes/the-deployments-git-server.md`](kubernetes/the-deployments-git-server.md#the-deployments-git-server).

<a id="issue-pods-in-microvms"></a>
### Pods in microVMs

Moved to [`docs/kubernetes/pods-in-microvms.md`](kubernetes/pods-in-microvms.md#pods-in-microvms).

#### The pod-local metadata endpoint

Moved to [`docs/kubernetes/the-pod-local-metadata-endpoint.md`](kubernetes/the-pod-local-metadata-endpoint.md#the-pod-local-metadata-endpoint).

#### Memory in a microVM pod

Moved to [`docs/kubernetes/memory-in-a-microvm-pod.md`](kubernetes/memory-in-a-microvm-pod.md#memory-in-a-microvm-pod).

### The deployment's capability report

Moved to [`docs/kubernetes/the-deployments-capability-report.md`](kubernetes/the-deployments-capability-report.md#the-deployments-capability-report).

### Anatomy of a Sandbox pod

Moved to [`docs/kubernetes/anatomy-of-a-sandbox-pod.md`](kubernetes/anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod).

#### Provision step times

Moved to [`docs/kubernetes/anatomy-of-a-sandbox-pod.md`](kubernetes/anatomy-of-a-sandbox-pod.md#provision-step-times).

### The repository cache

Moved to [`docs/kubernetes/the-repository-cache.md`](kubernetes/the-repository-cache.md#the-repository-cache).

### A pod whose address moved

Moved to [`docs/kubernetes/a-pod-whose-address-moved.md`](kubernetes/a-pod-whose-address-moved.md#a-pod-whose-address-moved).

### A shell on an issue's disk

Moved to [`docs/kubernetes/a-shell-on-an-issues-disk.md`](kubernetes/a-shell-on-an-issues-disk.md#a-shell-on-an-issues-disk).

### Carrying unpushed work out of an issue's pod

Moved to [`docs/kubernetes/carrying-unpushed-work-out-of-an-issues-pod.md`](kubernetes/carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod).

### Saving every issue pod's unpushed work before a project moves

No command saves every issue pod's work at once: carry each pod's work out by hand, the issue's working copy and each task's, as [`docs/kubernetes/carrying-unpushed-work-out-of-an-issues-pod.md`](kubernetes/carrying-unpushed-work-out-of-an-issues-pod.md#carrying-unpushed-work-out-of-an-issues-pod) says.

### Running a workload in the cluster from a role

Moved to [`docs/kubernetes/running-a-workload-in-the-cluster-from-a-role.md`](kubernetes/running-a-workload-in-the-cluster-from-a-role.md#running-a-workload-in-the-cluster-from-a-role).

### Issue sizing: one reservation per pod

Moved to [`docs/kubernetes/issue-sizing-one-reservation-per-pod.md`](kubernetes/issue-sizing-one-reservation-per-pod.md#issue-sizing-one-reservation-per-pod).

### The memory guard in an issue pod

Moved to [`docs/kubernetes/the-memory-guard-in-an-issue-pod.md`](kubernetes/the-memory-guard-in-an-issue-pod.md#the-memory-guard-in-an-issue-pod).

### The memory guard in the controller's pod

Moved to [`docs/kubernetes/the-memory-guard-in-the-controllers-pod.md`](kubernetes/the-memory-guard-in-the-controllers-pod.md#the-memory-guard-in-the-controllers-pod).

### One session load at a time in an issue pod

Moved to [`docs/kubernetes/one-session-load-at-a-time-in-an-issue-pod.md`](kubernetes/one-session-load-at-a-time-in-an-issue-pod.md#one-session-load-at-a-time-in-an-issue-pod).

### The disk dies with its pod

Moved to [`docs/kubernetes/the-disk-dies-with-its-pod.md`](kubernetes/the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod).

#### Rolling back the release that continues the roles of a pod the cluster ended

This section is a file of its own: [`docs/rollbacks/sections/rolling-back-the-release-that-continues-the-roles-of-a-pod-the-cluster-ended.md`](rollbacks/sections/rolling-back-the-release-that-continues-the-roles-of-a-pod-the-cluster-ended.md#rolling-back-the-release-that-continues-the-roles-of-a-pod-the-cluster-ended).

### A kept volume on a microVM pod

Moved to [`docs/kubernetes/a-kept-volume-on-a-microvm-pod.md`](kubernetes/a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod).

### Idle release

Moved to [`docs/kubernetes/idle-release.md`](kubernetes/idle-release.md#idle-release).

#### A pod no reader can read

Moved to [`docs/kubernetes/a-pod-no-reader-can-read.md`](kubernetes/a-pod-no-reader-can-read.md#a-pod-no-reader-can-read).

#### Rolling back idle release

This section is a file of its own: [`docs/rollbacks/20261120210000_issue_release_committed.md`](rollbacks/20261120210000_issue_release_committed.md#rolling-back-idle-release).

#### Rolling back the release that keeps no saved workspace

This section is a file of its own: [`docs/rollbacks/20261123050533_idle_release_keeps_no_workspace.md`](rollbacks/20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace).

### Pausing a project

Moved to [`docs/kubernetes/pausing-a-project.md`](kubernetes/pausing-a-project.md#pausing-a-project).

#### Rolling back the project pause

This section is a file of its own: [`docs/rollbacks/20261115194357_project_pause.md`](rollbacks/20261115194357_project_pause.md#rolling-back-the-project-pause).

#### Rolling back the release that reads every head of a held pod

This section is a file of its own: [`docs/rollbacks/20261129151407_pod_replacement_pause_hold.md`](rollbacks/20261129151407_pod_replacement_pause_hold.md#rolling-back-the-release-that-reads-every-head-of-a-held-pod).

### Liveness rules

Moved to [`docs/kubernetes/liveness-rules.md`](kubernetes/liveness-rules.md#liveness-rules).

### Trust model: the provisioning token

Moved to [`docs/kubernetes/trust-model-the-provisioning-token.md`](kubernetes/trust-model-the-provisioning-token.md#trust-model-the-provisioning-token).

### The daemon's Kubernetes request rate

Moved to [`docs/kubernetes/the-daemons-kubernetes-request-rate.md`](kubernetes/the-daemons-kubernetes-request-rate.md#the-daemons-kubernetes-request-rate).

### RBAC the Go daemon needs

Moved to [`docs/kubernetes/rbac-the-go-daemon-needs.md`](kubernetes/rbac-the-go-daemon-needs.md#rbac-the-go-daemon-needs).

### Probing a configuration before the daemon boots on it

Moved to [`docs/kubernetes/probing-a-configuration-before-the-daemon-boots-on-it.md`](kubernetes/probing-a-configuration-before-the-daemon-boots-on-it.md#probing-a-configuration-before-the-daemon-boots-on-it).

## Kubernetes runtime (TypeScript daemon)

Moved to [`docs/kubernetes/kubernetes-runtime-typescript-daemon.md`](kubernetes/kubernetes-runtime-typescript-daemon.md#kubernetes-runtime-typescript-daemon).

### Configuration

Moved to [`docs/kubernetes/kubernetes-runtime-typescript-daemon.md`](kubernetes/kubernetes-runtime-typescript-daemon.md#configuration).

### Operator configuration

Moved to [`docs/kubernetes/operator-configuration.md`](kubernetes/operator-configuration.md#operator-configuration).

#### The Dispatch identity the broker can issue

Moved to [`docs/kubernetes/the-dispatch-identity-the-broker-can-issue.md`](kubernetes/the-dispatch-identity-the-broker-can-issue.md#the-dispatch-identity-the-broker-can-issue).

#### The daemon's own Dispatch credential: `dispatch_token_broker`

Moved to [`docs/kubernetes/the-daemons-own-dispatch-credential-dispatch_token_broker.md`](kubernetes/the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker).

#### The controller's own Dispatch credential: `controller_only_exchange`

Moved to [`docs/kubernetes/the-controllers-own-dispatch-credential-controller_only_exchange.md`](kubernetes/the-controllers-own-dispatch-credential-controller_only_exchange.md#the-controllers-own-dispatch-credential-controller_only_exchange).

#### Force start

`legion issue force-start <KEY>` requests a new run outside capacity.
The command invokes `dispatch force-start --issue <KEY>`, so it runs on any host whose `dispatch` command reaches Dispatch.
The caller must hold the explicit `force-start` scope.
An operator bearer or worker grant does not replace that scope.
Refused and pending requests exit nonzero.
Keep the printed request id and use the printed Dispatch recovery command when the result is pending.

Only the project's daemon decides whether the run starts.
The project must name its daemon in Dispatch.
The daemon must use `dispatch_token_broker` with its own `legion-daemon:<PROJECT>` session and `legion-status`.
Shared-token mode (`dispatch_token_file`) cannot start or publish a new Force start decision.
Force start bypasses the ceiling and measured signals only.
Pause, workflow membership, dependencies, the applicable design gate, tree lifecycle and intake holds still apply.
The operation changes no board rank, numeric classification or merge preference.
A root's architect can start to produce its design.
A member's first phase still waits for its tree's required design gate.
Force start starts any run the ceiling holds: a run that holds no admission slot and no run permit, a queued root, a released child, a member a re-admitted tree brought back and a root handed over from another tree among them.
A run that already holds a slot, or holds its run permit and continues on it, is refused `FORCE_START_ALREADY_STARTED`: it takes its slot back without one.
The first run of a re-admitted root brings back the members its re-admission left, as the ceiling's own promotion of it does.
A daemon without `dispatch_token_broker` answers `FORCE_START_UNAVAILABLE` and records no decision.

A decision committed within the request window remains valid after its deadline.
Retries and restarts return that decision without starting another run.
Publication can continue through a later project pause.
Before rollback, follow [the decision migration's guide](rollbacks/20261208121431_force_start_decisions.md).

#### The daemon's own Envoy credential: no `envoy_token_file`

Moved to [`docs/kubernetes/the-daemons-own-envoy-credential-no-envoy_token_file.md`](kubernetes/the-daemons-own-envoy-credential-no-envoy_token_file.md#the-daemons-own-envoy-credential-no-envoy_token_file).

#### Network shares

Moved to [`docs/kubernetes/network-shares.md`](kubernetes/network-shares.md#network-shares).

### Cutting over an instance from tmux to pods

Moved to [`docs/kubernetes/kubernetes-runtime-typescript-daemon.md`](kubernetes/kubernetes-runtime-typescript-daemon.md#cutting-over-an-instance-from-tmux-to-pods).

### Anatomy of a pod

Moved to [`docs/kubernetes/kubernetes-runtime-typescript-daemon.md`](kubernetes/kubernetes-runtime-typescript-daemon.md#anatomy-of-a-pod).

### The providers Secret

Moved to [`docs/kubernetes/kubernetes-runtime-typescript-daemon.md`](kubernetes/kubernetes-runtime-typescript-daemon.md#the-providers-secret).

### Contract discipline

Moved to [`docs/kubernetes/kubernetes-runtime-typescript-daemon.md`](kubernetes/kubernetes-runtime-typescript-daemon.md#contract-discipline).

### RBAC the daemon needs

Moved to [`docs/kubernetes/kubernetes-runtime-typescript-daemon.md`](kubernetes/kubernetes-runtime-typescript-daemon.md#rbac-the-daemon-needs).

## The controller

Moved to [`docs/kubernetes/the-controller.md`](kubernetes/the-controller.md#the-controller).

### Controller liveness

Moved to [`docs/kubernetes/the-controller.md`](kubernetes/the-controller.md#controller-liveness).

### Daemon-launched controller

Moved to [`docs/kubernetes/daemon-launched-controller.md`](kubernetes/daemon-launched-controller.md#daemon-launched-controller).

### Operator-launched controller

Moved to [`docs/kubernetes/operator-launched-controller.md`](kubernetes/operator-launched-controller.md#operator-launched-controller).
