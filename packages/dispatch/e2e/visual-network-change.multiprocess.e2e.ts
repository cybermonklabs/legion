// The control of the visual harness's half of INFRA-7852's rows-md 216 (INFRA-8090), on the two
// control commits alone: no merged head holds this file or e2e/visual-run.sh's `VISUAL_RUN_PROBE`
// seam, since a test whose subject is test tooling goes into no merged head. It is a multiprocess
// spec so that CI's `e2e_multiprocess` step, which runs on a host with Docker and the network, runs
// it with the specs it already selects (`multiprocessSpecs`); it uses no fixture of that project.
//
// Chromium fails every request that is waiting for a connection with `net::ERR_NETWORK_CHANGED`
// when the network namespace it runs in gains or loses an address, and a page waits for one
// whenever it holds six to one origin already. This row starts the review's own container through
// e2e/visual-run.sh, with the real `docker` and the seam `VISUAL_RUN_PROBE`, so every `docker run`
// argument is the script's, and stands in for the stack with a `bun` whose one port is the row's
// server. The probe there (`__tests__/visual-network-probe.ts`) opens six requests the server
// holds, then navigates on the same origin; once that navigation is sent, the row adds a network on
// the host and removes it, holds on a moment, and answers the six. The navigation must end with the
// page's text: on the host's own network (`--network host`) it ends with `net::ERR_NETWORK_CHANGED`.
// The script is a process this row drives rather than waits for, and is stopped in the `finally`.
// It needs docker and bun, so a host without either skips the row, and under GitHub Actions the
// row fails by name there.
import { execFile, spawn } from "node:child_process";
import { accessSync, chmodSync, constants, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import { tmpdir } from "node:os";
import { delimiter, dirname, join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import { expect, test } from "@playwright/test";

const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));
const probe = fileURLToPath(new URL("./__tests__/visual-network-probe.ts", import.meta.url));

/** The first `name` on this process's PATH, or undefined. */
function onPath(name: string): string | undefined {
  for (const directory of (process.env.PATH ?? "").split(delimiter)) {
    if (directory === "") continue;
    const candidate = join(directory, name);
    try {
      accessSync(candidate, constants.X_OK);
      return candidate;
    } catch {
      // Not here.
    }
  }
  return undefined;
}

const docker = onPath("docker");
const bun = onPath("bun");

/** How many requests the page holds: every connection Chromium opens to one origin, so the
 *  navigation after them waits for a connection. */
const heldConnections = 6;

/** How long the row keeps the page's requests held once the host has added and removed its
 *  network: the time the browser is given to see the change while its navigation still waits for
 *  a connection. It is the forcing's own hold, not a wait for anything. */
const heldAfterChangeMs = 1_000;

/** The text of the page the probe's navigation opens. */
const pageText = "the page outlived the host's network change";

/** The visual review's pinned image, as e2e/visual-run.sh names it, once. */
function pinnedImage(): string {
  const script = readFileSync(join(dispatchPackage, "e2e/visual-run.sh"), "utf8");
  const named = /ghcr\.io\/cybermonklabs\/legion\/ci@sha256:[0-9a-f]{64}/.exec(script);
  if (named === null) throw new Error("e2e/visual-run.sh names no pinned image");
  return named[0];
}

/** Runs `argv` to its end, or kills it at `ms`, and answers its exit code and its stderr. */
function run(argv: readonly string[], ms: number): Promise<{ code: number | null; stderr: string }> {
  const [program, ...args] = argv;
  const { promise, resolve } = Promise.withResolvers<{ code: number | null; stderr: string }>();
  execFile(program ?? "", args, { timeout: ms, maxBuffer: 64 * 1024 * 1024 }, (error, _stdout, stderr) => {
    const code = error === null ? 0 : typeof error.code === "number" ? error.code : null;
    resolve({ code, stderr: String(stderr) });
  });
  return promise;
}

function page(response: ServerResponse, body: string): void {
  response.writeHead(200, { "content-type": "text/html" });
  response.end(`<!doctype html><link rel="icon" href="data:,">${body}`);
}

