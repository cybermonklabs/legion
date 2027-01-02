import { execFile } from "node:child_process";
import { randomBytes } from "node:crypto";
import { once } from "node:events";
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeSync } from "node:fs";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { isAbsolute, join, resolve } from "node:path";
import { text } from "node:stream/consumers";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { type StackBus, stackBus } from "./harness-bus";
import { githubEventsRun, webhookSecretVariable } from "./harness-github-events";
import { type HarnessListener, harnessSigningKey } from "./harness-listeners";
import {
  pgBinVariable,
  pgImageVariable,
  type StackDatabase,
  stackPostgres,
} from "./harness-postgres";
import {
  harnessProcessCount,
  isDispatchProcess,
  servesThisTree,
  webDistOf,
} from "./harness-processes";
import {
  directoryKey,
  keptWithin,
  reaperStarted,
  reapIfAbandoned,
  replaceReaping,
  stopReaping,
} from "./harness-reaper";
import { harnessSignIn } from "./harness-signin";
import { type Harness, type HarnessProcessControl, startHarness } from "./harness-start";
import { Interrupted } from "./local-instance-support";
import {
  controlPortVariable,
  processLogVariable,
  type StartProcessOptions,
} from "./process-control";
import { sqlAt } from "./psql";
import { armsStopListener } from "./signal-ignores";
import { joinErrors, messageOf } from "./teardown-errors";

const named = "e2e/harness-pool.ts";
const execFileAsync = promisify(execFile);
const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));
const envoyDirectory = fileURLToPath(new URL("../../envoy", import.meta.url));
const migrateDatabase = fileURLToPath(new URL("./migrate-database.sh", import.meta.url));
const dropOlderUpkeep = join(envoyDirectory, "internal/dispatch/store/kepttriggers/drop.sql");

function templateMigration(env: NodeJS.ProcessEnv): ((url: string) => Promise<void>) | undefined {
  const server = (env.DISPATCH_E2E_SERVER_BIN ?? "").trim();
  if (server === "" || env.DISPATCH_E2E_IDENTITY === "iap") return undefined;
  if (harnessProcessCount === 2 && !servesThisTree("b")) return undefined;
  const settings = Object.fromEntries(
    Object.entries(env).filter(([name]) => !/^(DISPATCH|ENVOY|NATS)_/.test(name))
  );
  const rule = env.DISPATCH_PARENT_STATUS_RULE_PROJECTS;
  const exports = rule === undefined ? [] : [`DISPATCH_PARENT_STATUS_RULE_PROJECTS=${rule}`];
  return async (url) => {
    try {
      await execFileAsync(
        "bash",
        [migrateDatabase, resolve(dispatchPackage, server), webDistOf("a"), ...exports],
        {
          cwd: envoyDirectory,
          env: { ...settings, DATABASE_URL: url },
          maxBuffer: 64 * 1024 * 1024,
        }
      );
      await sqlAt(url, [readFileSync(dropOlderUpkeep, "utf8")]);
    } catch (error) {
      throw new Error(
        "The Dispatch e2e harness cannot start: the stacks' Postgres template did not take this " +
          `build's migrations (e2e/migrate-database.sh): ${error instanceof Error ? error.message : String(error)}`
      );
    }
  };
}

export interface Stack {
  readonly index: number;
  readonly env: Readonly<Record<string, string>>;
}

export interface StackPoolOptions {
  readonly env?: NodeJS.ProcessEnv;
  readonly bus?: boolean;
  readonly listeners?: readonly HarnessListener[];
  readonly databaseTemplate?: string;
  readonly signal?: AbortSignal;
  // The stack serves one case, which may end it with restoreAfterTerminalCase. Only
  // e2e/cross-build-driver.ts sets it, and it then fails a run of more than one case.
  readonly terminalCase?: boolean;
}

interface ControlServer {
  readonly port: number;
  close(): Promise<void>;
}

interface Running extends Stack {
  readonly database: StackDatabase | undefined;
  readonly bus: StackBus | undefined;
  readonly control: ControlServer | undefined;
  readonly harness: Harness;
  readonly logDir: string | undefined;
}

