-- Run in a read-only transaction on the project's database. The caller must independently
-- verify generation 2 applied this exact broker message; processed_events has no lane identity.
with supplied as (
    select current_setting('legion.discard_project', true) as project,
           current_setting('legion.discard_stream_id', true) as stream_id,
           current_setting('legion.discard_stream_seq', true)::bigint as stream_seq,
           current_setting('legion.discard_stored_at', true) as stored_at,
           nullif(current_setting('legion.discard_applied_event_id', true), '') as event_id
), open_give_ups as (
    select failure.id, failure.wake_record_generation, failure.event_source, failure.event_id,
           count(*) over () as matching_count
    from public.intake_failures as failure
    join supplied on failure.project = supplied.project
        and failure.consumer = 'legion-go-' || supplied.project || '-wake-project'
        and failure.wake_stream_id = nullif(supplied.stream_id, '')
        and failure.stream_seq = supplied.stream_seq
        -- PostgreSQL rounds timestamps on input; the failure writer truncates to microseconds.
        and failure.stored_at = case
            when supplied.stored_at ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}([.][0-9]{1,9})?Z$'
            then regexp_replace(supplied.stored_at, '([.][0-9]{6})[0-9]+Z$', '\1Z')::timestamptz
        end
    where failure.given_up_at is not null and failure.closed_at is null
)
select candidate.id
from open_give_ups as candidate
join supplied on supplied.event_id = candidate.event_id
join public.processed_events as applied
    on applied.source = candidate.event_source and applied.event_id = candidate.event_id
where candidate.matching_count = 1 and candidate.wake_record_generation = 1;
