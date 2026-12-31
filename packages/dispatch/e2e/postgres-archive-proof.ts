import { createHash } from 'node:crypto';
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { inspect } from 'node:util';
import { stackPostgres } from './harness-postgres';
import { supervisedStackVariable } from './cross-build-channel';
import { withDatabase } from './pg-url';

if (process.argv[2] === '--hosted') {
  const root = process.env.TEST_SRCDIR;
  const outputRoot = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
  const bin = process.env.PGBIN;
  const server = process.env.DISPATCH_E2E_SERVER_BIN;
  const web = process.env.DISPATCH_E2E_WEB_DIST;
  if (!root || !outputRoot || !bin || !server || !web) throw new Error('Missing the Bazel proof inputs');
  const dir = mkdtempSync('/dev/shm/prb-host-');
  const env = { ...process.env, DISPATCH_E2E_PG_BIN: bin, TMPDIR: dir };
  const source = readFileSync('e2e/build-layout-postgres.sh', 'utf8');
  const controls = {"layout": ["  \"${psql[@]}\" -d postgres -c 'create database dispatch_e2e_migrated template dispatch_e2e allow_connections false'", "  \"${psql[@]}\" -d dispatch_e2e -c 'delete from dashboard_build_assets where (build, path) = (select build, path from dashboard_build_assets order by build, path limit 1)'\n  \"${psql[@]}\" -d dispatch_e2e -c 'update file_text_backlog_turn set next_at = clock_timestamp() + interval $$1 hour$$'\n  \"${psql[@]}\" -d postgres -c 'alter database dispatch_e2e reset max_parallel_maintenance_workers'\n  \"${psql[@]}\" -d postgres -c 'create database dispatch_e2e_migrated template dispatch_e2e allow_connections false'"], "two-builds": ['"$dispatch" migrate', '"$dispatch" migrate --help']};
  const variants = [
    { mode: 'layout', archive: join(root, process.argv[3]), failure: 'public.dashboard_build_assets rows: DIFFERENT' },
    { mode: 'two-builds', archive: join(root, process.argv[4]), failure: 'pg_dump --schema-only, see dumps): DIFFERENT' },
  ] as const;
  const started = performance.now();
  const check = (mode: string, label: string, archive: string) => {
    const out = join(outputRoot, `${mode}-${label}`);
    mkdirSync(out);
    const result = spawnSync(process.execPath, [import.meta.path, mode, archive, server, web, out], {
      env, encoding: 'utf8', maxBuffer: 16 * 1024 * 1024,
    });
    const log = `${result.stdout ?? ''}${result.stderr ?? ''}`;
    writeFileSync(join(out, 'comparison.log'), log);
    console.log(`${mode} ${label} exit=${result.status}\n${log}`);
    return { status: result.status, log };
  };
  try {
    for (const { mode, failure } of variants) {
      const [old, replacement] = controls[mode];
      if (source.split(old).length !== 2) throw new Error(`Missing unique source plant site for ${mode}`);
      const script = join(dir, `${mode}.sh`);
      const archive = join(dir, `${mode}.tar`);
      writeFileSync(script, source.replace(old, () => replacement));
      const args = mode === 'layout' ? [server, web] : [server];
      execFileSync('bash', [script, mode, join(bin, 'postgres'), archive, ...args], { env, stdio: 'inherit' });
      const planted = check(mode, 'plant', archive);
      const missingSettings = mode === 'layout' && !planted.log.includes('database and role settings: DIFFERENT');
      const missingBacklogFault = mode === 'layout' && !planted.log.includes('restored file text backlog turn is due: DIFFERENT');
      if (planted.status !== 1 || !planted.log.includes(failure) || missingBacklogFault || missingSettings) {
        throw new Error(`${mode} source plant failed to produce the required comparison difference`);
      }
    }
    const results = variants.map(({ mode, archive }) => check(mode, 'head', archive));
    console.log(`One-time comparison and both plants: ${((performance.now() - started) / 1000).toFixed(1)} s`);
    process.exitCode = results.some(({ status }) => status !== 0) ? 1 : 0;
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
  process.exit(process.exitCode);
}

const [mode, archive, server, web, output] = process.argv.slice(2);
const bin = process.env.DISPATCH_E2E_PG_BIN;
if (!bin || !archive || !output || !['layout', 'two-builds'].includes(mode)) {
  throw new Error('usage: compare-postgres.ts layout|two-builds ARCHIVE DISPATCH WEB_DIST OUTPUT_DIR');
}
const dir = mkdtempSync('/dev/shm/prb-');
const env = { ...process.env, PGTZ: 'UTC', LC_ALL: 'C.UTF-8', TZ: 'UTC' };
const serverEnv = Object.fromEntries(Object.entries(env).filter(([name]) => !/^(DISPATCH|ENVOY|NATS)_/.test(name)));
const options = { ...env, DISPATCH_E2E_PG_CONNECTIONS: env.DISPATCH_E2E_PG_CONNECTIONS ?? '139', [supervisedStackVariable]: mode === 'two-builds' ? 'web' : undefined };
const migrationWebDist = mode === 'layout' ? web : join(dir, 'empty-web-dist');
if (mode === 'two-builds') mkdirSync(migrationWebDist);
const prepare = (url: string) => {
  execFileSync('bash', [join(process.cwd(), 'e2e/migrate-database.sh'), server, url, migrationWebDist], {
    cwd: join(process.cwd(), '../envoy'), env: serverEnv, maxBuffer: 16 * 1024 * 1024,
  });
};
const archivePath = archive.startsWith('/') ? archive : join(process.cwd(), archive);
const psql = (url: string, sql: string) => run('psql', ['-XqAt', '-v', 'ON_ERROR_STOP=1', '--dbname', url, '-c', sql]);
function run(tool: string, args: string[], input?: string) {
  return execFileSync(join(bin!, tool), args, { input, encoding: 'utf8', env, maxBuffer: 256 * 1024 * 1024 });
}
const layoutClockValues = [
  ['public.index_build_declarations', 'owed_since', 'Dispatch records the declaration at migration time using now()'],
  ['public.meaning_vectors_fill', 'progress_at', 'PostgreSQL records fill progress using clock_timestamp()'],
  ['public.search_items_bm25_terms_fill', 'completed_at', 'PostgreSQL records when the migration or fill marks the work complete using now()'],
] as const;
const ignore = {
  'public.file_text_backlog_turn': ['next_at'],
  'public.dashboard_assets': ['created_at'],
  'public.dashboard_builds': ['first_started_at', 'last_started_at'],
  'public.embeddings_rate_limit': ['last_refill_at'],
  'public.graph_nodes': ['made_at'],
  'public.graph_tuples': ['at'],
  'public.release_pass_receipts': ['completed_at'],
  'public.schema_migrations': ['applied_at'],
  'public.search_items_fill': ['completed_at'],
  ...Object.fromEntries(layoutClockValues.map(([table, column]) => [table, [column]])),
};
for (const [table, column, reason] of layoutClockValues) {
  console.log(`${mode} compares only nullness for ${table}.${column} because ${reason}`);
}
const metadata = `select datname, datallowconn, datistemplate, pg_encoding_to_char(encoding), datlocprovider, datcollate, datctype, datlocale from pg_database order by datname collate "C"`;
const databaseSettings = `select d.datname, r.rolname, c.setting
  from pg_db_role_setting as s
  left join pg_database as d on d.oid = s.setdatabase
  left join pg_roles as r on r.oid = s.setrole
  cross join lateral unnest(s.setconfig) as c(setting)
  order by 1, 2, 3`;
function digest(text: string) {
  return createHash('sha256').update(text).digest('hex');
}
function snapshot(url: string, label: string) {
  const schema = run('pg_dump', ['--schema-only', '--restrict-key=DispatchArchiveEquivalence', '--dbname', url]);
  writeFileSync(join(output, `${label}.sql`), schema);
  const exclusions = JSON.stringify(ignore).replaceAll("'", "''");
  const scan = String.raw`
    with relations as (
      select format('%I.%I', n.nspname, c.relname) as name
      from pg_class c join pg_namespace n on c.relnamespace = n.oid
      where c.relkind in ('r','p','m') and n.nspname !~ '^pg_' and n.nspname <> 'information_schema'
    )
    select format(
      $query$select %L, count(*), encode(sha256(convert_to(
        coalesce(string_agg(line, E'\n' order by line collate "C"), ''), 'UTF8')), 'hex')
        from (select (to_jsonb(row) || coalesce(
          (select jsonb_object_agg(column_name, to_jsonb(row) -> column_name <> 'null'::jsonb)
           from unnest(%L::text[]) as columns(column_name)), '{}'::jsonb))::text as line
          from only %s as row) as data$query$,
      name,
      array(select jsonb_array_elements_text('${exclusions}'::jsonb -> name)),
      name
    ) from relations order by name collate "C"
    \gexec`;
  const rows = Object.fromEntries(
    run('psql', ['-XqAt', '-v', 'ON_ERROR_STOP=1', '--dbname', url], scan)
      .trim().split('\n').filter(Boolean).map((line) => {
        const [table, count, sha256] = line.split('|');
        if (!table || !count || !sha256) throw new Error(`Invalid table scan output: ${line}`);
        return [table, { count: Number(count), sha256 }];
      })
  );
  writeFileSync(join(output, `${label}.rows.json`), JSON.stringify(rows, null, 2) + '\n');
  return { schema, rows };
}
let failed = false;
function compare(name: string, fresh: unknown, restored: unknown) {
  if (JSON.stringify(fresh) === JSON.stringify(restored)) {
    console.log(`${mode} ${name}: equal`);
  } else {
    failed = true;
    console.error(`${mode} ${name}: DIFFERENT\nfresh: ${inspect(fresh)}\narchive: ${inspect(restored)}`);
  }
}
function compareSnapshot(freshUrl: string, restoredUrl: string, name: string) {
  const fresh = snapshot(freshUrl, `${mode}-${name}-fresh`);
  const restored = snapshot(restoredUrl, `${mode}-${name}-archive`);
  compare(`${name} schema (${fresh.schema.split('\n').length - 1} lines, pg_dump --schema-only, see dumps)`, digest(fresh.schema), digest(restored.schema));
  const tables = new Set([...Object.keys(fresh.rows), ...Object.keys(restored.rows)]);
  let different = 0;
  for (const table of tables) {
    if (JSON.stringify(fresh.rows[table]) !== JSON.stringify(restored.rows[table])) {
      different += 1;
      compare(`${name} ${table} rows`, fresh.rows[table], restored.rows[table]);
      if (fresh.rows[table]?.count === restored.rows[table]?.count && fresh.rows[table]) {
        const columnHashes = `select key, encode(sha256(convert_to(
          string_agg(value::text, E'\\n' order by value::text collate "C"), 'UTF8')), 'hex')
          from only ${table} as row cross join lateral jsonb_each(to_jsonb(row))
          group by key order by key collate "C"`;
        const actual = new Set(psql(restoredUrl, columnHashes).trim().split('\n'));
        const columns = psql(freshUrl, columnHashes).trim().split('\n')
          .filter((column) => !actual.has(column)).map((column) => column.split('|')[0]);
        console.error(`  columns with different value multisets: ${columns.join(', ')}`);
      }
    }
  }
  if (different === 0) console.log(`${mode} ${name} row counts and contents: equal`);
  const populated = Object.entries(fresh.rows).filter(([, row]) => row.count > 0).map(([table, row]) => `${table}=${row.count}`);
  console.log(`${mode} ${name} enumerated ${tables.size} application tables${populated.length ? `, populated: ${populated.join(', ')}` : ', 0 populated'}`);
  const turnTable = 'public.file_text_backlog_turn';
  if (fresh.rows[turnTable] && restored.rows[turnTable]) {
    const due = `select one, next_at <= now() from ${turnTable} order by one`;
    compare(`${name} fresh file text backlog turn is due`, 't|t', psql(freshUrl, due).trim());
    compare(`${name} restored file text backlog turn is due`, 't|t', psql(restoredUrl, due).trim());
  }
  const sequenceState = `select schemaname, sequencename, case when schemaname = 'public' and
    sequencename = 'events_id_seq' then (last_value is not null)::text else last_value::text end
    from pg_sequences where schemaname !~ '^pg_' order by schemaname collate "C", sequencename collate "C"`;
  compare(`${name} sequence state`, psql(freshUrl, sequenceState), psql(restoredUrl, sequenceState));
}
try {
  const fresh = await stackPostgres({ dir: join(dir, 'fresh'), run: 'fresh', env: options, prepare: mode === 'layout' ? prepare : undefined }).start(0);
  try {
    const restored = await stackPostgres({ dir: join(dir, 'archive'), run: 'archive', env: options, templateArchive: archivePath }).start(0);
    try {
      if (mode === 'two-builds') prepare(fresh.url);
      const freshAdmin = withDatabase(fresh.url, 'postgres');
      const restoredAdmin = withDatabase(restored.url, 'postgres');
      const expected = psql(freshAdmin, metadata);
      const actual = psql(restoredAdmin, metadata);
      if (!expected.includes('dispatch_e2e|') || !actual.includes('dispatch_e2e|')) throw new Error('Missing dispatch_e2e in cluster inventory');
      console.log(`${mode} archive databases: ${actual.trim().split('\n').map(line => line.split('|')[0]).join(', ')}`);
      compare('database inventory', expected, actual);
      compare('database and role settings', psql(freshAdmin, databaseSettings), psql(restoredAdmin, databaseSettings));
      compareSnapshot(fresh.url, restored.url, 'dispatch_e2e');
      if (mode === 'two-builds' && !failed) {
        const sql = `select (select count(*) from schema_migrations) > 0,
          (select count(*) from dashboard_builds), (select count(*) from dashboard_assets),
          (select count(*) from dashboard_build_assets)`;
        compare('web archive has migrations and zero published builds or assets', 't|0|0|0', psql(restored.url, sql).trim());
      }
      if (mode === 'layout') {
        for (const admin of [freshAdmin, restoredAdmin]) {
          psql(admin, 'create database compare_migrated template dispatch_e2e_migrated');
        }
        compareSnapshot(withDatabase(fresh.url, 'compare_migrated'), withDatabase(restored.url, 'compare_migrated'), 'dispatch_e2e_migrated');
      }
    } finally {
      await restored.stop(false);
    }
  } finally {
    await fresh.stop(false);
  }
} finally {
  rmSync(dir, { force: true, recursive: true });
}
if (failed) process.exitCode = 1;
