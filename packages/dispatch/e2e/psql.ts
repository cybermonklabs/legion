import { type ChildProcessWithoutNullStreams, execFile, spawn } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { createReadStream } from "node:fs";
import { mkdtemp, rm, stat } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import type { Readable } from "node:stream";
import { promisify } from "node:util";

import { stackValue } from "./harness-ports";
import { DatabaseUrlRefused, splitDatabaseUrl, withDatabase } from "./pg-url";

const execFileAsync = promisify(execFile);

export const harnessApplicationName = "dispatch-e2e-harness";

function psqlCommand(
  url: string,
  rest: readonly string[],
  applicationName: string = harnessApplicationName
): { args: string[]; env: NodeJS.ProcessEnv } {
  const split = splitDatabaseUrl(url);
  const env: NodeJS.ProcessEnv = Object.fromEntries(
    Object.entries(process.env).filter(([name]) => name !== "PGHOSTADDR")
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

function databaseUrl(): string {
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

function forwardMessages(stream: Readable, muted: () => boolean): void {
  let partial = "";
  stream.on("data", (chunk: string) => {
    const lines = `${partial}${chunk}`.split("\n");
    partial = lines.pop() ?? "";
    for (const line of lines) {
      if (!muted() && messageLine.test(line)) process.stderr.write(`${line}\n`);
    }
  });
}

type Session = {
  child: ChildProcessWithoutNullStreams;
  out: MarkedStream;
  errors: MarkedStream;
  rollingBack: boolean;
};

let session: Session | null = null;
process.once("exit", () => session?.child.kill());

function startSession(url: string): Session {
  const command = psqlCommand(url, ["-X", "-v", "VERBOSITY=verbose", "-tA"]);
  const child = spawn("psql", command.args, { env: command.env });
  const started: Session = {
    child,
    out: markedStream(child.stdout),
    errors: markedStream(child.stderr),
    rollingBack: false,
  };
  forwardMessages(child.stderr, () => started.rollingBack);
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
  if (busy) return sqlAt(databaseUrl(), statements);
  busy = true;
  try {
    session ??= startSession(databaseUrl());
    return await runStatements(session, statements);
  } finally {
    busy = false;
  }
}

export interface PsqlConnection {
  query(...statements: string[]): Promise<string>;
  close(): void;
}

export function openPsql(url: string): PsqlConnection {
  const open = startSession(url);
  return {
    query: (...statements: string[]) => runStatements(open, statements),
    close: () => {
      open.child.kill();
    },
  };
}

export async function sqlAt(
  url: string,
  statements: readonly string[],
  signal?: AbortSignal
): Promise<string> {
  const command = psqlCommand(url, [
    "-X",
    "-v",
    "ON_ERROR_STOP=1",
    "-v",
    "VERBOSITY=verbose",
    "-tA",
    ...statements.flatMap((statement) => ["-c", statement]),
  ]);
  const { stdout } = await execFileAsync("psql", command.args, { env: command.env, signal });
  return stdout.trim();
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

async function fixtureDumpState(file: string) {
  const full = createHash("sha256");
  const data = createHash("sha256");
  let inCopy = false;
  let tables = 0;
  let sequences = 0;
  let rows = 0;
  for await (const line of createInterface({ input: createReadStream(file), crlfDelay: Infinity })) {
    full.update(line + "\n");
    if (!inCopy && line.startsWith("COPY ") && line.endsWith(" FROM stdin;")) {
      inCopy = true;
      tables += 1;
    } else if (inCopy && line !== "\\.") {
      rows += 1;
    } else if (line.startsWith("SELECT pg_catalog.setval(")) {
      sequences += 1;
      data.update(line + "\n");
    }
    if (inCopy) data.update(line + "\n");
    if (line === "\\.") inCopy = false;
  }
  if (inCopy || tables < 2 || sequences === 0 || rows < 235) {
    throw new Error("fixture dump did not enumerate its tables, sequences and corpus rows");
  }
  return { full: full.digest("hex"), data: data.digest("hex"), tables, sequences, rows };
}

export async function referencePreviewSnapshotProof(answerIds: readonly string[]): Promise<unknown> {
  const bin = process.env.DISPATCH_E2E_PG_BIN;
  if (!bin || process.env.PLAYWRIGHT_BASE_URL) {
    throw new Error("reference preview snapshot proof requires the private native PostgreSQL stack");
  }
  if (answerIds.length !== 235 || new Set(answerIds).size !== 235 ||
      answerIds.some((id) => !/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/.test(id))) {
    throw new Error("reference preview snapshot proof requires all 235 distinct answer IDs");
  }
  const sourceUrl = databaseUrl();
  const name = `reference_preview_${randomUUID().replaceAll("-", "")}`;
  const targetUrl = withDatabase(sourceUrl, name);
  const scratch = await mkdtemp(join(tmpdir(), "reference-preview-proof-"));
  const originalPath = join(scratch, "original.sql");
  const restoredPath = join(scratch, "restored.sql");
  const faultPath = join(scratch, "fault.sql");
  const ids = answerIds.map((id) => `'${id}'::uuid`).join(",");
  const projection = `select count(*) from public.person_answers
    where login = 'alice' and ask_id in (${ids}) and event_id is not null`;
  const dump = async (url: string, path: string): Promise<void> => {
    const command = psqlCommand(url, []);
    await execFileAsync(join(bin, "pg_dump"), [
      "--format=plain", "--restrict-key=DispatchReferencePreviewFixtureProof",
      `--file=${path}`, ...command.args,
    ], { env: command.env });
  };
  let created = false;
  try {
    const projected = Number(await sqlAt(sourceUrl, [projection]));
    if (projected !== answerIds.length) throw new Error(`expected 235 projected answers, saw ${projected}`);
    await dump(sourceUrl, originalPath);
    await sqlAt(sourceUrl, [`create database ${name} template template0`]);
    created = true;
    const command = psqlCommand(targetUrl, [
      "-X", "--set=ON_ERROR_STOP=1", "--single-transaction", `--file=${originalPath}`,
    ]);
    const started = performance.now();
    await execFileAsync(join(bin, "psql"), command.args, { env: command.env });
    const restoreMs = performance.now() - started;
    await dump(targetUrl, restoredPath);
    const removed = await sqlAt(targetUrl, [
      `with gone as (
         delete from public.person_answers
         where login = 'alice' and ask_id = '${answerIds[0]}'::uuid and event_id is not null
         returning ask_id
       ) select ask_id from gone`,
    ]);
    if (removed !== answerIds[0]) throw new Error("fixture fault did not delete the selected projected answer");
    await dump(targetUrl, faultPath);
    const original = await fixtureDumpState(originalPath);
    const restored = await fixtureDumpState(restoredPath);
    const fault = await fixtureDumpState(faultPath);
    if (restored.data === fault.data || restored.rows !== fault.rows + 1) {
      throw new Error("fixture proof missed a deleted projected answer");
    }
    return {
      projected,
      faultProjectionCount: Number(await sqlAt(targetUrl, [projection])),
      sameDump: original.full === restored.full,
      sameData: original.data === restored.data,
      changedData: restored.data !== fault.data,
      copiedTables: original.tables,
      copiedSequences: original.sequences,
      copiedRows: original.rows,
      restoreMs,
      originalBytes: (await stat(originalPath)).size,
      restoredBytes: (await stat(restoredPath)).size,
      faultBytes: (await stat(faultPath)).size,
    };
  } finally {
    try {
      if (created) await dropDatabase(sourceUrl, name);
    } finally {
      await rm(scratch, { recursive: true, force: true });
    }
  }
}
