# Rollback files

The way back of store migration `20261111225552_phase_entry` remains in [`docs/kubernetes.md`](../kubernetes.md).
Each migration recorded above it has an entry in its own file in this directory.
A migration page may link to a procedure here, in another rollback file, or in the Kubernetes guide.
It may also carry supplemental rollback instructions outside a `Rolling back …` section.
A moved `Rolling back …` or `Rolling out and rolling back …` section that is not part of a migration page belongs under [`sections/`](sections/).
Sorted by name, the migration files are in version order.

A migration name is `<14 digits>_<words>`, such as `20261202010000_example`, and a file is named for it as the guide writes the name, the migration's file name without `.up.sql`: `docs/rollbacks/<migration>.md`.

A migration entry opens with its full migration name.
Its first line says what the migration adds or changes.
The entry may run on for more lines, up to the first blank line, including what the phase entry's block does to it.

A `Rolling back …` or `Rolling out and rolling back …` section may follow an entry in any migration page or stand on a page under `sections/`.
Distinct sections can share one page when their headings have different anchors.
Different migration pages may link to one shared procedure.
Migrations from one commit do not require a shared procedure, heading, or migration page: controller publication and controller-publication recovery are distinct procedures.
An anchor is the heading in lower case, each space a hyphen, and every character but a letter, a digit, a hyphen and an underscore dropped.

Every full migration name the entry carries is that of a migration recorded above the phase entry.
A rollback section or supplemental rollback instruction may name any migration, the phase entry and the migrations below it among them.
A name inside an HTML comment counts for nothing.

Historical guide headings link to moved procedures; other inline rollback prose and general guide references remain in the guide.

A migration that adds an outbox kind inserts one row into `outbox_kinds`, `insert into outbox_kinds (kind) values ('<kind>') on conflict do nothing`, and rewrites no list of kinds.

The tests in `packages/daemon/internal/textcheck` read the guide's phase entry and these files together.

## Rollback order

The numbered list below is the one place that gives the order in which a rollback across releases runs the ways back of its migrations.
Each other page that holds a way back links here for its place, and gives no order of its own.
`TestRollbackOrderList` in `packages/daemon/internal/textcheck` checks membership, links, source marks, group structure and required order marks.
Review the linked sources for optional conditions and the base provenance of order exceptions.

### Which ways back a rollback runs

By default, a rollback runs an entry's way back when the store recorded its migration and the destination release does not hold it.
Follow each entry's linked text, including steps it gives even when the destination release holds the migration.
Run those steps at the entry's list position.
For `20261201223437_done_by_checks`, block A runs once for each project even when the destination release holds that migration.
Block B runs once after every project's block A, and only where the destination release does not hold that migration.

Where that text gives no step for the rollback, such as a migration whose header says that a rollback onto the release before it takes no step, the rollback runs nothing for the entry.

`select version from schema_version order by version desc` lists what the store recorded.
`git ls-tree -r --name-only <tag> packages/daemon/internal/store/migrations`, with `<tag>` the tag of that release, lists what that release holds.

Keep the conditions, the project scope, the transactions and the daemon stops that the linked section or page gives.
Where a linked section gives a drain or a read that needs a running daemon, finish it before the first way back of the list runs.
A way back that deletes a version row stops that daemon from starting again without its migration.
Do not start an earlier image until each way back that the rollback needs has run.

A step that undoes no migration, such as a delete of queued rows that a release writes with no migration of its own, has no entry.
Where its section gives it a place among the ways back, the entry beside that place says so.

### What an entry is

The list holds an entry for each migration whose way back a rollback across releases runs.
It holds each migration for which `migrations.WayBack(version)` returns a way back.
It also holds each migration whose way back stands in a fenced block of `docs/kubernetes.md` or of a page in this directory, or in header text that `migrations.WayBack` does not return.
A migration that the docs say carries no way back has no entry.
A way back that the docs offer as optional has an entry, with a line that opens `Optional:` and gives the condition its section states.