const stacks: Running[] = [];
let runDir = "";
let stopped = false;

const stopping = new AbortController();

let starting: Promise<unknown> | undefined;

let terminating = false;

const terminateGraceMs = 15_000;

let onInterrupt: (() => void) | undefined;
let onTerminate: ((signal: TerminatingSignal) => void) | undefined;

const terminatingSignals = ["SIGTERM", "SIGHUP", "SIGQUIT"] as const;
type TerminatingSignal = (typeof terminatingSignals)[number];

async function terminate(signal: TerminatingSignal): Promise<void> {
  stopping.abort();
  const failure =
    starting === undefined
      ? undefined
      : await Promise.race([starting, sleep(terminateGraceMs).then(() => undefined)]);
  if (failure !== undefined) {
    try {
      writeSync(2, `${named}: the start ended: ${messageOf(failure)}\n`);
    } catch {}
  }
  try {
    await stopStacks(true, false);
  } catch (error) {
    // The process ends by `signal` next, whatever the stop did, so stderr is the failure's one
    // reader; a failed write to it has no other place to go.
    try {
      writeSync(2, `${named}: the stop after ${signal} failed: ${messageOf(error)}\n`);
    } catch {}
  }
  process.kill(process.pid, signal);
}

function watchSignals(): void {
  if (onInterrupt === undefined) {
    onInterrupt = (): void => stopping.abort();
    if (armsStopListener("SIGINT")) process.on("SIGINT", onInterrupt);
  }
  if (onTerminate === undefined) {
    onTerminate = (signal): void => {
      if (terminating) {
        if (signal !== "SIGTERM") return;
        unwatchSignals();
        process.kill(process.pid, "SIGTERM");
        return;
      }
      terminating = true;
      void terminate(signal);
    };
    for (const signal of terminatingSignals) {
      if (armsStopListener(signal)) process.on(signal, onTerminate);
    }
  }
}

function unwatchInterrupt(): void {
  if (onInterrupt === undefined) return;
  process.off("SIGINT", onInterrupt);
  onInterrupt = undefined;
}

function unwatchSignals(): void {
  unwatchInterrupt();
  if (onTerminate === undefined) return;
  for (const signal of terminatingSignals) process.off(signal, onTerminate);
  onTerminate = undefined;
}

function sendControl(res: ServerResponse, status: number, message?: string): void {
  if (message === undefined) {
    res.writeHead(status);
    res.end();
    return;
  }
  res.writeHead(status, { "Content-Type": "text/plain; charset=utf-8" });
  res.end(message);
}

const maxSettleDelayMs = 9_223_372_036_854;

const startBodyFields = ["webDist", "binary", "settleDelayMs"];

function parseStartBody(
  pathname: string,
  raw: string
): StartProcessOptions | { readonly refusal: string } {
  if (raw.trim() === "") return {};
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return { refusal: `POST ${pathname} body is not valid JSON.` };
  }
  if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
    return { refusal: `POST ${pathname} body must be a JSON object.` };
  }
  const record = parsed as Record<string, unknown>;
  const unexpected = Object.keys(record).filter((key) => !startBodyFields.includes(key));
  if (unexpected.length > 0) {
    return {
      refusal: `POST ${pathname} body has unexpected field(s): ${unexpected.join(", ")}.`,
    };
  }
  const { binary, settleDelayMs, webDist } = record;
  if (webDist !== undefined && (typeof webDist !== "string" || !isAbsolute(webDist))) {
    return {
      refusal: `POST ${pathname} field webDist must be an absolute path, not ${JSON.stringify(webDist)}.`,
    };
  }
  if (binary !== undefined && (typeof binary !== "string" || !isAbsolute(binary))) {
    return {
      refusal: `POST ${pathname} field binary must be an absolute path, not ${JSON.stringify(binary)}.`,
    };
  }
  if (binary !== undefined && harnessProcessCount === 1) {
    return {
      refusal: `POST ${pathname} field binary requires DISPATCH_E2E_PROCESSES=2; a one-server restart keeps its original binary.`,
    };
  }
  if (
    settleDelayMs !== undefined &&
    (typeof settleDelayMs !== "number" ||
      !Number.isInteger(settleDelayMs) ||
      settleDelayMs < 1 ||
      settleDelayMs > maxSettleDelayMs)
  ) {
    return {
      refusal: `POST ${pathname} field settleDelayMs must be a whole number of milliseconds from 1 to ${maxSettleDelayMs}, not ${JSON.stringify(settleDelayMs)}.`,
    };
  }
  return { binary, settleDelayMs, webDist };
}

