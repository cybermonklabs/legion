/**
 * `bun run ui [--scenario <name>] [--port <vite port>]`: the dashboard from the working tree in
 * Vite, with hot reload, against the fake Dispatch API of `server.ts`. No Go, no database, no
 * build and no commit: an edit to `web/src` redraws the open page, and an edit to a scenario or
 * an endpoint restarts the fake.
 *
 * It writes the generated API types first (`gen-api.ts`, a few seconds), picks two free ports,
 * starts the fake under `bun --watch` and Vite with `DISPATCH_API` naming the fake, and prints
 * the page to open and where the fake lists what it could not answer. It is ready when the fake
 * answers its report and Vite serves its client on those ports; Vite takes only its port
 * (`--strictPort`), so a port another program took fails the start instead of moving it. When
 * either child ends or cannot start, it stops the other and waits for it.
 */

import { type ChildProcess, spawn, spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

import { DEFAULT_SCENARIO, scenarios } from "./scenarios";

const PACKAGE = fileURLToPath(new URL("../..", import.meta.url));
const READY_WITHIN_MS = 60_000;

const { values } = parseArgs({
  options: {
    port: { type: "string" },
    scenario: { default: DEFAULT_SCENARIO, type: "string" },
  },
  strict: true,
});

function fail(message: string, code: number): never {
  process.stderr.write(`ui: ${message}\n`);
  process.exit(code);
}

const given = values.port === undefined ? undefined : Number(values.port);
if (given !== undefined && !(Number.isInteger(given) && given >= 1 && given <= 65_535)) {
  fail(`--port must be a TCP port from 1 to 65535, not ${values.port}`, 2);
}

/** Whether nothing listens on `port` of the loopback address yet. */
function portFree(port: number): boolean {
  try {
    Bun.serve({ fetch: () => new Response(), hostname: "127.0.0.1", port }).stop(true);
    return true;
  } catch {
    return false;
  }
}

if (given !== undefined && !portFree(given)) {
  fail(`port ${given} is in use; pick another --port`, 2);
}

const make = scenarios[values.scenario];
if (make === undefined) {
  process.stderr.write(
    `ui: no scenario ${values.scenario}; the scenarios are ${Object.keys(scenarios).join(", ")}\n`
  );
  process.exit(2);
}
const { start } = make();

function freePort(): number {
  const probe = Bun.serve({ fetch: () => new Response(), hostname: "127.0.0.1", port: 0 });
  const port = probe.port;
  probe.stop(true);
  if (port === undefined) throw new Error("the OS gave no free port");
  return port;
}

/** Waits until `url` answers 200 with a body `ours` recognises, so a program that took the port
 *  first does not pass for the child. */
async function ready(url: string, name: string, ours: (body: string) => boolean): Promise<void> {
  const deadline = Date.now() + READY_WITHIN_MS;
  while (Date.now() < deadline) {
    const answered = await fetch(url).then(
      async (response) => response.status === 200 && ours(await response.text()),
      () => false
    );
    if (answered) return;
    await Bun.sleep(100);
  }
  throw new Error(`${name} did not answer ${url} within ${READY_WITHIN_MS / 1000} s`);
}

function fakeReport(body: string): boolean {
  try {
    const report = JSON.parse(body) as { unanswered?: unknown; offContract?: unknown };
    return Array.isArray(report.unanswered) && Array.isArray(report.offContract);
  } catch {
    return false;
  }
}

function seconds(since: number): string {
  return `${((performance.now() - since) / 1000).toFixed(1)} s`;
}

const began = performance.now();
const generated = spawnSync("bun", ["../contracts/scripts/gen-api.ts"], {
  cwd: PACKAGE,
  stdio: "inherit",
});
if (generated.error !== undefined) fail(`could not run gen-api.ts: ${generated.error.message}`, 1);
if (generated.status !== 0) fail(`gen-api.ts exited ${generated.status ?? generated.signal}`, 1);
const typesAt = seconds(began);

const fakePort = freePort();
const vitePort = given ?? freePort();
const fakeUrl = `http://127.0.0.1:${fakePort}`;
const pageUrl = `http://127.0.0.1:${vitePort}`;

const fake = spawn(
  "bun",
  ["--watch", "e2e/fake/serve.ts", "--scenario", values.scenario, "--port", String(fakePort)],
  { cwd: PACKAGE, stdio: "inherit" }
);
const vite = spawn(
  "bun",
  [
    "--bun",
    "vite",
    "--config",
    "web/vite.config.ts",
    "--host",
    "127.0.0.1",
    "--port",
    String(vitePort),
    "--strictPort",
  ],
  { cwd: PACKAGE, env: { ...process.env, DISPATCH_API: fakeUrl }, stdio: "inherit" }
);

const children = [
  { name: "the fake", process: fake },
  { name: "Vite", process: vite },
];
const STOP_WITHIN_MS = 5_000;
let stopping = false;

function running(child: ChildProcess): boolean {
  return child.pid !== undefined && child.exitCode === null && child.signalCode === null;
}

/** Stops each child still running, waits for it (killing it after 5 s), and exits. */
async function stop(code: number): Promise<never> {
  if (!stopping) {
    stopping = true;
    await Promise.all(
      children.map(async ({ process: child }) => {
        if (!running(child)) return;
        const ended = new Promise((resolve) => child.once("exit", resolve));
        child.kill("SIGTERM");
        const timer = setTimeout(() => child.kill("SIGKILL"), STOP_WITHIN_MS);
        await ended;
        clearTimeout(timer);
      })
    );
    process.exit(code);
  }
  return await new Promise<never>(() => {});
}
process.on("SIGINT", () => void stop(130));
process.on("SIGTERM", () => void stop(143));
for (const { name, process: child } of children) {
  child.on("error", (error) => {
    process.stderr.write(`ui: ${name} could not start: ${error.message}\n`);
    void stop(1);
  });
  child.on("exit", (code, signal) => {
    if (!stopping) process.stderr.write(`ui: ${name} ended (${code ?? signal})\n`);
    void stop(code ?? 1);
  });
}

try {
  await ready(`${fakeUrl}/__fake/report`, "the fake", fakeReport);
  await ready(`${pageUrl}/@vite/client`, "Vite", (body) => body.includes("[vite]"));
} catch (error) {
  process.stderr.write(`ui: ${error instanceof Error ? error.message : String(error)}\n`);
  await stop(1);
}
process.stdout.write(
  [
    "",
    `ui: ready in ${seconds(began)} (API types ${typesAt})`,
    `ui: open ${pageUrl}${start}`,
    `ui: what the fake could not answer, or answered off the API contract: ${fakeUrl}/__fake/report`,
    "",
  ].join("\n")
);
