/** Each stack's Postgres server, from one of the two providers a caller names.
 *
 *  A stack is a whole harness of its own (`e2e/harness-pool.ts`), and `e2e/reset.ts` truncates its
 *  database before every row, so two stacks cannot share one: the pool starts a server per stack
 *  and hands it to that stack's Dispatch servers and psql as `DATABASE_URL`.
 *
 *  - `DISPATCH_E2E_PG_IMAGE` is a `docker run` of the image digest the caller names: a
 *    developer's path on a machine with Docker and no Postgres binaries, and the path of every
 *    CI job that runs the suite on the runner rather than in the browser image - the `visual`,
 *    `multiprocess` and `embedder` jobs of `.github/workflows/dispatch-browser.yaml`, and the
 *    ask-card and cross-build targets of ci.yaml's test-x86_64 legs
 *    (//packages/dispatch:e2e_ask_card, :e2e_cross_build_previous and
 *    :e2e_cross_build_first_rollout) - since the binaries of an image a job does not run in are no
 *    route for it.
 *  - `DISPATCH_E2E_PG_BIN` is a directory holding `initdb` and `pg_ctl`, which is the `shard`
 *    and `alone` jobs' path and an issue pod's: those two jobs of that workflow run in a
 *    container that carries PostgreSQL 18 with `vector`, where there are Postgres binaries and
 *    no Docker socket, and they name that installation's directory.
 *
 *  Both keep the stack's data under the run's own temporary directory, which the pool makes and
 *  removes (`e2e/harness-pool.ts`), and both serve on a unix socket in a directory of the stack's
 *  own there and on no TCP port: Postgres binds no socket it is handed, and a TCP port found free
 *  and given to it by number is any other process's to take before it binds it. The server's dev
 *  sign-in refuses a `DATABASE_URL` whose host is neither loopback nor a unix socket
 *  (`e2e/run-server.sh`).
 *
 *  The binaries provider runs `initdb` once per run and copies the data directory it made per
 *  stack, because `initdb` is the cost that grows with the stacks: measured in an issue pod, from
 *  nothing to every stack answering `select 1`, `initdb` per stack took 3.7-4.1 s at 2 stacks and
 *  7.1-8.3 s at 4, against 4.5-6.0 s and 5.9-6.2 s for one `initdb` and a copy per stack, which
 *  is flat in the stacks because only the copies grow. The template carries the stack's database
 *  and its pgvector extension, which migration 0072 needs, and not the migrations: the server
 *  applies those at boot, as it does today against a fresh database, and a template the same pod
 *  measured with them applied cost 5.7-6.2 s at 2 stacks and 7.7-8.7 s at 4 — more than it saves,
 *  since the 1.0 s of migrations it takes out of a stack's boot runs in every stack at once.
 *
 *  With `DISPATCH_E2E_PG_STALL_DIR` set, each provider builds e2e/fsync-stall.c into that
 *  directory and starts every server with it preloaded, at the same path, so a row can make the
 *  disk stop answering (e2e/disk-stall.ts). */
import { execFile } from "node:child_process";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import { buildStallLibrary, diskStallDir, stallEnvironment } from "./disk-stall";
import { Interrupted } from "./local-instance-support";
import { harnessApplicationName, resetSession, sql, sqlAt } from "./psql";

const execFileAsync = promisify(execFile);

/** A `docker run` of this image serves one stack. */
export const pgImageVariable = "DISPATCH_E2E_PG_IMAGE";
/** This directory's `initdb` and `pg_ctl` serve every stack. */
export const pgBinVariable = "DISPATCH_E2E_PG_BIN";
/** The connections a stack's server must allow beyond its superuser reserve, as
 *  `connectionsArgs` prints them, given by a caller that cannot run `go`. */
export const pgConnectionsVariable = "DISPATCH_E2E_PG_CONNECTIONS";

/** The database every stack's server holds, named the same in each: the stacks are separate
 *  clusters, and nothing outside a stack reads it. */
const databaseName = "dispatch_e2e";
/** packages/envoy, the Go module `connectionsArgs` runs in. */
const envoyDirectory = fileURLToPath(new URL("../../envoy", import.meta.url));
/** `go` with these prints `testlimits.FullSizeServerConnections`
 *  (packages/envoy/internal/dispatch/testlimits): the connections a Dispatch test server must
 *  allow beyond its superuser reserve for every Dispatch process to run production's pool sizes. */
const connectionsArgs = ["run", "./internal/dispatch/store/cmd/connections"];
/** Postgres's default `superuser_reserved_connections`. The harness does not set it, so each
 *  stack's server keeps this many slots for superusers, and the suite's connections get none. */
