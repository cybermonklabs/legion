-- 20270102060016_post_deletes_leave_window_states.up.sql: a delete of a post that the bridge carries to the other side leaves
-- embedding_window_states alone. The next file drops that table, and a function that still names it would then fail each such
-- delete.
--
-- Nothing else of the two functions changes. Each keeps its rights, and no table is locked.
--
-- No .down.sql: no release at or above the rollback floor reads or writes the table.
set local lock_timeout = '500ms';
create or replace function public.message_comment_delete(p_comment uuid, p_at timestamptz, p_by jsonb) returns void language plpgsql as $$
begin
  update public.comments set body = '', suggestion = null, deleted_at = p_at, deleted_by = p_by
  where id = p_comment and deleted_at is null;
  if not found then
    return;
  end if;
  update public.comment_blocks set excerpt = '' where comment_id = p_comment and excerpt <> '';
  update public.comment_block_texts set text = null where comment_id = p_comment and text is not null;
  delete from public.comment_block_texts_owed where comment_id = p_comment;
  perform public.search_upkeep_touch_slots(array[public.search_upkeep_slot('comment_block', 'comment/' || p_comment)]);
  delete from public.embeddings where kind = 'comment_block' and pg_catalog.split_part(id, '#', 1) = 'comment/' || p_comment;
  delete from public.embedding_queue where kind = 'comment_block' and pg_catalog.split_part(id, '#', 1) = 'comment/' || p_comment;
  update public.comment_block_state set windows_owed_at = null where comment_id = p_comment and windows_owed_at is not null;
  delete from public.refs where from_kind = 'comment' and from_id = p_comment::text;
end;
$$;
create or replace function public.comment_message_delete(p_message uuid, p_at timestamptz, p_by jsonb) returns void language plpgsql as $$
begin
  insert into public.post_body_history (message_id, body, edited_by, edited_at)
  select m.id, m.body, p_by, p_at from public.messages m where m.id = p_message and m.deleted_at is null;
  update public.messages set body = '', deleted_at = p_at, deleted_by = p_by where id = p_message and deleted_at is null;
  if not found then
    return;
  end if;
  update public.message_blocks set excerpt = '' where message_id = p_message and excerpt <> '';
  perform public.search_upkeep_touch_slots(array[public.search_upkeep_slot('message_block', 'message/' || p_message)]);
  delete from public.embeddings where kind = 'message_block' and pg_catalog.split_part(id, '#', 1) = 'message/' || p_message;
  delete from public.embedding_queue where kind = 'message_block' and pg_catalog.split_part(id, '#', 1) = 'message/' || p_message;
  update public.message_block_state set windows_owed_at = null where message_id = p_message and windows_owed_at is not null;
  delete from public.refs where from_kind = 'message' and from_id = p_message::text;
end;
$$;
