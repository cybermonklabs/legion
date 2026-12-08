import { existsSync, readFileSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { connect, type NatsConnection } from "nats";
import { NATS_START_HOOK_MS, NATS_STOP_HOOK_MS, natsHookDeadline, natsServer } from "./nats-server";

// Bun resolves docker from its starting PATH, so the row starts this child with its wrapper
// first. One front holds the monitor address across both stops: it relays to the real monitor
// (or answers 503), then answers as another server's monitor after the first stop.

export type StopProbeScenario = "leak" | "read-error" | "remove-error";

/** What the front answers: the real monitor's answer, a 503, or another server's /connz. */
type FrontPhase = "real" | "error503" | "foreign";

/** A stop's promise, settled: `ok` when it resolved, else the message of what it threw. */
export type StopOutcome = { readonly ok: true } | { readonly ok: false; readonly message: string };

/**
 * One `docker logs <name>` of the real docker, never the wrapper, as it ended: `exit` is null when
 * the read was killed at the row's time.
 */
export interface ContainerRead {
  readonly command: string;
  readonly exit: number | null;
  readonly stdout: string;
  readonly stderr: string;
}

/** The container and its configuration file, read after a stop. */
interface AfterStop {
  readonly container: ContainerRead;
  readonly configExists: boolean;
}

/** What a probe that ran to its end saw. */
export interface StopProbeResult {
  /** The container's name, which the child also wrote to `<state>/target` before the start. */
  name: string;
  /** The server's configuration file. */
  config: string;
  first: StopOutcome;
  later: StopOutcome;
  /** The requests the front took in each phase. */
  requests: Record<FrontPhase, number>;
  /** What the real `docker port <name> 8222/tcp` printed, as the wrapper recorded it, or null. */
  monitor: string | null;
  /** The real monitor's first /connz answer the front relayed, or null. */
  connz: string | null;
  afterFirst: AfterStop;
  afterLater: AfterStop;
  /** How many `docker rm -f -v <name>` calls reached the wrapper. */
  removals: number;
}

/**
 * The child's report: what it saw, or, when something other than the two stops threw, the message
 * of what threw beside whatever it had reached by then.
 */
export type StopProbeReport =
  | (StopProbeResult & { readonly failure?: undefined })
  | (Partial<StopProbeResult> & { readonly failure: string });

/** The client a scenario leaves connected, which the first stop is told was left open. */
const LEFTOVER = "leftover-client";

/** The client another server's monitor lists. */
const FOREIGN = "foreign-client";

function reason(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function variable(env: NodeJS.ProcessEnv, name: string): string {
  const value = env[name];
  if (value === undefined || value === "") throw new Error(`${name} is not set`);
  return value;
}

function scenarioNamed(argument: string | undefined): StopProbeScenario {
  if (argument === "leak" || argument === "read-error" || argument === "remove-error") {
    return argument;
  }
  throw new Error(`the scenario is one of leak, read-error and remove-error, not ${argument}`);
}

/** The outcome of a stop, which this never throws. */
async function settle(stop: Promise<void>): Promise<StopOutcome> {
  try {
    await stop;
    return { ok: true };
  } catch (error) {
    return { ok: false, message: reason(error) };
  }
}

/** The front the stops read, bound once for the child's whole life on a port the kernel chose. */
interface Front {
  readonly requests: Readonly<Record<FrontPhase, number>>;
  connz(): string | null;
  /** Answers every later request as another server's monitor would. */
  answerForeign(): void;
  stop(): Promise<void>;
}

function startFront(state: string, phase: FrontPhase): Front {
  const requests: Record<FrontPhase, number> = { real: 0, error503: 0, foreign: 0 };
  let connz: string | null = null;
  let answering = phase;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const current = answering;
      requests[current] += 1;
      if (current === "error503") {
        return new Response("the stop probe's front answers 503", { status: 503 });
      }
      if (current === "foreign") {
        return Response.json({ connections: [{ cid: 1, name: FOREIGN }] });
      }
      try {
        const monitor = readFileSync(path.join(state, "monitor"), "utf8").split("\n")[0];
        const { pathname, search } = new URL(request.url);
        const answer = await fetch(`http://${monitor}${pathname}${search}`, {
          signal: request.signal,
        });
        const body = await answer.text();
        if (pathname === "/connz") connz ??= body;
        return new Response(body, { status: answer.status });
      } catch (error) {
        return new Response(
          `the stop probe's front could not read the real monitor: ${reason(error)}`,
          {
            status: 502,
          }
        );
      }
    },
  });
  writeFileSync(path.join(state, "front"), `127.0.0.1:${server.port}\n`);
  return {
    requests,
    connz: () => connz,
    answerForeign: () => {
      answering = "foreign";
    },
    stop: () => server.stop(true),
  };
}

