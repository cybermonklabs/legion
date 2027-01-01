import { readFileSync } from "node:fs";
import { join } from "node:path";

import { withDatabase } from "./pg-url";
import { migratedDatabaseName, sqlAt, stackDatabaseName } from "./psql";

const archiveClockFile = "dispatch-e2e-archive-clock";
const archiveClockStamp = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z$/;
const archiveClockReport = "dispatch_e2e_archive_clock";

interface ArchiveWindow {
  readonly from: string;
  readonly to: string;
}

function archiveWindow(archive: string, data: string): ArchiveWindow {
  const refuse = (why: string): never => {
    throw new Error(
      `The Dispatch e2e harness cannot start: the PostgreSQL archive ${archive} ${why}, so the ` +
        "harness cannot move the times it stored to this run's clock."
    );
  };
  let recorded: string;
  try {
    recorded = readFileSync(join(data, archiveClockFile), "utf8");
  } catch (error) {
    return refuse(
      `holds no ${archiveClockFile} (${error instanceof Error ? error.message : String(error)})`
    );
  }
  const [from, to, ...rest] = recorded.trim().split("\n");
  if (
    rest.length > 0 ||
    from === undefined ||
    to === undefined ||
    !archiveClockStamp.test(from) ||
    !archiveClockStamp.test(to) ||
    from > to
  ) {
    return refuse(
      `records the build window ${JSON.stringify(recorded)}, not two UTC times in order`
    );
  }
  return { from, to };
}

function rebaseStatements(window: ArchiveWindow): string[] {
  return [
    `do $$
declare
  built_from constant timestamptz := '${window.from}';
  built_to constant timestamptz := '${window.to}';
  move_by constant interval := clock_timestamp() - built_to;
  stale_after constant interval := (built_to - built_from) + interval '1 minute';
  oldest_read constant timestamptz := built_from - interval '1 day';
  target record;
  column_name text;
  assignments text;
  any_eligible text;
  old_columns text;
  count_moved text;
  count_in_window text;
  needs_move boolean;
  moved bigint;
  moved_in_window bigint;
  total bigint := 0;
  total_in_window bigint := 0;
  columns_read int := 0;
  columns_total int;
  values_read bigint := 0;
  stale bigint := 0;
  found bigint;
  read_here bigint;
  where_stale text := '';
  migrated bigint := 0;
  migration_times timestamptz[] := '{}';
  move_ms constant bigint := (extract(epoch from move_by) * 1000)::bigint;
  sequence_read int := 0;
  sequence_moved int := 0;
  seq_value bigint;
  seq_called boolean;
  seq_at timestamptz;
begin
  perform set_config('session_replication_role', 'replica', true);
  perform set_config('timezone', 'UTC', true);
  if to_regclass('public.schema_migrations') is not null then
    select count(*), coalesce(array_agg(to_timestamp(version::text, 'YYYYMMDDHH24MISS'))
      filter (where version::text ~ '^[0-9]{14}$'), '{}')
      into migrated, migration_times
      from public.schema_migrations;
  end if;
  if migrated = 0 and current_database() in ('${stackDatabaseName}', '${migratedDatabaseName}') then
    raise exception '% was never migrated', current_database();
  end if;
  select count(*) into columns_total
    from pg_attribute columns
      join pg_class relations on relations.oid = columns.attrelid
      join pg_namespace schemas on schemas.oid = relations.relnamespace
    where relations.relkind in ('r', 'p', 'm') and not relations.relispartition
      and schemas.nspname <> 'information_schema' and schemas.nspname !~ '^pg_'
      and columns.attnum > 0 and not columns.attisdropped and columns.attgenerated = ''
      and columns.atttypid in ('timestamptz'::regtype, 'timestamp'::regtype);
  for target in
    select format('%I.%I', schemas.nspname, relations.relname) as relation,
           array_agg(columns.attname order by columns.attname) as names, relations.relkind as kind
    from pg_attribute columns
      join pg_class relations on relations.oid = columns.attrelid
      join pg_namespace schemas on schemas.oid = relations.relnamespace
    where relations.relkind in ('r', 'p', 'm') and not relations.relispartition
      and schemas.nspname <> 'information_schema' and schemas.nspname !~ '^pg_'
      and columns.attnum > 0 and not columns.attisdropped and columns.attgenerated = ''
      and columns.atttypid in ('timestamptz'::regtype, 'timestamp'::regtype)
      and (relations.relkind = 'p' or pg_relation_size(relations.oid) > 0)
    group by 1, 3
    order by 1
  loop
    select string_agg(format('%1$I = case when %2$s then %1$I + $3 else %1$I end', name, eligible), ', '),
           string_agg(eligible, ' or '),
           string_agg(format('old.%I', name), ', '),
           string_agg(format('count(*) filter (where %s)', eligible), ' + '),
           string_agg(format('count(*) filter (where %s and %I <= $4)', eligible, name), ' + ')
      into assignments, any_eligible, old_columns, count_moved, count_in_window
      from (
        select name, format('%1$I >= $1 and isfinite(%1$I) and %1$I <> all($2)', name) as eligible
          from unnest(target.names) as timestamp_column(name)
      ) as timestamp_columns;
    if target.kind = 'm' then
      execute format('select exists (select 1 from %s where %s)', target.relation, any_eligible)
        into needs_move using built_from, migration_times;
      if needs_move then
        raise exception 'cannot move stored times in materialized view %', target.relation;
      end if;
    else
      execute format(
        'with rebased as (update %s as archive_row set %s where %s returning %s) '
        'select %s, %s from rebased',
        target.relation, assignments, any_eligible, old_columns, count_moved, count_in_window)
        into moved, moved_in_window using built_from, migration_times, move_by, built_to;
      total := total + moved;
      total_in_window := total_in_window + moved_in_window;
    end if;
    foreach column_name in array target.names loop
      columns_read := columns_read + 1;
      execute format(
        'select count(%1$I), count(*) filter (where %1$I >= $1 and %1$I < clock_timestamp() - $2 '
        'and %1$I <> all($3)) from %2$s', column_name, target.relation)
        into read_here, found using oldest_read, stale_after, migration_times;
      values_read := values_read + read_here;
      if found > 0 then
        stale := stale + found;
        where_stale := where_stale || format('%s.%s (%s); ', target.relation, column_name, found);
      end if;
    end loop;
  end loop;
  if to_regclass('public.events_id_seq') is not null then
    sequence_read := 1;
    select last_value, is_called into seq_value, seq_called from public.events_id_seq;
    if seq_called then
      seq_at := to_timestamp(seq_value / 1000.0);
      if seq_at >= built_from then
        seq_value := seq_value + move_ms;
        perform setval('public.events_id_seq', seq_value, true);
        seq_at := to_timestamp(seq_value / 1000.0);
        sequence_moved := 1;
      end if;
      if seq_at >= oldest_read and seq_at < clock_timestamp() - stale_after then
        stale := stale + 1;
        where_stale := where_stale ||
          format('public.events_id_seq.last_value = %s (%s); ', seq_value, seq_at);
      end if;
    end if;
  end if;
  if stale > 0 then
    raise exception '% stored time(s) or sequence value(s) stand more than % behind the clock '
      'after the move, so this database would answer on the archive''s age and not on this '
      'run''s: %', stale, stale_after, where_stale
      using hint = 'A migration that stores a fixed time must use its own version''s timestamp.';
  end if;
  if migrated > 0 and total_in_window = 0 then
    raise exception 'no stored time of this migrated database lies in the archive''s build '
      'window % .. %, over % of % timestamp columns: the move read the wrong window or the '
      'wrong columns, and the database would answer on the archive''s age',
      built_from, built_to, columns_read, columns_total;
  end if;
  create temp table ${archiveClockReport} (
    moved bigint, columns_read int, columns_total int, values_read bigint,
    sequence_moved int, sequence_read int, seconds double precision);
  insert into ${archiveClockReport}
    values (total, columns_read, columns_total, values_read, sequence_moved, sequence_read,
      extract(epoch from move_by));
end
$$`,
    `select format('%s of %s times in %s of %s timestamp columns and %s of %s sequences, moved by %s s',
       moved, values_read, columns_read, columns_total, sequence_moved, sequence_read,
       round(seconds::numeric, 3))
       from ${archiveClockReport}`,
  ];
}

