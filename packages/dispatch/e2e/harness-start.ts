import type { ChildProcess } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { text } from "node:stream/consumers";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";

import { type HarnessListener, targetedListeners } from "./harness-listeners";
import { harnessPorts, harnessVariables } from "./harness-ports";
import {
  type DispatchProcess,
  dispatchProcesses,
  harnessProcessCount,
  serversHaveTestHooks,
} from "./harness-processes";
import { directoryKey, reaperStarted, reapIfAbandoned, stopReaping } from "./harness-reaper";
import {
  announceWait,
  Interrupted,
  interruptedBefore,
  type PipedRunning,
  Supervisor,
  startCheck,
  startFailure,
  startRefusal,
  type WatchedOutput,
  watchOutput,
} from "./local-instance-support";
import { processLogFile, type StartProcessOptions } from "./process-control";
import { tearDown } from "./teardown-errors";

const named = "e2e/harness-start.ts";

const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));
const heldPortScript = fileURLToPath(
  new URL("../../../scripts/e2e/lib/held-port.py", import.meta.url)
);
const keeperPrefix = "dispatch-e2e-held-";

function keeperDirectory(ids: readonly string[]): string {
  const longest = ids.reduce((found, id) => (id.length > found.length ? id : found), "");
  const root = socketRoot("the Dispatch e2e harness's port keepers", (root) =>
    socketPathRefusal(join(root, `${keeperPrefix}XXXXXX`, `${longest}.sock`))
  );
  return mkdtempSync(join(root, keeperPrefix));
}

export interface HarnessProcess {
  readonly listener: HarnessListener;
  readonly child: ChildProcess;
  readonly log: string | undefined;
  readonly drained: Promise<void>;
}

export interface HarnessProcessControl {
  stop(target: DispatchProcess): Promise<void>;
  kill(target: DispatchProcess): Promise<void>;
  start(target: DispatchProcess, options?: StartProcessOptions): Promise<void>;
  restore(): Promise<void>;
  // restore, except that it leaves `stopped` stopped when a case stopped it on purpose, and then
  // refuses every later call: the stack serves no case after this one. Only a stack started with
  // HarnessOptions.terminalCase may call it.
  restoreAfterTerminalCase(stopped: DispatchProcess): Promise<void>;
}

export interface Harness {
  readonly env: Readonly<Record<string, string>>;
  readonly processes: readonly HarnessProcess[];
  readonly processControl?: HarnessProcessControl;
  firstExit(): Promise<never>;
  stop(): Promise<void>;
}

export interface HarnessOptions {
  readonly env?: Readonly<Record<string, string>>;
  readonly listeners?: readonly HarnessListener[];
  readonly label?: string;
  readonly logDir?: string;
  readonly processLogDir?: string;
  readonly signal?: AbortSignal;
  // The stack serves one case, which may end it with restoreAfterTerminalCase
  // (StackPoolOptions.terminalCase).
  readonly terminalCase?: boolean;
}

interface Watched extends HarnessProcess, WatchedOutput {
  readonly reported: () => number | undefined;
}

interface ManagedProcess {
  readonly listener: HarnessListener;
  readonly baseEnv: Readonly<NodeJS.ProcessEnv>;
  readonly givenPort: number;
  current: Watched | undefined;
  overrides: StartProcessOptions;
}

function sameOverrides(a: StartProcessOptions, b: StartProcessOptions): boolean {
  return a.webDist === b.webDist && a.binary === b.binary && a.settleDelayMs === b.settleDelayMs;
}

function watch(
  running: PipedRunning,
  listener: HarnessListener,
  logDir?: string,
  processLogDir?: string
): Watched {
  const log = logDir === undefined ? undefined : join(logDir, `${listener.id}.log`);
  const target =
    listener.key === "dispatchA" ? "a" : listener.key === "dispatchB" ? "b" : undefined;
  const copy =
    processLogDir === undefined || target === undefined
      ? undefined
      : processLogFile(processLogDir, target);
  let port: number | undefined;
  const output = watchOutput(
    running,
    log,
    (line) => {
      port ??= listener.report(line);
    },
    copy
  );
  return { ...output, listener, reported: () => port };
}

function refusal(watched: Watched, given: number, what: string): Error {
  const { listener, tail } = watched;
  const inUse = given !== 0 && /EADDRINUSE|address already in use/.test(tail.join("\n"));
  const head = inUse
    ? `${listener.name} cannot listen on ${harnessVariables[listener.key]}=${given}: address already in use`
    : `${listener.name} ${what}`;
  return startRefusal(watched, head);
}

function pidOf(child: ChildProcess): string {
  return child.pid === undefined ? "" : ` (pid ${child.pid})`;
}