async function startControlServer(control: HarnessProcessControl): Promise<ControlServer> {
  const handle = async (req: IncomingMessage, res: ServerResponse): Promise<void> => {
    const pathname = new URL(req.url ?? "/", "http://127.0.0.1").pathname;
    if (req.method !== "POST") {
      sendControl(res, 400, `Control route ${pathname} accepts POST only, not ${req.method}.`);
      return;
    }
    const body = await text(req);
    if (pathname === "/restore") {
      if (body.trim() !== "") {
        sendControl(res, 400, "POST /restore takes no request body.");
        return;
      }
      await control.restore();
      sendControl(res, 204);
      return;
    }
    const terminal = /^\/restore-terminal\/(.*)$/.exec(pathname);
    if (terminal !== null) {
      const target = terminal[1] ?? "";
      if (!isDispatchProcess(target)) {
        sendControl(
          res,
          400,
          `Unknown Dispatch process ${JSON.stringify(target)} in ${pathname}; expected "a" or "b".`
        );
        return;
      }
      if (body.trim() !== "") {
        sendControl(res, 400, `POST ${pathname} takes no request body.`);
        return;
      }
      await control.restoreAfterTerminalCase(target);
      sendControl(res, 204);
      return;
    }
    const toggle = /^\/(stop|kill|start)(?:\/(.*))?$/.exec(pathname);
    if (toggle !== null) {
      const target = toggle[2] ?? "";
      if (!isDispatchProcess(target)) {
        sendControl(
          res,
          400,
          `Unknown Dispatch process ${JSON.stringify(target)} in ${pathname}; expected "a" or "b".`
        );
        return;
      }
      if (toggle[1] === "stop" || toggle[1] === "kill") {
        if (body.trim() !== "") {
          sendControl(res, 400, `POST ${pathname} takes no request body.`);
          return;
        }
        if (toggle[1] === "kill") await control.kill(target);
        else await control.stop(target);
      } else {
        const parsed = parseStartBody(pathname, body);
        if ("refusal" in parsed) {
          sendControl(res, 400, parsed.refusal);
          return;
        }
        await control.start(target, parsed);
      }
      sendControl(res, 204);
      return;
    }
    sendControl(
      res,
      400,
      `Unknown control path ${JSON.stringify(pathname)}; expected /stop/{a|b}, /kill/{a|b}, /start/{a|b}, /restore or /restore-terminal/{a|b}.`
    );
  };

  let closing = false;
  const inFlight = new Set<Promise<void>>();
  const server = createServer((req, res) => {
    if (closing) {
      sendControl(res, 503, "The Dispatch test stack is stopping.");
      return;
    }
    const operation = handle(req, res)
      .catch((error: unknown) => {
        if (!res.headersSent) {
          sendControl(res, 500, messageOf(error));
        } else {
          // The client already has its answer, so the failure can only go to stderr.
          console.error(`${named}: a control request failed after its answer: ${messageOf(error)}`);
          res.end();
        }
      })
      .finally(() => inFlight.delete(operation));
    inFlight.add(operation);
  });
  server.keepAliveTimeout = 0;
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  const { port } = server.address() as AddressInfo;
  return {
    close: async () => {
      closing = true;
      const closed = Promise.withResolvers<void>();
      server.close((error) => (error === undefined ? closed.resolve() : closed.reject(error)));
      server.closeAllConnections?.();
      // Each request answers its own failure above, so only the close itself can reject.
      const [close] = await Promise.allSettled([closed.promise, ...inFlight]);
      if (close?.status === "rejected") throw close.reason;
    },
    port,
  };
}