An entry is one numbered item that opens with the migration's name in a link to its way back.
The link goes to its rollback section where it has one, else to its page in this directory, else to its migration file.
`migrations.WayBack` returns the last paragraph of that file's header.
Where a section or a page refers to `migrations.WayBack`, run that paragraph.

An entry whose way back `migrations.WayBack` does not return carries a line that opens ``Not returned by `migrations.WayBack` ``.
It links the section or the page that holds its way back in a fenced block.
That block stands directly under one line of the form ``Way back of `<migration>`:``, which names the migration.
A block that holds the ways back of several migrations names each of them in this line, in the order the block runs them, such as ``Way back of `<first>`, `<second>` and `<third>`:``.
Where no section holds the block, the entry links its migration file instead, whose header holds `delete from schema_version where version = <its version>`.

### Groups

Where one block runs the ways back of several migrations in one transaction, their entries form a group.
A group is one numbered item that opens with `Group:` and links the block.
Under it stands one bullet for each member, in the order of the block, and the block's `Way back of` line names the members in that order.
A rollback still selects each member on its own.
A rollback selects a group member only where all three conditions hold:

- The store recorded its migration.

- The release that the rollback goes to does not hold that migration.

- The text that the member links gives a step for that rollback.

It runs the group's block only where the block's own section says that the rollback crosses every member.
Otherwise it runs the way back of each member that it selects, in the group's order, through the member's own link and under that link's conditions.
A member whose entry says that it has no way back of its own takes no step outside the group's block.

### The order

The list runs in descending version order.
A group counts as one entry with the version of its highest member.
An entry or a group that stands above an entry of higher version carries a line that opens `Out of version order:` and says why.
For a place that a migration's own header or rollback section, or a section of the guide, stated at the base of this list, that line names the text that stated it.
An entry or a group that stands above no entry of higher version carries no such line.

Where one way back reads a table or a column that another way back drops, the reader runs first.
Where that puts it above a higher version, its order mark names the prerequisite.

A new migration's entry goes at the place of its version.
Where its way back must run before the way back of a higher version, its author puts its entry there, with the line that says why.
Versions identify migration files, not the releases that carry them, so the order follows neither the dates on which releases reached `main` nor the dates of their tags.

### The list

