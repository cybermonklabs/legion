/** Starts `packages/envoy/cmd/dispatch-stack`, the one Go launcher of Dispatch's browser harness,
 *  and runs its database subcommands (`create-db`, `drop-db`).
 *
 *  Every TypeScript starter of the harness goes through here: `e2e/harness-pool.ts` (Playwright's
 *  `globalSetup` and `e2e/harness-up.ts`), `e2e/local-instance.ts` (`bun run dispatch:local`),
 *  `docs/site/media/harness.ts` and `e2e/served-addresses.e2e.ts`.
 *
 *  Binaries come from `DISPATCH_E2E_BIN_DIR` when set (CI's built directory, or a test's stand-in
 *  directory). Unset, this module builds them once per process into `packages/envoy/out/dispatch-e2e`
 *  through `go run ./cmd/dispatch-stack build --out ...`, which holds `.build.lock` in that
 *  directory across concurrent starts (`packages/envoy/internal/dispatchstack/build.go`).
 *
 *  `dispatch-stack` runs detached in a process group of its own (`Supervisor`,
 *  `e2e/local-instance-support.ts`). Its stdout carries JSON lines and nothing else
 *  (`packages/envoy/internal/dispatchstack/manifest.go`): one `stack` line per stack, then `ready`,
 *  and later `exited` if a process ends by itself. Its stderr carries its own logs (and every
 *  process's output when `--log-dir` is not given) and is copied directly to this process's stderr;
 *  its last lines are kept for the error message if the launcher exits before `ready`. Every secret
 *  reaches the launcher in its environment and never on its argv.
 *
 *  Nothing here is Bun-only, because Playwright's `globalSetup` runs under Node. */

import { accessSync, constants as fsConstants } from "node:fs";
import { join, resolve } from "node:path";
import type { Readable } from "node:stream";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

import { Interrupted, Supervisor, untilAborted } from "./local-instance-support";

const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));
const envoyPackage = fileURLToPath(new URL("../../envoy", import.meta.url));
const defaultBinDir = join(envoyPackage, "out", "dispatch-e2e");

/** Names a directory holding the binaries `dispatch-stack build` wrote (CI, or a test's stand-in). */
export const binDirVariable = "DISPATCH_E2E_BIN_DIR";

/** How many lines of stderr a refusal quotes when `dispatch-stack` or its build fails. */
const tailLines = 20;

/** How long `stop()` waits after SIGTERM to `dispatch-stack` before sending SIGKILL to its group.
 *  `dispatch-stack` gives its own children 10 s between SIGTERM and SIGKILL (`stopGrace` in
 *  `packages/envoy/internal/dispatchstack/services.go`) and then stops Postgres and removes its run
 *  directory, so 15 s lets a clean stop finish while staying inside a 30 s pod termination grace. */
const launcherStopGraceMs = 15_000;

/** One process a stack runs, as `dispatch-stack`'s manifest reports it. */
export interface HarnessProcess {
  readonly name: string;
  readonly pid: number;
  /** The file its output goes to under `--log-dir`, or undefined when it goes to stderr. */
  readonly log: string | undefined;
}

/** One started stack as `dispatch-stack` reports it on stdout. */
interface LauncherStack {
  readonly index: number;
  readonly env: Readonly<Record<string, string>>;
  readonly processes: readonly HarnessProcess[];
}

/** A process that ended by itself after the stacks were ready (`{"kind":"exited"}`). */
interface LauncherExit {
  readonly name: string;
  readonly status: string;
}

interface LauncherOptions {
  /** Number of stacks to start (`--stacks`). Default 1. */
  readonly stacks?: number;
  /** Give each stack a JetStream server of its own (`--bus`). */
  readonly bus?: boolean;
  /** Start only these parts of a stack (`--components`). */
  readonly components?: readonly string[];
  /** Write each process's output to `<name>.log` here (`--log-dir`). */
  readonly logDir?: string;
  /** Write the manifest JSON document here once ready (`--manifest-file`). */
  readonly manifestFile?: string;
  /** Serve Dispatch on the socket the `held-port.py` keeper at this unix socket holds (`--listen-from`). */
  readonly listenFrom?: string;
  /** Create and drop a database of this name on `DATABASE_URL`'s server (`--own-database`). */
  readonly ownDatabase?: string;
  /** Point Dispatch at refusing Envoy/GitHub addresses and no broker (`--no-peers`). */
  readonly noPeers?: boolean;
  /** `packages/dispatch` of the checkout whose proxies and web dist the stack serves (`--dispatch-dir`). */
  readonly dispatchDir?: string;
  /** The environment handed to the launcher (and its build, when `DISPATCH_E2E_BIN_DIR` is unset).
   *  Defaults to `process.env`. */
  readonly env?: NodeJS.ProcessEnv;
  /** Aborting it while the launcher starts stops the launcher and rejects with `Interrupted`. */
  readonly signal?: AbortSignal;
}

