-- draw-searches.sql: made-up searches from the word counts of a copy, read-only, one statement.
-- $1 bigint: the seed. The same seed on the same copy draws the same searches.
-- $2 int: how many searches of each class.
-- Columns: n (from 1 in each class), class (every, one-large, one-small), project (null for every), words.
-- A class without a project gives no rows.
--
-- How many words a search has, and how common its most and its least common word are, follow the
-- shares of production's searches of 5 December 2026 (2,404 records; numbers only). "How common" is
-- the share of the scope's items that hold the word, so it holds at any size of the copy:
-- band 1 below 0.0166%, 2 below 0.166%, 3 below 1.66%, 4 below 16.6%, 5 above.
with asked as materialized (
  select $1::bigint as seed, $2::int as many
), sizes as materialized (
  select project_key, items from public.search_word_projects where items > 0
), everything as materialized (
  select sum(items)::float8 as items from sizes
), places as materialized (
  (select 'every' as class, project_key, items from sizes order by items desc, project_key limit 3)
  union all
  (select 'one-large', project_key, items from sizes where items >= 100000
    order by ln(((hashtextextended('place ' || project_key, (select seed from asked)) & 1073741823) + 1) / 1073741825.0::float8) / items desc, project_key limit 6)
  union all
  (select 'one-small', project_key, items from sizes where items between 500 and 99999
    order by ln(((hashtextextended('place ' || project_key, (select seed from asked)) & 1073741823) + 1) / 1073741825.0::float8) / items desc, project_key limit 6)
), sources as materialized (
  select distinct project_key, items from places
), held as materialized (
  select source.project_key, kept.word, kept.items,
         width_bucket(601234 * kept.items::float8 / source.items, array[0, 100, 1000, 10000, 100000]::float8[]) as band,
         hashtextextended(kept.word, (select seed from asked)) as turn
    from sources source
   cross join lateral (select c.word, c.items from public.search_word_counts c where c.project_key = source.project_key and c.items > 0 offset 0) kept
   where (kept.items::float8 / source.items >= 100 / 601234.0::float8 or hashtextextended(kept.word, 7) & 15 = 0)
     and kept.word ~ '^[a-z0-9][a-z0-9_]{1,30}$'
), few as materialized (
  select * from (select held.*, row_number() over (partition by project_key, band order by turn, word) as place from held) ranked where place <= 400
), plain as materialized (
  select few.* from few where tsvector_to_array(to_tsvector('english', few.word)) = array[few.word]
), anywhere as materialized (
  select word, width_bucket(601234 * items / (select items from everything), array[0, 100, 1000, 10000, 100000]::float8[]) as band
    from (select drawn.word, (select sum(c.items)::float8 from sizes s join public.search_word_counts c on c.project_key = s.project_key and c.word = drawn.word) as items
            from (select distinct word from plain where project_key in (select project_key from places where class = 'every')) drawn) counted
), bands as materialized (
  select scope, band, count(*) as many, array_agg(word order by hashtextextended(word, (select seed + 1 from asked)), word) as words
    from (select '' as scope, band, word from anywhere
           union all
          select project_key, band, word from plain where project_key in (select project_key from places where class <> 'every')) pool
   group by scope, band
), drawn as materialized (
  select class.class, numbers.n,
         (hashtextextended(class.class || ' ' || numbers.n || ' place', asked.seed) & 1073741823) / 1073741824.0::float8 as for_place,
         (hashtextextended(class.class || ' ' || numbers.n || ' length', asked.seed) & 1073741823) / 1073741824.0::float8 as for_length,
         (hashtextextended(class.class || ' ' || numbers.n || ' largest', asked.seed) & 1073741823) / 1073741824.0::float8 as for_largest,
         (hashtextextended(class.class || ' ' || numbers.n || ' smallest', asked.seed) & 1073741823) / 1073741824.0::float8 as for_smallest
    from asked cross join (select distinct places.class from places) class cross join lateral generate_series(1, asked.many) numbers(n)
), shaped as materialized (
  select drawn.*, length.words,
         case least(length.words, 4)
             when 1 then width_bucket(drawn.for_largest * 209, array[0, 174, 191, 200, 206]::float8[]) when 2 then width_bucket(drawn.for_largest * 850, array[0, 21, 53, 164, 495]::float8[])
             when 3 then width_bucket(drawn.for_largest * 765, array[0, 3, 13, 50, 336]::float8[]) else width_bucket(drawn.for_largest * 580, array[0, 2, 5, 32, 223]::float8[]) end as largest
    from drawn
   cross join lateral (select width_bucket(drawn.for_length, array[0, .087, .441, .759, .843, .897, .933, .955, .971, .981, .987, .994, .998]::float8[]) as at) picked
   cross join lateral (select (array[1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 12, 14, 17])[picked.at] as words) length
), ranged as materialized (
  select shaped.*,
         case when shaped.words = 1 or shaped.largest = 1 then shaped.largest
              when shaped.largest = 2 then width_bucket(shaped.for_smallest * 62, array[0, 32]::float8[]) when shaped.largest = 3 then width_bucket(shaped.for_smallest * 184, array[0, 57, 120]::float8[])
              when shaped.largest = 4 then width_bucket(shaped.for_smallest * 814, array[0, 145, 304, 584]::float8[]) else width_bucket(shaped.for_smallest * 1144, array[0, 124, 651, 872, 1127]::float8[]) end as smallest,
         place.project_key
    from shaped
   cross join lateral (select p.project_key from (select w.project_key, sum(w.items) over (order by w.items desc, w.project_key) / sum(w.items) over () as upto
                                                    from places w where w.class = shaped.class) p
                        where p.upto > shaped.for_place or p.upto >= 1 order by p.upto limit 1) place
), wanted as materialized (
  select ranged.*, slot.slot, case when ranged.class = 'every' then '' else ranged.project_key end as scope,
         case slot.slot when 1 then ranged.largest when 2 then ranged.smallest
              else least(ranged.largest, greatest(ranged.smallest, width_bucket((hashtextextended(ranged.class || ' ' || ranged.n || ' band ' || slot.slot, asked.seed) & 1073741823) / 1073741824.0::float8, array[0, .04, .12, .45, .85]::float8[]))) end as band
    from ranged cross join asked cross join lateral generate_series(1, ranged.words) slot(slot)
), found as materialized (
  select wanted.class, wanted.n, wanted.slot, wanted.project_key,
         nearest.words[1 + ((hashtextextended(wanted.class || ' ' || wanted.n, asked.seed) & 1073741823) + wanted.slot * 7919) % nearest.many] as word
    from wanted cross join asked
   cross join lateral (select b.many, b.words from bands b where b.scope = wanted.scope order by abs(b.band - wanted.band), b.band limit 1) nearest
)
select found.n::int as n, found.class, case when found.class = 'every' then null else min(found.project_key) end as project,
       string_agg(found.word, ' ' order by hashtextextended(found.word, found.n::bigint)) as words
  from (select distinct on (class, n, word) * from found order by class, n, word, slot) found
 group by found.class, found.n
 order by found.n, found.class;