const stackBucketsVariable = "DISPATCH_E2E_FILE_STORE_STACK_BUCKETS";

async function stackBucket(
  index: number,
  count: number,
  env: NodeJS.ProcessEnv
): Promise<string | undefined> {
  const endpoint = (env.DISPATCH_E2E_FILE_STORE_ENDPOINT ?? "").trim().replace(/\/$/, "");
  const bucket = (env.DISPATCH_E2E_FILE_STORE_BUCKET ?? "").trim();
  if (count === 1 || endpoint === "" || bucket === "") return undefined;
  const listed = (env[stackBucketsVariable] ?? "").trim();
  if (listed !== "") {
    const buckets = listed.split(",");
    if (buckets.length < count) {
      throw new Error(
        `${stackBucketsVariable} names ${buckets.length} buckets (${listed}) for ${count} stacks`
      );
    }
    const own = buckets[index];
    const there = await fetch(`${endpoint}/${own}`, { method: "HEAD" });
    if (there.status !== 200) {
      throw new Error(
        `the file store at ${endpoint} answered a HeadBucket of stack ${index}'s bucket ${own}, ` +
          `which ${stackBucketsVariable} names, with ${there.status}`
      );
    }
    return own;
  }
  const own = `${bucket}-worker-${index}`;
  const made = await fetch(`${endpoint}/${own}`, { method: "PUT" });
  if (!made.ok) {
    throw new Error(
      `the file store at ${endpoint} refused stack ${index}'s bucket ${own}: ` +
        `${made.status} ${await made.text()}`
    );
  }
  return own;
}

function clearRunDir(keepLogs: boolean): void {
  if (runDir === "") return;
  const root = runDir;
  runDir = "";
  clearRunDirectory(
    root,
    keepLogs &&
      (process.env.DISPATCH_E2E_KEEP_LOGS === "1" ||
        stacks.some((stack) => stack.logDir !== undefined))
  );
}

// A stop's clear of the run directory `root`: all of it, or, when its logs stay, each stack's
// data and bus store in it, and then it says where the logs are. `remove` removes one path.
export function clearRunDirectory(
  root: string,
  keepLogs: boolean,
  remove?: (path: string) => void
): void {
  const entries = keepLogs ? entriesOf(root) : [];
  if (keepLogs && entries !== undefined) console.error(`${named}: the stacks' logs are in ${root}`);
  clearDirectory(
    root,
    keepLogs
      ? (entries ?? []).flatMap((entry) => [
          join(root, entry, "pgdata"),
          join(root, entry, "nats-store"),
        ])
      : [root],
    remove
  );
}

// Removes each of `paths`, also after another removal failed. A path that a held reaper entry's
// commands still read (keptWithin), such as the data of a Postgres whose stop failed, stays with
// the directories that lead to it, and the rest around it goes. Then `watch` gets each path that
// did not go; its default sets the reaper's entry for `root` to remove those (watchWhatIsLeft).
// Throws each failure and each path that stayed, in the order of `paths`, and then the failure of
// `watch`, so a reaper list that could not be written hides none of them.
export function clearDirectory(
  root: string,
  paths: readonly string[],
  remove: (path: string) => void = (path) => rmSync(path, { force: true, recursive: true }),
  watch: (root: string, left: readonly string[]) => void = watchWhatIsLeft
): void {
  const results = paths.map((path) => ({ failures: removeAround(path, remove), path }));
  const failures: unknown[] = results.flatMap((result) => result.failures);
  try {
    watch(
      root,
      results.filter((result) => result.failures.length > 0).map(({ path }) => path)
    );
  } catch (error) {
    failures.push(
      new Error(`the reaper's list was not written for ${root}: ${messageOf(error)}`, {
        cause: error,
      })
    );
  }
  const [first, ...rest] = failures;
  if (failures.length > 0) throw joinErrors(first, rest, `${root} was not cleared`);
}