export interface LaunchedStacks {
  readonly stacks: readonly LauncherStack[];
  /** The first process exit the launcher reported after ready, if one arrived. */
  readonly exited: LauncherExit | undefined;
  /** Rejects as soon as the launcher prints an `exited` line or ends by itself while up. */
  firstExit(): Promise<never>;
  /** Sends SIGTERM to the launcher's process group (at most once), SIGKILL after its grace, and
   *  resolves once the launcher has exited. */
  stop(): Promise<void>;
}

/** Reads `stream` into UTF-8 lines, invoking `onLine` for each while `decodeLines` returns true,
 *  and copying every raw chunk to `mirror` when given. */
async function readLines(
  stream: Readable,
  onLine: (line: string) => void,
  mirror?: NodeJS.WritableStream,
  decodeLines: () => boolean = () => true
): Promise<void> {
  const decoder = new TextDecoder();
  let partial = "";
  for await (const chunk of stream as AsyncIterable<Uint8Array>) {
    mirror?.write(chunk);
    if (!decodeLines()) {
      partial = "";
      continue;
    }
    const lines = (partial + decoder.decode(chunk, { stream: true })).split("\n");
    partial = lines.pop() ?? "";
    for (const line of lines) onLine(line.endsWith("\r") ? line.slice(0, -1) : line);
  }
  if (!decodeLines()) return;
  partial += decoder.decode();
  if (partial !== "") onLine(partial.endsWith("\r") ? partial.slice(0, -1) : partial);
}

/** Keeps the last `tailLines` lines appended to `tail`. */
function pushTail(tail: string[], line: string): void {
  tail.push(line);
  if (tail.length > tailLines) tail.shift();
}

interface PipedCommandOptions {
  readonly signal: AbortSignal | undefined;
  readonly onStdout: (line: string) => void;
  readonly onStderr: (line: string) => void;
  readonly mirror?: NodeJS.WritableStream;
  readonly mapSpawnError?: (error: NodeJS.ErrnoException) => Error;
}

/** Runs a short-lived child command under a `Supervisor`, draining its stdout and stderr lines
 *  until it exits or `options.signal` aborts, and returns its exit code and terminating signal. */
async function runPipedCommand(
  name: string,
  argv: readonly string[],
  cwd: string,
  env: NodeJS.ProcessEnv,
  options: PipedCommandOptions
): Promise<{ readonly code: number | null; readonly signalCode: NodeJS.Signals | null }> {
  if (options.signal?.aborted) throw new Interrupted("interrupted");
  const supervisor = new Supervisor();
  const onAbort = () => supervisor.interrupt();
  options.signal?.addEventListener("abort", onAbort, { once: true });
  try {
    const running = supervisor.startPiped(name, argv, cwd, env);
    const drained = Promise.allSettled([
      readLines(running.child.stdout, options.onStdout, options.mirror),
      readLines(running.child.stderr, options.onStderr, options.mirror),
    ]);
    let code: number | null;
    try {
      code = await supervisor.untilInterrupted(running.exited);
    } catch (error) {
      if (error instanceof Interrupted || options.mapSpawnError === undefined) throw error;
      throw options.mapSpawnError(error as NodeJS.ErrnoException);
    }
    await Promise.race([drained, sleep(1000)]);
    return { code, signalCode: running.child.signalCode };
  } catch (error) {
    await supervisor.stop();
    throw error;
  } finally {
    options.signal?.removeEventListener("abort", onAbort);
  }
}

/** One in-flight or completed default build per process, cleared if the build fails or is aborted. */
let builtDefaultBinDir: Promise<string> | undefined;

