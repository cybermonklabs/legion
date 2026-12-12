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
  restartProcesses,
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
  "PLAYWRIGHT_BASE_URL",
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
    `import { existsSync, readFileSync, renameSync, watch, writeFileSync } from "node:fs";
import http from "node:http";
import { dirname } from "node:path";
import { text } from "node:stream/consumers";
const fd = Number(process.env.DISPATCH_LISTEN_FD);
let port = Number(process.env.DISPATCH_PORT ?? 0);
const name = process.env.STANDIN_NAME ?? "unknown";
const webDist = process.env.DISPATCH_E2E_SERVER_WEB_DIST ?? null;
const healthGate = process.env.STANDIN_HEALTH_GATE ?? "";
const healthChecked = process.env.STANDIN_HEALTH_CHECKED ?? "";
const termSeen = process.env.STANDIN_TERM_SEEN ?? "";
const termRelease = process.env.STANDIN_TERM_RELEASE ?? "";
const proxyPort = process.env.DISPATCH_E2E_PORT ?? "";
const fake = process.env.STANDIN_FAKE === "1";
const databaseFile = process.env.STANDIN_DATABASE_FILE;
let state = "";

let checkedWritten = false;
const server = http.createServer(async (req, res) => {
  const url = new URL(req.url ?? "/", "http://127.0.0.1");
  if (url.pathname === "/database" && databaseFile) {
    if (req.method === "PUT") writeFileSync(databaseFile, await text(req));
    res.end(readFileSync(databaseFile, "utf8"));
    return;
  }
  if (url.pathname === "/state") {
    if (fake) {
      if (req.method === "PUT") state = await text(req);
      res.end(state);
    } else {
      const response = await fetch("http://127.0.0.1:" + process.env.FAKE_GITHUB_PORT + "/state", {
        method: req.method,
        ...(req.method === "PUT" ? { body: await text(req) } : {}),
      });
      res.writeHead(response.status);
      res.end(await response.text());
    }
    return;
  }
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
  res.end(JSON.stringify({ name, pid: process.pid, port, webDist }));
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

server.listen(Number.isFinite(fd) ? { fd } : { host: "127.0.0.1", port: 0 }, () => {
  port = server.address().port;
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

function oneProcessStandIns(extra: StandInEnv = {}): readonly HarnessListener[] {
  const dispatch = twoProcessStandIns(extra)[1];
  if (dispatch === undefined) throw new Error("No Dispatch stand-in listener");
  return [
    {
      argv: [node, standInPath],
      bootMs: 30_000,
      deployed: false,
      env: { STANDIN_FAKE: "1", STANDIN_NAME: "fake" },
      id: "fake-state",
      key: "fakeGithub",
      name: "the fake state server",
      report: /msg="dispatch: listening" addr=127\.0\.0\.1:(\d+)(?:\s|$)/,
    },
    {
      ...dispatch,
      heldAhead: { keeperEnv: "DISPATCH_E2E_LISTEN_FROM", portEnv: "DISPATCH_E2E_PORT" },
      id: "dispatch",
      key: "dispatch",
      name: "the Dispatch server",
    },
  ];
}
async function bootControlStack(extra: StandInEnv = {}, single = false): Promise<Stack> {
  const [stack] = await startStacks(1, {
    env: { DATABASE_URL: "postgres://stand-in.invalid/none" },
    listeners: single ? oneProcessStandIns(extra) : twoProcessStandIns(extra),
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
  "one-process stop/start replaces PID on the kept port without replacing database or fake state",
  async () => {
    const workDir = makeWorkDir();
    const databaseFile = join(workDir, "standin-database");
    const healthGate = join(workDir, "health-gate");
    const healthChecked = join(workDir, "health-checked");
    writeFileSync(databaseFile, "empty");
    writeFileSync(healthGate, "ready");
    const stack = await bootControlStack(
      {
        a: {
          STANDIN_DATABASE_FILE: databaseFile,
          STANDIN_HEALTH_GATE: healthGate,
          STANDIN_HEALTH_CHECKED: healthChecked,
        },
      },
      true
    );
    const port = stack.env.DISPATCH_E2E_PORT;
    const origin = `http://127.0.0.1:${port}`;
    const before = await infoFrom(port, "a");
    const fakeBefore = await infoFrom(stack.env.FAKE_GITHUB_PORT, "a");
    const databaseWrite = await fetch(`${origin}/database`, {
      method: "PUT",
      body: "final database setup",
    });
    expect(await databaseWrite.text()).toBe("final database setup");
    const fakeWrite = await fetch(`${origin}/state`, { method: "PUT", body: "final fake setup" });
    expect(await fakeWrite.text()).toBe("final fake setup");
    await stopProcess("a");
    expect(processAlive(before.pid)).toBe(false);
    rmSync(healthGate);
    rmSync(healthChecked);
    const starting = startProcess("a");
    const settled = watch(starting);
    try {
      await eventually("the single replacement's health check", () => existsSync(healthChecked));
      expect(settled()).toBe(false);
      expect((await fetch(`${origin}/healthz`)).status).toBe(503);
    } finally {
      writeFileSync(healthGate, "ready");
      await starting;
    }
    const after = await infoFrom(port, "a");
    expect(after.pid).not.toBe(before.pid);
    expect(after.port).toBe(before.port);
    expect(after.port).toBe(Number(port));
    expect(await (await fetch(`${origin}/database`)).text()).toBe("final database setup");
    expect(await (await fetch(`${origin}/state`)).text()).toBe("final fake setup");
    expect((await infoFrom(stack.env.FAKE_GITHUB_PORT, "a")).pid).toBe(fakeBefore.pid);
    await expect(stopProcess("b")).rejects.toThrow("b is not owned");
    await expect(startProcess("b")).rejects.toThrow("b is not owned");
    expect((await infoFrom(port, "a")).pid).toBe(after.pid);
    const receipts = await restartProcesses();
    const fresh = await infoFrom(port, "a");
    expect(receipts[0]?.oldPid).toBe(after.pid);
    expect(receipts[0]?.newPid).toBe(fresh.pid);
    expect(processAlive(after.pid)).toBe(false);
    expect(await (await fetch(`${origin}/database`)).text()).toBe("final database setup");
    expect(await (await fetch(`${origin}/state`)).text()).toBe("final fake setup");
    expect((await infoFrom(stack.env.FAKE_GITHUB_PORT, "a")).pid).toBe(fakeBefore.pid);
    await stopProcess("a");
    await restoreProcesses();
    const restored = await infoFrom(port, "a");
    expect(restored.pid).not.toBe(fresh.pid);
    expect(await (await fetch(`${origin}/database`)).text()).toBe("final database setup");
    expect(await (await fetch(`${origin}/state`)).text()).toBe("final fake setup");
    await stopStacks(false);
    expect(processAlive(restored.pid)).toBe(false);
    expect(processAlive(fakeBefore.pid)).toBe(false);
  },
  rowLimit("short")
);

