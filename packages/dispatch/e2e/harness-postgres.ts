import { type ChildProcess, execFile, spawn } from "node:child_process";
import { createHash } from "node:crypto";
import {
  chmodSync,
  closeSync,
  createReadStream,
  existsSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readdirSync,
  readFileSync,
  rmSync,
  statfsSync,
} from "node:fs";
import { basename, join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { goOutput } from "@legion/test-fixtures/go-command";

import {
  previousPgDigestVariable,
  previousPgKeyVariable,
  supervisedStackVariable,
} from "./cross-build-channel";
import { buildStallLibrary, diskStallDir, stallEnvironment } from "./disk-stall";
import { directoryKey, reapIfAbandoned, startTimeOf, stopReaping } from "./harness-reaper";
import {
  announceWait,
  Interrupted,
  interruptedBefore,
  Supervisor,
  watchOutput,
} from "./local-instance-support";
import { withDatabase } from "./pg-url";
import { stackDatabaseName as databaseName, migratedDatabaseName, sqlAt } from "./psql";

const execFileAsync = promisify(execFile);

export const pgImageVariable = "DISPATCH_E2E_PG_IMAGE";
export const pgBinVariable = "DISPATCH_E2E_PG_BIN";
export const pgConnectionsVariable = "DISPATCH_E2E_PG_CONNECTIONS";

const envoyDirectory = fileURLToPath(new URL("../../envoy", import.meta.url));
const connectionsArgs = ["run", "./internal/dispatch/store/cmd/connections"];
const superuserReserved = 3;
let maxConnections: Promise<number> | undefined;
async function readMaxConnections(env: NodeJS.ProcessEnv): Promise<number> {
  const given = env[pgConnectionsVariable];
  if (given !== undefined) {
    const server = positiveWholeNumber(given);
    if (server === undefined) {
      throw new Error(
        `The Dispatch e2e harness cannot start: ${pgConnectionsVariable}=${JSON.stringify(given)} ` +
          "is not a positive whole number of connections."
      );
    }
    return server + superuserReserved;
  }
  const named = `\`go ${connectionsArgs.join(" ")}\` in ${envoyDirectory}`;
  let stdout: string;
  try {
    stdout = await goOutput(connectionsArgs, { cwd: envoyDirectory });
  } catch (error) {
    throw new Error(
      "The Dispatch e2e harness cannot start: " +
        `${error instanceof Error ? error.message : String(error)}`
    );
  }
  const server = positiveWholeNumber(stdout);
  if (server === undefined) {
    throw new Error(
      `The Dispatch e2e harness cannot start: ${named} printed ${JSON.stringify(stdout)}, ` +
        "not a positive whole number of connections."
    );
  }
  return server + superuserReserved;
}
function positiveWholeNumber(text: string): number | undefined {
  const printed = /^([1-9][0-9]*)\n?$/.exec(text)?.[1];
  const value = printed === undefined ? Number.NaN : Number(printed);
  return Number.isSafeInteger(value) ? value : undefined;
}
const settings = [
  "shared_preload_libraries=pg_textsearch",
  "pg_textsearch.compress_segments=off",
  "fsync=off",
  "full_page_writes=off",
  "synchronous_commit=off",
  "shared_buffers=64MB",
  "jit=off",
  "max_parallel_workers_per_gather=0",
  "wal_level=minimal",
  "max_wal_senders=0",
  "checkpoint_timeout=60min",
  "max_wal_size=4GB",
];
const privatePostgresRoot = "/dev/shm";
const privatePostgresSpace = 1024 ** 3;
const tmpfsMagic = 0x1021994;

function privatePostgresRootFor(stackDir: string): string {
  let reason: string;
  try {
    const { type, bsize, bavail } = statfsSync(privatePostgresRoot);
    const free = bsize * bavail;
    if (type === tmpfsMagic && free >= privatePostgresSpace) return privatePostgresRoot;
    reason =
      type === tmpfsMagic
        ? `${privatePostgresRoot} has ${Math.floor(free / 2 ** 20)} MiB free, and the database needs ${privatePostgresSpace / 2 ** 20} MiB`
        : `${privatePostgresRoot} is not tmpfs`;
  } catch (error) {
    reason = `${privatePostgresRoot} cannot be read: ${error instanceof Error ? error.message : String(error)}`;
  }
  console.error(
    `e2e/harness-postgres.ts: the private PostgreSQL database is in the test's directory: ${reason}`
  );
  return stackDir;
}

async function serverSettings(env: NodeJS.ProcessEnv): Promise<string[]> {
  maxConnections ??= readMaxConnections(env);
  return [`max_connections=${await maxConnections}`, ...settings];
}
const socketPort = 5432;
const socketPathLimit = 107;

export interface StackDatabase {
  readonly url: string;
  readonly socketDirectory: string;
  stop(keepLog: boolean): Promise<void>;
}

export interface StackPostgres {
  readonly name: string;
  start(index: number, signal?: AbortSignal): Promise<StackDatabase>;
}

interface PreviousArchive {
  readonly path: string;
  readonly key: string;
  readonly digest: string;
  readonly commit: string;
}

async function fileSha256(path: string, signal?: AbortSignal): Promise<string> {
  const hash = createHash("sha256");
  for await (const chunk of createReadStream(path, { signal })) hash.update(chunk);
  return hash.digest("hex");
}

async function restorePreviousPostgres(
  bin: string,
  data: string,
  archive: PreviousArchive,
  signal?: AbortSignal
): Promise<void> {
  const since = Date.now();
  try {
    const expected = readFileSync(archive.key, "utf8");
    const [commit, postgresHash] = expected.split("\n", 2);
    if (commit !== archive.commit) {
      throw new Error(`the archive key names Dispatch B ${commit}, expected ${archive.commit}`);
    }
    const actualPostgresHash = await fileSha256(join(bin, "postgres"), signal);
    if (postgresHash !== `${actualPostgresHash}  -`) {
      throw new Error("the archive key names a different PostgreSQL binary");
    }
    const actualArchiveHash = await fileSha256(archive.path, signal);
    if (readFileSync(archive.digest, "utf8") !== `${actualArchiveHash}  -\n`) {
      throw new Error("the previous Dispatch PostgreSQL archive digest does not match");
    }
    mkdirSync(data);
    await untar("-xzf", archive.path, data, signal);
    if (readFileSync(join(data, "dispatch-e2e-template-key"), "utf8") !== expected) {
      throw new Error("the previous Dispatch PostgreSQL archive key does not match");
    }
    const { stdout, stderr } = await execFileAsync(join(bin, "pg_controldata"), [data], {
      env: { ...process.env, LC_ALL: "C" },
      signal,
    });
    if (
      stderr ||
      existsSync(join(data, "postmaster.pid")) ||
      !/^Database cluster state:\s+shut down$/m.test(stdout)
    ) {
      throw new Error(
        `the database was not cleanly shut down${stderr ? `: ${stderr.trim()}` : ""}`
      );
    }
  } catch (error) {
    throw new Error(
      `Cannot restore the previous Dispatch PostgreSQL archive ${archive.path}: ${error}`,
      {
        cause: error,
      }
    );
  }
  console.error(
    `e2e/harness-postgres.ts: restored a private B database in ${Date.now() - since} ms`
  );
}

async function untar(
  mode: "-xf" | "-xzf",
  archive: string,
  data: string,
  signal?: AbortSignal
): Promise<void> {
  const extract = new Supervisor();
  const abort = () => extract.interrupt();
  signal?.addEventListener("abort", abort, { once: true });
  if (signal?.aborted) abort();
  try {
    await extract.run(["tar", mode, archive, "-C", data], process.cwd());
  } finally {
    signal?.removeEventListener("abort", abort);
    await extract.stop(2_000);
  }
}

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
  moved bigint;
  total bigint := 0;
  columns_read int := 0;
  columns_total int;
  values_read bigint := 0;
  stale bigint := 0;
  found bigint;
  read_here bigint;
  where_stale text := '';
  migrated bigint := 0;
  move_ms constant bigint := (extract(epoch from move_by) * 1000)::bigint;
  sequence_target record;
  sequences_read int := 0;
  sequences_moved int := 0;
  seq_value bigint;
  seq_called boolean;
  seq_at timestamptz;
begin
  perform set_config('session_replication_role', 'replica', true);
  perform set_config('timezone', 'UTC', true);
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
           columns.attname as name, relations.relkind as kind
    from pg_attribute columns
      join pg_class relations on relations.oid = columns.attrelid
      join pg_namespace schemas on schemas.oid = relations.relnamespace
    where relations.relkind in ('r', 'p', 'm') and not relations.relispartition
      and schemas.nspname <> 'information_schema' and schemas.nspname !~ '^pg_'
      and columns.attnum > 0 and not columns.attisdropped and columns.attgenerated = ''
      and columns.atttypid in ('timestamptz'::regtype, 'timestamp'::regtype)
      and (relations.relkind = 'p' or pg_relation_size(relations.oid) > 0)
    order by 1, 2
  loop
    columns_read := columns_read + 1;
    if target.kind <> 'm' then
      execute format('update %s set %I = %I + $1 where %I between $2 and $3',
        target.relation, target.name, target.name, target.name)
        using move_by, built_from, built_to;
      get diagnostics moved = row_count;
      total := total + moved;
    end if;
    execute format(
      'select count(%I), count(*) filter (where %I >= $1 and %I < clock_timestamp() - $2) from %s',
      target.name, target.name, target.name, target.relation)
      into read_here, found using oldest_read, stale_after;
    values_read := values_read + read_here;
    if found > 0 then
      stale := stale + found;
      where_stale := where_stale || format('%s.%s (%s); ', target.relation, target.name, found);
    end if;
  end loop;
  for sequence_target in
    select format('%I.%I', schemas.nspname, relations.relname) as relation
    from pg_class relations
      join pg_namespace schemas on schemas.oid = relations.relnamespace
    where relations.relkind = 'S'
      and schemas.nspname <> 'information_schema' and schemas.nspname !~ '^pg_'
    order by 1
  loop
    sequences_read := sequences_read + 1;
    execute format('select last_value, is_called from %s', sequence_target.relation)
      into seq_value, seq_called;
    if seq_called then
      seq_at := to_timestamp(seq_value / 1000.0);
      if seq_at between built_from and built_to and clock_timestamp() - built_to < interval '1 hour' then
        seq_value := seq_value + move_ms;
        execute format('select setval(%L, $1, true)', sequence_target.relation) using seq_value;
        seq_at := to_timestamp(seq_value / 1000.0);
        sequences_moved := sequences_moved + 1;
      end if;
      if seq_at >= oldest_read and seq_at < clock_timestamp() - stale_after then
        stale := stale + 1;
        where_stale := where_stale ||
          format('%s.last_value = %s (%s); ', sequence_target.relation, seq_value, seq_at);
      end if;
    end if;
  end loop;
  if stale > 0 then
    raise exception '% stored time(s) or sequence value(s) stand more than % behind the clock '
      'after the move, so this database would answer on the archive''s age and not on this '
      'run''s: %', stale, stale_after, where_stale;
  end if;
  if to_regclass('public.schema_migrations') is not null then
    execute 'select count(*) from public.schema_migrations' into migrated;
  end if;
  if migrated > 0 and total = 0 then
    raise exception 'no stored time of this migrated database lies in the archive''s build '
      'window % .. %, over % of % timestamp columns: the move read the wrong window or the '
      'wrong columns, and the database would answer on the archive''s age',
      built_from, built_to, columns_read, columns_total;
  end if;
  create temp table ${archiveClockReport} (
    moved bigint, columns_read int, columns_total int, values_read bigint,
    sequences_moved int, sequences_read int, seconds double precision);
  insert into ${archiveClockReport}
    values (total, columns_read, columns_total, values_read, sequences_moved, sequences_read,
      extract(epoch from move_by));
end
$$`,
    `select format('%s of %s times in %s of %s timestamp columns and %s of %s sequences, moved by %s s',
       moved, values_read, columns_read, columns_total, sequences_moved, sequences_read,
       round(seconds::numeric, 3))
       from ${archiveClockReport}`,
  ];
}

async function rebaseArchiveClock(
  archive: string,
  data: string,
  admin: string,
  signal?: AbortSignal
): Promise<void> {
  const since = Date.now();
  // PLANT: a Bazel cache hit hands this run an archive built two hours ago, past the hour that
  // retires a dashboard build (api/dashboard_builds.go buildRetiredAfter). The clock file and the
  // stored times both move back, as they would be in an archive that old.
  const built = archiveWindow(archive, data);
  const twoHoursBack = (stamp: string): string =>
    `${new Date(Date.parse(stamp) - 2 * 60 * 60 * 1000).toISOString().slice(0, -1)}000Z`;
  const aged: ArchiveWindow = { from: twoHoursBack(built.from), to: twoHoursBack(built.to) };
  const ageTheArchive = `do $$
declare target record; planted_value bigint; planted_called boolean;
begin
  perform set_config('session_replication_role', 'replica', true);
  for target in
    select format('%I.%I', schemas.nspname, relations.relname) as relation, columns.attname as name
    from pg_attribute columns
      join pg_class relations on relations.oid = columns.attrelid
      join pg_namespace schemas on schemas.oid = relations.relnamespace
    where relations.relkind in ('r', 'p') and not relations.relispartition
      and schemas.nspname <> 'information_schema' and schemas.nspname !~ '^pg_'
      and columns.attnum > 0 and not columns.attisdropped and columns.attgenerated = ''
      and columns.atttypid in ('timestamptz'::regtype, 'timestamp'::regtype)
  loop
    execute format('update %s set %I = %I - interval ''2 hours'' where %I between $1 and $2',
      target.relation, target.name, target.name, target.name)
      using '${built.from}'::timestamptz, '${built.to}'::timestamptz;
  end loop;
  for target in
    select format('%I.%I', schemas.nspname, relations.relname) as relation
    from pg_class relations
      join pg_namespace schemas on schemas.oid = relations.relnamespace
    where relations.relkind = 'S' and schemas.nspname <> 'information_schema'
      and schemas.nspname !~ '^pg_'
  loop
    execute format('select last_value, is_called from %s', target.relation)
      into planted_value, planted_called;
    if planted_called
      and to_timestamp(planted_value / 1000.0) between '${built.from}'::timestamptz
        and '${built.to}'::timestamptz then
      execute format('select setval(%L, $1, true)', target.relation)
        using planted_value - 7200000;
    end if;
  end loop;
end
$$`;
  const statements = [ageTheArchive, ...rebaseStatements(aged)];
  const listed = await sqlAt(
    admin,
    [`select datname, datallowconn from pg_database where datname <> 'template0' order by 1`],
    signal
  );
  const reports: string[] = [];
  for (const row of listed.split("\n").filter((line) => line !== "")) {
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
    } finally {
      if (connectable === "f") {
        await sqlAt(admin, [`alter database ${name} with allow_connections false`], signal);
      }
    }
  }
  console.error(
    `e2e/harness-postgres.ts: moved the archive's stored times to this run's clock in ` +
      `${Date.now() - since} ms (${reports.join(", ")})`
  );
}

function socketUrl(user: string, database: string, socketDirectory: string): string {
  if (socketDirectory.includes(",")) {
    throw new Error(
      `The Dispatch e2e harness cannot start: the stack's socket directory ${socketDirectory} ` +
        "holds a comma, which pgx and libpq read as a list of hosts: run it with a TMPDIR whose " +
        "path holds none."
    );
  }
  const socketPath = join(socketDirectory, `.s.PGSQL.${socketPort}`);
  const length = Buffer.byteLength(socketPath);
  if (length > socketPathLimit) {
    throw new Error(
      `The Dispatch e2e harness cannot start: the stack's socket ${socketPath} is ${length} ` +
        `bytes, past the ${socketPathLimit} a unix socket path holds, so no server could bind ` +
        "it: run it with a shorter TMPDIR."
    );
  }
  return (
    `postgres://${user}@/${database}?host=${encodeURIComponent(socketDirectory)}` +
    `&port=${socketPort}&sslmode=disable`
  );
}

