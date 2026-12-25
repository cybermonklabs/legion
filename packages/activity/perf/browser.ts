import assert from "node:assert/strict";
import { type Browser, chromium, type Page, type Response } from "@playwright/test";
import { rolesSchema, timelineSchema } from "../shared/timeline";
import { largeQuery, missingQuery, verifyLarge, verifyMissing } from "./expectations";
import {
  artifactDirectory,
  caller,
  callerHeader,
  type Fixture,
  withFixture,
  withServer,
} from "./support";

const viewports = [
  { width: 1280, height: 800 },
  { width: 390, height: 844 },
];
const paintBudget = 2_000;
const actionBudget = 300;

async function afterPaint(page: Page) {
  await page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    return promise;
  });
}

function responseFor(page: Page, base: URL, path: string) {
  return page.waitForResponse(
    (response) => {
      const url = new URL(response.url());
      return (
        url.origin === base.origin && url.pathname === path && response.request().method() === "GET"
      );
    },
    { timeout: paintBudget }
  );
}

async function verifyRoles(page: Page, base: URL, generation: string) {
  const expand = page.getByRole("button", { name: "Expand LINUX-1000", exact: true });
  await expand.scrollIntoViewIfNeeded();
  const painted = page.getByRole("button", { name: "Expand Worker for LINUX-1000", exact: true });
  assert.equal(await painted.count(), 0, "Role detail was already present before expansion");
  const rolesResponse = responseFor(page, base, "/api/timeline/roles");
  const started = performance.now();
  const [response] = await Promise.all([rolesResponse, expand.click({ timeout: actionBudget })]);
  await painted.waitFor({ state: "visible", timeout: actionBudget });
  await afterPaint(page);
  const elapsed = performance.now() - started;
  assert.equal(response.status(), 200, response.url());
  assert.equal(new URL(response.url()).searchParams.get("issue"), "LINUX-1000");
  const roles = rolesSchema.parse(await response.json());
  assert.deepEqual(roles.receipt.scope, { kind: "project", project: "LINUX" });
  assert.equal(roles.receipt.generation, generation);
  assert.equal(roles.roles.length, 1);
  assert.equal(roles.roles[0]?.role, "worker");
  assert.equal(roles.roles[0]?.sessions, 152);
  assert.ok(
    elapsed <= actionBudget,
    `Painted role detail in ${elapsed.toFixed(1)} ms, over ${actionBudget} ms`
  );
  return elapsed;
}

async function visit(
  browser: Browser,
  base: URL,
  fixture: Fixture,
  viewport: (typeof viewports)[number],
  missing: boolean
) {
  const context = await browser.newContext({
    viewport,
    locale: "en-US",
    extraHTTPHeaders: { [callerHeader]: caller },
  });
  try {
    const page = await context.newPage();
    // Fix the URL's rolling window, not the browser's animation or performance clocks.
    await page.clock.setFixedTime(fixture.to);
    const errors: string[] = [];
    const assets = new Set<string>();
    page.on("pageerror", (error) => errors.push(error.message));
    page.on("response", (response: Response) => {
      const url = new URL(response.url());
      const type = response.request().resourceType();
      if (url.origin === base.origin && url.pathname.startsWith("/assets/") && response.ok())
        assets.add(type);
    });

    const query = missing ? missingQuery : largeQuery;
    const address = new URL(`/timeline?${query}`, base).href;
    const minimap = page.getByTestId("timeline-result").locator(".minimap-plot canvas").first();
    for (const phase of missing ? ["wrong scope"] : ["cold", "warm"]) {
      const pending = responseFor(page, base, "/api/timeline");
      const started = performance.now();
      const options = { waitUntil: "commit", timeout: paintBudget } as const;
      const [document, response] = await Promise.all([
        phase === "warm" ? page.reload(options) : page.goto(address, options),
        pending,
      ]);
      assert.equal(document?.status(), 200, `${phase}: ${address}`);
      assert.equal(response.status(), 200, response.url());
      if (missing) {
        await page
          .getByRole("heading", { name: "No issues in this scope", exact: true })
          .waitFor({ timeout: paintBudget });
        await page
          .getByRole("main")
          .getByText("DEMO-999999", { exact: true })
          .waitFor({ timeout: paintBudget });
        assert.equal(await minimap.count(), 0, "An empty scope must not draw the chart");
      } else {
        await Promise.all([
          page
            .getByRole("button", { name: "Expand LINUX-1000", exact: true })
            .waitFor({ timeout: paintBudget }),
          page
            .getByText("25,583 linked sessions", { exact: true })
            .waitFor({ timeout: paintBudget }),
          minimap.waitFor({ timeout: paintBudget }),
        ]);
      }
      await afterPaint(page);
      if (!missing) {
        const pixels = await minimap.evaluate((element) => {
          if (!(element instanceof HTMLCanvasElement) || !element.width || !element.height)
            return null;
          const context = element.getContext("2d");
          if (!context) return null;
          // Hidden axes leave the top margin transparent. The fixture's bars cross the centre row.
          const top = context.getImageData(0, 0, element.width, 1).data;
          const middle = context.getImageData(
            0,
            Math.floor(element.height / 2),
            element.width,
            1
          ).data;
          let margin = 0;
          let bars = 0;
          for (let alpha = 3; alpha < middle.length; alpha += 4) {
            if (top[alpha]) margin++;
            if (middle[alpha]) bars++;
          }
          return { width: element.width, bars, margin };
        });
        assert.ok(
          pixels && pixels.margin === 0 && pixels.bars >= pixels.width / 4,
          `${phase}: ${address} did not draw activity bars (${JSON.stringify(pixels)})`
        );
      }
      const elapsed = performance.now() - started;
      const data = timelineSchema.parse(await response.json());
      if (missing) verifyMissing(data, fixture);
      else verifyLarge(data, fixture);
      assert.equal(
        Date.parse(data.receipt.window.from),
        fixture.to - (missing ? 24 : 168) * 3_600_000
      );
      assert.ok(
        assets.has("script") && assets.has("stylesheet"),
        "Chromium did not receive both built JavaScript and CSS"
      );
      assert.ok(
        elapsed <= paintBudget,
        `${phase}: ${address} painted in ${elapsed.toFixed(1)} ms, over ${paintBudget} ms`
      );
      console.log(
        `${viewport.width}x${viewport.height} ${phase} ${query}: useful paint ${elapsed.toFixed(1)} ms`
      );
    }
    if (!missing) {
      const action = await verifyRoles(page, base, fixture.generation);
      console.log(
        `${viewport.width}x${viewport.height} ${query}: painted role detail ${action.toFixed(1)} ms`
      );
    }
    assert.deepEqual(errors, [], `Page errors at ${viewport.width}x${viewport.height}`);
  } finally {
    await context.close();
  }
}

const artifact = artifactDirectory();
await withFixture(async (fixture) => {
  const browser = await chromium.launch();
  try {
    for (const viewport of viewports) {
      await withServer(artifact, fixture, async (base) => {
        await visit(browser, base, fixture, viewport, false);
        await visit(browser, base, fixture, viewport, true);
      });
    }
  } finally {
    await browser.close();
  }
});
