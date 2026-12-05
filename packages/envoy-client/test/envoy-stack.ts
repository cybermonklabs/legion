import { closeSync, mkdirSync, openSync, readFileSync, statSync } from "node:fs";
import * as path from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { Subprocess } from "bun";
import { z } from "zod";

// Destructured: claude-envoy's typecheck, which compiles this file, forbids `process.env.X`.
// LEGION_ENVOY_STACK_BIN, when set and not empty, names an absolute directory holding natsd and
// listener built from this checkout (`go build -o <dir>/ ./internal/testnats/cmd/natsd
// ./cmd/listener` in packages/envoy): each stack starts those two and builds nothing. The
// envoy-session-stall job links them once there before its harness pool starts and names the
// directory on each step whose suite starts a stack of this file, so none of those suites links
// them beside rows that read real clocks.
const { LEGION_E2E_ENVOY_STACK, LEGION_ENVOY_STACK_BIN } = process.env;

/**
 * Whether the tests that run a real natsd and Envoy listener run: they build both with Go, which
 * a Bun-only job lacks, or start them from the directory `LEGION_ENVOY_STACK_BIN` names and need
 * no `go`, so they run only where `LEGION_E2E_ENVOY_STACK=1` says one of the two is there. With
 * it set, a missing `go` or a failed build fails the test instead of skipping it.
 */
export const envoyStackEnabled = LEGION_E2E_ENVOY_STACK === "1";

/** A natsd with JetStream and an Envoy listener on it, both on loopback ports of their own. */
export interface EnvoyStack {
  /** The listener's base URL, `http://127.0.0.1:<port>`. */
  readonly envoyUrl: string;
  /** natsd's client URL, `nats://127.0.0.1:<port>`. */
  readonly natsUrl: string;
  /** natsd's client address, `127.0.0.1:<port>`, for a proxy to front. */
  readonly natsHostPort: string;
  /** natsd's monitoring base URL, `http://127.0.0.1:<port>` (`/connz`, `/jsz`). */
  readonly monitorUrl: string;
  /**
   * Names the first of natsd and the listener found ended, with its exit code or signal and the
   * last lines of its log, or undefined while both run. A live row's wait checks it on each poll,
   * so a process that exits mid-row fails the wait by name rather than at the row's deadline.
   */
  exited(): string | undefined;
  /**
   * Stops natsd, leaves the bus down for `downMs`, and starts it again on the same ports and the
   * same store, resolving once it holds the `ENVOY_NOTIFICATIONS` stream again: an outage of the
   * bus under every client of the stack.
   */
  restartNats(downMs: number): Promise<void>;
  /** Stops the listener and natsd. Their scratch directory is the caller's, and goes with it. */
  stop(): Promise<void>;
}

/**
 * Reserves the directory one stack keeps natsd's store, both homes and both logs in, and
 * returns its path. If the stack builds its binaries, it puts them here too.
 *
 * Every test file that starts a stack calls this once per stack, at its own module scope, as
 * `const stackDirectory = useEnvoyStackDirectory()`, and hands the path to the stack's start.
 * Two calls reserve two directories, which is what a file that starts two stacks needs.
 *
 * The call cannot live in this module's body: `temporaryDirectory` registers the `beforeAll`
 * that makes the directory where it is called, and Bun evaluates an imported module once per
 * process, so a hook here would take the scope of whichever test file imported this one first.
 *
 * The `afterAll` hands the directory to a removal in a process of its own and does not wait for it
 * (`removeInBackground`): the directory can hold the stack's built binaries, and on a slow disk their
 * removal can outlast Bun's default hook limit of 5 s, which Bun reports as a hook that timed out
 * and a failed file. So no removal of it runs under a time limit of the runner. The hook is
 * registered at module scope so that it runs after every `describe` of the file has stopped the
 * processes writing into the directory.
 */
export function useEnvoyStackDirectory(): string {
  return temporaryDirectory("envoy-stack", { removeInBackground: true });
}

/**
 * A server a stack starts on a port the stack chooses and holds. natsd is none: it binds ports the
 * kernel chooses for it.
 */