async function stackOf(
  signal: AbortSignal | undefined,
  started: () => Promise<StackDatabase>
): Promise<StackDatabase> {
  try {
    return await started();
  } catch (error) {
    if (signal?.aborted === true) throw error instanceof Interrupted ? error : new Interrupted();
    throw error;
  }
}

async function ready(
  url: string,
  what: string,
  gone: () => boolean,
  signal?: AbortSignal,
  pidOne = false
): Promise<void> {
  const statement = pidOne
    ? "select split_part(pg_read_file('postmaster.pid'), chr(10), 1)"
    : "select 1";
  const asked = pidOne ? "the pid of the server that answers" : "select 1";
  const [answers, answered] = pidOne
    ? ["answers as its container's process 1", "answered as its container's process 1"]
    : ["answers select 1", "answered select 1"];
  const since = Date.now();
  const waited = announceWait("e2e/harness-postgres.ts", `${what} ${answers}`);
  try {
    for (;;) {
      try {
        const answer = (await sqlAt(url, [statement], signal)).trim();
        if (!pidOne || answer === "1") return;
      } catch (error) {
        if (signal?.aborted === true) throw interruptedBefore(`${what} ${answered}`, since);
        const code = (error as NodeJS.ErrnoException).code;
        if (typeof code === "string" && code !== "ABORT_ERR") {
          throw new Error(
            `The Dispatch e2e harness cannot start: psql, which asks ${what} for ${asked}, could ` +
              `not be started: ${error instanceof Error ? error.message : String(error)}`
          );
        }
        if (gone()) {
          throw new Error(
            `The Dispatch e2e harness cannot start: ${what} stopped before it ${answered}: ` +
              `${error instanceof Error ? error.message : String(error)}`
          );
        }
      }
      await sleep(200, undefined, { signal }).catch(() => {});
    }
  } finally {
    waited();
  }
}

