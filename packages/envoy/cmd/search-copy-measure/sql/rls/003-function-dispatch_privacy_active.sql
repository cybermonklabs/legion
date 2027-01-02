CREATE FUNCTION public.dispatch_privacy_active() RETURNS boolean
    LANGUAGE sql STABLE SECURITY DEFINER PARALLEL SAFE
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
  select exists (select from public.projects where visibility = 'private')
    or exists (
      select from (
        select distinct on (project_key) state
        from public.project_privacy_preparations
        order by project_key, revision desc
      ) newest
      where newest.state in ('preparing', 'committed'))
$$;