import { randomBytes } from "node:crypto";
import { once } from "node:events";
import { mkdirSync, mkdtempSync, readdirSync, rmSync, writeSync } from "node:fs";
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { isAbsolute, join } from "node:path";
import { text } from "node:stream/consumers";
import { setTimeout as sleep } from "node:timers/promises";
import { type StackBus, stackBus } from "./harness-bus";
import { githubEventsRun, webhookSecretVariable } from "./harness-github-events";
import { type HarnessListener, harnessSigningKey } from "./harness-listeners";
import {
  pgBinVariable,
  pgImageVariable,
  type StackDatabase,
  stackPostgres,
} from "./harness-postgres";
import { harnessProcessCount, isDispatchProcess } from "./harness-processes";
import { directoryKey, reaperStarted, reapIfAbandoned, stopReaping } from "./harness-reaper";
import { harnessSignIn } from "./harness-signin";
import { type Harness, type HarnessProcessControl, startHarness } from "./harness-start";
import { Interrupted } from "./local-instance-support";
import {
  controlPortVariable,
  processLogVariable,
  type StartProcessOptions,
} from "./process-control";
import { armsStopListener } from "./signal-ignores";
import { stackSocketVariable } from "./worker-stack";

const named = "e2e/harness-pool.ts";

export interface Stack {
  readonly index: number;
  readonly env: Readonly<Record<string, string>>;
}

