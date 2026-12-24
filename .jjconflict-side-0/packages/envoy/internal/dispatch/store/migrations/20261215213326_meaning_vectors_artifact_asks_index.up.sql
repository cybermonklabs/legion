-- 20261215213326_meaning_vectors_artifact_asks_index.up.sql — an artifact's update or removal finds
-- its asks through their indexes.
--
-- meaning_vectors_owner_changed (20261212052520) runs after each update of an artifact's project or
-- kind and after each removal of an artifact. On a removal, or on an update that changes the
-- project, it finds the asks that the artifact owns with
-- `coalesce(k.artifact_id, k.block_artifact_id) = v_artifact`. No index of asks holds that
-- expression, so PostgreSQL reads the whole table, in the write's transaction and with the locks
-- it already holds. The predicate is now the same set written as
-- `k.artifact_id = v_artifact or (k.artifact_id is null and k.block_artifact_id = v_artifact)`:
-- coalesce takes artifact_id where it is set, and block_artifact_id only where it is null. The
-- two arms match asks_artifact_id (artifact_id, where it is set) and asks_block_artifact_id
-- (block_artifact_id), so PostgreSQL reads the two indexes and the matching rows alone. The
-- second arm keeps `k.artifact_id is null` so that the set is exactly the old one. The function is
-- otherwise as it was, word for word.
--
-- This replaces one function, so it takes no lock on a table and reads, rewrites or refuses no
-- row. A release that ran migration 20261212052520 (38.10.0 to 38.14.0) runs the function with
-- the old predicate, which finds the same asks, so rolling back to one is an image rollback alone.
-- A release without that migration, such as 37.0.0, never had the function.
create or replace function public.meaning_vectors_owner_changed() returns trigger
language plpgsql as $$
declare
  v_id text;
  v_issue text;
  v_artifact uuid;
  v_kind text;
  v_old_project text;
  v_new_project text;
  r record;
begin
  if tg_table_name = 'issues' then
    v_issue := case when tg_op = 'DELETE' then old.key else new.key end;
    if tg_op = 'INSERT' then
      perform public.meaning_vectors_queue_owner_if_source('issue', v_issue);
      return null;
    end if;
    perform public.meaning_vectors_sync_owner('issue', v_issue);
    for r in select id from public.comments where issue_key = v_issue loop
      perform public.meaning_vectors_sync_owner('comment_block', 'comment/' || r.id::text);
    end loop;
    for r in select id from public.messages where issue_key = v_issue loop
      perform public.meaning_vectors_sync_owner('message_block', 'message/' || r.id::text);
    end loop;
    for r in select id from public.asks where issue_key = v_issue loop
      perform public.meaning_vectors_sync_owner('ask_part', 'ask/' || r.id::text);
    end loop;
    return null;
  elsif tg_table_name = 'artifacts' then
    v_artifact := case when tg_op = 'DELETE' then old.id else new.id end;
    if tg_op = 'INSERT' then
      perform public.meaning_vectors_queue_owner_if_source('document_block', v_artifact::text);
      return null;
    else
      perform public.meaning_vectors_sync_owner('document_block', v_artifact::text);
    end if;
    if tg_op = 'UPDATE' and old.project_key is not distinct from new.project_key then return null; end if;
    for r in select c.id from public.comments c left join public.issues i on i.key = c.issue_key
              where c.artifact_id = v_artifact and i.project_key is null loop
      perform public.meaning_vectors_sync_owner('comment_block', 'comment/' || r.id::text);
    end loop;
    for r in select k.id from public.asks k left join public.issues i on i.key = k.issue_key
              where (k.artifact_id = v_artifact or (k.artifact_id is null and k.block_artifact_id = v_artifact))
                and i.project_key is null loop
      perform public.meaning_vectors_sync_owner('ask_part', 'ask/' || r.id::text);
    end loop;
    return null;
  end if;
  v_id := case when tg_op = 'DELETE' then old.id::text else new.id::text end;
  case tg_table_name
    when 'comments' then
      v_kind := 'comment_block'; v_id := 'comment/' || v_id;
      if tg_op = 'UPDATE' then
        select case when old.deleted_at is null then coalesce(
          (select i.project_key from public.issues i where i.key = old.issue_key),
          (select a.project_key from public.artifacts a where a.id = old.artifact_id)) end,
          case when new.deleted_at is null then coalesce(
          (select i.project_key from public.issues i where i.key = new.issue_key),
          (select a.project_key from public.artifacts a where a.id = new.artifact_id)) end
          into v_old_project, v_new_project;
      end if;
    when 'messages' then
      v_kind := 'message_block'; v_id := 'message/' || v_id;
      if tg_op = 'UPDATE' then
        select case when old.deleted_at is null then (select i.project_key from public.issues i where i.key = old.issue_key) end,
               case when new.deleted_at is null then (select i.project_key from public.issues i where i.key = new.issue_key) end
          into v_old_project, v_new_project;
      end if;
    when 'asks' then
      v_kind := 'ask_part'; v_id := 'ask/' || v_id;
      if tg_op = 'UPDATE' then
        select coalesce((select i.project_key from public.issues i where i.key = old.issue_key),
                 (select a.project_key from public.artifacts a where a.id = coalesce(old.artifact_id, old.block_artifact_id))),
               coalesce((select i.project_key from public.issues i where i.key = new.issue_key),
                 (select a.project_key from public.artifacts a where a.id = coalesce(new.artifact_id, new.block_artifact_id)))
          into v_old_project, v_new_project;
      end if;
  end case;
  if tg_op = 'UPDATE' and v_old_project is not distinct from v_new_project then return null; end if;
  if tg_op = 'INSERT' then
    perform public.meaning_vectors_queue_owner_if_source(v_kind, v_id);
  else
    perform public.meaning_vectors_sync_owner(v_kind, v_id);
  end if;
  return null;
end;
$$;
