/** @stack real
 *  Its one row times a signed-in deployed Dispatch: the time from a keystroke to a selectable
 *  picker row, which the server's keyword search answers from that deployment's own data. The
 *  row depends on what the server decides and on a clock, and a recording cannot answer either. */
// legion: tool - times the reference picker of a deployed Dispatch, from a keystroke to a selectable keyword result, for a person who changes keyword search or the picker and hands it a deployment, a sign-in and an issue
// It runs in the `picker-speed` project alone, which no run that names no project selects and no
// CI job names (`toolProjectNames`, e2e/configurations.ts):
// `bunx playwright test --config e2e/playwright.config.ts --project=picker-speed`, with the
// variables the row's first lines name.
import { expect, test } from "@playwright/test";
import { p95, readSearchQueries, searchQueryClasses } from "../scripts/search-speed-input";
import type { SearchResponse } from "../web/src/api/types";
import { withBlock } from "../web/src/features/refs/block-reference";
import { buildDispatchReference, nodeRouteFromHref } from "../web/src/features/refs/routes";
import { commentField, isKeywords, refPicker } from "./ref-picker";

// A Playwright trace records typed queries and server responses, which can contain private data.
test.use({ trace: "off", screenshot: "off", video: "off" });

// This driver measures a signed-in deployment. It never seeds or resets the database.
test("a selectable keyword result appears within 400 ms of typing", async ({ browser }) => {
  test.setTimeout(15 * 60_000);
  const base = process.env.PLAYWRIGHT_BASE_URL;
  const commit = process.env.DISPATCH_EXPECTED_COMMIT;
  const issue = process.env.DISPATCH_SEARCH_ISSUE;
  const storageState = process.env.DISPATCH_SEARCH_STORAGE_STATE;
  if (!base || !commit || !issue || !storageState)
    throw new Error(
      "Set PLAYWRIGHT_BASE_URL, DISPATCH_EXPECTED_COMMIT, DISPATCH_SEARCH_ISSUE and DISPATCH_SEARCH_STORAGE_STATE."
    );
  const queries = readSearchQueries(process.env.DISPATCH_SEARCH_QUERIES);
  const context = await browser.newContext({ baseURL: base, storageState });
  try {
    const health = await context.request.get("/healthz");
    expect(health.ok()).toBe(true);
    expect(new URL(health.url()).origin).toBe(new URL(base).origin);
    expect((await health.json()).commit).toBe(commit);
    console.log(JSON.stringify({ origin: new URL(base).origin, commit }));
    const page = await context.newPage();
    await page.goto(`/issues/${encodeURIComponent(issue)}/conversation`);
    expect(new URL(page.url()).origin).toBe(new URL(base).origin);
    const field = commentField(page);
    const list = refPicker(page);
    await field.evaluate((input) => {
      input.addEventListener("input", () => {
        input.dataset.probeInput = String(performance.now());
      });
    });
    for (const queryClass of searchQueryClasses) {
      const samples: number[] = [];
      for (const q of queries[queryClass]) {
        await field.fill("");
        const response = page.waitForResponse((answer) => isKeywords(answer.url(), q));
        await field.pressSequentially(`[[${q}`);
        const answer = await response;
        expect(answer.ok()).toBe(true);
        const { results } = (await answer.json()) as SearchResponse;
        if (results === null || results.length === 0) {
          throw new Error(`No keyword results for ${queryClass} query ${samples.length + 1}.`);
        }
        const selectors: string[] = [];
        for (const hit of results) {
          const route = nodeRouteFromHref(hit.href);
          if (route === undefined) continue;
          const holder = "block" in route ? { ...route, block: undefined } : route;
          const target =
            hit.block_id == null ? holder : (withBlock(holder, hit.block_id) ?? holder);
          selectors.push(`[id$=${JSON.stringify(`-${buildDispatchReference(target)}`)}]`);
        }
        expect(selectors.length).toBeGreaterThan(0);
        const rows = list.getByRole("option").and(list.locator(selectors.join(",")));
        await expect(rows.first()).toBeVisible();
        samples.push(
          await field.evaluate((input) => performance.now() - Number(input.dataset.probeInput))
        );
      }
      const p95Ms = p95(samples);
      console.log(JSON.stringify({ queryClass, n: samples.length, p95Ms }));
      expect(p95Ms).toBeLessThan(400);
    }
  } finally {
    await context.close();
  }
});
