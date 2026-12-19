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
import { chmodSync, existsSync, mkdirSync } from "node:fs";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

import { buildStallLibrary, diskStallDir, stallEnvironment } from "./disk-stall";
import { Interrupted } from "./local-instance-support";
import { ownSession, sql, sqlAt } from "./psql";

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

// ───── A block's seeded state, restored in place ─────────────────────────────────────────────
//
// One seeded state for each block (`blockStates`, e2e/reset.ts). The worker's first row of a block
// seeds it through the product API, and then this file copies the tables the state lives in into a
// schema of the worker's own database (`snapshotBlock`). Each later row of the block puts those
// tables back in place from that schema (`restoreStatements`), in the stack's own database: no
// database is swapped under the server, so its pools, its connections with their prepared
// statements and plans, and the database's buffers stay warm from row to row. A design that copied
// a database for each row (cybermonklabs/legion#10342 at 6897e630) opened 1,444 request connections
// for whole-text-input against 119 at its base, each planning its statements cold (INFRA-8839's
// B0db, worker DbAfterRestore).
//
// The restore runs under `session_replication_role = replica`, which the harness may set: it signs
// in to every stack as the `postgres` superuser (`initdb -U postgres` and `socketUrl("postgres",
// …)` above, and the image's own `postgres` user). In that role no foreign-key trigger and no
// ordinary trigger fires for the restore's writes, so the cycle of `comments.ask_id` to `asks` and
// `asks.handed_back_reply_id` to `comments` needs no table order, and no insert trigger writes a row
// before its table's snapshot loads. A trigger whose `tgenabled` is `A` (`ENABLE ALWAYS`) or `R`
// still fires, which `keptTableClasses` accounts for.

/** How the restore of a block's state treats a table of `kept` (e2e/reset.ts):
 *  - `restored`: an ordinary trigger of a table of the snapshot set writes it, and that trigger
 *    does not fire for the restore's writes, so the snapshot holds it and the restore puts it back
 *    with its sources;
 *  - `fires`: only `ENABLE ALWAYS` or `ENABLE REPLICA` triggers of the set write it, so the
 *    restore's own writes keep it right; it stays out of the snapshot;
 *  - `server`: no trigger of the set writes it. The server's processes, its boot or a migration
 *    write it, and it stays out of the snapshot, as it stays across a reset. */
export type KeptClass = "restored" | "fires" | "server";

/** The class of each table of `kept` (e2e/reset.ts). e2e/block-state.e2e.ts's first row reads the
 *  catalog's (`keptTableClasses`) and fails on any difference, and on a kept table with no class
 *  here. The `restored` six, at `main` 08b377c8: the coverage counts and deltas, which the
 *  ordinary counting triggers of migration 20261124011834_search_coverage_counts keep (its lines
 *  58 to 61 and 425 to 507), and which go back together because the coverage route answers the
 *  counts plus the deltas not yet folded; and the four question-map revisions, which plain row
 *  triggers of migration 20261203165018_question_map_revisions bump (its lines 55 to 62 and 299 to
 *  532). The `fires` two: the comment lists' marks, which the five `ENABLE ALWAYS` triggers of
 *  migration 20261213074229_comment_list_marks write (its lines 126 to 128 and 166 to 167). */
export const keptClasses: Readonly<Record<string, KeptClass>> = {
  access_events_scrubbed: "server",
  block_index_event_cursors: "server",
  ci_reconcile_passes: "server",
  comment_list_marks: "fires",
  comment_watermarks: "fires",
  dashboard_assets: "server",
  dashboard_build_assets: "server",
  dashboard_builds: "server",
  document_search_backfill: "server",
  duty_holds: "server",
  duty_passes: "server",
  embedder_active: "server",
  embeddings_project_key_backfill: "server",
  embeddings_rate_limit: "server",
  issue_resolved_fill: "server",
  issue_sessions_fill: "server",
  meaning_vectors_fill: "server",
  outbox_kept_expiry_cursor: "server",
  owner_lock_legacy_mark: "server",
  parent_status_fix: "server",
  priority_members_fields_fill: "server",
  priority_members_fill: "server",
  priority_members_order_fill: "server",
  question_document_revisions: "restored",
  question_owner_revisions: "restored",
  question_project_revisions: "restored",
  question_version_revisions: "restored",
  schema_migrations: "server",
  search_coverage_counts: "restored",
  search_coverage_deltas: "restored",
  search_coverage_filled: "server",
  search_items_fill: "server",
  server_build_announcements: "server",
  server_process_excerpts_owed_by_document: "server",
  server_process_keyword_spec_vectors: "server",
  server_process_mergeable_barriers: "server",
  server_processes: "server",
  session_projects_filled: "server",
  session_titles_backfill: "server",
  text_tree_builds: "server",
  text_tree_rebuild: "server",
  text_trees: "server",
  word_records_cursor: "server",
};