export type StackServer = "dispatch" | "listener";

/**
 * Called with each port a stack chooses, once it has chosen the port for `server` and before it
 * starts `server`: a test takes the port here, as any other program on the machine could, to show
 * that the stack starts its servers all the same.
 */
export type PortChosen = (server: StackServer, port: number) => Promise<void>;

/** What a caller may change about the stack it starts. */
export interface EnvoyStackOptions {
  /**
   * The directory the stack works in, which the caller reserved with
   * {@link useEnvoyStackDirectory}, whose `afterAll` hands it to a removal of its own. It exists
   * and is empty when `startEnvoyStack` is called, and one stack has it to itself.
   */
  readonly work: string;
  /**
   * Environment for the listener process, merged over the stack's own, so a caller can add a
   * setting or replace one of these. The session-stall rig (test/session-stall.ts) shortens the
   * session windows (`ENVOY_SESSION_LIVE_WINDOW`, `ENVOY_SESSION_GONE_HORIZON`) with it, which
   * is the only way to cross them in a test's seconds rather than the deployment's hour.
   */
  readonly listenerEnv?: Readonly<Record<string, string>>;
  /** Called with each port the stack chooses, before the server it is for starts. */
  readonly portChosen?: PortChosen;
  /**
   * Aborted to stop a start still in progress: the start ends the build or the wait it is in,
   * stops each process it started, and rejects. A live describe's `afterAll` aborts it through
   * {@link startStoppableEnvoyStack}, so a `beforeAll` that failed while the start ran, or that
   * its guard cut off, leaves no natsd or listener running.
   */
  readonly signal?: AbortSignal;
}

/** The Go module both rigs build their binaries from. */
export const ENVOY_MODULE = path.resolve(import.meta.dir, "../../envoy");
const TAIL_LINES = 10;
/** How long `stopProcess` gives a process to stop on its signal before it kills it. */
export const STOP_GRACE_MS = 10_000;

/** What a rig builds, and how it names itself when the build cannot run. */
export interface GoBuild {
  /** The directory the binaries go in, one named after each package's own directory. */
  readonly bin: string;
  /** The main packages of {@link ENVOY_MODULE} to build. */
  readonly packages: readonly string[];
  /** The rig, as "the <stack> stack" in the error a missing `go` raises. */
  readonly stack: string;
  /** What that same error says the rig would have built ("natsd and the listener"). */
  readonly binaries: string;
  /** Aborted to stop the build: `go` is sent SIGINT, and the build throws. */
  readonly signal?: AbortSignal;
}

/** Builds `build.packages` from this checkout into `build.bin`, a binary each. */
export async function buildGoBinaries(build: GoBuild): Promise<void> {
  if (Bun.which("go") === null) {
    throw new Error(`the ${build.stack} stack needs go on PATH to build ${build.binaries}`);
  }
  // An -o ending in a separator names a directory: each main package's binary goes in it, named
  // after the package's directory.
  const spawned = Bun.spawn(["go", "build", "-o", `${build.bin}${path.sep}`, ...build.packages], {
    cwd: ENVOY_MODULE,
    stdout: "pipe",
    stderr: "pipe",
    // Left out when unset: claude-envoy compiles this file with exactOptionalPropertyTypes.
    // SIGINT, not SIGTERM: cmd/go handles it, waiting for its compile and link and removing $WORK.
    ...(build.signal === undefined ? {} : { signal: build.signal, killSignal: "SIGINT" }),
  });
  const [stderr, code] = await Promise.all([new Response(spawned.stderr).text(), spawned.exited]);
  if (build.signal?.aborted === true) {
    throw new Error(`go build ${build.packages.join(" ")} was stopped: its start was stopped`);
  }
  if (code !== 0) {
    throw new Error(
      `go build ${build.packages.join(" ")} in ${ENVOY_MODULE} exited ${code}: ${stderr}`
    );
  }
}

/** How a stack starts one of its servers. */
interface ServerStart {
  readonly command: readonly string[];
  readonly env: Readonly<Record<string, string>>;
  /** The file the server's output is appended to. */
  readonly log: string;
  readonly cwd?: string;
}

