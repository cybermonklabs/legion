/** The stacks a Playwright run serves its workers from, started before the first row and stopped
 *  after the last (`e2e/global-setup.ts`, `e2e/global-teardown.ts`).
 *
 *  One `packages/envoy/cmd/dispatch-stack` launcher process serves every stack of the run
 *  (`e2e/harness-launcher.ts`): each stack has its own Postgres, file-store bucket, optional
 *  JetStream bus, Go fakes, Dispatch server(s), real broker (where enabled), plain-HTTP proxy,
 *  ports and log directory. Running one launcher for all `count` stacks lets the Postgres binaries
 *  provider run `initdb` once per run and copy the template per stack. A worker picks its own stack
 *  out of the `DISPATCH_E2E_STACKS` manifest `globalSetup` writes, through `TEST_PARALLEL_INDEX`
 *  (`e2e/harness-ports.ts`).
 *
 *  WHY NO CHECK COMPARES THE STACKS' PORTS WITH EACH OTHER. The wrapper this replaced held every
 *  lane itself and started the Playwright command afterwards, so it could compare every lane's
 *  ports once they were all up and refuse a port two lanes had been handed. The check that
 *  matters to a worker is `harnessPorts()`'s own: it refuses two variables of one stack that name
 *  one port, in the process that is about to address them, and that refusal still stands. Two
 *  stacks on one port is a port the OS handed out twice while nothing held it, which rerunning
 *  answers; and the stack lines below name every port of every stack, so the log of such a run
 *  still shows the collision. */

import { existsSync, mkdtempSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

import { type LaunchedStacks, startLauncher } from "./harness-launcher";
import { refuseStackConflicts } from "./harness-ports";
import { Interrupted } from "./local-instance-support";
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
  /** Where this run's own inputs are read: `DATABASE_URL`, the file store, `DISPATCH_E2E_BIN_DIR`
   *  and the Postgres provider. This process's environment when absent, which is what both callers
   *  pass; a test names one of its own to reach a refusal or point at a stand-in launcher whatever
   *  the machine it runs on has. */
  readonly env?: NodeJS.ProcessEnv;
  /** Whether each stack runs a JetStream bus (`--bus`): the run's projects are all bus projects
   *  (`busRunOf`, e2e/configurations.ts), which `e2e/global-setup.ts` reads. */
  readonly bus?: boolean;
}

/** The active launcher serving this run's stacks, once it is up. */
let active: LaunchedStacks | undefined;
/** The run's log directory for multi-stack runs (`--log-dir`), empty for a run of one stack, whose
 *  output goes to this process's stderr. */
let logDir = "";
/** Set by `stopStacks`, so a launcher stopping on purpose is not reported as one that died. */
let stopped = false;

/** Cancels a start that is still in flight. `startLauncher` takes this signal, so a launcher
 *  half-way through building binaries, `initdb` or booting servers stops rather than finishing into
 *  a run nobody is waiting for. */
let stopping = new AbortController();

/** The start that is still in flight, or undefined when none is. SIGTERM waits for this before
 *  it stops anything, because `active` holds the launcher only once its `ready` line has arrived:
 *  a launcher still starting its Postgres or servers is held by this promise alone, and its own
 *  `catch` puts them down. It never rejects; the copy kept here swallows what `startStacks` hands
 *  its caller. */
let starting: Promise<unknown> | undefined;

/** Set by the listener of the signals nobody else handles (`terminatingSignals`), so a second
 *  SIGTERM ends this process rather than starting a second stop over the top of the first. */
let terminating = false;

/** How long a signal nobody else handles waits for a start in flight to put down what it is
 *  holding, after which it stops what is up and ends this process anyway.
 *
 *  A start that has read the abort sends SIGTERM to `dispatch-stack`, which stops every child's
 *  process group (10 s grace before SIGKILL) and cleans up its run directory. 15 s leaves the
 *  stop that follows it room inside a 30 s pod grace period. */
const terminateGraceMs = 15_000;

