-- i-named-keys: how many of the replayed searches have the form of an issue key, and whether an issue has one of those keys. Reads only.
/*
beside nothing: it only reads
*/
\pset pager off
with own as (select words from public.search_records where searched_at > now() - interval '12 hours'),
     texts as (select words, (select array_agg(k) from (
         select upper(left(btrim(words), c)) || '-' || substr(btrim(words), c + 1)::bigint as k from generate_series(2, 10) c where btrim(words) ~ '^[A-Za-z][A-Za-z0-9]{2,18}$' and substr(btrim(words), c + 1) ~ '^[0-9]{1,9}$' and substr(btrim(words), c + 1) ~ '[1-9]'
         union all select upper(m[1]) || '-' || m[2]::bigint from regexp_matches(words, '([A-Za-z][A-Za-z0-9]{1,9})[-[:space:]]+([0-9]{1,9})', 'g') m) x) as keys, count(*) as searches from own group by words)
select count(*) as texts, sum(searches) as searches, count(*) filter (where words !~ '[[:space:]]') as one_word, count(*) filter (where btrim(words) ~ '^[0-9]{1,9}$') as a_number_alone, count(keys) as with_the_form_of_a_key, count(keys) filter (where words ~ '[A-Za-z0-9]-[0-9]') as with_a_hyphen,
       count(*) filter (where exists (select from public.issues i where i.key = any (keys))) as naming_an_issue_there_is, count(*) filter (where exists (select from public.projects p where p.key = any (select split_part(k, '-', 1) from unnest(keys) k))) as naming_a_project_there_is
  from texts;
select shape, count(*), count(*) filter (where names_project) as names_project from public.search_records where searched_at > now() - interval '12 hours' group by 1 order by 2 desc limit 12;
select count(*) as issues, min(key) as first, max(key) as last, count(*) filter (where key !~ '^[A-Z]+-[0-9]+$') as with_a_digit_in_the_project from public.issues;
