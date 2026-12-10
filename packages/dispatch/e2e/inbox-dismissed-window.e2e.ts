/** @stack real counts drawn rows over a thousand stored dismissals, and checks focus during
 *  scroll and after a real restore from outside the page */
import { setLiveSessions } from "./agents";
import { createIssue, createProject, dismissInbox } from "./api";
import { countDismissedThreads, isDismissedPage, seedDismissedThreads } from "./dismissed-seed";
import { expectWindowBounds, openDismissed, readWindow, row, WIDE } from "./dismissed-view";
import { chooseShow } from "./filters";
import { describeFocus, frameAndTask, holdsFocus, tabWalk } from "./focus";
import { drawer } from "./inbox-drawer";
import { backToList, inboxList, paneScroller, readingViewOf } from "./inbox-pane";
import { THREAD_SESSION } from "./inbox-threads";
import { boxesApart } from "./layout";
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
    // DIAG ONLY, never pushed: who scrolls, focuses or moves the scroll position from here on.
    page.on("console", (message) => {
      if (message.text().startsWith("DIAG")) console.log(`PAGE ${message.text()}`);
    });
    await page.addInitScript(() => {
      const describe = (el: unknown): string => {
        if (!(el instanceof Element)) return String(el);
        const attrs = ["data-testid", "role", "aria-label", "data-inbox-row", "data-control"]
          .map((name) => (el.hasAttribute(name) ? `${name}=${el.getAttribute(name)}` : ""))
          .filter(Boolean)
          .join(" ");
        return `<${el.tagName.toLowerCase()} ${attrs} class=${String(el.getAttribute("class")).slice(0, 40)}>`;
      };
      const stack = () => (new Error().stack ?? "").split("\n").slice(2, 9).join(" <- ");
      const log = (what: string) =>
        console.debug(`DIAG ${Math.round(performance.now())} ${what}`);
      const top = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop");
      if (top?.set !== undefined && top.get !== undefined) {
        const { get, set } = top;
        Object.defineProperty(Element.prototype, "scrollTop", {
          configurable: true,
          get() {
            return get.call(this);
          },
          set(value: number) {
            log(`set scrollTop ${describe(this)} from ${get.call(this)} to ${value} ${stack()}`);
            set.call(this, value);
          },
        });
      }
      for (const name of ["scrollTo", "scrollBy", "scroll", "scrollIntoView"] as const) {
        const original = Element.prototype[name] as (...args: unknown[]) => void;
        Element.prototype[name] = function (this: Element, ...args: unknown[]) {
          log(`${name} ${describe(this)} ${JSON.stringify(args)} ${stack()}`);
          return original.apply(this, args);
        } as never;
      }
      const focus = HTMLElement.prototype.focus;
      HTMLElement.prototype.focus = function (this: HTMLElement, options?: FocusOptions) {
        log(`focus ${describe(this)} ${JSON.stringify(options ?? null)} ${stack()}`);
        return focus.call(this, options);
      };
      // Between the focus on the drawer and its next scroll: every element of the drawer whose
      // height changed, every one that left, and every mutation in it.
      let snap: { rects: [Element, number, number][]; top: number } | null = null;
      const mutations: string[] = [];
      new MutationObserver((records) => {
        if (snap === null) return;
        for (const record of records) {
          if (mutations.length >= 60) break;
          if (!(record.target instanceof Element) || !record.target.closest('[data-testid="inbox-drawer"]'))
            continue;
          mutations.push(
            `${record.type} ${describe(record.target)} ${record.attributeName ?? ""} +${record.addedNodes.length} -${record.removedNodes.length} ${[...record.removedNodes].map((node) => describe(node)).join(",").slice(0, 200)}`
          );
        }
      }).observe(document, { attributes: true, childList: true, subtree: true });
      // The drawer's windowed list: its spacer, its top in the drawer and its drawn rows.
      const listState = () => {
        const drawer = document.querySelector('[data-testid="inbox-drawer"]');
        const list = drawer?.querySelector("ul.flex.flex-col");
        if (drawer == null || !(list instanceof HTMLElement)) return "no list";
        const rows = [...list.querySelectorAll("[data-inbox-row]")];
        const top = list.getBoundingClientRect().top - drawer.getBoundingClientRect().top + drawer.scrollTop;
        const firstRow = rows[0];
        const lastRow = rows.at(-1);
        return `list padTop=${list.style.paddingTop} padBottom=${list.style.paddingBottom} top=${top} rows=${rows.length} first=${firstRow?.getAttribute("data-inbox-row")}@${firstRow === undefined ? "" : firstRow.getBoundingClientRect().top - drawer.getBoundingClientRect().top + drawer.scrollTop} last=${lastRow?.getAttribute("data-inbox-row")} heights=${[...new Set(rows.map((row) => row.getBoundingClientRect().height))].join(",")}`;
      };
      new MutationObserver((records) => {
        for (const record of records) {
          if (record.target instanceof HTMLUListElement && record.target.closest('[data-testid="inbox-drawer"]')) {
            log(`ul ${record.type} ${record.attributeName ?? ""} +${record.addedNodes.length} -${record.removedNodes.length} ${listState()}`);
          }
        }
      }).observe(document, { attributes: true, attributeFilter: ["style"], childList: true, subtree: true });
      document.addEventListener(
        "scroll",
        (event) => {
          const target = event.target;
          const at = target instanceof Element ? target.scrollTop : window.scrollY;
          log(`scroll event ${describe(target)} at ${at} ${listState()}`);
          if (snap !== null && target instanceof Element && target.matches('[data-testid="inbox-drawer"]')) {
            // Each element's place in the drawer's content, not on the screen: the element the
            // browser's anchor follows moved in the content, and the scroll followed it.
            const drawerTop = target.getBoundingClientRect().top;
            const changed: string[] = [];
            for (const [el, top, height] of snap.rects) {
              if (!el.isConnected) continue;
              const rect = el.getBoundingClientRect();
              const contentTop = rect.top - drawerTop + target.scrollTop;
              if (Math.abs(contentTop - top) > 1 || Math.abs(rect.height - height) > 1)
                changed.push(`${describe(el)} top ${top} -> ${contentTop} h ${height} -> ${rect.height} pos=${getComputedStyle(el).position}`);
            }
            log(`after fallback: scrollTop ${snap.top} -> ${at}; ${changed.length} changed:\n  ${changed.slice(0, 60).join("\n  ")}\n mutations:\n  ${mutations.join("\n  ")}`);
            snap = null;
            mutations.length = 0;
          }
        },
        true
      );
      document.addEventListener(
        "focusin",
        (event) => {
          log(`focusin ${describe(event.target)} ${listState()}`);
          const target = event.target;
          if (target instanceof Element && target.matches('[data-testid="inbox-drawer"]')) {
            const drawerRect = target.getBoundingClientRect();
            snap = {
              rects: [...target.querySelectorAll("*")]
                .map((el) => [el, el.getBoundingClientRect()] as const)
                .filter(([, rect]) => rect.bottom > drawerRect.top && rect.top < drawerRect.bottom)
                .map(([el, rect]) => [el, rect.top - drawerRect.top + target.scrollTop, rect.height] as [Element, number, number]),
              top: target.scrollTop,
            };
            mutations.length = 0;
          }
        },
        true
      );
    });
    await page.goto("/agents");
    await expect(page.getByRole("heading", { name: "Agents" })).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press("i");
    const peek = drawer(page);
    await expect(peek).toBeVisible();
    await chooseShow(page, "Dismissed", peek);
    await page.mouse.move(0, 0);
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