// The reaper's entry for `root` after a clear of it: none when every path went, else one that
// removes only `left`, the paths the clear was asked to remove and did not, so never more than the
// clear itself removes in its mode. A list this cannot write keeps the entry reapRunDir set, which
// is no wider than any clear either. The entry keeps its place in the reaper's list, before the
// entry of each server in `root`, so the reaper stops those servers first.
function watchWhatIsLeft(root: string, left: readonly string[]): void {
  const key = directoryKey(root);
  if (left.length === 0) stopReaping(key);
  else replaceReaping(key, { commands: [["rm", "-rf", "--", ...left]] });
}

// Removes `path`, or, when a held reaper entry still reads a path at or below it, everything in
// it except that path and the directories that lead to it. Returns each failure and each path
// that stayed.
function removeAround(path: string, remove: (path: string) => void): Error[] {
  const held = keptWithin(path);
  if (held.length === 0) {
    try {
      remove(path);
      return [];
    } catch (error) {
      return [
        new Error(`the removal of ${path} failed, so the reaper keeps it: ${messageOf(error)}`, {
          cause: error,
        }),
      ];
    }
  }
  const here = held.filter((entry) => resolve(entry.path) === resolve(path));
  if (here.length > 0) {
    return here.map(
      ({ key }) => new Error(`${path} stays on disk: the reaper still needs it for "${key}"`)
    );
  }
  let entries: string[];
  try {
    entries = readdirSync(path);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return [];
    return [
      new Error(`${path} could not be listed, so the reaper keeps it: ${messageOf(error)}`, {
        cause: error,
      }),
    ];
  }
  return entries.flatMap((entry) => removeAround(join(path, entry), remove));
}

function entriesOf(root: string): string[] | undefined {
  try {
    return readdirSync(root);
  } catch (error) {
    if (error instanceof Error && "code" in error && error.code === "ENOENT") return undefined;
    throw error;
  }
}

// The reaper's entry for the run directory `root`, set before any stack writes in it, so that the
// plan on disk never removes more than the stop's clear (clearRunDirectory) does in the mode the
// run ends in, also when the run is killed before its clear or the clear cannot write the list:
// all of `root` only for one stack with no DISPATCH_E2E_KEEP_LOGS=1, whose clear removes all of
// it also after a failed run (clearRunDir keeps logs there only for a stack with a logDir, which
// only a run of more stacks gives); else only each stack's data and bus store, which every clear
// removes.
export function reapRunDir(root: string, count: number): void {
  const logsMayStay = count > 1 || process.env.DISPATCH_E2E_KEEP_LOGS === "1";
  const command = logsMayStay
    ? [
        "find",
        root,
        "-mindepth",
        "2",
        "-maxdepth",
        "2",
        "(",
        "-name",
        "pgdata",
        "-o",
        "-name",
        "nats-store",
        ")",
        "-exec",
        "rm",
        "-rf",
        "--",
        "{}",
        "+",
      ]
    : ["rm", "-rf", "--", root];
  reapIfAbandoned(directoryKey(root), { commands: [command] });
}

export async function startStacks(
  count: number,
  options: StackPoolOptions = {}
): Promise<readonly Stack[]> {
  const abort = () => stopping.abort();
  if (options.signal?.aborted === true) throw new Interrupted();
  options.signal?.addEventListener("abort", abort, { once: true });
  const start = startPool(count, options);
  starting = start.then(
    () => undefined,
    (error: unknown) => error ?? new Error("the start rejected with nothing")
  );
  try {
    return await start;
  } finally {
    options.signal?.removeEventListener("abort", abort);
    starting = undefined;
  }
}

