import type { ChildProcess } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import { text } from "node:stream/consumers";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";

import { type HarnessListener, targetedListeners } from "./harness-listeners";
import { harnessPorts, harnessVariables } from "./harness-ports";
import { type DispatchProcess, dispatchProcesses } from "./harness-processes";
import {
  type PipedRunning,
  Supervisor,
  startCheck,
  startRefusal,
  type WatchedOutput,
  watchOutput,
} from "./local-instance-support";
import { processLogFile, type StartProcessOptions } from "./process-control";

const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));
const heldPortScript = fileURLToPath(
  new URL("../../../scripts/e2e/lib/held-port.py", import.meta.url)
);
const keeperBootMs = 30_000;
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
  readonly logDir?: string;
  readonly processLogDir?: string;
  readonly signal?: AbortSignal;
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
      const match = port === undefined ? listener.report.exec(line) : null;
      if (match !== null) port = Number(match[1]);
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

async function serving(watched: Watched, given: number, supervisor: Supervisor): Promise<number> {
  const { listener } = watched;
  const check = startCheck(watched, supervisor, listener.bootMs, (reason) =>
    refusal(watched, given, reason)
  );
  let port = watched.reported();
  while (port === undefined) {
    await check("before it reported its port", "report its port");
    port = watched.reported();
  }
  if (listener.health === undefined) return port;
  const url = `http://127.0.0.1:${port}${listener.health}`;
  for (;;) {
    try {
      const response = await supervisor.untilInterrupted(
        fetch(url, { signal: AbortSignal.timeout(5000) })
      );
      if (response.ok) return port;
    } catch (error) {
      if (supervisor.signal.aborted) throw error;
    }
    await check(`before it answered 200 at ${url}`, `answer 200 at ${url}`);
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
  environment: NodeJS.ProcessEnv
): Promise<Kept> {
  const name = `the port keeper for ${listener.name}`;
  const portFile = join(dir, `${listener.id}.port`);
  const socket = join(dir, `${listener.id}.sock`);
  const { child } = supervisor.startPiped(
    name,
    ["python3", "-S", heldPortScript, "keep", "--port-file", portFile, "--socket", socket],
    dispatchPackage,
    environment
  );
  const stderr = text(child.stderr).catch(() => "");
  text(child.stdout).catch(() => "");
  const deadline = Date.now() + keeperBootMs;
  while (!existsSync(portFile)) {
    if (child.exitCode !== null || child.signalCode !== null) {
      throw new Error(
        `The Dispatch e2e harness cannot start: ${name} exited ` +
          `${child.exitCode ?? child.signalCode}: ${(await stderr).trim()}`
      );
    }
    if (Date.now() > deadline) {
      throw new Error(
        `The Dispatch e2e harness cannot start: ${name} did not hold a port within ` +
          `${keeperBootMs / 1000} s`
      );
    }
    await supervisor.untilInterrupted(sleep(100));
  }
  return { port: Number(readFileSync(portFile, "utf8").trim()), socket };
}

export async function startHarness(options: HarnessOptions = {}): Promise<Harness> {
  const environment: NodeJS.ProcessEnv = { ...process.env, ...options.env };
  const given = harnessPorts(environment);
  const listeners = options.listeners ?? targetedListeners();
  if (options.logDir !== undefined) mkdirSync(options.logDir, { recursive: true });
  if (options.processLogDir !== undefined) mkdirSync(options.processLogDir, { recursive: true });
  const supervisor = new Supervisor();
  const interrupt = () => supervisor.interrupt();
  options.signal?.addEventListener("abort", interrupt, { once: true });
  if (options.signal?.aborted) interrupt();
  let keeperDir: string | undefined;
  const stop = async () => {
    await supervisor.stop();
    if (keeperDir !== undefined) rmSync(keeperDir, { force: true, recursive: true });
  };
  const env: Record<string, string> = {};
  const kept = new Map<HarnessListener, Kept>();
  const processes: Watched[] = [];
  const managedByTarget: Partial<Record<DispatchProcess, ManagedProcess>> = {};
  try {
    for (const listener of listeners) {
      if (listener.heldAhead === undefined || given[listener.key].port !== 0) continue;
      keeperDir ??= keeperDirectory(
        listeners.filter((each) => each.heldAhead !== undefined).map((each) => each.id)
      );
      const held = await keepPort(listener, keeperDir, supervisor, environment);
      kept.set(listener, held);
      env[harnessVariables[listener.key]] = String(held.port);
    }
    for (const listener of listeners) {
      const held = kept.get(listener);
      const heldInputs =
        listener.heldAhead === undefined
          ? {}
          : held === undefined
            ? { [listener.heldAhead.portEnv]: String(given[listener.key].port) }
            : { [listener.heldAhead.keeperEnv]: held.socket };
      const baseEnv: NodeJS.ProcessEnv = {
        ...environment,
        ...env,
        ...listener.env,
        ...heldInputs,
      };
      const running = supervisor.startPiped(listener.name, listener.argv, dispatchPackage, baseEnv);
      const watched = watch(running, listener, options.logDir, options.processLogDir);
      processes.push(watched);
      env[harnessVariables[listener.key]] = String(
        await serving(watched, given[listener.key].port, supervisor)
      );
      if (listener.key === "dispatchA" || listener.key === "dispatchB") {
        managedByTarget[listener.key === "dispatchA" ? "a" : "b"] = {
          baseEnv,
          current: watched,
          givenPort: given[listener.key].port,
          listener,
          overrides: {},
        };
      }
    }
  } catch (error) {
    await stop();
    throw error;
  } finally {
    options.signal?.removeEventListener("abort", interrupt);
  }

  const proxyPort = env[harnessVariables.dispatch];
  const processControl: HarnessProcessControl | undefined =
    proxyPort !== undefined && managedByTarget.a !== undefined && managedByTarget.b !== undefined
      ? createProcessControl(
          { a: managedByTarget.a, b: managedByTarget.b },
          `http://127.0.0.1:${proxyPort}`,
          supervisor,
          processes,
          options.logDir,
          options.processLogDir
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
  managed: Record<DispatchProcess, ManagedProcess>,
  proxyOrigin: string,
  supervisor: Supervisor,
  processes: Watched[],
  logDir: string | undefined,
  processLogDir: string | undefined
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

  const notifyProxy = async (action: "stopped" | "started", target: DispatchProcess) => {
    const response = await fetch(`${proxyOrigin}/_proxy/${action}/${target}`, { method: "POST" });
    if (!response.ok) {
      throw new Error(
        `The round-robin proxy refused /_proxy/${action}/${target} (${response.status}): ` +
          `${(await response.text()).trim()}`
      );
    }
  };

  const isAlive = (target: DispatchProcess): boolean => {
    const { current } = managed[target];
    return (
      current !== undefined && current.child.exitCode === null && current.child.signalCode === null
    );
  };

  const stopUnlocked = async (target: DispatchProcess, kill = false): Promise<void> => {
    await notifyProxy("stopped", target);
    const state = managed[target];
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
    const state = managed[target];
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
      await serving(watched, state.givenPort, supervisor);
    } catch (error) {
      await supervisor.stopOne(running.child);
      throw error;
    }
    state.current = watched;
    state.overrides = overrides;
    const slot = processes.findIndex((entry) => entry.listener.key === state.listener.key);
    if (slot !== -1) processes[slot] = watched;
    await notifyProxy("started", target);
  };

  return {
    kill: (target) => serialized(() => stopUnlocked(target, true)),
    restore: () =>
      serialized(async () => {
        for (const target of dispatchProcesses) {
          const state = managed[target];
          if (!isAlive(target) || !sameOverrides(state.overrides, {})) {
            await startUnlocked(target, undefined);
          }
        }
      }),
    start: (target, startOptions) => serialized(() => startUnlocked(target, startOptions)),
    stop: (target) => serialized(() => stopUnlocked(target)),
  };
}