/**
 * Starts a stack's server with its output appended to `start.log`. With `held`, the server
 * inherits the descriptor `held.fd` as its own descriptor 3, which `held.fdEnv` names.
 */
function startServer(
  start: ServerStart,
  held?: { readonly fd: number; readonly fdEnv: string }
): Subprocess {
  const out = openSync(start.log, "a");
  try {
    return Bun.spawn([...start.command], {
      // Left out when unset: claude-envoy compiles this file with exactOptionalPropertyTypes.
      ...(start.cwd === undefined ? {} : { cwd: start.cwd }),
      // stdio entry 3 is the server's descriptor 3.
      env: held === undefined ? { ...start.env } : { ...start.env, [held.fdEnv]: "3" },
      stdio: held === undefined ? ["ignore", out, out] : ["ignore", out, out, held.fd],
    });
  } finally {
    closeSync(out);
  }
}

/**
 * Starts `server` on a loopback port the kernel chooses and the stack holds from that moment until
 * the server serves on it, so no other program can take the port in between: the stacks' form of
 * the Go tests' `cmdtest.HoldPort` and `Pass` (packages/envoy/internal/cmdtest). The stack opens a
 * listening socket on port 0, shows its port to `portChosen`, and starts the server with what
 * `start` makes of the port; the server inherits the socket as its descriptor 3, which `fdEnv`
 * names (DISPATCH_LISTEN_FD, ENVOY_LISTEN_FD), and serves on it without binding anything.
 *
 * A port found free, released and bound later can be taken in that gap, and the server then exits
 * with `bind: address already in use`; many stacks starting at one time on one machine meet that.
 */
export async function startOnHeldPort(
  server: StackServer,
  fdEnv: string,
  portChosen: PortChosen | undefined,
  start: (port: number) => ServerStart
): Promise<{ readonly child: Subprocess; readonly port: number }> {
  // Bun.listen binds and listens before it returns, so the port is held from the moment it is
  // known, on a close-on-exec socket that no other process this one starts inherits.
  const listener = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });
  try {
    // Bun's types leave the listener's descriptor out; Bun 1.4 has it as `fd`.
    if (!("fd" in listener) || typeof listener.fd !== "number") {
      throw new Error(
        `Bun.listen gave the socket held for ${server} no descriptor (fd) to pass on`
      );
    }
    const fd = listener.fd;
    await portChosen?.(server, listener.port);
    return { child: startServer(start(listener.port), { fd, fdEnv }), port: listener.port };
  } finally {
    // This process's copy closes once the server has started or failed to, as cmdtest.Start
    // closes a socket Pass handed on: from then on the server alone holds it, and its exit frees
    // the port. Nothing waits between the start and this close, so this process accepts no
    // connection on the socket.
    listener.stop(true);
  }
}

/** The last `lines` lines of a log file, for an error that names why a process failed. */
export function tail(file: string, lines: number): string {
  try {
    return readFileSync(file, "utf8").trimEnd().split("\n").slice(-lines).join("\n");
  } catch {
    return "(no log)";
  }
}

/** That `what` exited, with its exit code or the signal that ended it and the last `lines` lines
 *  of `log`; undefined while `child` runs. */
function exitOf(what: string, child: Subprocess, log: string, lines: number): string | undefined {
  if (child.exitCode === null && child.signalCode === null) return undefined;
  return `${what} exited (${child.exitCode ?? child.signalCode}): ${tail(log, lines)}`;
}

/** Throws `${doing}: <the exit>` once `stack.exited()` names natsd or the listener as exited. */
export function throwIfExited(stack: EnvoyStack, doing: string): void {
  const exited = stack.exited();
  if (exited !== undefined) throw new Error(`${doing}: ${exited}`);
}

/** Throws `stopped ${doing}: the row ended` once `ended`, the signal of the row that is `doing`
 *  it, has aborted. A live describe's `afterEach` aborts each row's signal, so a wait of a row
 *  that ended, at its guard included, stops at its next poll rather than poll on into the row
 *  after it. */