test("a navigation of the visual harness's browser outlives the host adding and removing a network", async () => {
  if (docker === undefined || bun === undefined) {
    const missing = [docker === undefined ? "docker" : "", bun === undefined ? "bun" : ""].filter(Boolean).join(" and ");
    if (process.env.GITHUB_ACTIONS === "true") throw new Error(`this row needs ${missing} on PATH, and this GitHub Actions host has none`);
    test.skip(true, `this host has no ${missing} on PATH`);
    return;
  }
  // The pull of the pinned image and the review container's start take minutes on a cold host;
  // this row is a control, not a row of the suite.
  test.setTimeout(900_000);

  const pulled = await run([docker, "pull", pinnedImage()], 600_000);
  expect(pulled).toEqual({ code: 0, stderr: pulled.stderr });

  const asked: string[] = [];
  let held = 0;
  const allHeld = Promise.withResolvers<void>();
  const navigating = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const server = createServer((request: IncomingMessage, response: ServerResponse) => {
    const pathname = new URL(request.url ?? "/", "http://127.0.0.1").pathname;
    asked.push(pathname);
    if (pathname === "/start") {
      page(response, `<script>for (let at = 0; at < ${heldConnections}; at += 1) fetch("/hold/" + at);</script>`);
    } else if (pathname.startsWith("/hold/")) {
      held += 1;
      if (held === heldConnections) allHeld.resolve();
      void release.promise.then(() => response.end("held"));
    } else if (pathname === "/held") {
      void allHeld.promise.then(() => response.end("held"));
    } else if (pathname === "/navigating") {
      navigating.resolve();
      void release.promise.then(() => response.end("released"));
    } else if (pathname === "/target") {
      page(response, `<p>${pageText}</p>`);
    } else {
      response.writeHead(404).end();
    }
  });
  // The held answers outlast Node's default timeouts for an idle request on a slow runner.
  server.requestTimeout = 0;
  server.headersTimeout = 0;
  server.keepAliveTimeout = 0;
  const listening = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", () => listening.resolve());
  await listening.promise;
  const address = server.address();
  const port = typeof address === "object" && address !== null ? address.port : 0;

  const directory = mkdtempSync(join(tmpdir(), "visual-network-change-"));
  const bin = join(directory, "bin");
  mkdirSync(bin);
  writeFileSync(
    join(bin, "bun"),
    `#!/bin/sh
case "$1" in
  e2e/harness-up.ts)
    echo "export DISPATCH_E2E_PORT=${port}"
    echo 'export DISPATCH_E2E_REUSE_SERVERS=1'
    exec sleep 600 ;;
  e2e/visual-seed.ts) echo '{}' > "$2" ;;
  *) exec "$NETWORK_ROW_BUN" "$@" ;;
esac
`
  );
  chmodSync(join(bin, "bun"), 0o755);
  const script = spawn("sh", ["e2e/visual-run.sh"], {
    cwd: dispatchPackage,
    detached: true,
    env: {
      ...Object.fromEntries(Object.entries(process.env).filter(([name]) => name.startsWith("DOCKER_"))),
      HOME: process.env.HOME,
      NETWORK_ROW_BUN: bun,
      PATH: `${bin}:${dirname(docker)}:/usr/bin:/bin`,
      TMPDIR: directory,
      VISUAL_RUN_PROBE: probe,
    },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let stdout = "";
  let stderr = "";
  script.stdout.setEncoding("utf8").on("data", (chunk: string) => {
    stdout += chunk;
  });
  script.stderr.setEncoding("utf8").on("data", (chunk: string) => {
    stderr += chunk;
  });
  const closed = Promise.withResolvers<number | null>();
  script.on("close", (code) => closed.resolve(code));
  let network: string | undefined;
  try {
    const first = await Promise.race([
      navigating.promise.then(() => "navigating" as const),
      closed.promise.then(() => "ended" as const),
    ]);
    if (first === "ended") {
      throw new Error(
        `e2e/visual-run.sh ended before the probe's navigation was sent; the server was ` +
          `asked for ${asked.join(", ") || "nothing"}.\n${stderr}`
      );
    }
    // The forcing: the host gains a network and loses it while the navigation waits.
    network = `dispatch-visual-network-${process.pid}-${port}`;
    for (const step of ["create", "rm"] as const) {
      const changed = await run([docker, "network", step, network], 60_000);
      expect({ ...changed, step }).toEqual({ code: 0, step, stderr: changed.stderr });
    }
    network = undefined;
    await sleep(heldAfterChangeMs);
    release.resolve();
    const code = await closed.promise;
    expect(stdout).not.toContain("ERR_NETWORK_CHANGED");
    expect({ code, navigation: stdout.trim().split("\n").at(-1), stderr }).toEqual({
      code: 0,
      navigation: JSON.stringify({ text: pageText }),
      stderr,
    });
  } finally {
    release.resolve();
    if (script.exitCode === null && script.signalCode === null && script.pid !== undefined) {
      try {
        process.kill(-script.pid, "SIGTERM");
      } catch {
        // Its group has gone already.
      }
    }
    if (network !== undefined) await run([docker, "network", "rm", network], 60_000);
    server.closeAllConnections();
    server.close();
    rmSync(directory, { force: true, recursive: true });
  }
});
