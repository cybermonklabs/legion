/** Provisions and serves the real pre-#6421 Dispatch web bundle (the last commit before pages
 *  named their build on `/ws/live` and in `Dispatch-Web-Build`) for browser proof of the cutover.
 *
 *  The caller may hand a prebuilt `web/` directory (with sibling `COMMIT`) through
 *  `DISPATCH_E2E_LEGACY_WEB_DIST`; otherwise this module reuses or builds one under `os.tmpdir()`
 *  through `packages/envoy/scripts/build-dispatch-build.sh --web-only`. On a shallow checkout that
 *  lacks the pinned commit, it fetches that one commit into a private bare scratch repository under
 *  `os.tmpdir()` rather than touching the checkout's own `.git`.
 */
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  renameSync,
  rmSync,
  statSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, extname, join, relative, resolve } from "node:path";
import { finished } from "node:stream/promises";
import { fileURLToPath } from "node:url";

import { type PipedRunning, Supervisor } from "./local-instance-support";
import type { Page } from "./test";
import { type Dist, distCommit, readDist } from "./two-builds-pair";

/** First parent of #6421's merge commit (`b84ac4499bdb1ac3521f2fbbe8ca9d69c4b75086`): the real
 *  historical bundle that opens `/ws/live` without `web_build`. */
export const LEGACY_PRE_6421_COMMIT = "03f954138111f057bddf7dec881eeadbc4a57966";

/** Optional explicit path to a prebuilt `web/` directory (with sibling `COMMIT`) of
 *  `LEGACY_PRE_6421_COMMIT`, avoiding a cold build when a caller already built it. */
export const LEGACY_WEB_DIST_ENV = "DISPATCH_E2E_LEGACY_WEB_DIST";

const DEFAULT_PUBLIC_REMOTE = "https://github.com/cybermonklabs/legion.git";

export interface LegacyWebDist {
  readonly commit: string;
  readonly dist: Dist;
  readonly source: "env" | "cache" | "built";
}

/** Runs within the caller's row cancellation, including every process the command starts. */
async function runCommand(
  command: string,
  args: readonly string[],
  signal: AbortSignal,
  cwd = process.cwd()
): Promise<string> {
  signal.throwIfAborted();
  const supervisor = new Supervisor();
  const interrupt = () => supervisor.interrupt();
  signal.addEventListener("abort", interrupt, { once: true });
  let running: PipedRunning | undefined;
  let stdout = "";
  let stderr = "";
  try {
    running = supervisor.startPiped(command, [command, ...args], cwd, process.env);
    running.child.stdout.setEncoding("utf8").on("data", (chunk: string) => {
      stdout += chunk;
    });
    running.child.stderr.setEncoding("utf8").on("data", (chunk: string) => {
      stderr += chunk;
    });
    const [code] = await supervisor.untilInterrupted(
      Promise.all([running.exited, finished(running.child.stdout), finished(running.child.stderr)])
    );
    if (code !== 0) throw new Error(`exit ${code ?? running.child.signalCode}`);
    return stdout;
  } catch (error) {
    const detail = [stderr.trim(), stdout.trim()].filter(Boolean).join("\n");
    const failure = signal.aborted ? signal.reason : error;
    throw new Error(
      `${command} ${args.join(" ")} failed (exit ${
        running?.child.exitCode ?? running?.child.signalCode ?? "unknown"
      }): ${detail || String(failure)}`,
      { cause: error }
    );
  } finally {
    signal.removeEventListener("abort", interrupt);
    running?.child.stdout.destroy();
    running?.child.stderr.destroy();
    await supervisor.stop(0);
  }
}

async function hasLocalCommit(
  repoRoot: string,
  commit: string,
  signal: AbortSignal
): Promise<boolean> {
  try {
    await runCommand(
      "git",
      ["-C", repoRoot, "rev-parse", "--verify", "--quiet", `${commit}^{commit}`],
      signal
    );
    return true;
  } catch {
    signal.throwIfAborted();
    return false;
  }
}

async function remoteOriginUrl(repoRoot: string, signal: AbortSignal): Promise<string> {
  try {
    const url = (
      await runCommand("git", ["-C", repoRoot, "remote", "get-url", "origin"], signal)
    ).trim();
    if (url !== "") return url;
  } catch {
    signal.throwIfAborted();
    // Fall back to the public repository when the checkout carries no origin remote.
  }
  return DEFAULT_PUBLIC_REMOTE;
}

function verifyLegacyDir(webDir: string, label: string): Dist {
  const commit = distCommit(webDir);
  if (commit !== LEGACY_PRE_6421_COMMIT) {
    throw new Error(
      `${label} (${webDir}) has COMMIT=${commit ?? "<missing>"}, want ${LEGACY_PRE_6421_COMMIT}. ` +
        `Build it with packages/envoy/scripts/build-dispatch-build.sh --web-only ` +
        `--commit ${LEGACY_PRE_6421_COMMIT} --out <dir> and pass <dir>/web.`
    );
  }
  return readDist(webDir);
}

/** Returns the real pre-#6421 web dist, reusing `DISPATCH_E2E_LEGACY_WEB_DIST` or a `$TMPDIR`
 *  cache when complete, and otherwise building it from `LEGACY_PRE_6421_COMMIT` via
 *  `build-dispatch-build.sh --web-only`. The caller aborts `signal` when its row ends. */
