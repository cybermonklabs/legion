create or replace function public.dispatch_viewer_projects() returns text[]
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select case
    when current_setting('dispatch.viewer_open', true) is distinct from 'true' then installed.keys
    when not public.dispatch_privacy_active()
      then installed.keys || array(
        select p.key from public.projects p
        where not exists (select from unnest(installed.keys) installed_key where installed_key = p.key)) || '*'::text
    when public.dispatch_projects_cover_all(installed.keys) then installed.keys || '*'::text
    else installed.keys
  end
  from (select coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'::text[]) as keys) installed
$$;