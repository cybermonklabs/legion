/** @stack real The server provides the manifest with its media type and the icons Chromium needs for installation. */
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
test("Chromium can install Dispatch", async ({ baseURL, context, page }) => {
  const origin = new URL("/", baseURL);
  await context.addCookies([{ name: "manifest-session", value: "signed-in", url: origin.href }]);
  // An identity proxy redirects requests that lack the sign-in cookie.
  await context.route(new URL("/manifest.webmanifest", origin).href, async (route) => {
    const cookies = await route.request().headerValue("cookie");
    if (cookies?.split(/;\s*/).includes("manifest-session=signed-in")) {
      await route.continue();
    } else {
      await route.fulfill({ status: 302, headers: { location: "https://sign-in.invalid/" } });
    }
  });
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
