// Every psql the e2e harness runs goes through here. Of e2e/ it imports only
// e2e/harness-ports.ts, which reads the environment and opens nothing, and e2e/pg-url.ts, which
// imports nothing, so a module can import it statically without evaluating e2e/api.ts, whose
// module scope reads PLAYWRIGHT_BASE_URL.
import { type ChildProcessWithoutNullStreams, execFile, spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import type { Readable } from "node:stream";
import { promisify } from "node:util";

import { stackValue } from "./harness-ports";
import { splitDatabaseUrl } from "./pg-url";

const execFileAsync = promisify(execFile);

/** The name every psql of the harness gives PostgreSQL (`application_name`, through libpq's
 *  `PGAPPNAME`), so a backend a harness psql opened is known on the server by it. The reset ends
 *  every other backend of its database under this name before it locks a table; the comment above
 *  `resetDatabaseOnce` (e2e/reset.ts) says why. */
export const harnessApplicationName = "dispatch-e2e-harness";

/** The arguments and environment of a psql against `url`: the URL without its password first,
 *  then `rest`, and the password, when the URL holds one, in `PGPASSWORD` of that psql's
 *  environment alone. A process's arguments are in the process list for any user of the machine
 *  to read, and its environment is not. A URL with no password is passed whole, and psql keeps
 *  the caller's own `PGPASSWORD`. A URL `splitDatabaseUrl` refuses throws, starting nothing.
 *
 *  The environment is the caller's, read at each start as `databaseUrl` is, less PGHOSTADDR.
 *  psql is libpq, which also reads PGHOSTADDR — an address that replaces the URL's host for the
 *  connection and that pgx does not read (it is not in pgconn's environment list). With it set in
 *  a shell, every psql here would empty a server the Dispatch server's own loopback check never
 *  saw, so it is dropped before psql runs. PGHOST and PGSERVICE stay, since pgx and libpq read
 *  both; a service entry's `hostaddr` is the one key they part on, and pgx sends it to Postgres
 *  as a setting, which refuses the connection, so the harness server never boots on such an
 *  entry.
 *
 *  The psql names itself `applicationName` (`PGAPPNAME`), which the server shows as the backend's
 *  `application_name`: `harnessApplicationName` for every psql of the harness, and the caller's
 *  own name for a psql `spawnPsql` starts under another. */
function psqlCommand(
  url: string,
  rest: readonly string[],
  applicationName: string = harnessApplicationName
): { args: string[]; env: NodeJS.ProcessEnv } {
  const split = splitDatabaseUrl(url);
  const env: NodeJS.ProcessEnv = Object.fromEntries(
    Object.entries(process.env).filter(([name]) => name !== "PGHOSTADDR")
  );
  if (split.password !== undefined) env.PGPASSWORD = split.password;
  env.PGAPPNAME = applicationName;
  return { args: [split.url, ...rest], env };
}

/** The database this run's SQL writes to: a deployed server's own `PLAYWRIGHT_DATABASE_URL`, else
 *  the `DATABASE_URL` of this process's stack, which is the one the caller supplied for a run of
 *  one stack (`e2e/harness-ports.ts`). A leftover deployed URL must not override a local
 *  harness's DATABASE_URL, and nothing falls back to libpq's default database, because
 *  `resetDatabase` empties whatever this names. It is read when the session connects rather than
 *  at import, so a module that only imports `sql` never refuses before the harness has set it.
 *  A block's seeded state is restored in it (`blockStates`, e2e/reset.ts). */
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

/** What psql prints when a statement is done: `\echo` on stdout and `\warn` (psql 13 and later)
 *  on stderr. The two pipes are read independently, so each needs its own end mark — everything
 *  stderr carried before it belongs to that statement, and nothing after it does. The UUID keeps
 *  a statement's own output from ever reading as a mark. psql's verdict on the statement follows
 *  the first mark on stdout, under a mark of its own (`${mark}-verdict`), so the statement's own
 *  output is what ends at the first one. */
const sentinel = `--psql-sentinel-${randomUUID()}`;
let sentinelCount = 0;

/** The psql variable a statement's own `:ERROR` is captured in before the terminator `send`
 *  appends can overwrite it. */
const verdictVariable = "e2e_verdict";

/** One of the child's pipes, read in the pieces the sentinels cut it into. One statement runs at
 *  a time, so at most one read waits. */
type MarkedStream = {
  /** Everything the stream carried before `mark`'s line, with the line consumed. */
  readTo: (mark: string) => Promise<string>;
  /** Fails the waiting read, and every later one: the child that would print the mark is gone. */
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
        // One statement runs at a time, so a second read means the caller broke that: the first
        // promise would be neither settled nor failed, and its call would wait for a mark
        // nothing reads any more.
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

/** A line psql prints for a message the server sent while a statement ran rather than for its
 *  result: a warning or a notice. The reset raises the lines a reader of a row that hangs in it
 *  needs at WARNING, and its per-phase lines at LOG, which the server keeps in its own log and does
 *  not send at the default `client_min_messages` (e2e/reset.ts). With `VERBOSITY=verbose` it reads
 *  `WARNING:  01000: …` or `NOTICE:  00000: …`; the `CONTEXT:` and `LOCATION:` lines psql prints
 *  under it are not copied. Neither is a failure: `send` judges a statement by psql's own `:ERROR`,
 *  which neither sets. */
const messageLine = /^(?:WARNING|NOTICE): /;

/** Copies each message line psql writes on `stream` to this process's stderr the moment its line
 *  is whole, beside `markedStream`'s own reading of the same stream, which still hands the line to
 *  the statement's caller, unless `muted` answers true when the line is whole; and gives the line
 *  to `heard()`'s listener, the one the running call passed (`sqlHeard`), if any. psql prints a
 *  message as it arrives, so a statement that never ends - a reset its row gave up on (the comment
 *  above `resetDatabaseOnce`, e2e/reset.ts) - has said all it said by then, and a Playwright
 *  worker's stderr is the failed row's own output. */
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
      if (muted() || !messageLine.test(line)) continue;
      process.stderr.write(`${line}\n`);
      heard()?.(line);
    }
  });
}

