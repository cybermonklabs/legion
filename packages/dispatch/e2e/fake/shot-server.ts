import { chmodSync, existsSync, rmSync, statSync, utimesSync } from "node:fs";
import { parseArgs } from "node:util";
import { chromium, type LaunchOptions } from "@playwright/test";

import { chromiumLaunch } from "../chromium-network";
import { type Shot, SIZES, type SizeName, shoot, type Target, warmPages } from "./shot-page";
import { alive, readServer, removeState, serverFile, serverSocket, writeState } from "./ui-state";

const IDLE_MS = 30 * 60_000;
const LOOK_EVERY_MS = 2_000;

export interface ShotRequest {
  readonly dark: boolean;
  readonly expects: readonly string[];
  readonly only: SizeName | undefined;
  readonly out: string;
  readonly route: string;
  readonly target: Target;
}

export function browserOptions(): LaunchOptions {
  const bundled = chromium.executablePath();
  if (!existsSync(bundled)) {
    throw new Error(
      `Playwright has not downloaded chromium (no ${bundled}). Run \`bun run e2e:install\` in packages/dispatch, then run this again.`
    );
  }
  const options: LaunchOptions = { headless: true };
  return process.env.BUN_RUNNER_RUNFILE_ONLY_CHROMIUM_NETLINK ? chromiumLaunch(options) : options;
}

function shotRequest(value: unknown): ShotRequest | undefined {
  if (value === null || typeof value !== "object") return undefined;
  const { dark, expects, only, out, route, target } = value as Record<string, unknown>;
  if (typeof dark !== "boolean" || typeof out !== "string" || typeof route !== "string") {
    return undefined;
  }
  if (!Array.isArray(expects) || !expects.every((text) => typeof text === "string")) {
    return undefined;
  }
  if (only !== undefined && only !== "desktop" && only !== "phone") return undefined;
  if (target === null || typeof target !== "object") return undefined;
  const { fakeUrl, pageUrl, token } = target as Record<string, unknown>;
  if (typeof fakeUrl !== "string" || typeof pageUrl !== "string" || typeof token !== "string") {
    return undefined;
  }
  return { dark, expects, only, out, route, target: { fakeUrl, pageUrl, token } };
}

function touchedAt(file: string): number {
  try {
    return statSync(file).mtimeMs;
  } catch {
    return 0;
  }
}

function touch(file: string): void {
  const now = new Date();
  try {
    utimesSync(file, now, now);
  } catch {
    return;
  }
}

async function serve(): Promise<void> {
  const { values } = parseArgs({
    options: {
      dir: { type: "string" },
      "launcher-pid": { type: "string" },
      port: { type: "string" },
      version: { type: "string" },
    },
    strict: true,
  });
  const port = Number(values.port);
  const launcherPid = Number(values["launcher-pid"]);
  const { dir, version } = values;
  if (dir === undefined || version === undefined) {
    throw new Error(
      "usage: shot-server.ts --dir <dir> --launcher-pid <pid> --port <page port> --version <code>"
    );
  }
  if (!Number.isInteger(port) || !Number.isInteger(launcherPid)) {
    throw new Error(`--port and --launcher-pid take whole numbers, not ${port} and ${launcherPid}`);
  }
  const file = serverFile(port, dir);
  const browser = await chromium.launch(browserOptions());
  const pages = warmPages(browser);
  let queue: Promise<unknown> = Promise.resolve();
  let busy = 0;
  const socket = serverSocket(port, dir, process.pid);
  rmSync(socket, { force: true });
  const server = Bun.serve({
    async fetch(request, listener) {
      const path = new URL(request.url).pathname;
      if (request.method === "GET" && path === "/ready") return new Response("ready");
      if (request.method !== "POST" || path !== "/shot") {
        return new Response("no such", { status: 404 });
      }
      const asked = shotRequest(await request.json().catch(() => undefined));
      if (asked === undefined) {
        return Response.json({ error: "not a shot request" }, { status: 400 });
      }
      listener.timeout(request, 0);
      touch(file);
      busy += 1;
      const run: Promise<Shot> = queue.then(() =>
        shoot(pages, asked.target, {
          dark: asked.dark,
          expects: asked.expects,
          out: asked.out,
          route: asked.route,
          sizes: SIZES.filter((size) => asked.only === undefined || size.name === asked.only),
        })
      );
      queue = run.catch(() => undefined);
      try {
        return Response.json(await run);
      } catch (error) {
        const reason = error instanceof Error ? error.message : String(error);
        return Response.json({ error: reason }, { status: 500 });
      } finally {
        busy -= 1;
      }
    },
    unix: socket,
  });
  chmodSync(socket, 0o600);
  writeState(file, { pid: process.pid, socket, version });
  process.stdout.write(`shot-server: ${socket} for page port ${port}\n`);
  let ending = false;
  const end = async (why: string) => {
    if (ending) return;
    ending = true;
    process.stdout.write(`shot-server: stopping: ${why}\n`);
    removeState(file, process.pid);
    await server.stop(true);
    rmSync(socket, { force: true });
    await browser.close().catch(() => undefined);
    process.exit(0);
  };
  browser.on("disconnected", () => void end("the browser closed"));
  for (const signal of ["SIGINT", "SIGTERM", "SIGHUP"] as const) {
    process.on(signal, () => void end(signal));
  }
  setInterval(() => {
    if (!alive(launcherPid)) {
      void end(`bun run ui (process ${launcherPid}) ended`);
      return;
    }
    if (busy > 0) return;
    if (readServer(file)?.pid !== process.pid) void end(`${file} names another server`);
    else if (Date.now() - touchedAt(file) > IDLE_MS) void end("no shot for 30 minutes");
  }, LOOK_EVERY_MS);
}

if (import.meta.main) await serve();
