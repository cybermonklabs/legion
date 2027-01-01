-- ends-words.sql: how many words the pass over the versions' ends puts into the word index again, batch by batch, in the order and with the cut of the program (kind, id, event_seq descending; 500 versions or 512 KB of words of rows that change).
-- It reads the copy on which the ends are written: a row changed where its end is not infinity. It writes only a table of numbers in z_ends and drops it.
\set ON_ERROR_STOP on
\pset footer off
set max_parallel_workers_per_gather = 8;
set parallel_setup_cost = 0;
set parallel_tuple_cost = 0;
set work_mem = '1GB';
create schema if not exists z_ends;
drop table if exists z_ends.rows, z_ends.batches;
create unlogged table z_ends.rows as select kind, id, event_seq, started_at, ended_at <> 'infinity' as changed, pg_column_size(search) as bytes, case when ended_at <> 'infinity' then length(search) else 0 end as words from public.search_text_versions;
select count(*) as versions, count(*) filter (where changed) as changed, pg_size_pretty(sum(bytes) filter (where changed)) as their_words_take, sum(words) as words from z_ends.rows;
create unlogged table z_ends.batches (batch int, kind text, versions int, rows int, bytes bigint, words bigint);
do $$
declare r record; b int := 1; v int := 0; c int := 0; y bigint := 0; w bigint := 0; k text; begin
  for r in select kind, changed, bytes, words from z_ends.rows order by kind desc, id desc, event_seq desc, started_at desc loop
    if v = 500 or y >= 524288 then insert into z_ends.batches values (b, k, v, c, y, w); b := b + 1; v := 0; c := 0; y := 0; w := 0; end if;
    v := v + 1; k := r.kind; if r.changed then c := c + 1; y := y + r.bytes; w := w + r.words; end if;
  end loop;
  insert into z_ends.batches values (b, k, v, c, y, w); end $$;
select count(*) as batches, sum(rows) as rows, sum(words) as words, round(avg(words)) as words_a_batch, round(avg(words) filter (where batch <= 584)) as first_584, round(avg(words) filter (where batch between 585 and 649)) as from_585_to_649, round(avg(words) filter (where batch <= 649)) as first_649, round(avg(words) filter (where batch > 649)) as all_after_649 from z_ends.batches;
select kind, min(batch) as from_batch, max(batch) as to_batch, count(*) as batches, sum(rows) as rows, round(avg(words)) as words_a_batch, round(avg(rows)) as rows_a_batch from z_ends.batches group by kind order by 2;
select (batch - 1) / 1000 * 1000 + 1 as from_batch, count(*) as batches, string_agg(distinct kind, ' ') as kinds, round(avg(rows)) as rows_a_batch, round(avg(words)) as words_a_batch, sum(sum(words)) over (order by (batch - 1) / 1000) as words_so_far from z_ends.batches group by (batch - 1) / 1000 order by 1;
drop schema z_ends cascade;
