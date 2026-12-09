/** @stack real The Inbox's reading column, its keys and its keyboard focus use the actual app. */
import { expectTimeout } from "./expect-timeout";
import { walkFocus } from "./focus-obscured";
import { inboxList, paneScroller, selectedRow, selectRow } from "./inbox-pane";
import { scannedRouteStates } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { openRouteState } from "./review-state-open";
import { expect, test } from "./test";
import { withAlice } from "./users";

/** The reviewer's open question on the OPS issue `e2e/workspace.ts` writes, which has no options,
 *  so its card answers in a text box. */
const ROTATION_QUESTION = "Rotate the token before or after the deploy?";

/** The draft `inbox/answer-box-with-text` types into that question's answer box. */
const ANSWER_DRAFT = "After the deploy, once the new build is serving.";

// SLOW(>=2s): seed, sign in, open the reading column by its keys and walk its actual controls.
test("the focus walk goes on from the reading column's scroller to its answer box", async ({
  browser,
}) => {
  const seed = await seedReviewRoutes({ boundMs: expectTimeout });
  await withAlice(browser, async (page) => {
    const item = scannedRouteStates.find((entry) => entry.key === "inbox/reading-pane-open");
    const state = item?.state;
    if (item === undefined || state === undefined) {
      throw new Error("No review state inbox/reading-pane-open");
    }
    await openRouteState(page, item, seed);

    // `j` opened whichever row came next; the walk needs a question that answers in a text box.
    const row = inboxList(page).locator("[data-inbox-row]").filter({ hasText: ROTATION_QUESTION });
    await expect(row).toHaveCount(1);
    const askId = (await row.getAttribute("data-inbox-row")) ?? "";
    expect(askId).not.toBe("");
    await selectRow(page, askId);
    await page.keyboard.press("l");
    const card = paneScroller(page).locator(`article[data-ask-card="${askId}"]`);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", askId);
    await expect
      .poll(() => new URL(page.url()).searchParams.get("item"), {
        message: "the reading column shows the rotation question",
      })
      .toBe(askId);
    await expect(paneScroller(page)).toBeFocused();
    await expect(card.locator("[data-ask-question]")).toHaveText(ROTATION_QUESTION);
    await expect(card.getByRole("textbox", { exact: true, name: "Your answer" })).toBeVisible();

    const result = await walkFocus(page, {
      route: item.route.name,
      state: state.name,
      witness: state.opened(page),
    });

    expect(result.stop).not.toBe("state closed");
    expect(result.elements).toContainEqual(
      expect.objectContaining({ tag: "textarea", name: "Your answer" })
    );
    await expect(state.opened(page)).toBeVisible();
    await expect(card).toBeVisible();
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", askId);
    expect(new URL(page.url()).searchParams.get("item")).toBe(askId);
  });
});

// SLOW(>=2s): seed, sign in, type a draft in the reading column and walk its actual controls.
test("the focus walk goes on from the answer box's draft to its Answer and keeps the draft", async ({
  browser,
}) => {
  const seed = await seedReviewRoutes({ boundMs: expectTimeout });
  await withAlice(browser, async (page) => {
    const item = scannedRouteStates.find((entry) => entry.key === "inbox/answer-box-with-text");
    const state = item?.state;
    if (item === undefined || state === undefined) {
      throw new Error("No review state inbox/answer-box-with-text");
    }
    await openRouteState(page, item, seed);

    // The state picked the rotation question's row, pressed Enter into its answer box and typed
    // the draft there.
    const row = inboxList(page).locator("[data-inbox-row]").filter({ hasText: ROTATION_QUESTION });
    await expect(row).toHaveCount(1);
    const askId = (await row.getAttribute("data-inbox-row")) ?? "";
    expect(askId).not.toBe("");
    const card = paneScroller(page).locator(`article[data-ask-card="${askId}"]`);
    const field = card.getByRole("textbox", { exact: true, name: "Your answer" });
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", askId);
    await expect
      .poll(() => new URL(page.url()).searchParams.get("item"), {
        message: "the reading column shows the rotation question",
      })
      .toBe(askId);
    await expect(card.locator("[data-ask-question]")).toHaveText(ROTATION_QUESTION);
    await expect(field).toBeVisible();
    await expect(field).toBeFocused();
    await expect(field).toHaveValue(ANSWER_DRAFT);

    const result = await walkFocus(page, {
      route: item.route.name,
      state: state.name,
      witness: state.opened(page),
    });

    expect(result.stop).not.toBe("state closed");
    expect(result.elements).toContainEqual(
      expect.objectContaining({ tag: "button", name: "Answer" })
    );
    await expect(state.opened(page)).toBeVisible();
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", askId);
    expect(new URL(page.url()).searchParams.get("item")).toBe(askId);
    await expect(field).toBeVisible();
    await expect(field).toHaveValue(ANSWER_DRAFT);
  });
});
