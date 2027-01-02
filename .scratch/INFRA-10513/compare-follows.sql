-- Read only. Each row of comment_thread_follows against its newest link followed_by: the same state and the same time.
-- Prints one line for each fault, and "compared <rows>" last. No fault line means that no row differs.
-- It reads the links of each thread as the program does (recipients.ThreadFollows), and does not look for a link without a row.
set local enable_hashjoin = off;
set local enable_mergejoin = off;
select format('%s: comment %s, session %s: the row says %s since %s, the newest link says %s at %s',
              case when link.seq is null then 'no link' when link.asserted <> stored.follows then 'another state' else 'another time' end,
              stored.comment_id, stored.session_id, stored.follows, stored.since, link.asserted, link.at)
  from comment_thread_follows stored
  left join lateral (
    select newest.* from (
      select distinct on (t.to_id) t.to_id, t.seq, t.asserted, t.at from graph_tuples t
       where t.from_kind = 'comment' and t.from_id = stored.comment_id::text
         and t.kind = 'followed_by' and t.to_kind = 'session'
       order by t.to_id, t.seq desc offset 0) newest
     where newest.to_id = stored.session_id) link on true
 where link.seq is null or link.asserted is distinct from stored.follows or link.at is distinct from stored.since
 order by 1;
select 'compared ' || count(*) from comment_thread_follows;
