-- 20270101230811_older_search_work_refused.up.sql: a database whose older search upkeep still works, and holds text or a
-- failure that no other table records, goes no further.
--
-- legion-envoy-v91.0.0 can move that work, and it writes no event once the next migration has dropped its columns. It is
-- a file of its own, because a migration that holds up the reads of events reads no second table. Where search upkeep is
-- activated, the check reads neither table.
--
-- No .down.sql: it changes nothing.
set local lock_timeout = '1s';

do $$
declare
    owed record;
begin
    if not public.search_upkeep_kept_triggers_stand() then
        return;
    end if;
    select w.kind, w.id into owed from (
        (select e.kind, e.id from public.embeddings e
          where e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part') and e.text_snapshot ~ '[^[:space:]]'
            and (e.embedding is null or e.embedded_hash is distinct from e.content_hash)
            and not exists (select from public.embedding_queue q where q.kind = e.kind and q.id = e.id
                and q.content_hash = e.content_hash and (q.dead or not e.dead)) limit 1)
        union all
        (select e.kind, e.id from public.embeddings e
          where e.kind = 'issue' and e.dead and e.text_snapshot ~ '[^[:space:]]'
            and (e.embedding is null or e.embedded_hash is distinct from e.content_hash)
            and not exists (select from public.embedding_queue q where q.kind = e.kind and q.id = e.id
                and q.content_hash = e.content_hash and q.dead) limit 1)
        union all
        (select q.kind, q.id from public.embedding_queue q join public.embeddings e using (kind, id)
          where q.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
            and e.content_hash is distinct from q.content_hash limit 1)
    ) w limit 1;
    if found then
        raise exception using errcode = 'object_not_in_prerequisite_state',
            message = format('search work of %s %s waits in the tables of the older search upkeep alone', owed.kind, owed.id),
            hint = 'Run legion-envoy-v91.0.0 on this database until search_upkeep_state.activated_at is set, then legion-envoy-v102.0.0 on every server, and migrate again.';
    end if;
end
$$;