async function startPool(count: number, options: StackPoolOptions): Promise<readonly Stack[]> {
  const env = options.env ?? process.env;
  if (options.signal === undefined) watchSignals();
  try {
    const given = (env.DATABASE_URL ?? "").trim();
    await reaperStarted();
    runDir = mkdtempSync(join(tmpdir(), "dispatch-e2e-run-"));
    reapRunDir(runDir, count);
    const postgres =
      count === 1 && given !== ""
        ? undefined
        : stackPostgres({
            dir: runDir,
            env,
            prepare: templateMigration(env),
            templateArchive: options.databaseTemplate,
            run: String(process.pid),
          });
    if (options.databaseTemplate && postgres === undefined) {
      throw new Error(
        "preparing a Postgres template requires a private Postgres, not DATABASE_URL"
      );
    }
    if (count > 1 && postgres === undefined) {
      throw new Error(
        `${count} Playwright workers run ${count} stacks, each with a Postgres of its own, so ` +
          `one of ${pgImageVariable} (a \`docker run\` of that image per stack) and ` +
          `${pgBinVariable} (a directory holding initdb and pg_ctl) must name one.`
      );
    }
    const givenBus = (env.DISPATCH_E2E_NATS_URLS ?? "").trim();
    const bus =
      (options.bus === true || harnessProcessCount === 2) && !(count === 1 && givenBus !== "")
        ? stackBus({ dir: runDir, env })
        : undefined;
    const startStack = async (index: number): Promise<void> => {
      const logDir = count === 1 ? undefined : join(runDir, `worker-${index}`, "log");
      const processLogDir =
        harnessProcessCount === 2 ? join(runDir, `worker-${index}`, "processes") : undefined;
      const database =
        postgres === undefined ? undefined : await postgres.start(index, stopping.signal);
      let stackOwnBus: StackBus | undefined;
      let harness: Harness | undefined;
      let control: ControlServer | undefined;
      try {
        stackOwnBus = await bus?.start(index, logDir, stopping.signal);
        const own: Record<string, string> = {};
        own.DISPATCH_E2E_STACK_COUNT = String(count);
        const url = database?.url ?? given;
        if (url !== "") own.DATABASE_URL = url;
        if (stackOwnBus !== undefined) own.DISPATCH_E2E_NATS_URLS = stackOwnBus.url;
        const bucket = await stackBucket(index, count, env);
        if (bucket !== undefined) own.DISPATCH_E2E_FILE_STORE_BUCKET = bucket;
        own.DISPATCH_E2E_GITHUB_LINK_CLIENT_SECRET = randomBytes(32).toString("base64url");
        if (githubEventsRun) own[webhookSecretVariable] = randomBytes(32).toString("base64url");
        if (harnessSignIn === "oidc") {
          const serverLogs = join(runDir, `worker-${index}`, "server-log");
          mkdirSync(serverLogs, { recursive: true });
          own.DISPATCH_E2E_SERVER_LOG_DIR = serverLogs;
          own.DISPATCH_E2E_SIGNING_KEY = harnessSigningKey;
        }
        harness = await startHarness({
          env: own,
          label: `stack ${index}`,
          listeners: options.listeners,
          logDir,
          processLogDir,
          signal: stopping.signal,
          terminalCase: options.terminalCase === true,
        });
        if (harness.processControl !== undefined) {
          control = await startControlServer(harness.processControl);
          own[controlPortVariable] = String(control.port);
        }
        if (processLogDir !== undefined) own[processLogVariable] = processLogDir;
        stacks.push({
          bus: stackOwnBus,
          control,
          database,
          env: { ...own, ...harness.env },
          harness,
          index,
          logDir,
        });
      } catch (error) {
        const failures = await stopStackParts(
          [{ bus: stackOwnBus, control, database, harness, index }],
          true
        );
        throw joinErrors(error, failures, `stack ${index} did not start`);
      }
    };
    const started = await Promise.allSettled(
      Array.from({ length: count }, (_, index) => startStack(index))
    );
    stacks.sort((first, second) => first.index - second.index);
    const failures = started.flatMap((stack) =>
      stack.status === "rejected" ? [stack.reason] : []
    );
    const [first, ...rest] = failures;
    if (failures.length > 0) {
      throw joinErrors(first, rest, `${failures.length} of ${count} stacks did not start`);
    }
    if (stopping.signal.aborted) throw new Interrupted();

    if (postgres !== undefined)
      console.error(`${named}: each stack's Postgres is ${postgres.name}`);
    if (bus !== undefined) console.error(`${named}: each stack's bus is ${bus.name}`);
    for (const stack of stacks) {
      const ports = Object.entries(stack.harness.env)
        .map(([variable, port]) => `${variable}=${port}`)
        .join(" ");
      const controlPort =
        stack.control === undefined ? "" : ` ${controlPortVariable}=${stack.control.port}`;
      const postgresSocket =
        stack.database === undefined ? "" : `POSTGRES_SOCKET=${stack.database.socketDirectory} `;
      const busUrl = stack.bus === undefined ? "" : `DISPATCH_E2E_NATS_URLS=${stack.bus.url} `;
      const output = stack.logDir ?? "its output is on this process's stderr";
      console.error(
        `${named}: stack ${stack.index}: ${postgresSocket}${busUrl}${ports}${controlPort} (${output})`
      );
    }
    console.error(`${named}: ${stacks.length} stacks for ${count} workers`);

    // A process that exits while its stack serves is reported here. While the stacks stop
    // (stopped), each exit is the stop's own doing, and the stop throws what fails in it.
    for (const stack of stacks) {
      stack.harness.firstExit().catch((error: Error) => {
        if (!stopped) console.error(`${named}: stack ${stack.index}: ${error.message}`);
      });
    }
    unwatchInterrupt();
    return stacks;
  } catch (error) {
    const failures = await stopStacks(true).then(
      () => [],
      (failure: unknown) => [failure]
    );
    throw joinErrors(error, failures, "the Dispatch test stacks did not start");
  }
}

