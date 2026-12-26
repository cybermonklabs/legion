import { type ChildProcess, spawn } from "node:child_process";
import { createWriteStream, readFileSync, writeSync } from "node:fs";
import { dirname, join } from "node:path";
import type { Readable } from "node:stream";
import { setTimeout as sleep } from "node:timers/promises";
import { LIVE_SOCKET_WEB_BUILD_PARAM } from "@legion/contracts/dispatch-api-limits";
import type { Ask, InboxRow } from "../web/src/api/types";
import { groupKey, reapIfAbandoned, startTimeOf, stopReaping } from "./harness-reaper";

let observerGroups:
  | readonly { readonly dir: string; readonly scope: string; readonly files: readonly string[] }[]
  | undefined;

export function observePhase(phase: string, fields: Record<string, unknown> = {}): void {
  if (process.env.DISPATCH_E2E_OBSERVER !== "1") return;
  const wall = Date.now() / 1000;
  const monoNs = process.hrtime.bigint().toString();
  const read = (path: string): string => {
    try {
      return readFileSync(path, "utf8").trim();
    } catch (error) {
      return `unavailable:${(error as NodeJS.ErrnoException).code ?? "unknown"}`;
    }
  };
  observerGroups ??= (() => {
    const groups = read("/proc/self/cgroup").split("\n").map((line) => line.split(":"));
    const found: { dir: string; scope: string; files: readonly string[] }[] = [];
    const decode = (path: string) =>
      path.replace(/\\([0-7]{3})/g, (_, octal: string) =>
        String.fromCharCode(Number.parseInt(octal, 8))
      );
    for (const line of read("/proc/self/mountinfo").split("\n")) {
      const parts = line.split(" ");
      const dash = parts.indexOf("-");
      const kind = parts[dash + 1];
      if (dash < 6 || (kind !== "cgroup2" && kind !== "cgroup")) continue;
      const controllers = (parts[dash + 3] ?? "").split(",");
      const group = groups.find((entry) =>
        kind === "cgroup2"
          ? entry[1] === ""
          : entry[1]?.split(",").some((controller) => controllers.includes(controller))
      );
      if (group?.[2] === undefined) continue;
      const root = decode(parts[3]);
      const mount = decode(parts[4]);
      const path = group.slice(2).join(":");
      if (root !== "/" && path !== root && !path.startsWith(`${root}/`)) continue;
      let dir = join(mount, root === "/" ? path : path.slice(root.length));
      const files =
        kind === "cgroup2"
          ? [
              "cpu.stat", "cpu.max", "cpu.pressure",
              "memory.current", "memory.max", "memory.events", "memory.pressure",
              "io.stat", "io.max", "io.pressure",
            ]
          : controllers.includes("cpu")
            ? ["cpu.stat", "cpu.cfs_quota_us", "cpu.cfs_period_us", "cpuacct.usage"]
            : controllers.includes("memory")
              ? ["memory.usage_in_bytes", "memory.limit_in_bytes", "memory.failcnt"]
              : controllers.includes("blkio")
                ? ["blkio.throttle.io_service_bytes", "blkio.throttle.io_serviced"]
                : controllers.includes("cpuacct")
                  ? ["cpuacct.usage"]
                  : [];
      if (files.length === 0) continue;
      for (let depth = 0; ; depth += 1) {
        found.push({ dir, files, scope: `${kind}:${files[0]}:ancestor-${depth}` });
        if (dir === mount) break;
        const parent = dirname(dir);
        if (parent === dir || (parent !== mount && !parent.startsWith(`${mount}/`))) break;
        dir = parent;
      }
    }
    return found;
  })();
  const pressure = observerGroups.map(({ dir, files, scope }) => ({
    scope,
    counters: Object.fromEntries(files.map((file) => [file, read(join(dir, file))])),
  }));
  try {
    console.log(`probe28 ${JSON.stringify({
      wall,
      mono_ns: monoNs,
      boot_s: read("/proc/uptime").split(" ")[0],
      pid: process.pid,
      phase,
      ...fields,
      cgroup: pressure.length === 0 ? "unavailable:no-matching-mount" : pressure,
      host_pressure: Object.fromEntries(
        ["cpu", "memory", "io"].map((kind) => [kind, read(`/proc/pressure/${kind}`)])
      ),
    })}`);
  } catch {}
}

