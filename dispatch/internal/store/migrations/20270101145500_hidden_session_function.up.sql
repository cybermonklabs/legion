-- 20270101145500_hidden_session_function.up.sql: whether a reader sees no record of an agent session, asked as the tables' owner.
--
-- A session is hidden when a record of it names a private project that the reader does not see. For a reader who is not open,
-- each other project that they do not see hides a session too, unless the session rule passes the session. Those records stand
-- in tables that are closed to a request, and the list of an agent's answers asks this inside its one statement, where the role
-- cannot change. So the function runs as the owner and gives back one boolean, which is never null.
--
-- For a request the reader comes from the viewer settings of its transaction, and the argument counts for nothing. A
-- transaction without those settings gets every session as hidden. For any other login the argument names the reader.
--
-- The rule in its body is the text that access.HiddenSessionClause writes into a statement, and
-- access.TestTheHiddenSessionFunctionStoresTheRuleOfTheClause compares the two.
--
-- This makes one function. It neither reads nor locks any table.
create function public.dispatch_session_hidden(session_id text, viewer jsonb) returns boolean
language sql stable security definer cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
    select reader.blind or not reader.every_row and $1 is distinct from reader.session and (
        exists (
            select from public.session_projects placed
            where placed.session_id = $1 and (public.dispatch_project_hidden_private(placed.project_key, reader.sees) or reader.unseen and public.dispatch_projects_unseen(array[placed.project_key], reader.sees))
            offset 0
        ) or exists (
            select from public.session_reached_projects reached
            where reached.session_id = $1 and (public.dispatch_project_hidden_private(reached.project_key, reader.sees) or reader.unseen and public.dispatch_projects_unseen(array[reached.project_key], reader.sees))
            offset 0
        ) or exists (
            select from public.agent_sessions used
            cross join lateral unnest(used.target_project_keys || used.project_key) held (project_key)
            where used.id = $1 and (public.dispatch_project_hidden_private(held.project_key, reader.sees) or reader.unseen and public.dispatch_projects_unseen(array[held.project_key], reader.sees))
            offset 0
        ))
    from (
        select
            viewer.*,
            not viewer.open and not public.session_clause_visible(
                $1, jsonb_build_object('session', viewer.session, 'sees', to_jsonb(viewer.sees), 'private', viewer.private),
                exists (select from public.session_projects_filled offset 0)
            ) as unseen
        from (
            select
                role.request and nullif(current_setting('dispatch.viewer_open', true), '') is null as blind,
                not role.request and coalesce(($2->>'all')::boolean, false) as every_row,
                case when role.request then public.dispatch_viewer_open() else coalesce(($2->>'open')::boolean, false) end as open,
                case when role.request then public.dispatch_privacy_active() else coalesce(($2->>'private')::boolean, false) end as private,
                case when role.request then public.dispatch_viewer_session() else $2->>'session' end as session,
                case when role.request then coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}')
                    else array(select jsonb_array_elements_text($2->'sees')) end as sees
            from (select public.dispatch_request_role() as request offset 0) role
            offset 0
        ) viewer
        offset 0
    ) reader;
end;
revoke all on function public.dispatch_session_hidden(text, jsonb) from public;
grant execute on function public.dispatch_session_hidden(text, jsonb) to dispatch_app;
