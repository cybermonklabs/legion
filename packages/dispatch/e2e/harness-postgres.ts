import { type ChildProcess, execFile } from "node:child_process";
import { once } from "node:events";
import { chmodSync, closeSync, existsSync, mkdirSync, openSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { goOutput } from "@legion/test-fixtures/go-command";

import { buildStallLibrary, diskStallDir, stallEnvironment } from "./disk-stall";
import { Interrupted } from "./local-instance-support";
import { spawnPsqlAt, sqlAt } from "./psql";

const execFileAsync = promisify(execFile);

export const pgImageVariable = "DISPATCH_E2E_PG_IMAGE";
export const pgBinVariable = "DISPATCH_E2E_PG_BIN";
export const pgConnectionsVariable = "DISPATCH_E2E_PG_CONNECTIONS";
export const pgDiagnosticsVariable = "DISPATCH_E2E_PG_DIAG";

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
  "shared_buffers=1GB",
  "jit=off",
  "max_parallel_workers_per_gather=0",
  "wal_level=minimal",
  "max_wal_senders=0",
  "checkpoint_timeout=60min",
  "max_wal_size=4GB",
];
const diagnosticSettings = [
  "log_min_duration_statement=100",
  "log_lock_waits=on",
  "deadlock_timeout=50ms",
  "log_autovacuum_min_duration=0",
  "log_checkpoints=on",
  "track_io_timing=on",
  "log_timezone=UTC",
];
function diagnosticsDir(env: NodeJS.ProcessEnv): string | undefined {
  const dir = (env[pgDiagnosticsVariable] ?? "").trim();
  return dir === "" ? undefined : resolve(dir);
}
async function serverSettings(env: NodeJS.ProcessEnv): Promise<string[]> {
  maxConnections ??= readMaxConnections(env);
  const diagnosed = diagnosticsDir(env) === undefined ? [] : diagnosticSettings;
  return [`max_connections=${await maxConnections}`, ...settings, ...diagnosed];
}
const activityColumns = [
  "at",
  "pid",
  "backend_type",
  "application_name",
  "state",
  "wait_event_type",
  "wait_event",
  "backend_xid",
  "backend_xmin",
  "xact_start",
  "query_start",
  "blocked_by",
  "query",
];
const activitySample = `select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
  pid, backend_type, application_name, state, wait_event_type, wait_event, backend_xid, backend_xmin,
  to_char(xact_start at time zone 'UTC', 'HH24:MI:SS.US'),
  to_char(query_start at time zone 'UTC', 'HH24:MI:SS.US'),
  case when wait_event_type = 'Lock' then pg_blocking_pids(pid)::text end,
  case when pid = pg_backend_pid() then 'sampler'
    else left(regexp_replace(query, '\\s+', ' ', 'g'), 200) end
from pg_stat_activity
where pid = pg_backend_pid()
  or (state is distinct from 'idle' and wait_event_type is distinct from 'Activity')
order by pid
\\watch 0.02
`;
const samplerApplicationName = "dispatch-e2e-pg-activity";

function sampleActivity(
  url: string,
  script: string,
  file: string,
  log: string
): () => Promise<void> {
  writeFileSync(file, `${activityColumns.join("\t")}\n`);
  const output = openSync(file, "a");
  const errors = openSync(log, "a");
  let child: ChildProcess;
  try {
    child = spawnPsqlAt(
      url,
      ["-X", "-q", "-A", "-t", "-F", "\t", "-f", script],
      samplerApplicationName,
      output,
      errors
    );
  } finally {
    closeSync(output);
    closeSync(errors);
  }
  const exited = once(child, "exit");
  exited.catch(() => {});
  return async () => {
    if (child.exitCode === null && child.signalCode === null) child.kill("SIGINT");
    await exited;
  };
}
const readyMs = 120_000;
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
    if (signal?.aborted === true) throw new Interrupted();
    throw error;
  }
}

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

async function startCluster(
  bin: string,
  data: string,
  dir: string,
  log: string,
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
      ["-D", data, "-l", log, "-o", options.join(" "), "-w", "start"],
      { env: server }
    );
  } catch (error) {
    await execFileAsync(join(bin, "pg_ctl"), ["-D", data, "-m", "immediate", "-w", "stop"]).catch(
      () => {}
    );
    throw new Error(
      `The Dispatch e2e harness cannot start: ${what} did not start ` +
        `(${log}): ${error instanceof Error ? error.message : String(error)}`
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
  const server: NodeJS.ProcessEnv =
    stall === undefined ? process.env : { ...process.env, ...stall.environment };
  let diagnosis: { readonly dir: string; readonly script: string } | undefined;
  const diagnostics = diagnosticsDir(env);
  if (diagnostics !== undefined) {
    mkdirSync(diagnostics, { recursive: true });
    diagnosis = { dir: diagnostics, script: join(diagnostics, "pg-activity.sql") };
    writeFileSync(diagnosis.script, activitySample);
  }
  let template: Promise<string> | undefined;
  const makeTemplate = async (signal?: AbortSignal): Promise<string> => {
    const templateDir = join(dir, "template");
    const data = join(templateDir, "pgdata");
    mkdirSync(templateDir, { recursive: true });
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
      join(templateDir, "postgres.log"),
      "the stacks' Postgres template",
      env,
      server
    );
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
        await execFileAsync("cp", ["-a", await template, data]);
        const what = `stack ${index}'s Postgres`;
        const log =
          diagnosis === undefined
            ? join(stackDir, "postgres.log")
            : join(diagnosis.dir, `postgres-${index}.log`);
        await startCluster(bin, data, stackDir, log, what, env, server);
        const stopServer = async (): Promise<void> => {
          await execFileAsync(join(bin, "pg_ctl"), ["-D", data, "-m", "immediate", "-w", "stop"]);
        };
        const url = socketUrl("postgres", databaseName, stackDir);
        try {
          await ready(url, what, signal);
        } catch (error) {
          await stopServer().catch(() => {});
          throw error;
        }
        const stopSampler =
          diagnosis === undefined
            ? undefined
            : sampleActivity(
                url,
                diagnosis.script,
                join(diagnosis.dir, `pg-activity-${index}.tsv`),
                join(diagnosis.dir, `pg-activity-${index}.log`)
              );
        const stop = async (): Promise<void> => {
          await stopSampler?.();
          await stopServer();
        };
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
        const remove = async (): Promise<void> => {
          await execFileAsync("docker", ["rm", "--force", "--volumes", container]).catch(() => {});
        };
        try {
          await execFileAsync("docker", [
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
          await sqlAt(url, ["create extension if not exists vector"], signal);
        } catch (error) {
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

export function stackPostgres(options: {
  readonly dir: string;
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
  if (diagnosticsDir(env) !== undefined && bin === "") {
    throw new Error(
      `${pgDiagnosticsVariable} keeps each stack's Postgres log and activity samples in the ` +
        `directory it names, which only a server started from ${pgBinVariable} writes there: ` +
        `name a Postgres installation's directory in ${pgBinVariable}, and unset ` +
        `${pgImageVariable}.`
    );
  }
  const stall = stallOf(env);
  if (image !== "") return imageProvider(image, options.dir, options.run, env, stall);
  if (bin !== "") return binariesProvider(options.dir, bin, env, stall);
  return undefined;
}