test(
  "atomic restarts serialize single-server PID receipts and retain the serving port",
  async () => {
    const stack = await bootControlStack({}, true);
    const before = await infoFrom(stack.env.DISPATCH_E2E_PORT, "a");
    const [first, second] = await Promise.all([restartProcesses(), restartProcesses()]);
    expect(first).toHaveLength(1);
    expect(second).toHaveLength(1);
    // The two requests are independent fetches. The control server runs restarts one at a time
    // in the order it handles them, which need not be the order they were sent, so the array
    // order of Promise.all says nothing about which ran first. The earlier restart is the
    // receipt that starts from the PID serving before both; the later one starts from its
    // replacement, and only once that replacement is healthy.
    const [earlier, later] =
      first[0].oldPid === before.pid ? [first[0], second[0]] : [second[0], first[0]];
    expect(earlier.oldPid).toBe(before.pid);
    expect(later.oldPid).toBe(earlier.newPid);
    expect(new Set([before.pid, earlier.newPid, later.newPid]).size).toBe(3);
    expect(earlier.healthyAt).toBeLessThanOrEqual(later.restartStartedAt);
    const after = await infoFrom(stack.env.DISPATCH_E2E_PORT, "a");
    expect(later.newPid).toBe(after.pid);
    for (const receipt of [...first, ...second]) {
      expect(receipt.newPid).not.toBe(receipt.oldPid);
      expect(processAlive(receipt.oldPid)).toBe(false);
      expect(receipt.port).toBe(before.port);
      expect(receipt.health).toEqual({ path: "/healthz", status: 200 });
      expect(receipt.restartStartedAt).toBeLessThanOrEqual(receipt.stoppedAt);
      expect(receipt.stoppedAt).toBeLessThanOrEqual(receipt.startedAt);
      expect(receipt.startedAt).toBeLessThanOrEqual(receipt.healthyAt);
    }
  },
  rowLimit("short")
);