export function throwIfRowEnded(ended: AbortSignal, doing: string): void {
  if (ended.aborted) throw new Error(`stopped ${doing}: the row ended`);
}

/**
 * Answers `read` inside the row whose signal is `ended`: throws once that row has ended, before
 * the read and in place of its answer, so a wait of a row that ended stops there. A read that
 * fails while `exited` names an exit throws naming that exit, with the read's error as its
 * cause: with the listener gone, a fetch fails on a refused connection, which names neither the
 * exit nor its log tail.
 */
export async function readInRow<T>(
  ended: AbortSignal,
  doing: string,
  exited: () => string | undefined,
  read: () => T | Promise<T>
): Promise<T> {
  throwIfRowEnded(ended, doing);
  let value: T;
  try {
    value = await read();
  } catch (error) {
    throwIfRowEnded(ended, doing);
    const exit = exited();
    if (exit === undefined) throw error;
    throw new Error(`${doing}: ${exit}`, { cause: error });
  }
  throwIfRowEnded(ended, doing);
  return value;
}

/**
 * Runs each of `releases`, the last added first, until none is left, one added while this runs
 * included. Every release runs even when one fails; this then throws that failure, or an
 * `AggregateError` of them all, named `<n> of <what> failed`, where several failed.
 */
export async function releaseAll(releases: (() => Promise<void>)[], what: string): Promise<void> {
  const failures: unknown[] = [];
  for (let release = releases.pop(); release !== undefined; release = releases.pop()) {
    try {
      await release();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} of ${what} failed`);
  }
}

/** How long a rig gives a process to come up, and how much of its log an error quotes. */
export interface ReadyBudget {
  readonly timeoutMs: number;
  readonly tailLines: number;
}

/**
 * Polls `ready` until it holds, throwing when `child` exits first or the budget passes. The budget
 * bounds each check too: `ready` is handed a signal that aborts when the budget passes, for a
 * check that waits on a server's answer, and a check still pending then counts as not ready, so a
 * server that takes a check and never answers it fails the wait by name rather than holding it.
 * A budget of 0 or less, a caller's deadline spent before the wait began, ends the wait at once:
 * one check, or two about 100 ms apart when the first answers false before the spent signal fires.
 */
export async function awaitReady(
  what: string,
  child: Subprocess,
  log: string,
  budget: ReadyBudget,
  ready: (signal: AbortSignal) => Promise<boolean>
): Promise<void> {
  const timeoutMs = Math.max(0, budget.timeoutMs);
  const spent = AbortSignal.timeout(timeoutMs);
  const passed = Promise.withResolvers<false>();
  spent.addEventListener("abort", () => passed.resolve(false), { once: true });
  for (;;) {
    const exited = exitOf(what, child, log, budget.tailLines);
    if (exited !== undefined) throw new Error(exited);
    if (await Promise.race([ready(spent).catch(() => false), passed.promise])) return;
    if (spent.aborted) {
      const why =
        timeoutMs > 0
          ? `within ${timeoutMs} ms`
          : `by its deadline, which had passed ${-budget.timeoutMs} ms before its wait began`;
      throw new Error(`${what} was not ready ${why}: ${tail(log, budget.tailLines)}`);
    }
    await Bun.sleep(100);
  }
}

/**
 * The probe of a stack's wait (`until`, `@legion/test-fixtures/wait`) for `what` to come up:
 * whether `ready` holds. It throws, which ends the wait at once, once `child` has exited, naming
 * the exit and the last lines of `log`, and once `stopped`, the start's stop, has aborted. `ready`
 * is handed `stopped`, or a signal that never aborts, for a check that waits on a server's answer:
 * a stopped start aborts the check pending then. A check that fails counts as not ready.
 */
function serving(
  what: string,
  child: Subprocess,
  log: string,
  stopped: AbortSignal | undefined,
  ready: (signal: AbortSignal) => Promise<boolean>
): () => Promise<boolean> {
  const checks = stopped ?? new AbortController().signal;
  return async () => {
    const ended = exitOf(what, child, log, TAIL_LINES);
    if (ended !== undefined) throw new Error(ended);
    if (checks.aborted) throw new Error(`${what} was not ready: its wait was stopped`);
    return await ready(checks).catch(() => false);
  };
}

const StatusSchema = z.object({ status: z.string() });
const JszSchema = z.object({
  account_details: z
    .array(z.object({ stream_detail: z.array(z.object({ name: z.string() })).optional() }))
    .optional(),
});

/** `url`'s JSON answer read with `schema`; undefined when it answers no 2xx or another shape. The
 *  read ends at 2 s, or when `signal` aborts. */
async function getJson<T>(
  url: string,
  schema: z.ZodType<T>,
  signal: AbortSignal
): Promise<T | undefined> {
  const response = await fetch(url, {
    signal: AbortSignal.any([signal, AbortSignal.timeout(2_000)]),
  });
  if (!response.ok) return undefined;
  const parsed = schema.safeParse(await response.json());
  return parsed.success ? parsed.data : undefined;
}

/**
 * Asks `child` to stop with `signal` — the one that process takes as a stop request — and kills
 * it once the grace has passed.
 */
export async function stopProcess(child: Subprocess, signal: "SIGTERM" | "SIGINT"): Promise<void> {
  child.kill(signal);
  const timer = setTimeout(() => child.kill("SIGKILL"), STOP_GRACE_MS);
  await child.exited;
  clearTimeout(timer);
}

/**
 * Starts natsd (JetStream on) and the listener on loopback ports, and resolves once the
 * listener's /healthz answers healthy and natsd holds the `ENVOY_NOTIFICATIONS` stream. Throws,
 * naming why, when `LEGION_ENVOY_STACK_BIN` is nonempty but does not name an absolute directory
 * with both binaries as regular files, `go` is missing for a local build, a build fails or
 * either process does not come up. The NATS server runs with no authorization at all, so every
 * client may do anything, and the listener holds the grant this checkout's
 * `infra/core.ListenerPermissions` renders, which answers every registration `consumer`.
 *
 * `options.listenerEnv` is merged over the listener's own environment, which is how a caller
 * shortens the session windows the session states are judged by.
 *
 * The stack works in `options.work`, which the caller reserved with
 * {@link useEnvoyStackDirectory}: `stop` leaves it, and the fixture removes it once the file
 * that reserved it is done, whether or not the stack ever reached `stop`.
 *
 * `options.signal`, aborted while the start runs, stops it: the build or the wait it is in ends,
 * each process it started is stopped, and it rejects. An abort after it resolved changes nothing.
 *
 * No port is free between its choice and its server's bind. natsd takes no socket, so it binds
 * ports the kernel chooses (`-p -1 -m -1`, nats-server's RANDOM_PORT) and the stack reads them
 * from natsd's own log; the listener serves on a socket the stack holds ({@link startOnHeldPort}).
 */
export async function startEnvoyStack(options: EnvoyStackOptions): Promise<EnvoyStack> {
  const { PATH = "" } = process.env;
  const work = options.work;
  const processes: Subprocess[] = [];
  // natsd is stopped last, after the listener: a restart leaves the newest natsd at the end of
  // `processes`, behind the listener started before it, and a listener stopped after its bus
  // would log a reconnect it never needed.
  const natsProcesses = new Set<Subprocess>();
  const stop = async () => {
    const order = [...processes].reverse();
    for (const child of order.filter((one) => !natsProcesses.has(one))) {
      await stopProcess(child, "SIGTERM");
    }
    for (const child of order.filter((one) => natsProcesses.has(one))) {
      await stopProcess(child, "SIGTERM");
    }
  };
  // Left out when unset: claude-envoy compiles this file with exactOptionalPropertyTypes.
  const stopping = options.signal === undefined ? {} : { signal: options.signal };
  try {
    let bin: string;
    if (LEGION_ENVOY_STACK_BIN) {
      bin = LEGION_ENVOY_STACK_BIN;
      const setting = `LEGION_ENVOY_STACK_BIN=${JSON.stringify(bin)}`;
      if (!path.isAbsolute(bin)) throw new Error(`${setting} names no absolute directory`);
      const missing = ["natsd", "listener"].filter(
        (binary) => statSync(path.join(bin, binary), { throwIfNoEntry: false })?.isFile() !== true
      );
      if (missing.length > 0) {
        throw new Error(`${setting} holds no ${missing.join(" and no ")} as a regular file`);
      }
    } else {
      bin = path.join(work, "bin");
      await buildGoBinaries({
        bin,
        packages: ["./internal/testnats/cmd/natsd", "./cmd/listener"],
        stack: "Envoy",
        binaries: "natsd and the listener",
        ...stopping,
      });
    }
    const natsHome = path.join(work, "nats-home");
    const listenerHome = path.join(work, "listener-home");
    mkdirSync(natsHome);
    mkdirSync(listenerHome);
    const natsLog = path.join(work, "natsd.log");
    const natsStore = path.join(work, "nats-store");
    // -1 is nats-server's RANDOM_PORT: natsd binds client (-p) and monitoring (-m) ports the
    // kernel chooses, and logs them. A -p of 0 would mean the default 4222, and an -m of 0 no
    // monitoring at all. A restart is given the ports the first start bound instead
    // ({@link EnvoyStack.restartNats}), so every client of the stack finds the bus where it was.
    /** natsd on client port `client` and monitoring port `monitoring`, on the stack's one store. */
    const spawnNats = (client: string, monitoring: string): Subprocess => {
      const server = startServer({
        command: [path.join(bin, "natsd"), "-p", client, "-m", monitoring, "-store_dir", natsStore],
        env: { ...bunCacheOff, PATH, HOME: natsHome },
        log: natsLog,
      });
      processes.push(server);
      natsProcesses.add(server);
      return server;
    };
    let natsd = spawnNats("-1", "-1");
    // natsd, the listener and natsd's ENVOY_NOTIFICATIONS stream are given no deadline of their
    // own: the time from spawn to serving is the host's speed. Under 131 busy loops (the 96 rung)
    // on two CPUs, over 20 starts in the Job infra-1580-krows-st-vbknv of the cluster's `builds`
    // namespace (row A at 35.0 s against the calibration's 31.2 s), natsd took up to 2 699.19 ms,
    // the stream 394.97 ms and the listener 10 101.91 ms. Each waits through `until`, which ends
    // at its row's deadline, the one the command's `--timeout` sets.
    await until(
      "natsd to answer healthy",
      serving("natsd", natsd, natsLog, options.signal, async (signal) => {
        const reported = natsdAddresses(natsLog);
        if (reported === undefined) return false;
        return (
          (await getJson(`http://${reported.monitor}/healthz`, StatusSchema, signal))?.status ===
          "ok"
        );
      })
    );
    // Ready means natsd reported both addresses, and its log only grows.
    const addresses = natsdAddresses(natsLog);
    if (addresses === undefined) throw new Error(`natsd reported no ports: ${tail(natsLog, 10)}`);
    const natsHostPort = addresses.client;
    const natsUrl = `nats://${natsHostPort}`;
    const monitor = `http://${addresses.monitor}`;
    /** Resolves once `server`, the natsd running now, holds the listener's stream. */
    const awaitStream = (server: Subprocess) =>
      until(
        "natsd to hold the ENVOY_NOTIFICATIONS stream",
        serving("natsd", server, natsLog, options.signal, async (signal) => {
          const jsz = await getJson(`${monitor}/jsz?streams=true`, JszSchema, signal);
          return (jsz?.account_details ?? []).some((account) =>
            (account.stream_detail ?? []).some((stream) => stream.name === "ENVOY_NOTIFICATIONS")
          );
        })
      );

    const listenerLog = path.join(work, "listener.log");
    const { child: listener, port: listenerPort } = await startOnHeldPort(
      "listener",
      "ENVOY_LISTEN_FD",
      options.portChosen,
      (port) => ({
        command: [path.join(bin, "listener")],
        // The caller's environment last, so a test may replace a setting of the stack's own.
        env: {
          PATH,
          HOME: listenerHome,
          // With ENVOY_LISTEN_FD these name the held socket's address, which the listener checks.
          PORT: String(port),
          ENVOY_LISTEN_HOST: "127.0.0.1",
          ENVOY_MACHINE_ID: `envoy-stack-${process.pid}`,
          NATS_URLS: natsUrl,
          ...options.listenerEnv,
        },
        log: listenerLog,
      })
    );
    processes.push(listener);
    const envoyUrl = `http://127.0.0.1:${listenerPort}`;
    await until(
      "the listener to answer healthy",
      serving(
        "the listener",
        listener,
        listenerLog,
        options.signal,
        async (signal) =>
          (await getJson(`${envoyUrl}/healthz`, StatusSchema, signal))?.status === "healthy"
      )
    );
    await awaitStream(natsd);
    const exited = () =>
      exitOf("natsd", natsd, natsLog, TAIL_LINES) ??
      exitOf("the listener", listener, listenerLog, TAIL_LINES);
    // A stop that came as the last wait answered: what started is stopped all the same.
    if (options.signal?.aborted === true) throw new Error("the Envoy stack's start was stopped");
    // The ports the first start bound, which a restart binds again.
    const clientPort = addresses.client.slice(addresses.client.lastIndexOf(":") + 1);
    const monitorPort = addresses.monitor.slice(addresses.monitor.lastIndexOf(":") + 1);
    const restartNats = async (downMs: number): Promise<void> => {
      await stopProcess(natsd, "SIGTERM");
      await Bun.sleep(downMs);
      natsd = spawnNats(clientPort, monitorPort);
      await until(
        "natsd to answer healthy again",
        serving(
          "natsd",
          natsd,
          natsLog,
          options.signal,
          async (signal) =>
            (await getJson(`${monitor}/healthz`, StatusSchema, signal))?.status === "ok"
        )
      );
      await awaitStream(natsd);
    };
    return { envoyUrl, natsUrl, natsHostPort, monitorUrl: monitor, exited, restartNats, stop };
  } catch (error) {
    await stop();
    throw error;
  }
}

