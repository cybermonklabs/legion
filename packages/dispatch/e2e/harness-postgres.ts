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

import { rebaseArchiveClock } from "./archive-clock";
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
import {
  stackDatabaseName as databaseName,
  databaseUrl,
  migratedDatabaseName,
  openPsql,
  sql,
  sqlAt,
} from "./psql";
import { joinErrors, messageOf, tearDown } from "./teardown-errors";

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
  "dynamic_shared_memory_type=mmap",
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

async function untar(archive: string, data: string, signal?: AbortSignal): Promise<void> {
  const extract = new Supervisor();
  const abort = () => extract.interrupt();
  signal?.addEventListener("abort", abort, { once: true });
  if (signal?.aborted) abort();
  try {
    await extract.run(["tar", "-xf", archive, "-C", data], process.cwd());
  } finally {
    signal?.removeEventListener("abort", abort);
    await extract.stop(2_000);
  }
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

// psql prints no SQLSTATE for a connection it could not open, so this matches the server's own
// text for SQLSTATE 3D000, a database that does not exist. The bundled PostgreSQL carries no
// message translations, so that text does not change with the locale.
const undefinedDatabase = /\bdatabase "([^"]+)" does not exist/;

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
        // An image's entrypoint answers from a temporary server before it creates POSTGRES_DB, so
        // there a missing database only means process 1 has not started yet.
        const stderr =
          error instanceof Error && "stderr" in error ? String(error.stderr).trim() : "";
        const missing = pidOne ? null : undefinedDatabase.exec(stderr);
        if (missing !== null) {
          throw new Error(
            `The Dispatch e2e harness cannot start: ${what} takes connections but holds no ` +
              `database ${missing[1]} (SQLSTATE 3D000), and no wait can make one: ${stderr}`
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
    // `pg_ctl -D` reads the data directory's postmaster.pid, so the run keeps it while this is held.
    reapIfAbandoned(clusterKey(data), {
      awaits: starting.pid,
      commands: [stop],
      keeps: data,
      needs: join(data, "postmaster.pid"),
      start: startTimeOf(starting.pid),
    });
    await starting.ended;
    reapIfAbandoned(clusterKey(data), { commands: [stop], keeps: data });
  } catch (error) {
    const stopFailure = await execFileAsync(pgCtl, stopArgs).then(
      () => undefined,
      (failure: unknown) =>
        new Error(`the stop of ${what}, which did not start, failed: ${messageOf(failure)}`, {
          cause: failure,
        })
    );
    if (signal?.aborted === true) killServersOf(data);
    // A server pg_ctl could not stop stays with the reaper, which stops it once this process ends.
    if (stopFailure === undefined) stopReaping(clusterKey(data));
    if (signal?.aborted === true) {
      // An interrupted start ends as Interrupted (stackOf), so the stop's failure goes to stderr.
      if (stopFailure !== undefined)
        console.error(`e2e/harness-postgres.ts: ${stopFailure.message}`);
      throw interruptedBefore(`${what} took connections`, since);
    }
    throw joinErrors(
      new Error(
        `The Dispatch e2e harness cannot start: ${what} did not start ` +
          `(${join(dir, "postgres.log")}): ${messageOf(error)}`
      ),
      stopFailure === undefined ? [] : [stopFailure],
      `${what} did not start`
    );
  } finally {
    waited();
  }
}