export async function ensureLegacyPre6421WebDist(signal: AbortSignal): Promise<LegacyWebDist> {
  signal.throwIfAborted();
  const given = process.env[LEGACY_WEB_DIST_ENV]?.trim();
  if (given) {
    const webDir = resolve(given);
    return {
      commit: LEGACY_PRE_6421_COMMIT,
      dist: verifyLegacyDir(webDir, LEGACY_WEB_DIST_ENV),
      source: "env",
    };
  }

  const cacheRoot = join(tmpdir(), "dispatch-e2e-legacy-web", LEGACY_PRE_6421_COMMIT);
  const cacheWeb = join(cacheRoot, "web");
  if (existsSync(join(cacheRoot, "COMMIT")) && existsSync(join(cacheWeb, "index.html"))) {
    return {
      commit: LEGACY_PRE_6421_COMMIT,
      dist: verifyLegacyDir(cacheWeb, "cached legacy web dist"),
      source: "cache",
    };
  }

  const repoRoot = fileURLToPath(new URL("../../..", import.meta.url));
  const builder = join(repoRoot, "packages/envoy/scripts/build-dispatch-build.sh");
  mkdirSync(dirname(cacheRoot), { recursive: true });
  const scratch = mkdtempSync(join(tmpdir(), "dispatch-e2e-legacy-web-build-"));
  try {
    const outDir = join(scratch, "out");
    const args = [builder, "--web-only", "--commit", LEGACY_PRE_6421_COMMIT, "--out", outDir];
    if (!(await hasLocalCommit(repoRoot, LEGACY_PRE_6421_COMMIT, signal))) {
      const bareRepo = join(scratch, "repo.git");
      await runCommand("git", ["init", "--bare", bareRepo], signal);
      await runCommand(
        "git",
        [
          `--git-dir=${bareRepo}`,
          "fetch",
          "--depth=1",
          "--no-tags",
          await remoteOriginUrl(repoRoot, signal),
          LEGACY_PRE_6421_COMMIT,
        ],
        signal
      );
      args.push("--repo", bareRepo);
    }
    await runCommand("bash", args, signal, repoRoot);
    verifyLegacyDir(join(outDir, "web"), "freshly built legacy web dist");
    try {
      renameSync(outDir, cacheRoot);
    } catch (error) {
      const code = (error as NodeJS.ErrnoException).code;
      if ((code === "EEXIST" || code === "ENOTEMPTY") && existsSync(join(cacheRoot, "COMMIT"))) {
        return {
          commit: LEGACY_PRE_6421_COMMIT,
          dist: verifyLegacyDir(cacheWeb, "cached legacy web dist"),
          source: "cache",
        };
      }
      throw error;
    }
    return {
      commit: LEGACY_PRE_6421_COMMIT,
      dist: verifyLegacyDir(cacheWeb, "cached legacy web dist"),
      source: "built",
    };
  } finally {
    rmSync(scratch, { force: true, recursive: true });
  }
}

const MIME_TYPES: Readonly<Record<string, string>> = {
  ".css": "text/css; charset=utf-8",
  ".html": "text/html; charset=utf-8",
  ".js": "application/javascript; charset=utf-8",
  ".json": "application/json; charset=utf-8",
  ".mjs": "application/javascript; charset=utf-8",
  ".png": "image/png",
  ".svg": "image/svg+xml",
  ".txt": "text/plain; charset=utf-8",
  ".wasm": "application/wasm",
  ".woff": "font/woff",
  ".woff2": "font/woff2",
};

function contentTypeFor(path: string): string {
  return MIME_TYPES[extname(path).toLowerCase()] ?? "application/octet-stream";
}

function sha256Of(bytes: Buffer): string {
  return createHash("sha256").update(bytes).digest("hex");
}

export interface RoutedLegacyDist {
  readonly servedIndexSha256s: string[];
  readonly servedAssets: Map<string, string>;
}

/** Serves only the SPA document HTML and static assets of `dist` for `page`, leaving `/api/*`,
 *  `/auth/*`, and `/ws/*` untouched against the real Dispatch server. */
export async function routeLegacyDist(
  page: Page,
  dist: Dist,
  origin: string
): Promise<RoutedLegacyDist> {
  const indexBytes = readFileSync(join(dist.dir, "index.html"));
  const indexHash = sha256Of(indexBytes);
  const servedIndexSha256s: string[] = [];
  const servedAssets = new Map<string, string>();
  const resolvedDistDir = resolve(dist.dir);

  // A fulfilled navigation has no network address space. Scope LNA to this context and origin.
  if (page.context().browser()?.browserType().name() === "chromium") {
    await page.context().grantPermissions(["local-network-access"], { origin });
  }

  await page.route("**/*", async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin !== origin) {
      await route.continue();
      return;
    }
    const { pathname } = url;
    if (
      pathname.startsWith("/api/") ||
      pathname.startsWith("/auth/") ||
      pathname.startsWith("/ws/")
    ) {
      await route.continue();
      return;
    }
    if (pathname.startsWith("/assets/") || pathname === "/favicon.svg") {
      const candidate = resolve(resolvedDistDir, pathname.slice(1));
      const rel = relative(resolvedDistDir, candidate);
      if (rel.startsWith("..") || !existsSync(candidate) || !statSync(candidate).isFile()) {
        await route.fulfill({ body: "not found", status: 404 });
        return;
      }
      const bytes = readFileSync(candidate);
      servedAssets.set(pathname, sha256Of(bytes));
      await route.fulfill({
        body: bytes,
        contentType: contentTypeFor(candidate),
        status: 200,
      });
      return;
    }
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) {
      servedIndexSha256s.push(indexHash);
      await route.fulfill({
        body: indexBytes,
        contentType: "text/html; charset=utf-8",
        status: 200,
      });
      return;
    }
    await route.continue();
  });

  return { servedAssets, servedIndexSha256s };
}
