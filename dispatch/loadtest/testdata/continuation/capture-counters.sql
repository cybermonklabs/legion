-- capture-counters.sql: the PostgreSQL output the continuation cost run reads, captured for the tests of its reading and its judge
-- (TestTheContinuationCostReadsTheServersOwnExecutions, TestTheContinuationJudgeNamesEachGroupAndTheGrowth):
-- the per-table counters of pg_stat_user_tables and pg_statio_user_tables around the server's own
-- statements, into table-counters.tsv, and pg_stat_wal's wal_bytes around a first page's write, into
-- pg-stat-wal.tsv. Run it in a database of its own, from packages/envoy, and drop the database after:
--
--   db="pgcap_$(date +%s)" && createdb -h 127.0.0.1 -p 5433 -U legion_test "$db" &&
--     psql -h 127.0.0.1 -p 5433 -U legion_test -d "$db" -v ON_ERROR_STOP=1 \
--       -v out=loadtest/testdata/continuation -f loadtest/testdata/continuation/capture-counters.sql &&
--     dropdb -h 127.0.0.1 -p 5433 -U legion_test "$db"
--
-- It creates the two tables and duty_passes as the migrations do;
-- pads them with 2,000 other continuations, analyzed, so the planner reads a continuation's rows by
-- their primary key as it does on a deployment; writes a continuation of 11 chunks (2,700 keys) as
-- the first page's statement writes one, between two reads of pg_stat_wal; and then reads five
-- windows, each two readings of the counters, the statements of the window, a flush of this
-- session's pending counters (pg_stat_force_next_flush) and two readings again, as the cost run
-- reads a phase until its last two readings agree. Every reading carries, beside
-- each table's counters and the vacuums and analyzes that ended on it, the boundary of the
-- duty_passes row of the maintenance lease's passes, which the script writes as a pass writes it,
-- and whether that lease's advisory lock is held, read as the cost run reads them
-- (continuationCountersStatement in loadtest/continuation_db.go). The windows:
--
--   second   continuation.HeaderStatement and continuation.KeyRowsStatement from chunk 1 to chunk 1,
--            the second page's reads at limit 250;
--   last     the same from chunk 10 to chunk 10, the last page's;
--   prefix   KeyRowsStatement from chunk 0 to chunk 10, the read of the negative control's statement
--            (loadtest/job/continuation-negative-control.patch) in the last page's place;
--   sweep    the maintenance pass's sweep of the expired continuations (sweepIssueContinuations),
--            which deletes one, and the pass's record of its boundary, which moves inside the window;
--   lease    a second session takes the maintenance lease's advisory lock, as a pass under way holds
--            it, and runs the sweep's delete of nothing there; the boundary and n_tup_del stay.
--
-- The statements of the windows are the server's text, which the tests hold to the Go constants.

\set ON_ERROR_STOP on
\set QUIET on
-- Every result but the two files goes nowhere; an error still reaches stderr.
\o /dev/null
set client_min_messages = warning;

create table issue_continuations (
  id uuid primary key,
  owner text not null,
  route text not null check (route in ('GET /api/v2/issues', 'GET /api/v2/projects/{key}/issues')),
  path text not null,
  filters text not null check (filters ~ '^[0-9a-f]{64}$'),
  projects text[] not null check (cardinality(projects) > 0),
  total integer not null check (total > 0),
  created_at timestamptz not null,
  expires_at timestamptz not null,
  check ((route = 'GET /api/v2/issues') = (path = '')),
  check (expires_at > created_at)
);
create index issue_continuations_expires_at on issue_continuations (expires_at);
create table issue_continuation_keys (
  continuation_id uuid not null references issue_continuations (id) on delete cascade,
  chunk integer not null check (chunk >= 0),
  keys text[] compression lz4 not null check (cardinality(keys) between 1 and 250),
  primary key (continuation_id, chunk)
);
create table duty_passes (
  lease text primary key,
  boundary timestamptz not null,
  period_ns bigint not null
);