1. [`20261207052802_status_write_ids`](20261207052802_status_write_ids.md#rolling-back-the-release-that-keeps-the-identities-of-a-next-changes-writes)

2. [`20261206053940_sign_off_wake`](20261206053940_sign_off_wake.md)
   Out of version order: at the base, its linked page ran this way back before those of `20261203182606_release_suspends_claims`, `20261203182604_pod_resume_claim`, `20261203131223_step_suspension_and_delivery_agent` and `20261207001429_production_check_of_each_merge`, since its release reached `main` after theirs.
   The base catalog entry for `20261129041016_drop_merge_holds` in **Pinning a release that drops what a running pod still uses** stated the same order.

3. [`20261203182606_release_suspends_claims`](20261203182606_release_suspends_claims.md#rolling-back-the-release-that-marks-a-releases-claims-by-their-tokens)
   Out of version order: at the base, **Rolling back the release that marks a release's claims by their tokens** on its linked page ran this way back right after `20261206053940_sign_off_wake` and before every other way back.
   The base catalog entry for `20261129041016_drop_merge_holds` in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) stated the same order.
   These claim-token releases reached `main` later despite their lower migration stamps.
   This list retains that stated exception, not a general merge-date rule.

4. [`20261203182604_pod_resume_claim`](20261203182604_pod_resume_claim.md#rolling-back-the-release-that-keys-a-pod-resume-by-its-claim)
   Out of version order: at the base, **Rolling back the release that keys a pod resume by its claim** on its linked page ran this way back right after `20261203182606_release_suspends_claims`.
   The base catalog entry for `20261129041016_drop_merge_holds` in **Pinning a release that drops what a running pod still uses** stated the same order.

5. [`20261203131223_step_suspension_and_delivery_agent`](20261203131223_step_suspension_and_delivery_agent.md#rolling-back-the-release-that-marks-a-claims-step-suspension-and-records-a-deliverys-agent)
   Out of version order: at the base, **Rolling back the release that marks a claim's step suspension and records a delivery's agent** on its linked page ran this way back right after `20261203182604_pod_resume_claim` and before `20261207001429_production_check_of_each_merge`.
   The base catalog entry for `20261129041016_drop_merge_holds` in **Pinning a release that drops what a running pod still uses** stated the same order.

6. [`20261207001429_production_check_of_each_merge`](20261207001429_production_check_of_each_merge.md#rolling-back-the-release-that-keeps-a-production-check-for-each-merge)

7. [`20261205212853_claim_launch_failure_times`](20261205212853_claim_launch_failure_times.md#rolling-back-the-release-that-holds-a-claim-to-its-failed-launches-within-the-hour)

8. [`20261205174728_release_cyber_policy_holds`](20261205174728_release_cyber_policy_holds.md)

9. [`20261205154717_claim_starting_since`](20261205154717_claim_starting_since.md)

10. [`20261204085751_cap_prompt`](20261204085751_cap_prompt.md#rolling-back-the-release-that-keeps-the-caps-prompt-for-its-agent)

11. [`20261204000500_stacked_merge_snapshots`](20261204000500_stacked_merge_snapshots.md#rolling-back-the-release-that-clears-stacked-merge-snapshots)

12. [`20261204000400_tree_run`](20261204000400_tree_run.md#rolling-back-the-release-that-reads-the-trees-run)

13. [`20261204000300_delivery_branch`](20261204000300_delivery_branch.md)

14. [`20261204000201_waited_starts`](20261204000201_waited_starts.md)

15. [`20261204000200_step_wait`](20261204000200_step_wait.md)

16. [`20261204000100_task_held`](20261204000100_task_held.md)

17. [`20261203110224_claim_session_agent`](20261203110224_claim_session_agent.md#rolling-back-the-release-that-records-the-agent-of-a-claims-session)

18. [`20261203085337_phase_step_key`](20261203085337_phase_step_key.md#rolling-back-the-release-that-keys-a-phases-row-by-its-step)

19. [`20261203030347_outbox_kinds`](20261203030347_outbox_kinds.md#rolling-back-the-release-that-keeps-the-outboxs-kinds-in-a-table)

20. [`20261203030000_merged_into_issue_base`](20261203030000_merged_into_issue_base.md#rolling-back-the-release-that-records-stacked-merges)

21. [`20261202160500_branch_refusals`](20261202160500_branch_refusals.md#rolling-back-the-release-that-ends-a-branch-row-github-refuses-for-good)

22. [`20261202072700_pull_requests_by_task`](20261202072700_pull_requests_by_task.md)

23. [`20261202072600_task_copies`](20261202072600_task_copies.md)

24. [`20261201223438_merged_new_work`](20261201223438_merged_new_work.md#rolling-back-the-release-that-adds-the-request-kind-the-merge-read-kind-and-the-never-merged-column)

25. [`20261201223437_done_by_checks`](20261201223437_done_by_checks.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass)
    At this list position, run its block A once for each project.
    Run its block B once, after block A has run for every project, and only where the release that the rollback goes to does not hold `20261201223437_done_by_checks`.
    A rollback to a release that holds it runs block A alone, as its section says.

26. [`20261201160224_outbox_awaits_pod`](20261201160224_outbox_awaits_pod.md)

27. [`20261201135504_slot_binding`](sections/rolling-back-the-release-that-binds-an-admission-slot-to-a-review-approval.md#rolling-back-the-release-that-binds-an-admission-slot-to-a-review-approval)

28. [`20261201090000_run_retro_beside_merge`](20261201090000_run_retro_beside_merge.md)

29. [`20261201072042_plan_key_names`](20261201072042_plan_key_names.md)

30. [`20261201070351_design_news_agents`](20261119203047_design_news.md#rolling-back-the-release-that-tells-a-holder-of-an-approved-new-version)

31. [`20261201022639_project_controller_publish`](20261201022639_project_controller_publish.md#deleting-the-pending-controller-publications)
    Not returned by `migrations.WayBack`: its delete of the pending publications.
    Keep the other steps of [Rolling back or recovering controller publication](20261201022639_project_controller_publish.md#roll-back-controller-publication), which stop the publishers and clear the project's binding in Dispatch.

32. [`20261129041016_drop_merge_holds`](20261129041016_drop_merge_holds.md#rolling-back-the-release-that-removes-the-project-merge-holds)
    Out of version order: at the base, the run-retros rollback paragraph in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) ran this way back after the pending-controller-publications delete and right before `20261125171320_launch_model_totals`.
    That migration must stand above `20261130141605_deployment_roles` for the reason its entry gives.

33. [`20261125171320_launch_model_totals`](20261125171320_launch_model_totals.md#rolling-back-the-release-that-counts-each-steps-models)
    Out of version order: at the base, the contract-144 rollback steps in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) ran this way back before every other block there, including `20261130141605_deployment_roles`.
    The base run-retros rollback paragraph in that section ran it right before `20261126164240_run_retros`.

34. [`20261126164240_run_retros`](20261126164240_run_retros.md#rolling-back-the-release-that-runs-a-closed-issues-retro-after-its-close)
    Out of version order: at the base, the run-retros rollback paragraph in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) ran this way back right after `20261125171320_launch_model_totals` and right before `20261127193428_claim_left`.

35. [`20261127193428_claim_left`](20261127193428_claim_left.md#rolling-back-the-release-that-releases-a-left-sessions-claim)
    Out of version order: at the base, the run-retros rollback paragraph in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) ran this way back right after `20261126164240_run_retros`, with `20261125163328_message_wake_pacing` and the saved-workspace group after it.

36. [`20261130141611_observed_step_role`](20261130141611_observed_step_role.md)

37. [`20261130141605_deployment_roles`](../../packages/daemon/internal/store/migrations/20261130141605_deployment_roles.up.sql)
    Not returned by `migrations.WayBack`: the `psql` block of its header, whose last line closes the shell heredoc.
    [Rolling back the release whose deployment defines roles](20261130141605_deployment_roles.md#rolling-back-the-release-whose-deployment-defines-roles) says which issues and rows to clear before it runs.

38. [`20261130114611_claim_start_work`](20261130114611_claim_start_work.md)

39. [`20261130100000_stacked_check_waits`](20261130100000_stacked_check_waits.md)

40. [`20261127171352_production_check_look_id`](20261127171352_production_check_look_id.md#rolling-back-the-release-whose-look-report-gives-its-look-id)
    Out of version order: at the base, the steps of daemon API contract entry `20261125181104` in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) ran the kept-look reset first.
    At the base, **Rolling back the release whose look report gives its look id**, linked here, placed this way back before that reset.
    Whenever the rollback crosses [the release whose check report names its check](sections/rolling-back-the-release-whose-check-report-names-its-check.md#rolling-back-the-release-whose-check-report-names-its-check), run its kept-look reset at this list position.
    If this way back is selected, run the reset right after it.
    Otherwise, the reset still runs here, even if the look-id migration was never recorded.
    Keep the reset's per-project scope and stopped-daemon requirement.

41. [`20261125163328_message_wake_pacing`](20261125163328_message_wake_pacing.md)
    Out of version order: at the base, the steps of daemon API contract entry `20261125181104` in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) ran this way back first.
    The base pod-replacements rollback paragraph in that section placed it before that release's two migrations.
    Where the rollback crosses the release of `20261120210000_issue_release_committed`, run that release's strip of `wakeDetail`, [Rolling back idle release](20261120210000_issue_release_committed.md#rolling-back-idle-release), right before this way back.

42. [`20261120055717_dispatch_issue_value_sequences`](20261120055717_dispatch_issue_value_sequences.md#rolling-back-the-release-that-fences-each-value-of-the-copy-of-dispatchs-issues)
    Out of version order: at the base, the contract-144 and contract-87 rollback steps in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) ran this statement before the four statements of `20261119203047_design_news`.

43. [`20261120042902_claim_agent_resume_generation`](20261120042902_claim_agent_resume_generation.md)
    Out of version order: at the base, the contract-144 and contract-87 rollback steps in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) ran this way back before the four statements of `20261119203047_design_news`.

44. [`20261120012547_set_back_observed_seq`](20261120012547_set_back_observed_seq.md#rolling-back-the-release-that-lets-the-owning-architects-status-stand)
    Out of version order: at the base, the contract-144 and contract-87 rollback steps in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) ran this statement before the four statements of `20261119203047_design_news`.

45. [`20261119203047_design_news`](20261119203047_design_news.md#rolling-back-the-release-that-tells-a-holder-of-an-approved-new-version)
    Not returned by `migrations.WayBack`: the four statements of its section.
    Out of version order: at the base, the steps of daemon API contract entry `20261125181104` in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) ran these four statements before that release's own statements, the next three entries.

46. [`20261118073048_phase_entry_awaiting`](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)
    Not returned by `migrations.WayBack`: the block of the steps of daemon API contract entry `20261125181104`.
    Run that section's update of the controller's relays of design decisions with it, which undoes no migration.
    Out of version order: at the base, the steps of daemon API contract entry `20261125181104` in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) ran that release's statements after `20261119203047_design_news`.
    Those base steps placed the saved-workspace group and `20261126110259_merge_holds_changed` after that release's statements.

47. [`20261112215432_delivery_resume`](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)
    Not returned by `migrations.WayBack`: the update of `parked_decisions` in the steps of daemon API contract entry `20261125181104`.
    Out of version order: at the base, the steps of daemon API contract entry `20261125181104` in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) included this update among that release's own statements, before the saved-workspace group and `20261126110259_merge_holds_changed`.

48. [`20261122212816_readmitted_approval_artifact`](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)
    Not returned by `migrations.WayBack`: the update of `readmitted_approvals` in the steps of daemon API contract entry `20261125181104`.
    Out of version order: at the base, the steps of daemon API contract entry `20261125181104` in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) included this update among that release's own statements, before the saved-workspace group and `20261126110259_merge_holds_changed`.
    For a rollback below contract 217, run [the controller-memory-guard cleanup](sections/rolling-back-below-the-release-that-guards-the-controllers-pods-memory.md#rolling-back-below-the-release-that-guards-the-controllers-pods-memory) after this release's whole set of statements.
    That set includes `20261118073048_phase_entry_awaiting`, its controller-relay update, `20261112215432_delivery_resume` and this update of `readmitted_approvals`.
    First finish the four-read drain of contract entry `20261125181104`, leaving its daemon stopped.
    Then run that whole set before removing `controller_pod` from `legion.yaml` and deleting unsent `memory-guard-kill` notices.
    The drain's loop can restart the daemon and queue those notices again.
    Complete the cleanup before pinning the earlier image.
    This cleanup undoes no migration and has no entry of its own.

49. Group: [the saved-workspace block](20261123050533_idle_release_keeps_no_workspace.md#rolling-back-the-release-that-keeps-no-saved-workspace)
    Its section runs the block where the rollback crosses all four members, in one transaction.
    Otherwise run the header way back of each selected member, in this order.
    Finish the section's drain and its copies of saved work first, while a daemon still runs.

    - [`20261129151407_pod_replacement_pause_hold`](../../packages/daemon/internal/store/migrations/20261129151407_pod_replacement_pause_hold.up.sql)

    - [`20261125023100_pod_replacements`](../../packages/daemon/internal/store/migrations/20261125023100_pod_replacements.up.sql)

    - [`20261125023041_idle_release_declines_told_pod`](../../packages/daemon/internal/store/migrations/20261125023041_idle_release_declines_told_pod.up.sql)

    - [`20261123050533_idle_release_keeps_no_workspace`](../../packages/daemon/internal/store/migrations/20261123050533_idle_release_keeps_no_workspace.up.sql)

50. [`20261129140936_pull_request_conflict_notice`](20261129140936_pull_request_conflict_notice.md)

51. [`20261128211638_step_owner_told`](20261128211638_step_owner_told.md#rolling-back-below-the-release-whose-owner-does-a-step)
    Run its section's statement for each project that rolls back.
    Run the way back of its header only where every daemon of the database rolls back.

52. [`20261128145833_plan_step_agent`](20261128145833_plan_step_agent.md)

53. [`20261127204213_design_gate_verdict`](20261127204213_design_gate_verdict.md#rolling-back-the-release-whose-design-gate-follows-dispatchs-approval-verdict)

54. [`20261126110259_merge_holds_changed`](20261115060739_claim_suspended_by_controller.md#rolling-back-the-release-whose-controller-acts-on-agents-and-whose-daemon-tells-a-held-role-of-a-merge-hold)
    Not returned by `migrations.WayBack`: its section's delete of the `merge_holds_changed` rows and the `merge-holds-changed` notices.
    Run that section's delete of the `provider-errors` notices with it, which undoes no migration.

55. [`20261125223008_claim_held_for`](20261125223008_claim_held_for.md#rolling-back-the-release-that-records-why-a-claim-is-held)
    Not returned by `migrations.WayBack`: the strip of `decided` from queued supervise starts in its section.
    Its column and version row stay in place.

56. [`20261115060739_claim_suspended_by_controller`](20261115060739_claim_suspended_by_controller.md#rolling-back-the-release-whose-controller-acts-on-agents-and-whose-daemon-tells-a-held-role-of-a-merge-hold)
    Not returned by `migrations.WayBack`: its section's move of each suspension that the controller holds to the operator.
    Out of version order: at the base, the steps of daemon API contract entry `20261125181104` in [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) placed #4065's statements after that release's own statements and before `20261123224717_members_owed`.

57. [`20261125000600_production_check_failed_looks`](20261125000600_production_check_failed_looks.md)

58. [`20261124033010_plan_earlier_givers`](20261124033010_plan_earlier_givers.md)

59. [`20261117064152_step_starts_roll_forward`](20261117000528_outbox_kinds_with_the_step_record.md#rolling-back-the-release-that-records-each-step)
    Out of version order: at the base, [Rolling back the release that records each step](20261117000528_outbox_kinds_with_the_step_record.md#rolling-back-the-release-that-records-each-step) runs this block "before the block of any older release below".
    The issue-plans group holds the block of the older `20261117034837_issue_plans`.

60. [`20261114232555_awaiting_children`](20261114064234_design_gate_basis.md#rolling-back-the-release-that-holds-a-parents-start-while-a-child-of-it-is-open)
    Not returned by `migrations.WayBack`: the blocks of its section, each under the condition that the section gives, but for the delete of the `pending_basis_seed` and `reparent_seed` rows, which belongs to `20261122154643_outbox_kinds_with_the_basis_seeds`.
    Out of version order: at the base, the move out of `awaiting_children` in [Rolling back the release that holds a parent's start while a child of it is open](20261114064234_design_gate_basis.md#rolling-back-the-release-that-holds-a-parents-start-while-a-child-of-it-is-open) reads `plan_tasks` and `plan_steps`, which the next group's block drops.

61. Group: [the issue-plans block](20261117034837_issue_plans.md#rolling-back-the-release-whose-owners-plan-picks-the-steps)
    The block is the way back of `20261117034837_issue_plans`, and it also deletes the version row of `20261124022547_plan_tasks_parent_ref`, whose column goes with `plan_tasks`.
    Run it once for each project, as its section says.

    - [`20261117034837_issue_plans`](../../packages/daemon/internal/store/migrations/20261117034837_issue_plans.up.sql)

    - [`20261124022547_plan_tasks_parent_ref`](20261117034837_issue_plans.md#rolling-back-the-release-whose-owners-plan-picks-the-steps)
      Not returned by `migrations.WayBack`: the group's block deletes its version row.
      It has no way back of its own, so a rollback that keeps `20261117034837_issue_plans` takes no step for it.

62. [`20261123224717_members_owed`](20261123224717_members_owed.md)

63. [`20261122154643_outbox_kinds_with_the_basis_seeds`](20261114064234_design_gate_basis.md#rolling-back-the-release-that-holds-a-parents-start-while-a-child-of-it-is-open)
    Not returned by `migrations.WayBack`: the delete of the `pending_basis_seed` and `reparent_seed` rows in the first block of its section.
    The other statements of that block belong to `20261114232555_awaiting_children`.

64. [`20261121170714_dispatch_issue_applied_seq`](20261121170714_dispatch_issue_applied_seq.md)

65. [`20261121103000_slots_reading_times`](20261121103000_slots_reading_times.md#rolling-back-the-release-that-reads-the-slots)

66. [`20261120144241_intake_failures`](20261120144241_intake_failures.md#rolling-back-the-release-that-gives-up-on-intake-messages)

67. [`20261119232419_pod_backstop_armed_at`](../../packages/daemon/internal/store/migrations/20261119232419_pod_backstop_armed_at.up.sql)
    Not returned by `migrations.WayBack`: the two optional statements given inline in its header.
    Optional: a rollback needs no statement for it, and its header gives the drop of its column by hand, with the daemon stopped.

68. [`20261119003157_conflict_reads_and_merge_forward`](20261119003157_conflict_reads_and_merge_forward.md#rolling-back-the-release-that-merges-a-conflicting-head-forward-in-its-phase)
    Not returned by `migrations.WayBack`: the first block of its section.

69. [`20261117112334_pull_request_statuses`](../../packages/daemon/internal/store/migrations/20261117112334_pull_request_statuses.up.sql)
    Not returned by `migrations.WayBack`: the transaction of its header, which is not the header's last paragraph.

70. [`20261117023932_outbox_kinds_with_the_plan_record`](20261117023932_outbox_kinds_with_the_plan_record.md#rolling-back-the-release-that-rates-each-plan)

71. [`20261116234034_phase_reviewed_head`](../../packages/daemon/internal/store/migrations/20261116234034_phase_reviewed_head.up.sql)
    Not returned by `migrations.WayBack`: the way back of its header, which [Rolling back the release that keeps the commit a reviewer last read](20261116234034_phase_reviewed_head.md#rolling-back-the-release-that-keeps-the-commit-a-reviewer-last-read) runs.

72. [`20261116165926_role_holders_publish`](20261116165926_role_holders_publish.md#rolling-back-the-release-that-publishes-each-issues-role-sessions-to-dispatch)
    Not returned by `migrations.WayBack`: the block of its section.
    Optional: a row of its kind can stay through a rollback, and to leave no row behind, run the block with the daemon stopped, before the earlier image is pinned.

73. [`20261115194357_project_pause`](20261115194357_project_pause.md#rolling-back-the-project-pause)

74. Group: [the contract 146 block](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)
    The four migrations came in one commit, so a rollback crosses all of them or none, and runs the block once.

    - [`20261114061900_phase_entry_verbatim`](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)
      Not returned by `migrations.WayBack`: the group's block.

    - [`20261114020537_claim_entry_handshake`](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)
      Not returned by `migrations.WayBack`: the group's block.

    - [`20261113182000_architect_entry_upgrade`](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)
      Not returned by `migrations.WayBack`: the group's block.

    - [`20261113181500_architect_stalled_notices`](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)
      Not returned by `migrations.WayBack`: the group's block.

75. [`20261114031356_merge_queue_removal`](20261114031356_merge_queue_removal.md#rolling-back-the-release-that-tells-the-merger-of-a-merge-queue-removal)
    Not returned by `migrations.WayBack`: the block of its section.

76. [`20261113110610_drop_claim_update_answer_marks`](20261113082214_outbox_kinds_with_the_update_ask.md#rolling-back-the-release-whose-update-round-ends-at-its-bound)
    Not returned by `migrations.WayBack`: the block of its section.

77. [`20261113082214_outbox_kinds_with_the_update_ask`](20261113082214_outbox_kinds_with_the_update_ask.md#rolling-back-the-release-whose-update-round-ends-at-its-bound)
    Not returned by `migrations.WayBack`: the block's `delete from outbox where kind = 'update_ask';`.

78. [`20261111225552_phase_entry`](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)
    Not returned by `migrations.WayBack`: the eleven statements of the rollback to contract 87.

79. [`20261111090000_volume_trim_notices`](sections/rolling-back-below-the-release-that-trims-an-issue-pods-volume.md#rolling-back-below-the-release-that-trims-an-issue-pods-volume)
    Not returned by `migrations.WayBack`: the `with dropped as (…)` statement that deletes queued `volume-near-full` notices and their `pod_volume_notices` rows.

80. [`20261111041503_tree_stalled_told_at`](sections/rolling-back-the-release-that-frees-the-slot-past-review.md#rolling-back-the-release-that-frees-the-slot-past-review)
    Not returned by `migrations.WayBack`: the delete of queued `tree-stalled` controller notices in its section.

81. [`20261111001612_issue_release_kind`](20261120210000_issue_release_committed.md#rolling-back-idle-release)
    Not returned by `migrations.WayBack`: the section's `delete from issue_releases where kind = 'unowned';`.
    Finish the section's drain of releases in flight while the daemon still runs.

82. [`20261109060737_drop_awaiting_slot_notice`](sections/rolling-back-the-release-that-keeps-a-slot-to-the-merge.md#rolling-back-the-release-that-keeps-a-slot-to-the-merge)
    Not returned by `migrations.WayBack`: the first block of its section, for a rollback to a release from `legion-v19.45.0` on.

83. [`20261108055000_awaiting_slot_notice`](sections/rolling-back-the-release-whose-cap-counts-issues.md#rolling-back-the-release-whose-cap-counts-issues)
    Not returned by `migrations.WayBack`: the delete of queued `waiting-for-slot` notices in the section's outbox block.

84. [`20261103183833_issue_slots`](sections/rolling-back-the-release-whose-cap-counts-issues.md#rolling-back-the-release-whose-cap-counts-issues)
    Not returned by `migrations.WayBack`: the two blocks of its section, which it runs with a restore of a dump or without one.

85. [`20261101201850_claim_suspended_by_released`](20261120210000_issue_release_committed.md#rolling-back-idle-release)
    Not returned by `migrations.WayBack`: the update of `claims.suspended_by` from `released` to `daemon` in its section.
    Its version row stays in place because the widened check needs no reversal or reapplication, as the section says.

86. [`20261101144900_handoff_records`](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)
    Not returned by `migrations.WayBack`: the block of the rollback to contract 44.

87. [`0054_issue_pod_roles_container`](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)
    Not returned by `migrations.WayBack`: the locator block of the rollback of the release that adds it.

88. [`0032_controller_claim`](sections/rolling-back-the-release-that-adds-the-controller-claim.md#rolling-back-the-release-that-adds-the-controller-claim)
    Not returned by `migrations.WayBack`: the delete of the retired controller claim by token in its section.
    Keep the required boot, stopped-daemon condition and row checks of **Rolling back the image** in [Daemon-launched controller](../kubernetes.md#daemon-launched-controller).