type Session = {
  child: ChildProcessWithoutNullStreams;
  out: MarkedStream;
  errors: MarkedStream;
  /** True while the session runs its own ROLLBACK after a failed statement (`runStatements`),
   *  whose warning is no caller's. */
  rollingBack: boolean;
  /** The running call's listener for each message line (`sqlHeard`). */
  heard?: (line: string) => void;
};

/** The one psql of this process, started by the first `sql` call. A process per call cost a spawn,
 *  a connection and a teardown — about 400 ms of `resetDatabase`'s 441 — for statements that take
 *  single-digit milliseconds on an open connection. */
let session: Session | null = null;
// Kills the current psql as this process exits. It is one handler for the process, not one per
// start: `resetSession` makes the next call start psql again, and a handler per start would pile
// up over a file's reruns.
process.once("exit", () => session?.child.kill());

function startSession(applicationName: string = harnessApplicationName): Session {
  // No ON_ERROR_STOP: it makes psql exit on the first error, which would take the connection with
  // it. A failing statement is recognised by psql's own verdict on it (`send`) instead, and the
  // session stays open for the next caller.
  const command = psqlCommand(
    databaseUrl(),
    ["-X", "-v", "VERBOSITY=verbose", "-tA"],
    applicationName
  );
  const child = spawn("psql", command.args, { env: command.env });
  const started: Session = {
    child,
    out: markedStream(child.stdout),
    errors: markedStream(child.stderr),
    rollingBack: false,
  };
  // After `markedStream`, which sets the pipe's encoding, so this reader is handed text as well.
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
  // EPIPE on a child that has already gone is an exit this has handled, not an unhandled error.
  child.stdin.on("error", () => {});
  // The pipes are net sockets, and an `error` on one with no listener is an uncaught exception
  // that would take the Playwright worker with it; here it is the same loss of the session the
  // child's own `error` is.
  child.stdout.on("error", lose);
  child.stderr.on("error", lose);
  // A Playwright worker ends when its event loop empties, and a piped child holds the loop open
  // through its own handle and its three pipes. Unref'ed, none of them keeps a finished worker
  // alive; psql then reads EOF on the stdin this process leaves behind and exits by itself, and
  // the exit handler beside `session` kills it at once rather than on the next read.
  child.unref();
  for (const pipe of [child.stdin, child.stdout, child.stderr]) {
    // The pipes are net sockets, whose stream types do not say so.
    if ("unref" in pipe && typeof pipe.unref === "function") pipe.unref();
  }
  return started;
}

