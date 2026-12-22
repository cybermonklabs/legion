/** The stacks a Playwright run serves its workers from, started before the first row and stopped
 *  after the last (`e2e/global-setup.ts`, `e2e/global-teardown.ts`).
 *
 *  A stack is one whole harness as `e2e/harness-start.ts` starts it - a Dispatch server, the fake
 *  Envoy, the fake GitHub, the fake broker, the plain-HTTP proxy and whatever else the run needs -
 *  with a Postgres, a file-store bucket, a log directory and ports of its own. A run has one stack
 *  per worker, because `e2e/reset.ts` truncates the database before every row and clears that
 *  stack's fakes with it: two workers on one stack would empty each other's state mid-row. A
 *  worker picks its own out of the manifest `globalSetup` writes, through `TEST_PARALLEL_INDEX`
 *  (`e2e/harness-ports.ts`).
 *
 *  Each stack's Postgres comes from `DISPATCH_E2E_PG_IMAGE` or `DISPATCH_E2E_PG_BIN`
 *  (`e2e/harness-postgres.ts`) and keeps its data under this run's own temporary directory, which
 *  `stopStacks` removes. A run of one stack with `DATABASE_URL` set uses that database and starts
 *  no Postgres, as this harness always has.
 *
 *  A bus run (`StackPoolOptions.bus`) gives each stack a JetStream server of its own as well
 *  (`e2e/harness-bus.ts`), started after its Postgres and before its harness, whose address the
 *  stack carries as `DISPATCH_E2E_NATS_URLS`: e2e/run-server.sh hands it to the server and
 *  e2e/fake-envoy.ts reads its frames off it. A bus run of one stack with `DISPATCH_E2E_NATS_URLS`
 *  set uses that bus and starts none, as it uses a `DATABASE_URL` it was given.
 *
 *  WHY NO CHECK COMPARES THE STACKS' PORTS WITH EACH OTHER. The wrapper this replaced held every
 *  lane itself and started the Playwright command afterwards, so it could compare every lane's
 *  ports once they were all up and refuse a port two lanes had been handed. The check that
 *  matters to a worker is `harnessPorts()`'s own: it refuses two variables of one stack that name
 *  one port, in the process that is about to address them, and that refusal still stands. Two
 *  stacks on one port is a port the OS handed out twice while nothing held it, which rerunning
 *  answers; and the stack lines below name every port of every stack, so the log of such a run
 *  still shows the collision.
 */
import { randomBytes } from "node:crypto";
import { once } from "node:events";
import { mkdirSync, mkdtempSync, readdirSync, rmSync } from "node:fs";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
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
import { harnessSignIn } from "./harness-signin";
import { type Harness, type HarnessProcessControl, startHarness } from "./harness-start";
import { Interrupted } from "./local-instance-support";
import {
  controlPortVariable,
  processLogVariable,
  type StartProcessOptions,
} from "./process-control";
import { armsStopListener } from "./signal-ignores";

/** What this module's own lines are prefixed with, as every starter in `e2e/` names itself. */
const named = "e2e/harness-pool.ts";

/** One started stack as its callers read it: the index a worker selects it by, and every variable
 *  it carries - its ports, its `DATABASE_URL`, its file-store bucket and, in a bus run, its
 *  `DISPATCH_E2E_NATS_URLS`. */
export interface Stack {
  readonly index: number;
  readonly env: Readonly<Record<string, string>>;
}

export interface StackPoolOptions {
  /** Where this run's own inputs are read: `DATABASE_URL`, the file store and the Postgres
   *  provider (`e2e/harness-postgres.ts`). This process's environment when absent, which is what
   *  both callers pass; a test names one of its own to reach a refusal whatever the machine it
   *  runs on has. The harness itself always starts from this process's environment with the
   *  stack's own variables on top (`e2e/harness-start.ts`). */
  readonly env?: NodeJS.ProcessEnv;
  /** Whether each stack runs a bus (`e2e/harness-bus.ts`): the run's projects are all bus
   *  projects (`busRunOf`, e2e/configurations.ts), which `e2e/global-setup.ts` reads. */
  readonly bus?: boolean;
  /** Listener table forwarded to `startHarness`, for harness tests that run stand-in listeners
   *  (`e2e/__tests__/harness-control.test.ts`). */
  readonly listeners?: readonly HarnessListener[];
}