const superuserReserved = 3;
/** A stack's connection limit: `testlimits.FullSizeServerConnections` plus `superuserReserved`.
 *  It comes from the Go code, so the harness holds no count of a Dispatch process's pool. The
 *  first stack that starts reads it, once per run.
 *
 *  `DISPATCH_E2E_PG_CONNECTIONS`, when set, is that number. Every CI job that starts stacks here
 *  sets it before its browser run: each Bazel browser target starts with
 *  `.github/scripts/dispatch-browser-built-inputs.sh`, which runs the `connections` program of
 *  `//packages/envoy:dispatch_e2e_binaries` (the command `connectionsArgs` runs), since the
 *  containers some of them run in carry no Go. Unset, which is a developer's or an issue pod's
 *  run, where Go is installed, the harness runs `go` with `connectionsArgs` itself. */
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
    ({ stdout } = await execFileAsync("go", connectionsArgs, { cwd: envoyDirectory }));
  } catch (error) {
    throw new Error(
      `The Dispatch e2e harness cannot start: ${named} failed: ` +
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
/** `text` as a positive whole number, one optional trailing newline allowed; else undefined. */
function positiveWholeNumber(text: string): number | undefined {
  const printed = /^([1-9][0-9]*)\n?$/.exec(text)?.[1];
  const value = printed === undefined ? Number.NaN : Number(printed);
  return Number.isSafeInteger(value) ? value : undefined;
}
/** A stack's server. Its data dies with the run and its database is 46 MB with a working set of
 *  one scenario's rows, so each setting here but the first gives up something only a database that
 *  outlives its run can use. What each costs if the database were real is on its own line.
 *  Measured in an issue pod over two stacks and 58 rows of `inbox` and `search`, none of them moves
 *  the reset's own median (51.5 ms before, 52.0 ms after): they take work off a stack's server that
 *  this pod's two cores were not short of, and the runner's four are.
 *
 *  The browser, worker and pinned pgvector-textsearch images preload pg_textsearch via their
 *  postgresql.conf.sample. A shared_preload_libraries override must include it.
 *  If an installation's postgresql.conf.sample lacks this preload, its server may start, but
 *  Dispatch's migrations fail. */
const settings = [
  // pg_textsearch's segment compression, off as production's Cloud SQL flag sets it. The
  // harness sets it for every stack even when an image's sample leaves it on: 1.5.1 cannot read
  // a compressed posting block near a segment's end, and an index holding one refuses every
  // search that reads it until REINDEX (timescale/pg_textsearch#584).
  "pg_textsearch.compress_segments=off",
  // Crash safety. Nothing here survives the run, so a cluster that dies loses nothing anyone
  // reads: a real database would lose committed transactions (`synchronous_commit`) or the
  // whole cluster (`fsync`, `full_page_writes`) to a power cut. With these off no commit waits
  // for the disk, and that is what keeps a runner's disk that stalls for a few seconds out of
  // the reset: a backend flushing its commit record holds its interrupts and its locks, so a
  // read mark a closed page left in flight held `user_document_reads` past the reset's 5 s in
  // merge-group run 44456291758, whose database kept these on
  // (e2e/read-marker-disk-stall.multiprocess.e2e.ts reproduces it).
  "fsync=off",
  "full_page_writes=off",
  "synchronous_commit=off",
  // The buffer pool, against the image's 128MB. 64MB holds the whole 46 MB stack database, so
  // nothing this cluster reads can be evicted, and four stacks' pools are 256MB smaller. A real
  // database would read its working set back from the operating system on every eviction.
  "shared_buffers=64MB",
  // Expression JIT. Compiling an expression costs a tenth of a second of pure CPU and earns it
  // back only over a long scan; no table here is long enough, so a plan whose estimate passes
  // `jit_above_cost` is an estimate that is wrong. A real database loses that on its analytics.
  "jit=off",
  // Parallel query. At this size no plan is expected to take a worker, and this makes that
  // certain: one gather on one stack is four more processes on a runner whose cores are the
  // bound. A real database loses parallel scans, joins and aggregates.
  "max_parallel_workers_per_gather=0",
  // WAL. `minimal` is the least this cluster can write and still recover its own crash, and it
  // writes none at all for a bulk load into a relation the same transaction made or truncated.
  // It rules out replication and point-in-time recovery, which every real deployment is built
  // on, and so needs `max_wal_senders=0`.
  "wal_level=minimal",
  "max_wal_senders=0",
  // Checkpoints. A stack writes far too little WAL to reach `max_wal_size`, so its only
  // checkpoints are the timed ones - one every five minutes per stack, each writing every dirty
  // buffer - and a timer longer than any run leaves none. A real database would face a recovery
  // that replays an hour of WAL, after a checkpoint that wrote all of it at once.
  "checkpoint_timeout=60min",
  "max_wal_size=4GB",
];
/** Every setting a stack's server starts with: its connection limit, then `settings`. */
async function serverSettings(env: NodeJS.ProcessEnv): Promise<string[]> {
  maxConnections ??= readMaxConnections(env);
  return [`max_connections=${await maxConnections}`, ...settings];
}
/** How long a stack's server may take to answer `select 1`. */
const readyMs = 120_000;
/** The port a stack's server is told, which names its socket file (`.s.PGSQL.5432`) in the
 *  stack's own socket directory and binds nothing: each server listens on no TCP address. */
const socketPort = 5432;
/** The longest socket path a server can bind: `sun_path` of `struct sockaddr_un` holds 108 bytes
 *  including its terminator, so 107 bytes of path. Measured on this Linux: a 107-byte path binds
 *  and a 108-byte one is refused with EINVAL, "AF_UNIX path too long". */
const socketPathLimit = 107;

/** One stack's Postgres. */
export interface StackDatabase {
  /** The `DATABASE_URL` this stack's servers and psql use. */
  readonly url: string;
  /** The directory of the unix socket it serves on, which the harness logs and no other stack
   *  shares. */
  readonly socketDirectory: string;
  /** Stops the server. `keepLog` asks the image provider to print the container's whole log on
   *  stderr before the container goes, since it is the one record of what that server said: the
   *  pool asks for it for a run whose logs it keeps, a failed one, and for a start that failed or
   *  was interrupted, a SIGTERM during the start included; not when a SIGTERM stops stacks that
   *  are already up, whose run's outcome it does not know (`e2e/harness-pool.ts`).
   *  The binaries provider's log is a file under the run's directory (`postgres.log`), which the
   *  pool keeps or loses with the rest. */
  stop(keepLog: boolean): Promise<void>;
}

/** The provider a run starts every stack's Postgres from. */
export interface StackPostgres {
  /** What a log line and a refusal call it. */
  readonly name: string;
  /** One stack's server. Everything it leaves behind is under the run's own directory, which the
   *  pool removes (`e2e/harness-pool.ts`), or a container the returned `stop` removes. `signal`
   *  is the pool's own stop: a Ctrl-C while this waits for the server to answer ends the wait as
   *  `Interrupted` rather than as a start that failed. */
  start(index: number, signal?: AbortSignal): Promise<StackDatabase>;
}

/** The `DATABASE_URL` of `database` on the server whose socket is in `socketDirectory`, signed in
 *  as `user` (`user:password`): no host in the URL's authority, and the directory as `host` in
 *  its query, the form libpq and pgx both read as a unix socket there. The directory is
 *  percent-encoded whole, so neither reads a space, a `+` or a `/` in it as anything else. A
 *  directory holding a comma is refused: pgx and libpq read `host` as a comma-separated list of
 *  hosts however the comma is encoded, so no URL can name that directory to them. A directory
 *  whose socket file would pass `socketPathLimit` is refused too, naming the path and its length:
 *  the binaries provider's own `pg_ctl` says so at once, but the image provider's server binds
 *  the path inside its container, where nothing this process reads says why, so the run would
 *  otherwise spend `ready`'s {@link readyMs} on a server that can never answer and then show
 *  psql's "too long" from the host side. Exported for `__tests__/harness-postgres-darwin.test.ts`,
 *  which holds both refusals: a start would reach this only after `go` has printed the connection
 *  limit and docker has pulled, which is minutes of work this says nothing about. */
export function socketUrl(user: string, database: string, socketDirectory: string): string {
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

/** One stack's server, with a stop under way reported as the interruption it is: psql rejects a
 *  statement the signal killed with an abort of its own, and a run a Ctrl-C stopped reads as
 *  interrupted rather than as a Postgres that would not start. */
async function stackOf(
  signal: AbortSignal | undefined,
  started: () => Promise<StackDatabase>
): Promise<StackDatabase> {
  try {
    return await started();
  } catch (error) {
    if (signal?.aborted === true) throw new Interrupted();
    throw error;
  }
}

/** Waits until `url` answers `select 1`: a server that is up has read its data directory, run
 *  its own recovery and opened its socket. With `pidOne`, it waits until the server that answers
 *  is its container's process 1, read from the first line of its `postmaster.pid`: the image's
 *  entrypoint first runs a server of its own on the same socket to make the database, stops it,
 *  and only then hands the container to the server it was given. A server on a TCP port the
 *  entrypoint's own never listens on was the only one to answer there; on the socket both do. */
async function ready(
  url: string,
  what: string,
  signal?: AbortSignal,
  pidOne = false
): Promise<void> {
  const deadline = Date.now() + readyMs;
  for (;;) {
    let failure: unknown;
    try {
      const statement = pidOne
        ? "select split_part(pg_read_file('postmaster.pid'), chr(10), 1)"
        : "select 1";
      const answer = (await sqlAt(url, [statement], signal)).trim();
      if (!pidOne || answer === "1") return;
      failure = `the server that answers is process ${answer}, the entrypoint's own, not process 1`;
    } catch (error) {
      // The psql above was killed by the signal, or the one before it was: a stopping run waits
      // out none of the deadline that is left.
      if (signal?.aborted === true) throw new Interrupted();
      failure = error instanceof Error ? error.message : String(error);
    }
    if (Date.now() > deadline) {
      throw new Error(
        `The Dispatch e2e harness cannot start: ${what} did not answer within ` +
          `${readyMs / 1000} s: ${String(failure)}`
      );
    }
    await sleep(200);
  }
}

/** Starts the cluster in `data`, with its log and its unix socket in `dir` and no TCP address
 *  (`listen_addresses` empty): its databases are `socketUrl(…, dir)`'s. Returns or throws with no
 *  postmaster of `data` left running. `server` is the environment pg_ctl, and so the postmaster,
 *  runs with. */
async function startCluster(
  bin: string,
  data: string,
  dir: string,
  what: string,
  env: NodeJS.ProcessEnv,
  server: NodeJS.ProcessEnv
): Promise<void> {
  const options = [
    `-p ${socketPort}`,
    "-c listen_addresses=",
    `-k ${dir}`,
    ...(await serverSettings(env)).map((s) => `-c ${s}`),
  ];
  try {
    await execFileAsync(
      join(bin, "pg_ctl"),
      ["-D", data, "-l", join(dir, "postgres.log"), "-o", options.join(" "), "-w", "start"],
      { env: server }
    );
  } catch (error) {
    // `pg_ctl -w start` gives up its own wait after `PGCTLTIMEOUT` and exits non-zero, but the
    // postmaster it started goes on running and holding `postmaster.pid`: a throw that left it
    // would leave a server serving while the pool removes the data directory under it
    // (`e2e/harness-pool.ts`). A stop that fails is a server that never started, which is why the
    // failure the caller sees stays the start's.
    await execFileAsync(join(bin, "pg_ctl"), ["-D", data, "-m", "immediate", "-w", "stop"]).catch(
      () => {}
    );
    throw new Error(
      `The Dispatch e2e harness cannot start: ${what} did not start ` +
        `(${join(dir, "postgres.log")}): ${error instanceof Error ? error.message : String(error)}`
    );
  }
}

/** The disk stall a run asked for (`DISPATCH_E2E_PG_STALL_DIR`, e2e/disk-stall.ts): its
 *  directory, what each server is started with, and the library's build, made once, before the
 *  first server, whichever stack starts first. */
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
  stall: Stall | undefined
): StackPostgres {
  for (const tool of ["initdb", "pg_ctl"]) {
    if (!existsSync(join(bin, tool))) {
      throw new Error(
        `The Dispatch e2e harness cannot start: ${pgBinVariable}=${bin} holds no ${tool}. It ` +
          "must name the directory of a Postgres installation, the one holding initdb and pg_ctl."
      );
    }
  }
  /** What pg_ctl, and so each postmaster, runs with. */
  const server: NodeJS.ProcessEnv =
    stall === undefined ? process.env : { ...process.env, ...stall.environment };
  /** The one `initdb` of the run, with the stack database and its pgvector extension, copied per
   *  stack. Started once however many stacks ask for it. */
  let template: Promise<string> | undefined;
  const makeTemplate = async (signal?: AbortSignal): Promise<string> => {
    const templateDir = join(dir, "template");
    const data = join(templateDir, "pgdata");
    mkdirSync(templateDir, { recursive: true });
    await execFileAsync(join(bin, "initdb"), [
      "-D",
      data,
      "-U",
      "postgres",
      "--auth=trust",
      "--no-sync",
      "-E",
      "UTF8",
    ]);
    await stall?.built();
    await startCluster(bin, data, templateDir, "the stacks' Postgres template", env, server);
    try {
      const admin = socketUrl("postgres", "postgres", templateDir);
      await ready(admin, "the stacks' Postgres template", signal);
      await sqlAt(admin, [`create database ${databaseName}`], signal);
      await sqlAt(
        socketUrl("postgres", databaseName, templateDir),
        ["create extension vector"],
        signal
      );
    } finally {
      // Whatever happened above: the postmaster is up from `startCluster` on, and a throw that
      // left it running would leave it serving while the pool removes the data directory under
      // it.
      await execFileAsync(join(bin, "pg_ctl"), ["-D", data, "-m", "fast", "-w", "stop"]);
    }
    return data;
  };
  return {
    name: `the Postgres binaries in ${bin}`,
    start: (index, signal) =>
      stackOf(signal, async (): Promise<StackDatabase> => {
        template ??= makeTemplate(signal);
        const stackDir = join(dir, `worker-${index}`);
        const data = join(stackDir, "pgdata");
        mkdirSync(stackDir, { recursive: true });
        // `cp -a` keeps the 0700 a data directory's server refuses to start without.
        await execFileAsync("cp", ["-a", await template, data]);
        const what = `stack ${index}'s Postgres`;
        await startCluster(bin, data, stackDir, what, env, server);
        const stop = async (): Promise<void> => {
          await execFileAsync(join(bin, "pg_ctl"), ["-D", data, "-m", "immediate", "-w", "stop"]);
        };
        const url = socketUrl("postgres", databaseName, stackDir);
        try {
          await ready(url, what, signal);
        } catch (error) {
          // The postmaster is up from `startCluster` on, and a wait the run's signal or the
          // deadline ended returns no `StackDatabase`, so no caller holds a stop for it: the
          // pool would delete this data directory under a server still serving. A stop that fails
          // here is a server that is already gone, which is why the failure the caller sees is the
          // wait's.
          await stop().catch(() => {});
          throw error;
        }
        return { socketDirectory: stackDir, url, stop };
      }),
  };
}

/** The container's own lines, the last 20 for a refusal that would otherwise say only that
 *  nothing answered (a server that exits at once leaves its reason there and nowhere else), or
 *  all of them for a failed run's record (`StackDatabase.stop`). */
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
  // Each stack's server answers on a unix socket in a directory of this machine that docker mounts
  // into its container. A docker engine that runs its containers in a VM carries no unix socket
  // across that mount, so the socket would never answer: on macOS, where every engine is such a
  // VM (Docker Desktop, colima), the run is refused here, by name, before any container starts.
  // The same holds for a VM-backed engine on Linux, which this cannot read from the platform:
  // such a run fails at the ready wait with psql finding no socket, and the refusal below names
  // the variable that runs a local Postgres instead.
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
  // The stall's directory, read-only at its own path, and the library preloaded into every
  // process of the container, the server's among them.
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
        // The server's socket directory: a directory of the stack's own under the run's, mounted
        // where the image's server makes its socket. The server runs as the image's own `postgres`
        // user, which the directory lets write there (0777, with no sticky bit, under the run's
        // directory, which only this user may enter), so this user may remove its socket and lock
        // file with the run however the server ended. Not this process's own user: the image's
        // entrypoint runs a user its /etc/passwd does not name under nss_wrapper, setting
        // LD_PRELOAD to that library and unsetting it after initdb, so a disk stall's library
        // (`stalled` below) would never reach the server.
        const socketDirectory = join(dir, `pg-${index}`);
        const url = socketUrl("postgres:dispatch", databaseName, socketDirectory);
        mkdirSync(socketDirectory, { recursive: true });
        chmodSync(socketDirectory, 0o777);
        const remove = async (): Promise<void> => {
          await execFileAsync("docker", ["rm", "--force", "--volumes", container]).catch(() => {});
        };
        try {
          await execFileAsync("docker", [
            "run",
            "--detach",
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
            // Nothing is mounted at the data directory, so the image places it itself and it
            // dies with the container, which is what a stack's data is meant to do. Two mounts
            // were tried and refused: a bind mount of a directory this process made, which the
            // image's own user may neither write nor chown, and a tmpfs at
            // /var/lib/postgresql/data, which this image's Postgres 18 entrypoint reports as
            // "an unused mount/volume" and then exits, since 18 wants one mount a level up
            // (docker-library/postgres#1259).
            ...stalled,
            image,
            // No TCP address: the stack reaches the server through its socket alone, and no port
            // is published, so none is one another process could take first.
            "-c",
            "listen_addresses=",
            ...started.flatMap((setting) => ["-c", setting]),
          ]);
        } catch (error) {
          const said = await containerLog(container);
          await remove();
          throw new Error(
            `The Dispatch e2e harness cannot start: ${what} did not start from ${image}: ` +
              `${error instanceof Error ? error.message : String(error)}; the container said: ${said}`
          );
        }
        try {
          await ready(url, what, signal, true);
          // The image carries the extension; the database the image made still has to install it,
          // as migration 0072 needs it.
          await sqlAt(url, ["create extension if not exists vector"], signal);
        } catch (error) {
          // It is the server inside that never answered. Its own last lines are read before it is
          // removed.
          const said = await containerLog(container);
          await remove();
          throw new Error(
            `The Dispatch e2e harness cannot start: ${what} came up from ${image} on its socket in ` +
              `${socketDirectory} and then ${error instanceof Error ? error.message : String(error)}; ` +
              `the container said: ${said}`
          );
        }
        return {
          socketDirectory,
          url,
          stop: async (keepLog) => {
            // The log of a `services:` container, which GitHub printed at the end of the job,
            // is what merge-group run 44456291758's failure was read from; a stack's
            // container goes with its run, so a failed run prints it here first.
            if (keepLog) {
              console.error(
                `e2e/harness-postgres.ts: ${what} (container ${container}) logged:\n` +
                  (await containerLog(container, "all"))
              );
            }
            await execFileAsync("docker", ["rm", "--force", "--volumes", container]);
          },
        };
      }),
  };
}

