/** @stack real The bar searches a real Dispatch; these rows supply fixed answer frames at the HTTP boundary. */
import { withAnswerCard } from "./answer-card-option";
import { createIssue, createProject } from "./api";
import { modKey } from "./keyboard-palette";
import { databaseUrl, openPsql } from "./psql";
import { searchable } from "./search";
import { expect, test } from "./test";
import { asUser } from "./users";

for (const [name, text] of [
  ["brief", "The quasar log is ready."],
  ["longer", `${"The quasar log is ready. ".repeat(24)}The final entry is here.`],
] as const) {
  // SLOW(>=2s): waits for a pass of the search worker, then streams an answer above its hits.
  test(`a ${name} answer streams above the hits without opening a panel`, async ({ browser }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Quasar log" });
    if (process.env.GOING_PLANT && name === "longer") {
      const held = openPsql(databaseUrl());
      await held.query("begin", "lock table search_items in access exclusive mode");
      setTimeout(() => void held.query("commit").finally(() => held.close()), 7_000);
    }
    await searchable("quasar", "issue", issue.key);
    const context = await asUser(browser, "alice");
    await withAnswerCard(context, "alice");
    try {
      const page = await context.newPage();
      const writes: string[] = [];
      page.on("request", (request) => {
        if (
          request.method() === "POST" &&
          new URL(request.url()).pathname === "/api/v2/going-runs"
        ) {
          writes.push(request.url());
        }
      });
      await page.route("**/api/v1/going/capability", (route) =>
        route.fulfill({
          json: {
            answer: { configured: true, kind: "anthropic", model: "fixture" },
            decision: { configured: false },
          },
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
      await box.fill("quasar");
      const hit = bar.locator(`[id^="search-option-issue-${issue.key}"]`);
      await expect(hit).toBeVisible();
      const card = bar.getByTestId("going-answer");
      await expect(card.getByTestId("going-answer-text")).toHaveText(text.trim(), {
        timeout: 8000,
      });
      await expect(card).toHaveAttribute("data-state", "ended");
      expect(resumed).toEqual(name === "longer" ? ["0", "1"] : ["0"]);
      const cardBox = await card.boundingBox();
      const hitBox = await hit.boundingBox();
      if (cardBox === null || hitBox === null) throw new Error("the card or the hit drew no box");
      expect(cardBox.y + cardBox.height).toBeLessThanOrEqual(hitBox.y);
      await expect(bar.locator("#search-option-line")).toHaveCount(0);
      await expect(card.getByRole("button", { name: "Open in panel" })).toHaveCount(0);
      expect(writes).toEqual([]);
      await box.press("Enter");
      await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}$`));
      expect(writes).toEqual([]);
    } finally {
      await context.close();
    }
  });
}
