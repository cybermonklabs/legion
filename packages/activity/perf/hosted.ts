import assert from "node:assert/strict";
import { chromium } from "@playwright/test";
import { timelineSchema } from "../shared/timeline";

const [origin, revision, shape] = Bun.argv.slice(2);
assert.ok(
  origin && revision && (shape === "1280x800" || shape === "390x844"),
  "Usage: bun perf/hosted.ts <origin> <revision> <1280x800|390x844>"
);
const base = new URL(origin);
assert.ok(
  base.protocol === "https:" || (base.protocol === "http:" && base.hostname === "127.0.0.1"),
  "Use HTTPS on the tailnet or HTTP on loopback."
);
const headers: Record<string, string> =
  base.hostname === "127.0.0.1"
    ? { "Tailscale-User-Login": "activity-preview-probe@localhost" }
    : {};
const preview = await fetch(new URL("/api/preview", base), {
  headers,
  signal: AbortSignal.timeout(2_000),
});
assert.equal(preview.status, 200);
assert.equal(preview.headers.get("cache-control"), "no-store");
assert.equal((await preview.json()).revision, revision);

const width = shape === "1280x800" ? 1280 : 390;
const height = shape === "1280x800" ? 800 : 844;
const roots = ["VLX-5003", "VLX-5011"];
const address = new URL("/timeline?hours=24", base);
for (const root of roots) address.searchParams.append("root", root);
const browser = await chromium.launch();
try {
  const page = await browser.newPage({ viewport: { width, height }, extraHTTPHeaders: headers });
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  for (const phase of ["cold", "warm"]) {
    const api = page.waitForResponse(
      (response) => {
        const url = new URL(response.url());
        return url.origin === base.origin && url.pathname === "/api/timeline";
      },
      { timeout: 2_000 }
    );
    const start = performance.now();
    const options = { waitUntil: "commit", timeout: 2_000 } as const;
    const [document, response] = await Promise.all([
      phase === "cold" ? page.goto(address.href, options) : page.reload(options),
      api,
    ]);
    assert.equal(document?.status(), 200);
    assert.equal(response.status(), 200);
    const canvas = page.getByTestId("timeline-result").locator(".minimap-plot canvas").first();
    await canvas.waitFor({ state: "visible", timeout: 2_000 });
    await page.evaluate(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
      return promise;
    });
    const ink = await canvas.evaluate((element) => {
      if (!(element instanceof HTMLCanvasElement)) return false;
      return element
        .getContext("2d")
        ?.getImageData(0, 0, element.width, element.height)
        .data.some((value, index) => index % 4 === 3 && value > 0);
    });
    const paintedMs = performance.now() - start;
    const { receipt, totals, issues } = timelineSchema.parse(await response.json());
    assert.deepEqual(receipt.scope, { kind: "roots", roots });
    assert.ok(
      receipt.generation && totals.issues > 0 && totals.sessions > 0 && issues.rows.length > 0,
      "The preview did not read a populated generation for these roots."
    );
    assert.ok(ink, "The activity chart did not draw data.");
    assert.deepEqual(errors, []);
    console.log(
      JSON.stringify({ revision, shape, phase, paintedMs, generation: receipt.generation, totals })
    );
    assert.ok(paintedMs <= 2_000, `First useful paint took ${paintedMs.toFixed(1)} ms.`);
  }
} finally {
  await browser.close();
}