async function startPrivateCluster(
  bin: string,
  data: string,
  dir: string,
  env: NodeJS.ProcessEnv,
  server: NodeJS.ProcessEnv,
  signal?: AbortSignal,
  database = databaseName
): Promise<StackDatabase> {
  const url = socketUrl("postgres", database, dir);
  const what = database === databaseName ? "the restored Postgres" : "the fresh Postgres";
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
    return await tearDown(
      { error: new Error(`${what} did not start (${log}): ${error}`, { cause: error }) },
      [[`the stop of ${what}, which did not start`, stop]],
      `${what} did not start`
    );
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
    const settled = await Promise.allSettled([untar(archive, data, signal), stall?.built()]);
    const failures = settled.flatMap((result) =>
      result.status === "rejected" ? [result.reason] : []
    );
    const [first, ...rest] = failures;
    if (failures.length > 0) throw joinErrors(first, rest, `the extraction of ${archive}`);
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
      return await tearDown(
        { error },
        [["the stop of the stacks' Postgres template, which was not made", stop]],
        "the stacks' Postgres template was not made"
      );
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
          const databaseSource = previousArchive ? "restored earlier-B" : "fresh web";
          console.error(
            `e2e/harness-postgres.ts: ${databaseSource} PostgreSQL data in ${privateData}`
          );
          let db: StackDatabase | undefined;
          try {
            if (previousArchive) {
              // Do not migrate the restored database until B is serving and A upgrades it.
              await restorePreviousPostgres(bin, privateData, previousArchive, signal);
              await stall?.built();
              db = await startPrivateCluster(bin, privateData, stackDir, env, server, signal);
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
                bin,
                privateData,
                stackDir,
                env,
                server,
                signal,
                "postgres"
              );
              await seed(db.url, url, signal);
            }
          } catch (error) {
            return await tearDown(
              { error },
              [
                [
                  `the stop of the ${databaseSource} PostgreSQL, which did not start`,
                  async () => {
                    await db?.stop(true);
                    // Only after the stop: the reaper removes the data of a server left running.
                    removeScratch();
                  },
                ],
              ],
              `stack ${index}'s ${databaseSource} PostgreSQL did not start`
            );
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
          return await tearDown(
            { error },
            [[`the stop of ${what}, which did not start`, stop]],
            what
          );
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

export type KeptClass = "restored" | "fires" | "server";

/**
 * A notice the restore sends at its end, as an ordinary trigger of a table it puts back would
 * send it for the restore's own deletes and inserts. The restore runs under
 * session_replication_role = replica, where no ordinary trigger fires, and a server learns of
 * some writes only by such a notice: the delivery workers, for one, read delivery_settings again
 * only when dispatch_delivery_settings arrives (internal/dispatch/delivery/settings_cache.go), so
 * without it they would keep the settings of the row before. Each entry is a pg_notify call of a
 * trigger function as the catalog spells it, its whitespace folded to one space. A payload that
 * is a string literal is sent once, and only where the snapshot holds one of `tables`, the tables
 * whose ordinary triggers make the call; PostgreSQL delivers a channel's equal payloads of one
 * transaction once. A payload that reads the trigger's row (`new.`) is sent for each row the
 * restore put back into the table `from` names, read from the snapshot's copy under the alias
 * `new`. Where the function reads another row into a variable and the payload names that
 * variable, `join` gives the rows of that name. block-state.e2e.ts's first row reads the catalog's
 * calls (readSnapshotCatalog, below) and fails on one this list misses, on an entry no trigger
 * sends, and on other tables than those whose triggers send it.
 */
export type RestoreNotice =
  | {
      readonly channel: string;
      readonly payload: `'${string}'`;
      readonly tables: readonly string[];
    }
  | {
      readonly channel: string;
      readonly payload: string;
      readonly from: string;
      readonly join?: string;
    };

export const restoreNotices: readonly RestoreNotice[] = [
  {
    channel: "delivery_changes",
    payload: "''",
    tables: [
      "delivery_pull_requests",
      "delivery_run_jobs",
      "delivery_runs",
      "delivery_session_group_members",
      "delivery_session_groups",
      "delivery_settings",
      "issue_facts",
      "issue_filings",
    ],
  },
  {
    channel: "delivery_freshness",
    from: "delivery_settings",
    payload:
      "json_build_object( 'last_event_at', new.last_event_at, 'last_reconcile_at', " +
      "new.last_reconcile_at, 'last_error', case when new.last_error is not null then " +
      "'The last delivery reconcile failed.' end)::text",
  },
  { channel: "dispatch_block_schema", payload: "''", tables: ["graph_nodes"] },
  { channel: "dispatch_broker_revocations", payload: "''", tables: ["machine_login_revocations"] },
  {
    channel: "dispatch_check_states_owed",
    payload: "''",
    tables: [
      "artifact_reviews",
      "artifact_versions",
      "check_result_retractions",
      "check_results",
      "check_state_serials",
      "check_states_owed",
      "ci_check_map_heads",
      "document_blocks",
      "issue_external_links",
      "issue_role_session_holders",
      "merge_bot_pull_request_claims",
      "merge_window_repositories",
      "pull_request_former_heads",
      "pull_request_heads",
      "pull_request_window_facts",
    ],
  },
  {
    channel: "dispatch_check_states_owed",
    payload: "'review_checks'",
    tables: ["ci_head_evidence"],
  },
  {
    channel: "dispatch_delivery_intents",
    payload: "''",
    tables: ["comment_deliveries", "delivery_intents"],
  },
  { channel: "dispatch_delivery_settings", payload: "''", tables: ["delivery_settings"] },
  {
    channel: "dispatch_delivery_settled",
    from: "delivery_intents",
    payload: "md5(public.delivery_attempt_wait_key(new.post_id, new.target, new.attempt))",
  },
  {
    channel: "dispatch_delivery_settled",
    from: "comment_deliveries",
    join:
      "JOIN public.delivery_intents queued ON (queued.post_id, queued.target, queued.attempt, " +
      "queued.dedupe_id) = (new.comment_id, new.target, new.attempt, new.send_key)",
    payload: "queued.id::text",
  },
  { channel: "dispatch_edit_notices", payload: "''", tables: ["document_edit_notices"] },
  { channel: "dispatch_excerpts_owed", payload: "''", tables: ["refs"] },
  { channel: "dispatch_github_read_attempts", from: "github_read_attempts", payload: "new.read" },
  {
    channel: "dispatch_merge_window",
    payload: "''",
    tables: [
      "merge_window_dispatch_changes",
      "merge_window_events",
      "merge_window_merge_groups",
      "merge_window_repositories",
      "pull_request_event_window_checks",
      "pull_request_reviews",
      "pull_request_window_checks",
      "pull_request_window_facts",
    ],
  },
  { channel: "dispatch_rank_orders", payload: "''", tables: ["delivery_rank_order_wakes"] },
  {
    channel: "dispatch_task_progress_owed",
    payload: "''",
    tables: ["artifact_versions", "issues"],
  },
  {
    channel: "dispatch_upkeep",
    payload: "''",
    tables: [
      "artifact_versions",
      "artifacts",
      "check_results",
      "components",
      "embedding_queue",
      "embeddings",
      "handoffs",
      "issues",
    ],
  },
];

// The restore's notices for the snapshot in the schema `at`: e2e_tables names each table it put
// back, and its copy column the snapshot's copy of that table's rows (null where it held none).
function restoreNoticeStatements(at: string): string {
  return restoreNotices
    .map((notice) =>
      "from" in notice
        ? `        SELECT copy INTO notice_copy FROM ${at}.e2e_tables WHERE name = ${quoted(notice.from)};
        IF notice_copy IS NOT NULL THEN
          EXECUTE format('SELECT pg_notify(%L, %s) FROM %s AS new %s', ${quoted(notice.channel)},
            ${quoted(notice.payload)}, notice_copy, ${quoted(notice.join ?? "")});
        END IF;`
        : `        IF EXISTS (SELECT FROM ${at}.e2e_tables
            WHERE name IN (${notice.tables.map(quoted).join(", ")})) THEN
          PERFORM pg_notify(${quoted(notice.channel)}, ${notice.payload});
        END IF;`
    )
    .join("\n");
}

export interface CatalogNotice {
  /** The channel, or undefined where the call names it by no string literal. */
  readonly channel: string | undefined;
  readonly payload: string;
  readonly call: string;
  readonly by: string;
}

export interface SnapshotCatalog {
  readonly written: ReadonlyMap<string, { readonly enabled: string; readonly by: string }>;
  readonly members: ReadonlySet<string>;
  readonly notices: readonly CatalogNotice[];
}

// The walk from each trigger of a member through the public functions its function calls by name.
// `callees` reads each body's calls once: an identifier a parenthesis follows, joined to the public
// functions of that name. Testing every public function's name against every body the walk
// reaches took 80 s on a schema of about 800 public functions and 700 triggers, past the server
// role's 30 s statement_timeout.
function reachedFunctions(triggerFilter: string): string {
  return `triggers AS (
        SELECT t.oid AS trigger, t.tgname::text AS name, c.relname::text AS on_table,
               t.tgenabled::text AS enabled, t.tgfoid AS fn
          FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
          WHERE NOT t.tgisinternal AND t.tgrelid IN (SELECT rel FROM members)${triggerFilter}),
      callees AS (
        SELECT DISTINCT body.oid AS caller, p.oid AS callee
          FROM pg_proc body
          CROSS JOIN LATERAL regexp_matches(body.prosrc, '\\m([[:alpha:]_][[:alnum:]_$]*)\\s*\\(', 'gi') AS m
          JOIN pg_proc p ON p.pronamespace = 'public'::regnamespace
            AND lower(p.proname) = lower(m[1]) AND p.oid <> body.oid
          WHERE body.pronamespace = 'public'::regnamespace OR body.oid IN (SELECT fn FROM triggers)),
      reached(trigger, fn) AS (
        SELECT trigger, fn FROM triggers
        UNION
        SELECT r.trigger, c.callee FROM reached r JOIN callees c ON c.caller = r.fn)`;
}

// An update whose one assignment gives a column its own value (`update t x set c = x.c ...`), as
// the row-security propagation triggers of migration 20261229080210 touch each row that takes its
// project key from a row whose keys they changed: the touch writes no value of its own, and it
// fires the touched table's ordinary key stamps, which give the row its keys again.
const touchUpdate =
  'update\\s+(?:only\\s+)?(?:public\\.)?"?([a-z_][a-z0-9_]*)"?\\s+(?:as\\s+)?([a-z_][a-z0-9_]*)\\s+set\\s+"?([a-z_][a-z0-9_]*)"?\\s*=\\s*\\2\\."?\\3"?\\s+(?:from|where)\\M';
// A propagation's touch with its join, `update t x set c = x.c from (select (new).*) p where
// p.k = x.o`: the touched table, the column, the trigger row's column k and the table's column o.
// The join is the whole predicate: right after it comes the statement's end (`;`), its RETURNING
// clause, or the `)` that closes the WITH query that holds it. A touch whose predicate goes on
// (`... or x.i = p.i`, `... and false`) is not read as that join, and reads (?).
const touchJoin =
  'update\\s+(?:only\\s+)?(?:public\\.)?"?([a-z_][a-z0-9_]*)"?\\s+(?:as\\s+)?([a-z_][a-z0-9_]*)\\s+set\\s+"?([a-z_][a-z0-9_]*)"?\\s*=\\s*\\2\\."?\\3"?\\s+from\\s*\\(\\s*select\\s+\\((?:new|old)\\)\\.\\*\\s*\\)\\s+(?:as\\s+)?([a-z_][a-z0-9_]*)\\s+where\\s+\\4\\."?([a-z_][a-z0-9_]*)"?\\s*=\\s*\\2\\."?([a-z_][a-z0-9_]*)"?\\s*(?:;|\\)|returning\\M)';

/**
 * A table whose row-security keys an ordinary trigger of a table the restore puts back gives
 * again: when a row of `source` changes its keys, that trigger touches (touchJoin) `column` of
 * each row of `table` whose `on` column names the row's `sourceKey`, and the touch fires the
 * ordinary key stamps of `table` (store/README.md), which keep its keys those its source gives.
 * The restore puts the rows of `source` back by delete and insert, under
 * session_replication_role = replica, where neither fires, so a row that moved a document to
 * another project would leave the document's marks with that project's key. After its loads the
 * restore makes the touch under the origin role for each row of `source` it put back, with
 * dispatch.key_fill naming `table`, which the guards of these tables ask of a touch no trigger
 * makes: each such row of `table` gets the keys its source gives, as it held them when the
 * snapshot was taken. The restore also locks `table` with the snapshot's tables, so no other
 * transaction holds a row the touch updates. block-state.e2e.ts's first row reads the catalog's
 * touches (readSnapshotCatalog, below) and fails on a touch of a table outside the snapshot set
 * this list does not name with its source, column and join, and on an entry no trigger makes.
 */
export const restampedKeys: readonly {
  readonly column: string;
  readonly on: string;
  readonly source: string;
  readonly sourceKey: string;
  readonly table: string;
}[] = [
  {
    column: "project_key",
    on: "artifact_id",
    source: "artifacts",
    sourceKey: "id",
    table: "comment_list_marks",
  },
  {
    column: "project_key",
    on: "artifact_id",
    source: "artifacts",
    sourceKey: "id",
    table: "comment_watermarks",
  },
];

// How the catalog's reading (readSnapshotCatalog) names the touch an entry stands for, after the
// touching trigger's table and name.
export function restampTouch(entry: (typeof restampedKeys)[number]): string {
  return `:K(${entry.column}:${entry.sourceKey}=${entry.on})`;
}

// The touches restampedKeys names, for the rows of each source the snapshot in the schema `at`
// holds, under the origin role, which the restore takes back to replica after them. A schema
// without the table has no keys to give (the harness's own tests restore schemas of their own).
function restampStatements(at: string): string {
  const touches = restampedKeys.map(
    (
      entry
    ) => `        SELECT copy INTO key_copy FROM ${at}.e2e_tables WHERE name = ${quoted(entry.source)};
        IF key_copy IS NOT NULL AND to_regclass(${quoted(`public.${entry.table}`)}) IS NOT NULL THEN
          PERFORM set_config('dispatch.key_fill', ${quoted(entry.table)}, true);
          EXECUTE format('UPDATE public.%I t SET %I = t.%I FROM %s p WHERE p.%I = t.%I',
            ${quoted(entry.table)}, ${quoted(entry.column)}, ${quoted(entry.column)}, key_copy,
            ${quoted(entry.sourceKey)}, ${quoted(entry.on)});
        END IF;`
  );
  return `        PERFORM set_config('session_replication_role', 'origin', true);
${touches.join("\n")}
        PERFORM set_config('dispatch.key_fill', '', true);
        PERFORM set_config('session_replication_role', 'replica', true);`;
}

// The tables restampedKeys names that the schema holds, for the restore to lock with the rest.
function restampedTables(): string {
  return `array_remove(ARRAY[${restampedKeys
    .map((entry) => `to_regclass(${quoted(`public.${entry.table}`)})`)
    .join(", ")}]::regclass[], NULL)`;
}

/**
 * What the catalog of the migrated schema says of the snapshot set `setQuery` names: each table a
 * trigger of a member writes, with those triggers' enabled states (O fires only under the origin
 * role, A always, R only under replica, D never), read from the trigger functions and the public
 * functions they call by name, where an ordinary trigger's touch (touchUpdate) of a table reads K,
 * with its column and join (column:k=o) where it has the form of touchJoin and (?) where it does
 * not, and is no write of it; the members themselves; and each pg_notify call an ordinary row or
 * statement trigger of a member makes on an insert or a delete, the restore's two writes.
 *
 * The MATERIALIZED queries match each function's body once. With statistics of the catalog's own
 * tables the planner expects over a thousand times the rows that `reached` holds. Where one query
 * joins `reached` and matches, it then matches for every pair of a trigger and a function, which
 * passes the server role's 30 s statement_timeout.
 */
export async function readSnapshotCatalog(setQuery: string): Promise<SnapshotCatalog> {
  const written = await sql(
    `WITH RECURSIVE members AS (SELECT DISTINCT rel FROM (${setQuery}) member),
      ${reachedFunctions("")},
      bodies AS MATERIALIZED (
        SELECT p.oid AS fn, p.prosrc FROM pg_proc p WHERE p.oid IN (SELECT fn FROM reached)),
      body_writes AS MATERIALIZED (
        SELECT DISTINCT b.fn, lower(m[1]) AS table_name
          FROM bodies b,
          LATERAL regexp_matches(regexp_replace(b.prosrc, '${touchUpdate}', '', 'gi'),
            '(?:insert\\s+into|update|delete\\s+from)\\s+(?:only\\s+)?(?:public\\.)?"?([a-z_][a-z0-9_]*)', 'gi') AS m),
      body_joins AS MATERIALIZED (
        SELECT b.fn, lower(j[1]) AS table_name,
               '(' || lower(j[3]) || ':' || lower(j[5]) || '=' || lower(j[6]) || ')' AS how
          FROM bodies b, LATERAL regexp_matches(b.prosrc, '${touchJoin}', 'gi') AS j),
      body_touches AS MATERIALIZED (
        SELECT b.fn, k.table_name,
               k.touches > (SELECT count(*) FROM body_joins j
                              WHERE j.fn = b.fn AND j.table_name = k.table_name) AS unread
          FROM bodies b,
          LATERAL (SELECT lower(m[1]) AS table_name, count(*) AS touches
                     FROM regexp_matches(b.prosrc, '${touchUpdate}', 'gi') AS m GROUP BY 1) k),
      writes AS (
        SELECT r.trigger, b.table_name, t.enabled AS letter, '' AS how
          FROM reached r JOIN triggers t USING (trigger) JOIN body_writes b ON b.fn = r.fn
        UNION
        SELECT r.trigger, b.table_name, 'K', b.how
          FROM reached r JOIN triggers t USING (trigger) JOIN body_joins b ON b.fn = r.fn
          WHERE t.enabled = 'O'
        UNION
        SELECT r.trigger, b.table_name, CASE t.enabled WHEN 'O' THEN 'K' ELSE t.enabled END,
               CASE t.enabled WHEN 'O' THEN '(?)' ELSE '' END
          FROM reached r JOIN triggers t USING (trigger) JOIN body_touches b ON b.fn = r.fn
          WHERE t.enabled <> 'O' OR b.unread)
    SELECT w.table_name || '|' || string_agg(DISTINCT w.letter, '' ORDER BY w.letter) || '|' ||
           string_agg(DISTINCT t.on_table || '.' || t.name || ':' || w.letter || w.how, ' ')
      FROM writes w JOIN triggers t USING (trigger)
      GROUP BY w.table_name ORDER BY w.table_name`
  );
  const members = await sql(
    `SELECT c.relname FROM (SELECT DISTINCT rel FROM (${setQuery}) member) m
       JOIN pg_class c ON c.oid = m.rel ORDER BY c.relname`
  );
  const notices = await sql(
    `WITH RECURSIVE members AS (SELECT DISTINCT rel FROM (${setQuery}) member),
      ${reachedFunctions(" AND t.tgenabled = 'O' AND (t.tgtype & 12) <> 0")},
      calls AS (
        SELECT regexp_replace(btrim(m[1]), '\\s+', ' ', 'g') AS call,
               t.on_table || '.' || t.name AS caller
          FROM reached r JOIN triggers t USING (trigger) JOIN pg_proc p ON p.oid = r.fn,
          LATERAL regexp_matches(p.prosrc, 'pg_notify\\s*\\(([^;]*)\\)', 'gi') AS m)
    SELECT call || chr(31) || string_agg(DISTINCT caller, ' ' ORDER BY caller)
      FROM calls GROUP BY call ORDER BY call`
  );
  return {
    members: new Set(members.split("\n").filter((name) => name !== "")),
    notices: notices
      .split("\n")
      .filter((line) => line !== "")
      .map((line) => {
        const [call = "", by = ""] = line.split("\u001f");
        const named = /^'([^']*)', (.*)$/su.exec(call);
        return { by, call, channel: named?.[1], payload: named?.[2] ?? call };
      }),
    written: new Map(
      written
        .split("\n")
        .filter((line) => line !== "")
        .map((line) => {
          const [table = "", enabled = "", by = ""] = line.split("|");
          return [table, { by, enabled }];
        })
    ),
  };
}

