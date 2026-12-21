import { test as base, expect } from "./test";

const test = base.extend({
  // Incognito contexts and Chrome's headless shell cannot exercise app installation.
  context: async ({ playwright, baseURL }, use) => {
    const context = await playwright.chromium.launchPersistentContext("", {
      baseURL,
      channel: "chromium",
    });
    try {
      await use(context);
    } finally {
      await context.close();
    }
  },
});

// SLOW(>=2s): Launches full Chromium with a fresh, non-incognito profile.
test("Chromium can install Dispatch", async ({ page }) => {
  await page.goto("/");
  const cdp = await page.context().newCDPSession(page);
  expect.soft((await cdp.send("Page.getInstallabilityErrors")).installabilityErrors).toEqual([]);

  const manifest = await page.request.get("/manifest.webmanifest");
  expect(manifest.status()).toBe(200);
  expect(manifest.headers()["content-type"]).toBe("application/manifest+json");
  expect(await manifest.json()).toMatchObject({
    name: "Dispatch",
    display: "standalone",
    icons: expect.arrayContaining([
      expect.objectContaining({ sizes: "192x192", purpose: "any" }),
      expect.objectContaining({ sizes: "512x512", purpose: "any" }),
      expect.objectContaining({ sizes: "512x512", purpose: "maskable" }),
    ]),
  });
});