/** Reads the container with the real docker, killed at `deadline`, and whether `config` exists. */
async function readAfterStop(
  docker: string,
  name: string,
  config: string,
  deadline: number
): Promise<AfterStop> {
  const command = [docker, "logs", name];
  const read = Bun.spawn(command, {
    stdout: "pipe",
    stderr: "pipe",
    timeout: Math.max(1, Math.ceil(deadline - performance.now())),
    killSignal: "SIGKILL",
  });
  const [stdout, stderr] = await Promise.all([
    new Response(read.stdout).text(),
    new Response(read.stderr).text(),
    read.exited,
  ]);
  return {
    container: { command: command.join(" "), exit: read.exitCode, stdout, stderr },
    configExists: existsSync(config),
  };
}

/** What the wrapper recorded of the real monitor's `docker port`, or null. */
function recordedMonitor(state: string | undefined): string | null {
  if (state === undefined) return null;
  const file = path.join(state, "monitor");
  return existsSync(file) ? readFileSync(file, "utf8") : null;
}

/**
 * Starts the server, stops it, reads it, stops it again and reads it again, as the scenario
 * says. It calls `stop` at most twice on every path and removes no container of its own: a
 * container a failed probe leaves is the row's to remove.
 */
async function probe(
  argument: string | undefined,
  env: NodeJS.ProcessEnv
): Promise<StopProbeReport> {
  const started = performance.now();
  let report: StopProbeReport;
  const reached: Partial<StopProbeResult> = {};
  let state: string | undefined;
  let front: Front | undefined;
  let leftover: NatsConnection | undefined;
  const seen = () => ({
    requests: { ...(front?.requests ?? { real: 0, error503: 0, foreign: 0 }) },
    monitor: recordedMonitor(state),
    connz: front?.connz() ?? null,
  });
  try {
    const scenario = scenarioNamed(argument);
    state = variable(env, "NATS_STOP_PROBE_STATE");
    const docker = variable(env, "NATS_STOP_PROBE_DOCKER");
    const directory = variable(env, "NATS_STOP_PROBE_DIRECTORY");
    const rowMs = Number(variable(env, "NATS_STOP_PROBE_ROW_MS"));
    if (!Number.isFinite(rowMs) || rowMs <= 0) {
      throw new Error(`NATS_STOP_PROBE_ROW_MS is no positive number of milliseconds: ${rowMs}`);
    }
    const rowDeadline = started + rowMs;
    front = startFront(state, scenario === "read-error" ? "error503" : "real");
    const server = natsServer(directory);
    const name = server.name;
    const config = path.join(directory, `${name}.conf`);
    reached.name = name;
    reached.config = config;
    writeFileSync(path.join(state, "target"), `${name}\n`);
    await server.start(natsHookDeadline(NATS_START_HOOK_MS));
    if (scenario !== "read-error") {
      leftover = await connect({
        servers: [server.url],
        name: LEFTOVER,
        maxReconnectAttempts: -1,
        reconnectTimeWait: 50,
      });
      if (scenario === "remove-error") writeFileSync(path.join(state, "fail-first-removal"), "");
    }
    const first = await settle(
      server.stop(natsHookDeadline(NATS_STOP_HOOK_MS), scenario === "read-error" ? [] : [LEFTOVER])
    );
    reached.first = first;
    const afterFirst = await readAfterStop(docker, name, config, rowDeadline);
    reached.afterFirst = afterFirst;
    if (scenario === "leak") {
      await leftover?.close();
      leftover = undefined;
    }
    front.answerForeign();
    // `leftOpen` names the foreign client only so that a stop which reads the front again ends
    // that read at once rather than at its bound.
    const later = await settle(server.stop(natsHookDeadline(NATS_STOP_HOOK_MS), [FOREIGN]));
    reached.later = later;
    const afterLater = await readAfterStop(docker, name, config, rowDeadline);
    reached.afterLater = afterLater;
    const removal = `rm -f -v ${name}`;
    const removals = readFileSync(path.join(state, "calls"), "utf8")
      .split("\n")
      .filter((call) => call === removal).length;
    reached.removals = removals;
    report = { name, config, first, later, afterFirst, afterLater, removals, ...seen() };
  } catch (error) {
    report = { ...reached, ...seen(), failure: reason(error) };
  } finally {
    const closed = await Promise.allSettled([leftover?.close(), front?.stop()]);
    for (const close of closed) {
      if (close.status === "rejected") {
        report = { ...reached, ...seen(), failure: reason(close.reason) };
      }
    }
  }
  return report;
}

if (import.meta.main) {
  console.log(JSON.stringify(await probe(process.argv[2], process.env)));
}
