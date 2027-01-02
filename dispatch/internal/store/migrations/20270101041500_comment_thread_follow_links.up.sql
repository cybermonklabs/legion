-- 20270101041500_comment_thread_follow_links.up.sql: makes each follow of a comment's thread, and each leave, a followed_by link
-- of the graph from the thread's first comment to the session. The link is asserted where the session follows, and not where it
-- left. A session that only wrote in the thread has no link.
--
-- This release reads the links alone. It still writes the table alone, because the release before reads only the table. So a
-- trigger gives each write of either release its link. It waits for the commit, because both releases store the row first and
-- then append the event whose actor and id the link takes. A release that reads the links again before its commit runs
-- "set constraints comment_thread_follows_link immediate" behind that event.
--
-- A session can leave, write in the thread, and leave again. The second leave has to be a link of its own, because only its time
-- ends what the session wrote. So the trigger compares the time of the newest link too, and not only whether it is asserted.
--
-- A row whose session has no event in the thread, or whose last one says the opposite, stops this migration, and a write of such
-- a row fails: the link would name a wrong actor for good.
--
-- Locks. The first pass over the rows takes no lock on comment_thread_follows, so follows and leaves go on. Then the table gets
-- SHARE ROW EXCLUSIVE, which create trigger takes too: a follow and a leave wait from there to the commit, and no read does. The
-- second pass compares every row. A row that changed since the first pass gets one link in place of the first pass's, which nobody
-- has read yet: a session can give two commands in between, and the links of a pair would miss the earlier one. The xmin of a link
-- tells that this transaction wrote it. A link from before the down file stays, because reads have answered with it. No row changes
-- between that pass and the trigger. Nothing else of graph_nodes and graph_tuples changes, and rows are only added to them.
--
-- The way back is an image rollback alone.
set local lock_timeout = '500ms';

create function public.comment_thread_follow_linked(follow public.comment_thread_follows) returns boolean
language plpgsql stable set search_path = pg_catalog, public, pg_temp as $$
declare
  linked boolean;
begin
  select link.asserted = follow.follows and link.at = follow.since into linked
    from public.graph_tuples link
   where link.from_kind = 'comment' and link.from_id = follow.comment_id::text and link.kind = 'followed_by'
     and link.to_kind = 'session' and link.to_id = follow.session_id
   order by link.seq desc limit 1;
  return coalesce(linked, false);
end
$$;

create function public.link_comment_thread_follow(thread uuid, follower text) returns void
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
declare
  follow record;
begin
  -- One statement reads the row and the last event of its session, because they commit together: a second statement could read the
  -- event of a later command beside the row of an earlier one. The event has the time at which its transaction began, and the row
  -- the time of its statement. The hours only bound the search, and the two types as constants let it use events_issue_activity.
  select stored.*, event.id as event_id, event.actor, event.type,
         case when stored.follows then 'thread.follower_added' else 'thread.follower_removed' end as expected
    into follow
    from public.comment_thread_follows stored
    join public.comments comment on comment.id = stored.comment_id
    left join lateral (
      select e.id, e.actor, e.type
        from (select * from public.events where issue_key = comment.issue_key
              union all
              select * from public.events where artifact_id = comment.artifact_id) e
       where e.created_at between stored.since - interval '1 hour' and stored.since + interval '1 hour'
         and e.type in ('thread.follower_added', 'thread.follower_removed')
         and e.payload->>'comment_id' = stored.comment_id::text and e.payload->>'session_id' = stored.session_id
       order by e.seq desc limit 1
    ) event on true
   where stored.comment_id = thread and stored.session_id = follower and not public.comment_thread_follow_linked(stored);
  if not found then
    return;
  end if;
  if follow.type is distinct from follow.expected then
    raise exception 'the last event of session % in the thread of comment % is %, not %', follow.session_id, follow.comment_id,
      coalesce(follow.type, 'missing'), follow.expected;
  end if;
  -- The graph has no node with an id above 1024 bytes. A session can leave under such an id, and the link is what keeps it out.
  insert into public.graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
  select 'session', follow.session_id, 'session', 'project', 'live', '{}', follow.since, follow.actor, follow.event_id
   where octet_length(follow.session_id) <= 1024
  on conflict (kind, id) do nothing;
  if found then
    insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
    values ('session', follow.session_id, 'visibility', 'value', 'project', follow.since, follow.actor, follow.event_id),
           ('session', follow.session_id, 'state', 'value', 'live', follow.since, follow.actor, follow.event_id);
  end if;
  insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
  values ('comment', follow.comment_id::text, 'followed_by', 'session', follow.session_id, follow.since, follow.actor, follow.event_id, follow.follows);
end
$$;

create function public.comment_thread_follows_link() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.link_comment_thread_follow(new.comment_id, new.session_id);
  return null;
end
$$;

revoke all on function public.comment_thread_follow_linked(public.comment_thread_follows) from public;
revoke all on function public.link_comment_thread_follow(uuid, text) from public;
revoke all on function public.comment_thread_follows_link() from public;

do $$ begin perform public.link_comment_thread_follow(f.comment_id, f.session_id) from public.comment_thread_follows f; end $$;

lock table public.comment_thread_follows in share row exclusive mode;

do $$
declare
  follow public.comment_thread_follows;
begin
  for follow in select f.* from public.comment_thread_follows f where not public.comment_thread_follow_linked(f) loop
    delete from public.graph_tuples link
     where link.from_kind = 'comment' and link.from_id = follow.comment_id::text
       and link.kind = 'followed_by' and link.to_kind = 'session' and link.to_id = follow.session_id
       and link.xmin = pg_current_xact_id()::xid;
    perform public.link_comment_thread_follow(follow.comment_id, follow.session_id);
    if not public.comment_thread_follow_linked(follow) then
      raise exception 'the row of session % and the thread of comment % has no equal link', follow.session_id, follow.comment_id;
    end if;
  end loop;
end
$$;

create constraint trigger comment_thread_follows_link
  after insert or update of follows, since on public.comment_thread_follows
  deferrable initially deferred
  for each row execute function public.comment_thread_follows_link();