const snapshotSchemaName = /^e2e_block_[0-9a-f]{16}$/;

function snapshotSchema(schema: string): string {
  if (!snapshotSchemaName.test(schema)) {
    throw new Error(
      `${JSON.stringify(schema)} is not a block's snapshot schema (e2e_block_<hash>)`
    );
  }
  return schema;
}

export async function snapshotBlock(schema: string, setQuery: string): Promise<void> {
  const at = snapshotSchema(schema);
  await sql(
    "BEGIN ISOLATION LEVEL REPEATABLE READ",
    `DO $$
      DECLARE
        snap record;
        position int := 0;
        held bigint;
        sequence_name regclass;
        last bigint;
        called boolean;
      BEGIN
        EXECUTE 'DROP SCHEMA IF EXISTS ${at} CASCADE';
        EXECUTE 'CREATE SCHEMA ${at}';
        CREATE TABLE ${at}.e2e_tables (
          ord int PRIMARY KEY, rel text NOT NULL, name text NOT NULL UNIQUE, copy text,
          row_locked boolean NOT NULL, columns text NOT NULL, identity boolean NOT NULL,
          rows bigint NOT NULL, scenario text NOT NULL);
        CREATE TABLE ${at}.e2e_sequences (
          seq text PRIMARY KEY, last_value bigint NOT NULL, is_called boolean NOT NULL);
        FOR snap IN
          SELECT member.rel, bool_or(member.row_locked) AS row_locked, c.relname::text AS name,
                 coalesce(max(member.scenario), 'true') AS scenario
            FROM (${setQuery}) member JOIN pg_class c ON c.oid = member.rel
            GROUP BY member.rel, c.relname ORDER BY c.relname
        LOOP
          position := position + 1;
          EXECUTE format('SELECT count(*) FROM %s WHERE %s', snap.rel, snap.scenario) INTO held;
          IF held > 0 THEN
            EXECUTE format('CREATE TABLE %I.%I AS SELECT * FROM %s WHERE %s', '${at}', snap.name,
              snap.rel, snap.scenario);
          END IF;
          INSERT INTO ${at}.e2e_tables
            SELECT position, snap.rel::text, snap.name,
                   CASE WHEN held > 0 THEN format('%I.%I', '${at}', snap.name) END,
                   snap.row_locked,
                   string_agg(quote_ident(a.attname), ', ' ORDER BY a.attnum),
                   coalesce(bool_or(a.attidentity IN ('a', 'd')), false), held, snap.scenario
              FROM pg_attribute a
              WHERE a.attrelid = snap.rel AND a.attnum > 0 AND NOT a.attisdropped
                AND a.attgenerated = '';
        END LOOP;
        FOR sequence_name IN
          SELECT DISTINCT s.oid::regclass
            FROM pg_class s
            JOIN pg_depend d ON d.classid = 'pg_class'::regclass AND d.objid = s.oid
              AND d.refclassid = 'pg_class'::regclass AND d.deptype IN ('a', 'i')
            WHERE s.relkind = 'S'
              AND d.refobjid IN (SELECT rel::regclass::oid FROM ${at}.e2e_tables)
        LOOP
          EXECUTE format('SELECT last_value, is_called FROM %s', sequence_name) INTO last, called;
          INSERT INTO ${at}.e2e_sequences VALUES (sequence_name::text, last, called);
        END LOOP;
      END
    $$`,
    "COMMIT"
  );
}

