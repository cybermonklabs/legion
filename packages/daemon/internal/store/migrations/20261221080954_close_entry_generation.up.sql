-- Waiting issues must have an entry in their own generation before a check read can count.
-- Stamp entries missing from that generation and keep the rest of the stored wait.
-- The previous release can still read entered and ignores enteredGeneration.
--
-- Run the way back with every daemon sharing the database stopped, in recorded migration order.
-- It removes the generation stamp but keeps the time for the previous release. Roll-forward
-- stamps each waiting issue again so earlier reads do not count.
--
-- begin;
-- update issues set close_wait = close_wait - 'enteredGeneration' where close_wait ? 'enteredGeneration';
-- delete from schema_version where version = 20261221080954;
-- commit;
update issues
set close_wait = (case when jsonb_typeof(close_wait) = 'object' then close_wait else '{}'::jsonb end)
  || jsonb_build_object('entered', now(), 'enteredGeneration', generation)
where (phase = 'verifying' or (next_change is not null and next_change = generation))
  and (close_wait is null
    or coalesce(close_wait->>'entered', '') in ('', '0001-01-01T00:00:00Z')
    or coalesce(close_wait->>'enteredGeneration', '0') <> generation::text);