/** The tables of `kept` the snapshot holds and the restore puts back (`keptClasses`). */
export const restoredKeptTables = Object.entries(keptClasses)
  .filter(([, kind]) => kind === "restored")
  .map(([table]) => table);

/** What `keptTableClasses` read from the catalog. */
export interface KeptClassReading {
  /** Each table that a trigger of the snapshot set writes, with the `tgenabled` of each such
   *  trigger (`O`, `A`, `R` or `D`) and the triggers by `<table>.<trigger>:<tgenabled>`. */
  readonly written: ReadonlyMap<string, { readonly enabled: string; readonly by: string }>;
  /** The tables of the snapshot set, by name. */
  readonly members: ReadonlySet<string>;
}

/** Reads from the catalog which tables the triggers of the snapshot set write: the set is the
 *  rows `setQuery` answers (`snapshotSetQuery`, e2e/reset.ts), one `rel regclass` each. For each
 *  trigger of a table of the set that is not internal (`pg_trigger.tgisinternal` false), the tables
 *  its function writes are the names after `insert into`, `update` and `delete from` in its
 *  `pg_proc.prosrc`, with or without `public.`, and in the body of each function of `public` that
 *  the body calls, followed until no new function is found. Postgres records no dependency on what
 *  a PL/pgSQL body writes, so the function's text is the catalog's only record of it. A word after
 *  `update` that names no table, such as `set` of `do update set`, matches no table and is left
 *  out by the caller. */
