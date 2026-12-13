/** @stack real The ask-card's persistent drafts and keyboard focus use the actual app. */
import { expectTimeout } from "./expect-timeout";
import { walkFocus } from "./focus-obscured";
import { REVIEW_QUESTION_BACK, scannedRouteStates } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { openRouteState } from "./review-state-open";
import { expect, test } from "./test";
import { withAlice } from "./users";

function reviewedState(key: string) {
  const item = scannedRouteStates.find((entry) => entry.key === key);
  if (item === undefined) throw new Error(`No review state ${key}`);
  return item;
}

// SLOW(>=2s): seed, sign in, open the question-back draft or choice and walk its actual controls.
test("the focus walk keeps the question-back draft and reaches its current send action", async ({
  browser,
}) => {
  const seed = await seedReviewRoutes({ boundMs: expectTimeout });
  await withAlice(browser, async (page) => {
    const item = reviewedState("inbox/ask-back-open");
    const state = item.state;
    if (state === undefined) throw new Error("inbox/ask-back-open has no review state");
    await openRouteState(page, item, seed);
    const card = page.getByTestId("inbox-pane").locator("article[data-ask-card]").first();
    const field = card.locator("[data-ask-answer]");
    const action = card.getByRole("button", { exact: true, name: /^Ask back(?: instead)?$/u });
    await expect(field).toHaveValue(REVIEW_QUESTION_BACK);
    await expect(action).toHaveCount(1);
    await expect(action).toBeVisible();
    const actionName = (await action.innerText()).trim();
    expect(["Ask back", "Ask back instead"]).toContain(actionName);
    // The current form's draft or question-shaped choice survives focus leaving its box.
    await field.focus();
    await expect(field).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(field).not.toBeFocused();
    await expect(state.opened(page)).toBeVisible();
    await expect(field).toHaveValue(REVIEW_QUESTION_BACK);
    await field.focus();
    const result = await walkFocus(page, {
      route: item.route.name,
      state: state.name,
      witness: state.opened(page),
    });
    expect(result.stop).not.toBe("state closed");
    await expect(state.opened(page)).toBeVisible();
    await expect(field).toBeVisible();
    await expect(field).toHaveValue(REVIEW_QUESTION_BACK);
    await expect(action).toHaveText(actionName);
    expect(result.elements).toContainEqual(
      expect.objectContaining({ tag: "button", name: actionName })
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
