import { afterEach, describe, expect, test } from "bun:test";
import { chmodSync, existsSync, readdirSync, writeFileSync } from "node:fs";
import * as path from "node:path";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { timeLeft } from "@legion/test-fixtures/wait";
import { connectedClients } from "../../test/nats-server";

/**
 * A stand-in NATS monitor on 127.0.0.1: its first /connz request is answered with `first` (none
 * when `first` is undefined, so that request is held too), and every later request is held until
 * its client cuts it. `held` resolves at the first request it holds; `requests` counts them all.
 */
function standInMonitor(first: string[] | undefined): {
  readonly address: string;
  readonly held: Promise<void>;
  requests(): number;
  stop(): void;
} {
  const { promise: held, resolve: holding } = Promise.withResolvers<void>();
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      requests += 1;
      if (requests === 1 && first !== undefined) {
        return Response.json({ connections: first.map((name, i) => ({ cid: i + 1, name })) });
      }
      holding();
      const { promise, resolve } = Promise.withResolvers<Response>();
      request.signal.addEventListener("abort", () => resolve(new Response(null, { status: 499 })), {
        once: true,
      });
      return promise;
    },
  });
  return {
    address: `127.0.0.1:${server.port}`,
    held,
    requests: () => requests,
    stop: () => server.stop(true),
  };
}

describe("connectedClients", () => {
  const monitors: { stop(): void }[] = [];
  afterEach(() => {
    for (const monitor of monitors.splice(0)) monitor.stop();
  });

  // The path every stop takes when a client was left open and no caller named it: the read polls
  // until its window ends, and the window cuts the poll in flight. The earlier poll's answer is
  // the read's answer, so the client is named, not lost to a stop that says only that its clients
  // "could not be read".
  test("a poll the window cuts after an earlier poll answered gives that answer", async () => {
    const monitor = standInMonitor(["stray-client"]);
    monitors.push(monitor);
    const window = new AbortController();
    const read = connectedClients(monitor.address, window.signal, []);
    await monitor.held;
    window.abort();
    expect(await read).toEqual(["stray-client"]);
  });

  test("a first poll the window cuts throws, since nothing was read", async () => {
    const monitor = standInMonitor(undefined);
    monitors.push(monitor);
    const window = new AbortController();
    const read = connectedClients(monitor.address, window.signal, []);
    await monitor.held;
    window.abort();
    await expect(read).rejects.toThrow();
  });

  // The read ends on its first answer, since the server's clients are exactly the ones left open.
  // A read that polled again would have its second poll held; the window is aborted at that hold,
  // so such a read still returns, and the count of requests the stand-in saw tells the two apart.
  test("a read ends at its first answer when the server's clients are the ones left open", async () => {
    const monitor = standInMonitor(["leftover-client"]);
    monitors.push(monitor);
    const window = new AbortController();
    void monitor.held.then(() => window.abort());
    expect(await connectedClients(monitor.address, window.signal, ["leftover-client"])).toEqual([
      "leftover-client",
    ]);
    expect(monitor.requests()).toBe(1);
  });
});

/** What the stand-in docker CLI prints on stderr when it refuses a removal. */
const REMOVAL_REFUSAL = "the stand-in docker refused this removal";

/**
 * The child a stop row runs: it starts a server of the helper, stops it once for each entry of
 * NATS_STOP_CASE's `stops` (the clients that stop names as left open), and prints one JSON line:
 * the server's name, whether its configuration directory and the stand-in's container held
 * anything once it had started, and each stop's error message, or null. The server runs in a
 * child because Bun looks a program up on the PATH its process started with, so a stand-in docker
 * put first on the test's own PATH would never run.
 */
const STOPS_CHILD = `import { existsSync, readdirSync } from "node:fs";
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServer,
} from ${JSON.stringify(path.join(import.meta.dir, "../../test/nats-server.ts"))};
const { configs, container, stops } = JSON.parse(process.env.NATS_STOP_CASE);
const server = natsServer(configs);
await server.start(natsHookDeadline(NATS_START_HOOK_MS));
const started = { configs: readdirSync(configs).length > 0, container: existsSync(container) };
const errors = [];
for (const leftOpen of stops) {
  const stop = server.stop(natsHookDeadline(NATS_STOP_HOOK_MS), leftOpen);
  errors.push(await stop.then(() => null, (error) => error.message));
}
console.log(JSON.stringify({ name: server.name, started, errors }));
`;

