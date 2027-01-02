-- message_comments_make copies what a message is owed in refs_forms_owed alone, with its rule. The eight queues before it go
-- in the files after this one.
--
-- It names the key of refs_forms_owed by its constraint, so it holds before and after 20270103100002 changes the key.
--
-- No .down.sql: the definition before this one writes tables that the next files drop.
create or replace function public.message_comments_make(p_ids uuid[]) returns void language plpgsql as $$
declare
  v_ids uuid[];
  v_saved text;
begin
  with recursive need (id) as (
    select m.id from public.messages m
    where m.id = any (p_ids) and not exists (select from public.comments c where c.id = m.id)
    union
    select named.id from need n
    cross join lateral (
      select m.in_reply_to as id from public.messages m where m.id = n.id
      union all
      select d.reply_id from public.message_deliveries d where d.message_id = n.id
    ) named
    where named.id is not null and not exists (select from public.comments c where c.id = named.id)
  )
  select pg_catalog.array_agg(id) into v_ids from need;
  if v_ids is null then
    return;
  end if;
  v_saved := public.message_bridge_enter();
  with made as (
  insert into public.comments (id, issue_key, author, body, created_at, answers, reply_to, direct_session_id,
                               broadcast_id, broadcast_position, replies_to_block, edited_at, deleted_at, deleted_by,
                               replies_to_quote, replies_to_occurrence, moved, answer_target)
  select m.id, m.issue_key, m.author, m.body, m.created_at, m.in_reply_to, nullif(h.head, m.id),
         public.message_thread_session(h.head), m.broadcast_id, m.broadcast_position,
         pg_catalog.regexp_replace(m.replies_to_block, '^message/', 'comment/'), m.edited_at, m.deleted_at, m.deleted_by,
         m.replies_to_quote, m.replies_to_occurrence, true,
         case when m.in_reply_to is not null and m.author->>'kind' = 'session' then m.target end
  from public.messages m cross join lateral (select public.message_thread_head(m.id) as head) h
  where m.id = any (v_ids)
  order by m.in_reply_to is not null, m.created_at, m.id
  on conflict (id) do nothing
  returning id)
  select pg_catalog.array_agg(id) into v_ids from made;
  insert into public.comment_mentions (comment_id, target, delivery, resolved_session_id, added_at)
  select m.id, m.target, f.delivery, case when m.target like 'session:%' then substring(m.target from 9) end,
         public.message_retry_mention_added(m.id, f.created_at)
  from public.messages m
  cross join lateral (
    select d.delivery, d.created_at from public.message_deliveries d where d.message_id = m.id order by d.attempt limit 1) f
  where m.id = any (v_ids) and m.target is not null
  on conflict (comment_id, target) do nothing;
  insert into public.comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, error,
                                         error_author, reply_id, created_at, claimed_at, duplicate, requested_by, accepted_at,
                                         accepted_as, urgency, connected_only, withdrawn_at, command_outcome, command_outcome_at,
                                         queues_unknown_session)
  select d.message_id, m.target, d.attempt, d.delivery, nullif(d.session_id, ''), d.envelope_id, d.state, d.error,
         d.error_author, d.reply_id, d.created_at, d.claimed_at, d.duplicate, d.requested_by, d.accepted_at, d.accepted_as,
         d.urgency, d.connected_only, d.withdrawn_at, d.command_outcome, d.command_outcome_at, true
  from public.message_deliveries d join public.messages m on m.id = d.message_id
  where d.message_id = any (v_ids) and m.target is not null
  on conflict (comment_id, target, attempt) do nothing;
  insert into public.comment_acceptances (comment_id)
  select distinct d.message_id from public.message_deliveries d where d.message_id = any (v_ids) and d.accepted_at is not null
  on conflict (comment_id) do nothing;
  insert into public.post_body_history (comment_id, body, edited_by, edited_at)
  select h.message_id, h.body, h.edited_by, h.edited_at from public.post_body_history h
  where h.message_id = any (v_ids) order by h.id;
  insert into public.user_agent_comment_thread_dismissed (comment_id, login, dismissed_at)
  select d.message_id, d.login, d.dismissed_at from public.user_agent_thread_dismissed d where d.message_id = any (v_ids)
  on conflict (comment_id, login) do nothing;
  insert into public.comment_send_request_keys (comment_id, send_request_key)
  select k.message_id, k.send_request_key from public.message_send_request_keys k where k.message_id = any (v_ids)
  on conflict (comment_id) do nothing;
  insert into public.item_person_mentions (comment_id, login, writer)
  select p.message_id, p.login, p.writer from public.item_person_mentions p where p.message_id = any (v_ids)
  on conflict (comment_id, login) where comment_id is not null do nothing;
  insert into public.comment_block_state (comment_id, revision, next_block, body_sha256, owed_at)
  select m.id, case when s.body_sha256 is not null or b.last is not null then 1 else 0 end, 1 + coalesce(b.last, 0),
         s.body_sha256, s.owed_at
  from public.messages m
  join public.message_block_state s on s.message_id = m.id
  cross join lateral (select pg_catalog.max(substring(mb.block_id from '^b([0-9]+)$')::integer) as last
                      from public.message_blocks mb where mb.message_id = m.id) b
  where m.id = any (v_ids)
  on conflict (comment_id) do nothing;
  insert into public.comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at,
                                     changed_revision, changed_at, removed_at)
  select b.message_id, b.block_id, pg_catalog.regexp_replace(b.node_id, '^message/', 'comment/'), b.position, b.type,
         b.text_sha256, b.excerpt, b.created_at, b.made_at, 1, b.changed_at, b.removed_at
  from public.message_blocks b where b.message_id = any (v_ids)
  on conflict (comment_id, block_id) do nothing;
  insert into public.comment_block_texts_owed (comment_id, revision, body_sha256, blocks)
  select m.id, 1, pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(m.body, 'UTF8')), 'hex'), l.blocks
  from public.messages m
  cross join lateral (
    select pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object('block_id', b.block_id, 'text_sha256', b.text_sha256) order by b.block_id) as blocks
    from public.message_blocks b where b.message_id = m.id and b.removed_at is null) l
  where m.id = any (v_ids) and m.deleted_at is null and l.blocks is not null
  on conflict (comment_id, revision) do nothing;
  insert into public.comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
  select r.message_id, r.block_id, pg_catalog.regexp_replace(r.from_node, '^message/', 'comment/'), r.to_kind, r.to_id, r.kind,
         r.created_at, r.source_seq
  from public.message_block_refs r join public.messages m on m.id = r.message_id and m.issue_key is not null
  where r.message_id = any (v_ids)
  on conflict (comment_id, block_id, to_kind, to_id, kind) do nothing;
  insert into public.refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version)
  select 'comment', r.from_id, r.to_kind, r.to_id, r.kind, r.created_at, r.source_seq, r.excerpt_block_id, r.excerpt_text, r.excerpt_version
  from public.refs r join public.messages m on r.from_id = m.id::text and m.issue_key is not null
  where r.from_kind = 'message' and m.id = any (v_ids)
  on conflict (from_kind, from_id, to_kind, to_id) do nothing;
  insert into public.refs_forms_owed (kind, id, enqueued_at, rule)
  select 'comment', o.id, o.enqueued_at, o.rule from public.refs_forms_owed o where o.kind = 'message' and o.id = any (v_ids)
  on conflict on constraint refs_forms_owed_pkey do nothing;
  perform pg_catalog.set_config('dispatch.mirroring', v_saved, true);
end;
$$;
