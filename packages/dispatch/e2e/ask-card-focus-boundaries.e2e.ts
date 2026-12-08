/** @stack real The ask-card's persistent modes and keyboard focus use the actual app. */
import { expectTimeout } from "./expect-timeout";
import { walkFocus } from "./focus-obscured";
import { scannedRouteStates } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { openRouteState } from "./review-state-open";
import { expect, test } from "./test";
import { withAlice } from "./users";

function reviewedState(key: string) {
  const item = scannedRouteStates.find((entry) => entry.key === key);
  if (item === undefined) throw new Error(`No review state ${key}`);
  return item;
}

// SLOW(>=2s): seed, sign in, open Ask back and walk its actual controls.
test("the focus walk reaches the action of the still-active Ask-back mode", async ({ browser }) => {
  const seed = await seedReviewRoutes({ boundMs: expectTimeout });
  await withAlice(browser, async (page) => {
    const item = reviewedState("inbox/ask-back-open");
    await openRouteState(page, item, seed);
    const card = page.getByTestId("inbox-pane").locator("article[data-ask-card]").first();
    const field = card.locator('[data-ask-answer][data-asking-back="true"]');
    const action = card.locator("[data-ask-action]");
    await expect(field).toBeFocused();
    await expect(action).toHaveText("Ask back");
    const result = await walkFocus(page, {
      route: item.route.name,
      state: item.state?.name,
      witness: item.state?.opened(page),
    });
    await expect(field).toBeVisible();
    await expect(action).toHaveText("Ask back");
    expect(result.elements).toContainEqual(
      expect.objectContaining({ tag: "button", name: "Ask back" })
    );
  });
});

// SLOW(>=2s): seed, rewrite a drawer card and read its real forced-colours indicators.
test("an unfocused rewrite badge does not take its row's forced-colours focus indicator", async ({
  browser,
}) => {
  const seed = await seedReviewRoutes({ boundMs: expectTimeout });
  await withAlice(browser, async (page) => {
    await page.emulateMedia({ forcedColors: "active" });
    await openRouteState(page, reviewedState("project-issues/drawer-rewritten-view"), seed);
    const row = page
      .getByTestId("inbox-drawer")
      .locator("[data-inbox-row]")
      .filter({ has: page.locator('button[data-ask-rewrite="rewritten"]') });
    await expect(row).toHaveCount(1);
    const badge = row.locator('button[data-ask-rewrite="rewritten"]');
    const pill = badge.locator(":scope > span");
    await expect(badge).toBeVisible();
    await page.keyboard.press("Pause");
    await row.focus();
    await expect(row).toBeFocused();
    expect(await row.evaluate((node) => node.matches(":focus-visible"))).toBe(true);
    expect(await badge.evaluate((node) => node === document.activeElement)).toBe(false);
    const outline = await pill.evaluate((node) => {
      const style = getComputedStyle(node);
      return { style: style.outlineStyle, width: Number.parseFloat(style.outlineWidth) };
    });
    await row.evaluate((node) => (node as HTMLElement).blur());
    const rest = await pill.evaluate((node) => {
      const style = getComputedStyle(node);
      return { style: style.outlineStyle, width: Number.parseFloat(style.outlineWidth) };
    });
    await page.keyboard.press("Pause");
    await badge.focus();
    const focused = await pill.evaluate((node) => {
      const style = getComputedStyle(node);
      return { style: style.outlineStyle, width: Number.parseFloat(style.outlineWidth) };
    });
    expect(focused.style !== "none" && focused.width > 0).toBe(true);
    expect(rest.style === "none" || rest.width === 0).toBe(true);
    expect(outline.style === "none" || outline.width === 0).toBe(true);
  });
});

// SLOW(>=2s): seed and open the real Define popover and the card's menu by keyboard.
test("Tab closes the More actions menu when it is reopened beside Define", async ({ browser }) => {
  const seed = await seedReviewRoutes({ boundMs: expectTimeout });
  await withAlice(browser, async (page) => {
    await openRouteState(page, reviewedState("inbox/define-open"), seed);
    await expect(page.locator("[data-define-popover]")).toBeVisible();
    const trigger = page
      .getByTestId("inbox-pane")
      .locator("article[data-ask-card]")
      .first()
      .locator("button[data-ask-menu-button]");
    await expect(trigger).toBeFocused();
    await page.keyboard.press("ArrowDown");
    const menu = page.locator("[data-ask-menu]");
    await expect(menu).toBeVisible();
    await expect(menu.locator('[role="menuitem"]:focus')).toHaveCount(1);
    await page.keyboard.press("Tab");
    await expect(menu).toHaveCount(0);
  });
});
