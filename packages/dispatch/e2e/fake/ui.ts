/**
 * `bun run ui [--scenario <name>] [--port <vite port>]`: the dashboard from the working tree in
 * Vite, with hot reload, against the fake Dispatch API of `server.ts`. No Go, no database, no
 * build and no commit: an edit to `web/src` redraws the open page, and an edit to a scenario or
 * an endpoint restarts the fake.
 *
 * It writes the generated API types first (`gen-api.ts`, a few seconds), starts the fake under
 * `bun --watch` on a free port, and runs Vite in this process with `DISPATCH_API` naming the
 * fake. It prints the ready line only when both are its own: Vite's `listen` resolved on the
 * port asked for (`strictPort`, so a port another program took fails the start), and the fake
 * answered its report with the token this launch gave it (`launch.ts`), each try within 2 s. When
 * the fake ends or cannot start, on Ctrl-C, SIGTERM or SIGHUP, or on an error, it closes Vite,
 * stops the fake and waits for it; the fake also ends if this process is killed.
 */

import { spawn, spawnSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";
import { createServer, type ViteDevServer } from "vite";
import { ANSWER_RULES_PATH } from "./answer-rules";
import { awaitToken, FAKE_TOKEN_ENV, withoutExitHandlers } from "./launch";
import { DEFAULT_SCENARIO, scenarios } from "./scenarios";

const PACKAGE = fileURLToPath(new URL("../..", import.meta.url));
const READY_WITHIN_MS = 60_000;
const ATTEMPT_WITHIN_MS = 2_000;
const STOP_WITHIN_MS = 5_000;
/** The answer rule the ready lines give as an example (`answer-rules.ts`). */
const RULE_EXAMPLE = `{"method": "POST", "path": "/api/v1/issues/{key}/comments", "delay_ms": 3000}`;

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

/** Whether nothing listens on `port` of the loopback address yet. */
function portFree(port: number): boolean {
  try {
    Bun.serve({ fetch: () => new Response(), hostname: "127.0.0.1", port }).stop(true);
    return true;
  } catch {
    return false;
  }
}

const given = values.port === undefined ? undefined : Number(values.port);
if (given !== undefined && !(Number.isInteger(given) && given >= 1 && given <= 65_535)) {
  fail(`--port must be a TCP port from 1 to 65535, not ${values.port}`, 2);
}
if (given !== undefined && !portFree(given)) {
  fail(`port ${given} is in use; pick another --port`, 2);
}

const make = scenarios[values.scenario];
if (make === undefined) {
  fail(`no scenario ${values.scenario}; the scenarios are ${Object.keys(scenarios).join(", ")}`, 2);
}
const { start } = make();

function freePort(): number {
  const probe = Bun.serve({ fetch: () => new Response(), hostname: "127.0.0.1", port: 0 });
  const port = probe.port;
  probe.stop(true);
  if (port === undefined) throw new Error("the OS gave no free port");
  return port;
}

function seconds(since: number): string {
  return `${((performance.now() - since) / 1000).toFixed(1)} s`;
}

// Vite's root (`web`) is relative to the working directory.
process.chdir(PACKAGE);
const began = performance.now();
const generated = spawnSync("bun", ["../contracts/scripts/gen-api.ts"], { stdio: "inherit" });
if (generated.error !== undefined) fail(`could not run gen-api.ts: ${generated.error.message}`, 1);
if (generated.status !== 0) fail(`gen-api.ts exited ${generated.status ?? generated.signal}`, 1);
const typesAt = seconds(began);

// This process is the one owner of what it starts: it starts Vite and the fake, it alone handles
// the signals and failures that end the command, and `stop` closes Vite, ends the fake and waits
// for it before the command exits. The fake also ends when its standard input, a pipe from this
// process, closes, so it cannot outlive this process even after a SIGKILL.
const fakeUrl = `http://127.0.0.1:${freePort()}`;
const token = randomUUID();
const fake = spawn(
  "bun",
  [
    "--watch",
    "e2e/fake/serve.ts",
    "--exit-with-stdin",
    "--scenario",
    values.scenario,
    "--port",
    new URL(fakeUrl).port,
  ],
  { env: { ...process.env, [FAKE_TOKEN_ENV]: token }, stdio: ["pipe", "inherit", "inherit"] }
);

let vite: ViteDevServer | undefined;
let stopping = false;

/** Closes Vite, ends the fake (killing it after 5 s), waits for it, and exits with `code`. */
async function stop(code: number): Promise<never> {
  if (!stopping) {
    stopping = true;
    await vite?.close().catch(() => undefined);
    if (fake.exitCode === null && fake.signalCode === null) {
      const ended = new Promise((resolve) => fake.once("exit", resolve));
      fake.stdin?.end();
      fake.kill("SIGTERM");
      const timer = setTimeout(() => fake.kill("SIGKILL"), STOP_WITHIN_MS);
      await ended;
      clearTimeout(timer);
    }
    process.exit(code);
  }
  return await new Promise<never>(() => undefined);
}
process.on("SIGINT", () => void stop(130));
process.on("SIGTERM", () => void stop(143));
process.on("SIGHUP", () => void stop(129));
for (const event of ["uncaughtException", "unhandledRejection"] as const) {
  process.on(event, (error: unknown) => {
    process.stderr.write(`ui: ${error instanceof Error ? error.message : String(error)}\n`);
    void stop(1);
  });
}
fake.stdin?.on("error", () => undefined);
fake.on("error", (error) => {
  process.stderr.write(`ui: the fake could not start: ${error.message}\n`);
  void stop(1);
});
fake.on("exit", (code, signal) => {
  if (!stopping) process.stderr.write(`ui: the fake ended (${code ?? signal})\n`);
  void stop(code ?? 1);
});

let pageUrl = "";
try {
  process.env.DISPATCH_API = fakeUrl;
  const port = given ?? freePort();
  // Vite's own exit handlers would exit before the fake is stopped.
  vite = await withoutExitHandlers(() =>
    createServer({
      configFile: "web/vite.config.ts",
      server: { host: "127.0.0.1", port, strictPort: true },
    })
  );
  await vite.listen();
  const address = vite.httpServer?.address();
  if (address === null || typeof address !== "object" || address?.port !== port) {
    throw new Error(`Vite listens on ${JSON.stringify(address)}, not port ${port}`);
  }
  pageUrl = `http://127.0.0.1:${port}`;
  vite.printUrls();
  const limits = { attemptMs: ATTEMPT_WITHIN_MS, withinMs: READY_WITHIN_MS };
  if (!(await awaitToken(`${fakeUrl}/__fake/report`, token, limits))) {
    throw new Error(
      `the fake did not answer ${fakeUrl}/__fake/report with this launch's token within ` +
        `${READY_WITHIN_MS / 1000} s`
    );
  }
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
    `ui: make answers wait or refuse them: POST ${fakeUrl}${ANSWER_RULES_PATH} with ${RULE_EXAMPLE}`,
    `    ("refuse": {"status": 409, "code": "CONFLICT", "error": "..."} refuses; DELETE removes every rule)`,
    "",
  ].join("\n")
);