\set cid '7641c0de-0000-4000-8000-000000000011'
\set expired '7641c0de-0000-4000-8000-0000000000ee'
\set passkey 'suggestion-outcomes/60000000000'

create temp table captured (
  seq serial,
  "window" text, try int, phase text, read int, opened_us bigint, boundary_us bigint, lease_held boolean, relname text,
  seq_tup_read bigint, idx_tup_fetch bigint, n_tup_del bigint, heap_blks_hit bigint, heap_blks_read bigint,
  idx_blks_hit bigint, idx_blks_read bigint, toast_blks_hit bigint, toast_blks_read bigint, tidx_blks_hit bigint,
  tidx_blks_read bigint, vacuums bigint, analyzes bigint);
create temp table wal_read (seq serial, at text, wal_records bigint, wal_fpi bigint, wal_bytes bigint);

-- capture(window, phase, opened, read): one reading of the two tables' counters, as the cost run
-- reads them, after a clear of this session's statistics snapshot.
create function pg_temp.capture(window_name text, phase_name text, opened bigint, read_number int) returns void language sql as $$
  select pg_stat_clear_snapshot();
  insert into captured ("window", try, phase, read, opened_us, boundary_us, lease_held, relname,
    seq_tup_read, idx_tup_fetch, n_tup_del, heap_blks_hit, heap_blks_read, idx_blks_hit, idx_blks_read,
    toast_blks_hit, toast_blks_read, tidx_blks_hit, tidx_blks_read, vacuums, analyzes)
  select window_name, 1, phase_name, read_number, opened,
         coalesce((select (extract(epoch from p.boundary) * 1000000)::bigint from duty_passes p where p.lease = 'suggestion-outcomes/60000000000'), 0),
         exists (select 1 from pg_locks l
                  where l.locktype = 'advisory' and l.granted and l.objsubid = 2
                    and l.database = (select oid from pg_database where datname = current_database())
                    and l.classid = x'4C4F4F50'::int::oid and l.objid = hashtext('suggestion-outcomes')::oid),
         s.relname::text,
         s.seq_tup_read, coalesce(s.idx_tup_fetch, 0), s.n_tup_del,
         coalesce(io.heap_blks_hit, 0), coalesce(io.heap_blks_read, 0),
         coalesce(io.idx_blks_hit, 0), coalesce(io.idx_blks_read, 0),
         coalesce(io.toast_blks_hit, 0), coalesce(io.toast_blks_read, 0),
         coalesce(io.tidx_blks_hit, 0), coalesce(io.tidx_blks_read, 0),
         s.vacuum_count + s.autovacuum_count, s.analyze_count + s.autoanalyze_count
    from pg_stat_user_tables s
    join pg_statio_user_tables io on io.relid = s.relid
   where s.relid in ('issue_continuations'::regclass, 'issue_continuation_keys'::regclass);
$$;

-- settled(window, phase, opened): two readings of the phase, which agree once its counters settled.
create function pg_temp.settled(window_name text, phase_name text, opened bigint) returns void language sql as $$
  select pg_temp.capture(window_name, phase_name, opened, 1);
  select pg_temp.capture(window_name, phase_name, opened, 2);
$$;

-- wal(at): one reading of pg_stat_wal, after a clear of the snapshot.
create function pg_temp.wal(at_label text) returns void language sql as $$
  select pg_stat_clear_snapshot();
  insert into wal_read (at, wal_records, wal_fpi, wal_bytes) select at_label, wal_records, wal_fpi, wal_bytes from pg_stat_wal;
$$;

-- The padding: 2,000 continuations of one chunk of 250 keys each, analyzed.
insert into issue_continuations (id, owner, route, path, filters, projects, total, created_at, expires_at)
select md5('pad-' || n)::uuid, 'person-0', 'GET /api/v2/issues', '', encode(sha256(convert_to('pad', 'UTF8')), 'hex'),
       array['P01'], 250, now(), now() + interval '15 minutes'
  from generate_series(1, 2000) n;