/** A psql of its own on this run's database, reading statements from its stdin, named
 *  `applicationName` on the server (`harnessApplicationName` unless the caller names another).
 *  For a row that stands a session of its own beside this process's: e2e/reset.e2e.ts starts one as
 *  the reset its row gave up on, and another that is no harness psql at all. */
export function spawnPsql(
  applicationName: string = harnessApplicationName
): ChildProcessWithoutNullStreams {
  const command = psqlCommand(databaseUrl(), ["-X", "-tA"], applicationName);
  return spawn("psql", command.args, { env: command.env });
}

/** Ends this process's psql, so the next `sql` call starts another and resolves its database
 *  again: a bun test file that points `sql` at a database of its own, before it drops it and
 *  before a case that needs no psql to have been started. A Playwright worker never calls it;
 *  its psql ends with the worker. */
export function resetSession(): void {
  session?.child.kill();
  session = null;
}

/** Runs one statement and returns what each stream carried for it, and psql's verdict on it. The
 *  trailing `;` on its own line terminates a statement the caller left unterminated without
 *  swallowing a last-line comment; a statement that already ends in one leaves an empty query,
 *  which runs as a query of no statements and whose success sets `:ERROR` false. So the verdict
 *  is taken twice: `ERROR` is cleared before the statement, captured right after the text the
 *  caller sent — which is that text's own verdict when it terminated itself, and the cleared
 *  false when it left its last query for the terminator — and read again after the terminator,
 *  which is that pending query's verdict. The statement failed when either says so. psql keeps
 *  one verdict, so a caller that sends several queries in one string is judged by the last. */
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

async function runStatements(
  open: Session,
  statements: readonly string[],
  heard?: (line: string) => void
): Promise<string> {
  open.heard = heard;
  try {
    return await runEach(open, statements);
  } finally {
    open.heard = undefined;
  }
}

