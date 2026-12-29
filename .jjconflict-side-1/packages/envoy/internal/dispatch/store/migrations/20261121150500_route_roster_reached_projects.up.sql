-- replaces: 20261121150500_route_roster_reached_projects.up.sql sha256:901ce94301e952685b7f6a20d65bce8293e32b1d8692cbbe3ac39850802a7565
-- replaces: 20261121150500_route_roster_reached_projects.up.sql sha256:d5b6512878851cec9b65c0f59798e71d9a4a1f7a50de587ff4dc144a0ae47bdc
create or replace function sync_route_roster_session_projects() returns trigger language plpgsql as $$
begin
    insert into public.route_roster_session_projects (id, projects)
    values (new.id, coalesce((
        select jsonb_object_agg(listed->>'session_id', listed->'projects')
        from jsonb_array_elements(new.sessions) listed
        where listed->>'session_id' is not null and jsonb_typeof(listed->'projects') = 'array'
    ), '{}'::jsonb))
    on conflict (id) do update set projects = excluded.projects;

    insert into public.session_reached_projects (session_id, project_key)
    select distinct listed->>'session_id', named.key
    from jsonb_array_elements(new.sessions) listed
    cross join lateral jsonb_array_elements_text(
        case when jsonb_typeof(listed->'projects') = 'array' then listed->'projects' else '[]'::jsonb end
    ) as listed_project (key)
    join public.projects named on named.key = listed_project.key and named.visibility = 'private'
    where coalesce(listed->>'session_id', '') <> ''
        and not exists (
            select 1 from public.session_reached_projects recorded
            where recorded.session_id = listed->>'session_id' and recorded.project_key = named.key);
    return new;
end
$$;