async function serving(
  watched: Watched,
  given: number,
  supervisor: Supervisor,
  who: string
): Promise<number> {
  const { child, listener } = watched;
  const check = startCheck(watched, supervisor, listener.name, (reason) =>
    refusal(watched, given, reason)
  );
  let port = watched.reported();
  if (port === undefined) {
    const waited = announceWait(who, `${listener.name}${pidOf(child)} reports its port`);
    try {
      while (port === undefined) {
        await check("reported its port");
        port = watched.reported();
      }
    } finally {
      waited();
    }
  }
  if (listener.health === undefined) return port;
  const url = `http://127.0.0.1:${port}${listener.health}`;
  const waited = announceWait(who, `${listener.name} answers 200 at ${url}`);
  try {
    for (;;) {
      try {
        const response = await supervisor.untilInterrupted(
          fetch(url, { signal: AbortSignal.timeout(5000) })
        );
        if (response.ok) return port;
      } catch {}
      await check(`answered 200 at ${url}`);
    }
  } finally {
    waited();
  }
}

interface Kept {
  readonly port: number;
  readonly socket: string;
}

async function keepPort(
  listener: HarnessListener,
  dir: string,
  supervisor: Supervisor,
  environment: NodeJS.ProcessEnv,
  who: string
): Promise<Kept> {
  const name = `the port keeper for ${listener.name}`;
  const portFile = join(dir, `${listener.id}.port`);
  const socket = join(dir, `${listener.id}.sock`);
  const running = supervisor.startPiped(
    name,
    ["python3", "-S", heldPortScript, "keep", "--port-file", portFile, "--socket", socket],
    dispatchPackage,
    environment
  );
  const { child } = running;
  const failedToStart = startFailure(running);
  const stderr = text(child.stderr).catch(() => "");
  text(child.stdout).catch(() => "");
  const since = Date.now();
  const waited = announceWait(who, `${name}${pidOf(child)} holds a port`);
  try {
    while (!existsSync(portFile)) {
      const failed = failedToStart();
      if (failed !== undefined) {
        throw new Error(
          `The Dispatch e2e harness cannot start: ${name} could not be started: ${failed.message}`
        );
      }
      if (child.exitCode !== null || child.signalCode !== null) {
        throw new Error(
          `The Dispatch e2e harness cannot start: ${name} exited ` +
            `${child.exitCode ?? child.signalCode}: ${(await stderr).trim()}`
        );
      }
      try {
        await supervisor.untilInterrupted(sleep(100));
      } catch (error) {
        if (error instanceof Interrupted) throw interruptedBefore(`${name} held a port`, since);
        throw error;
      }
    }
  } finally {
    waited();
  }
  return { port: Number(readFileSync(portFile, "utf8").trim()), socket };
}

