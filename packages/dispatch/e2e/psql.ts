import { type ChildProcessWithoutNullStreams, execFile, spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import type { Readable } from "node:stream";
import { promisify } from "node:util";

import { stackValue } from "./harness-ports";
import { DatabaseUrlRefused, splitDatabaseUrl } from "./pg-url";

const execFileAsync = promisify(execFile);

export const harnessApplicationName = "dispatch-e2e-harness";

function psqlCommand(
  url: string,
  rest: readonly string[],
  applicationName: string = harnessApplicationName,
  inheritedEnv: NodeJS.ProcessEnv = process.env
): { args: string[]; env: NodeJS.ProcessEnv } {
  const split = splitDatabaseUrl(url);
  const env: NodeJS.ProcessEnv = Object.fromEntries(
    Object.entries(inheritedEnv).filter(([name]) => name !== "PGHOSTADDR")
  );
  if (split.password !== undefined) {
    if (env.PGSERVICE !== undefined) {
      throw new DatabaseUrlRefused(
        "refused a Postgres URL: a URL password and PGSERVICE cannot be used together (the URL is not printed)"
      );
    }
    env.PGPASSWORD = split.password;
  }
  env.PGAPPNAME = applicationName;
  return { args: [split.url, ...rest], env };
}

export function databaseUrl(): string {
  const deployed = process.env.PLAYWRIGHT_BASE_URL
    ? process.env.PLAYWRIGHT_DATABASE_URL
    : undefined;
  const url = deployed ?? stackValue(process.env, "DATABASE_URL");
  if (url === undefined || url.trim() === "") {
    throw new Error(
      "PLAYWRIGHT_DATABASE_URL or DATABASE_URL must name the database for this e2e run"
    );
  }
  return url;
}

const sentinel = `--psql-sentinel-${randomUUID()}`;
let sentinelCount = 0;

const verdictVariable = "e2e_verdict";

type MarkedStream = {
  readTo: (mark: string) => Promise<string>;
  fail: (error: Error) => void;
};

function markedStream(stream: Readable): MarkedStream {
  let buffered = "";
  let waiting: {
    mark: string;
    settled: (text: string) => void;
    failed: (e: Error) => void;
  } | null = null;
  let lost: Error | null = null;

  function deliver(): void {
    if (waiting === null) return;
    if (lost !== null) {
      const { failed } = waiting;
      waiting = null;
      failed(lost);
      return;
    }
    const line = `${waiting.mark}\n`;
    const at = buffered.indexOf(line);
    if (at < 0) return;
    const text = buffered.slice(0, at);
    buffered = buffered.slice(at + line.length);
    const { settled } = waiting;
    waiting = null;
    settled(text);
  }

  stream.setEncoding("utf8");
  stream.on("data", (chunk: string) => {
    buffered += chunk;
    deliver();
  });

  return {
    readTo: (mark) =>
      new Promise<string>((settled, failed) => {
        if (waiting !== null) {
          throw new Error(`a read of ${waiting.mark} is already waiting, so ${mark} cannot be`);
        }
        waiting = { mark, settled, failed };
        deliver();
      }),
    fail: (error) => {
      lost = error;
      deliver();
    },
  };
}

const messageLine = /^(?:WARNING|NOTICE): /;

function forwardMessages(
  stream: Readable,
  muted: () => boolean,
  heard: () => ((line: string) => void) | undefined
): void {
  let partial = "";
  stream.on("data", (chunk: string) => {
    const lines = `${partial}${chunk}`.split("\n");
    partial = lines.pop() ?? "";
    for (const line of lines) {
      if (!muted() && messageLine.test(line)) {
        process.stderr.write(`${line}\n`);
        heard()?.(line);
      }
    }
  });
}

type Session = {
  child: ChildProcessWithoutNullStreams;
  out: MarkedStream;
  errors: MarkedStream;
  rollingBack: boolean;
  heard?: (line: string) => void;
};

let session: Session | null = null;
process.once("exit", () => session?.child.kill());

function startSession(url: string, applicationName = harnessApplicationName): Session {
  const command = psqlCommand(url, ["-X", "-v", "VERBOSITY=verbose", "-tA"], applicationName);
  const child = spawn("psql", command.args, { env: command.env });
  const started: Session = {
    child,
    out: markedStream(child.stdout),
    errors: markedStream(child.stderr),
    rollingBack: false,
  };
  forwardMessages(
    child.stderr,
    () => started.rollingBack,
    () => started.heard
  );
  const lose = (error: Error): void => {
    if (session === started) session = null;
    started.out.fail(error);
    started.errors.fail(error);
  };
  child.on("error", lose);
  child.on("exit", (code, signal) =>
    lose(new Error(`psql exited (code ${code}, signal ${signal})`))
  );
  child.stdin.on("error", () => {});
  child.stdout.on("error", lose);
  child.stderr.on("error", lose);
  child.unref();
  for (const pipe of [child.stdin, child.stdout, child.stderr]) {
    if ("unref" in pipe && typeof pipe.unref === "function") pipe.unref();
  }
  return started;
}

export function spawnPsql(
  applicationName: string = harnessApplicationName
): ChildProcessWithoutNullStreams {
  const command = psqlCommand(databaseUrl(), ["-X", "-tA"], applicationName);
  return spawn("psql", command.args, { env: command.env });
}

async function send(
  open: Session,
  statement: string
): Promise<{ out: string; errors: string; failed: boolean }> {
  sentinelCount += 1;
  const mark = `${sentinel}-${sentinelCount}`;
  open.child.stdin.write(
    `\\set ERROR false\n${statement}\n\\set ${verdictVariable} :ERROR\n;\n` +
      `\\echo ${mark}\n\\echo :${verdictVariable} :ERROR\n\\echo ${mark}-verdict\n\\warn ${mark}\n`
  );
  const [out, errors] = await Promise.all([open.out.readTo(mark), open.errors.readTo(mark)]);
  const verdict = await open.out.readTo(`${mark}-verdict`);
  return { errors, failed: verdict.trim().split(/\s+/).includes("true"), out };
}

async function runStatements(open: Session, statements: readonly string[]): Promise<string> {
  const output: string[] = [];
  for (const statement of statements) {
    const { out, errors, failed } = await send(open, statement);
    if (failed) {
      open.rollingBack = true;
      try {
        await send(open, "ROLLBACK").catch(() => undefined);
      } finally {
        open.rollingBack = false;
      }
      throw new Error(errors.trim());
    }
    output.push(out);
  }
  return output.join("").trim();
}

let busy = false;

export async function sql(...statements: string[]): Promise<string> {
  return sqlHeard(undefined, ...statements);
}

export async function sqlHeard(
  heard: ((line: string) => void) | undefined,
  ...statements: string[]
): Promise<string> {
  if (busy) {
    const { stdout, stderr } = await sqlAtHeard(databaseUrl(), statements);
    if (heard !== undefined) {
      for (const line of stderr.split("\n")) if (messageLine.test(line)) heard(line);
    }
    return stdout;
  }
  session ??= startSession(databaseUrl());
  const open = session;
  open.heard = heard;
  busy = true;
  try {
    return await runStatements(open, statements);
  } finally {
    open.heard = undefined;
    busy = false;
  }
}

export interface PsqlConnection {
  query(...statements: string[]): Promise<string>;
  close(): void;
}

export function openPsql(url: string, applicationName?: string): PsqlConnection {
  const open = startSession(url, applicationName);
  return {
    query: (...statements: string[]) => runStatements(open, statements),
    close: () => {
      open.child.kill();
    },
  };
}

export function resetSession(): void {
  session?.child.kill();
  session = null;
}

export async function sqlAt(
  url: string,
  statements: readonly string[],
  signal?: AbortSignal,
  env?: NodeJS.ProcessEnv
): Promise<string> {
  return (await sqlAtHeard(url, statements, signal, env)).stdout;
}

async function sqlAtHeard(
  url: string,
  statements: readonly string[],
  signal?: AbortSignal,
  env?: NodeJS.ProcessEnv
): Promise<{ stdout: string; stderr: string }> {
  const command = psqlCommand(
    url,
    [
      "-X",
      "-v",
      "ON_ERROR_STOP=1",
      "-v",
      "VERBOSITY=verbose",
      "-tA",
      ...statements.flatMap((statement) => ["-c", statement]),
    ],
    harnessApplicationName,
    env
  );
  const { stdout, stderr } = await execFileAsync("psql", command.args, {
    env: command.env,
    signal,
  });
  return { stdout: stdout.trim(), stderr };
}

/** The database that a stack's own servers use. */
export const stackDatabaseName = "dispatch_e2e";

/** The migrated copy of it in the harness's template clusters. It takes no connection, since one would block a copy. */
export const migratedDatabaseName = "dispatch_e2e_migrated";

/** Makes a database for a server of a test's own, already migrated where the stack's Postgres can copy one. */
export async function createServerDatabase(server: string, name: string): Promise<void> {
  const migrated = await sqlAt(server, [
    `select datname from pg_database where datname = '${migratedDatabaseName}'`,
  ]);
  if (migrated === "") {
    console.error(
      `e2e/psql.ts: this Postgres holds no ${migratedDatabaseName}, so ${name} starts empty and its server migrates it`
    );
    await sqlAt(server, [`create database ${name}`]);
    return;
  }
  // Postgres keeps a database's settings outside it: a copy has none of those a migration made,
  // and the copy records that migration as applied.
  await sqlAt(server, [
    `create database ${name} template ${migratedDatabaseName}`,
    `do $$
    declare statement text;
    begin
      for statement in
        select format('alter %sdatabase %I set %s = %L',
          case when owner.rolname is null then '' else format('role %I in ', owner.rolname) end,
          '${name}', split_part(setting, '=', 1), substr(setting, strpos(setting, '=') + 1))
        from pg_db_role_setting
        join pg_database on pg_database.oid = setdatabase
        left join pg_roles owner on owner.oid = setrole,
        unnest(setconfig) setting
        where datname = '${stackDatabaseName}'
      loop
        execute statement;
      end loop;
    end
    $$`,
  ]);
}

export async function dropDatabase(server: string, name: string): Promise<void> {
  if (!/^[a-z_][a-z0-9_]*$/.test(name)) {
    throw new Error(
      "dropDatabase takes a lowercase unquoted identifier, as the harness generates; " +
        `it refuses ${JSON.stringify(name)}`
    );
  }
  await sqlAt(server, [
    "select pg_terminate_backend(pid) from pg_stat_activity " +
      `where datname = '${name}' and usename = current_user and pid <> pg_backend_pid()`,
    `drop database if exists ${name}`,
  ]);
}