function postmasterGone(data: string): () => boolean {
  let pid = Number.NaN;
  try {
    pid = Number(readFileSync(join(data, "postmaster.pid"), "utf8").split("\n")[0]);
  } catch {}
  return () => {
    if (!Number.isInteger(pid) || pid <= 0) return true;
    try {
      process.kill(pid, 0);
      return false;
    } catch (error) {
      return (error as NodeJS.ErrnoException).code === "ESRCH";
    }
  };
}

const pgCtlStartWait = String(365 * 24 * 60 * 60);

function killServersOf(data: string): void {
  let pids: string[];
  try {
    pids = readdirSync("/proc").filter((entry) => /^\d+$/.test(entry));
  } catch {
    return;
  }
  for (const pid of pids) {
    let argv: string[];
    try {
      argv = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0");
    } catch {
      continue;
    }
    const at = argv.indexOf("-D");
    if (at < 0 || argv[at + 1] !== data || !(argv[0] ?? "").endsWith("postgres")) continue;
    try {
      process.kill(Number(pid), "SIGKILL");
    } catch {}
  }
}

function clusterKey(data: string): string {
  return `Postgres ${data}`;
}

const logTailLines = 20;

interface LoggedStart {
  readonly pid: number | undefined;
  readonly ended: Promise<void>;
}