export class Interrupted extends Error {}

function untilAborted<T>(step: Promise<T>, signal: AbortSignal | undefined): Promise<T> {
  if (signal === undefined) return step;
  const { promise, resolve, reject } = Promise.withResolvers<T>();
  const onAbort = () => reject(new Interrupted("interrupted"));
  signal.addEventListener("abort", onAbort, { once: true });
  step.then(resolve, reject).finally(() => signal.removeEventListener("abort", onAbort));
  if (signal.aborted) onAbort();
  return promise;
}

export function interruptedBefore(fact: string, since: number): Interrupted {
  const seconds = ((Date.now() - since) / 1000).toFixed(1);
  return new Interrupted(`interrupted ${seconds} s into the wait, before ${fact}`);
}

export function announceWait(who: string, fact: string): () => void {
  const since = Date.now();
  observePhase("wait begin", { who, fact });
  writeSync(2, `${who}: waiting, with no bound of its own, until ${fact}\n`);
  return () => {
    const seconds = ((Date.now() - since) / 1000).toFixed(1);
    observePhase("wait end", { who, fact });
    writeSync(2, `${who}: no longer waiting (after ${seconds} s) until ${fact}\n`);
  };
}

interface Running {
  readonly name: string;
  readonly child: ChildProcess;
  readonly exited: Promise<number | null>;
}

export interface PipedRunning extends Running {
  readonly child: ChildProcess & { readonly stdout: Readable; readonly stderr: Readable };
}

interface Tracked extends Running {
  expectedStop: boolean;
}

function signalGroups(running: readonly Running[], signal: NodeJS.Signals): void {
  for (const { child } of running) {
    if (child.pid === undefined) continue;
    try {
      process.kill(-child.pid, signal);
    } catch {}
  }
}

async function stopGroups(
  running: readonly Running[],
  forceAfterMs: number,
  signal: NodeJS.Signals = "SIGTERM"
): Promise<boolean> {
  signalGroups(running, signal);
  let forced = false;
  const forceKill = setTimeout(() => {
    forced = true;
    signalGroups(running, "SIGKILL");
  }, forceAfterMs);
  await Promise.allSettled(running.map(({ exited }) => exited));
  clearTimeout(forceKill);
  return forced;
}

export class Supervisor {
  readonly #children: Tracked[] = [];
  readonly #stopping = new AbortController();
  readonly #unexpectedExit = Promise.withResolvers<never>();

  constructor() {
    this.#unexpectedExit.promise.catch(() => {});
  }

  get signal(): AbortSignal {
    return this.#stopping.signal;
  }

  interrupt(): void {
    this.#stopping.abort();
  }

  untilInterrupted<T>(step: Promise<T>): Promise<T> {
    return untilAborted(step, this.#stopping.signal);
  }

  start(name: string, argv: readonly string[], cwd: string): Running {
    return this.#spawn(name, argv, cwd, process.env, "inherit");
  }

  startPiped(
    name: string,
    argv: readonly string[],
    cwd: string,
    env: Record<string, string | undefined>
  ): PipedRunning {
    return this.#spawn(name, argv, cwd, env, "pipe") as PipedRunning;
  }

  #spawn<const Output extends "inherit" | "pipe">(
    name: string,
    argv: readonly string[],
    cwd: string,
    env: Record<string, string | undefined>,
    output: Output
  ) {
    if (this.#stopping.signal.aborted) throw new Interrupted(`${name}: the harness is stopping`);
    const [command, ...rest] = argv;
    const child = spawn(command, rest, {
      cwd,
      detached: true,
      env,
      stdio: ["ignore", output, output],
    });
    const ended = Promise.withResolvers<number | null>();
    const key = child.pid === undefined ? undefined : groupKey(child.pid);
    child.once("exit", (code) => {
      if (key !== undefined) stopReaping(key);
      ended.resolve(code);
    });
    child.once("error", (error) => ended.reject(error));
    const tracked: Tracked = { child, exited: ended.promise, expectedStop: false, name };
    ended.promise.then(
      (code) => {
        if (!tracked.expectedStop) {
          this.#unexpectedExit.reject(
            new Error(`${name} exited ${code ?? child.signalCode} while the harness was up`)
          );
        }
      },
      (error) => {
        if (!tracked.expectedStop) this.#unexpectedExit.reject(error);
      }
    );
    this.#children.push(tracked);
    const start = startTimeOf(child.pid);
    if (key !== undefined && start !== undefined) {
      reapIfAbandoned(key, { group: child.pid, start });
    }
    return tracked;
  }

