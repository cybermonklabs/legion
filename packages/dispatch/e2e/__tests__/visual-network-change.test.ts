// The control of the visual harness's half of INFRA-7852's rows-md 216 (INFRA-8090), on the two
// control commits alone: no merged head holds this file or e2e/visual-run.sh's `VISUAL_RUN_PROBE`
// seam, since a test whose subject is test tooling goes into no merged head.
//
// Chromium fails every request that is waiting for a connection with `net::ERR_NETWORK_CHANGED`
// when the network namespace it runs in gains or loses an address, and a page waits for one
// whenever it holds six to one origin already. This row starts the review's own container through
// e2e/visual-run.sh, with the real `docker` and the seam `VISUAL_RUN_PROBE`, so every `docker run`
// argument is the script's, and stands in for the stack with a `bun` whose one port is the row's
// server. The probe there (`visual-network-probe.ts`) opens six requests the server holds, then
// navigates on the same origin; once that navigation is sent, the row adds a network on the host
// and removes it, holds on a moment, and answers the six. The navigation must end with the page's
// text: on the host's own network (`--network host`) it ends with `net::ERR_NETWORK_CHANGED`.
// The script is a process this row drives rather than waits for, and is stopped in the `finally`.
// It needs docker, so outside GitHub Actions a host without it skips the row, and under GitHub
// Actions the row fails by name there (`hostGate`).
import { afterEach, expect, test } from "bun:test";
import { spawn } from "node:child_process";
import { chmodSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
/** The host's own docker, read before any directory of this file's goes first on a PATH. */
const docker = hostTool("docker");
const rowCleanup: (() => void)[] = [];
afterEach(() => {
  for (const cleanup of rowCleanup.splice(0).reverse()) cleanup();
});

/** The probe e2e/visual-run.sh runs in the container in Playwright's place. */
const probe = fileURLToPath(new URL("./visual-network-probe.ts", import.meta.url));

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

/** An HTML answer holding `body`, with an icon of its own, so no favicon request takes a
 *  connection the row counts. */
function page(body: string): Response {
  return new Response(`<!doctype html><link rel="icon" href="data:,">${body}`, {
    headers: { "content-type": "text/html" },
  });
}

hostGate({ programs: ["docker"] }).describe("the visual harness's own network", () => {
  const networkRun = temporaryDirectories("visual-network-change");

  test(
    "a navigation of the visual harness's browser outlives the host adding and removing a network",
    async () => {
      const dockerPath = docker ?? "docker";
      // The pull is the `listing` bound's: no bound of this table is read for a pull of the
      // pinned image, and this row is a control, not a row of the suite.
      const pulled = await runBounded({
        argv: [dockerPath, "pull", pinnedImage()],
        bound: "listing",
        from: import.meta.url,
      });
      expect({ code: pulled.code, stderr: pulled.stderr }).toEqual({
        code: 0,
        stderr: pulled.stderr,
      });

      const asked: string[] = [];
      let held = 0;
      const allHeld = Promise.withResolvers<void>();
      const navigating = Promise.withResolvers<void>();
      const release = Promise.withResolvers<void>();
      const server = Bun.serve({
        hostname: "127.0.0.1",
        // The held answers outlast Bun's 10 s default for an idle connection on a slow runner.
        idleTimeout: 0,
        port: 0,
        async fetch(request) {
          const { pathname } = new URL(request.url);
          asked.push(pathname);
          if (pathname === "/start") {
            return page(
              `<script>for (let at = 0; at < ${heldConnections}; at += 1) fetch("/hold/" + at);</script>`
            );
          }
          if (pathname.startsWith("/hold/")) {
            held += 1;
            if (held === heldConnections) allHeld.resolve();
            await release.promise;
            return new Response("held");
          }
          if (pathname === "/held") {
            await allHeld.promise;
            return new Response("held");
          }
          if (pathname === "/navigating") {
            navigating.resolve();
            await release.promise;
            return new Response("released");
          }
          if (pathname === "/target") return page(`<p>${pageText}</p>`);
          return new Response("", { status: 404 });
        },
      });
      const stopServer = () => {
        release.resolve();
        server.stop(true);
      };
      rowCleanup.push(stopServer);

      const directory = networkRun();
      const bin = join(directory, "bin");
      mkdirSync(bin);
      writeFileSync(
        join(bin, "bun"),
        `#!/bin/sh
case "$1" in
  e2e/harness-up.ts)
    echo "export DISPATCH_E2E_PORT=${server.port}"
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
          ...Object.fromEntries(
            Object.entries(process.env).filter(([name]) => name.startsWith("DOCKER_"))
          ),
          HOME: process.env.HOME,
          NETWORK_ROW_BUN: process.execPath,
          PATH: `${bin}:${dirname(dockerPath)}:/usr/bin:/bin`,
          TMPDIR: directory,
          VISUAL_RUN_PROBE: probe,
        },
        stdio: ["ignore", "pipe", "pipe"],
      });
      const stopScript = () => {
        if (script.exitCode === null && script.signalCode === null && script.pid !== undefined) {
          try {
            process.kill(-script.pid, "SIGTERM");
          } catch {
            // Its group has gone already.
          }
        }
      };
      rowCleanup.push(stopScript);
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
        network = `dispatch-visual-network-${process.pid}-${server.port}`;
        for (const step of ["create", "rm"] as const) {
          const changed = await runBounded({
            argv: [dockerPath, "network", step, network],
            bound: "short",
            from: import.meta.url,
          });
          expect({ code: changed.code, step, stderr: changed.stderr }).toEqual({
            code: 0,
            step,
            stderr: changed.stderr,
          });
        }
        network = undefined;
        await Bun.sleep(heldAfterChangeMs);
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
        stopScript();
        if (network !== undefined) {
          await runBounded({
            argv: [dockerPath, "network", "rm", network],
            bound: "short",
            from: import.meta.url,
          });
        }
        stopServer();
      }
    },
    rowLimit("listing", "short", "short", "short", "short")
  );
});