function startLogged(
  file: string,
  args: readonly string[],
  log: string,
  options: {
    readonly env?: NodeJS.ProcessEnv;
    readonly signal?: AbortSignal;
    readonly killSignal?: NodeJS.Signals;
  } = {}
): LoggedStart {
  const { env, signal, killSignal = "SIGTERM" } = options;
  const output = openSync(log, "a");
  let child: ChildProcess;
  try {
    child = spawn(file, args, { env, stdio: ["ignore", output, output] });
  } finally {
    closeSync(output);
  }
  const ended = Promise.withResolvers<void>();
  const tail = (): string => {
    try {
      return readFileSync(log, "utf8").trimEnd().split("\n").slice(-logTailLines).join("\n");
    } catch {
      return "";
    }
  };
  const interrupt = (): void => {
    child.kill(killSignal);
  };
  signal?.addEventListener("abort", interrupt, { once: true });
  child.once("error", (error) => {
    signal?.removeEventListener("abort", interrupt);
    ended.reject(error);
  });
  child.once("exit", (code, exitSignal) => {
    signal?.removeEventListener("abort", interrupt);
    if (code === 0) ended.resolve();
    else {
      ended.reject(
        new Error(
          `\`${[basename(file), ...args].join(" ")}\` exited ${code ?? exitSignal} (${log}): ${tail()}`
        )
      );
    }
  });
  if (signal?.aborted === true) interrupt();
  ended.promise.catch(() => {});
  return { ended: ended.promise, pid: child.pid };
}

