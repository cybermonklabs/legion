import { afterEach, beforeAll, expect, test } from "bun:test";
import { existsSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { hostTool } from "@legion/test-fixtures/host-tools";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";

import type { HarnessListener } from "../harness-listeners";
import { type Stack, startStacks, stopStacks } from "../harness-pool";
import { stacksVariable } from "../harness-ports";
import type { DispatchProcess } from "../harness-processes";
import { startHarness } from "../harness-start";
import {
  controlPortVariable,
  killProcess,
  restoreProcesses,
  startProcess,
  stopProcess,
} from "../process-control";
import { eventually, rowLimit, watch } from "./bounded-subprocess";

// Drives the stack pool's two-process control server (`e2e/harness-pool.ts`, `e2e/harness-start.ts`,
// `e2e/process-control.ts`) over the real round-robin proxy and two small stand-in listeners on
// kept ports (`held-port.py keep`). Each stand-in prints the same listening report as Dispatch and
// answers `/healthz` and `/info`, so every row tests real process-group signals, kept sockets,
// readiness waits, proxy ordering and unexpected-exit reporting without building Go or Postgres.

const heldPortScript = fileURLToPath(
  new URL("../../../../scripts/e2e/lib/held-port.py", import.meta.url)
);
const proxyScript = fileURLToPath(new URL("../round-robin-proxy.ts", import.meta.url));
const python3 = hostTool("python3") ?? "python3";
const node = hostTool("node") ?? "node";

afterEach(async () => {
  await stopStacks(false);
});

const scriptsDir = temporaryDirectory("harness-control-scripts-");
const makeWorkDir = temporaryDirectories("harness-control-work-");

restoreEnvironment([
  controlPortVariable,
  stacksVariable,
  "TEST_PARALLEL_INDEX",
  "DISPATCH_E2E_REUSE_SERVERS",
]);
const launcherPath = join(scriptsDir, "launch-standin.sh");
const standInPath = join(scriptsDir, "standin.mjs");

beforeAll(() => {
  writeFileSync(
    launcherPath,
    [
      "#!/usr/bin/env bash",
      "set -euo pipefail",
      `exec ${JSON.stringify(python3)} ${JSON.stringify(heldPortScript)} exec \\`,
      '  --from "$DISPATCH_E2E_LISTEN_FROM" \\',
      "  --fd-env DISPATCH_LISTEN_FD \\",
      '  --env "DISPATCH_PORT={port}" \\',
      `  -- ${JSON.stringify(node)} ${JSON.stringify(standInPath)}`,
      "",
    ].join("\n"),
    { mode: 0o755 }
  );

  writeFileSync(
    standInPath,
    `import { existsSync, renameSync, watch, writeFileSync } from "node:fs";
import http from "node:http";
import { dirname } from "node:path";
const fd = Number(process.env.DISPATCH_LISTEN_FD);
const port = Number(process.env.DISPATCH_PORT);
const name = process.env.STANDIN_NAME ?? "unknown";
const webDist = process.env.DISPATCH_E2E_SERVER_WEB_DIST ?? null;
const settleDelay = process.env.DISPATCH_TEST_SETTLE_DELAY ?? null;
const createStaged = process.env.DISPATCH_TEST_CREATE_STAGED ?? null;
const declarationPeriod = process.env.DISPATCH_TEST_DECLARATION_PERIOD ?? null;
const processHeartbeat = process.env.DISPATCH_TEST_PROCESS_HEARTBEAT ?? null;
const healthGate = process.env.STANDIN_HEALTH_GATE ?? "";
const healthChecked = process.env.STANDIN_HEALTH_CHECKED ?? "";
const termSeen = process.env.STANDIN_TERM_SEEN ?? "";
const termRelease = process.env.STANDIN_TERM_RELEASE ?? "";
const proxyPort = process.env.DISPATCH_E2E_PORT ?? "";

let checkedWritten = false;
const server = http.createServer((req, res) => {
  const url = new URL(req.url ?? "/", "http://127.0.0.1");
  if (url.pathname === "/healthz") {
    if (healthChecked !== "" && !checkedWritten) {
      checkedWritten = true;
      const tmp = healthChecked + ".tmp." + process.pid;
      writeFileSync(tmp, String(process.pid) + "\\n");
      renameSync(tmp, healthChecked);
    }
    if (healthGate !== "" && !existsSync(healthGate)) {
      res.writeHead(503, { "Content-Type": "text/plain" });
      res.end("not ready");
      return;
    }
    res.writeHead(200, { "Content-Type": "text/plain" });
    res.end("ok");
    return;
  }
  res.writeHead(200, { "Content-Type": "application/json" });
  res.end(
    JSON.stringify({ createStaged, declarationPeriod, name, pid: process.pid, port, processHeartbeat, settleDelay, webDist })
  );
});

let stopping = false;
process.on("SIGTERM", async () => {
  if (stopping) return;
  stopping = true;
  if (termSeen !== "" && proxyPort !== "") {
    let proxyAnswered = null;
    try {
      const response = await fetch("http://127.0.0.1:" + proxyPort + "/info", {
        headers: { "X-Dispatch-E2E-Process": name },
        signal: AbortSignal.timeout(3000),
      });
      const body = await response.json();
      proxyAnswered = body.name ?? null;
    } catch (error) {
      proxyAnswered = "error:" + String(error);
    }
    const tmp = termSeen + ".tmp." + process.pid;
    writeFileSync(tmp, JSON.stringify({ pid: process.pid, proxyAnswered }));
    renameSync(tmp, termSeen);
  }
  if (termRelease !== "" && !existsSync(termRelease)) {
    const { promise, resolve } = Promise.withResolvers();
    const watcher = watch(dirname(termRelease), () => {
      if (existsSync(termRelease)) resolve();
    });
    if (existsSync(termRelease)) resolve();
    await promise;
    watcher.close();
  }
  server.close();
  process.exit(0);
});

server.listen({ fd }, () => {
  console.error(\`msg="dispatch: listening" addr=127.0.0.1:\${port}\`);
});
`
  );
});

function processAlive(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

interface StandInInfo {
  readonly name: DispatchProcess;
  readonly pid: number;
  readonly port: number;
  readonly webDist: string | null;
  /** The `DISPATCH_TEST_SETTLE_DELAY` the stand-in was started with, as run-server.sh reads it. */
  readonly settleDelay: string | null;
  /** The `DISPATCH_TEST_CREATE_STAGED` the stand-in was started with, as run-server.sh reads it. */
  readonly createStaged: string | null;
  /** The `DISPATCH_TEST_DECLARATION_PERIOD` the stand-in was started with, as run-server.sh reads
   *  it. */
  readonly declarationPeriod: string | null;
  /** The `DISPATCH_TEST_PROCESS_HEARTBEAT` the stand-in was started with, as run-server.sh reads
   *  it. */
  readonly processHeartbeat: string | null;
}

async function infoFrom(proxyPort: string, target: DispatchProcess): Promise<StandInInfo> {
  const response = await fetch(`http://127.0.0.1:${proxyPort}/info`, {
    headers: { "X-Dispatch-E2E-Process": target },
  });
  expect(response.status).toBe(200);
  return (await response.json()) as StandInInfo;
}

interface StandInEnv {
  readonly a?: Readonly<Record<string, string>>;
  readonly b?: Readonly<Record<string, string>>;
}

function twoProcessStandIns(extra: StandInEnv = {}): readonly HarnessListener[] {
  const heldAhead = {
    keeperEnv: "DISPATCH_E2E_LISTEN_FROM",
    portEnv: "DISPATCH_E2E_SERVER_PORT",
  } as const;
  return [
    {
      argv: ["bun", proxyScript],
      bootMs: 30_000,
      deployed: false,
      env: { DISPATCH_E2E_PROCESSES: "2" },
      id: "round-robin-proxy",
      key: "dispatch",
      name: "the round-robin proxy",
      report: /^round-robin proxy on http:\/\/127\.0\.0\.1:(\d+) for /,
    },
    {
      argv: ["bash", launcherPath],
      bootMs: 30_000,
      deployed: false,
      env: { STANDIN_NAME: "a", ...extra.a },
      health: "/healthz",
      heldAhead,
      id: "dispatch-a",
      key: "dispatchA",
      name: "Dispatch A",
      report: /msg="dispatch: listening" addr=127\.0\.0\.1:(\d+)(?:\s|$)/,
    },
    {
      argv: ["bash", launcherPath],
      bootMs: 30_000,
      deployed: false,
      env: { STANDIN_NAME: "b", DISPATCH_E2E_SERVER_WEB_DIST: "/initial/web-dist-b", ...extra.b },
      health: "/healthz",
      heldAhead,
      id: "dispatch-b",
      key: "dispatchB",
      name: "Dispatch B",
      report: /msg="dispatch: listening" addr=127\.0\.0\.1:(\d+)(?:\s|$)/,
    },
  ];
}

async function bootControlStack(extra: StandInEnv = {}): Promise<Stack> {
  const [stack] = await startStacks(1, {
    env: { DATABASE_URL: "postgres://stand-in.invalid/none" },
    listeners: twoProcessStandIns(extra),
  });
  expect(stack.env[controlPortVariable]).toMatch(/^[1-9][0-9]*$/);
  process.env[stacksVariable] = JSON.stringify([stack.env]);
  process.env.TEST_PARALLEL_INDEX = "0";
  return stack;
}

test(
  "stop answers once the process has exited, and the proxy hears of it before the signal",
  async () => {
    const workDir = makeWorkDir();
    const termSeen = join(workDir, "term-seen.json");
    const termRelease = join(workDir, "term-release");

    try {
      const stack = await bootControlStack({
        a: { STANDIN_TERM_RELEASE: termRelease, STANDIN_TERM_SEEN: termSeen },
      });
      const proxyPort = stack.env.DISPATCH_E2E_PORT;
      const before = await infoFrom(proxyPort, "a");
      expect(before.name).toBe("a");
      expect(processAlive(before.pid)).toBe(true);

      const stopping = stopProcess("a");
      const settled = watch(stopping);

      await eventually(`stand-in A to receive SIGTERM and write ${termSeen}`, () =>
        existsSync(termSeen)
      );
      const seen = JSON.parse(readFileSync(termSeen, "utf8")) as {
        pid: number;
        proxyAnswered: string;
      };
      expect(seen.pid).toBe(before.pid);
      expect(seen.proxyAnswered).toBe("b");
      expect(settled()).toBe(false);
      expect(processAlive(before.pid)).toBe(true);

      writeFileSync(termRelease, "go\n");
      await stopping;
      expect(processAlive(before.pid)).toBe(false);
    } finally {
      if (existsSync(workDir) && !existsSync(termRelease)) {
        writeFileSync(termRelease, "release\n");
      }
    }
  },
  rowLimit("short")
);

test(
  "kill sends SIGKILL without SIGTERM, waits for exit, and leaves the process restorable",
  async () => {
    const workDir = makeWorkDir();
    const termSeen = join(workDir, "term-seen.json");
    // The harness itself rather than the pool's stack, so the row holds the harness's own
    // `firstExit()`, which an exit nobody asked for rejects, and its process control, which the
    // stack's control server runs `/kill` through.
    const harness = await startHarness({
      listeners: twoProcessStandIns({ a: { STANDIN_TERM_SEEN: termSeen } }),
    });
    let reported: string | undefined;
    harness.firstExit().catch((error: Error) => {
      reported = error.message;
    });
    try {
      const control = harness.processControl;
      if (control === undefined) throw new Error("the two stand-ins started no process control");
      const proxyPort = harness.env.DISPATCH_E2E_PORT;
      const before = await infoFrom(proxyPort, "a");
      expect(before.name).toBe("a");
      expect(processAlive(before.pid)).toBe(true);
      const killed = harness.processes.find((entry) => entry.listener.key === "dispatchA");
      expect(killed?.child.pid).toBe(before.pid);

      await control.kill("a");
      expect(processAlive(before.pid)).toBe(false);
      expect(killed?.child.signalCode).toBe("SIGKILL");
      expect(existsSync(termSeen)).toBe(false);
      expect((await infoFrom(proxyPort, "a")).name).toBe("b");
      // The Supervisor reads an exit before `killOne` returns from it, so a report would be here.
      expect(reported).toBeUndefined();

      // Killing an already stopped process is safe, and restore keeps its original socket.
      await control.kill("a");
      await control.restore();
      const restored = await infoFrom(proxyPort, "a");
      expect(restored.name).toBe("a");
      expect(restored.port).toBe(before.port);
      expect(restored.pid).not.toBe(before.pid);
      expect(reported).toBeUndefined();

      // The same promise rejects for an exit nobody asked for, so its silence above is not a
      // dead watch.
      process.kill(restored.pid, "SIGKILL");
      await eventually(
        "the harness to report the unexpected exit of restored Dispatch A",
        () => reported !== undefined
      );
      expect(reported).toBe("Dispatch A exited SIGKILL while the harness was up");
    } finally {
      await harness.stop();
    }
  },
  rowLimit("short")
);

test(
  "start serves on the same kept port and answers once /healthz answers 200",
  async () => {
    const workDir = makeWorkDir();
    const healthGate = join(workDir, "health-gate");
    const healthChecked = join(workDir, "health-checked");
    // Allow initial boot to succeed, then remove the gate before restarting.
    writeFileSync(healthGate, "ready\n");

    const stack = await bootControlStack({
      a: { STANDIN_HEALTH_CHECKED: healthChecked, STANDIN_HEALTH_GATE: healthGate },
    });
    const proxyPort = stack.env.DISPATCH_E2E_PORT;
    const before = await infoFrom(proxyPort, "a");
    expect(before.port).toBe(Number(stack.env.DISPATCH_E2E_PORT_A));

    await stopProcess("a");
    // Remove gate and marker so the restarted process serves 503 on /healthz until released.
    rmSync(healthGate, { force: true });
    rmSync(healthChecked, { force: true });

    const starting = startProcess("a");
    const settled = watch(starting);

    await eventually(`restarted stand-in A to be polled on /healthz`, () =>
      existsSync(healthChecked)
    );
    expect(settled()).toBe(false);
    // Proxy still routes around A until /healthz answers 200.
    expect((await infoFrom(proxyPort, "a")).name).toBe("b");

    writeFileSync(healthGate, "ready\n");
    await starting;

    const after = await infoFrom(proxyPort, "a");
    expect(after.name).toBe("a");
    expect(after.port).toBe(before.port);
    expect(after.pid).not.toBe(before.pid);
  },
  rowLimit("short")
);

test(
  "a stop that was asked for is not reported as an exit while the harness was up",
  async () => {
    const errors: string[] = [];
    const originalError = console.error;
    console.error = (...args: unknown[]) => {
      errors.push(args.map(String).join(" "));
    };
    try {
      const stack = await bootControlStack();
      const proxyPort = stack.env.DISPATCH_E2E_PORT;
      const before = await infoFrom(proxyPort, "a");
      expect(before.name).toBe("a");

      await stopProcess("a");
      expect(processAlive(before.pid)).toBe(false);
      // Let any exit listener settle on the event loop.
      for (let turn = 0; turn < 2; turn++) {
        const { promise, resolve } = Promise.withResolvers<void>();
        setImmediate(resolve);
        await promise;
      }

      expect(errors.filter((line) => line.includes("while the harness was up"))).toEqual([]);
    } finally {
      console.error = originalError;
    }
  },
  rowLimit("short")
);

test(
  "an exit nobody asked for, of a process started again, is reported",
  async () => {
    const errors: string[] = [];
    const originalError = console.error;
    console.error = (...args: unknown[]) => {
      errors.push(args.map(String).join(" "));
    };
    try {
      const stack = await bootControlStack();
      const proxyPort = stack.env.DISPATCH_E2E_PORT;

      await stopProcess("a");
      await startProcess("a");
      const restarted = await infoFrom(proxyPort, "a");
      expect(restarted.name).toBe("a");

      process.kill(restarted.pid, "SIGKILL");
      await eventually("the pool to report the unexpected exit of restarted Dispatch A", () =>
        errors.some((line) => line.includes("Dispatch A exited SIGKILL while the harness was up"))
      );
    } finally {
      console.error = originalError;
    }
  },
  rowLimit("short")
);

test(
  "restore starts a stopped process and puts back the web dist a start overrode",
  async () => {
    const stack = await bootControlStack();
    const proxyPort = stack.env.DISPATCH_E2E_PORT;
    const initialA = await infoFrom(proxyPort, "a");
    const initialB = await infoFrom(proxyPort, "b");
    expect(initialA.webDist).toBeNull();
    expect(initialB.webDist).toBe("/initial/web-dist-b");

    await stopProcess("a");
    await stopProcess("b");
    await startProcess("b", { webDist: "/override/retention-dist" });
    const overriddenB = await infoFrom(proxyPort, "b");
    expect(overriddenB.webDist).toBe("/override/retention-dist");

    await restoreProcesses();
    const restoredA = await infoFrom(proxyPort, "a");
    const restoredB = await infoFrom(proxyPort, "b");
    expect(restoredA.name).toBe("a");
    expect(restoredA.webDist).toBeNull();
    expect(restoredB.name).toBe("b");
    expect(restoredB.webDist).toBe("/initial/web-dist-b");

    // Calling restore when both already run as given does nothing (same pids stay up).
    await restoreProcesses();
    expect((await infoFrom(proxyPort, "a")).pid).toBe(restoredA.pid);
    expect((await infoFrom(proxyPort, "b")).pid).toBe(restoredB.pid);
  },
  rowLimit("short")
);

test(
  "start runs a process on a settle delay of its own, and restore puts back the run's",
  async () => {
    const stack = await bootControlStack({ a: { DISPATCH_TEST_SETTLE_DELAY: "250ms" } });
    const proxyPort = stack.env.DISPATCH_E2E_PORT;
    const initialA = await infoFrom(proxyPort, "a");
    const initialB = await infoFrom(proxyPort, "b");
    expect(initialA.settleDelay).toBe("250ms");

    // A runs, so the start stops it and starts it again on the delay it names, as a Go duration.
    await startProcess("a", { settleDelayMs: 300_000 });
    const overriddenA = await infoFrom(proxyPort, "a");
    expect(overriddenA.pid).not.toBe(initialA.pid);
    expect(overriddenA.settleDelay).toBe("300000ms");
    expect(overriddenA.webDist).toBeNull();
    expect((await infoFrom(proxyPort, "b")).pid).toBe(initialB.pid);

    // The same start again finds A already on that delay and leaves it running.
    await startProcess("a", { settleDelayMs: 300_000 });
    expect((await infoFrom(proxyPort, "a")).pid).toBe(overriddenA.pid);

    await restoreProcesses();
    const restoredA = await infoFrom(proxyPort, "a");
    expect(restoredA.pid).not.toBe(overriddenA.pid);
    expect(restoredA.settleDelay).toBe("250ms");
    expect((await infoFrom(proxyPort, "b")).pid).toBe(initialB.pid);

    // Calling restore when both already run as given does nothing (same pids stay up).
    await restoreProcesses();
    expect((await infoFrom(proxyPort, "a")).pid).toBe(restoredA.pid);
  },
  rowLimit("short")
);

test(
  "start runs a process that creates what its schema stages, and restore puts back the run's",
  async () => {
    const stack = await bootControlStack();
    const proxyPort = stack.env.DISPATCH_E2E_PORT;
    const initialA = await infoFrom(proxyPort, "a");
    const initialB = await infoFrom(proxyPort, "b");
    expect(initialA.createStaged).toBeNull();

    await startProcess("a", { createStaged: true });
    const overriddenA = await infoFrom(proxyPort, "a");
    expect(overriddenA.pid).not.toBe(initialA.pid);
    expect(overriddenA.createStaged).toBe("1");
    expect((await infoFrom(proxyPort, "b")).pid).toBe(initialB.pid);

    // The same start again finds A already creating what its schema stages and leaves it running.
    await startProcess("a", { createStaged: true });
    expect((await infoFrom(proxyPort, "a")).pid).toBe(overriddenA.pid);

    await restoreProcesses();
    const restoredA = await infoFrom(proxyPort, "a");
    expect(restoredA.pid).not.toBe(overriddenA.pid);
    expect(restoredA.createStaged).toBeNull();
    expect((await infoFrom(proxyPort, "b")).pid).toBe(initialB.pid);
  },
  rowLimit("short")
);

test(
  "start runs a process on a declaration period and a heartbeat of its own, and restore puts back the run's",
  async () => {
    const stack = await bootControlStack({ b: { DISPATCH_TEST_PROCESS_HEARTBEAT: "5s" } });
    const proxyPort = stack.env.DISPATCH_E2E_PORT;
    const initialA = await infoFrom(proxyPort, "a");
    const initialB = await infoFrom(proxyPort, "b");
    expect(initialA.declarationPeriod).toBeNull();
    expect(initialA.processHeartbeat).toBeNull();
    expect(initialB.processHeartbeat).toBe("5s");

    for (const target of ["a", "b"] as const) {
      await startProcess(target, { declarationPeriod: "60s", processHeartbeat: "1s" });
    }
    const overriddenA = await infoFrom(proxyPort, "a");
    const overriddenB = await infoFrom(proxyPort, "b");
    expect(overriddenA.pid).not.toBe(initialA.pid);
    expect(overriddenB.pid).not.toBe(initialB.pid);
    for (const overridden of [overriddenA, overriddenB]) {
      expect(overridden.declarationPeriod).toBe("60s");
      expect(overridden.processHeartbeat).toBe("1s");
    }

    // The same start again finds A already on both and leaves it running; one that names a
    // period alone is another set of overrides, and starts it again without the heartbeat's.
    await startProcess("a", { declarationPeriod: "60s", processHeartbeat: "1s" });
    expect((await infoFrom(proxyPort, "a")).pid).toBe(overriddenA.pid);
    await startProcess("a", { declarationPeriod: "60s" });
    const periodOnlyA = await infoFrom(proxyPort, "a");
    expect(periodOnlyA.pid).not.toBe(overriddenA.pid);
    expect(periodOnlyA.declarationPeriod).toBe("60s");
    expect(periodOnlyA.processHeartbeat).toBeNull();

    await restoreProcesses();
    const restoredA = await infoFrom(proxyPort, "a");
    const restoredB = await infoFrom(proxyPort, "b");
    expect(restoredA.pid).not.toBe(periodOnlyA.pid);
    expect(restoredB.pid).not.toBe(overriddenB.pid);
    expect(restoredA.declarationPeriod).toBeNull();
    expect(restoredA.processHeartbeat).toBeNull();
    expect(restoredB.declarationPeriod).toBeNull();
    expect(restoredB.processHeartbeat).toBe("5s");
  },
  rowLimit("short")
);

test(
  "the run's teardown stops a process started again",
  async () => {
    const stack = await bootControlStack();
    const proxyPort = stack.env.DISPATCH_E2E_PORT;

    await stopProcess("a");
    await startProcess("a");
    const restartedA = await infoFrom(proxyPort, "a");
    const runningB = await infoFrom(proxyPort, "b");
    expect(processAlive(restartedA.pid)).toBe(true);
    expect(processAlive(runningB.pid)).toBe(true);

    await stopStacks(false);
    expect(processAlive(restartedA.pid)).toBe(false);
    expect(processAlive(runningB.pid)).toBe(false);
  },
  rowLimit("short")
);

test(
  "the control refuses an unknown process and an unknown path",
  async () => {
    const stack = await bootControlStack();
    const controlUrl = `http://127.0.0.1:${stack.env[controlPortVariable]}`;

    const badProcessStop = await fetch(`${controlUrl}/stop/c`, { method: "POST" });
    expect(badProcessStop.status).toBe(400);
    expect(await badProcessStop.text()).toContain("c");

    const badProcessStart = await fetch(`${controlUrl}/start/z`, { method: "POST" });
    expect(badProcessStart.status).toBe(400);
    expect(await badProcessStart.text()).toContain("z");

    const badProcessKill = await fetch(`${controlUrl}/kill/c`, { method: "POST" });
    expect(badProcessKill.status).toBe(400);
    expect(await badProcessKill.text()).toContain("c");

    const killBody = await fetch(`${controlUrl}/kill/a`, { body: "{}", method: "POST" });
    expect(killBody.status).toBe(400);
    expect(await killBody.text()).toContain("takes no request body");

    const badPath = await fetch(`${controlUrl}/unknown`, { method: "POST" });
    expect(badPath.status).toBe(400);
    expect(await badPath.text()).toContain("/unknown");

    const badMethod = await fetch(`${controlUrl}/stop/a`, { method: "GET" });
    expect(badMethod.status).toBe(400);
    expect(await badMethod.text()).toContain("GET");

    const badJson = await fetch(`${controlUrl}/start/a`, { body: "{bad", method: "POST" });
    expect(badJson.status).toBe(400);
    expect(await badJson.text()).toContain("JSON");

    const relativeWebDist = await fetch(`${controlUrl}/start/a`, {
      body: JSON.stringify({ webDist: "relative/dist" }),
      headers: { "Content-Type": "application/json" },
      method: "POST",
    });
    expect(relativeWebDist.status).toBe(400);
    expect(await relativeWebDist.text()).toContain("webDist");

    const extraField = await fetch(`${controlUrl}/start/a`, {
      body: JSON.stringify({ extra: 1 }),
      headers: { "Content-Type": "application/json" },
      method: "POST",
    });
    expect(extraField.status).toBe(400);
    expect(await extraField.text()).toContain("extra");

    for (const settleDelayMs of ["250ms", null, 0, -1, 1.5, 9_223_372_036_855]) {
      const badSettleDelay = await fetch(`${controlUrl}/start/a`, {
        body: JSON.stringify({ settleDelayMs }),
        headers: { "Content-Type": "application/json" },
        method: "POST",
      });
      expect(badSettleDelay.status).toBe(400);
      expect(await badSettleDelay.text()).toBe(
        `POST /start/a field settleDelayMs must be a whole number of milliseconds from 1 to 9223372036854, not ${JSON.stringify(settleDelayMs)}.`
      );
    }

    for (const createStaged of ["1", 1, null]) {
      const badCreateStaged = await fetch(`${controlUrl}/start/a`, {
        body: JSON.stringify({ createStaged }),
        headers: { "Content-Type": "application/json" },
        method: "POST",
      });
      expect(badCreateStaged.status).toBe(400);
      expect(await badCreateStaged.text()).toBe(
        `POST /start/a field createStaged must be true or false, not ${JSON.stringify(createStaged)}.`
      );
    }

    for (const field of ["declarationPeriod", "processHeartbeat"]) {
      for (const value of ["", "0s", "-1s", "60", "1 s", 60, null]) {
        const badDuration = await fetch(`${controlUrl}/start/a`, {
          body: JSON.stringify({ [field]: value }),
          headers: { "Content-Type": "application/json" },
          method: "POST",
        });
        expect(badDuration.status).toBe(400);
        expect(await badDuration.text()).toBe(
          `POST /start/a field ${field} must be a positive Go duration such as "${field === "declarationPeriod" ? "60s" : "1s"}", not ${JSON.stringify(value)}.`
        );
      }
    }

    // With no control port (reuse mode or one-process mode), helpers refuse with a sentence saying why.
    delete process.env[stacksVariable];
    delete process.env[controlPortVariable];
    process.env.DISPATCH_E2E_REUSE_SERVERS = "1";
    await expect(stopProcess("a")).rejects.toThrow("DISPATCH_E2E_REUSE_SERVERS=1");
    await expect(killProcess("a")).rejects.toThrow("DISPATCH_E2E_REUSE_SERVERS=1");
    await expect(startProcess("a")).rejects.toThrow("DISPATCH_E2E_REUSE_SERVERS=1");
    await expect(restoreProcesses()).rejects.toThrow("DISPATCH_E2E_REUSE_SERVERS=1");

    delete process.env.DISPATCH_E2E_REUSE_SERVERS;
    await expect(stopProcess("a")).rejects.toThrow("one-process mode");
  },
  rowLimit("short")
);