/** Builds the launcher's binaries into `defaultBinDir` through `go run ./cmd/dispatch-stack build`,
 *  which holds `.build.lock` in `defaultBinDir` across concurrent builds. */
async function buildDefaultBinaries(env: NodeJS.ProcessEnv, signal?: AbortSignal): Promise<string> {
  const tail: string[] = [];
  const { code, signalCode } = await runPipedCommand(
    "dispatch-stack build",
    ["go", "run", "./cmd/dispatch-stack", "build", "--out", defaultBinDir],
    envoyPackage,
    env,
    {
      mapSpawnError(err) {
        if (err.code === "ENOENT") {
          return new Error(
            `The Dispatch e2e harness cannot start: \`go\` is not on PATH to build dispatch-stack ` +
              `(set ${binDirVariable} to a built directory instead).`
          );
        }
        return new Error(
          `The Dispatch e2e harness cannot start: could not run \`go run ./cmd/dispatch-stack build\`: ${err.message}`
        );
      },
      mirror: process.stderr,
      onStderr: (line) => pushTail(tail, line),
      onStdout: (line) => pushTail(tail, line),
      signal,
    }
  );
  if (code !== 0) {
    throw new Error(
      `The Dispatch e2e harness cannot start: \`go run ./cmd/dispatch-stack build --out ${defaultBinDir}\` ` +
        `exited ${code ?? signalCode}. Its last lines:\n${tail.join("\n")}`
    );
  }
  return defaultBinDir;
}

/** Resolves the directory holding `dispatch-stack` and its sibling binaries: `DISPATCH_E2E_BIN_DIR`
 *  when set, else built once per process into `packages/envoy/out/dispatch-e2e`. */
async function resolveBinDir(
  env: NodeJS.ProcessEnv = process.env,
  signal?: AbortSignal
): Promise<string> {
  const given = (env[binDirVariable] ?? "").trim();
  if (given !== "") {
    const dir = resolve(given);
    const binary = join(dir, "dispatch-stack");
    try {
      accessSync(binary, fsConstants.X_OK);
    } catch {
      throw new Error(
        `The Dispatch e2e harness cannot start: ${binDirVariable}=${given} holds no executable ` +
          `dispatch-stack at ${binary}.`
      );
    }
    return dir;
  }
  if (builtDefaultBinDir === undefined) {
    builtDefaultBinDir = buildDefaultBinaries(env, signal).catch((error: unknown) => {
      builtDefaultBinDir = undefined;
      throw error;
    });
  }
  return untilAborted(builtDefaultBinDir, signal);
}

function isStringRecord(value: unknown): value is Record<string, string> {
  return (
    typeof value === "object" &&
    value !== null &&
    !Array.isArray(value) &&
    Object.values(value).every((entry) => typeof entry === "string")
  );
}

function parseProcesses(value: unknown, line: string): HarnessProcess[] {
  if (!Array.isArray(value)) {
    throw new Error(`dispatch-stack wrote a stack line with non-array processes: ${line}`);
  }
  return value.map((entry) => {
    if (
      typeof entry !== "object" ||
      entry === null ||
      !("name" in entry) ||
      typeof entry.name !== "string" ||
      !("pid" in entry) ||
      typeof entry.pid !== "number" ||
      !("log" in entry) ||
      typeof entry.log !== "string"
    ) {
      throw new Error(`dispatch-stack wrote a malformed process entry: ${line}`);
    }
    return { log: entry.log === "" ? undefined : entry.log, name: entry.name, pid: entry.pid };
  });
}

function parseStackLine(parsed: Record<string, unknown>, line: string): LauncherStack {
  if (
    typeof parsed.index !== "number" ||
    !Number.isInteger(parsed.index) ||
    parsed.index < 0 ||
    !isStringRecord(parsed.env)
  ) {
    throw new Error(`dispatch-stack wrote a malformed stack line: ${line}`);
  }
  return {
    env: parsed.env,
    index: parsed.index,
    processes: parseProcesses(parsed.processes, line),
  };
}

/** Starts `dispatch-stack` with `options` and resolves once it prints its `{"kind":"ready"}` line.
 *  A launcher that exits before `ready` rejects the start naming its exit status and last stderr
 *  lines; aborting `options.signal` during the start stops the launcher and rejects with
 *  `Interrupted`. */
