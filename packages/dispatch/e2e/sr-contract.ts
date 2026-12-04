import { readFileSync } from "node:fs";
import { expect, type Locator, type Page, type Route } from "@playwright/test";

import { offlineNoticeText } from "../web/src/features/shell/shell-words";
import { searchPath } from "./search";
import { WRITE_REFUSED } from "./sends";

export function documentedRegions(prefix = "sr-"): Set<string> {
  const doc = readFileSync(new URL("../docs/accessibility.md", import.meta.url), "utf8");
  const ids = new Set<string>();
  for (const [, id] of doc.matchAll(/^- \[(sr-[\w-]+)\]/gm)) {
    if (id?.startsWith(prefix) && id.length > prefix.length) ids.add(id);
  }
  return ids;
}

export function region(scope: Page | Locator, id: string): Locator {
  return scope.locator(`[data-sr="${id}"]`);
}

export async function expectRegion(
  scope: Page | Locator,
  id: string,
  role: "status" | "alert",
  expected?: string | RegExp
): Promise<Locator> {
  const live = region(scope, id);
  await expect(live).toBeVisible();
  await expect(live).toHaveAttribute("role", role);
  if (expected !== undefined) await expect(live).toHaveText(expected);
  return live;
}

export async function denyClipboard(page: Page): Promise<void> {
  await page.evaluate(() => {
    navigator.clipboard.writeText = () =>
      Promise.reject(new DOMException("Copy denied", "NotAllowedError"));
    document.execCommand = () => false;
  });
}

export async function failReferenceSearch(
  page: Page,
  query: string,
  outcome: "unreachable" | "refused"
): Promise<() => Promise<void>> {
  const match = (url: URL) => searchPath(url) && url.searchParams.get("q") === query;
  const intercept = (route: Route) =>
    outcome === "unreachable"
      ? route.abort("failed")
      : route.fulfill({ json: WRITE_REFUSED, status: WRITE_REFUSED.status });
  await page.route(match, intercept);
  return () => page.unroute(match, intercept);
}

export const offlineNoticePattern = new RegExp(
  `^${offlineNoticeText(String.raw`\d{1,2}:\d{2}(?:\s*[AP]M)?`).replaceAll(".", "\\.")}$`,
  "u"
);

export async function expectEmptyNotice(pill: Locator): Promise<void> {
  await expect(pill).toHaveText("");
  await expect(pill).toHaveClass(/\bsr-only\b/u);
}