export async function startHarness(options: HarnessOptions = {}): Promise<Harness> {
  const environment: NodeJS.ProcessEnv = { ...process.env, ...options.env };
  const given = harnessPorts(environment);
  const listeners = options.listeners ?? targetedListeners();
  if (options.logDir !== undefined) mkdirSync(options.logDir, { recursive: true });
  if (options.processLogDir !== undefined) mkdirSync(options.processLogDir, { recursive: true });
  const who = options.label === undefined ? named : `${named}: ${options.label}`;
  await reaperStarted();
  const supervisor = new Supervisor();
  const interrupt = () => supervisor.interrupt();
  options.signal?.addEventListener("abort", interrupt, { once: true });
  if (options.signal?.aborted) interrupt();
  let keeperDir: string | undefined;
<<<<<<< branch
  let serverTmpDir: string | undefined;
  const stop = async () => {
    await supervisor.stop();
    if (keeperDir !== undefined) {
      rmSync(keeperDir, { force: true, recursive: true });
      stopReaping(directoryKey(keeperDir));
    }
    if (serverTmpDir !== undefined) {
      rmSync(serverTmpDir, { force: true, recursive: true });
      stopReaping(directoryKey(serverTmpDir));
    }
  };
||||||| below both
  const stop = async () => {
    await supervisor.stop();
    if (keeperDir !== undefined) {
      rmSync(keeperDir, { force: true, recursive: true });
      stopReaping(directoryKey(keeperDir));
    }
  };
=======
  const stop = () =>
    tearDown(
      undefined,
      [
        ["the stop of its processes", () => supervisor.stop()],
        [
          "the removal of its port keepers' directory",
          () => {
            if (keeperDir === undefined) return;
            rmSync(keeperDir, { force: true, recursive: true });
            // Only after the removal: the reaper removes a directory that is left.
            stopReaping(directoryKey(keeperDir));
          },
        ],
      ],
      `${who}: the harness did not stop cleanly`
    );
>>>>>>> main
  const env: Record<string, string> = {};
  const kept = new Map<HarnessListener, Kept>();
  const processes: Watched[] = [];
  const managedByTarget: Partial<Record<DispatchProcess, ManagedProcess>> = {};
  const controlsOneServer = harnessProcessCount === 1 && !serversHaveTestHooks;
  const controlledAs = (key: HarnessListener["key"]): DispatchProcess | undefined => {
    if (key === "dispatchA" || (controlsOneServer && key === "dispatch")) return "a";
    return key === "dispatchB" ? "b" : undefined;
  };
  try {
    serverTmpDir = mkdtempSync(join(tmpdir(), "dispatch-e2e-server-"));
    reapIfAbandoned(directoryKey(serverTmpDir), { commands: [["rm", "-rf", "--", serverTmpDir]] });
    for (const listener of listeners) {
      if (listener.heldAhead === undefined || given[listener.key].port !== 0) continue;
      if (keeperDir === undefined) {
        keeperDir = keeperDirectory(
          listeners.filter((each) => each.heldAhead !== undefined).map((each) => each.id)
        );
        reapIfAbandoned(directoryKey(keeperDir), { commands: [["rm", "-rf", "--", keeperDir]] });
      }
      const held = await keepPort(listener, keeperDir, supervisor, environment, who);
      kept.set(listener, held);
      env[harnessVariables[listener.key]] = String(held.port);
    }
    const groups: HarnessListener[][] = [];
    for (const listener of listeners) {
      const last = groups.at(-1);
      if (listener.startsWithPrevious && last !== undefined) last.push(listener);
      else groups.push([listener]);
    }
    for (const group of groups) {
      const started = group.map((listener) => {
        const held = kept.get(listener);
        const heldInputs =
          listener.heldAhead === undefined
            ? {}
            : held === undefined
              ? { [listener.heldAhead.portEnv]: String(given[listener.key].port) }
              : { [listener.heldAhead.keeperEnv]: held.socket, [listener.heldAhead.portEnv]: "" };
        const baseEnv: NodeJS.ProcessEnv = {
          ...environment,
          ...env,
          ...listener.env,
          ...heldInputs,
          DISPATCH_E2E_SERVER_TMPDIR: serverTmpDir,
        };
        const running = supervisor.startPiped(
          listener.name,
          listener.argv,
          dispatchPackage,
          baseEnv
        );
        const watched = watch(running, listener, options.logDir, options.processLogDir);
        processes.push(watched);
        return { baseEnv, listener, watched };
      });
      const ports = await Promise.all(
        started.map(({ listener, watched }) =>
          serving(watched, given[listener.key].port, supervisor, who)
        )
      );
      for (const [index, { baseEnv, listener, watched }] of started.entries()) {
        env[harnessVariables[listener.key]] = String(ports[index]);
        const target = controlledAs(listener.key);
        if (target !== undefined) {
          managedByTarget[target] = {
            baseEnv,
            current: watched,
            givenPort: given[listener.key].port,
            listener,
            overrides: {},
          };
        }
      }
    }
  } catch (error) {
    return await tearDown({ error }, [["the stop of a harness that did not start", stop]], who);
  } finally {
    options.signal?.removeEventListener("abort", interrupt);
  }

  const proxyPort = env[harnessVariables.dispatch];
  const processControl: HarnessProcessControl | undefined =
    proxyPort !== undefined &&
    managedByTarget.a !== undefined &&
    (controlsOneServer || managedByTarget.b !== undefined)
      ? createProcessControl(
          managedByTarget,
          controlsOneServer ? undefined : `http://127.0.0.1:${proxyPort}`,
          supervisor,
          processes,
          options.logDir,
          options.processLogDir,
          who,
          options.terminalCase === true
        )
      : undefined;

  return {
    env,
    firstExit: () => supervisor.firstExit(),
    processControl,
    processes,
    stop,
  };
}