/** Per-stack Node HTTP control server for two-process mode, closed when the stack stops. */
interface ControlServer {
  readonly port: number;
  close(): Promise<void>;
}

/** One stack and what it takes to stop it. */
interface Running extends Stack {
  readonly database: StackDatabase | undefined;
  readonly bus: StackBus | undefined;
  readonly control: ControlServer | undefined;
  readonly harness: Harness;
  /** Where its processes write their output, unset for a run of one stack, which writes to this
   *  process's stderr as it always has. */
  readonly logDir: string | undefined;
}

const stacks: Running[] = [];
/** The run's own temporary directory, once it has one. */
let runDir = "";
/** Set by `stopStacks`, so a harness stopping on purpose is not reported as one that died. */
let stopped = false;

/** Cancels a start that is still in flight. Each starter takes this signal, so a stack half-way
 *  through an initdb or a server build stops rather than finishing into a run nobody is waiting
 *  for. */
const stopping = new AbortController();

/** The start that is still in flight, or undefined when none is. SIGTERM waits for this before
 *  it stops anything, because `stacks` takes a stack only once its whole harness is up: a
 *  Postgres that is serving, an initdb halfway through, a server the harness has started are
 *  all held by this promise alone, and it is the start's own `catch` - and the stop paths of
 *  `e2e/harness-start.ts` and `e2e/harness-postgres.ts` under it - that puts them down. It
 *  never rejects; the copy kept here swallows what `startStacks` hands its caller. */
let starting: Promise<unknown> | undefined;

/** Set by the listener of the signals nobody else handles (`terminatingSignals`), so a second
 *  SIGTERM ends this process rather than starting a second stop over the top of the first. */
let terminating = false;

/** How long a signal nobody else handles waits for a start in flight to put down what it is
 *  holding, after which it stops what is up and ends this process anyway.
 *
 *  A start that has read the abort unwinds in about a second, since every wait in it takes that
 *  signal; what it cannot cut short is an `execFile` already running - a `pg_ctl -w start` or
 *  the `pg_ctl -w stop` that follows it, each bounded by PGCTLTIMEOUT - and the harness's own
 *  `Supervisor.stop`, which SIGKILLs whatever is left 10 s after its SIGTERM. The bound is not
 *  generous for its own sake, because whoever sent the signal is counting too: a pod's
 *  `terminationGracePeriodSeconds` is 30 s by default and a `timeout -k` is of that order, and
 *  a handler still waiting when the SIGKILL arrives stops nothing at all. 15 s leaves the stop
 *  that follows it the 10 s `Supervisor.stop` can take, inside a 30 s grace. */
const terminateGraceMs = 15_000;

/** The pool's own signal listeners, held so they can be taken off again: `stopStacks` leaves
 *  this process's signal handling as the pool found it, so a second `startStacks` in one
 *  process - Playwright's UI mode, and this package's own unit tests - adds no second copy.
 *
 *  SIGINT AND THE OTHERS GET DIFFERENT ANSWERS, which is the whole of why there are two
 *  listeners here.
 *
 *  SIGINT is Playwright's. Its runner catches the Ctrl-C and runs `globalTeardown`, which is
 *  `stopStacks`, so an interrupted run stops every server and every database and keeps its logs
 *  by the ordinary route. The pool's own listener is therefore needed only for the minutes
 *  BEFORE there is a run to tear down, while the stacks are still starting; `startStacks` takes
 *  it off again once they are up, leaving the runner the one handler of that signal.
 *
 *  SIGTERM, SIGHUP and SIGQUIT are nobody's (`terminatingSignals`). Playwright's runner handles
 *  none of them (it listens for SIGINT alone), so `kill <pid>`, a `timeout`, a pod's grace
 *  period, a terminal that closes and its quit key reach this process alone, and each would end
 *  it by its default action with every stack serving on, since each stack's processes are started
 *  detached, in a session of their own (`e2e/local-instance-support.ts`). A listener that only
 *  set a flag would be worse than none, since registering one removes Node's own default exit and
 *  the run would carry on to its end with every server up. So this listener does the work: it
 *  cancels the start, WAITS for it (`starting`, bounded by `terminateGraceMs`), stops the stacks,
 *  and then ends the process with the signal's OWN disposition rather than an exit status this
 *  file invented, which it can do because `stopStacks` has by then removed the listener and the
 *  signal sent again meets Node's default.
 *
 *  Neither listener is armed for a signal this process was started with ignored, as `nohup`
 *  ignores SIGHUP: a listener would end the run on the signal it was started to outlive, since
 *  taking one off brings back the default action, not the ignore. Where that cannot be read, no
 *  SIGHUP or SIGQUIT listener is armed either (`armsStopListener`, e2e/signal-ignores.ts). */