export async function startLauncher(options: LauncherOptions = {}): Promise<LaunchedStacks> {
  const env = options.env ?? process.env;
  if (options.signal?.aborted) throw new Interrupted("interrupted");
  const binDir = await resolveBinDir(env, options.signal);
  if (options.signal?.aborted) throw new Interrupted("interrupted");

  // Only non-secret flags travel on argv; every secret reaches dispatch-stack through `env`.
  const args: string[] = [
    "--bin-dir",
    binDir,
    "--dispatch-dir",
    options.dispatchDir ?? dispatchPackage,
  ];
  if (options.stacks !== undefined) args.push("--stacks", String(options.stacks));
  if (options.bus === true) args.push("--bus");
  if (options.components !== undefined && options.components.length > 0) {
    args.push("--components", options.components.join(","));
  }
  if (options.logDir !== undefined) args.push("--log-dir", options.logDir);
  if (options.manifestFile !== undefined) args.push("--manifest-file", options.manifestFile);
  if (options.listenFrom !== undefined) args.push("--listen-from", options.listenFrom);
  if (options.ownDatabase !== undefined) args.push("--own-database", options.ownDatabase);
  if (options.noPeers === true) args.push("--no-peers");

  const supervisor = new Supervisor();
  const running = supervisor.startPiped(
    "dispatch-stack",
    [join(binDir, "dispatch-stack"), ...args],
    dispatchPackage,
    env
  );

  const stacks: LauncherStack[] = [];
  const stderrTail: string[] = [];
  let readySettled = false;
  let stopped = false;
  let lastExit: LauncherExit | undefined;
  let firstExitSettled = false;
  let stopPromise: Promise<void> | undefined;

  const ready = Promise.withResolvers<void>();
  const firstExit = Promise.withResolvers<never>();
  // Callers may never await `firstExit()`, or may stop the launcher before watching it; swallow
  // unhandled rejections on the internal promise while still rejecting any caller that awaits it.
  firstExit.promise.catch(() => {});

  const failReady = (error: Error): void => {
    if (readySettled) return;
    readySettled = true;
    ready.reject(error);
  };
  const succeedReady = (): void => {
    if (readySettled) return;
    readySettled = true;
    stacks.sort((first, second) => first.index - second.index);
    ready.resolve();
  };
  const reportExit = (error: Error): void => {
    if (firstExitSettled) return;
    firstExitSettled = true;
    firstExit.reject(error);
  };

  const stop = (): Promise<void> => {
    stopPromise ??= (async () => {
      stopped = true;
      await supervisor.stop(launcherStopGraceMs);
    })();
    return stopPromise;
  };

  const stderrDrained = readLines(
    running.child.stderr,
    (line) => pushTail(stderrTail, line),
    process.stderr,
    () => !readySettled
  ).catch(() => {});

  const handleStdoutLine = (line: string): void => {
    if (line === "") return;
    let parsed: unknown;
    try {
      parsed = JSON.parse(line);
    } catch {
      failReady(new Error(`dispatch-stack wrote non-JSON output on stdout: ${line}`));
      return;
    }
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) {
      failReady(new Error(`dispatch-stack wrote a non-object line on stdout: ${line}`));
      return;
    }
    const record = parsed as Record<string, unknown>;
    switch (record.kind) {
      case "stack":
        try {
          stacks.push(parseStackLine(record, line));
        } catch (error) {
          failReady(error instanceof Error ? error : new Error(String(error)));
        }
        return;
      case "ready":
        succeedReady();
        return;
      case "exited": {
        const name = typeof record.name === "string" ? record.name : "a stack process";
        const status = typeof record.status === "string" ? record.status : "unknown status";
        lastExit = { name, status };
        reportExit(new Error(`${name} exited (${status}) while the harness was up`));
        return;
      }
      default:
        failReady(new Error(`dispatch-stack wrote an unknown stdout line kind: ${line}`));
    }
  };

  const stdoutDrained = readLines(running.child.stdout, handleStdoutLine).catch(() => {});

  const onChildEnded = async (codeOrError: number | null | Error): Promise<void> => {
    if (!readySettled) {
      // Let the launcher's final stderr lines reach `stderrTail` before constructing the error.
      await Promise.race([stderrDrained, sleep(1000)]);
      if (codeOrError instanceof Error) {
        failReady(
          new Error(
            `The Dispatch e2e harness cannot start: dispatch-stack failed: ${codeOrError.message}`
          )
        );
        return;
      }
      const how = codeOrError ?? running.child.signalCode ?? "unknown";
      const tail = stderrTail.length === 0 ? "(no stderr output)" : stderrTail.join("\n");
      failReady(
        new Error(
          `The Dispatch e2e harness cannot start: dispatch-stack exited ${how} before it was ` +
            `ready. Its last lines:\n${tail}`
        )
      );
      return;
    }
    if (stopped) return;
    // Let any `{"kind":"exited"}` line flushed just before exit arrive on stdout first.
    await Promise.race([stdoutDrained, sleep(250)]);
    if (codeOrError instanceof Error) {
      reportExit(
        new Error(`dispatch-stack failed while the harness was up: ${codeOrError.message}`)
      );
    } else {
      const how = codeOrError ?? running.child.signalCode ?? "unknown";
      reportExit(new Error(`dispatch-stack exited ${how} while the harness was up`));
    }
  };

  running.exited.then(
    (code) => void onChildEnded(code),
    (error: unknown) => void onChildEnded(error instanceof Error ? error : new Error(String(error)))
  );

  // If stdout hits EOF without a `ready` line while the child is still exiting, wait for exit
  // (handled above) or, if the child stays alive after closing stdout, fail once it closes.
  void stdoutDrained.then(async () => {
    if (readySettled) return;
    await Promise.race([running.exited.catch(() => null), sleep(1000)]);
    if (readySettled) return;
    await Promise.race([stderrDrained, sleep(250)]);
    const tail = stderrTail.length === 0 ? "(no stderr output)" : stderrTail.join("\n");
    failReady(
      new Error(
        `The Dispatch e2e harness cannot start: dispatch-stack closed stdout before its ready ` +
          `line. Its last lines:\n${tail}`
      )
    );
  });

  const onAbort = (): void => {
    supervisor.interrupt();
    failReady(new Interrupted("interrupted"));
  };
  options.signal?.addEventListener("abort", onAbort, { once: true });
  if (options.signal?.aborted) onAbort();

  try {
    await ready.promise;
  } catch (error) {
    await stop();
    throw error;
  } finally {
    options.signal?.removeEventListener("abort", onAbort);
  }

  return {
    get exited() {
      return lastExit;
    },
    firstExit: () => firstExit.promise,
    stacks,
    stop,
  };
}