/** Scrolls the list's own box, the page, or the nearest scrolling ancestor of the list. */
async function scrollListBy(
  page: Page,
  box: Locator,
  scroller: "box" | "page" | "auto",
  dy: number
) {
  if (scroller === "page") {
    await page.evaluate((by) => window.scrollBy(0, by), dy);
    return;
  }
  await box.evaluate(
    (list, [by, nearest]) => {
      let element: Element | null = list;
      while (nearest && element !== null) {
        const style = getComputedStyle(element);
        if (
          /(auto|scroll)/.test(style.overflowY) &&
          element.scrollHeight > element.clientHeight + 1
        ) {
          break;
        }
        element = element.parentElement;
      }
      const target = element ?? document.scrollingElement ?? document.documentElement;
      target.scrollTop = Math.max(0, target.scrollTop + by);
    },
    [dy, scroller === "auto"] as const
  );
}

// Select all goes once every row is marked, so the bar's hand-off lands on the row marked last.
// The window draws that row again, and its mark's own box must not intersect the bar's box, as a
// drawn mark's landing requires: a bar beside the checkbox covers nothing, even over its row.
// Below the Inbox's split width (1024 px, `INBOX_PHONE_VIEWPORT_QUERY`) the bar is at the top, and
// Select all is in More selection actions.
// The Dismissed-window unit cases force the bar over the checkbox to guard bar-aware landing;
// these browser layouts keep the real bar beside the checkbox or above it.
for (const [width, scroller, phone] of [
  [WIDE.width, "box", false],
  [1000, "page", true],
  [700, "auto", true],
] as const) {
  // SLOW(>=2s): 400 threads seeded and dismissed, and the window scrolled down and back.
  test(`Select all lands on the row marked last, drawn again, clear of the selection bar at ${width} px`, async ({
    browser,
  }) => {
    test.setTimeout(180_000);
    await createProject({ key: "CORE", name: "Core" });
    const pile = await createIssue({ project: "CORE", title: "Mirror retries" });
    await seedDismissedThreads({ count: 400, issueKey: pile.key, prefix: "Mirror" });
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ height: WIDE.height, width });
      const opened = await openDismissed(page);
      const box = inboxList(page);
      const target = opened.ids[40] ?? "";
      // Read this window now: target presence ends the bounded forward scroll before marking.
      for (let step = 0; step < 60 && (await row(page, target).count()) === 0; step += 1) {
        await scrollListBy(page, box, scroller, 300);
        await frameAndTask(page);
      }
      await mark(page, target).scrollIntoViewIfNeeded();
      await mark(page, target).check();
      // The pointer leaves the list, so no reference preview opens under it as rows scroll by.
      await page.mouse.move(0, 0);
      // Read this window now: target absence ends the bounded reverse scroll before the absence assertion.
      for (let step = 0; step < 60 && (await row(page, target).count()) !== 0; step += 1) {
        await scrollListBy(page, box, scroller, -300);
        await frameAndTask(page);
      }
      await expect(row(page, target)).toHaveCount(0);

      const bar = page.getByRole("toolbar", { name: "Selected rows" });
      let selectAll = bar.getByRole("button", { exact: true, name: "Select all" });
      if (phone) {
        const more = bar.getByRole("button", { name: "More selection actions" });
        await more.focus();
        await page.keyboard.press("Enter");
        selectAll = page
          .getByRole("dialog", { name: "More selection actions" })
          .getByRole("button", { exact: true, name: "Select all" });
      }
      await selectAll.focus();
      await page.keyboard.press("Enter");
      await expect(selectAll).toHaveCount(0);
      await frameAndTask(page);
      await frameAndTask(page);

      expect(await focusedRow(page), `the focus is on ${await describeFocus(page)}`).toBe(target);
      await expect(mark(page, target)).toBeFocused();
      await expect(mark(page, target)).toBeChecked();
      expect(await bar.getAttribute("data-bar-at-top")).toBe(phone ? "" : null);
      // Read the mark's geometry after the hand-off. A missing box must fail this landing check.
      const markBox = await mark(page, target).boundingBox();
      // Read the bar's geometry after the hand-off. A missing box must fail this landing check.
      const barBox = await bar.boundingBox();
      if (markBox === null || barBox === null) throw new Error("the mark or the bar draws no box");
      expect(
        boxesApart(markBox, barBox),
        "the mark's box does not intersect the selection bar's box"
      ).toBe(true);
      expect(markBox.y, "the mark is in the viewport").toBeGreaterThanOrEqual(0);
      expect(markBox.y + markBox.height, "the mark is in the viewport").toBeLessThanOrEqual(
        WIDE.height
      );
    } finally {
      await alice.close();
    }
  });
}