let onInterrupt: (() => void) | undefined;
let onTerminate: ((signal: TerminatingSignal) => void) | undefined;

/** The signals nobody else handles, which the pool answers by stopping what is up and ending this
 *  process with the signal (`terminate`). */
const terminatingSignals = ["SIGTERM", "SIGHUP", "SIGQUIT"] as const;
type TerminatingSignal = (typeof terminatingSignals)[number];

/** What a signal nobody else handles does, in order: cancel the start, wait for it to unwind,
 *  stop what is up, and end this process with the signal's own disposition. */
async function terminate(signal: TerminatingSignal): Promise<void> {
  stopping.abort();
  // The start in flight is awaited BEFORE anything is stopped, because dying here is what left
  // a Postgres serving a loopback port and a data directory behind it: the stack is not in
  // `stacks` yet, so `stopStacks` would stop nothing and remove the run directory under a
  // server that is still up. The wait is bounded, so a start that never settles still ends.
  if (starting !== undefined) await Promise.race([starting, sleep(terminateGraceMs)]);
  // Stacks that are up are stopped keeping what a failed run keeps, since nothing here knows how
  // the run ended: the log directories of a run of more than one stack (a run of one stack, such
  // as e2e/harness-up.ts's, has none, and `clearRunDir` removes its directory either way). No
  // container's log is printed for them: a SIGTERM is how e2e/visual-run.sh ends harness-up after
  // every run, passed or failed, and printing there would put a whole Postgres log in every visual
  // job's output. A signal that lands while stacks are still starting ends that start: the log of
  // each stack's container that had come up is printed as the start stops it, and a container
  // still waiting to answer is removed unread; a start that has not settled within
  // `terminateGraceMs` is left, and the stacks that are up are stopped here, printing nothing.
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
      // The logs are kept: a run this signal ended reported no verdict on anything, and what
      // its servers were doing when it stopped is the only account there is
      // (`e2e/run-outcome.ts` keeps the same rule).
      //
      // A second SIGTERM, while the first stop is still under way, is whoever sent it saying
      // they will not wait: the listener comes off and the signal is sent on to Node's default,
      // which ends the process now. A SIGHUP or a SIGQUIT then changes nothing, and the stop
      // goes on: a terminal that closes can send SIGHUP twice, once itself and once from the
      // shell, which sends it again to its jobs as it exits (bash(1), SIGNALS), and no sender of
      // either says by it that it will not wait.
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

/** Hands SIGINT back to whoever else handles it, which from here on is Playwright's runner. */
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

/** The longest settle delay a `POST /start/{a|b}` body may name, in whole milliseconds: the
 *  longest Go duration, 2^63-1 nanoseconds, which the server reads the delay as. */
const maxSettleDelayMs = 9_223_372_036_854;

/** The fields a `POST /start/{a|b}` body may name, each a `StartProcessOptions` field. */
const startBodyFields = [
  "webDist",
  "binary",
  "settleDelayMs",
  "createStaged",
  "declarationPeriod",
  "processHeartbeat",
];

/** A Go duration of one or more whole or decimal numbers each followed by its unit, as
 *  `time.ParseDuration` reads one with no sign. */
const goDuration = /^(?:\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h))+$/u;

/** Whether `value` is a Go duration above zero: the server refuses to start on any other
 *  declaration period or heartbeat, so a bad one is refused before the process is stopped for it. */
function isPositiveGoDuration(value: unknown): value is string {
  return typeof value === "string" && goDuration.test(value) && /[1-9]/u.test(value);
}

