import assert from "node:assert/strict";
import type { ChildProcess } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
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
  pinnedTo,
  responseAttributionHeader,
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
  const stop = async () => {
    await supervisor.stop();
    if (keeperDir !== undefined) {
      rmSync(keeperDir, { force: true, recursive: true });
      stopReaping(directoryKey(keeperDir));
    }
  };
  const env: Record<string, string> = {};
  const kept = new Map<HarnessListener, Kept>();
  const processes: Watched[] = [];
  const managedByTarget: Partial<Record<DispatchProcess, ManagedProcess>> = {};
  try {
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
              : { [listener.heldAhead.keeperEnv]: held.socket };
        const baseEnv: NodeJS.ProcessEnv = {
          ...environment,
          ...env,
          ...listener.env,
          ...heldInputs,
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
          options.processLogDir,
          who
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

export async function checkEarlierComment(
  origin: string,
  outputs: string,
  target?: DispatchProcess
): Promise<void> {
  const identity = JSON.parse(
    readFileSync(join(outputs, "feedback-only-build-identities.json"), "utf8")
  ) as {
    purpose: string;
    earlierTag: string;
    earlierCommit: string;
    earlierServer: { sha256: string };
    earlierWeb: { sha256: string };
  };
  const pin: Record<string, string> = target === undefined ? {} : pinnedTo(target);
  const signIn = await fetch(new URL("/auth/_dev/signin?login=alice", origin), {
    headers: pin,
    redirect: "manual",
  });
  assert.equal(signIn.status, 302);
  const cookie = signIn.headers
    .getSetCookie()
    .find((value) => value.startsWith("dsession="))
    ?.split(";")[0];
  assert.ok(cookie, "the earlier server minted its own test session");
  const headers = {
    ...pin,
    Cookie: cookie,
    Origin: origin,
    "Content-Type": "application/json",
  };
  const write = async (path: string, body: object): Promise<Record<string, unknown>> => {
    const response = await fetch(new URL(path, origin), {
      method: "POST",
      headers,
      body: JSON.stringify(body),
    });
    const text = await response.text();
    assert.ok(response.ok, `${path} answered ${response.status}: ${text}`);
    return JSON.parse(text);
  };
  await write("/api/v1/projects", { key: "PF89", name: "Feedback-only preflight" });
  const issue = await write("/api/v1/issues", {
    project: "PF89",
    title: "Feedback-only comment omission",
    spec: "A feedback-only comment belongs to this document.",
  });
  assert.equal(typeof issue.key, "string");
  const comment = await write(`/api/v1/issues/${issue.key}/comments`, {
    body: "Feedback-only source keeps #q2 today.",
  });
  assert.equal(typeof comment.id, "string");
  const request = {
    method: "GET",
    url: new URL(`/api/v1/issues/${issue.key}/comments`, origin).href,
    headers: {
      ...pin,
      Cookie: "<ephemeral earlier-server test session>",
      "Dispatch-Trees": "1",
    },
  };
  const response = await fetch(request.url, {
    headers: { ...pin, Cookie: cookie, "Dispatch-Trees": "1" },
  });
  const attribution: unknown =
    target === undefined
      ? undefined
      : JSON.parse(response.headers.get(responseAttributionHeader) ?? "null");
  const responseBody = await response.text();
  writeFileSync(join(outputs, "feedback-only-earlier-comments-response.json"), responseBody);
  const rows: unknown = JSON.parse(responseBody);
  const row = Array.isArray(rows) ? rows.find((value) => value?.id === comment.id) : undefined;
  const verdict =
    response.status !== 200 || row === undefined
      ? "invalid-read"
      : Object.hasOwn(row, "question_document")
        ? "present"
        : "absent";
  const receipt = {
    purpose: identity.purpose,
    earlierTag: identity.earlierTag,
    earlierCommit: identity.earlierCommit,
    earlierServerSha256: identity.earlierServer.sha256,
    earlierWebSha256: identity.earlierWeb.sha256,
    request,
    command:
      target === undefined
        ? "fetch(request.url, { headers: { Cookie: earlierServerSession, 'Dispatch-Trees': '1' } })"
        : "fetch(request.url, { headers: { ...pinnedToEarlierServer, Cookie: earlierServerSession, 'Dispatch-Trees': '1' } })",
    response: {
      status: response.status,
      body: responseBody,
      sha256: createHash("sha256").update(responseBody).digest("hex"),
      ...(target === undefined ? {} : { attribution }),
    },
    comment: comment.id,
    verdict,
  };
  writeFileSync(
    join(outputs, "feedback-only-earlier-comment-read.json"),
    JSON.stringify(receipt, null, 2)
  );
  console.log(`FEEDBACK_ONLY_EARLIER_COMMENT_READ ${JSON.stringify(receipt)}`);
  assert.equal(
    verdict,
    "absent",
    "wrong earlier build or invalid read: question_document must be absent before any browser run"
  );
  if (target !== undefined) {
    assert.ok(
      attribution !== null &&
        typeof attribution === "object" &&
        "process" in attribution &&
        attribution.process === target,
      "the earlier comment read must answer from its pinned server"
    );
  }
}

function createProcessControl(
  managed: Record<DispatchProcess, ManagedProcess>,
  proxyOrigin: string,
  supervisor: Supervisor,
  processes: Watched[],
  logDir: string | undefined,
  processLogDir: string | undefined,
  who: string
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
      await serving(watched, state.givenPort, supervisor, who);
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
