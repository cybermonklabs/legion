import { readFileSync, statSync } from "node:fs";
import { join, relative, resolve } from "node:path";

import type { Page } from "./test";
import { loadsDocument } from "./traffic";
import type { Dist } from "./two-builds-pair";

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