/**
 * Starts a stack ({@link startEnvoyStack}) and keeps the start with its stop, for a live
 * describe: its `beforeAll` starts the stack and awaits `started`, and its `afterAll` calls
 * `stop`. A `beforeAll` that gave up on the start, or that its guard cut off, leaves the start
 * running and the stack unset, and `stop` aborts the start, which ends the build or the wait it
 * is in, stops what it started and rejects. A start that resolved is stopped. So nothing the
 * start began runs on past the describe.
 */
export function startStoppableEnvoyStack(options: Omit<EnvoyStackOptions, "signal">): {
  readonly started: Promise<EnvoyStack>;
  stop(): Promise<void>;
} {
  const stopStart = new AbortController();
  const started = startEnvoyStack({ ...options, signal: stopStart.signal });
  return {
    started,
    stop: async () => {
      stopStart.abort();
      const stack = await started.catch(() => undefined);
      await stack?.stop();
    },
  };
}

/**
 * The client and monitoring addresses natsd reports in `log` once it has bound them and is ready,
 * each as `127.0.0.1:<port>`, or undefined before then. It logs the ports it bound, which are the
 * kernel's choice, "Starting http monitor on 127.0.0.1:<port>" and "Listening for client
 * connections on 127.0.0.1:<port>", and then "Server is ready", so a log that holds that last line
 * holds both addresses whole.
 */
function natsdAddresses(log: string): { client: string; monitor: string } | undefined {
  // startServer creates the log before natsd starts, so it is there to read.
  const text = readFileSync(log, "utf8");
  if (!text.includes("Server is ready")) return undefined;
  const client = /Listening for client connections on (\S+:\d+)/.exec(text)?.[1];
  const monitor = /Starting http monitor on (\S+:\d+)/.exec(text)?.[1];
  return client === undefined || monitor === undefined ? undefined : { client, monitor };
}
