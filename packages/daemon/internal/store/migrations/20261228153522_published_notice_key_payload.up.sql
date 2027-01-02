-- 20261228153522_published_notice_key_payload.up.sql — a published notice key keeps the closed-child
-- check notice it was published for, so an exception that follows its publish re-holds it (INFRA-3570).
--
-- The outbox keeps the key of each architect's notice before each publish attempt in processed_events
-- (source outbox-notice-published, store.KeepPublishedNoticeKey), for 7 days from the latest attempt
-- (store.PublishedNoticeKeyRetention), and takes a listener's report of a failed forward as its own
-- only while it keeps that key. A closed-child check notice publishes its plain notice alone
-- (record.ClosedChildCheckNotice), and its
-- row is gone once published, so the proof its re-held copy needs, its verified close, result, parent,
-- parent task and tree, was nowhere when the report came. Its key's row now keeps it in payload: the
-- issue and the outbox payload of the notice as the composition offered it (store.KeepPublishedNotice).
-- The key and its notice are one row, so they are pruned together and live as long as each other.
-- payload is null for every other key and every other source, which the check holds for new rows; it
-- is not validated, since every row already there is null and a validation reads them all.
--
-- Adding a nullable column with no default and a check that is not validated reads no row, but each
-- takes processed_events' ACCESS EXCLUSIVE lock until the migration commits, and every fact a daemon
-- of the database applies writes processed_events. So the lock is taken in tries, as
-- 20261222035058_tree_fence takes its triggers' locks: lock_timeout ends any one lock wait at 500 ms,
-- the try rolls back to its savepoint and lets the table go, and the next try starts after a pause that
-- doubles from 100 ms to at most 2 s, never past 15 s from the first try. A lock timeout at or after
-- 15 s fails the migration with SQLSTATE 55P03, and the boot returns its error, which the daemon's
-- restart retries. A writer of processed_events waits behind the migration for at most one try's
-- 500 ms lock wait.
--
-- The release before names no payload in any statement, so it reads and writes processed_events alike
-- with the column there or gone, and it reads an original closed-child check notice row as this
-- release does. It cannot take two things: a re-held copy, a closed-child check notice that names the
-- row it copies (resend_of), which its outbox refuses to decode; and the exception of a closed-child
-- notice's publish, which it refuses and this release re-holds from the proof the key keeps. A proof
-- is kept again at each publish attempt and expires 72 hours after the last one. A copy lapses 72
-- hours after the exception that queued it, timed by its mark (source envoy-exception, event
-- legion-outbox:<row>#<count it copies from>, never deleted), and this release drops a lapsed copy
-- unpublished at its next attempt (daemon's closedChildCopyLapsed). So the way back refuses, before it
-- changes anything, with SQLSTATE LGW01 while a proof was kept within 72 hours, and with LGW02 while
-- a copy queued within 72 hours waits. With every daemon of the database stopped nothing keeps a proof
-- or queues a copy, so both refusals end at most 72 hours after the stop, whether or not a copy could
-- ever be delivered. Then it deletes the lapsed copies, which this release would drop, and drops the
-- check, the column and the version. Run it with every daemon sharing the database stopped. A
-- repeated way back is safe.
--
-- begin;
-- lock table processed_events in access exclusive mode;
-- lock table outbox in exclusive mode;
-- do $way_back$
-- begin
--   if exists (select 1 from information_schema.columns where table_schema = current_schema()
--       and table_name = 'processed_events' and column_name = 'payload') then
--     if exists (select 1 from processed_events where source = 'outbox-notice-published'
--         and payload is not null and processed_at >= now() - interval '72 hours') then
--       raise exception using errcode = 'LGW01', message = 'a closed-child check notice published within 72 hours keeps its proof for a re-hold the release before cannot make: run this way back again 72 hours after the last publish';
--     end if;
--   end if;
--   if exists (select 1 from outbox o where o.kind = 'notice' and o.payload ? 'closed_child'
--       and coalesce((o.payload->>'resend_of')::bigint, 0) > 0
--       and exists (select 1 from processed_events m where m.source = 'envoy-exception'
--         and m.event_id = 'legion-outbox:' || (o.payload->>'resend_of') || '#' || (coalesce((o.payload->>'resends')::int, 0) - 1)
--         and m.processed_at >= now() - interval '72 hours')) then
--     raise exception using errcode = 'LGW02', message = 'a re-held copy of a closed-child check notice queued within 72 hours waits, and the release before refuses to read it: run this way back again once it is published, dropped or 72 hours old';
--   end if;
-- end $way_back$;
-- delete from outbox where kind = 'notice' and payload ? 'closed_child' and coalesce((payload->>'resend_of')::bigint, 0) > 0;
-- alter table processed_events drop constraint if exists processed_events_payload_of_published_key;
-- alter table processed_events drop column if exists payload;
-- delete from schema_version where version = 20261228153522;
-- commit;
set local lock_timeout = '500ms';

do $payload$
declare
  started constant timestamptz := clock_timestamp();
  budget constant interval := interval '15 seconds';
  pause double precision := 0.1;
begin
  loop
    begin
      alter table processed_events add column payload jsonb;
      alter table processed_events add constraint processed_events_payload_of_published_key
        check (payload is null or (source = 'outbox-notice-published' and jsonb_typeof(payload) = 'object')) not valid;
      return;
    exception when lock_not_available then
      if clock_timestamp() - started >= budget then
        raise;
      end if;
      perform pg_sleep(least(pause, extract(epoch from budget - (clock_timestamp() - started))));
      pause := least(pause * 2, 2);
    end;
  end loop;
end $payload$;
