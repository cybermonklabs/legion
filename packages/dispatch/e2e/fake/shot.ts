import { type ChildProcess, spawn } from "node:child_process";
import { createHash } from "node:crypto";
import {
  closeSync,
  existsSync,
  linkSync,
  mkdirSync,
  mkdtempSync,
  openSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

import { answersWithToken } from "./launch";
import type { Shot, SizeName } from "./shot-page";
import type { ShotRequest } from "./shot-server";
import {
  alive,
  type Launcher,
  launcherFile,
  liveLaunchers,
  readLauncher,
  readServer,
  serverFile,
  serverLock,
  serverLog,
  stateDir,
} from "./ui-state";

const SERVER = fileURLToPath(new URL("./shot-server.ts", import.meta.url));
const START_WITHIN_MS = 120_000;
const SHOT_WITHIN_MS = 600_000;
const RELATIVE_IMPORT = /(?:^|\n)\s*(?:import|export)(?:[^;]*?\sfrom)?\s*"(\.{1,2}\/[^"]+)"/gu;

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

export type FakeAnswers = (launcher: Launcher) => Promise<boolean>;

const fakeAnswers: FakeAnswers = async (launcher) =>
  await answersWithToken(`${launcher.fakeUrl}/__fake/report`, launcher.token, 2_000);

function silent(launcher: Launcher): string {
  return `the fake of the bun run ui on ${launcher.pageUrl} (process ${launcher.pid}) does not answer; start bun run ui again`;
}

export async function pickLauncher(
  dir: string,
  port: number | undefined,
  answers: FakeAnswers = fakeAnswers
): Promise<Launcher | string> {
  if (port !== undefined) {
    const launcher = readLauncher(launcherFile(port, dir));
    if (launcher === undefined) {
      return `no bun run ui of yours serves page port ${port}; start one with \`bun run ui --port ${port}\` in packages/dispatch`;
    }
    return (await answers(launcher)) ? launcher : silent(launcher);
  }
  const found = liveLaunchers(dir);
  const answering = await Promise.all(found.map(answers));
  const running = found.filter((_, at) => answering[at]);
  const [only] = running;
  if (running.length === 1 && only !== undefined) return only;
  if (running.length === 0) {
    const [one] = found;
    if (found.length === 1 && one !== undefined) return silent(one);
    return "no bun run ui of yours is running; start `bun run ui` in packages/dispatch, or pass --port with the page port of one that runs";
  }
  const ports = running.map(({ pageUrl }) => new URL(pageUrl).port).join(", ");
  return `${running.length} bun run ui launches of yours are running (page ports ${ports}); pass --port with one of them`;
}

function sourceOf(file: string): string {
  for (const candidate of [file, `${file}.ts`, `${file}.tsx`, join(file, "index.ts")]) {
    if (/\.(?:[cm]?[jt]sx?|json)$/u.test(candidate) && existsSync(candidate)) return candidate;
  }
  throw new Error(`the shot server imports ${file}, which is not there`);
}

export function serverVersion(entry: string = SERVER): string {
  const hash = createHash("sha256");
  const seen = new Set<string>();
  const walk = (file: string) => {
    if (seen.has(file)) return;
    seen.add(file);
    const text = readFileSync(file, "utf8");
    hash.update(`${file}\0${text}\0`);
    for (const [, spec] of text.matchAll(RELATIVE_IMPORT)) {
      if (spec !== undefined) walk(sourceOf(resolve(dirname(file), spec)));
    }
  };
  walk(entry);
  return hash.digest("hex").slice(0, 16);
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

function lockHolder(lock: string): number | undefined {
  try {
    const pid = Number(readFileSync(lock, "utf8").trim());
    return Number.isInteger(pid) && pid > 0 ? pid : undefined;
  } catch {
    return undefined;
  }
}

export function claimStart(lock: string): boolean {
  const mine = `${lock}.${process.pid}`;
  writeFileSync(mine, `${process.pid}\n`, { mode: 0o600 });
  try {
    for (let attempt = 0; attempt < 2; attempt += 1) {
      try {
        linkSync(mine, lock);
        return true;
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "EEXIST") throw error;
      }
      const holder = lockHolder(lock);
      if (holder !== undefined && alive(holder)) return false;
      rmSync(lock, { force: true });
    }
    return false;
  } finally {
    rmSync(mine, { force: true });
  }
}