  async run(argv: readonly string[], cwd: string): Promise<void> {
    const step = this.#spawn(argv.join(" "), argv, cwd, process.env, "inherit");
    step.expectedStop = true;
    const code = await this.untilInterrupted(step.exited);
    const index = this.#children.indexOf(step);
    if (index !== -1) this.#children.splice(index, 1);
    if (code !== 0) throw new Error(`${step.name} exited ${code}`);
  }

  firstExit(): Promise<never> {
    return this.#unexpectedExit.promise;
  }

  #untrack(child: ChildProcess): Tracked | undefined {
    const index = this.#children.findIndex((entry) => entry.child === child);
    if (index === -1) return undefined;
    const [tracked] = this.#children.splice(index, 1);
    tracked.expectedStop = true;
    return tracked;
  }

  async stopOne(
    child: ChildProcess,
    forceAfterMs = 10_000,
    signal?: NodeJS.Signals
  ): Promise<boolean> {
    const tracked = this.#untrack(child);
    if (tracked === undefined) return false;
    return stopGroups([tracked], forceAfterMs, signal);
  }

  async killOne(child: ChildProcess): Promise<void> {
    const tracked = this.#untrack(child);
    if (tracked === undefined) return;
    if (child.pid !== undefined) {
      try {
        process.kill(-child.pid, "SIGKILL");
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
      }
    }
    await tracked.exited;
  }

  async stop(forceAfterMs = 10_000): Promise<boolean> {
    this.#stopping.abort();
    const running = this.#children.splice(0);
    for (const entry of running) entry.expectedStop = true;
    return stopGroups(running, forceAfterMs);
  }
}

const tailLines = 20;

export interface WatchedOutput {
  readonly child: ChildProcess;
  readonly log: string | undefined;
  readonly tail: readonly string[];
  readonly drained: Promise<void>;
  readonly failedToStart: () => Error | undefined;
}

export function startFailure(running: PipedRunning): () => Error | undefined {
  let failure: Error | undefined;
  running.exited.catch((error: unknown) => {
    failure = error instanceof Error ? error : new Error(String(error));
  });
  return () => failure;
}

export function watchOutput(
  running: PipedRunning,
  log: string | undefined,
  see: (line: string) => void,
  copy?: string
): WatchedOutput {
  const file = log === undefined ? undefined : createWriteStream(log, { flags: "a" });
  const kept = copy === undefined ? undefined : createWriteStream(copy, { flags: "a" });
  const tail: string[] = [];
  const read = (line: string) => {
    tail.push(line);
    if (tail.length > tailLines) tail.shift();
    see(line);
  };
  const pump = async (stream: Readable) => {
    const decoder = new TextDecoder();
    let partial = "";
    for await (const chunk of stream as AsyncIterable<Uint8Array>) {
      if (file === undefined) process.stderr.write(chunk);
      else file.write(chunk);
      if (file !== undefined && process.env.DISPATCH_E2E_OBSERVER === "1") {
        process.stdout.write(chunk);
      }
      kept?.write(chunk);
      const lines = (partial + decoder.decode(chunk, { stream: true })).split("\n");
      partial = lines.pop() ?? "";
      for (const line of lines) read(line);
    }
    partial += decoder.decode();
    if (partial !== "") read(partial);
  };
  const { child } = running;
  const drained = Promise.allSettled([pump(child.stdout), pump(child.stderr)]).then(() => {
    const ended = (stream: typeof file) => {
      const closed = Promise.withResolvers<void>();
      if (stream === undefined) closed.resolve();
      else stream.end(closed.resolve);
      return closed.promise;
    };
    return Promise.all([ended(file), ended(kept)]).then(() => undefined);
  });
  return { child, drained, failedToStart: startFailure(running), log, tail };
}

export function startRefusal(watched: WatchedOutput, head: string): Error {
  const where = watched.log === undefined ? "" : ` (${watched.log})`;
  return new Error(
    `The Dispatch e2e harness cannot start: ${head}${where}. Its last lines:\n` +
      watched.tail.join("\n")
  );
}