insert into issue_continuation_keys (continuation_id, chunk, keys)
select md5('pad-' || n)::uuid, 0, array(select 'P01-' || (n * 250 + g) from generate_series(1, 250) g)
  from generate_series(1, 2000) n;
analyze issue_continuations;
analyze issue_continuation_keys;

-- The maintenance lease's record of its passes, as recordPass writes it.
insert into duty_passes (lease, boundary, period_ns) values (:'passkey', date_trunc('minute', now()), 60000000000);

-- The measured continuation, 2,700 keys of 25 projects in 11 chunks, written as the first page's
-- statement writes one (issueContinuationWrite): the list's keys as one array in `listed`, the row,
-- and the key rows cut from the array in three levels of slices (20,000, 2,500 and 250 keys),
-- between two reads of pg_stat_wal. The row's projects are the 25 that its reader sees.
select pg_stat_force_next_flush();
select pg_temp.wal('before');
with listed as materialized (
  select array_agg('P' || lpad((1 + g % 25)::text, 2, '0') || '-' || (g + 1) order by g) as keys
    from generate_series(0, 2699) g
), continuation as (
  insert into issue_continuations (id, owner, route, path, filters, projects, total, created_at, expires_at)
  select :'cid'::uuid, 'person-0', 'GET /api/v2/issues', '', encode(sha256(convert_to('', 'UTF8')), 'hex'),
         array['P01', 'P02', 'P03', 'P04', 'P05', 'P06', 'P07', 'P08', 'P09', 'P10', 'P11', 'P12', 'P13',
               'P14', 'P15', 'P16', 'P17', 'P18', 'P19', 'P20', 'P21', 'P22', 'P23', 'P24', 'P25'],
         cardinality(l.keys),
         now(), now() + interval '900 seconds'
    from listed l
   where cardinality(l.keys) > 250
  returning id, expires_at
), lvl1 as materialized (
  select c.id, a.i1, l.keys[a.i1 * 20000 + 1 : (a.i1 + 1) * 20000] as k1
    from continuation c
    cross join listed l
    cross join generate_series(0, (cardinality(l.keys) - 1) / 20000) as a(i1)
), lvl2 as materialized (
  select lvl1.id, lvl1.i1 * 8 + b.i2 as g2, lvl1.k1[b.i2 * 2500 + 1 : (b.i2 + 1) * 2500] as k2
    from lvl1
    cross join generate_series(0, 7) as b(i2)
   where b.i2 * 2500 < cardinality(lvl1.k1)
), chunks as (
  insert into issue_continuation_keys (continuation_id, chunk, keys)
  select lvl2.id, lvl2.g2 * 10 + g.i3, lvl2.k2[g.i3 * 250 + 1 : (g.i3 + 1) * 250]
    from lvl2
    cross join generate_series(0, 9) as g(i3)
   where g.i3 * 250 < cardinality(lvl2.k2)
)
select c.expires_at from continuation c;
select pg_stat_force_next_flush();
select pg_temp.wal('after');

-- An expired continuation for the sweep window's pass to delete.
insert into issue_continuations (id, owner, route, path, filters, projects, total, created_at, expires_at)
values (:'expired'::uuid, 'person-0', 'GET /api/v2/issues', '', encode(sha256(convert_to('expired', 'UTF8')), 'hex'),
        array['P01'], 2, now() - interval '20 minutes', now() - interval '5 minutes');
insert into issue_continuation_keys (continuation_id, chunk, keys) values (:'expired'::uuid, 0, array['P01-1', 'P01-2']);
select pg_stat_force_next_flush();
select pg_sleep(1);

select (extract(epoch from boundary) * 1000000)::bigint as opened from duty_passes where lease = :'passkey' \gset

