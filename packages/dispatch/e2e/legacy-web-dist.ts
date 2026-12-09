/** Provisions and serves the real pre-#6421 Dispatch web bundle (the last commit before pages
 *  named their build on `/ws/live` and in `Dispatch-Web-Build`) for browser proof of the cutover.
 *
 *  The caller may hand a prebuilt `web/` directory (with sibling `COMMIT`) through
 *  `DISPATCH_E2E_LEGACY_WEB_DIST`; otherwise this module reuses or builds one under `os.tmpdir()`
 *  through `packages/envoy/scripts/build-dispatch-build.sh --web-only`. On a shallow checkout that
 *  lacks the pinned commit, it fetches that one commit into a private bare scratch repository under
 *  `os.tmpdir()` rather than touching the checkout's own `.git`.
 */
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
import { dirname, join, relative, resolve } from "node:path";
import { finished } from "node:stream/promises";
import { fileURLToPath } from "node:url";

import { type PipedRunning, Supervisor } from "./local-instance-support";
import type { Page } from "./test";
import { loadsDocument } from "./traffic";
import { type Dist, distCommit, readDist } from "./two-builds-pair";

/** First parent of #6421's merge commit (`b84ac4499bdb1ac3521f2fbbe8ca9d69c4b75086`): the real
 *  historical bundle that opens `/ws/live` without `web_build`. */
export const LEGACY_PRE_6421_COMMIT = "03f954138111f057bddf7dec881eeadbc4a57966";

/** Optional explicit path to a prebuilt `web/` directory (with sibling `COMMIT`) of
 *  `LEGACY_PRE_6421_COMMIT`, avoiding a cold build when a caller already built it. */
export const LEGACY_WEB_DIST_ENV = "DISPATCH_E2E_LEGACY_WEB_DIST";

const DEFAULT_PUBLIC_REMOTE = "https://github.com/cybermonklabs/legion.git";

export interface LegacyWebDist {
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

function verifyLegacyCommit(webDir: string, label: string): void {
  const commit = distCommit(webDir);
  if (commit !== LEGACY_PRE_6421_COMMIT) {
    throw new Error(
      `${label} (${webDir}) has COMMIT=${commit ?? "<missing>"}, want ${LEGACY_PRE_6421_COMMIT}. ` +
        `Build it with packages/envoy/scripts/build-dispatch-build.sh --web-only ` +
        `--commit ${LEGACY_PRE_6421_COMMIT} --out <dir> and pass <dir>/web.`
    );
  }
}

/** Returns the real pre-#6421 web dist, reusing `DISPATCH_E2E_LEGACY_WEB_DIST` or a `$TMPDIR`
 *  cache when complete, and otherwise building it from `LEGACY_PRE_6421_COMMIT` via
 *  `build-dispatch-build.sh --web-only`. The caller aborts `signal` when its row ends. */
export async function ensureLegacyPre6421WebDist(signal: AbortSignal): Promise<LegacyWebDist> {
  signal.throwIfAborted();
  const given = process.env[LEGACY_WEB_DIST_ENV]?.trim();
  if (given) {
    const webDir = resolve(given);
    verifyLegacyCommit(webDir, LEGACY_WEB_DIST_ENV);
    return {
      dist: readDist(webDir),
      source: "env",
    };
  }

  const cacheRoot = join(tmpdir(), "dispatch-e2e-legacy-web", LEGACY_PRE_6421_COMMIT);
  const cacheWeb = join(cacheRoot, "web");
  if (existsSync(cacheRoot)) {
    verifyLegacyCommit(cacheWeb, "cached legacy web dist");
    return {
      dist: readDist(cacheWeb),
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
          DEFAULT_PUBLIC_REMOTE,
          LEGACY_PRE_6421_COMMIT,
        ],
        signal
      );
      args.push("--repo", bareRepo);
    }
    await runCommand("bash", args, signal, repoRoot);
    verifyLegacyCommit(join(outDir, "web"), "freshly built legacy web dist");
    let source: LegacyWebDist["source"] = "built";
    try {
      renameSync(outDir, cacheRoot);
    } catch (error) {
      const code = (error as NodeJS.ErrnoException).code;
      if (code !== "EEXIST" && code !== "ENOTEMPTY") throw error;
      source = "cache";
    }
    verifyLegacyCommit(cacheWeb, "cached legacy web dist");
    return {
      dist: readDist(cacheWeb),
      source,
    };
  } finally {
    rmSync(scratch, { force: true, recursive: true });
  }
}

export interface RoutedLegacyDist {
  readonly navigationCount: number;
}

/** Serves only the SPA document HTML and static assets of `dist` for `page`, leaving `/api/*`,
 *  `/auth/*`, and `/ws/*` untouched against the real Dispatch server. */
export async function routeLegacyDist(
  page: Page,
  dist: Dist,
  origin: string
): Promise<RoutedLegacyDist> {
  const indexBytes = readFileSync(join(dist.dir, "index.html"));
  const routed = { navigationCount: 0 };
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
      if (rel.startsWith("..") || !statSync(candidate, { throwIfNoEntry: false })?.isFile()) {
        await route.fulfill({ body: "not found", status: 404 });
        return;
      }
      await route.fulfill({ path: candidate });
      return;
    }
    if (loadsDocument(page, request)) {
      routed.navigationCount += 1;
      await route.fulfill({
        body: indexBytes,
        contentType: "text/html; charset=utf-8",
        status: 200,
      });
      return;
    }
    await route.continue();
  });

  return routed;
}
