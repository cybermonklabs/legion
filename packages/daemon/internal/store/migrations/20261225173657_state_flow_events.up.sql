-- 20261225173657_state_flow_events.up.sql — the state lane's fourth kind, state_flow: the flow
-- decisions one admission pass wrote, in rows of their own beside the admission block of the same
-- transaction (dispatch://INFRA-5899).
--
-- The pass queues its admission block as one state_admission row, exactly as it did before, and
-- the entries it wrote in state_flow rows, each within the bound one state message takes. A row
-- that carries the block alone is publishable whenever the block is: an entry beside a block near
-- the transport's limit made the row too large, the listener refused it and the outbox dropped it,
-- so neither the block nor the entry reached Dispatch.
--
-- Two places in the schema name the state kinds, and both must name this one:
--
-- * the commit trigger outbox_state_sequence (20261126163320_state_events), which gives a state
--   row its sequence, its time and its transaction when the transaction that wrote it commits. A
--   row of a kind the trigger does not name takes no sequence, and the lane publishes no row
--   without one.
-- * legion_tree_fence (20261222035058_tree_fence), which lets a state row through a transaction
--   held to a tree. A state row names the project in outbox.issue rather than an issue, so the
--   fence reads no tree for it and would refuse the write.
--
-- No list of the outbox's kinds is left to change: outbox_kind_check went at 20261203030347 and
-- outbox_kinds with its foreign key at 20261207062440, so a kind is its Go constant alone
-- (record.OutboxKind).
--
-- The migration rewrites no row and every row the outbox holds stays. The trigger and the
-- function are each one statement, so each is made again whole.
--
-- The way back puts both back as they stood, naming the three kinds. It first deletes the
-- state_flow rows the outbox still holds: a release before this one knows no such kind, so its
-- outbox would never run them, and its reader of the row (record.DecodeOutboxPayload) refuses a
-- kind it does not know. Those entries then reach Dispatch at the next whole read of the project,
-- as every unpublished state event does. Run it with every project's daemon on that database
-- stopped, in a rollback to a release that does not hold this migration, through
-- PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
-- (docs/rollbacks/20261225173657_state_flow_events.md). Each statement runs again with no error.
--
-- begin;
-- delete from outbox where kind = 'state_flow';
-- drop trigger outbox_state_sequence on outbox;
-- create constraint trigger outbox_state_sequence
--   after insert on outbox
--   deferrable initially deferred
--   for each row when (new.kind in ('state_change', 'state_admission', 'state_boot'))
--   execute function outbox_state_sequence();
-- create or replace function legion_tree_fence() returns trigger language plpgsql as $$
-- declare
--   fence text := current_setting('legion.fence', true);
--   held text[];
--   rec jsonb;
--   tree text;
-- begin
--   if fence is null or fence = '' then
--     return null;
--   end if;
--   if tg_op = 'TRUNCATE' then
--     raise exception using errcode = 'LGT01',
--       message = format('legion tree fence: TRUNCATE on %s requires the exclusive barrier', tg_table_name);
--   end if;
--   held := string_to_array(substr(fence, length('trees:') + 1), ',');
--   foreach rec in array case tg_op when 'INSERT' then array[to_jsonb(new)] when 'DELETE' then array[to_jsonb(old)]
--                               else array[to_jsonb(old), to_jsonb(new)] end loop
--     if tg_table_name = 'outbox' and rec->>'kind' in ('state_change', 'state_admission', 'state_boot') then
--       continue;
--     end if;
--     tree := case tg_argv[0]
--       when 'tree' then rec->>tg_argv[1]
--       when 'issue' then (select i.tree from issues i where i.key = rec->>tg_argv[1])
--       when 'claim' then (select c.tree from claims c where c.token = rec->>tg_argv[1])
--       when 'pull_request' then (select i.tree from pull_requests p join issues i on i.key = p.issue
--         where lower(p.repo) = lower(rec->>tg_argv[1]) and p.number = (rec->>tg_argv[2])::int)
--     end;
--     if tree is null and tg_op = 'DELETE' and tg_argv[0] in ('issue', 'claim', 'pull_request')
--         and legion_fence_cascades(tg_relid, tg_argv[0], tg_argv[1:tg_nargs - 1]) then
--       continue;
--     end if;
--     if tree is null or not (tree = any(held)) then
--       raise exception using errcode = 'LGT01', message = format('legion tree fence: %s on %s writes tree %s outside %s',
--         tg_op, tg_table_name, coalesce(tree, '(none)'), fence);
--     end if;
--   end loop;
--   return null;
-- end $$;
-- delete from schema_version where version = 20261225173657;
-- commit;
drop trigger outbox_state_sequence on outbox;

create constraint trigger outbox_state_sequence
  after insert on outbox
  deferrable initially deferred
  for each row when (new.kind in ('state_change', 'state_admission', 'state_flow', 'state_boot'))
  execute function outbox_state_sequence();

create or replace function legion_tree_fence() returns trigger language plpgsql as $$
declare
  fence text := current_setting('legion.fence', true);
  held text[];
  rec jsonb;
  tree text;
begin
  if fence is null or fence = '' then
    return null;
  end if;
  if tg_op = 'TRUNCATE' then
    raise exception using errcode = 'LGT01',
      message = format('legion tree fence: TRUNCATE on %s requires the exclusive barrier', tg_table_name);
  end if;
  held := string_to_array(substr(fence, length('trees:') + 1), ',');
  foreach rec in array case tg_op when 'INSERT' then array[to_jsonb(new)] when 'DELETE' then array[to_jsonb(old)]
                              else array[to_jsonb(old), to_jsonb(new)] end loop
    if tg_table_name = 'outbox' and rec->>'kind' in ('state_change', 'state_admission', 'state_flow', 'state_boot') then
      continue;
    end if;
    tree := case tg_argv[0]
      when 'tree' then rec->>tg_argv[1]
      when 'issue' then (select i.tree from issues i where i.key = rec->>tg_argv[1])
      when 'claim' then (select c.tree from claims c where c.token = rec->>tg_argv[1])
      when 'pull_request' then (select i.tree from pull_requests p join issues i on i.key = p.issue
        where lower(p.repo) = lower(rec->>tg_argv[1]) and p.number = (rec->>tg_argv[2])::int)
    end;
    if tree is null and tg_op = 'DELETE' and tg_argv[0] in ('issue', 'claim', 'pull_request')
        and legion_fence_cascades(tg_relid, tg_argv[0], tg_argv[1:tg_nargs - 1]) then
      continue;
    end if;
    if tree is null or not (tree = any(held)) then
      raise exception using errcode = 'LGT01', message = format('legion tree fence: %s on %s writes tree %s outside %s',
        tg_op, tg_table_name, coalesce(tree, '(none)'), fence);
    end if;
  end loop;
  return null;
end $$;
