/*
beside any commit: this only reads how many versions a later version of the same item replaced, of each kind, and how large their words are as they are stored
*/
\pset format unaligned
with newest as materialized (select kind, id, max(event_seq) as event_seq from public.search_text_versions group by kind, id)
select v.kind, count(*) as versions, count(*) filter (where v.event_seq < n.event_seq) as replaced,
       pg_size_pretty(sum(pg_column_size(v.search)) filter (where v.event_seq < n.event_seq)) as replaced_words,
       pg_size_pretty(sum(pg_column_size(v.*)) filter (where v.event_seq < n.event_seq)) as replaced_rows,
       pg_size_pretty(sum(pg_column_size(v.search))) as all_words
  from public.search_text_versions v join newest n on n.kind = v.kind and n.id = v.id group by v.kind order by v.kind;
