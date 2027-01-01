/**
 * `bun run ui [--scenario <name>] [--port <vite port>]`: the dashboard from the working tree in
 * Vite, with hot reload, against the fake Dispatch API of `server.ts`. No Go, no database, no
 * build and no commit: an edit to `web/src` redraws the open page, and an edit to a scenario or
 * an endpoint restarts the fake.
 *
 * It writes the generated API types first (`gen-api.ts`, a few seconds), picks two free ports,
 * starts the fake under `bun --watch` and Vite with `DISPATCH_API` naming the fake, and prints
 * the page to open and where the fake lists what it could not answer.
 */

import { spawn, spawnSync } from "node:child_process";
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

async function ready(url: string, name: string): Promise<void> {
  const deadline = Date.now() + READY_WITHIN_MS;
  while (Date.now() < deadline) {
    const answered = await fetch(url).then(
      (response) => response.status < 500,
      () => false
    );
    if (answered) return;
    await Bun.sleep(100);
  }
  throw new Error(`${name} did not answer ${url} within ${READY_WITHIN_MS / 1000} s`);
}

function seconds(since: number): string {
  return `${((performance.now() - since) / 1000).toFixed(1)} s`;
}

const began = performance.now();
const generated = spawnSync("bun", ["../contracts/scripts/gen-api.ts"], {
  cwd: PACKAGE,
  stdio: "inherit",
});
if (generated.status !== 0) process.exit(generated.status ?? 1);
const typesAt = seconds(began);

const fakePort = freePort();
const vitePort = values.port === undefined ? freePort() : Number(values.port);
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

const children = [fake, vite];
function stop(code: number): never {
  for (const child of children) if (child.exitCode === null) child.kill("SIGTERM");
  process.exit(code);
}
process.on("SIGINT", () => stop(130));
process.on("SIGTERM", () => stop(143));
for (const child of children) child.on("exit", (code) => stop(code ?? 1));

try {
  await ready(`${fakeUrl}/__fake/report`, "the fake");
  await ready(`${pageUrl}/`, "Vite");
} catch (error) {
  process.stderr.write(`ui: ${error instanceof Error ? error.message : String(error)}\n`);
  stop(1);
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
