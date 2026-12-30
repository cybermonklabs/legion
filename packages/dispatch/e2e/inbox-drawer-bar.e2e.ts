/** @stack real the bar's counts are the server's asks and its unread reply */
import type { Locator } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { createAsk } from "./api";
import { control, controlRow, shutMore } from "./filters";
import { nextFrames } from "./frames";
import { drawer, seedAsk, session } from "./inbox-drawer";
import { holdReadMarks, seedCommentThread, unreadThreadRows } from "./inbox-threads";
import { answerTo } from "./keyed-writes";
import { openInboxDrawer } from "./pick-writes";
import { pickInboxField } from "./table-controls";
import { expect, test } from "./test";
import { asUser } from "./users";

const BESIDE_THE_BAR = 33;

function faultsOf(bar: Locator) {
  return bar.evaluate((row) => {
    const isCut = (part: Element) => {
      const { overflowX, position } = getComputedStyle(part);
      const clips = overflowX !== "visible" && position !== "absolute";
      return clips && part.scrollWidth > part.clientWidth;
    };
    const edge = row.getBoundingClientRect();
    const drawn = [...row.querySelectorAll("button")].flatMap((button) => {
      const box = button.getBoundingClientRect();
      const name = button.getAttribute("aria-label") ?? button.textContent?.trim();
      return box.width === 0 ? [] : [{ box, button, name }];
    });
    const faults = drawn.flatMap(({ box, button, name }, index) => {
      const found: string[] = [];
      if (box.right > edge.right + 0.5) found.push(`${name} passes the bar's right edge`);
      if (box.left < edge.left - 0.5) found.push(`${name} passes the bar's left edge`);
      if ([button, ...button.querySelectorAll("*")].some(isCut)) found.push(`${name} is cut`);
      for (const other of drawn.slice(index + 1)) {
        const across = Math.min(box.right, other.box.right) - Math.max(box.left, other.box.left);
        if (across > 1) found.push(`${name} lies ${Math.round(across)} px over ${other.name}`);
      }
      return found;
    });
    return { controls: drawn.length, faults, width: edge.width };
  });
}

for (const hasTouch of [false, true]) {
  for (const unread of [false, true]) {
    const words = `${hasTouch ? "with touch" : "with a mouse"} and ${unread ? "an" : "no"} unread reply`;
    // SLOW(>=2s): it seeds a dozen rows, picks a filter in the drawer and reads its bar at four widths.
    test(`the Inbox drawer's bar keeps its narrow form from 640 to 733 px with a filter on, and no control is cut, overlaps another or passes the bar's edge, ${words}`, async ({
      browser,
    }) => {
      const { issueKey } = await seedAsk("Which mirror runs first?");
      for (let index = 1; index < 12; index += 1) {
        await createAsk(issueKey, { question: `Does mirror ${index} run?` }, session);
      }
      const threadId = unread
        ? await seedCommentThread(issueKey, "Is the mirror nightly?", "It moved to the weekend.")
        : null;
      const context = await asUser(browser, "alice", { hasTouch });
      try {
        const page = await context.newPage();
        await holdReadMarks(page);
        const readMark = threadId
          ? answerTo(page, "PUT", `/api/v1/me/threads/${threadId}/read`)
          : null;
        await page.setViewportSize({ height: 900, width: 640 + BESIDE_THE_BAR });
        await page.goto(`/issues/${issueKey}`);
        await openInboxDrawer(page);
        if (readMark) {
          await readMark;
          expect(await unreadThreadRows()).toBe(1);
        }
        await pickInboxField(page, "project", /^CORE,/, drawer(page));
        const bar = controlRow(drawer(page));
        await expect(bar.getByRole("button", { name: /^Blocked on you: 12 items/ })).toBeVisible();
        await expect(control(bar, CONTROL.panelTrigger)).toHaveAccessibleName("Filter · 1");
        await page.waitForTimeout(3000);
        await control(bar, CONTROL.moreMenu).click();
        const more = page.getByRole("menu", { name: "More" });
        await expect(more.getByRole("menuitem", { exact: true, name: "View" })).toBeVisible();
        await expect(
          more.getByRole("menuitem", { exact: true, name: "Mark all read" }),
          "Mark all read in More, which only an unread reply offers"
        ).toHaveCount(unread ? 1 : 0);
        await shutMore(drawer(page));
        await page.evaluate(() => document.fonts.ready);
        for (const width of [640, 670, 700, 733]) {
          await page.setViewportSize({ height: 900, width: width + BESIDE_THE_BAR });
          await expect.poll(async () => (await faultsOf(bar)).width).toBe(width);
          await nextFrames(page);
          const { controls, faults } = await faultsOf(bar);
          expect(controls, `the bar at ${width} px draws its controls`).toBeGreaterThan(4);
          expect(faults, `the bar at ${width} px`).toEqual([]);
          await expect(
            bar.locator("[data-chip-strip] button, [aria-label$='more filter']"),
            `the bar at ${width} px keeps its filter in the Filter panel`
          ).toHaveCount(0);
          await expect(
            control(bar, CONTROL.displayMenu),
            `the bar at ${width} px keeps View in More`
          ).toHaveCount(0);
          await expect(control(bar, CONTROL.moreMenu)).toBeVisible();
        }
      } finally {
        await context.close();
      }
    });
  }
}