async function runEach(open: Session, statements: readonly string[]): Promise<string> {
  const output: string[] = [];
  for (const statement of statements) {
    const { out, errors, failed } = await send(open, statement);
    if (failed) {
      // What ON_ERROR_STOP used to do: nothing after the failing statement runs. The transaction
      // the failure aborted is rolled back here, so the next caller starts on a usable session;
      // whatever that ROLLBACK itself says is this call's business no longer, and it reaches no
      // one's stderr: outside a transaction the server answers it with WARNING 25P01, "there is no
      // transaction in progress". Each line of it is whole before `send` returns, since psql
      // prints it before the mark `send` waits for.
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

/** Whether a call holds the session's connection. */
let busy = false;

/** Runs each statement, in order on one connection, against this run's database and returns the
 *  trimmed output. It stops at the first statement psql reports an error for and rejects with that
 *  error's own text, SQLSTATE and location included (`VERBOSITY=verbose`). A statement psql
 *  answers with a NOTICE or a WARNING is not one that failed, though it writes to the same pipe:
 *  the verdict is psql's own `:ERROR` (`send`), which neither sets.
 *
 *  A call that arrives while another holds the session runs as a psql of its own, which is what
 *  every call was before. One caller's statements can then never interleave with another's, and
 *  two calls still reach the database at once: e2e/keyed-writes.e2e.ts holds a row locked in one
 *  call and watches pg_stat_activity for it in another, which one connection cannot do. A failure
 *  on that path is `execFile`'s own `Command failed: psql …` with psql's text under it, rather
 *  than psql's text alone: the two paths spell a failure differently. */
export async function sql(...statements: string[]): Promise<string> {
  return sqlHeard(undefined, ...statements);
}

/** `sql`, giving `heard` each WARNING or NOTICE line the statements raise as psql prints it, beside
 *  its copy to stderr: the restore of a block's state passes one to learn which table it waits for
 *  (`restoreBlock`, e2e/reset.ts). On the path of a call that arrives while another holds the
 *  session, `heard` is given each such line once the psql of its own has ended. */
export async function sqlHeard(
  heard: ((line: string) => void) | undefined,
  ...statements: string[]
): Promise<string> {
  if (busy) {
    const answer = await sqlAtHeard(databaseUrl(), statements);
    if (heard !== undefined) {
      for (const line of answer.stderr.split("\n")) if (messageLine.test(line)) heard(line);
    }
    return answer.stdout;
  }
  if (session === null) session = startSession();
  busy = true;
  try {
    return await runStatements(session, statements, heard);
  } finally {
    busy = false;
  }
}

/** A psql session of its own on this run's database, named `applicationName` on the server, which
 *  runs each call's statements in order as `sql` does and stays open between calls, so a
 *  transaction it begins stays open until a later call ends it. For a row that stands a writer
 *  beside the harness's own session (`interleavedWriter`, e2e/harness-postgres.ts). `close` ends
 *  its psql, and with it any transaction it holds. */
export function ownSession(applicationName: string): {
  run: (...statements: string[]) => Promise<string>;
  close: () => void;
} {
  const open = startSession(applicationName);
  return {
    close: () => open.child.kill(),
    run: (...statements) => runStatements(open, statements),
  };
}

/** `sql` against the database `url` names rather than this run's, as a psql of its own: `bun run
 *  dispatch:local` reads and creates its database through the server's `postgres` database with
 *  it, passing its stop `signal`, which kills that psql. psql reads no `~/.psqlrc` (`-X`), stops
 *  at the first error with its SQLSTATE and location, and prints a query's values bare (`-tA`), so
 *  a one-value query returns that value. */
export async function sqlAt(
  url: string,
  statements: readonly string[],
  signal?: AbortSignal
): Promise<string> {
  return (await sqlAtHeard(url, statements, signal)).stdout;
}

/** `sqlAt`, answering what psql printed on each stream. */
async function sqlAtHeard(
  url: string,
  statements: readonly string[],
  signal?: AbortSignal
): Promise<{ stdout: string; stderr: string }> {
  const command = psqlCommand(url, [
    "-X",
    "-v",
    "ON_ERROR_STOP=1",
    "-v",
    "VERBOSITY=verbose",
    "-tA",
    ...statements.flatMap((statement) => ["-c", statement]),
  ]);
  const { stdout, stderr } = await execFileAsync("psql", command.args, {
    env: command.env,
    signal,
  });
  return { stderr, stdout: stdout.trim() };
}

/** Drops the database `name`, one a test made on `server` with `create database`, where the login
 *  `server` names may not be a superuser, as CI's is not. It has no FORCE: `drop database ... with
 *  (force)` first checks that the caller may signal every process on the database, and an
 *  autovacuum worker has no role, so a login without superuser or `pg_signal_backend` is refused
 *  while one is attached. A plain drop ends an autovacuum worker itself, with no such check, and
 *  waits up to 5 s for any other session to leave. So the login's own sessions on the database,
 *  which any login may end, are ended first: a psql the test just killed that has not left the
 *  server yet, or one it left open, cannot keep the database. The two statements are two `-c`
 *  arguments of `sqlAt`'s psql, each a request of its own: `drop database` cannot run inside the
 *  transaction block one request holding both would be. `name` is written into both as it is, so
 *  a name that is not a lowercase unquoted identifier, which every name the harness generates is,
 *  is refused rather than quoted. */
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