export interface StackPoolOptions {
  readonly env?: NodeJS.ProcessEnv;
  readonly bus?: boolean;
  readonly listeners?: readonly HarnessListener[];
  readonly onWorkerStack?: (stack: Stack) => Promise<void>;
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

let stopping = new AbortController();
const starting = new Map<number, Promise<Stack>>();
let poolStartup: Promise<readonly Stack[]> | undefined;
let stackServer: Server | undefined;

let terminating = false;

const terminateGraceMs = 15_000;

let onInterrupt: (() => void) | undefined;
let onTerminate: ((signal: TerminatingSignal) => void) | undefined;

const terminatingSignals = ["SIGTERM", "SIGHUP", "SIGQUIT"] as const;
type TerminatingSignal = (typeof terminatingSignals)[number];

async function terminate(signal: TerminatingSignal): Promise<void> {
  stopping.abort();
  const pending: Promise<unknown>[] =
    poolStartup === undefined ? [...starting.values()] : [poolStartup];
  if (pending.length !== 0) {
    const results = await Promise.race([
      Promise.allSettled(pending),
      sleep(terminateGraceMs).then(() => []),
    ]);
    const failure = results.find((result) => result.status === "rejected");
    if (failure?.status === "rejected") {
      const reason: unknown = failure.reason;
      try {
        writeSync(
          2,
          `${named}: the start ended: ${reason instanceof Error ? reason.message : String(reason)}\n`
        );
      } catch {}
    }
  }
  await stopStacks(true, false);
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
      `Unknown control path ${JSON.stringify(pathname)}; expected /stop/{a|b}, /kill/{a|b}, /start/{a|b} or /restore.`
    );
  };

  const server = createServer((req, res) => {
    handle(req, res).catch((error: unknown) => {
      if (!res.headersSent) {
        sendControl(res, 500, error instanceof Error ? error.message : String(error));
      } else {
        res.end();
      }
    });
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  const { port } = server.address() as AddressInfo;
  return {
    close: async () => {
      const closed = Promise.withResolvers<void>();
      server.close(() => closed.resolve());
      server.closeAllConnections?.();
      await closed.promise;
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
  const keep =
    keepLogs &&
    (process.env.DISPATCH_E2E_KEEP_LOGS === "1" ||
      stacks.some((stack) => stack.logDir !== undefined));
  const removed = keep
    ? readdirSync(root).flatMap((entry) => [
        join(root, entry, "pgdata"),
        join(root, entry, "nats-store"),
      ])
    : [root];
  for (const path of removed) {
    try {
      rmSync(path, { force: true, recursive: true });
    } catch (error) {
      console.error(`${named}: ${path} is left behind: ${(error as Error).message}`);
    }
  }
  stopReaping(directoryKey(root));
  if (keep) console.error(`${named}: the stacks' logs are in ${root}`);
}

function reapRunDir(root: string, count: number): void {
  const command =
    count === 1
      ? ["rm", "-rf", "--", root]
      : [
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
        ];
  reapIfAbandoned(directoryKey(root), { commands: [command] });
}

export async function startStacks(
  count: number,
  options: StackPoolOptions = {}
): Promise<readonly Stack[]> {
  const start = startPool(count, options);
  poolStartup = start;
  try {
    return await start;
  } finally {
    poolStartup = undefined;
  }
}

async function startPool(count: number, options: StackPoolOptions): Promise<readonly Stack[]> {
  const env = options.env ?? process.env;
  stopping = new AbortController();
  watchSignals();
  try {
    const given = (env.DATABASE_URL ?? "").trim();
    await reaperStarted();
    if (stopping.signal.aborted) throw new Interrupted();
    runDir = mkdtempSync(join(tmpdir(), "dispatch-e2e-run-"));
    reapRunDir(runDir, count);
    const postgres =
      count === 1 && given !== ""
        ? undefined
        : stackPostgres({ dir: runDir, env, run: String(process.pid) });
    if (count > 1 && postgres === undefined) {
      throw new Error(
        `${count} Playwright workers run ${count} stacks, each with a Postgres of its own, so ` +
          `one of ${pgImageVariable} (a \`docker run\` of that image per stack) and ` +
          `${pgBinVariable} (a directory holding initdb and pg_ctl) must name one.`
      );
    }
    const givenBus = (env.DISPATCH_E2E_NATS_URLS ?? "").trim();
    const bus =
      options.bus === true && !(count === 1 && givenBus !== "")
        ? stackBus({ dir: runDir, env })
        : undefined;
    const startStack = async (index: number): Promise<Stack> => {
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
        if (database !== undefined) own.DISPATCH_E2E_TRACK_WRITES = "1";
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
        });
        if (harness.processControl !== undefined) {
          control = await startControlServer(harness.processControl);
          own[controlPortVariable] = String(control.port);
        }
        if (processLogDir !== undefined) own[processLogVariable] = processLogDir;
        if (stopping.signal.aborted) throw new Interrupted();
        const stack: Running = {
          bus: stackOwnBus,
          control,
          database,
          env: { ...own, ...harness.env },
          harness,
          index,
          logDir,
        };
        stacks.push(stack);
        reportStack(stack);
        return stack;
      } catch (error) {
        await control?.close();
        await harness?.stop();
        await stackOwnBus?.stop();
        await database?.stop(true);
        throw error;
      }
    };
    const stackAt = (index: number): Promise<Stack> => {
      let start = starting.get(index);
      if (start === undefined) {
        start = startStack(index).then(async (stack) => {
          await options.onWorkerStack?.(stack);
          return stack;
        });
        starting.set(index, start);
      }
      return start;
    };

    if (options.onWorkerStack !== undefined) {
      const socket = join(runDir, "stacks.sock");
      stackServer = createServer((req, res) => {
        const match = /^\/(0|[1-9][0-9]*)$/.exec(req.url ?? "");
        const index = match ? Number(match[1]) : count;
        if (req.method !== "GET" || index >= count || stopping.signal.aborted) {
          sendControl(res, 400, "No such worker stack");
          return;
        }
        void stackAt(index).then(
          (stack) => sendControl(res, 200, JSON.stringify(stack.env)),
          (error: unknown) => sendControl(res, 500, String(error))
        );
      });
      stackServer.listen(socket);
      await once(stackServer, "listening");
      if (stopping.signal.aborted) throw new Interrupted();
      process.env[stackSocketVariable] = socket;
    } else {
      const results = await Promise.allSettled(
        Array.from({ length: count }, (_, index) => stackAt(index))
      );
      for (const result of results) {
        if (result.status === "rejected") throw result.reason;
      }
      stacks.sort((first, second) => first.index - second.index);
    }
    unwatchInterrupt();
    return stacks;
  } catch (error) {
    await stopStacks(true);
    throw error;
  }
}

function reportStack(stack: Running): void {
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
  stack.harness.firstExit().catch((error: Error) => {
    if (!stopped) console.error(`${named}: stack ${stack.index}: ${error.message}`);
  });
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
  stopping.abort();
  if (stackServer !== undefined) {
    stackServer.close();
    stackServer.closeAllConnections();
    stackServer = undefined;
    delete process.env[stackSocketVariable];
  }
  if (!terminating) await Promise.allSettled(starting.values());
  starting.clear();
  await Promise.allSettled(stacks.map((stack) => stack.control?.close()));
  await Promise.allSettled(stacks.map((stack) => stack.harness.stop()));
  await Promise.allSettled(stacks.map((stack) => stack.bus?.stop()));
  await Promise.allSettled(stacks.map((stack) => stack.database?.stop(printContainerLogs)));
  clearRunDir(keepLogs);
  stacks.length = 0;
  stopped = false;
  unwatchSignals();
}