async function startCluster(
  bin: string,
  data: string,
  dir: string,
  what: string,
  env: NodeJS.ProcessEnv,
  server: NodeJS.ProcessEnv,
  signal?: AbortSignal
): Promise<void> {
  const options = [
    `-p ${socketPort}`,
    "-c listen_addresses=",
    `-k ${dir}`,
    "-c dynamic_shared_memory_type=mmap",
    ...(await serverSettings(env)).map((s) => `-c ${s}`),
  ];
  const pgCtl = join(bin, "pg_ctl");
  const stopArgs = ["-D", data, "-m", "immediate", "-w", "stop"];
  const stop = [pgCtl, ...stopArgs];
  const since = Date.now();
  const waited = announceWait(
    "e2e/harness-postgres.ts",
    `${what} takes connections (pg_ctl -w start)`
  );
  try {
    const starting = startLogged(
      pgCtl,
      [
        "-D",
        data,
        "-l",
        join(dir, "postgres.log"),
        "-o",
        options.join(" "),
        "-t",
        pgCtlStartWait,
        "-w",
        "start",
      ],
      join(dir, "pg_ctl.log"),
      { env: server, killSignal: "SIGINT", signal }
    );
    reapIfAbandoned(clusterKey(data), {
      awaits: starting.pid,
      commands: [stop],
      needs: join(data, "postmaster.pid"),
      start: startTimeOf(starting.pid),
    });
    await starting.ended;
    reapIfAbandoned(clusterKey(data), { commands: [stop] });
  } catch (error) {
    await execFileAsync(pgCtl, stopArgs).catch(() => {});
    if (signal?.aborted === true) killServersOf(data);
    stopReaping(clusterKey(data));
    if (signal?.aborted === true) throw interruptedBefore(`${what} took connections`, since);
    throw new Error(
      `The Dispatch e2e harness cannot start: ${what} did not start ` +
        `(${join(dir, "postgres.log")}): ${error instanceof Error ? error.message : String(error)}`
    );
  } finally {
    waited();
  }
}

const privateClusters = {
  restored: { database: databaseName, what: "the restored Postgres" },
  prebuilt: { database: databaseName, what: "the prebuilt Postgres" },
  fresh: { database: "postgres", what: "the fresh Postgres" },
} as const;

async function startPrivateCluster(
  kind: keyof typeof privateClusters,
  bin: string,
  data: string,
  dir: string,
  env: NodeJS.ProcessEnv,
  server: NodeJS.ProcessEnv,
  signal?: AbortSignal
): Promise<StackDatabase> {
  const { database, what } = privateClusters[kind];
  const url = socketUrl("postgres", database, dir);
  const settings = await serverSettings(env);
  if (signal?.aborted) throw new Interrupted(`interrupted before starting ${what}`);
  // Own the postmaster as a direct child. Cleanup does not depend on pg_ctl or its pid file.
  const supervisor = new Supervisor();
  const argv = [
    join(bin, "postgres"),
    "-D",
    data,
    "-p",
    String(socketPort),
    "-k",
    dir,
    "-c",
    "listen_addresses=",
    ...settings.flatMap((setting) => ["-c", setting]),
  ];
  const running = supervisor.startPiped("the private Postgres", argv, dir, server);
  const log = join(dir, "postgres.log");
  const output = watchOutput(running, log, () => {});
  const stop = async (): Promise<void> => {
    await supervisor.stopOne(running.child, 2_000, "SIGQUIT");
    await output.drained;
  };
  try {
    await Promise.race([
      ready(
        url,
        what,
        () => running.child.exitCode !== null || running.child.signalCode !== null,
        signal
      ),
      supervisor.firstExit(),
    ]);
    return { socketDirectory: dir, url, stop };
  } catch (error) {
    await stop();
    throw new Error(`${what} did not start (${log}): ${error}`, { cause: error });
  }
}