/** Parses the optional JSON body of `POST /start/{a|b}`: either empty or an object of
 *  `{"webDist": "<abs>", "binary": "<abs>", "settleDelayMs": <ms>, "createStaged": <boolean>,
 *  "declarationPeriod": "<duration>", "processHeartbeat": "<duration>"}`, each field optional, the
 *  settle delay a whole number of milliseconds from 1 to `maxSettleDelayMs` and each duration a
 *  positive Go duration. Returns the refusal sentence on invalid input. */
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
  const { binary, createStaged, declarationPeriod, processHeartbeat, settleDelayMs, webDist } =
    record;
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
  // The server refuses to start on a settle delay that is not a positive Go duration, so a bad
  // one is refused here, before the process is stopped for it.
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
  if (createStaged !== undefined && typeof createStaged !== "boolean") {
    return {
      refusal: `POST ${pathname} field createStaged must be true or false, not ${JSON.stringify(createStaged)}.`,
    };
  }
  if (declarationPeriod !== undefined && !isPositiveGoDuration(declarationPeriod)) {
    return {
      refusal: `POST ${pathname} field declarationPeriod must be a positive Go duration such as "60s", not ${JSON.stringify(declarationPeriod)}.`,
    };
  }
  if (processHeartbeat !== undefined && !isPositiveGoDuration(processHeartbeat)) {
    return {
      refusal: `POST ${pathname} field processHeartbeat must be a positive Go duration such as "1s", not ${JSON.stringify(processHeartbeat)}.`,
    };
  }
  return {
    binary,
    settleDelayMs,
    webDist,
    ...(createStaged === true ? { createStaged } : {}),
    ...(declarationPeriod === undefined ? {} : { declarationPeriod }),
    ...(processHeartbeat === undefined ? {} : { processHeartbeat }),
  };
}

/** Runs one HTTP control server on `127.0.0.1:0` in this runner process for a two-process stack,
 *  so worker processes can stop, kill, start or restore Dispatch A and B without holding the
 *  Supervisor. */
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

/** The variable that names the stacks' buckets in the file store the caller started, joined by
 *  commas: entry `index` is stack `index`'s. A caller sets it only for buckets it made before the
 *  run, as the real-stack browser groups do (`.github/scripts/dispatch-browser-shard-suite.sh`). */
export const stackBucketsVariable = "DISPATCH_E2E_FILE_STORE_STACK_BUCKETS";

/** The stack's bucket in the file store the caller started. A bucket is mutable state every stack
 *  would otherwise share; a run of one stack keeps the caller's own.
 *
 *  A bucket `stackBucketsVariable` names is the caller's, and the stack takes it once a HeadBucket
 *  of it answers 200. It sends that bucket no PutBucket, which SeaweedFS 3.97 answers with
 *  BucketAlreadyExists for a bucket that exists (weed/s3api/s3api_bucket_handlers.go:111-137 at its
 *  tag 3.97). Without that variable the stack makes a bucket of its own with one PutBucket, and
 *  every answer but success is a refusal, an existing bucket's among them: a bucket this run did
 *  not make can hold another run's objects. */