export function restoreStatements(
  schema: string,
  elapsed: string
): { declare: string; prelude: string; body: string } {
  const at = snapshotSchema(schema);
  return {
    body: `
        SELECT 'WITH ' || string_agg(format('d%s AS (DELETE FROM %s WHERE %s)', ord, rel, scenario),
                 ', ' ORDER BY ord) || ' SELECT 1', count(*)
          INTO deletes, tables
          FROM ${at}.e2e_tables;
        EXECUTE deletes;
        RAISE LOG 'restore: delete % ms, % tables', ${elapsed}, tables;
        phase_start := clock_timestamp();
        tables := 0;
        FOR snap IN
          SELECT rel, copy, columns, identity, rows FROM ${at}.e2e_tables WHERE rows > 0 ORDER BY ord
        LOOP
          table_start := clock_timestamp();
          EXECUTE format('INSERT INTO %s (%s) %s SELECT %s FROM %s', snap.rel, snap.columns,
            CASE WHEN snap.identity THEN 'OVERRIDING SYSTEM VALUE' ELSE '' END,
            snap.columns, snap.copy);
          table_ms := round(1000 * extract(epoch FROM clock_timestamp() - table_start));
          tables := tables + 1;
          reloaded := reloaded + snap.rows;
          IF table_ms >= 2 THEN
            slowest := slowest || format('%s=%sms/%s', snap.rel, table_ms, snap.rows);
          END IF;
        END LOOP;
        RAISE LOG 'restore: reload % ms, % tables, % rows; slowest: %', ${elapsed}, tables,
          reloaded, coalesce(nullif(array_to_string(slowest, ' '), ''), 'none');
        phase_start := clock_timestamp();
        -- The touches of the kept tables' keys the ordinary triggers of these tables make when a
        -- row's keys change (restampedKeys says why), before the sequences, whose setval a
        -- failure of the block would not take back.
${restampStatements(at)}
        RAISE LOG 'restore: keys % ms', ${elapsed};
        phase_start := clock_timestamp();
        FOR snap_sequence IN SELECT seq, last_value, is_called FROM ${at}.e2e_sequences LOOP
          PERFORM setval(snap_sequence.seq::regclass, snap_sequence.last_value,
            snap_sequence.is_called);
        END LOOP;
        RAISE LOG 'restore: sequences % ms', ${elapsed};
        phase_start := clock_timestamp();
        -- The notices the ordinary triggers of these tables would have sent for the deletes and
        -- inserts above, for the tables of this snapshot alone (restoreNotices says why); each is
        -- delivered at the commit.
${restoreNoticeStatements(at)}`,
    declare: `snap record;
        snap_sequence record;
        table_start timestamptz;
        table_ms int;
        deletes text;
        tables int := 0;
        reloaded bigint := 0;
        slowest text[] := '{}';
        notice_copy text;
        key_copy text;`,
    prelude: `
        PERFORM set_config('session_replication_role', 'replica', true);
        -- The snapshot's tables, and the tables whose keys the restore touches (restampedKeys):
        -- locked with the rest, no other transaction holds a row the touch updates.
        SELECT array_agg(rel::regclass ORDER BY ord) INTO locked
          FROM ${at}.e2e_tables WHERE NOT row_locked;
        locked := locked || ${restampedTables()};`,
  };
}