describe("a NatsServer's stop", () => {
  const makeDirectory = temporaryDirectories("nats-server-stop");
  const monitors: { stop(): void }[] = [];
  afterEach(() => {
    for (const monitor of monitors.splice(0)) monitor.stop();
  });

  /**
   * Runs {@link STOPS_CHILD} with a stand-in docker CLI first on its PATH, stopping the server once
   * for each entry of `stops`. The stand-in's `run` makes the container, the file `container`,
   * which its `rm` removes, or, with `refuses`, leaves while it exits 1 printing
   * {@link REMOVAL_REFUSAL}. Its `logs` says the server is ready, and its `port` names `monitor`,
   * so each stop reads the server's clients there. `configs` is the directory the server writes its
   * configuration file in. The child is killed at the row's deadline.
   */
  async function runStops(
    monitor: string,
    removal: "removes" | "refuses",
    stops: readonly (readonly string[])[]
  ) {
    const docker = makeDirectory();
    const configs = makeDirectory();
    const container = path.join(docker, "container");
    const rm =
      removal === "removes" ? 'rm -f "$here/container"' : `echo "${REMOVAL_REFUSAL}" >&2; exit 1`;
    const cli = path.join(docker, "docker");
    writeFileSync(
      cli,
      `#!/bin/sh
here=$(dirname "$0")
case "$1" in
  run) : >"$here/container" ;;
  logs) echo "Server is ready" >&2 ;;
  port) echo "${monitor}" ;;
  rm) ${rm} ;;
esac
`
    );
    chmodSync(cli, 0o755);
    const child = Bun.spawn([process.execPath, "-e", STOPS_CHILD], {
      env: {
        ...process.env,
        PATH: `${docker}${path.delimiter}${process.env.PATH ?? ""}`,
        NATS_STOP_CASE: JSON.stringify({ configs, container, stops }),
      },
      stdout: "pipe",
      stderr: "pipe",
      timeout: Math.max(1, Math.floor(timeLeft())),
      killSignal: "SIGKILL",
    });
    const [stdout, stderr, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    if (code !== 0) {
      throw new Error(
        `the stops' child exited ${code} (${child.signalCode ?? "no signal"}): ${stderr}`
      );
    }
    const result = JSON.parse(stdout) as {
      readonly name: string;
      readonly started: { readonly configs: boolean; readonly container: boolean };
      readonly errors: readonly (string | null)[];
    };
    return { ...result, configs, container };
  }

  // The first stop retires the monitor's address before its removal can let Docker publish another
  // server there. A second stop that read it again would poll the stand-in, which holds every
  // request after its first, so the count of requests it saw tells the two apart.
  test("a second stop reads no monitor address the first stop retired", async () => {
    const monitor = standInMonitor([]);
    monitors.push(monitor);
    const { errors } = await runStops(monitor.address, "removes", [[], []]);
    expect(errors).toEqual([null, null]);
    expect(monitor.requests()).toBe(1);
  });

  // Nothing serves the monitor's address, so the stop's first read of its clients fails.
  test("a stop whose first read of the clients fails removes the container and its configuration", async () => {
    const { name, started, errors, configs, container } = await runStops(
      new URL(refusingOrigin()).host,
      "removes",
      [[]]
    );
    expect(started).toEqual({ configs: true, container: true });
    expect(errors[0]).toContain(name);
    expect(existsSync(container)).toBe(false);
    expect(readdirSync(configs)).toEqual([]);
  });

  // The client is named as left open, so the read ends at its first answer with the client still
  // connected, and the stop has a leak to report as well as the refused removal.
  test("a refused removal is the error of a stop that found a client still connected", async () => {
    const monitor = standInMonitor(["stray-client"]);
    monitors.push(monitor);
    const { errors, configs } = await runStops(monitor.address, "refuses", [["stray-client"]]);
    expect(errors[0]).toContain(REMOVAL_REFUSAL);
    expect(errors[0]).not.toContain("stray-client");
    expect(monitor.requests()).toBe(1);
    expect(readdirSync(configs)).toEqual([]);
  });

  test("a refused removal is the error of a stop whose read of the clients failed", async () => {
    const { errors, configs } = await runStops(new URL(refusingOrigin()).host, "refuses", [[]]);
    expect(errors[0]).toContain(REMOVAL_REFUSAL);
    expect(readdirSync(configs)).toEqual([]);
  });
});