interface Stall {
  readonly dir: string;
  readonly environment: Readonly<Record<string, string>>;
  built(): Promise<void>;
}

function stallOf(env: NodeJS.ProcessEnv): Stall | undefined {
  const dir = diskStallDir(env);
  if (dir === undefined) return undefined;
  let build: Promise<void> | undefined;
  return {
    built: () => {
      build ??= buildStallLibrary(dir);
      return build;
    },
    dir,
    environment: stallEnvironment(dir),
  };
}

function binariesProvider(
  dir: string,
  bin: string,
  env: NodeJS.ProcessEnv,
  stall: Stall | undefined,
  templateArchive: string | undefined,
  prepare: ((url: string) => Promise<void>) | undefined
): StackPostgres {
  for (const tool of ["initdb", "pg_ctl"]) {
    if (!existsSync(join(bin, tool))) {
      throw new Error(
        `The Dispatch e2e harness cannot start: ${pgBinVariable}=${bin} holds no ${tool}. It ` +
          "must name the directory of a Postgres installation, the one holding initdb and pg_ctl."
      );
    }
  }
  const server: NodeJS.ProcessEnv =
    stall === undefined ? process.env : { ...process.env, ...stall.environment };
  const previousKey = env[previousPgKeyVariable];
  const freshWebStack = env[supervisedStackVariable] === "web";
  const previousDigest = env[previousPgDigestVariable];
  let previousArchive: PreviousArchive | undefined;
  if (previousKey || previousDigest) {
    const commit = env.DISPATCH_E2E_EXPECTED_PREVIOUS_RELEASE;
    if (!previousKey || !previousDigest || !templateArchive || !commit) {
      throw new Error("the previous Dispatch PostgreSQL archive needs its key, digest and release");
    }
    previousArchive = { path: templateArchive, key: previousKey, digest: previousDigest, commit };
  }
  let template: Promise<string> | undefined;
  const initializeArgs = (data: string): string[] => [
    "-D",
    data,
    "-U",
    "postgres",
    "--auth=trust",
    "--no-sync",
    "-E",
    "UTF8",
  ];
  const seed = async (admin: string, url: string, signal?: AbortSignal): Promise<void> => {
    await sqlAt(admin, [`create database ${databaseName}`], signal);
    await sqlAt(url, ["create extension vector"], signal);
  };
  const extractWithStall = async (
    archive: string,
    data: string,
    signal?: AbortSignal
  ): Promise<void> => {
    const [extracted, built] = await Promise.allSettled([
      untar("-xf", archive, data, signal),
      stall?.built(),
    ]);
    if (extracted.status === "rejected") throw extracted.reason;
    if (built.status === "rejected") throw built.reason;
  };
  const makeTemplate = async (signal?: AbortSignal): Promise<string> => {
    const templateDir = join(dir, "template");
    const data = join(templateDir, "pgdata");
    mkdirSync(templateDir, { recursive: true });
    await execFileAsync(join(bin, "initdb"), initializeArgs(data), {
      env: { ...process.env, TZ: "UTC" },
    });
    await stall?.built();
    await startCluster(
      bin,
      data,
      templateDir,
      "the stacks' Postgres template",
      env,
      server,
      signal
    );
    const stop = async (): Promise<void> => {
      await execFileAsync(join(bin, "pg_ctl"), ["-D", data, "-m", "fast", "-w", "stop"]);
      stopReaping(clusterKey(data));
    };
    try {
      const admin = socketUrl("postgres", "postgres", templateDir);
      await ready(admin, "the stacks' Postgres template", postmasterGone(data), signal);
      const url = socketUrl("postgres", databaseName, templateDir);
      await seed(admin, url, signal);
      if (prepare !== undefined) {
        await prepare(url);
        await sqlAt(
          admin,
          [
            `create database ${migratedDatabaseName} template ${databaseName} allow_connections false`,
          ],
          signal
        );
      }
    } catch (error) {
      await stop().catch(() => {});
      throw error;
    }
    await stop().catch((error: unknown) => {
      throw new Error(
        "The Dispatch e2e harness cannot start: the stacks' Postgres template's server would not " +
          "stop, and no stack starts from a copy of a running server: " +
          `${error instanceof Error ? error.message : String(error)}`
      );
    });
    return data;
  };
  return {
    name: `the Postgres binaries in ${bin}`,
    start: (index, signal) =>
      stackOf(signal, async (): Promise<StackDatabase> => {
        const stackDir = join(dir, `worker-${index}`);
        const data = join(stackDir, "pgdata");
        mkdirSync(stackDir, { recursive: true });
        if (previousArchive || freshWebStack) {
          const url = socketUrl("postgres", databaseName, stackDir);
          const scratch = mkdtempSync(
            join(privatePostgresRootFor(stackDir), "dispatch-e2e-release-pg-")
          );
          const key = directoryKey(scratch);
          reapIfAbandoned(key, { commands: [["rm", "-rf", "--", scratch]] });
          const removeScratch = (): void => {
            rmSync(scratch, { force: true, recursive: true });
            stopReaping(key);
          };
          const privateData = join(scratch, "pgdata");
          const databaseSource = previousArchive
            ? "restored earlier-B"
            : templateArchive === undefined
              ? "fresh web"
              : "prebuilt web";
          console.error(
            `e2e/harness-postgres.ts: ${databaseSource} PostgreSQL data in ${privateData}`
          );
          let db: StackDatabase | undefined;
          try {
            if (previousArchive) {
              // Do not migrate the restored database until B is serving and A upgrades it.
              await restorePreviousPostgres(bin, privateData, previousArchive, signal);
              await stall?.built();
              db = await startPrivateCluster(
                "restored",
                bin,
                privateData,
                stackDir,
                env,
                server,
                signal
              );
            } else if (templateArchive !== undefined) {
              mkdirSync(privateData);
              await extractWithStall(templateArchive, privateData, signal);
              db = await startPrivateCluster(
                "prebuilt",
                bin,
                privateData,
                stackDir,
                env,
                server,
                signal
              );
              await rebaseArchiveClock(
                templateArchive,
                privateData,
                withDatabase(db.url, "postgres"),
                signal
              );
            } else {
              await stall?.built();
              const initialize = new Supervisor();
              const abort = () => initialize.interrupt();
              signal?.addEventListener("abort", abort, { once: true });
              if (signal?.aborted) abort();
              try {
                await initialize.run(
                  [join(bin, "initdb"), ...initializeArgs(privateData)],
                  stackDir,
                  {
                    ...server,
                    TZ: "UTC",
                  }
                );
              } finally {
                signal?.removeEventListener("abort", abort);
                await initialize.stop(2_000);
              }
              db = await startPrivateCluster(
                "fresh",
                bin,
                privateData,
                stackDir,
                env,
                server,
                signal
              );
              await seed(db.url, url, signal);
            }
          } catch (error) {
            await db?.stop(true);
            removeScratch();
            throw error;
          }
          const stopDatabase = db.stop;
          return {
            socketDirectory: stackDir,
            url,
            async stop(keepLog) {
              await stopDatabase(keepLog);
              removeScratch();
            },
          };
        }
        if (templateArchive !== undefined) {
          mkdirSync(data);
          await extractWithStall(templateArchive, data, signal);
        } else {
          template ??= makeTemplate(signal);
          await execFileAsync("cp", ["-a", await template, data]);
        }
        console.error(`startup phase ${Date.now() / 1000} stack ${index}'s Postgres files ready`);
        const what = `stack ${index}'s Postgres`;
        await startCluster(bin, data, stackDir, what, env, server, signal);
        const stop = async (): Promise<void> => {
          await execFileAsync(join(bin, "pg_ctl"), ["-D", data, "-m", "immediate", "-w", "stop"]);
          stopReaping(clusterKey(data));
        };
        const url = socketUrl("postgres", databaseName, stackDir);
        try {
          await ready(url, what, postmasterGone(data), signal);
          if (templateArchive !== undefined) {
            await rebaseArchiveClock(
              templateArchive,
              data,
              socketUrl("postgres", "postgres", stackDir),
              signal
            );
          }
        } catch (error) {
          await stop().catch(() => {});
          throw error;
        }
        return { socketDirectory: stackDir, url, stop };
      }),
  };
}