export function releaseStart(lock: string): void {
  if (lockHolder(lock) === process.pid) rmSync(lock, { force: true });
}

type Start = "started" | "shared" | "warm";

interface Server {
  readonly ms: number;
  readonly socket: string;
  readonly start: Start;
}

function startServer(port: number, launcherPid: number, dir: string, code: string): ChildProcess {
  const output = openSync(serverLog(port, dir), "w", 0o600);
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
  return server;
}

async function shotServer(port: number, launcherPid: number, dir: string): Promise<Server> {
  const began = performance.now();
  const file = serverFile(port, dir);
  const code = serverVersion();
  const current = async () => {
    const state = readServer(file);
    if (state === undefined || state.version !== code) return undefined;
    return (await ready(state.socket)) ? state : undefined;
  };
  const held = await current();
  if (held !== undefined) {
    return { ms: performance.now() - began, socket: held.socket, start: "warm" };
  }
  const lock = serverLock(port, dir);
  let spawned: ChildProcess | undefined;
  try {
    while (performance.now() < began + START_WITHIN_MS) {
      const state = await current();
      if (state !== undefined) {
        const start = state.pid === spawned?.pid ? "started" : "shared";
        return { ms: performance.now() - began, socket: state.socket, start };
      }
      if (spawned === undefined && claimStart(lock)) {
        const published = await current();
        if (published !== undefined) {
          releaseStart(lock);
          return { ms: performance.now() - began, socket: published.socket, start: "shared" };
        }
        spawned = startServer(port, launcherPid, dir, code);
      }
      if (spawned !== undefined && (spawned.exitCode !== null || spawned.signalCode !== null)) {
        throw new Error(`the browser for ui:shot did not start: ${logTail(serverLog(port, dir))}`);
      }
      await Bun.sleep(100);
    }
    spawned?.kill();
    throw new Error(
      `the browser for ui:shot did not start within ${START_WITHIN_MS / 1000} s; see ${serverLog(port, dir)}`
    );
  } finally {
    if (spawned !== undefined) releaseStart(lock);
  }
}

class ShotRefused extends Error {}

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
    throw new ShotRefused(
      typeof error === "string" ? error : `the shot server answered ${response.status}`
    );
  }
  return body as Shot;
}

const STARTS: Readonly<Record<Start, string>> = {
  shared: "started by another ui:shot",
  started: "started",
  warm: "warm",
};

async function main(argv: readonly string[]): Promise<number> {
  const began = performance.now();
  const args = parseShotArgs(argv);
  if (typeof args === "string") {
    process.stderr.write(`ui:shot: ${args}\n`);
    return 2;
  }
  const dir = stateDir();
  const launcher = await pickLauncher(dir, args.port);
  if (typeof launcher === "string") {
    process.stderr.write(`ui:shot: ${launcher}\n`);
    return 2;
  }
  const out = args.out === undefined ? mkdtempSync(join(tmpdir(), "ui-shot-")) : resolve(args.out);
  mkdirSync(out, { recursive: true });
  const port = Number(new URL(launcher.pageUrl).port);
  const request: ShotRequest = {
    dark: args.dark,
    expects: args.expects,
    only: args.only,
    out,
    route: args.route,
    target: { fakeUrl: launcher.fakeUrl, pageUrl: launcher.pageUrl, token: launcher.token },
  };
  let server = await shotServer(port, launcher.pid, dir);
  process.stdout.write(
    `ui:shot: ${launcher.pageUrl}${args.route}, browser ${STARTS[server.start]} in ${seconds(server.ms)}, screenshots in ${out}\n`
  );
  let shot: Shot;
  try {
    shot = await requestShot(server.socket, request);
  } catch (error) {
    if (error instanceof ShotRefused) throw error;
    server = await shotServer(port, launcher.pid, dir);
    shot = await requestShot(server.socket, request);
  }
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
