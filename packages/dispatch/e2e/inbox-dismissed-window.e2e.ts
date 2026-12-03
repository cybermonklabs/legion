import { setLiveSessions } from "./agents";
import { createIssue, createProject, dismissInbox } from "./api";
import { countDismissedThreads, isDismissedPage, seedDismissedThreads } from "./dismissed-seed";
import { expectWindowBounds, openDismissed, readWindow, row, WIDE } from "./dismissed-view";
import { describeFocus, frameAndTask, holdsFocus, tabWalk } from "./focus";
import { drawer } from "./inbox-drawer";
import { backToList, inboxList, paneScroller, readingViewOf } from "./inbox-pane";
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
  let assigned = await box.evaluate((scroller) => scroller.scrollTop);
  for (let step = 0; step < 40; step += 1) {
    // Stop at the first drawn window that no longer contains the row.
    if ((await row(within, id).count()) === 0) break;
    assigned = await box.evaluate((scroller) => {
      scroller.scrollTop += 400;
      return scroller.scrollTop;
    });
    await frameAndTask(page);
    expect(await box.evaluate((scroller) => scroller.scrollTop)).toBe(assigned);
  }
  await expect(row(within, id)).toHaveCount(0);
  return assigned;
}

// The row count and focus rules read no clock. The timing proof runs separately in chromium-alone.
// SLOW(>=2s): 1,000 threads seeded and dismissed, three scrollers, and a live update.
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
    await tabWalk(page, 120)(mark(page, fifth), "Tab reaches the fifth row's checkbox");
    const pageAt = await page.evaluate(() => window.scrollY);
    const listAt = await scrollUntilGone(page, page, box, fifth);
    await frameAndTask(page);
    expect(await box.evaluate((scroller) => scroller.scrollTop)).toBe(listAt);
    expect(await page.evaluate(() => window.scrollY)).toBe(pageAt);
    expect(await focusedRow(page), `the focus is on ${await describeFocus(page)}`).toBeNull();
    expect(await describeFocus(page)).toBe("the page's body");
    // Put the top edge in a real gap. TanStack includes the preceding row in its visible range.
    await box.evaluate((scroller) => {
      const top = scroller.getBoundingClientRect().top + scroller.clientTop;
      const next = [...scroller.querySelectorAll("[data-inbox-row]")].find(
        (row) => row.getBoundingClientRect().top >= top
      );
      if (next === undefined) throw new Error("expected a drawn row below the top edge");
      scroller.scrollTop += next.getBoundingClientRect().bottom - top + 1;
    });
    await expectWindowBounds(page, box, opened.ids, { middle: true });

    await box.evaluate((scroller) => {
      scroller.scrollTop = 0;
    });
    await expect(row(page, fifth)).toHaveCount(1);

    // The row that led into the column is not the selected one. Neither is drawn at Escape.
    const selected = opened.ids[0] ?? "";
    const pane = paneScroller(page);
    await expect(row(page, selected)).toHaveAttribute("data-inbox-selected", "true");
    await row(page, fifth).focus();
    await page.keyboard.press("l");
    await expect(pane).toBeFocused();
    await scrollUntilGone(page, page, box, fifth);
    await expect(row(page, selected)).toHaveCount(0);
    await expect(pane).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(row(page, fifth)).toBeFocused();

    // Entering the pane directly records no origin; Escape brings back the selected row.
    await pane.focus();
    await scrollUntilGone(page, page, box, selected);
    await expect(pane).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(row(page, selected)).toBeFocused();

    // In a modal drawer the same scroll leaves the focus on the drawer itself.
    await page.goto("/agents");
    await expect(page.getByRole("heading", { name: "Agents" })).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press("i");
    const peek = drawer(page);
    await expect(peek).toBeVisible();
    await chooseShow(page, "Dismissed", peek);
    await expect(row(peek, fifth)).toHaveCount(1);
    await expectWindowBounds(page, peek, opened.ids);
    await tabWalk(page, 120)(
      mark(peek, fifth),
      "Tab reaches the fifth row's checkbox in the drawer"
    );
    const pageBefore = await page.evaluate(() => window.scrollY);
    const drawerAt = await scrollUntilGone(page, peek, peek, fifth);
    await frameAndTask(page);
    expect(await holdsFocus(peek), `the focus is on ${await describeFocus(page)}`).toBe(true);
    expect(await peek.evaluate((scroller) => scroller.scrollTop)).toBe(drawerAt);
    expect(await page.evaluate(() => window.scrollY)).toBe(pageBefore);
    await expectWindowBounds(page, peek, opened.ids, { middle: true });
    // k starts at the windowed-out fifth row, not at the end of the loaded list.
    const fourthId = opened.ids[3] ?? "";
    const fourth = row(peek, fourthId);
    await expect(fourth).toHaveCount(0);
    await page.keyboard.press("k");
    await expect(fourth).toBeFocused();
    await expect(fourth).toBeInViewport();

    // Escape still closes the drawer from its fallback stop.
    await scrollUntilGone(page, peek, peek, fourthId);
    await expect(peek).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(peek).toHaveCount(0);

    // Below the column's width the window itself scrolls, not the list element.
    await page.setViewportSize({ height: WIDE.height, width: 1000 });
    const narrow = await openDismissed(page);
    await expectWindowBounds(page, box, narrow.ids, { scroller: "page" });
    await page.evaluate(() => window.scrollTo(0, 3 * window.innerHeight));
    await expectWindowBounds(page, box, narrow.ids, { middle: true, scroller: "page" });

    const deep = narrow.ids[100] ?? "";
    await page.goto(`/?show=dismissed&item=${encodeURIComponent(deep)}`);
    await expect(readingViewOf(page, deep)).toBeVisible();
    await expect(row(page, deep)).toHaveCount(0);
    await backToList(page);
    await expect(row(page, deep)).toBeFocused();
    await expect(row(page, deep)).toBeInViewport();
    expect(await page.evaluate(() => window.scrollY)).toBeGreaterThan(0);

    // A restore from outside this page leaves the row under focus in place until Tab leaves it.
    await page.setViewportSize(WIDE);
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

    await page.keyboard.press("Tab");
    await expect(row(page, third).locator("a[data-inbox-owner]")).toBeFocused();
    await expect(row(page, third)).toHaveCount(1);
    await tabWalk(page, 120)(mark(page, next), "Tab reaches the next row's checkbox");
    await expect(mark(page, next)).toBeFocused();
    await expect(row(page, third)).toHaveCount(0);
    const after = (await readWindow(box)).drawn;
    const others = before.filter((id) => id !== third);
    expect(after.slice(0, others.length)).toEqual(others.slice(0, after.length));
  } finally {
    await alice.close();
  }
});