test(
  "atomic two-process restart replaces both serving PIDs after both old processes exit",
  async () => {
    const stack = await bootControlStack();
    const port = stack.env.DISPATCH_E2E_PORT;
    const before = await Promise.all([infoFrom(port, "a"), infoFrom(port, "b")]);
    const receipts = await restartProcesses();
    expect(receipts.map(({ target }) => target)).toEqual(["a", "b"]);
    for (const [index, receipt] of receipts.entries()) {
      const after = await infoFrom(port, receipt.target);
      expect(receipt.oldPid).toBe(before[index]?.pid);
      expect(receipt.newPid).toBe(after.pid);
      expect(receipt.newPid).not.toBe(receipt.oldPid);
      expect(after.port).toBe(before[index]?.port);
      expect(after.webDist).toBe(before[index]?.webDist);
      expect(processAlive(receipt.oldPid)).toBe(false);
      expect(receipt.health.status).toBe(200);
    }
    expect(Math.max(...receipts.map(({ stoppedAt }) => stoppedAt))).toBeLessThanOrEqual(
      Math.min(...receipts.map(({ startedAt }) => startedAt))
    );
  },
  rowLimit("short")
);

test(
  "teardown waits for an in-flight controlled stop before releasing the harness",
  async () => {
    const workDir = makeWorkDir();
    const termSeen = join(workDir, "term-seen.json");
    const termRelease = join(workDir, "term-release");
    const harness = await startHarness({
      env: { DATABASE_URL: "postgres://stand-in.invalid/none" },
      listeners: twoProcessStandIns({
        a: { STANDIN_TERM_RELEASE: termRelease, STANDIN_TERM_SEEN: termSeen },
      }),
    });
    try {
      const control = harness.processControl;
      if (control === undefined) throw new Error("The harness owns no Dispatch process control");
      const before = await infoFrom(harness.env.DISPATCH_E2E_PORT, "a");
      const other = await infoFrom(harness.env.DISPATCH_E2E_PORT, "b");
      const stopping = control.stop("a");
      await eventually("the controlled stop's held SIGTERM", () => existsSync(termSeen));
      const teardown = harness.stop();
      const settled = watch(teardown);
      const turn = Promise.withResolvers<void>();
      setImmediate(turn.resolve);
      await turn.promise;
      expect(settled()).toBe(false);
      expect(processAlive(before.pid)).toBe(true);
      writeFileSync(termRelease, "release");
      await Promise.all([stopping, teardown]);
      expect(processAlive(before.pid)).toBe(false);
      expect(processAlive(other.pid)).toBe(false);
    } finally {
      if (!existsSync(termRelease)) writeFileSync(termRelease, "release");
      await harness.stop();
    }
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
    const restartBody = await fetch(`${controlUrl}/restart`, { body: "{}", method: "POST" });
    expect(restartBody.status).toBe(400);
    expect(await restartBody.text()).toContain("takes no request body");

    process.env.DISPATCH_E2E_REUSE_SERVERS = "1";
    await expect(restartProcesses()).rejects.toThrow("DISPATCH_E2E_REUSE_SERVERS=1");
    delete process.env.DISPATCH_E2E_REUSE_SERVERS;
    process.env.PLAYWRIGHT_BASE_URL = "http://external.invalid";
    await expect(restartProcesses()).rejects.toThrow("external server");
    delete process.env.PLAYWRIGHT_BASE_URL;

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
