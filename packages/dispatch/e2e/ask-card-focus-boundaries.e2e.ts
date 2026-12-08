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
