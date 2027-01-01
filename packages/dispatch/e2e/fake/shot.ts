import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { closeSync, mkdirSync, mkdtempSync, openSync, readFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

import { answersWithToken } from "./launch";
import type { Shot, SizeName } from "./shot-page";
import type { ShotRequest } from "./shot-server";
import {
  type Launcher,
  launcherFile,
  liveLaunchers,
  readLauncher,
  readServer,
  serverFile,
  serverLog,
  stateDir,
} from "./ui-state";

const SERVER = fileURLToPath(new URL("./shot-server.ts", import.meta.url));
const SERVER_SOURCES = [
  "contract.ts",
  "launch.ts",
  "shot-page.ts",
  "shot-server.ts",
  "ui-state.ts",
];
const START_WITHIN_MS = 120_000;
const SHOT_WITHIN_MS = 600_000;

export const USAGE =
  "usage: bun run ui:shot <route> [--port N] [--expect TEXT]... [--dark] [--only desktop|phone] [--out DIR]";

export interface ShotArgs {
  readonly dark: boolean;
  readonly expects: readonly string[];
  readonly only: SizeName | undefined;
  readonly out: string | undefined;
  readonly port: number | undefined;
  readonly route: string;
}

interface GivenArgs {
  readonly positionals: readonly string[];
  readonly values: {
    readonly dark?: boolean;
    readonly expect?: readonly string[];
    readonly only?: string;
    readonly out?: string;
    readonly port?: string;
  };
}

export function parseShotArgs(argv: readonly string[]): ShotArgs | string {
  let given: GivenArgs;
  try {
    given = parseArgs({
      allowPositionals: true,
      args: [...argv],
      options: {
        dark: { type: "boolean" },
        expect: { multiple: true, type: "string" },
        only: { type: "string" },
        out: { type: "string" },
        port: { type: "string" },
      },
      strict: true,
    });
  } catch (error) {
    return `${error instanceof Error ? error.message : String(error)}\n${USAGE}`;
  }
  const { positionals, values } = given;
  const [route, ...extra] = positionals;
  if (route === undefined || extra.length > 0) return USAGE;
  if (!route.startsWith("/")) {
    return `the route is a path on the page, such as / or /issues/CORE-1, not ${route}`;
  }
  const port = values.port === undefined ? undefined : Number(values.port);
  if (port !== undefined && !(Number.isInteger(port) && port >= 1 && port <= 65_535)) {
    return `--port must be a TCP port from 1 to 65535, not ${values.port}`;
  }
  const only = values.only;
  if (only !== undefined && only !== "desktop" && only !== "phone") {
    return `--only takes desktop or phone, not ${only}`;
  }
  const expects = values.expect ?? [];
  if (expects.some((text) => text.trim() === "")) return "--expect needs a text";
  return { dark: values.dark ?? false, expects, only, out: values.out, port, route };
}

export function pickLauncher(dir: string, port: number | undefined): Launcher | string {
  if (port !== undefined) {
    return (
      readLauncher(launcherFile(port, dir)) ??
      `no bun run ui of yours serves page port ${port}; start one with \`bun run ui --port ${port}\` in packages/dispatch`
    );
  }
  const running = liveLaunchers(dir);
  const [only] = running;
  if (running.length === 1 && only !== undefined) return only;
  if (running.length === 0) {
    return "no bun run ui of yours is running; start `bun run ui` in packages/dispatch, or pass --port with the page port of one that runs";
  }
  const ports = running.map(({ pageUrl }) => new URL(pageUrl).port).join(", ");
  return `${running.length} bun run ui launches of yours are running (page ports ${ports}); pass --port with one of them`;
}

function seconds(ms: number): string {
  return `${(ms / 1000).toFixed(1)} s`;
}

export function failures(shot: Shot): readonly string[] {
  return [
    ...shot.sizes.flatMap(({ checks, size }) =>
      checks.filter((check) => !check.ok).map((check) => `${size.name}: ${check.text}`)
    ),
    ...shot.report.filter((check) => !check.ok).map((check) => `this run: ${check.text}`),
  ];
}

export function render(shot: Shot): string {
  const lines: string[] = [];
  for (const { checks, png, settledMs, size } of shot.sizes) {
    const settled = settledMs === undefined ? "did not settle" : `settled in ${seconds(settledMs)}`;
    lines.push(`ui:shot: ${size.label}: ${settled}: ${png ?? "no screenshot"}`);
    for (const check of checks) lines.push(`  ${check.ok ? "ok  " : "FAIL"}  ${check.text}`);
  }
  lines.push("ui:shot: the fake's report for this run");
  for (const check of shot.report) lines.push(`  ${check.ok ? "ok  " : "FAIL"}  ${check.text}`);
  return `${lines.join("\n")}\n`;
}

async function ready(socket: string): Promise<boolean> {
  try {
    const response = await fetch("http://shot/ready", {
      signal: AbortSignal.timeout(2_000),
      unix: socket,
    });
    return response.status === 200;
  } catch {
    return false;
  }
}

function logTail(log: string): string {
  try {
    return readFileSync(log, "utf8").trim().split("\n").slice(-5).join(" | ");
  } catch {
    return `no log at ${log}`;
  }
}

interface Server {
  readonly ms: number;
  readonly socket: string;
  readonly started: boolean;
}

async function shotServer(port: number, launcherPid: number, dir: string): Promise<Server> {
  const began = performance.now();
  const file = serverFile(port, dir);
  const held = readServer(file);
  const version = createHash("sha256");
  for (const name of SERVER_SOURCES) {
    version.update(readFileSync(fileURLToPath(new URL(`./${name}`, import.meta.url))));
  }
  const code = version.digest("hex").slice(0, 16);
  if (held !== undefined && held.version === code && (await ready(held.socket))) {
    return { ms: performance.now() - began, socket: held.socket, started: false };
  }
  const log = serverLog(port, dir);
  const output = openSync(log, "w", 0o600);
  const server = spawn(
    process.execPath,
    [
      SERVER,
      "--dir",
      dir,
      "--launcher-pid",
      String(launcherPid),
      "--port",
      String(port),
      "--version",
      code,
    ],
    { detached: true, stdio: ["ignore", output, output] }
  );
  closeSync(output);
  server.unref();
  while (performance.now() < began + START_WITHIN_MS) {
    const state = readServer(file);
    if (state !== undefined && state.pid === server.pid && (await ready(state.socket))) {
      return { ms: performance.now() - began, socket: state.socket, started: true };
    }
    if (server.exitCode !== null || server.signalCode !== null) {
      throw new Error(`the browser for ui:shot did not start: ${logTail(log)}`);
    }
    await Bun.sleep(100);
  }
  server.kill();
  throw new Error(
    `the browser for ui:shot did not start within ${START_WITHIN_MS / 1000} s; see ${log}`
  );
}

async function requestShot(socket: string, request: ShotRequest): Promise<Shot> {
  const response = await fetch("http://shot/shot", {
    body: JSON.stringify(request),
    headers: { "content-type": "application/json" },
    method: "POST",
    signal: AbortSignal.timeout(SHOT_WITHIN_MS),
    unix: socket,
  });
  const body: unknown = await response.json();
  if (response.status !== 200) {
    const { error } = (body ?? {}) as { error?: unknown };
    throw new Error(
      typeof error === "string" ? error : `the shot server answered ${response.status}`
    );
  }
  return body as Shot;
}

async function main(argv: readonly string[]): Promise<number> {
  const began = performance.now();
  const args = parseShotArgs(argv);
  if (typeof args === "string") {
    process.stderr.write(`ui:shot: ${args}\n`);
    return 2;
  }
  const dir = stateDir();
  const launcher = pickLauncher(dir, args.port);
  if (typeof launcher === "string") {
    process.stderr.write(`ui:shot: ${launcher}\n`);
    return 2;
  }
  if (!(await answersWithToken(`${launcher.fakeUrl}/__fake/report`, launcher.token, 2_000))) {
    process.stderr.write(
      `ui:shot: the fake of the bun run ui on ${launcher.pageUrl} (process ${launcher.pid}) does not answer; start bun run ui again\n`
    );
    return 2;
  }
  const out = args.out === undefined ? mkdtempSync(join(tmpdir(), "ui-shot-")) : resolve(args.out);
  mkdirSync(out, { recursive: true });
  const server = await shotServer(Number(new URL(launcher.pageUrl).port), launcher.pid, dir);
  process.stdout.write(
    `ui:shot: ${launcher.pageUrl}${args.route}, browser ${server.started ? "started" : "warm"} in ${seconds(server.ms)}, screenshots in ${out}\n`
  );
  const shot = await requestShot(server.socket, {
    dark: args.dark,
    expects: args.expects,
    only: args.only,
    out,
    route: args.route,
    target: { fakeUrl: launcher.fakeUrl, pageUrl: launcher.pageUrl, token: launcher.token },
  });
  process.stdout.write(render(shot));
  const failed = failures(shot);
  const took = seconds(performance.now() - began);
  if (failed.length === 0) {
    process.stdout.write(`ui:shot: pass in ${took}\n`);
    return 0;
  }
  process.stderr.write(failed.map((line) => `ui:shot: FAIL ${line}\n`).join(""));
  process.stderr.write(`ui:shot: fail in ${took}\n`);
  return 1;
}

if (import.meta.main) {
  const code = await main(process.argv.slice(2)).catch((error: unknown) => {
    process.stderr.write(`ui:shot: ${error instanceof Error ? error.message : String(error)}\n`);
    return 2;
  });
  process.exit(code);
}
