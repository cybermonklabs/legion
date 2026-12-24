-- 20261201135504_slot_binding.up.sql — records which review approval keeps an issue's slot.
-- Existing issues have no binding; the daemon never infers an approval from a phase or start.
--
-- Before pinning the earlier release, stop the project's daemon and replace <PROJECT> with
-- its project key. The earlier release releases slots in accepting, retro and merging, so a
-- queued start that waits for a slot in any of those phases would never run. Only remove that
-- mark, from every such row of the project, leased or not: the stopped daemon holds no lease it
-- will finish, and a row left marked would never run under the earlier release (the precedent is
-- 20261110233602_past_review_starts_unmarked). Preserve the row's identity, retry state and every
-- other payload field. Clear this project's bindings so a roll forward cannot reuse an approval
-- the earlier writer made stale. Leave the columns and the migration version in place for the
-- other projects and roll forward.
--
-- begin;
-- update outbox set payload = payload - 'needsSlot'
-- where kind = 'supervise' and payload->>'op' = 'start' and payload->>'needsSlot' = 'true'
--   and payload->>'phase' in ('accepting', 'retro', 'merging') and split_part(issue, '-', 1) = '<PROJECT>';
-- update issues set slot_binding_tree = null, slot_binding_generation = null, slot_binding_task = null,
--   slot_binding_pr = null, slot_binding_entry = null, slot_binding_head = null, slot_binding_at = null,
--   slot_binding_owed = null where project = '<PROJECT>' and slot_binding_tree is not null;
-- commit;
alter table issues
  add column slot_binding_tree text,
  add column slot_binding_generation bigint check (slot_binding_generation >= 0),
  add column slot_binding_task text,
  add column slot_binding_pr integer,
  add column slot_binding_entry bigint,
  add column slot_binding_head text,
  add column slot_binding_at timestamptz,
  add column slot_binding_owed boolean,
  add constraint issues_slot_binding_shape check (num_nonnulls(slot_binding_tree, slot_binding_generation,
    slot_binding_task, slot_binding_pr, slot_binding_entry, slot_binding_head, slot_binding_at,
    slot_binding_owed) in (0, 8));
