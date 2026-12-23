/** @stack real */
import { describedTooltip } from "./nav-column";
import { expect, test, type Locator } from "./test";
import { expectedNavigationTooltips } from "./tooltip-expected/nav";
import { navigationTooltipPage } from "./tooltip-pages/nav";
import type { TooltipPage } from "./tooltip-pages/types";
import { asUser } from "./users";

async function tabTo(trigger: Locator): Promise<void> {
  await trigger.focus();
  await trigger.press("Shift+Tab");
  await trigger.page().keyboard.press("Tab");
  await expect(trigger).toBeFocused();
}

function tooltipRows<Scene>(area: string, expected: readonly string[], fixture: TooltipPage<Scene>) {
  const seeded = fixture.callers.map(({ name }) => name);
  const sorted = [...expected].sort();
  test(`${area} tooltip caller inventory matches the seeded pages`, () => {
    expect(expected, `${area}: no expected callers`).not.toHaveLength(0);
    expect(seeded, `${area}: no seeded callers`).not.toHaveLength(0);
    expect([...new Set(expected)].sort(), `${area}: duplicate expected callers`).toEqual(sorted);
    expect([...new Set(seeded)].sort(), `${area}: duplicate seeded callers`).toEqual([...seeded].sort());
    expect([...seeded].sort(), `${area}: missing or unexpected tooltip callers`).toEqual(sorted);
  });
  for (const caller of fixture.callers) {
    test(`${caller.name} opens on hover and on keyboard focus`, async ({ browser }) => {
      const scene = await fixture.seed();
      const context = await asUser(browser, "alice", { hasTouch: false, viewport: { width: 1440, height: 900 } });
      try {
        const page = await context.newPage();
        const { visit, suppressed, name } = caller;
        await page.goto(visit.path(scene));
        await visit.prepare?.(page, scene);
        const trigger = visit.trigger(page, scene);
        await expect(trigger, name).toBeVisible();
        expect(await page.evaluate(() => matchMedia("(hover: hover) and (pointer: fine)").matches),
          `${name}: UNKNOWN, fine-pointer hover is unavailable`).toBe(true);
        await trigger.hover();
        const tooltip = await describedTooltip(page, trigger, name);
        await page.mouse.move(1439, 0);
        await expect(tooltip).toBeHidden();
        await tabTo(trigger);
        await describedTooltip(page, trigger, name);
        if (suppressed !== undefined) {
          await page.goto(suppressed.path(scene));
          await suppressed.prepare?.(page, scene);
          const target = suppressed.trigger(page, scene);
          await expect(target).toBeVisible();
          await page.clock.install();
          await target.hover();
          await page.clock.runFor(400);
          await expect(tooltip, `${name}: tooltip must be suppressed on the issue page on hover`).toBeHidden();
          await page.mouse.move(1439, 0);
          await tabTo(target);
          await page.clock.runFor(400);
          await expect(tooltip, `${name}: tooltip must be suppressed on the issue page on focus`).toBeHidden();
          const words = await suppressed.keyboardReveal(page, scene);
          await expect(words, `${name}: keyboard must reveal the tooltip's words`).toBeVisible();
          await expect(words, `${name}: revealed words`).toHaveText(suppressed.words(scene));
        }
      } finally {
        await context.close();
      }
    });
  }
}

tooltipRows("Navigation", expectedNavigationTooltips, navigationTooltipPage);
