-- keys.sql: of each readable project the first issues and, newest first, the last ones, with their creation
select project_key, key, to_char(created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') from (
  select i.project_key, i.key, i.created_at, row_number() over (partition by i.project_key order by i.created_at, i.key) as early, row_number() over (partition by i.project_key order by i.created_at desc, i.key) as late
    from public.issues i join public.projects p on p.key = i.project_key
   where p.visibility = 'public' and exists (select from public.search_text_versions v where v.kind = 'issue' and v.id = i.key)) x
 where early <= 12 or late <= 6 order by least(early, late), project_key;