export function startCheck(
  watched: WatchedOutput,
  supervisor: Supervisor,
  name: string,
  refuse: (reason: string) => Error
): (fact: string) => Promise<void> {
  const { child } = watched;
  const since = Date.now();
  return async (fact) => {
    const failed = watched.failedToStart();
    if (failed !== undefined) throw refuse(`could not be started: ${failed.message}`);
    if (child.exitCode !== null || child.signalCode !== null) {
      await Promise.race([watched.drained, sleep(1000)]);
      throw refuse(`exited ${child.exitCode ?? child.signalCode} before it ${fact}`);
    }
    try {
      await supervisor.untilInterrupted(sleep(100));
    } catch (error) {
      if (error instanceof Interrupted) throw interruptedBefore(`${name} ${fact}`, since);
      throw error;
    }
  };
}

const loopbackHosts = ["127.0.0.1", "localhost", "[::1]", "::1"];

export function databaseUrlRefusal(raw: string): string | undefined {
  let named: string;
  try {
    const url = new URL(raw);
    named = url.searchParams.get("host") ?? decodeURIComponent(url.hostname);
  } catch {
    return "DATABASE_URL must be a single postgres:// URL naming a loopback host or a Unix socket: this command truncates it";
  }
  const remote = named
    .split(",")
    .map((host) => host.trim())
    .filter((host) => host !== "" && !host.startsWith("/"))
    .filter((host) => !loopbackHosts.includes(host.toLowerCase()));
  if (remote.length === 0) return undefined;
  return (
    "DATABASE_URL must name a loopback Postgres (127.0.0.1, localhost or [::1]) or a Unix " +
    `socket, not ${remote.join(", ")}: this command truncates it`
  );
}

const plural = (count: number, word: string) => `${count} ${word}${count === 1 ? "" : "s"}`;

function answeredWithin<T>(step: Promise<T>, ms: number): Promise<T> {
  if (!Number.isFinite(ms)) return step;
  const { promise, resolve, reject } = Promise.withResolvers<T>();
  const timer = setTimeout(() => {
    reject(new Error(`the read had not answered within ${(ms / 1_000).toFixed(1)} s`));
  }, ms);
  step.then(resolve, reject).finally(() => clearTimeout(timer));
  return promise;
}

interface FactWait<T> {
  readonly fact: string;
  readonly read: (leftMs: number) => Promise<T>;
  readonly holds: (value: T) => boolean;
  readonly show: (value: T) => string;
  readonly closing?: readonly string[];
  readonly boundMs: number;
  readonly intervalMs: number;
  readonly signal?: AbortSignal;
}

interface FactHeld<T> {
  readonly value: T;
  readonly reads: number;
}

interface GaveUp {
  readonly fact: string;
  readonly elapsedMs: number;
  readonly reads: number;
  readonly lastShown: string | undefined;
  readonly lastFailure: string | undefined;
  readonly closing: readonly string[];
}

class FactGaveUp extends Error {
  constructor({ closing, elapsedMs, fact, lastFailure, lastShown, reads }: GaveUp) {
    const seconds = (elapsedMs / 1_000).toFixed(1);
    const lines =
      lastShown === undefined
        ? [`${fact}: no read answered in ${seconds} s over ${plural(reads, "read")}.`]
        : [
            `${fact}: still not so after ${seconds} s and ${plural(reads, "read")}.`,
            `  the last read answered: ${lastShown}`,
          ];
    if (lastFailure !== undefined) lines.push(`  the last read failed: ${lastFailure}`);
    super([...lines, ...closing].join("\n"));
  }
}