/** The provider this run starts its stacks' Postgres from, or undefined when the caller named
 *  none, which is a run against the `DATABASE_URL` it was given. A disk stall the run asked for
 *  goes to whichever provider it names; a run against a `DATABASE_URL` starts no server to give it
 *  to (e2e/disk-stall.ts). */
export function stackPostgres(options: {
  /** The run's own temporary directory, which it removes when it ends. */
  readonly dir: string;
  /** What names this run's containers apart from another run's on one machine. */
  readonly run: string;
  readonly env?: NodeJS.ProcessEnv;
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
  const stall = stallOf(env);
  if (image !== "") return imageProvider(image, options.dir, options.run, env, stall);
  if (bin !== "") return binariesProvider(options.dir, bin, env, stall);
  return undefined;
}

// One seeded state for each block (`blockStates`, e2e/reset.ts): the database a block's seed left
// is copied once as a template, and each row of the block gets a fresh copy of it in place of the
// stack's database. PostgreSQL copies, renames and drops a database only while no other session is
// connected to it (https://www.postgresql.org/docs/current/manage-ag-templatedbs.html, and
// ALTER DATABASE's page), and the caller has already held the Dispatch server's pool
// (`holdDatabase`, e2e/api.ts). Each step first ends the backends the held server still has on the
// database: its listeners' and its leases', which a pool hold does not close. A harness psql is
// left alone, so one still open on the database makes the copy or the rename refuse, "database ...
// is being accessed by other users": that no other harness session stays on the database is
// something the copy checks, not something it covers over.
//
// The steps run in this process's own psql session (`sql`, e2e/psql.ts), which moves to the
// server's `postgres` database (`\connect`) for them and back to the stack's database after: a
// psql process started for each step cost 20 to 24 ms, and the restore took four, then a fifth to
// start the session again (INFRA-8839's B0 measure: 97 restores of whole-text-input).
//
// The copy a restore puts in place is made before the row asks for it: after each freeze and each
// restore, a psql of its own drops the database the restore took out and copies the template again
// as the next row's (`<template>_next`), while the row runs. The restore itself then only renames:
// the stack's database to `<template>_old` and the waiting copy to the stack's database's name. The
// drop (37 ms) and the copy (85 ms) were the restore's two largest parts.
//
// The copies are `STRATEGY FILE_COPY`: the stack's database (44 MB) is copied at the file level
// after a checkpoint, which `fsync=off` keeps cheap. WAL_LOG reads every page through the 64 MB
// buffer pool and writes it to the WAL, which took 318 ms for the same copy and would push the
// database the rows use out of that pool.

/** A database name the harness makes: a lowercase unquoted identifier. */
const harnessDatabaseName = /^[a-z_][a-z0-9_]{0,62}$/;

/** The database `url` names, and the URL of the same server's `postgres` database. `url` is a
 *  `DATABASE_URL` as `socketUrl` writes one, or a TCP one: the path is the database either way. */
function databaseAt(url: string): { name: string; admin: string } {
  const parts = /^(postgres(?:ql)?:\/\/[^/?#]*\/)([^?#]*)(.*)$/u.exec(url);
  const name = parts === null ? "" : decodeURIComponent(parts[2] ?? "");
  if (parts === null || !harnessDatabaseName.test(name)) {
    throw new Error(
      "A block's seeded state copies the database its DATABASE_URL names, which must be a " +
        "postgres:// URL whose path is a lowercase unquoted identifier; this run's names " +
        `${JSON.stringify(name)}.`
    );
  }
  return { admin: `${parts[1]}postgres${parts[3]}`, name };
}

function harnessDatabase(name: string): string {
  if (!harnessDatabaseName.test(name)) {
    throw new Error(`${JSON.stringify(name)} is not a database name the harness makes`);
  }
  return name;
}

/** Ends every backend on `name` but this session's and the harness's own psqls. */
function endServerBackends(name: string): string {
  return (
    "select count(pg_terminate_backend(pid)) from pg_stat_activity " +
    `where datname = '${name}' and pid <> pg_backend_pid() ` +
    `and application_name <> '${harnessApplicationName}'`
  );
}

/** Where a sequence of a database stands (`readFacts`), its value as text, since a bigint can pass
 *  what a JavaScript number holds exactly. */
interface SequenceAt {
  readonly schemaname: string;
  readonly sequencename: string;
  readonly value: string;
}

/** What a restore reads of a database in one query (`readFacts`): where each sequence stands, and
 *  a mark of each table of `kept` it holds that any write to the table changes (`marksOf`). */
interface DatabaseFacts {
  readonly sequences: readonly SequenceAt[];
  readonly marks: Readonly<Record<string, string>>;
}

/** The query whose one value is the `DatabaseFacts` of the database the session is on, `tables`
 *  being the tables of `kept` it holds, after `label` and a colon. */
function readFacts(label: string, tables: readonly string[]): string {
  return (
    `select '${label}:' || json_build_object('sequences', (select coalesce(json_agg(json_build_object(` +
    "'schemaname', schemaname, 'sequencename', sequencename, 'value', last_value::text)), '[]') " +
    `from pg_sequences where last_value is not null), 'marks', ${marksOf(tables)})::text`
  );
}

/** A JSON object of a mark of each table of `tables` (`readFacts`): its rows' count and the newest
 *  transaction that wrote one of them. A copy of a template holds the template's rows as its
 *  transactions wrote them, so it marks each table as the template does; an insert or an update
 *  writes a row in a newer transaction, and a delete alone lowers the count. It reads no row's
 *  text: with each table's fingerprint (`printsOf`) in its place, the read took 7.7 to 11.3 ms of
 *  each whole-text-input restore (INFRA-8839 B0's runs bj-20261218t230233-6897e630-4fb0 to
 *  bj-20261218t230303-6897e630-17ea), and the sequences alone 1.5 to 1.6 ms
 *  (bj-20261218t222216-5b6a8141-ef17, bj-20261218t222219-5b6a8141-da09). */
function marksOf(tables: readonly string[]): string {
  const marks = tables.map(
    (table) =>
      `'${table}', (select count(*) || ':' || coalesce(max(t.xmin::text::bigint), 0) from public.${table} t)`
  );
  return `json_build_object(${marks.join(", ")})`;
}

/** A JSON object of a fingerprint of the rows of each table of `tables`: their count and the sum of
 *  their 64-bit hashes, which no order changes, so two tables print alike where they hold the same
 *  rows, and two that hold other rows print alike by a hash collision alone. */
function printsOf(tables: readonly string[]): string {
  const prints = tables.map(
    (table) =>
      `'${table}', (select count(*) || ':' || coalesce(sum(hashtextextended(t::text, 0)), 0) from public.${table} t)`
  );
  return `json_build_object(${prints.join(", ")})`;
}

/** The value of the line of `output` that starts with `label` and a colon (`readFacts`). */
function labelled<T>(output: string, label: string): T {
  const line = output.split("\n").find((each) => each.startsWith(`${label}:`));
  if (line === undefined) {
    throw new Error(`A restore's psql step printed no ${label} line; it printed: ${output}`);
  }
  return JSON.parse(line.slice(label.length + 1)) as T;
}

/** How long each part of a restore took, in ms, in the order it ran, and the tables of `kept` it
 *  carried over the swap (`DatabaseCopies.restore`). */
export interface RestoreParts {
  readonly ms: Readonly<Record<string, number>>;
  readonly carried: readonly string[];
}

/** The copies one worker's blocks take of the database `url` names, which this process's psql
 *  session (`sql`) must be on. Each table of `kept` that the database holds keeps its rows through
 *  a restore as they stand on the database before it: the server's own process rows
 *  (`processTables`, e2e/reset.ts), which a template holds as they stood when it was made, and a
 *  restore that put those back rewound the server's registration to the template's, so that its
 *  next heartbeat found it lapsed and joined the registry again (INFRA-8839 B0's run
 *  bj-20261218t204036-f56c59fd-aea5: 51 rejoins in its two targets, none at the base). */
export interface DatabaseCopies {
  /** Copies the database as it stands to a new database `template`, then starts the copy of it
   *  that the next `restore` takes. */
  freeze(template: string): Promise<void>;
  /** Copies the database as it stands to a new database `database` of the run's: `dispose` leaves
   *  it, and no copy of it is started. Each import of a block state into this stack starts from it
   *  (`importBlockTemplate`). */
  snapshot(database: string): Promise<void>;
  /** Puts the copy of `template` made since the last step in place of the database, with the rows
   *  of `kept` as they stood before. Every sequence then stands where it stood before, if that is
   *  past where the template left it: the server keeps the ids it has seen in memory - the event
   *  log's relay and horizon read only above the last event id they passed - and the reset this
   *  replaces never turns a sequence back, so neither does this. Answers how long each part took. */
  restore(template: string): Promise<RestoreParts>;
  /** Takes `template`, which a process before this one made in this database's server
   *  (`importBlockTemplate`, or this process's own predecessor on the stack), as one of this
   *  worker's: the next `restore` puts a copy of it in place, and `dispose` leaves it, since it is
   *  the run's and not the worker's. The copy the next `restore` takes is started where none waits. */
  adopt(template: string): Promise<void>;
  /** Waits for the copy being made beside the row. */
  settled(): Promise<void>;
  /** Waits for the copy being made, then drops every template this worker made itself, its waiting
   *  copy and the database a restore took out. */
  dispose(): Promise<void>;
}

export function databaseCopies(url: string, kept: readonly string[] = []): DatabaseCopies {
  for (const table of kept) harnessDatabase(table);
  const { admin, name } = databaseAt(url);
  const next = (template: string): string => harnessDatabase(`${template}_next`);
  const old = (template: string): string => harnessDatabase(`${template}_old`);
  const templates = new Set<string>();
  const adopted = new Set<string>();
  // The copy being made beside the row. Its failure is raised by the next step that waits for it,
  // never as an unhandled rejection of its own.
  let making: Promise<unknown> = Promise.resolve();
  const makeBeside = (statements: string[]): void => {
    making = sqlAt(admin, statements);
    making.catch(() => undefined);
  };
  const copyOf = (template: string): string[] => [
    `drop database if exists ${next(template)}`,
    `create database ${next(template)} template ${template} strategy file_copy`,
  ];
  // A step that fails can leave the session on the `postgres` database: the next `sql` call then
  // starts a session of its own on the stack's database again.
  const inSession = async (...statements: string[]): Promise<string> => {
    try {
      return await sql(...statements);
    } catch (error) {
      resetSession();
      throw error;
    }
  };
  // psql's `:ERROR` is the verdict of the last SQL query, not of a `\connect`; and a script's
  // `\connect` that fails closes the old connection, after which no statement reaches a database
  // until another `\connect` succeeds (psql's documentation). So each move is read back, and one
  // that did not land fails the step rather than leaving the steps after it to reach nothing.
  const connect = async (database: string): Promise<void> => {
    const now = (await inSession(`\\connect ${database}`, "select current_database()"))
      .split("\n")
      .at(-1);
    if (now !== database) {
      resetSession();
      throw new Error(
        `The harness's psql session did not move to the database ${database}: it is on ` +
          `${JSON.stringify(now ?? "")}.`
      );
    }
  };
  // The database as it stands, copied to `database` with every server backend on it ended.
  const copyTo = async (database: string): Promise<void> => {
    await making;
    await connect("postgres");
    await inSession(
      endServerBackends(name),
      `create database ${harnessDatabase(database)} template ${name} strategy file_copy`
    );
    await connect(name);
  };
  // The tables of `kept` the database holds, read once; and the files their rows wait in while a
  // restore swaps the databases, which are in two databases no statement reaches both of.
  let keptHere: Promise<string[]> | undefined;
  let carried: string | undefined;
  // What each template holds, read in this worker's first restore of it: a copy of it holds the
  // same, so a restore takes out over the swap only the tables of `kept` written since the
  // template, puts back only those whose rows differ from the template's, and moves only the
  // sequences that have moved past it. Carrying every table took 18 to 19 ms of
  // whole-text-input's 55 to 59 ms copy, 12 to 14 ms of it the load into the copy just swapped
  // in, on a session new to it (INFRA-8839 B0's runs bj-20261218t222216-5b6a8141-ef17 and
  // bj-20261218t222219-5b6a8141-da09, averages of 100 restores each).
  const templateHolds = new Map<
    string,
    { readonly facts: DatabaseFacts; readonly prints: Readonly<Record<string, string>> }
  >();
  return {
    async freeze(template) {
      templates.add(harnessDatabase(template));
      await making;
      // Each copy of the template reads as the template was left, so its tables' planner
      // statistics, hint bits and visibility map are set once here, not left for every copy.
      await inSession("vacuum (freeze, analyze)");
      await copyTo(template);
      makeBeside(copyOf(template));
    },
    snapshot: copyTo,
    async restore(template) {
      const ms: Record<string, number> = {};
      let at = performance.now();
      const lap = (part: string): void => {
        const now = performance.now();
        ms[part] = Math.round((now - at) * 10) / 10;
        at = now;
      };
      await making;
      lap("beside");
      await inSession(endServerBackends(name));
      lap("end");
      keptHere ??= inSession(
        "select coalesce(string_agg(relname, ',' order by relname), '') from pg_class " +
          `where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') and relname = any(array[${kept.map((table) => `'${table}'`).join(", ")}]::text[])`
      ).then((names) => (names === "" ? [] : names.split(",")));
      const tables = await keptHere;
      const now = labelled<DatabaseFacts>(await inSession(readFacts("now", tables)), "now");
      lap("read");
      // A worker's first restore of the template takes every table out, and puts back only those
      // whose rows differ from the copy's; a table it puts back marks itself as written since the
      // template, so each later restore takes and puts back the tables written since the template.
      const known = templateHolds.get(template);
      const out =
        known === undefined
          ? tables
          : tables.filter((table) => known.facts.marks[table] !== now.marks[table]);
      carried ??=
        tables.length === 0 ? undefined : mkdtempSync(join(tmpdir(), "dispatch-e2e-kept-"));
      const file = (table: string): string => join(carried ?? "", table);
      // The rows taken out are printed before the swap, and the rows put back held to that.
      const before =
        out.length === 0
          ? {}
          : labelled<Readonly<Record<string, string>>>(
              await inSession(
                [
                  ...out.map((table) => `\\copy public.${table} to '${file(table)}'`),
                  `select 'before:' || ${printsOf(out)}::text;`,
                ].join("\n")
              ),
              "before"
            );
      lap("carry out");
      await connect("postgres");
      lap("to postgres");
      await inSession(
        endServerBackends(name),
        `alter database ${name} rename to ${old(template)}`,
        `alter database ${next(template)} rename to ${name}`
      );
      lap("rename");
      await connect(name);
      lap("back");
      let holds = known;
      if (holds === undefined) {
        // The copy's facts and rows are the template's.
        const read = await inSession(
          `${readFacts("template", tables)};`,
          `select 'prints:' || ${printsOf(tables)}::text`
        );
        holds = { facts: labelled(read, "template"), prints: labelled(read, "prints") };
        templateHolds.set(template, holds);
      }
      const { prints } = holds;
      const back = out.filter((table) => prints[table] !== before[table]);
      if (back.length > 0) {
        // The rows go in with no trigger run on them, as `importBlockTemplate` loads its rows.
        // psql runs on past a meta-command that fails, so the tables loaded are printed again.
        const after = labelled<Readonly<Record<string, string>>>(
          await inSession(
            [
              `set session_replication_role = replica; ${back.map((table) => `delete from public.${table};`).join(" ")}`,
              ...back.map((table) => `\\copy public.${table} from '${file(table)}'`),
              "reset session_replication_role;",
              `select 'after:' || ${printsOf(back)}::text;`,
            ].join("\n")
          ),
          "after"
        );
        const differ = back.filter((table) => after[table] !== before[table]);
        if (differ.length > 0) {
          throw new Error(
            `The restore of ${template} put back other rows of ${differ.join(", ")} than the database held before it.`
          );
        }
      }
      lap("carry in");
      const stood = new Map(
        holds.facts.sequences.map((each) => [`${each.schemaname}.${each.sequencename}`, each.value])
      );
      const moved = now.sequences.filter((each) => {
        const there = stood.get(`${each.schemaname}.${each.sequencename}`);
        return there === undefined || BigInt(there) < BigInt(each.value);
      });
      if (moved.length > 0) {
        await inSession(
          "select count(setval(format('%I.%I', w.schemaname, w.sequencename)::regclass, w.value)) " +
            `from json_to_recordset('${JSON.stringify(moved).replaceAll("'", "''")}'::json) ` +
            "as w(schemaname text, sequencename text, value bigint)"
        );
      }
      lap("sequences back");
      makeBeside([`drop database ${old(template)}`, ...copyOf(template)]);
      return { carried: back, ms };
    },
    async adopt(template) {
      adopted.add(harnessDatabase(template));
      await making;
      const waiting = await inSession(
        `select count(*) from pg_database where datname = '${next(template)}'`
      );
      if (waiting !== "1") makeBeside(copyOf(template));
    },
    async settled() {
      await making;
    },
    async dispose() {
      try {
        await making;
      } finally {
        if (carried !== undefined) rmSync(carried, { force: true, recursive: true });
        carried = undefined;
        const made = [...templates]
          .filter((template) => !adopted.has(template))
          .flatMap((template) => [next(template), old(template), template]);
        templates.clear();
        adopted.clear();
        if (made.length > 0) {
          await sqlAt(
            admin,
            made.map((database) => `drop database if exists ${database}`)
          );
        }
      }
    },
  };
}

// A block's seeded state once in a run (e2e/run-block-states.ts): the stack that seeded it dumps
// its template, and each other stack's Postgres loads the dump as a template of its own. Each
// stack keeps its own server, and a dump is the cheaper of the two ways to move one between
// servers on the runner (INFRA-8839 B0's measure, run bj-20261218t170836-ce3530e7-14a7: a dump
// of the 40 MB stack database 0.66 s uncompressed and a parallel restore 1.5 s, against a clean
// stop, a copy of the 494 MB data directory, which ext4 cannot reflink, 1.05 s, and a start, which
// must come before any stack's Dispatch server starts on it).
//
// A template is taken with the stack's own server held off it, as the freeze took it, so it holds
// the stack's server-process rows too: its registration, its leases and the builds it published
// at boot (`processTables`, e2e/reset.ts). Another stack's server reads its own rows, and a copy
// that held only the seeding server's would leave it unregistered at its next heartbeat, its leases
// gone, from its first restore on. So the dump leaves those tables' rows out, and each import
// starts from a copy of the importing stack's own database (`DatabaseCopies.snapshot`), which holds
// that stack's rows of them, and loads the dump's rows of every other table in place of the copy's.
//
// Only rows move: the schema is the same migrations' in every stack. A whole restore made the
// schema again in each import, and then put the importing stack's rows of `processTables`, the web
// build's assets among them, in place of the dump's: 2.2 to 4.9 s an import, 1.1 to 3.0 s of it
// the restore and 0.8 to 1.6 s the rows, which put foot-sweep's first row 29 to 37 s after its
// target started, against 11 to 13 s at the base (INFRA-8839 B0's runs
// bj-20261218t201745-3c3c032b-eb77, bj-20261218t201753-3c3c032b-cd8c,
// bj-20261218t201806-3c3c032b-3751, bj-20261218t201822-3c3c032b-9b81 and
// bj-20261218t201826-3c3c032b-31f1).
//
// The rows go in with no trigger run on them (`session_replication_role = replica`), as a
// restore's data goes in before its triggers exist. A trigger that fires in that role too
// (`ENABLE ALWAYS`, the comment lists' marks and guards of migration 20261213074229) is disabled
// for the load and enabled in its own mode after it: one would mark each comment loaded, and its
// guards refuse the delete of the copy's marks.

/** The `pg_dump`, `pg_restore` and `psql` of the stacks' Postgres: `DISPATCH_E2E_PG_BIN`'s, of the
 *  same version as the servers, or undefined where the run names none, which has no binaries of
 *  the servers' version on this side and seeds each block in each worker instead. */
export function pgClientDirectory(env: NodeJS.ProcessEnv = process.env): string | undefined {
  const bin = env[pgBinVariable] ?? "";
  return bin !== "" && existsSync(join(bin, "pg_restore")) ? bin : undefined;
}

/** The URL of `database` on the server `url` names. */
function databaseOn(url: string, database: string): string {
  return databaseAt(url).admin.replace(/\/postgres(?=[?#]|$)/u, `/${harnessDatabase(database)}`);
}

/** Writes the rows of the template `template` of the server `url` names to `file`, every table's
 *  but `processTables`', uncompressed: compressed, a whole dump took 2.6 s rather than 0.66 s. The
 *  schema stays out, since every stack's is the same migrations' (`importBlockTemplate`). */
export async function dumpBlockTemplate(
  bin: string,
  url: string,
  template: string,
  file: string,
  processTables: readonly string[]
): Promise<void> {
  await execFileAsync(join(bin, "pg_dump"), [
    "--format=custom",
    "--compress=0",
    "--data-only",
    ...processTables.map((table) => `--exclude-table-data=public.${table}`),
    `--file=${file}`,
    databaseOn(url, template),
  ]);
}

/** A template's rows as `importBlockTemplate` loads them (`writeTemplateData`): `file`, a SQL
 *  script of the dump's rows of every table but `processTables`, its sequences and its
 *  materialized views, and `tables`, the tables whose rows it holds, each quoted with its schema. */
export interface TemplateData {
  readonly file: string;
  readonly tables: readonly string[];
}

/** Writes `dump`'s (`dumpBlockTemplate`) rows of every table but `processTables` to `file` as the
 *  SQL script `importBlockTemplate` loads, once for every stack that imports the template. */
export async function writeTemplateData(
  bin: string,
  dump: string,
  processTables: readonly string[],
  file: string
): Promise<TemplateData> {
  const { stdout } = await execFileAsync(join(bin, "pg_restore"), ["--list", dump], {
    maxBuffer: 64 * 1024 * 1024,
  });
  const quoted = (name: string): string => `"${name.replaceAll('"', '""')}"`;
  const tables: string[] = [];
  // A line of the list that starts with `;` is one pg_restore leaves out.
  const list = stdout.split("\n").map((line) => {
    const data = /^\d+; \d+ \d+ TABLE DATA (\S+) (\S+) /u.exec(line);
    if (data === null) return line;
    const [, schema = "", table = ""] = data;
    if (schema === "public" && processTables.includes(table)) return `;${line}`;
    tables.push(`${quoted(schema)}.${quoted(table)}`);
    return line;
  });
  if (tables.length === 0) throw new Error(`${dump} lists no table's rows to load`);
  const listed = `${file}.list`;
  writeFileSync(listed, list.join("\n"));
  await execFileAsync(join(bin, "pg_restore"), [
    "--data-only",
    `--use-list=${listed}`,
    `--file=${file}`,
    dump,
  ]);
  return { file, tables };
}

/** The milliseconds each step of one `importBlockTemplate` took. */
export interface ImportSteps {
  /** The copy of the stack's base made for the template. */
  readonly copy: number;
  /** The base's rows of the template's tables deleted, and the template's loaded. */
  readonly load: number;
  /** The copy of the template that the stack's first restore takes. */
  readonly next: number;
  /** The template vacuumed and analyzed, before that copy. */
  readonly vacuum: number;
}

/** Makes the template `template` of the server `url` names: a copy of that stack's own database
 *  `base` (`DatabaseCopies.snapshot`) with `data`'s rows (`writeTemplateData`) in place of its own
 *  rows of those tables, and starts the copy of it the stack's first restore takes
 *  (`DatabaseCopies.adopt`). */
export async function importBlockTemplate(options: {
  readonly bin: string;
  readonly url: string;
  readonly template: string;
  readonly base: string;
  readonly data: TemplateData;
}): Promise<ImportSteps> {
  const { bin, url, template, base, data } = options;
  const { admin } = databaseAt(url);
  let at = Date.now();
  const lap = (): number => {
    const before = at;
    at = Date.now();
    return at - before;
  };
  await sqlAt(admin, [
    `create database ${harnessDatabase(template)} template ${harnessDatabase(base)} strategy file_copy`,
  ]);
  const copy = lap();
  // One session: the role, the triggers it disables and its temporary table hold for the load
  // that follows. The script sets its search path empty, so the last step names the table's schema.
  await execFileAsync(join(bin, "psql"), [
    "-X",
    "-q",
    "-v",
    "ON_ERROR_STOP=1",
    "-c",
    [
      "set session_replication_role = replica",
      "create temporary table held_triggers as select format('%I.%I', n.nspname, c.relname) as rel, t.tgname, t.tgenabled from pg_catalog.pg_trigger t join pg_catalog.pg_class c on c.oid = t.tgrelid join pg_catalog.pg_namespace n on n.oid = c.relnamespace where not t.tgisinternal and t.tgenabled in ('A', 'R')",
      "do $$ declare held record; begin for held in select * from pg_temp.held_triggers loop execute format('alter table %s disable trigger %I', held.rel, held.tgname); end loop; end $$",
      ...data.tables.map((table) => `delete from ${table}`),
    ].join("; "),
    "-f",
    data.file,
    "-c",
    "do $$ declare held record; begin for held in select * from pg_temp.held_triggers loop execute format('alter table %s enable %s trigger %I', held.rel, case held.tgenabled when 'A' then 'always' else 'replica' end, held.tgname); end loop; end $$",
    databaseOn(url, template),
  ]);
  const load = lap();
  // As `DatabaseCopies.freeze` leaves a template: its planner statistics, hint bits and visibility
  // map set once, for every copy of it.
  await sqlAt(databaseOn(url, template), ["vacuum (freeze, analyze)"]);
  const vacuum = lap();
  await sqlAt(admin, [
    `create database ${harnessDatabase(`${template}_next`)} template ${harnessDatabase(template)} strategy file_copy`,
  ]);
  return { copy, load, next: lap(), vacuum };
}
