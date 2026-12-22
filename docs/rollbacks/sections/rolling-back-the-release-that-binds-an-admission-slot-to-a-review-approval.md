# Rolling back the release that binds an admission slot to a review approval

Migration `20261201135504_slot_binding.up.sql` adds nullable columns on `issues` for the effective approval that keeps a slot in `accepting`, `retro` or `merging`.
An issue already past review at upgrade receives no binding.
An earlier daemon gives the slot back in those phases, so a queued start marked `needsSlot` in one of them cannot run under that daemon.

Stop the daemon of the project that rolls back before re-pinning the earlier image.
Run the last paragraph of the migration's header in its place among [the ways back of the rollback](../../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), replacing `<PROJECT>` with the project's key (`project` in `legion.yaml`).
It unmarks every such start of the project, leased or not: the stopped daemon finishes no lease it holds, and a start left marked would never run under the earlier daemon.

The rollback keeps each row's identity and retry state, leaves the columns and migration version in place, and changes no other project's rows.
A roll forward sees no binding left by work the earlier daemon could have changed.
