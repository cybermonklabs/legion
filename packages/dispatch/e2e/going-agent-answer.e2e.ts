/** @stack real The bar searches a real Dispatch; these rows supply fixed answer frames at the HTTP boundary. */
import type { GoingCapability } from "@legion/contracts";
import { createIssue, createProject } from "./api";
import { modKey } from "./keyboard-palette";
import { searchable } from "./search";
import { expect, test } from "./test";
import { asUser } from "./users";

for (const [name, text] of [
  ["brief", "The quasar log is ready."],
  ["longer", `${"The quasar log is ready. ".repeat(24)}The final entry is here.`],
] as const) {
  test(`a ${name} answer streams above the hits without opening a panel`, async ({ browser }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Quasar log" });
    const context = await asUser(browser, "alice");
    const wholeSearch = Promise.withResolvers<void>();
    try {
      await searchable("quasar", "issue", issue.key);
      const page = await context.newPage();
      const writes: string[] = [];
      page.on("request", (request) => {
        const path = new URL(request.url()).pathname;
        if (request.method() === "POST" && /^\/api\/v[12]\/going-runs$/u.test(path)) {
          writes.push(request.url());
        }
      });
      if (name === "brief") {
        // Reproduce the empty keyword tier before the real whole search returns its first hit.
        // Otherwise the keyword index catching up in time can hide the missing highlight.
        await page.route(
          (url) =>
            url.pathname === "/api/v1/search/results" && url.searchParams.get("q") === "quasar",
          async (route) => {
            const query = new URL(route.request().url()).searchParams;
            if (!query.has("keywords_only")) {
              await wholeSearch.promise;
              return route.continue();
            }
            const response = await route.fetch();
            return route.fulfill({
              json: { ...(await response.json()), results: [], reachable: 0, total: 0 },
              response,
            });
          }
        );
      }
      await page.route("**/api/v1/going/capability", (route) =>
        route.fulfill({
          json: {
            model_configured: true,
            answer: { configured: true, model: "fixture" },
          } satisfies GoingCapability,
        })
      );
      await page.route("**/api/v2/going-requests", (route) =>
        route.fulfill({
          status: 201,
          json: {
            id: "919ab0e4-3578-4b86-aa7d-3b7ac98459d0",
            created_at: new Date().toISOString(),
          },
        })
      );
      const resumed: (string | undefined)[] = [];
      await page.route("**/api/v2/going-requests/*/stream", (route) => {
        const after = route.request().headers()["last-event-id"];
        resumed.push(after);
        const frame = (sequence: number, part: string) =>
          `id: ${sequence}\nevent: text\ndata: ${JSON.stringify({ text: part })}\n\n`;
        const end = 'id: 3\nevent: end\ndata: {"items":0}\n\n';
        return route.fulfill({
          body:
            name === "longer"
              ? after === "1"
                ? frame(2, text.slice(20)) + end
                : frame(1, text.slice(0, 20))
              : frame(1, text) + end,
          contentType: "text/event-stream",
        });
      });
      await page.goto("/projects/CORE/issues");
      await expect(page.getByRole("link", { name: /Quasar log/u })).toBeVisible();
      await page.locator("body").focus();
      await page.keyboard.press(`${await modKey(page)}+k`);
      const bar = page.getByRole("dialog", { name: "Search" });
      const box = bar.getByRole("combobox", { name: "Search" });
      const posted =
        name === "brief"
          ? page.waitForRequest(
              (request) =>
                new URL(request.url()).pathname === "/api/v2/going-requests" &&
                request.method() === "POST"
            )
          : undefined;
      await box.fill("quasar");
      if (name === "brief") {
        await expect(bar.getByText('No results for "quasar"', { exact: true })).toBeVisible();
        // The short answer does not need a keyword hit or the still-held full search.
        await posted;
        wholeSearch.resolve();
      }
      const hit = bar.locator(`[id^="search-option-issue-${issue.key}"]`);
      await expect(hit).toBeVisible();
      const card = bar.getByTestId("going-answer");
      // The unmounted-card control must fail here, with the search hit still on screen.
      await expect(card.getByTestId("going-answer-text")).toHaveText(text.trim(), {
        timeout: 8000,
      });
      await expect(card).toHaveAttribute("data-state", "ended");
      // Opening again at id 0 repeats the prefix and never reaches the end frame.
      expect(resumed).toEqual(name === "longer" ? ["0", "1"] : ["0"]);
      const cardBox = await card.boundingBox();
      const hitBox = await hit.boundingBox();
      if (cardBox === null || hitBox === null) throw new Error("The card and hit must be visible.");
      expect(cardBox.y + cardBox.height).toBeLessThanOrEqual(hitBox.y);
      await expect(bar.locator("#search-option-line")).toHaveCount(0);
      await expect(card.getByRole("button", { name: "Open in panel" })).toHaveCount(0);
      await expect(page).toHaveURL(/\/projects\/CORE\/issues$/u);
      expect(writes).toEqual([]);
      await expect(hit).toHaveAttribute("aria-selected", "true");
      await box.press("Enter");
      await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}$`));
      expect(writes).toEqual([]);
    } finally {
      wholeSearch.resolve();
      await context.close();
    }
  });
}