export async function rebaseArchiveClock(
  archive: string,
  data: string,
  admin: string,
  signal?: AbortSignal
): Promise<void> {
  const since = Date.now();
  const statements = rebaseStatements(archiveWindow(archive, data));
  const listed = await sqlAt(
    admin,
    [`select datname, datallowconn from pg_database where datname <> 'template0' order by 1`],
    signal
  );
  const rows = listed.split("\n").filter((line) => line !== "");
  if (!rows.some((row) => row.startsWith(`${migratedDatabaseName}|`))) {
    throw new Error(
      `The PostgreSQL archive ${archive} does not contain the migrated database ${migratedDatabaseName}. Rebuild the layout archive.`
    );
  }
  const reports: string[] = [];
  for (const row of rows) {
    const [name, connectable] = row.split("|");
    if (name === undefined || !/^[a-z_][a-z0-9_]*$/.test(name) || connectable === undefined) {
      throw new Error(
        `The Dispatch e2e harness cannot start: it cannot read the restored cluster's databases ` +
          `from ${JSON.stringify(listed)}`
      );
    }
    if (connectable === "f") {
      await sqlAt(admin, [`alter database ${name} with allow_connections true`], signal);
    }
    try {
      reports.push(`${name}: ${await sqlAt(withDatabase(admin, name), statements, signal)}`);
    } catch (error) {
      const stderr =
        error instanceof Error && "stderr" in error ? String(error.stderr ?? "").trim() : "";
      throw new Error(
        `Cannot rebase ${name} from the PostgreSQL archive ${archive}${stderr === "" ? "" : `: ${stderr}`}`,
        { cause: error }
      );
    } finally {
      if (connectable === "f") {
        await sqlAt(admin, [`alter database ${name} with allow_connections false`], signal);
      }
    }
  }
  console.error(
    `e2e/archive-clock.ts: moved the archive's stored times to this run's clock in ` +
      `${Date.now() - since} ms (${reports.join(", ")})`
  );
}
