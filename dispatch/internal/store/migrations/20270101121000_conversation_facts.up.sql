-- 20270101121000_conversation_facts.up.sql: which post began a direct conversation, and whether a session is another person's.
--
-- A rule that runs in a request reads only the rows that the reader may see. Two of its questions need a fact about a row that
-- can be hidden. To judge an answer, the rule has to find the conversation's first post, and a hidden post can stand between
-- the two. To hold a credential to its own person, the rule has to know that a session belongs to somebody else, and the row
-- that names the person is hidden with the session. Without the fact the first rule refuses an answer that the reader may read,
-- and the second lets an event through that the reader may not read.
--
-- So each function runs as the tables' owner and gives back its fact alone: the first post's id, or one boolean that is never
-- null. Neither says who wrote a post, or whose a session is.
--
-- This makes two functions. It neither reads nor locks any table.
create function public.dispatch_conversation_first(kind text, post uuid) returns uuid
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
begin atomic
    with recursive sent as (
        select asked.id, asked.in_reply_to as answers from public.messages asked where $1 = 'message' and asked.id = $2
        union all
        select answered.id, answered.in_reply_to from sent join public.messages answered on answered.id = sent.answers
    ), written as (
        select asked.id, asked.reply_to as answers from public.comments asked where $1 = 'comment' and asked.id = $2
        union all
        select answered.id, answered.reply_to from written join public.comments answered on answered.id = written.answers
    )
    select sent.id from sent where sent.answers is null
    union all
    select written.id from written where written.answers is null;
end;
revoke all on function public.dispatch_conversation_first(text, uuid) from public;
grant execute on function public.dispatch_conversation_first(text, uuid) to dispatch_app;

create function public.dispatch_session_of_another(session_id text, login text) returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
begin atomic
    select exists (
        select from (
            select tied.login from public.session_owners tied
            where tied.session_id = $1 order by tied.first_at desc fetch first row with ties
        ) newest
        where newest.login <> $2
    );
end;
revoke all on function public.dispatch_session_of_another(text, text) from public;
grant execute on function public.dispatch_session_of_another(text, text) to dispatch_app;
