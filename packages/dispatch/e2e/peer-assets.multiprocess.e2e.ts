/** @stack real a loaded page lazy-loads Delivery from the other process without replacing its document */
import { baseUrl, dashboardOrigin } from "./api";
import { pinnedUser } from "./document-delete-processes";
import {
  dispatchProcesses,
  entryChunkOf,
  pinnedTo,
  servesThisTree,
  webDistOf,
} from "./harness-processes";
import type { ProxiedRequest } from "./round-robin-proxy";
import { expect, test } from "./test";

async function proxiedRequests(): Promise<ProxiedRequest[]> {
  const response = await fetch(new URL("/_proxy/requests", baseUrl));
  expect(response.status).toBe(200);
  return (await response.json()) as ProxiedRequest[];
}

const asset = (url: URL) => url.origin === dashboardOrigin && url.pathname.startsWith("/assets/");

for (const source of dispatchProcesses) {
  const peer = source === "a" ? "b" : "a";
  test(`a page loaded on ${source} lazy-loads Delivery from ${peer}`, async ({ browser }) => {
    test.skip(!servesThisTree(source) || !servesThisTree(peer), "both servers must serve this tree");
    const context = await pinnedUser(browser, "alice", source);
    try {
      const page = await context.newPage();
      const assets = new Map<string, number>();
      page.on("response", (response) => {
        const url = new URL(response.url());
        if (asset(url)) assets.set(url.pathname, response.status());
      });
      const entry = entryChunkOf(webDistOf(source));
      const [originalEntry] = await Promise.all([
        page.waitForResponse((response) => {
          const url = new URL(response.url());
          return asset(url) && url.pathname === entry;
        }),
        page.goto("/"),
      ]);
      expect(originalEntry.status()).toBe(200);
      const delivery = page.getByRole("link", { name: "Delivery" });
      await expect(delivery).toBeVisible();
      const alreadyLoaded = new Set(assets.keys());
      const previousRequests = await proxiedRequests();
      expect(previousRequests).toContainEqual(
        expect.objectContaining({ path: entry, upstream: source })
      );

      // Change only the asset requests. Navigation, API calls and sockets keep the original pin.
      await page.route(asset, (route) =>
        route.continue({ headers: { ...route.request().headers(), ...pinnedTo(peer) } })
      );
      const document = await page.evaluateHandle(() => window.document);
      await delivery.click();
      await expect(
        page.getByRole("heading", { name: "Delivery timeline", exact: true })
      ).toBeVisible();
      expect(await document.evaluate((before) => before === window.document)).toBe(true);

      const newAssets = (await proxiedRequests())
        .slice(previousRequests.length)
        .filter(({ path }) => asset(new URL(path, baseUrl)));
      expect(newAssets.filter(({ upstream }) => upstream !== peer)).toEqual([]);
      const newScripts = newAssets
        .map(({ path }) => new URL(path, baseUrl).pathname)
        .filter((path) => path.endsWith(".js") && !alreadyLoaded.has(path));
      expect(
        newScripts.length,
        "Delivery requested JavaScript not loaded before the click"
      ).toBeGreaterThan(0);
      for (const path of newScripts) expect(assets.get(path), path).toBe(200);

      const peerEntry = await fetch(new URL(entry, baseUrl), { headers: pinnedTo(peer) });
      expect(peerEntry.status).toBe(200);
      expect(await peerEntry.text()).toBe(await originalEntry.text());

      const missingPath = "/assets/unpublished-peer-asset.js";
      const missing = await page.evaluate(async (path) => {
        const response = await fetch(path, { headers: { accept: "text/html" } });
        return {
          status: response.status,
          contentType: response.headers.get("content-type"),
          text: await response.text(),
        };
      }, missingPath);
      expect(missing.status).toBe(404);
      expect(missing.contentType).toMatch(/^application\/json\b/);
      expect(JSON.parse(missing.text)).toEqual({ code: "STATIC_NOT_FOUND", error: "not found" });
      expect(await proxiedRequests()).toContainEqual(
        expect.objectContaining({ path: missingPath, upstream: peer })
      );
    } finally {
      await context.close();
    }
  });
}