/** The pool's own signal listeners, held so they can be taken off again: `stopStacks` leaves
 *  this process's signal handling as the pool found it, so a second `startStacks` in one
 *  process - Playwright's UI mode, and this package's own unit tests - adds no second copy.
 *
 *  SIGINT AND THE OTHERS GET DIFFERENT ANSWERS, which is the whole of why there are two
 *  listeners here.
 *
 *  SIGINT is Playwright's. Its runner catches the Ctrl-C and runs `globalTeardown`, which is
 *  `stopStacks`, so an interrupted run stops the launcher and keeps its logs by the ordinary
 *  route. The pool's own listener is therefore needed only BEFORE there is a run to tear down,
 *  while the stacks are still starting; `startStacks` takes it off again once they are up, leaving
 *  the runner the one handler of that signal.
 *
 *  SIGTERM, SIGHUP and SIGQUIT are nobody's (`terminatingSignals`). Playwright's runner handles
 *  none of them (it listens for SIGINT alone), so `kill <pid>`, a `timeout`, a pod's grace
 *  period, a terminal that closes and its quit key reach this process alone, and each would end
 *  it by its default action with the launcher and every stack serving on, since the launcher runs
 *  detached, in a process group of its own (`e2e/harness-launcher.ts`). So this listener does the
 *  work: it cancels the start, WAITS for it (`starting`, bounded by `terminateGraceMs`), stops the
 *  launcher, and then ends the process with the signal's OWN disposition rather than an exit status
 *  this file invented, which it can do because `stopStacks` has by then removed the listener and
 *  the signal sent again meets Node's default.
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
  // The start in flight is awaited BEFORE anything is stopped, so a launcher not yet stored in
  // `active` finishes stopping its stacks rather than being orphaned.
  if (starting !== undefined) await Promise.race([starting, sleep(terminateGraceMs)]);
  // Keep multi-stack logs, since nothing here knows how the run ended (`e2e/run-outcome.ts`).
  await stopStacks(true);
  process.kill(process.pid, signal);
}

function watchSignals(): void {
  if (onInterrupt === undefined) {
    onInterrupt = (): void => stopping.abort();
    if (armsStopListener("SIGINT")) process.on("SIGINT", onInterrupt);
  }
  if (onTerminate === undefined) {
    onTerminate = (signal): void => {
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

/** Removes the multi-stack log directory unless `keepLogs` asks to keep non-empty logs. The
 *  launcher removes its own run directory (Postgres data and JetStream stores) when it stops, so
 *  this directory holds only process logs. */
function clearLogDir(keepLogs: boolean): void {
  if (logDir === "") return;
  const root = logDir;
  logDir = "";
  const hasLogs = keepLogs && existsSync(root) && readdirSync(root).length > 0;
  if (hasLogs) {
    console.error(`${named}: the stacks' logs are in ${root}`);
    return;
  }
  try {
    rmSync(root, { force: true, recursive: true });
  } catch (error) {
    console.error(`${named}: ${root} is left behind: ${(error as Error).message}`);
  }
}

/** Starts `count` stacks through one `dispatch-stack` launcher and returns them in index order. A
 *  start that fails stops the launcher, removes any empty log directory, and rethrows.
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
  stopping = new AbortController();
  stopped = false;
  watchSignals();
  try {
    if (count > 1) refuseStackConflicts(count, env);
    logDir = count === 1 ? "" : mkdtempSync(join(tmpdir(), "dispatch-e2e-run-"));
    const launched = await startLauncher({
      bus: options.bus,
      env,
      logDir: logDir === "" ? undefined : logDir,
      signal: stopping.signal,
      stacks: count,
    });
    active = launched;
    if (stopping.signal.aborted) throw new Interrupted();

    const stacks: Stack[] = launched.stacks.map(({ env: stackEnv, index }) => ({
      env: stackEnv,
      index,
    }));
    for (const stack of stacks) {
      const entries = Object.entries(stack.env)
        .filter(([variable]) => variable !== "DATABASE_URL")
        .map(([variable, value]) => `${variable}=${value}`)
        .join(" ");
      const output =
        logDir === ""
          ? "its output is on this process's stderr"
          : join(logDir, `worker-${stack.index}`);
      console.error(`${named}: stack ${stack.index}: ${entries} (${output})`);
    }
    // The two numbers a reader of a CI log reads this line for: stacks ready vs workers requested.
    console.error(`${named}: ${stacks.length} stacks for ${count} workers`);

    // A process that stops by itself is named, so rows failing against a server that died say why.
    launched.firstExit().catch((error: Error) => {
      if (!stopped) console.error(`${named}: ${error.message}`);
    });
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

/** Stops the launcher (which stops every stack, bus and database and removes its run directory),
 *  clears or keeps the multi-stack log directory and takes the pool's signal listeners off again.
 *  `keepLogs` is the one decision this cannot make for itself: the logs are what a failed run is
 *  read from, and this module never learns whether the run passed (`e2e/run-outcome.ts`).
 *
 *  A call while a stop is under way waits for that stop, whatever it is given, and stops nothing
 *  a second time. Two callers can answer one signal: `e2e/harness-up.ts` stops its stack on a
 *  SIGHUP or a SIGQUIT itself, and the pool's own listener (`terminate`) answers the same signal. */
export function stopStacks(keepLogs: boolean): Promise<void> {
  stoppingStacks ??= stopEveryStack(keepLogs).finally(() => {
    stoppingStacks = undefined;
  });
  return stoppingStacks;
}

async function stopEveryStack(keepLogs: boolean): Promise<void> {
  stopped = true;
  const running = active;
  active = undefined;
  await running?.stop().catch(() => {});
  clearLogDir(keepLogs);
  stopped = false;
  unwatchSignals();
}