/** Runs `dispatch-stack <subcommand> --name <name>` and returns its trimmed stdout. */
async function runDatabaseSubcommand(
  subcommand: "create-db" | "drop-db",
  name: string,
  env: NodeJS.ProcessEnv,
  signal?: AbortSignal
): Promise<string> {
  if (signal?.aborted) throw new Interrupted("interrupted");
  const binDir = await resolveBinDir(env, signal);
  const stdoutLines: string[] = [];
  const stderrLines: string[] = [];
  const { code, signalCode } = await runPipedCommand(
    `dispatch-stack ${subcommand}`,
    [join(binDir, "dispatch-stack"), subcommand, "--name", name],
    dispatchPackage,
    env,
    {
      onStderr: (line) => pushTail(stderrLines, line),
      onStdout: (line) => stdoutLines.push(line),
      signal,
    }
  );
  if (code !== 0) {
    throw new Error(
      `dispatch-stack ${subcommand} --name ${name} exited ${code ?? signalCode}: ` +
        stderrLines.join("\n")
    );
  }
  return stdoutLines.join("\n").trim();
}

/** Creates the stack database `name` on `DATABASE_URL`'s server through `dispatch-stack create-db`
 *  (with the `vector` extension) and returns its connection URL. */
export function createStackDatabase(
  name: string,
  env: NodeJS.ProcessEnv = process.env,
  signal?: AbortSignal
): Promise<string> {
  return runDatabaseSubcommand("create-db", name, env, signal);
}

/** Drops the database `name` from `DATABASE_URL`'s server through `dispatch-stack drop-db`, ending
 *  every session on it first and dropping nothing where it does not exist. */
export async function dropStackDatabase(
  name: string,
  env: NodeJS.ProcessEnv = process.env,
  signal?: AbortSignal
): Promise<void> {
  await runDatabaseSubcommand("drop-db", name, env, signal);
}
