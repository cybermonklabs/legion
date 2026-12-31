/** @stack stub A fixed Inbox is sufficient to test focus after keyboard navigation. */
import { readFileSync } from "node:fs";
import { expect, test } from "@playwright/test";
import { keepTodaysConversation } from "./conversation-option";
import type { Seed } from "./inbox-reading-pane";
import { answerTheBuildPoll, answerTheLiveSocket } from "./stub/fixtures/browser";
import { retargeted } from "./stub/recording";

const recording = new URL(
  "./__recordings__/stub/inbox-reading-pane/below-the-split-width-the-inbox-reads-the-row-it-opens-in-place-of-the-list-and-the-drawer-keeps-the-card-a-short-row-s-.har",
  import.meta.url
);
const scene = JSON.parse(
  readFileSync(new URL(recording.href.replace(/\.har$/, ".scene.json")), "utf8")
) as Seed;

for (const direction of ["Previous", "Next"] as const) {
  test(`${direction} keeps keyboard focus at the Inbox list boundary at 1146 px`, async ({
    baseURL,
    context,
    page,
  }) => {
    await page.setViewportSize({ width: 1146, height: 900 });
    const origin = new URL(baseURL ?? "").origin;
    const { log } = retargeted(readFileSync(recording, "utf8"), origin);
    await answerTheLiveSocket(page);
    await answerTheBuildPoll(page, origin);
    await keepTodaysConversation(context, "alice");
    await page.route(/\/(api\/v[12]\/|auth\/whoami)/, async (route) => {
      const request = route.request();
      const url = new URL(request.url());
      const entry = log.entries.find(
        ({ request: recorded }) => recorded.method === request.method() && recorded.url === url.href
      );
      if (entry !== undefined) {
        const { content, headers, status } = entry.response;
        return route.fulfill({
          body: content.text,
          headers: Object.fromEntries(headers.map(({ name, value }) => [name, value])),
          status,
        });
      }
      if (request.method() === "GET" && url.pathname.endsWith("/subscribers")) {
        return route.fulfill({ json: [] });
      }
      return route.fallback();
    });

    await page.goto(`/?assignee=everyone&item=${scene.plainAskId}`);
    const selected = page.locator('[data-inbox-row][data-inbox-selected="true"]');
    await expect(selected).toHaveAttribute("data-inbox-row", scene.plainAskId);
    await expect(page.getByTestId(`ask-${scene.plainAskId}`).locator("[data-ask-answer]")).toBeVisible();

    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(6);
    const order = await rows.evaluateAll((elements) =>
      elements.map((element) => element.getAttribute("data-inbox-row"))
    );
    const start = order.indexOf(scene.plainAskId);
    expect(start).toBeGreaterThan(0);
    expect(start).toBeLessThan(order.length - 1);

    const nextIndex = direction === "Next" ? 1 : -1;
    const boundary = direction === "Next" ? order.length - 1 : 0;
    const button = page.getByRole("button", { exact: true, name: `${direction} item` });
    for (let i = start + nextIndex; ; i += nextIndex) {
      const id = order[i];
      if (id === null || id === undefined) throw new Error(`Inbox row ${i} has no item ID`);
      await expect(button).toBeEnabled();
      await button.focus();
      await expect(button).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(selected).toHaveAttribute("data-inbox-row", id);
      if (i === boundary) break;
    }
    await expect(button).toBeDisabled();
    await expect(page.getByTestId("inbox-pane-scroller")).toBeVisible();
    expect(
      await page.evaluate(() => document.activeElement?.tagName),
      `${direction} opened the destination item but left keyboard focus on the page body`
    ).not.toBe("BODY");
  });
}
