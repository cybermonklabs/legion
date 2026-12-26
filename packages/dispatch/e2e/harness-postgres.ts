import { type ChildProcess, execFile, spawn } from "node:child_process";
import { createHash } from "node:crypto";
import {
  chmodSync,
  closeSync,
  createReadStream,
  existsSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
} from "node:fs";
import { basename, join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { goOutput } from "@legion/test-fixtures/go-command";

import { previousPgDigestVariable, previousPgKeyVariable } from "./cross-build-channel";
import { buildStallLibrary, diskStallDir, stallEnvironment } from "./disk-stall";
import { reapIfAbandoned, startTimeOf, stopReaping } from "./harness-reaper";
import {
  announceWait,
  Interrupted,
  interruptedBefore,
  observePhase,
  Supervisor,
  watchOutput,
} from "./local-instance-support";
import { sqlAt } from "./psql";

const execFileAsync = promisify(execFile);

export const pgImageVariable = "DISPATCH_E2E_PG_IMAGE";
export const pgBinVariable = "DISPATCH_E2E_PG_BIN";
export const pgConnectionsVariable = "DISPATCH_E2E_PG_CONNECTIONS";

const databaseName = "dispatch_e2e";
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
    await execFileAsync("tar", ["-xzf", archive.path, "-C", data], { signal });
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

async function startRestoredCluster(
  bin: string,
  data: string,
  dir: string,
  env: NodeJS.ProcessEnv,
  server: NodeJS.ProcessEnv,
  signal?: AbortSignal
): Promise<StackDatabase> {
  const url = socketUrl("postgres", databaseName, dir);
  const settings = await serverSettings(env);
  if (signal?.aborted) throw new Interrupted("interrupted before starting the restored Postgres");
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
  const observation = new AbortController();
  let sampleTimer: NodeJS.Timeout | undefined;
  let samples = 0;
  const stopObserver = (): void => {
    if (observation.signal.aborted) return;
    observation.abort();
    clearTimeout(sampleTimer);
    signal?.removeEventListener("abort", stopObserver);
    running.child.off("exit", stopObserver);
    observePhase("private SQL sampler stopped", { samples });
  };
  const sample = async (): Promise<void> => {
    if (observation.signal.aborted) return;
    samples += 1;
    const started = process.hrtime.bigint().toString();
    try {
      const activity = await sqlAt(
        `${url}&application_name=dispatch-e2e-observer&connect_timeout=1` +
          "&options=-c%20default_transaction_read_only%3Don%20-c%20statement_timeout%3D750ms",
        [
          `WITH activity AS (
             SELECT pid, leader_pid, backend_type, state, wait_event_type, wait_event,
               round(extract(epoch FROM clock_timestamp() - xact_start) * 1000) AS xact_ms,
               round(extract(epoch FROM clock_timestamp() - query_start) * 1000) AS query_ms,
               substring(upper(ltrim(query)) FROM '^[A-Z]+') AS command,
               octet_length(query) AS query_bytes, query_id,
               pg_blocking_pids(pid) AS blockers
             FROM pg_stat_activity
             WHERE datname = current_database() AND pid <> pg_backend_pid()
           )
           SELECT json_build_object(
             'server_at', clock_timestamp(),
             'connections', (SELECT count(*) FROM activity),
             'idle', (SELECT count(*) FROM activity WHERE state = 'idle'),
             'activity', (SELECT coalesce(json_agg(a ORDER BY pid), '[]'::json)
               FROM activity a WHERE state IS DISTINCT FROM 'idle'
                 OR pid IN (SELECT unnest(blockers) FROM activity)),
             'waiting_locks', (SELECT coalesce(json_agg(json_build_object(
               'pid', pid, 'type', locktype, 'mode', mode, 'relation_oid', relation,
               'transactionid', transactionid, 'classid', classid, 'objid', objid
             ) ORDER BY pid), '[]'::json) FROM pg_locks
               WHERE NOT granted AND pid IN (SELECT pid FROM activity))
           )`,
        ],
        AbortSignal.any([observation.signal, AbortSignal.timeout(1_500)])
      );
      observePhase("private SQL sample", {
        sample: samples,
        started_mono_ns: started,
        activity: JSON.parse(activity),
      });
    } catch (error) {
      observePhase("private SQL sample unavailable", {
        sample: samples,
        code: (error as NodeJS.ErrnoException).code ?? "query-failed",
        stopped: observation.signal.aborted,
      });
    }
    if (samples >= 120) stopObserver();
    if (!observation.signal.aborted) {
      sampleTimer = setTimeout(() => void sample(), 1_000);
      sampleTimer.unref();
    }
  };
  if (env.DISPATCH_E2E_OBSERVER === "1") {
    signal?.addEventListener("abort", stopObserver, { once: true });
    running.child.once("exit", stopObserver);
    if (signal?.aborted) stopObserver();
  }
  const stop = async (): Promise<void> => {
    if (env.DISPATCH_E2E_OBSERVER === "1") stopObserver();
    await supervisor.stopOne(running.child, 2_000, "SIGQUIT");
    await output.drained;
  };
  try {
    await Promise.race([
      ready(
        url,
        "the restored Postgres",
        () => running.child.exitCode !== null || running.child.signalCode !== null,
        signal
      ),
      supervisor.firstExit(),
    ]);
    observePhase("private Postgres ready", { child_pid: running.child.pid });
    if (env.DISPATCH_E2E_OBSERVER === "1" && !observation.signal.aborted) void sample();
    return { socketDirectory: dir, url, stop };
  } catch (error) {
    await stop();
    throw new Error(`The restored Postgres did not start (${log}): ${error}`, { cause: error });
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
  const makeTemplate = async (signal?: AbortSignal): Promise<string> => {
    const templateDir = join(dir, "template");
    const data = join(templateDir, "pgdata");
    mkdirSync(templateDir, { recursive: true });
    if (templateArchive !== undefined) {
      mkdirSync(data);
      await execFileAsync("tar", ["-xf", templateArchive, "-C", data], { signal });
      return data;
    }
    await execFileAsync(
      join(bin, "initdb"),
      ["-D", data, "-U", "postgres", "--auth=trust", "--no-sync", "-E", "UTF8"],
      { env: { ...process.env, TZ: "UTC" } }
    );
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
      await sqlAt(admin, [`create database ${databaseName}`], signal);
      const url = socketUrl("postgres", databaseName, templateDir);
      await sqlAt(url, ["create extension vector"], signal);
      await prepare?.(url);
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
        if (previousArchive) {
          await restorePreviousPostgres(bin, data, previousArchive, signal);
          return startRestoredCluster(bin, data, stackDir, env, server, signal);
        }
        template ??= makeTemplate(signal);
        await execFileAsync("cp", ["-a", await template, data]);
        const what = `stack ${index}'s Postgres`;
        await startCluster(bin, data, stackDir, what, env, server, signal);
        const stop = async (): Promise<void> => {
          await execFileAsync(join(bin, "pg_ctl"), ["-D", data, "-m", "immediate", "-w", "stop"]);
          stopReaping(clusterKey(data));
        };
        const url = socketUrl("postgres", databaseName, stackDir);
        try {
          await ready(url, what, postmasterGone(data), signal);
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
