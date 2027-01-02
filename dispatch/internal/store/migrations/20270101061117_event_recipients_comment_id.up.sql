-- 20270101061117_event_recipients_comment_id.up.sql
--
-- event_recipients.comment_id holds the id of the comment that the row's event is about, and null
-- where the event is about no comment or its payload holds no valid id. event_comment_id says which
-- events those are, by the rule of commentOf in the outbox: the types whose payload is a comment's.
-- An older row of a person's words to a session has null too, because the next migration passes over it.
--
-- No program writes the column. The trigger event_recipients_comment_id does, because a build that
-- does not know the column writes rows too, beside this release or after a return to that build. Where the
-- row's event does not stand, it keeps the value that the insert gives: a data-only restore loads
-- this table before events, and would lose each id otherwise.
--
-- A row with a comment_id stays for good. The deletion pass of this release leaves it
-- (DeleteUnlistedRecipients). That of an older build does not know the column, so the trigger
-- event_recipients_kept passes over the row there, with no error, while its event stands. So a
-- statement that has to delete such a row sets its comment_id to null first. The
-- triggers of 20261223090101 still empty this table with events. event_recipients_kept stands only
-- while production can go back behind this release.
--
-- Both triggers run once for each row, so each plans its lookup of the event once in a connection, and on the
-- primary key. Without plan_cache_mode = force_generic_plan, a session that forces custom plans would
-- plan it again for each row.
--
-- The column has no foreign key, as the table has none for its other ids. Adding it takes
-- ACCESS EXCLUSIVE on event_recipients and rewrites no row; the two triggers take less. The next
-- migration gives the older rows that the deletion pass can delete their value, so that it does not
-- run under this lock.
-- Rolling back past this release is an image rollback alone.
set local lock_timeout = '500ms';

alter table public.event_recipients add column comment_id uuid;

create function public.event_comment_id(event_type text, event_payload jsonb) returns uuid
language sql immutable parallel safe as $$
  select case
    when (event_type like 'comment.%' and event_type <> 'comment.delivery' or event_type like 'suggestion.%')
      and event_payload ->> 'id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
    then (event_payload ->> 'id')::uuid
  end
$$;

create function public.event_recipients_comment_id() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  comment uuid;
begin
  select public.event_comment_id(e.type, e.payload) into comment from public.events e where e.id = new.event_id;
  if found then
    new.comment_id := comment;
  end if;
  return new;
end;
$$;

revoke execute on function public.event_recipients_comment_id() from public;

create trigger event_recipients_comment_id
  before insert on public.event_recipients
  for each row
  execute function public.event_recipients_comment_id();

create function public.event_recipients_kept() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
begin
  if exists (select from public.events e where e.id = old.event_id) then
    return null;
  end if;
  return old;
end;
$$;

revoke execute on function public.event_recipients_kept() from public;

create trigger event_recipients_kept
  before delete on public.event_recipients
  for each row
  when (old.comment_id is not null)
  execute function public.event_recipients_kept();

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (comment_id) on public.event_recipients to dispatch_reader;
end
$$;