async function containerLog(container: string, tail: "20" | "all" = "20"): Promise<string> {
  try {
    const { stdout, stderr } = await execFileAsync("docker", ["logs", "--tail", tail, container], {
      maxBuffer: 64 * 1024 * 1024,
    });
    const lines = `${stdout}${stderr}`.trim();
    return lines === "" ? "it logged nothing" : lines;
  } catch (error) {
    return `its log could not be read: ${error instanceof Error ? error.message : String(error)}`;
  }
}

function imageProvider(
  image: string,
  dir: string,
  run: string,
  env: NodeJS.ProcessEnv,
  stall: Stall | undefined
): StackPostgres {
  if (process.platform === "darwin") {
    throw new Error(
      `The Dispatch e2e harness cannot start: ${pgImageVariable} serves each stack's Postgres on ` +
        "a unix socket in a directory docker mounts into the container, and a docker engine in a " +
        "VM (Docker Desktop, colima, and every engine on macOS) carries no unix socket out of " +
        "that VM. Name a local Postgres installation's " +
        `directory, the one holding initdb and pg_ctl, in ${pgBinVariable} instead, and unset ` +
        `${pgImageVariable}.`
    );
  }
  const stalled =
    stall === undefined
      ? []
      : [
          "--volume",
          `${stall.dir}:${stall.dir}:ro`,
          ...Object.entries(stall.environment).flatMap(([name, value]) => [
            "--env",
            `${name}=${value}`,
          ]),
        ];
  return {
    name: `the Postgres image ${image}`,
    start: (index, signal) =>
      stackOf(signal, async (): Promise<StackDatabase> => {
        const what = `stack ${index}'s Postgres`;
        const started = await serverSettings(env);
        await stall?.built();
        const container = `dispatch-e2e-pg-${run}-${index}`;
        const socketDirectory = join(dir, `pg-${index}`);
        const url = socketUrl("postgres:dispatch", databaseName, socketDirectory);
        mkdirSync(socketDirectory, { recursive: true });
        chmodSync(socketDirectory, 0o777);
        const key = `Postgres container ${container}`;
        const removal = ["rm", "--force", "--volumes", container];
        const remove = async (): Promise<void> => {
          await execFileAsync("docker", removal).catch(() => {});
          stopReaping(key);
        };
        try {
          const running = execFileAsync("docker", [
            "run",
            "--detach",
            "--shm-size",
            "1g",
            "--name",
            container,
            "--user",
            "postgres",
            "--volume",
            `${socketDirectory}:/var/run/postgresql`,
            "--env",
            "POSTGRES_PASSWORD=dispatch",
            "--env",
            `POSTGRES_DB=${databaseName}`,
            "--env",
            "POSTGRES_INITDB_ARGS=--no-sync",
            ...stalled,
            image,
            "-c",
            "listen_addresses=",
            ...started.flatMap((setting) => ["-c", setting]),
          ]);
          reapIfAbandoned(key, {
            awaits: running.child.pid,
            commands: [["docker", ...removal]],
            start: startTimeOf(running.child.pid),
          });
          await running;
          reapIfAbandoned(key, { commands: [["docker", ...removal]] });
        } catch (error) {
          const said = await containerLog(container);
          await remove();
          throw new Error(
            `The Dispatch e2e harness cannot start: ${what} did not start from ${image}: ` +
              `${error instanceof Error ? error.message : String(error)}; the container said: ${said}`
          );
        }
        const watching = new AbortController();
        let exited = false;
        execFileAsync("docker", ["wait", container], { signal: watching.signal }).then(
          () => {
            exited = true;
          },
          () => {}
        );
        try {
          await ready(url, what, () => exited, signal, true);
          await sqlAt(url, ["create extension if not exists vector"], signal);
        } catch (error) {
          if (error instanceof Interrupted) {
            await remove();
            throw error;
          }
          const said = await containerLog(container);
          await remove();
          throw new Error(
            `The Dispatch e2e harness cannot start: ${what} came up from ${image} on its socket in ` +
              `${socketDirectory} and then ${error instanceof Error ? error.message : String(error)}; ` +
              `the container said: ${said}`
          );
        } finally {
          watching.abort();
        }
        return {
          socketDirectory,
          url,
          stop: async (keepLog) => {
            if (keepLog) {
              console.error(
                `e2e/harness-postgres.ts: ${what} (container ${container}) logged:\n` +
                  (await containerLog(container, "all"))
              );
            }
            await execFileAsync("docker", removal);
            stopReaping(key);
          },
        };
      }),
  };
}

export function stackPostgres(options: {
  readonly dir: string;
  readonly run: string;
  readonly env?: NodeJS.ProcessEnv;
  readonly templateArchive?: string;
  readonly prepare?: (url: string) => Promise<void>;
}): StackPostgres | undefined {
  const env = options.env ?? process.env;
  const image = (env[pgImageVariable] ?? "").trim();
  const bin = (env[pgBinVariable] ?? "").trim();
  if (image !== "" && bin !== "") {
    throw new Error(
      `${pgImageVariable} and ${pgBinVariable} both name a Postgres for this run's stacks. Set ` +
        "one of them: the image is a `docker run` per stack, the directory a server per stack " +
        "from its initdb and pg_ctl."
    );
  }
  if (options.templateArchive && bin === "") {
    throw new Error("preparing a Postgres template requires the Postgres binaries");
  }
  const stall = stallOf(env);
  if (image !== "") return imageProvider(image, options.dir, options.run, env, stall);
  if (bin !== "")
    return binariesProvider(options.dir, bin, env, stall, options.templateArchive, options.prepare);
  return undefined;
}
