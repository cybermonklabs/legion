-- Remove the experiment and variant from queued step records and kept starts of <PROJECT>.
-- Replace <PROJECT> with the project key, with its daemon stopped.
-- Operator instructions: docs/rollbacks/sections/rolling-back-the-release-that-names-the-variant-on-each-step-record.md.
-- step_variant_way_back_test.go runs this artifact over a store.

-- The experiment and the variant of the step records one project still has queued.
update outbox set payload = payload - 'experiment' - 'variant'
where kind = 'step_record' and (payload ? 'experiment' or payload ? 'variant')
  and split_part(issue, '-', 1) = '<PROJECT>';
-- The experiment and the variant of the starts one project keeps.
update step_starts set record = record - 'experiment' - 'variant'
where (record ? 'experiment' or record ? 'variant')
  and split_part(issue, '-', 1) = '<PROJECT>';