-- second: the second page's reads, chunk 1.
select pg_temp.settled('second', 'before', :opened);
select clock.now, c.owner, c.route, c.path, c.filters, c.projects, c.total, c.expires_at
  from (select now() as now) as clock
  left join issue_continuations c on c.id = $1
\bind :cid \g /dev/null
select chunk, keys
  from issue_continuation_keys
 where continuation_id = $1 and chunk between $2 and $3
 order by chunk
\bind :cid 1 1 \g /dev/null
select pg_stat_force_next_flush();
select pg_temp.settled('second', 'after', :opened);

-- last: the last page's reads, chunk 10.
select pg_temp.settled('last', 'before', :opened);
select clock.now, c.owner, c.route, c.path, c.filters, c.projects, c.total, c.expires_at
  from (select now() as now) as clock
  left join issue_continuations c on c.id = $1
\bind :cid \g /dev/null
select chunk, keys
  from issue_continuation_keys
 where continuation_id = $1 and chunk between $2 and $3
 order by chunk
\bind :cid 10 10 \g /dev/null
select pg_stat_force_next_flush();
select pg_temp.settled('last', 'after', :opened);

-- prefix: the key rows from chunk 0 to the last page's chunk, the negative control's read.
select pg_temp.settled('prefix', 'before', :opened);
select clock.now, c.owner, c.route, c.path, c.filters, c.projects, c.total, c.expires_at
  from (select now() as now) as clock
  left join issue_continuations c on c.id = $1
\bind :cid \g /dev/null
select chunk, keys
  from issue_continuation_keys
 where continuation_id = $1 and chunk between $2 and $3
 order by chunk
\bind :cid 0 10 \g /dev/null
select pg_stat_force_next_flush();
select pg_temp.settled('prefix', 'after', :opened);

-- sweep: a pass's sweep, which deletes the expired continuation and its key row, and the pass's
-- record of its boundary, which moves inside the window.
select pg_temp.settled('sweep', 'before', :opened);
delete from issue_continuations where id in (
  select id from issue_continuations
  where expires_at <= now()
  order by expires_at
  limit $1)
\bind 1000 \g /dev/null
update duty_passes set boundary = boundary + interval '1 minute' where lease = :'passkey';
select pg_stat_force_next_flush();
select pg_temp.settled('sweep', 'after', :opened);

-- lease: a second session holds the maintenance lease, as a pass under way does, and sweeps
-- nothing; the boundary and n_tup_del stay as they were.
select (extract(epoch from boundary) * 1000000)::bigint as opened from duty_passes where lease = :'passkey' \gset
select pg_temp.settled('lease', 'before', :opened);
\setenv PGHOST :HOST
\setenv PGPORT :PORT
\setenv PGUSER :USER
\setenv PGDATABASE :DBNAME
\! psql -X -q -v ON_ERROR_STOP=1 -c "select pg_advisory_lock(x'4C4F4F50'::int, hashtext('suggestion-outcomes'))" -c "delete from issue_continuations where id in (select id from issue_continuations where expires_at <= now() order by expires_at limit 1000)" -c "select pg_sleep(6)" >/dev/null 2>&1 &
select pg_sleep(2);
select pg_stat_force_next_flush();
select pg_temp.settled('lease', 'after', :opened);
select pg_sleep(8);

\o :out/table-counters.tsv
copy (select "window", try, phase, read, opened_us, boundary_us, lease_held, relname,
             seq_tup_read, idx_tup_fetch, n_tup_del, heap_blks_hit, heap_blks_read, idx_blks_hit, idx_blks_read,
             toast_blks_hit, toast_blks_read, tidx_blks_hit, tidx_blks_read, vacuums, analyzes
        from captured order by seq) to stdout with (format text, header true);
\o :out/pg-stat-wal.tsv
copy (select at, wal_records, wal_fpi, wal_bytes from wal_read order by seq) to stdout with (format text, header true);
\o