let stoppingStacks: Promise<void> | undefined;

export function stopStacks(
  keepLogs: boolean,
  printContainerLogs: boolean = keepLogs
): Promise<void> {
  stoppingStacks ??= stopEveryStack(keepLogs, printContainerLogs).finally(() => {
    stoppingStacks = undefined;
  });
  return stoppingStacks;
}

async function stopEveryStack(keepLogs: boolean, printContainerLogs: boolean): Promise<void> {
  stopped = true;
  try {
    await stopRunningStacks(stacks, printContainerLogs, () => clearRunDir(keepLogs));
  } finally {
    stacks.length = 0;
    stopped = false;
    unwatchSignals();
  }
}

// What a stack holds that a stop must end; a stack that failed to start may lack any of them.
export interface StackParts {
  readonly index: number;
  readonly control?: { close(): Promise<void> } | undefined;
  readonly harness?: { stop(): Promise<void> } | undefined;
  readonly bus?: { stop(): Promise<void> } | undefined;
  readonly database?: { stop(printContainerLogs: boolean): Promise<void> } | undefined;
}

// Stops the control servers beside the harnesses, then the buses, then the databases. Every stop
// runs, also after another fails, and each failure comes back, named by its stack and part.
export async function stopStackParts(
  running: readonly StackParts[],
  printContainerLogs: boolean
): Promise<Error[]> {
  const settled = (stop: (stack: StackParts) => Promise<void> | undefined) =>
    Promise.allSettled(running.map(async (stack) => await stop(stack)));
  const closing = settled((stack) => stack.control?.close());
  const harnesses = await settled((stack) => stack.harness?.stop());
  const controls = await closing;
  const buses = await settled((stack) => stack.bus?.stop());
  const databases = await settled((stack) => stack.database?.stop(printContainerLogs));
  const parts = [
    ["control server", controls],
    ["harness", harnesses],
    ["message bus", buses],
    ["database", databases],
  ] as const;
  return parts.flatMap(([part, results]) =>
    results.flatMap((result, at) =>
      result.status === "fulfilled"
        ? []
        : [
            new Error(
              `stack ${running[at]?.index}: the stop of its ${part} failed: ${messageOf(result.reason)}`,
              { cause: result.reason }
            ),
          ]
    )
  );
}

// stopStacks's work on the stacks it holds: every stop and then `clear` run, and it throws each
// failure among them.
export async function stopRunningStacks(
  running: readonly StackParts[],
  printContainerLogs: boolean,
  clear: () => void
): Promise<void> {
  const failures: unknown[] = await stopStackParts(running, printContainerLogs);
  try {
    clear();
  } catch (error) {
    failures.push(error);
  }
  const [first, ...rest] = failures;
  if (failures.length > 0)
    throw joinErrors(first, rest, "the Dispatch test stacks did not stop cleanly");
}
