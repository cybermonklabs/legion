import { setLiveSessions } from "./agents";
import { createIssue, createProject, dismissInbox } from "./api";
import { countDismissedThreads, isDismissedPage, seedDismissedThreads } from "./dismissed-seed";
import { expectWindowBounds, openDismissed, readWindow, row, WIDE } from "./dismissed-view";
import { describeFocus, frameAndTask, holdsFocus, tabTo } from "./focus";
import { drawer } from "./inbox-drawer";
import { inboxList } from "./inbox-pane";
import { THREAD_SESSION } from "./inbox-threads";
import { chooseShow } from "./inbox-view";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

function mark(within: Page | Locator, id: string): Locator {
  return row(within, id).getByRole("checkbox");
}

function focusedRow(page: Page): Promise<string | null> {
  return page.evaluate(
    () =>
      document.activeElement?.closest("[data-inbox-row]")?.getAttribute("data-inbox-row") ?? null
  );
}

/** Scrolls a screenful at a time until the row is no longer drawn. */
async function scrollUntilGone(page: Page, within: Page | Locator, box: Locator, id: string) {
  for (let step = 0; step < 40; step += 1) {
    // Stop at the first drawn window that no longer contains the row.
    if ((await row(within, id).count()) === 0) break;
    await box.evaluate((scroller) => {
      scroller.scrollTop += 400;
    });
    await frameAndTask(page);
  }
  await expect(row(within, id)).toHaveCount(0);
  return box.evaluate((scroller) => scroller.scrollTop);
}

// The row count and focus rules read no clock. The timing proof runs separately in chromium-alone.
// SLOW(>=2s): 1,000 threads seeded and dismissed, scrolls in the list column and drawer, and a live update.
test("a focused row scrolled out of the window is no loss of focus", async ({ browser }) => {
  test.setTimeout(180_000);
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const pile = await createIssue({ project: "CORE", title: "Mirror retries" });
  await seedDismissedThreads({ count: 1_000, issueKey: pile.key, prefix: "Mirror" });
  expect(await countDismissedThreads()).toBe(1_000);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(WIDE);
    const opened = await openDismissed(page);
    const box = inboxList(page);
    await expectWindowBounds(page, box, opened.ids);
    const fifth = opened.ids[4] ?? "";

    // Scrolling the focused row away neither focuses another row nor moves either scroller.
    await page.locator("body").focus();
    await tabTo(page, mark(page, fifth), "the fifth row's checkbox", 120);
    const pageAt = await page.evaluate(() => window.scrollY);
    const listAt = await scrollUntilGone(page, page, box, fifth);
    await frameAndTask(page);
    expect(await box.evaluate((scroller) => scroller.scrollTop)).toBe(listAt);
    expect(await page.evaluate(() => window.scrollY)).toBe(pageAt);
    expect(await focusedRow(page), `the focus is on ${await describeFocus(page)}`).toBeNull();
    expect(await describeFocus(page)).toBe("the page's body");

    await box.evaluate((scroller) => {
      scroller.scrollTop = 0;
    });
    await expect(row(page, fifth)).toHaveCount(1);

    // In a modal drawer the same scroll leaves the focus on the drawer itself.
    await page.goto("/agents");
    await expect(page.getByRole("heading", { name: "Agents" })).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press("i");
    const peek = drawer(page);
    await expect(peek).toBeVisible();
    await chooseShow(page, "Dismissed", peek);
    await expect(row(peek, fifth)).toHaveCount(1);
    await tabTo(page, mark(peek, fifth), "the fifth row's checkbox in the drawer", 120);
    const pageBefore = await page.evaluate(() => window.scrollY);
    const drawerAt = await scrollUntilGone(page, peek, peek, fifth);
    await frameAndTask(page);
    expect(await holdsFocus(peek), `the focus is on ${await describeFocus(page)}`).toBe(true);
    expect(await peek.evaluate((scroller) => scroller.scrollTop)).toBe(drawerAt);
    expect(await page.evaluate(() => window.scrollY)).toBe(pageBefore);
    await page.keyboard.press("Escape");
    await expect(peek).toHaveCount(0);

    // A restore from outside this page leaves the row under focus in place until Tab leaves it.
    await openDismissed(page);
    await page.mouse.move(1, 1);
    const third = opened.ids[2] ?? "";
    const next = opened.ids[3] ?? "";
    await mark(page, third).focus();
    const before = (await readWindow(box)).drawn;
    const listBefore = await box.evaluate((scroller) => scroller.scrollTop);
    const reread = page.waitForResponse((response) => isDismissedPage(response));
    await dismissInbox({ restore: true, threads: [third] });
    await reread;
    await frameAndTask(page);
    expect((await readWindow(box)).drawn).toEqual(before);
    expect(
      await holdsFocus(mark(page, third)),
      `the focus is on ${await describeFocus(page)}`
    ).toBe(true);
    expect(await box.evaluate((scroller) => scroller.scrollTop)).toBe(listBefore);

    await tabTo(page, mark(page, next), "the next row's checkbox", 120, async () => {
      // This Tab stop must keep the row drawn while focus is still inside it.
      if ((await focusedRow(page)) === third) {
        await expect(row(page, third)).toHaveCount(1);
      }
    });
    await expect(row(page, third)).toHaveCount(0);
    const after = (await readWindow(box)).drawn;
    const others = before.filter((id) => id !== third);
    expect(after.slice(0, others.length)).toEqual(others.slice(0, after.length));
  } finally {
    await alice.close();
  }
});