export async function awaitFact<T>(wait: FactWait<T>): Promise<FactHeld<T>> {
  const { boundMs, closing = [], fact, holds, intervalMs, read, show, signal } = wait;
  const interrupted = () => new Interrupted(`interrupted while waiting for: ${fact}`);
  if (signal?.aborted) throw interrupted();
  const started = Date.now();
  const deadline = started + boundMs;
  let reads = 0;
  let last: { readonly value: T } | undefined;
  let failure: string | undefined;
  for (;;) {
    reads += 1;
    try {
      const budget = Math.max(deadline - Date.now(), intervalMs);
      const value = await untilAborted(
        answeredWithin((async () => read(budget))(), budget),
        signal
      );
      last = { value };
      failure = undefined;
      if (holds(value)) return { reads, value };
    } catch (error) {
      if (signal?.aborted) throw interrupted();
      failure = error instanceof Error ? error.message : String(error);
    }
    const left = deadline - Date.now();
    if (left > 0) {
      try {
        await untilAborted(sleep(Math.min(intervalMs, left), undefined, { signal }), signal);
      } catch (error) {
        if (signal?.aborted) throw interrupted();
        throw error;
      }
    }
    if (Date.now() >= deadline) {
      throw new FactGaveUp({
        closing,
        elapsedMs: Date.now() - started,
        fact,
        lastFailure: failure,
        lastShown: last === undefined ? undefined : show(last.value),
        reads,
      });
    }
  }
}

export type PostgresProbe = (query: string, limitMs: number) => Promise<string>;

export async function awaitPostgres(
  address: string,
  probe: PostgresProbe,
  boundMs: number,
  signal?: AbortSignal
): Promise<void> {
  const query = "select 1";
  await awaitFact({
    boundMs,
    fact: `PostgreSQL at ${address} answers \`${query}\``,
    holds: (printed) => printed === "1",
    intervalMs: 500,
    read: (leftMs) => probe(query, leftMs),
    show: (printed) => JSON.stringify(printed),
    signal,
  });
}

const BunWebSocket = WebSocket as unknown as new (
  url: string,
  options: { readonly headers: Record<string, string> }
) => WebSocket;

export async function agentViewRefusal(
  baseUrl: string,
  headers: Record<string, string>,
  sessionId: string,
  webBuild: string,
  boundMs: number
): Promise<string | undefined> {
  const socketUrl = new URL("/ws/live", baseUrl);
  socketUrl.protocol = socketUrl.protocol === "https:" ? "wss:" : "ws:";
  socketUrl.searchParams.set(LIVE_SOCKET_WEB_BUILD_PARAM, webBuild);
  const sub = "local-instance-smoke";
  const answered = Promise.withResolvers<string | undefined>();
  const socket = new BunWebSocket(socketUrl.href, { headers });
  const settle = (reason: string | undefined) => {
    answered.resolve(reason);
    socket.close(1000);
  };
  let others = 0;
  let lastOther = "";
  const timeout = setTimeout(() => {
    const received =
      others === 0
        ? "the socket received nothing"
        : `the socket received ${plural(others, "other frame")}, the last ${lastOther}`;
    settle(
      `Dispatch's first frame for the agent view of ${sessionId} (subscription ${sub}) had not ` +
        `come after ${(boundMs / 1_000).toFixed(1)} s; ${received}`
    );
  }, boundMs);
  socket.addEventListener("open", () => {
    socket.send(
      JSON.stringify({ sub, type: "subscribe", view: { kind: "agent", session_id: sessionId } })
    );
  });
  socket.addEventListener("message", (message) => {
    const text = String(message.data);
    let frame: { readonly type?: string; readonly sub?: string; readonly code?: string } | null;
    try {
      frame = JSON.parse(text);
    } catch {
      frame = null;
    }
    if (frame?.sub !== sub) {
      others += 1;
      lastOther = text;
      return;
    }
    if (frame.type === "agent") settle(undefined);
    else settle(`Dispatch answered ${JSON.stringify(frame)}`);
  });
  socket.addEventListener("close", (event) =>
    settle(`the live socket closed first (${event.code} ${event.reason})`)
  );
  socket.addEventListener("error", (event) => {
    const said = event instanceof ErrorEvent ? event.message.replace(/^.* failed: /, "") : "";
    settle(`the live socket could not be opened${said === "" ? "" : ` (${said})`}`);
  });
  try {
    return await answered.promise;
  } finally {
    clearTimeout(timeout);
  }
}

export type OpenAskRead = Pick<Ask, "id" | "block_id">;

