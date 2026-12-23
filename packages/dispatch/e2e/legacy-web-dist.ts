import { spawnSync } from "node:child_process";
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
import { fileURLToPath } from "node:url";

import type { Page } from "./test";
import { loadsDocument } from "./traffic";
import { type Dist, distCommit, readDist } from "./two-builds-pair";

export const LEGACY_PRE_6421_COMMIT = "03f954138111f057bddf7dec881eeadbc4a57966";

export const LEGACY_WEB_DIST_ENV = "DISPATCH_E2E_LEGACY_WEB_DIST";

const ARCHIVE = fileURLToPath(new URL("../legacy-web-dist.tgz", import.meta.url));

export interface LegacyWebDist {
  readonly dist: Dist;
  readonly source: "env" | "archive";
}

function verifyLegacyCommit(webDir: string, label: string): void {
  const commit = distCommit(webDir);
  if (commit !== LEGACY_PRE_6421_COMMIT) {
    throw new Error(
      `${label} (${webDir}) has COMMIT=${commit ?? "<missing>"}, want ${LEGACY_PRE_6421_COMMIT}. ` +
        `Rebuild packages/dispatch/legacy-web-dist.tgz with packages/dispatch/scripts/build-legacy-web-dist.sh.`
    );
  }
}

export async function ensureLegacyPre6421WebDist(signal: AbortSignal): Promise<LegacyWebDist> {
  signal.throwIfAborted();
  const given = process.env[LEGACY_WEB_DIST_ENV]?.trim();
  if (given) {
    const webDir = resolve(given);
    verifyLegacyCommit(webDir, LEGACY_WEB_DIST_ENV);
    return { dist: readDist(webDir), source: "env" };
  }
  const root = join(tmpdir(), "dispatch-e2e-legacy-web", LEGACY_PRE_6421_COMMIT);
  const web = join(root, "web");
  if (!existsSync(root)) {
    mkdirSync(dirname(root), { recursive: true });
    const scratch = mkdtempSync(join(dirname(root), "unpack-"));
    try {
      const unpacked = spawnSync("tar", ["-xzf", ARCHIVE, "-C", scratch], { encoding: "utf8" });
      if (unpacked.status !== 0) {
        throw new Error(
          `tar -xzf ${ARCHIVE} failed: ${unpacked.stderr || unpacked.error?.message}`
        );
      }
      try {
        renameSync(scratch, root);
      } catch (error) {
        const code = (error as NodeJS.ErrnoException).code;
        if (code !== "EEXIST" && code !== "ENOTEMPTY") throw error;
      }
    } finally {
      rmSync(scratch, { force: true, recursive: true });
    }
  }
  verifyLegacyCommit(web, ARCHIVE);
  return { dist: readDist(web), source: "archive" };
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
