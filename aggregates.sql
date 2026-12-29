-- work 5: rows of document_search that changed after the past time (search_as_of.go, the documents changed since the cut), and those whose document stood then
with cuts(age, at) as (values @CUTS@), docs as materialized (select s.created_at as changed, a.created_at as made from public.document_search s join public.artifacts a on a.id = s.artifact_id)
select 'CHANGED DOCUMENTS', c.age, count(*) filter (where d.changed > c.at), count(*) filter (where d.changed > c.at and d.made <= c.at), count(*) from cuts c cross join docs d group by c.age order by c.age;
-- work 6: the rows of the index events_issue_state for each issue; its predicate is these three types
select 'STATE EVENTS OF AN ISSUE', count(*), sum(n), round(avg(n), 1), percentile_disc(array[0.5, 0.9, 0.95, 0.99]) within group (order by n), max(n) from (select issue_key, count(*) as n from public.events where type in ('issue.created', 'issue.updated', 'issue.closed') and issue_key is not null group by issue_key) i;
-- work 3: the versions of each item in the keyword table
select 'VERSIONS OF AN ITEM', kind, count(*), sum(n), round(avg(n), 2), percentile_disc(array[0.5, 0.95, 0.99]) within group (order by n), max(n) from (select kind, id, count(*) as n from public.search_text_versions group by 1, 2) i group by kind order by kind;