export async function awaitDecisionBlock(
  issueKey: string,
  read: () => Promise<readonly OpenAskRead[]>,
  boundMs: number,
  signal?: AbortSignal
): Promise<string> {
  const {
    value: { blockIds },
  } = await awaitFact({
    boundMs,
    fact: `seedWorkspace: ${issueKey}'s open asks name its spec's decision block`,
    holds: (found) => found.blockIds.length > 0,
    intervalMs: 100,
    read: async () => {
      const asks = await read();
      const blockIds = [...new Set(asks.flatMap((ask) => (ask.block_id ? [ask.block_id] : [])))];
      return { asks, blockIds };
    },
    show: (found) =>
      found.asks.length === 0
        ? "no open ask"
        : found.asks.map((ask) => `ask ${ask.id} (block ${ask.block_id ?? "none"})`).join(", "),
    signal,
  });
  const [blockId, ...more] = blockIds;
  if (more.length > 0) {
    throw new Error(
      `seedWorkspace: ${issueKey}'s open asks name more than one block: ${blockIds.join(", ")}`
    );
  }
  return blockId;
}

export type SeededInboxRow =
  | { readonly kind: "ask"; readonly askId: string; readonly made: string }
  | {
      readonly kind: "block";
      readonly blockId: string;
      readonly issueKey: string;
      readonly made: string;
    };

export type InboxRowRead = Pick<InboxRow, "id" | "issue_key" | "block_id" | "document">;

export interface SeededInboxOptions {
  readonly boundMs: number;
  readonly intervalMs?: number;
  readonly signal?: AbortSignal;
}

export interface SeededInboxMatch {
  readonly line: string;
}

const SEEDED_INBOX_OWNER =
  "  These rows are written by the seed (packages/dispatch/e2e/workspace.ts) and by Dispatch's " +
  "own document settlement, not by the change under test.";

interface SeededInboxDiff {
  readonly missing: readonly SeededInboxRow[];
  readonly unexpected: readonly InboxRowRead[];
  readonly rowCount: number;
}

function diffSeededInbox(
  declared: readonly SeededInboxRow[],
  rows: readonly InboxRowRead[]
): SeededInboxDiff {
  const taken = new Set<number>();
  const missing: SeededInboxRow[] = [];
  for (const want of declared) {
    const index = rows.findIndex(
      (row, at) =>
        !taken.has(at) &&
        (want.kind === "ask"
          ? row.id === want.askId
          : row.block_id === want.blockId && row.issue_key === want.issueKey)
    );
    if (index === -1) missing.push(want);
    else taken.add(index);
  }
  const unexpected = rows.filter((_, at) => !taken.has(at));
  return { missing, rowCount: rows.length, unexpected };
}

const listed = (items: readonly string[]) =>
  (items.length === 0 ? ["none"] : items).map((item) => `    - ${item}`);

function shownInboxRead(diff: SeededInboxDiff): string {
  return [
    plural(diff.rowCount, "row"),
    "  missing (the seed declares it, the Inbox did not list it):",
    ...listed(
      diff.missing.map((row) =>
        row.kind === "ask" ? `${row.made} (ask ${row.askId})` : `${row.made} (block ${row.blockId})`
      )
    ),
    "  unexpected (the Inbox listed it, the seed declares no such row):",
    ...listed(
      diff.unexpected.map((row) => {
        const on =
          row.issue_key ??
          (row.document === undefined ? "no issue" : `the document ${row.document.name}`);
        return `ask ${row.id} on ${on} (block ${row.block_id ?? "none"})`;
      })
    ),
  ].join("\n");
}

export async function awaitSeededInbox(
  declared: readonly SeededInboxRow[],
  read: () => Promise<readonly InboxRowRead[]>,
  options: SeededInboxOptions
): Promise<SeededInboxMatch> {
  const { boundMs, intervalMs = 100, signal } = options;
  const { reads } = await awaitFact({
    boundMs,
    closing: [`  the seed declares ${plural(declared.length, "row")}.`, SEEDED_INBOX_OWNER],
    fact:
      "inbox rows: the Inbox lists exactly the " +
      `${plural(declared.length, "row")} the seed declares`,
    holds: (diff) => diff.missing.length === 0 && diff.unexpected.length === 0,
    intervalMs,
    read: async () => diffSeededInbox(declared, await read()),
    show: shownInboxRead,
    signal,
  });
  return {
    line: `inbox rows: ${declared.length} of ${declared.length} declared rows matched in ${plural(reads, "read")}`,
  };
}
