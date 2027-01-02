/** @stack real The case refuses one write itself; Dispatch takes it when it is sent again. */
import type { Page } from "@playwright/test";

import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { afterPress } from "./held-press";
import { selectedRow } from "./inbox-pane";
import { withIssuePage } from "./issue-page-option";
import { pendingWrites } from "./keyed-writes";
import { refuseStartNext } from "./foot-floats";
import { expect, test } from "./test";
import { asUser } from "./users";

const queued = async (title: string) => patchIssue((await createIssue({ project: "KW", title })).key, { labels: ["legion"], status: "todo" });

const agent = { actor: { id: "e2e-keys-agent", kind: "session" as const }, as: "agent" as const };
const focusOf = (page: Page) =>
  page.evaluate(() => {
    const node = document.activeElement;
    if (node === null || node === document.body) return "BODY";
    return `${node.tagName} ${node.id} ${node.getAttribute("data-tree-row") ?? node.getAttribute("data-inbox-row") ?? node.getAttribute("aria-label") ?? ""}`;
  });

const PRESSES = [
  { by: "a click", name: "Retry" },
  { by: "Enter", name: "Retry" },
  { by: "a click", name: "Discard" },
  { by: "Enter", name: "Discard" },
] as const;

for (const where of ["the new issue page", "the Inbox"] as const) {
  for (const { by, name } of PRESSES) {
    // SLOW(>=2s): two page loads, and a second between two presses.
    test(`own keys: ${where === "the Inbox" ? "Enter goes to the answer box in" : "j moves in the tree of"} ${where} after ${name} on the only row of Pending changes, pressed by ${by}`, async ({ browser }) => {
      test.setTimeout(180_000);
      await createProject({ key: "KW", name: "Keyed writes" });
      await queued("First in the queue");
      const child = await queued("A write to refuse");
      const issue = await createIssue({ project: "KW", spec: "The plan.\n", title: "Hang the lanterns" });
      for (const words of ["First.", "Second.", "Third.", "Fourth."]) {
        await createAsk(issue.key, { question: `${words} Which lantern?` }, agent);
      }
      const alice = await asUser(browser, "alice");
      if (where === "the new issue page") await withIssuePage(alice, "alice");
      try {
        const page = await alice.newPage();
        await page.setViewportSize({ height: 800, width: 1280 });
        let refuse = true;
        await page.route((url) => new RegExp(`^/api/v\\d+/issues/${child.key}$`, "u").test(url.pathname), (route) =>
          refuse && route.request().method() === "PATCH" ? route.fulfill({ json: { code: "FORBIDDEN", error: "Move refused" }, status: 403 }) : route.fallback());
        await page.goto("/projects/KW/issues");
        await refuseStartNext(page, child.key);
        await expect(pendingWrites(page).locator("[data-pending-write]"), "STEP the write is refused").toHaveCount(1);

        const at = async () =>
          where === "the Inbox"
            ? ((await selectedRow(page).count()) === 0 ? null : await selectedRow(page).first().getAttribute("data-inbox-row"))
            : page.evaluate(() => document.activeElement?.closest('[role="treeitem"]')?.textContent?.trim().slice(0, 60) ?? null);
        if (where === "the Inbox") {
          await page.goto("/");
          await expect(page.locator("[data-inbox-row]"), "STEP the Inbox has its rows").not.toHaveCount(0);
        } else {
          await page.goto(`/issues/${issue.key}/conversation`);
          await expect(page.getByRole("treeitem").nth(1), "STEP the tree has rows").toBeVisible();
          await page.waitForTimeout(1_000);
          console.log("ROWS", JSON.stringify((await page.getByRole("treeitem").allInnerTexts()).map((words) => words.replace(/\s+/gu, " ").slice(0, 50))));
        }
        await page.keyboard.press("j");
        await expect.poll(at, { message: "STEP j works before the press" }).not.toBeNull();
        await page.keyboard.press("j");
        await page.waitForTimeout(300);
        const before = await at();
        refuse = false;
        const control = pendingWrites(page).getByRole("button", { exact: true, name });
        if (by === "Enter") {
          await control.focus();
          await page.keyboard.press("Enter");
        } else {
          await control.click();
        }
        await expect(pendingWrites(page), "STEP nothing is pending").toHaveCount(0, { timeout: 30_000 });
        await afterPress(page);
        await page.waitForTimeout(1_200);
        console.log("BEFORE", before, "AFTER THE PRESS", await focusOf(page), "AT", await at());
        expect.soft(await focusOf(page), "STEP the focus is not on the page body").not.toBe("BODY");
        if (where === "the Inbox") {
          await page.keyboard.press("Enter");
          await page.waitForTimeout(500);
          console.log("AFTER Enter", await focusOf(page));
          await expect(page.locator("[data-ask-answer]:focus"), "STEP Enter puts the caret in the answer box").toHaveCount(1);
          return;
        }
        await page.keyboard.press("j");
        await page.waitForTimeout(500);
        const after = await at();
        console.log("AFTER j", await focusOf(page), "AT", after);
        expect(after, "STEP j is at a row").not.toBeNull();
        expect(after, "STEP j moves to another row").not.toBe(before);
      } finally {
        await alice.close();
      }
    });
  }
}
