-- Separate from adding ending_activity so the scan does not hold the schema lock on claims.
-- Keep a report only for a claim that still records the same process, since a later observation
-- can overturn its end. A process that has been let go cannot report or come back.
--
-- Way back with the daemon stopped, before dropping ending_activity:
--
-- begin;
-- update claims set activity_at = (ending_activity->>'at')::timestamptz,
--     activity_background = (ending_activity->>'background')::boolean,
--     activity_background_since = (ending_activity->>'since')::timestamptz,
--     activity_kinds = ending_activity->>'kinds',
--     activity_next_reminder_at = (ending_activity->>'reminder')::timestamptz,
--     ending_activity = null
--     where activity_at is null and ending_activity->>'generation' = generation::text
--         and ending_activity->>'incarnation' = locator->>'incarnation';
-- delete from schema_version where version = 20261221070147;
-- commit;
update claims set
    ending_activity = case when locator is not null and state not in ('queued', 'suspended', 'failed', 'retired')
        then jsonb_build_object('generation', generation, 'incarnation', locator->>'incarnation',
            'at', activity_at, 'background', activity_background,
            'since', activity_background_since, 'kinds', activity_kinds, 'reminder', activity_next_reminder_at) end,
    activity_at = null,
    activity_background = false,
    activity_background_since = null,
    activity_kinds = '',
    activity_next_reminder_at = null
where activity_at is not null
    and (locator is null or state in ('queued', 'suspended', 'failed', 'retired') or death_charged
        or (process_ended_at is not null and process_ended_generation = generation
            and process_ended_incarnation = locator->>'incarnation'));
