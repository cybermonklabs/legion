-- Waiting issues must have an entry in their own generation before a check read can count.
-- Stamp entries missing from that generation and keep the rest of the stored wait.
-- The previous release can still read entered and ignores enteredGeneration.
--
-- Run the way back with every daemon sharing the database stopped, in recorded migration order.
-- It removes the generation stamp but keeps the time of an existing wait for the previous
-- release. Mark a wait created from SQL NULL so the way back can distinguish it from a wait
-- that already held only an entry. Roll-forward stamps each waiting issue again so earlier
-- reads do not count.
--
-- begin;
-- update issues
-- set close_wait = case
--     when close_wait - array['entered', 'enteredGeneration'] = '{"enteredFromNull": true}'::jsonb then null
--     else close_wait - 'enteredGeneration' - 'enteredFromNull'
--   end
-- where close_wait ?| array['enteredGeneration', 'enteredFromNull'];
-- delete from schema_version where version = 20261221213719;
-- commit;
update issues
set close_wait = coalesce(close_wait, '{"enteredFromNull": true}'::jsonb)
  || jsonb_build_object('entered', now(), 'enteredGeneration', generation)
where (phase = 'verifying' or (next_change is not null and next_change = generation))
  and (close_wait is null
    or coalesce(close_wait->>'entered', '') in ('', '0001-01-01T00:00:00Z')
    or coalesce(close_wait->>'enteredGeneration', '0') <> generation::text);