export async function snapshotRowCount(schema: string, table: string): Promise<number> {
  const rows = await sql(
    `SELECT rows FROM ${snapshotSchema(schema)}.e2e_tables WHERE name = ${quoted(table)}`
  );
  if (rows === "") throw new Error(`The snapshot ${schema} holds no table ${table}`);
  return Number(rows);
}

export async function snapshotDifference(schema: string, table: string): Promise<string[]> {
  const at = snapshotSchema(schema);
  const entry = await sql(
    `SELECT rel || '|' || columns || '|' || coalesce(copy, '') FROM ${at}.e2e_tables
       WHERE name = ${quoted(table)}`
  );
  const [rel, columns, copy] = entry.split("|");
  if (rel === undefined || columns === undefined || copy === undefined) {
    throw new Error(`The snapshot ${schema} holds no table ${table}`);
  }
  const scenario = await sql(`SELECT scenario FROM ${at}.e2e_tables WHERE name = ${quoted(table)}`);
  const snapshot = copy === "" ? `(SELECT ${columns} FROM ${rel} WHERE false)` : copy;
  const differing = await sql(
    `SELECT coalesce(string_agg(side || ' ' || line, E'\\n' ORDER BY side, line), '') FROM (
       SELECT 'live' AS side, row(d.*)::text AS line
         FROM (SELECT ${columns} FROM ${rel} WHERE ${scenario}
               EXCEPT ALL SELECT ${columns} FROM ${snapshot} s) d
       UNION ALL
       SELECT 'snapshot', row(d.*)::text
         FROM (SELECT ${columns} FROM ${snapshot} s
               EXCEPT ALL SELECT ${columns} FROM ${rel} WHERE ${scenario}) d) x`
  );
  return differing === "" ? [] : differing.split("\n");
}

function quoted(text: string): string {
  return `'${text.replaceAll("'", "''")}'`;
}

export async function dropSnapshots(schemas: readonly string[]): Promise<void> {
  if (schemas.length === 0) return;
  await sql(`DROP SCHEMA IF EXISTS ${schemas.map(snapshotSchema).join(", ")} CASCADE`);
}

export async function interleavedWriter(applicationName: string): Promise<{
  readonly pid: string;
  readonly run: (...statements: string[]) => Promise<string>;
  readonly close: () => void;
}> {
  const { query: run, close } = openPsql(databaseUrl(), applicationName);
  try {
    return { close, pid: await run("SELECT pg_backend_pid()"), run };
  } catch (error) {
    close();
    throw error;
  }
}
