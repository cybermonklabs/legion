-- 20261227174427_controller_ticks_without_cycle.up.sql — the `cycle` key of a blocked row in a
-- queued controller notice goes. record.BlockedIssue no longer has the field and the payload decodes
-- strictly (record.DecodeOutboxPayload), so a tick the earlier release queued with a cycle would fail
-- to decode on every retry, and while it waits no later tick reaches its project's controller, since
-- the tick's pending check counts it. This strips the key from every queued row, which leaves each
-- row the tick it was; a row with no cycle is untouched. A notice already published, in
-- published_controller_notices, is served back as it was kept and is not decoded, so it stays.
--
-- The way back re-arms this migration, so that the roll forward strips each cycle the earlier
-- release queued after the rollback. The earlier release reads a tick without its cycle, so nothing
-- is put back.
--
-- delete from schema_version where version = 20261227174427;
update outbox set payload = jsonb_set(payload, '{blocked}',
    (select jsonb_agg(element - 'cycle' order by place) from jsonb_array_elements(payload->'blocked') with ordinality as b(element, place)))
  where kind = 'controller_notice' and jsonb_path_exists(payload, '$.blocked[*].cycle');
