-- Each function here serves one index over an expression whose functions are not leakproof, so a policy keeps a
-- request's condition on that expression out of the index. It searches the index as the owner and gives only the keys
-- of the rows that the caller's policy admits. The owner's own work, which no policy holds, gets every key, as it does
-- from the table.
create function public.dispatch_direct_message_keys(login text) returns table (id uuid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.messages t
   where t.issue_key is null
     and t.in_reply_to is null
     and t.target like 'session:%'
     and t.author->>'kind' = 'user'
     and lower(t.author->>'id') = login
     and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[] or ('*' = any("t"."target_project_keys") and ((select public.dispatch_viewer_open())) and (select public.dispatch_projects_cover_all(((select public.dispatch_viewer_projects()))::text[])))) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_direct_message_keys(text) from public;
grant execute on function public.dispatch_direct_message_keys(text) to dispatch_app;
create function public.dispatch_session_ask_keys(session_ids text[]) returns table (id uuid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.asks t
   where t.author->>'kind' = 'session'
     and t.author->>'id' = any(session_ids)
     and (not (select public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))
       or t.author->>'kind' is distinct from 'session'
       or (t.author->>'id') = (select public.dispatch_viewer_session())
       or (array_remove(array[t.author->>'project', substring((t.author->>'id') from '^legion-daemon:(.*)$'), substring((t.author->'act'->>'session') from '^legion-daemon:(.*)$')], null) <@ ((select public.dispatch_viewer_projects()))::text[] or not exists (select from public.projects named where named.key = any(array[t.author->>'project', substring((t.author->>'id') from '^legion-daemon:(.*)$'), substring((t.author->'act'->>'session') from '^legion-daemon:(.*)$')])
           and named.key <> all(((select public.dispatch_viewer_projects()))::text[]) offset 0))
      and (exists (select from public.agent_sessions named where named.id = any(array[(t.author->>'id'), (t.author->'act'->>'session')])
           and named.project_key is not null and named.project_key <> all(((select public.dispatch_viewer_projects()))::text[]) offset 0)) is not true
      and ((select public.dispatch_viewer_open()) or array[t.author->>'project', substring((t.author->>'id') from '^legion-daemon:(.*)$'), substring((t.author->'act'->>'session') from '^legion-daemon:(.*)$')] && ((select public.dispatch_viewer_projects()))::text[]
           or exists (select from public.agent_sessions placed where placed.id = any(array[(t.author->>'id'), (t.author->'act'->>'session')])
             and placed.project_key = any(((select public.dispatch_viewer_projects()))::text[]) offset 0)
           or lower(btrim(t.author->>'owner', E' \t\n\x0b\f\r')) = (select public.dispatch_viewer_person())))
     and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_session_ask_keys(text[]) from public;
grant execute on function public.dispatch_session_ask_keys(text[]) to dispatch_app;
create function public.dispatch_ask_block_keys(document_ids uuid[], block_ids text[]) returns table (id uuid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.asks t
   where t.block_id is not null
     and t.block_artifact_id = any(document_ids)
     and public.block_id_key(t.block_id) = any(array(select public.block_id_key(named.id) from unnest(block_ids) named(id)))
     and t.block_id = any(block_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_ask_block_keys(uuid[], text[]) from public;
grant execute on function public.dispatch_ask_block_keys(uuid[], text[]) to dispatch_app;
create function public.dispatch_ask_anchor_keys(document_ids uuid[]) returns table (id uuid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.asks t
   where coalesce(t.block_artifact_id, (t.anchor->>'artifact_id')::uuid) = any(document_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_ask_anchor_keys(uuid[]) from public;
grant execute on function public.dispatch_ask_anchor_keys(uuid[]) to dispatch_app;
create function public.dispatch_comment_anchor_keys(document_ids uuid[]) returns table (id uuid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.comments t
   where (t.anchor->>'artifact_id')::uuid = any(document_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_comment_anchor_keys(uuid[]) from public;
grant execute on function public.dispatch_comment_anchor_keys(uuid[]) to dispatch_app;
create function public.dispatch_embedding_window_keys(window_kind text, owner_keys text[]) returns table (id text)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.embeddings t
   where t.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
     and t.kind = window_kind
     and split_part(t.id, '#', 1) = any(owner_keys)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_embedding_window_keys(text, text[]) from public;
grant execute on function public.dispatch_embedding_window_keys(text, text[]) to dispatch_app;
create function public.dispatch_external_link_keys(spellings text[]) returns table (url text)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.url
    from public.issue_external_links t
   where lower(t.url) = any(spellings)
     and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_external_link_keys(text[]) from public;
grant execute on function public.dispatch_external_link_keys(text[]) to dispatch_app;
create function public.dispatch_component_child_keys(parents text[]) returns table (project_key text, id text)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.project_key, t.id
    from public.components t
   where t.parent is not null
     and t.project_key || '/' || t.parent = any(parents)
     and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_component_child_keys(text[]) from public;
grant execute on function public.dispatch_component_child_keys(text[]) to dispatch_app;
create function public.dispatch_component_dependent_keys(targets text[]) returns table (project_key text, from_id text, to_id text)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.project_key, t.from_id, t.to_id
    from public.component_depends t
   where t.project_key || '/' || t.to_id = any(targets)
     and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_component_dependent_keys(text[]) from public;
grant execute on function public.dispatch_component_dependent_keys(text[]) to dispatch_app;
create function public.dispatch_component_member_keys(components text[]) returns table (issue_key text, component_id text)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.issue_key, t.component_id
    from public.issue_component_members t
   where t.project_key || '/' || t.component_id = any(components)
     and (not (select public.dispatch_request_role()) or ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."project_key" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_component_member_keys(text[]) from public;
grant execute on function public.dispatch_component_member_keys(text[]) to dispatch_app;