function createProcessControl(
  managed: Partial<Record<DispatchProcess, ManagedProcess>>,
  proxyOrigin: string | undefined,
  supervisor: Supervisor,
  processes: Watched[],
  logDir: string | undefined,
  processLogDir: string | undefined,
  who: string,
  terminalCase: boolean
): HarnessProcessControl {
  let queue: Promise<void> = Promise.resolve();
  const serialized = <T>(work: () => Promise<T>): Promise<T> => {
    const next = queue.then(work, work);
    queue = next.then(
      () => undefined,
      () => undefined
    );
    return next;
  };

  const managedAs = (target: DispatchProcess): ManagedProcess => {
    const state = managed[target];
    if (state === undefined) {
      throw new Error(`This stack runs no Dispatch ${target.toUpperCase()}.`);
    }
    return state;
  };

  const notifyProxy = async (
    action: "stopped" | "drained" | "started",
    target: DispatchProcess
  ) => {
    if (proxyOrigin === undefined) return;
    const response = await fetch(`${proxyOrigin}/_proxy/${action}/${target}`, { method: "POST" });
    if (!response.ok) {
      throw new Error(
        `The round-robin proxy refused /_proxy/${action}/${target} (${response.status}): ` +
          `${(await response.text()).trim()}`
      );
    }
  };

  // Set by restoreAfterTerminalCase: the stack's one case ended and no later case may use it.
  let ended = false;
  const open = (operation: string): void => {
    if (ended) {
      throw new Error(
        `Cannot ${operation}: this stack's terminal case ended with restoreAfterTerminalCase, and ` +
          "the stack serves no later case."
      );
    }
  };

  const isAlive = (target: DispatchProcess): boolean => {
    const { current } = managedAs(target);
    return (
      current !== undefined && current.child.exitCode === null && current.child.signalCode === null
    );
  };

  const stopUnlocked = async (target: DispatchProcess, kill = false): Promise<void> => {
    const state = managedAs(target);
    await notifyProxy("stopped", target);
    if (!kill) await notifyProxy("drained", target);
    if (state.current !== undefined) {
      const running = state.current;
      state.current = undefined;
      if (kill) await supervisor.killOne(running.child);
      else await supervisor.stopOne(running.child);
    }
  };

  const startUnlocked = async (
    target: DispatchProcess,
    startOptions?: StartProcessOptions
  ): Promise<void> => {
    const state = managedAs(target);
    const overrides = startOptions ?? {};
    const { webDist, binary, settleDelayMs } = overrides;
    if (isAlive(target)) {
      if (sameOverrides(state.overrides, overrides)) {
        await notifyProxy("started", target);
        return;
      }
      await stopUnlocked(target);
    }
    const startEnv: NodeJS.ProcessEnv = {
      ...state.baseEnv,
      ...(webDist === undefined ? {} : { DISPATCH_E2E_SERVER_WEB_DIST: webDist }),
      ...(binary === undefined ? {} : { DISPATCH_E2E_SERVER_BIN: binary }),
      ...(settleDelayMs === undefined ? {} : { DISPATCH_TEST_SETTLE_DELAY: `${settleDelayMs}ms` }),
    };
    const running = supervisor.startPiped(
      state.listener.name,
      state.listener.argv,
      dispatchPackage,
      startEnv
    );
    const watched = watch(running, state.listener, logDir, processLogDir);
    try {
      await serving(watched, state.givenPort, supervisor, who);
    } catch (error) {
      return await tearDown(
        { error },
        [
          [
            `the stop of ${state.listener.name}, which did not serve`,
            () => supervisor.stopOne(running.child),
          ],
        ],
        who
      );
    }
    state.current = watched;
    state.overrides = overrides;
    const slot = processes.findIndex((entry) => entry.listener.key === state.listener.key);
    if (slot !== -1) processes[slot] = watched;
    await notifyProxy("started", target);
  };

  // Restores each process, also after another failed to restore, and throws each failure.
  const restoreUnlocked = (leaveStopped?: DispatchProcess): Promise<void> =>
    tearDown(
      undefined,
      dispatchProcesses.slice(0, harnessProcessCount).map(
        (target) =>
          [
            `the restore of Dispatch ${target.toUpperCase()}`,
            async () => {
              const state = managedAs(target);
              // stopUnlocked clears current; a process that exited by itself keeps it and starts again.
              if (target === leaveStopped && state.current === undefined) return;
              if (!isAlive(target) || !sameOverrides(state.overrides, {})) {
                await startUnlocked(target, undefined);
              }
            },
          ] as const
      ),
      `${who}: the stack was not restored`
    );

  return {
    kill: (target) =>
      serialized(async () => {
        open(`kill Dispatch ${target.toUpperCase()}`);
        await stopUnlocked(target, true);
      }),
    restore: () =>
      serialized(async () => {
        open("restore Dispatch A and B");
        await restoreUnlocked();
      }),
    restoreAfterTerminalCase: (stopped) =>
      serialized(async () => {
        open("restore after a terminal case");
        if (!terminalCase) {
          throw new Error(
            `Cannot restore after a terminal case with Dispatch ${stopped.toUpperCase()} left ` +
              "stopped: this stack was not started for one case, so a later case may need it. " +
              "Only e2e/cross-build-driver.ts starts such a stack, for DISPATCH_E2E_TERMINAL_CASE=1."
          );
        }
        ended = true;
        await restoreUnlocked(stopped);
      }),
    start: (target, startOptions) =>
      serialized(async () => {
        open(`start Dispatch ${target.toUpperCase()}`);
        await startUnlocked(target, startOptions);
      }),
    stop: (target) =>
      serialized(async () => {
        open(`stop Dispatch ${target.toUpperCase()}`);
        await stopUnlocked(target);
      }),
  };
}