export async function stackBucket(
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

/** Removes the run's own directory, which holds every stack's data directory. `keepLogs` keeps
 *  the stacks' logs, the only record of what their servers said, and loses the data directories,
 *  which are the bulk of it - each stack's Postgres data and, in a bus run, its bus's JetStream
 *  store; a directory a stack's Postgres made as another user (the image provider's container)
 *  can outlive the run rather than fail its exit status. */
function clearRunDir(keepLogs: boolean): void {
  if (runDir === "") return;
  const root = runDir;
  runDir = "";
  const keep = keepLogs && stacks.some((stack) => stack.logDir !== undefined);
  // Every data directory under the run's own, named from that directory rather than from the
  // stacks that started: a stack that failed to start left a copy of the template there and no
  // entry among them, and those copies are the bulk this branch is here to lose.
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
  if (keep) console.error(`${named}: the stacks' logs are in ${root}`);
}

/** Starts `count` stacks at once - each is an initdb or a `docker run` and a server build away,
 *  and they share nothing - and returns them in index order. A stack that fails to start stops
 *  what started, this run's directory included, and the failure is the caller's to report.
 *
 *  The start is held as one promise while it runs, so a SIGTERM that lands in the middle of it
 *  waits for it rather than ending this process on top of what it has started (`starting`). */
export async function startStacks(
  count: number,
  options: StackPoolOptions = {}
): Promise<readonly Stack[]> {
  // `startPool` runs as far as its own `watchSignals()` before it hands this promise back, and
  // a signal is delivered as a task of its own, so no SIGTERM lands between these two lines.
  const start = startPool(count, options);
  // The listener's own copy, which swallows: the rejection a cancelled start hands its caller
  // is handled by the `await` below, and a second reference to it must not become an unhandled
  // rejection of the handler's.
  starting = start.catch(() => undefined);
  try {
    return await start;
  } finally {
    starting = undefined;
  }
}

/** The whole of a start, as the one promise `startStacks` holds it by. */
async function startPool(count: number, options: StackPoolOptions): Promise<readonly Stack[]> {
  const env = options.env ?? process.env;
  watchSignals();
  try {
    const given = (env.DATABASE_URL ?? "").trim();
    runDir = mkdtempSync(join(tmpdir(), "dispatch-e2e-run-"));
    // A run of one stack against the database the caller named starts no Postgres, which is what
    // every other user of this harness does (packages/dispatch/e2e/README.md, "End-to-end tests").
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
    // A bus run of one stack against the bus the caller named starts none, as one against the
    // database it named starts no Postgres; a run of more stacks that names one is refused
    // before it gets here (`refuseStackConflicts`, e2e/harness-ports.ts).
    const givenBus = (env.DISPATCH_E2E_NATS_URLS ?? "").trim();
    const bus =
      options.bus === true && !(count === 1 && givenBus !== "")
        ? stackBus({ dir: runDir, env })
        : undefined;
    const startStack = async (index: number): Promise<void> => {
      const logDir = count === 1 ? undefined : join(runDir, `worker-${index}`, "log");
      // In two-process mode each server's output is also copied where a row reads what that one
      // process logged (`processLogLines`, e2e/process-control.ts), beside wherever `logDir`
      // sends it.
      const processLogDir =
        harnessProcessCount === 2 ? join(runDir, `worker-${index}`, "processes") : undefined;
      const database =
        postgres === undefined ? undefined : await postgres.start(index, stopping.signal);
      // Everything from here on runs with a server of this stack's own up, so each of them - the
      // bus, the stack's bucket and the harness - stops it rather than leave it behind, and stops
      // the bus too once that is up.
      let stackOwnBus: StackBus | undefined;
      let harness: Harness | undefined;
      let control: ControlServer | undefined;
      try {
        stackOwnBus = await bus?.start(index, logDir, stopping.signal);
        const own: Record<string, string> = {};
        // How many stacks share this machine, which each stack's own server reads: it divides the
        // machine's CPUs by this for its GOMAXPROCS, so four servers on a four-vCPU runner take
        // one core each rather than four (e2e/run-server.sh). One stack passes it too, and the
        // script leaves Go's own sizing alone at one.
        own.DISPATCH_E2E_STACK_COUNT = String(count);
        const url = database?.url ?? given;
        if (url !== "") own.DATABASE_URL = url;
        // The stack's own bus, which e2e/run-server.sh hands the server as its NATS_URLS and
        // e2e/fake-envoy.ts reads its frames off, both inheriting it from the harness.
        if (stackOwnBus !== undefined) own.DISPATCH_E2E_NATS_URLS = stackOwnBus.url;
        const bucket = await stackBucket(index, count, env);
        if (bucket !== undefined) own.DISPATCH_E2E_FILE_STORE_BUCKET = bucket;
        // The stack's throwaway GitHub-link client secret, which the fake GitHub checks each token
        // request against and e2e/run-server.sh hands every Dispatch process of the stack as its
        // DISPATCH_GITHUB_LINK_CLIENT_SECRET (e2e/fake-github-oauth.ts). A row that starts a
        // Dispatch pair of its own reads it from the stack's record (e2e/iap-pair.ts). It is no
        // deployment's secret, and no line below prints it.
        own.DISPATCH_E2E_GITHUB_LINK_CLIENT_SECRET = randomBytes(32).toString("base64url");
        // An events run's throwaway webhook secret, which the real listener verifies each
        // delivery with and a row signs each delivery it posts with (e2e/github-events.ts).
        if (githubEventsRun) own[webhookSecretVariable] = randomBytes(32).toString("base64url");
        // Under DISPATCH_E2E_SIGNIN=oidc, a directory each Dispatch process of the stack copies its
        // log into (e2e/run-server.sh), so a row can read that no token reached either log, as
        // it reads a page and a stored row. It is under the stack's own directory of the run's,
        // which the pool removes, or keeps with the other logs.
        if (harnessSignIn === "oidc") {
          const serverLogs = join(runDir, `worker-${index}`, "server-log");
          mkdirSync(serverLogs, { recursive: true });
          own.DISPATCH_E2E_SERVER_LOG_DIR = serverLogs;
          // The run's one cookie and sealing key (e2e/harness-listeners.ts), which Dispatch A and
          // B get as their DISPATCH_SIGNING_KEY: a row that starts processes of its own over this
          // stack's database (e2e/iap-pair.ts's shared mode) takes it from here.
          own.DISPATCH_E2E_SIGNING_KEY = harnessSigningKey;
        }
        harness = await startHarness({
          env: own,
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
        await control?.close();
        await harness?.stop();
        await stackOwnBus?.stop();
        await database?.stop(true);
        throw error;
      }
    };
    const started = await Promise.allSettled(
      Array.from({ length: count }, (_, index) => startStack(index))
    );
    stacks.sort((first, second) => first.index - second.index);
    const failed = started.find((stack) => stack.status === "rejected");
    if (failed !== undefined) throw (failed as PromiseRejectedResult).reason;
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
    // The two numbers a reader of a CI log reads this line for. One stack per worker is the
    // invariant: a start that could not give a worker its own stack throws above rather than
    // returning fewer than it was asked for, so the first number is counted from the stacks that
    // are up and the second is the workers they were started for.
    console.error(`${named}: ${stacks.length} stacks for ${count} workers`);

    // A harness process that stops by itself is named, so rows failing against a server that died
    // say why, and every stack is watched, since a row runs in whichever stack its worker took.
    for (const stack of stacks) {
      stack.harness.firstExit().catch((error: Error) => {
        if (!stopped) console.error(`${named}: stack ${stack.index}: ${error.message}`);
      });
    }
    // The stacks are up, so there is a run for Playwright's runner to tear down, and its own
    // Ctrl-C handling is the whole answer from here (the listeners above say why). SIGTERM
    // stays on, because nothing else handles it.
    unwatchInterrupt();
    return stacks;
  } catch (error) {
    await stopStacks(true);
    throw error;
  }
}

/** The stop under way, which a second call of `stopStacks` waits for. */
let stoppingStacks: Promise<void> | undefined;

/** Stops every harness, every bus and every database, clears the run's directory and takes the
 *  pool's signal listeners off again. `keepLogs` is the one decision this cannot make for itself:
 *  the logs are what a failed run is read from, and this module never learns whether the run
 *  passed (`e2e/run-outcome.ts`). `printContainerLogs`, which follows it unless said otherwise, is
 *  whether each stack's Postgres container prints its log before it goes (`StackDatabase.stop`).
 *
 *  A call while a stop is under way waits for that stop, whatever it is given, and stops nothing
 *  a second time. Two callers can answer one signal: `e2e/harness-up.ts` stops its stack on a
 *  SIGHUP or a SIGQUIT itself, and the pool's own listener (`terminate`) answers the same signal.
 *  Two stops of one stack at once would each take the other's work: the second finds the
 *  Supervisor's children already taken and goes on to `pg_ctl -m immediate stop` and to clear the
 *  run directory under a server that is still shutting down, which the server reports as a
 *  failed deregistration. */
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
  await Promise.allSettled(stacks.map((stack) => stack.control?.close()));
  await Promise.allSettled(stacks.map((stack) => stack.harness.stop()));
  // After the harnesses, whose server and fake listener are the bus's clients.
  await Promise.allSettled(stacks.map((stack) => stack.bus?.stop()));
  await Promise.allSettled(stacks.map((stack) => stack.database?.stop(printContainerLogs)));
  clearRunDir(keepLogs);
  stacks.length = 0;
  stopped = false;
  unwatchSignals();
}