export async function keptTableClasses(setQuery: string): Promise<KeptClassReading> {
  const written = await sql(
    `WITH RECURSIVE members AS (SELECT DISTINCT rel FROM (${setQuery}) member),
      triggers AS (
        SELECT t.oid AS trigger, t.tgname::text AS name, c.relname::text AS on_table,
               t.tgenabled::text AS enabled, t.tgfoid AS fn
          FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid
          WHERE NOT t.tgisinternal AND t.tgrelid IN (SELECT rel FROM members)),
      reached(trigger, fn) AS (
        SELECT trigger, fn FROM triggers
        UNION
        SELECT r.trigger, p.oid FROM reached r
          JOIN pg_proc body ON body.oid = r.fn
          JOIN pg_proc p ON p.pronamespace = 'public'::regnamespace AND p.oid <> body.oid
            AND body.prosrc ~* ('\\m' || p.proname || '\\s*\\(')),
      writes AS (
        SELECT DISTINCT r.trigger, lower(m[1]) AS table_name
          FROM reached r JOIN pg_proc p ON p.oid = r.fn,
          LATERAL regexp_matches(p.prosrc,
            '(?:insert\\s+into|update|delete\\s+from)\\s+(?:only\\s+)?(?:public\\.)?"?([a-z_][a-z0-9_]*)', 'gi') AS m)
    SELECT w.table_name || '|' || string_agg(DISTINCT t.enabled, '' ORDER BY t.enabled) || '|' ||
           string_agg(DISTINCT t.on_table || '.' || t.name || ':' || t.enabled, ' ')
      FROM writes w JOIN triggers t USING (trigger)
      GROUP BY w.table_name ORDER BY w.table_name`
  );
  const members = await sql(
    `SELECT c.relname FROM (SELECT DISTINCT rel FROM (${setQuery}) member) m
       JOIN pg_class c ON c.oid = m.rel ORDER BY c.relname`
  );
  return {
    members: new Set(members.split("\n").filter((name) => name !== "")),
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

/** A block's snapshot schema: `e2e_block_` and the block's hash (`blockKey`, e2e/reset.ts). */
const snapshotSchemaName = /^e2e_block_[0-9a-f]{16}$/;

/** `schema`, refused unless it is a block's snapshot schema, so no other text is written into SQL. */
function snapshotSchema(schema: string): string {
  if (!snapshotSchemaName.test(schema)) {
    throw new Error(
      `${JSON.stringify(schema)} is not a block's snapshot schema (e2e_block_<hash>)`
    );
  }
  return schema;
}

/** Copies the tables of the snapshot set (`setQuery`'s rows, `snapshotSetQuery` of e2e/reset.ts)
 *  into the schema `schema` of this worker's database, dropping one of that name first, as a
 *  worker a failed row replaced may have left it. The copy is one `REPEATABLE READ` transaction, so
 *  every table is copied as of one moment: a background pass that commits during the copy is in it
 *  whole or not at all, such as the coverage fold, which moves items from `search_coverage_deltas`
 *  to `search_coverage_counts` in one transaction (`embedqueue/counts.go`, lines 24 to 36). Its
 *  table `e2e_tables` lists each table of the set: its name, its copy where it holds rows, its
 *  stored columns (`pg_attribute` with `attnum > 0`, not `attisdropped`, and `attgenerated = ''`),
 *  the same columns as the restore compares them (`compare`: as they are, or as text where their
 *  type, or an array's element type, has no default btree operator class, such as `json`, since
 *  Postgres compares two whole-row values field by field with each field's btree order), whether
 *  it has an identity column (`attidentity` `a` or `d`), whether the reset locks it ROW EXCLUSIVE
 *  (`row_locked`), whether it is partitioned, which rows of it the snapshot holds (`scenario`),
 *  and how many it holds. Its table `e2e_sequences` holds the `last_value` and `is_called` of
 *  each sequence a table of the set owns, identity sequences included. It holds no mark of any
 *  table, since the restore compares every table of the set with its copy. */
export async function snapshotBlock(schema: string, setQuery: string): Promise<void> {
  const at = snapshotSchema(schema);
  await sql(
    "BEGIN ISOLATION LEVEL REPEATABLE READ",
    `DO $$
      DECLARE
        -- Not \`entry\`, which names a row source of the set's own SQL (\`restoreStatements\`).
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
          rows bigint NOT NULL, scenario text NOT NULL, compare text NOT NULL,
          partitioned boolean NOT NULL);
        CREATE TABLE ${at}.e2e_sequences (
          seq text PRIMARY KEY, last_value bigint NOT NULL, is_called boolean NOT NULL);
        -- Each table's row versions as the last restore from this schema left them
        -- (\`restoreStatements\`); none until the first.
        CREATE TABLE ${at}.e2e_versions (rel text PRIMARY KEY, versions text NOT NULL);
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
                   coalesce(bool_or(a.attidentity IN ('a', 'd')), false), held, snap.scenario,
                   string_agg(CASE WHEN ordered.opclass IS NULL THEN quote_ident(a.attname) || '::text'
                                   ELSE quote_ident(a.attname) END, ', ' ORDER BY a.attnum),
                   (SELECT c.relkind = 'p' FROM pg_class c WHERE c.oid = snap.rel)
              FROM pg_attribute a
              JOIN pg_type t ON t.oid = a.atttypid
              JOIN pg_type b ON b.oid = CASE WHEN t.typtype = 'd' THEN t.typbasetype ELSE t.oid END
              JOIN pg_type e ON e.oid = CASE WHEN b.typsubscript = 'array_subscript_handler'::regproc
                                             THEN b.typelem ELSE b.oid END
              LEFT JOIN LATERAL (
                SELECT o.oid AS opclass FROM pg_opclass o
                  WHERE o.opcmethod = (SELECT m.oid FROM pg_am m WHERE m.amname = 'btree')
                    AND o.opcdefault
                    AND o.opcintype IN (e.oid, CASE e.typtype
                      WHEN 'e' THEN 'anyenum'::regtype::oid WHEN 'c' THEN 'record'::regtype::oid
                      WHEN 'r' THEN 'anyrange'::regtype::oid
                      WHEN 'm' THEN 'anymultirange'::regtype::oid END)
                  LIMIT 1) ordered ON true
              WHERE a.attrelid = snap.rel AND a.attnum > 0 AND NOT a.attisdropped
                AND a.attgenerated = '';
        END LOOP;
        -- The sequences the set's own columns own (pg_depend's 'a' for a serial, 'i' for an
        -- identity column), as the reset restarts them.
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

/** The parts of the restore of `schema` (`snapshotBlock`) that run inside the reset's own start
 *  (`exclusiveBlock`, e2e/reset.ts), which ends the backends an earlier row left, takes the locks
 *  and raises the warnings: `declare`, its variables; `prelude`, what runs before the locks; and
 *  `body`, what runs once every lock is held. `elapsed` is the block's SQL for the milliseconds
 *  since `phase_start`, which each part's LOG line reports and then resets.
 *
 *  Step 1, the prelude: `session_replication_role = replica` for the transaction (the comment at
 *  the head of this part of the file), and the tables to lock: every table of the set but those
 *  the reset locks ROW EXCLUSIVE, which its start locks itself.
 *  Step 3, the tables a write changed: each table's row versions, as the transactions that wrote
 *  them (`xmin`) with how many rows each, against those the last restore from this schema left
 *  (`e2e_versions`), for each table that may hold a row version: a table of `pg_relation_size` 0
 *  has none, and the lock taken above keeps it so, but for a partitioned table, whose size is its
 *  partitions'. Every write gives the rows it writes the id of its own transaction, and a delete
 *  takes a row out, so a table whose versions are as the last restore left them holds the rows it
 *  left, which are its copy's. That holds for a transaction that took its id before the last
 *  restore and then changes a row in place: no row of the table had its id when the restore read
 *  them, since it had written none, or the restore's lock would have waited for it to end. The row
 *  count and the newest `xmin` alone, the record the design before this one would have kept, miss
 *  that write: both stay as they were (https://www.postgresql.org/docs/18/transaction-id.html).
 *  The first restore from a schema has no versions to compare, so every table counts as changed.
 *  Step 4: one statement deletes, from each changed table, the rows its copy does not hold: for a
 *  table whose snapshot holds rows, every copy of each whole-row value of (live `EXCEPT ALL`
 *  snapshot), by `ctid`, comparing `compare`; for a table whose snapshot holds none, its rows
 *  (`scenario`). Step 5: one statement inserts, into each changed table whose snapshot holds rows,
 *  the snapshot rows live does not hold, as many copies of each whole-row value as the snapshot
 *  holds more than live, naming only its stored columns, so a generated column such as
 *  `user_threads.unread` is computed again; a table with an identity column, such as
 *  `request_key_steps.id`, takes `OVERRIDING SYSTEM VALUE`. Then the changed tables' versions are
 *  recorded again. A restore that rewrote every row took 57 to 70 ms; one that compared every row
 *  of every table took 95 ms, as long as rewriting them, and most of a row's restore changes a few
 *  small tables (INFRA-8839 B0's runs bj-20261219t05...-89ca60ce and r8 at c0af8772, each
 *  worker's `postgres.log`). Nothing is a `TRUNCATE`: a truncate gives the table a new file, which
 *  ends the cached plans of every server connection that reads the table. Under the replica role
 *  no foreign key is checked, so no order among the tables is needed, and each statement's LOG
 *  line names the tables it wrote and how many rows.
 *  Step 6: `setval` each sequence back to its snapshot value and `is_called`. */
export function restoreStatements(
  schema: string,
  elapsed: string
): { declare: string; prelude: string; body: string } {
  const at = snapshotSchema(schema);
  // `SELECT <total>, <table>=<rows> ...` over the CTEs `<prefix><ord>`, one per row of the
  // statement's tables: the main query of each statement, whose answer the LOG line reports.
  const counted = (prefix: string): string => `
          || ' SELECT ' || string_agg(format('(SELECT count(*) FROM ${prefix}%s)', ord), ' + ' ORDER BY ord)
          || ', array_to_string(ARRAY[' || string_agg(format(
               '(SELECT %L || count(*) FROM ${prefix}%s HAVING count(*) > 0)', name || '=', ord),
               ', ' ORDER BY ord) || '], '' '')'`;
  // One table's row versions, `rel` and `versions`, as a query over a row of `e2e_tables`.
  const versionsOf = `format('SELECT %L AS rel, coalesce((SELECT string_agg(x || '':'' || n, '','' ORDER BY x) '
                 'FROM (SELECT xmin::text AS x, count(*) AS n FROM %s WHERE %s GROUP BY 1) v), '''') AS versions',
                 rel, rel, scenario)`;
  return {
    body: `
        SELECT string_agg(${versionsOf}, ' UNION ALL ' ORDER BY ord)
          INTO restore_sql
          FROM ${at}.e2e_tables
          WHERE rows > 0 OR partitioned OR pg_relation_size(rel::regclass) > 0;
        EXECUTE format('SELECT coalesce(array_agg(t.ord ORDER BY t.ord), ''{}'') FROM ${at}.e2e_tables t '
            'LEFT JOIN (%s) live USING (rel) LEFT JOIN ${at}.e2e_versions kept USING (rel) '
            'WHERE kept.rel IS NULL OR kept.versions IS DISTINCT FROM coalesce(live.versions, '''')',
            coalesce(restore_sql, 'SELECT NULL::text AS rel, NULL::text AS versions WHERE false'))
          INTO touched;
        RAISE LOG 'restore: versions % ms, % tables changed', ${elapsed}, cardinality(touched);
        phase_start := clock_timestamp();
        restore_sql := NULL;
        SELECT 'WITH ' || string_agg(CASE WHEN rows = 0
                 THEN format('d%s AS (DELETE FROM %s WHERE %s RETURNING 1)', ord, rel, scenario)
                 ELSE format('d%s AS (DELETE FROM %s WHERE ctid = ANY (ARRAY('
                   'SELECT live.ctid FROM (SELECT ctid, row(%s) AS e2e_row FROM %s WHERE %s) live '
                   'JOIN (SELECT row(%s) AS e2e_row FROM %s WHERE %s '
                   'EXCEPT ALL SELECT row(%s) FROM %s) extra USING (e2e_row))) RETURNING 1)',
                   ord, rel, compare, rel, scenario, compare, rel, scenario, compare, copy)
                 END, ', ' ORDER BY ord) ${counted("d")}
          INTO restore_sql
          FROM ${at}.e2e_tables
          WHERE ord = ANY (touched)
            AND (rows > 0 OR partitioned OR pg_relation_size(rel::regclass) > 0);
        IF restore_sql IS NOT NULL THEN
          EXECUTE restore_sql INTO moved, changed;
        END IF;
        RAISE LOG 'restore: delete % ms, % rows: %', ${elapsed}, coalesce(moved, 0),
          coalesce(nullif(changed, ''), 'none');
        phase_start := clock_timestamp();
        restore_sql := NULL;
        moved := NULL;
        changed := NULL;
        SELECT 'WITH ' || string_agg(format('i%s AS (INSERT INTO %s (%s) %s SELECT %s FROM ('
                 'SELECT *, row_number() OVER (PARTITION BY e2e_row) AS e2e_nth '
                 'FROM (SELECT *, row(%s) AS e2e_row FROM %s) wanted) want '
                 'LEFT JOIN (SELECT row(%s) AS e2e_row, count(*) AS e2e_live FROM %s WHERE %s '
                 'GROUP BY 1) live USING (e2e_row) '
                 'WHERE want.e2e_nth > coalesce(live.e2e_live, 0) RETURNING 1)',
                 ord, rel, columns, CASE WHEN identity THEN 'OVERRIDING SYSTEM VALUE' ELSE '' END,
                 columns, compare, copy, compare, rel, scenario), ', ' ORDER BY ord) ${counted("i")}
          INTO restore_sql
          FROM ${at}.e2e_tables
          WHERE rows > 0 AND ord = ANY (touched);
        IF restore_sql IS NOT NULL THEN
          EXECUTE restore_sql INTO moved, changed;
        END IF;
        RAISE LOG 'restore: reload % ms, % rows: %', ${elapsed}, coalesce(moved, 0),
          coalesce(nullif(changed, ''), 'none');
        phase_start := clock_timestamp();
        restore_sql := NULL;
        SELECT string_agg(${versionsOf}, ' UNION ALL ' ORDER BY ord)
          INTO restore_sql
          FROM ${at}.e2e_tables
          WHERE ord = ANY (touched);
        IF restore_sql IS NOT NULL THEN
          EXECUTE format('INSERT INTO ${at}.e2e_versions SELECT rel, versions FROM (%s) v '
            'ON CONFLICT (rel) DO UPDATE SET versions = excluded.versions', restore_sql);
        END IF;
        RAISE LOG 'restore: record % ms', ${elapsed};
        phase_start := clock_timestamp();
        FOR snap_sequence IN SELECT seq, last_value, is_called FROM ${at}.e2e_sequences LOOP
          PERFORM setval(snap_sequence.seq::regclass, snap_sequence.last_value,
            snap_sequence.is_called);
        END LOOP;
        RAISE LOG 'restore: sequences % ms', ${elapsed};
        phase_start := clock_timestamp();`,
    // Not `entry`: the reset's own SQL of its ROW EXCLUSIVE tables names a row source so
    // (`recordedMigrationRegclassSql`, e2e/migration-tables.ts), and a variable of that name would
    // take its place.
    declare: `snap_sequence record;
        restore_sql text;
        touched int[];
        moved bigint;
        changed text;`,
    prelude: `
        PERFORM set_config('session_replication_role', 'replica', true);
        SELECT array_agg(rel::regclass ORDER BY ord) INTO locked
          FROM ${at}.e2e_tables WHERE NOT row_locked;`,
  };
}

/** How many rows the snapshot `schema` holds of `table`; refused where the set holds no such
 *  table. */
export async function snapshotRowCount(schema: string, table: string): Promise<number> {
  const rows = await sql(
    `SELECT rows FROM ${snapshotSchema(schema)}.e2e_tables WHERE name = ${quoted(table)}`
  );
  if (rows === "") throw new Error(`The snapshot ${schema} holds no table ${table}`);
  return Number(rows);
}

/** The rows of `table` and of its snapshot in `schema` that are not in the other, each as
 *  `live <row>` or `snapshot <row>` over the table's stored columns; none when the two are equal. */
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

/** `text` as a SQL string literal. */
function quoted(text: string): string {
  return `'${text.replaceAll("'", "''")}'`;
}

/** Drops the snapshot schemas `schemas` of this worker's database. */
export async function dropSnapshots(schemas: readonly string[]): Promise<void> {
  if (schemas.length === 0) return;
  await sql(`DROP SCHEMA IF EXISTS ${schemas.map(snapshotSchema).join(", ")} CASCADE`);
}

/** A writer beside the restore: a psql session of its own, named `applicationName` on the server,
 *  not `harnessApplicationName`, so the restore's start does not end its backend (`exclusiveBlock`,
 *  e2e/reset.ts). `run` sends statements on it, and a transaction it begins stays open across calls
 *  until a later `run` ends it; `pid` is its backend's. e2e/block-state.e2e.ts's two writer rows
 *  stand it up, as e2e/reset.e2e.ts stands a backend up beside the reset. */
export async function interleavedWriter(applicationName: string): Promise<{
  readonly pid: string;
  readonly run: (...statements: string[]) => Promise<string>;
  readonly close: () => void;
}> {
  const session = ownSession(applicationName);
  try {
    return { ...session, pid: await session.run("SELECT pg_backend_pid()") };
  } catch (error) {
    session.close();
    throw error;
  }
}

/** The `pg_dump`, `pg_restore` and `psql` of the stacks' Postgres: `DISPATCH_E2E_PG_BIN`'s, of the
 *  same version as the servers, or undefined where the run names none, which has no binaries of
 *  the servers' version on this side and seeds each block in each worker instead. */
export function pgClientDirectory(env: NodeJS.ProcessEnv = process.env): string | undefined {
  const bin = env[pgBinVariable] ?? "";
  return bin !== "" && existsSync(join(bin, "pg_restore")) ? bin : undefined;
}

/** Writes the snapshot schema `schema` of the database `url` names to `file`, its tables and their
 *  rows, uncompressed: compressed, a whole dump took 2.6 s rather than 0.66 s. */
export async function dumpSnapshot(
  bin: string,
  url: string,
  schema: string,
  file: string
): Promise<void> {
  await execFileAsync(join(bin, "pg_dump"), [
    "--format=custom",
    "--compress=0",
    `--schema=${snapshotSchema(schema)}`,
    `--file=${file}`,
    url,
  ]);
}

/** Loads a snapshot schema `dumpSnapshot` wrote to `file` into the database `url` names, replacing
 *  one of that name: another stack's copy of a block's state, which that stack's workers restore
 *  from as from a snapshot of their own. */
export async function loadSnapshot(
  bin: string,
  url: string,
  schema: string,
  file: string
): Promise<void> {
  await sqlAt(url, [`DROP SCHEMA IF EXISTS ${snapshotSchema(schema)} CASCADE`]);
  await execFileAsync(join(bin, "pg_restore"), ["--no-owner", `--dbname=${url}`, file]);
}
