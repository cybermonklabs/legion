/** the row presses the view row over an issue the server seeds and serves, and reads each count
 *  its reads answer */

import type { Page } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { PRESET_NAMES, type Preset } from "../web/src/features/issue-page/page-words";
import { seedWholeIssue } from "./issue-layout-seed";
import { gotoIssue, phase, presetCount, presetToggle, presetToolbar } from "./issue-page";
import { expectIssuePageDrawn, expectOpeningLanded, focusThePage } from "./issue-page-g";
import { addressOf, FILTERS, PAGE_VIEWS, presetControls, ROW_MS } from "./issue-page-t-rows";
import { owedUnless, treeReadGate } from "./issue-page-t-tree";
import { expect, test } from "./test";

/**
 * Row 7 of the rows that draw the new issue page from the tree read: the view row's controls in
 * root R2's order, one active at a time (spec R12). The head of `e2e/issue-page-t-rows.ts` says
 * what the rows read and what their gates are.
 */

/** Root R2's one declared list of views, by the view row's own tokens: every control the row may
 *  draw, in the order it draws them. Dashboard, Threads and Documents are each a line its own
 *  part adds with its view (spec R12). */
const ROOT_R2_ORDER = [
  "dashboard",
  "conversation",
  "spec",
  "verification",
  "plan",
  "decisions",
  "threads",
  "documents",
  "graph",
] as const;

/** The token a control's drawn name is the word of (`PRESET_NAMES`), and the name itself where no
 *  token's word is it. */
function tokenOf(name: string): string {
  const named = Object.entries(PRESET_NAMES).find(([, word]) => word === name);
  return named === undefined ? name : named[0];
}

/** Each control of the row of toggles, by its token, in the order the row draws them. */
async function drawnControls(page: Page): Promise<string[]> {
  return (await presetControls(page)).map((control) => tokenOf(control.name));
}

/** Each control of the row whose pressed state is on, by its token. */
async function activeControls(page: Page): Promise<string[]> {
  return (await presetControls(page)).flatMap((control) =>
    control.pressed ? [tokenOf(control.name)] : []
  );
}

/** Fails unless the one control whose pressed state is on is `view`'s, after `what`. */
async function expectOneActive(page: Page, view: Preset, what: string): Promise<void> {
  await expect
    .poll(() => activeControls(page), {
      message: `after ${what}, one control is active, ${PRESET_NAMES[view]}`,
    })
    .toEqual([view]);
}

// c-row-controls.
// SLOW(>=2s): the whole seeded issue, loaded twice, and eleven presses of the view row, each
// waited for until its address and its one active control are drawn.
test("the view row holds its controls in order, one active at a time", async ({ browser }) => {
  test.setTimeout(ROW_MS);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    owedUnless(await treeReadGate(page, seeded.key));
    await gotoIssue(page, presetPath(seeded.key, "conversation"));
    await expectIssuePageDrawn(page);
    await expect(presetToolbar(page), "the row of toggles is not drawn at 1440 px").toHaveCount(1);

    // Root R2's order, read from the drawn row and not from the page's own list: each control the
    // row draws stands where that order puts it, and the six views of this page are among them.
    const drawn = await drawnControls(page);
    expect(drawn, "the controls stand in root R2's order").toEqual(
      ROOT_R2_ORDER.filter((view) => drawn.includes(view))
    );
    expect(
      PAGE_VIEWS.filter((view) => !drawn.includes(view)),
      "the row draws a control for each of the page's six views"
    ).toEqual([]);

    // Each filter draws its count, and Graph none.
    for (const filter of FILTERS) {
      await expect(presetCount(page, filter), `${PRESET_NAMES[filter]} draws its count`).toHaveText(
        /^\d+\+?$/
      );
    }
    await expect(presetCount(page, "graph"), "Graph draws no count").toHaveCount(0);

    await expectOneActive(page, "conversation", "the load");
    // A filter's press turns it on and every other control off, and its second press returns to
    // Conversation.
    for (const filter of FILTERS) {
      const name = PRESET_NAMES[filter];
      await presetToggle(page, filter).click();
      await expect(page, `${name} pressed is not at its address`).toHaveURL(
        addressOf(seeded.key, filter)
      );
      await expectOneActive(page, filter, `a press of ${name}`);
      await presetToggle(page, filter).click();
      await expect(page, `${name} pressed again is not at Conversation's address`).toHaveURL(
        addressOf(seeded.key, "conversation")
      );
      await expectOneActive(page, "conversation", `a second press of ${name}`);
    }
    // Graph's press turns every filter off, and its second press returns to Conversation.
    await presetToggle(page, "plan").click();
    await expectOneActive(page, "plan", "a press of Plan");
    await presetToggle(page, "graph").click();
    await expect(page, "Graph pressed is not at its address").toHaveURL(
      addressOf(seeded.key, "graph")
    );
    await expectOneActive(page, "graph", "a press of Graph with Plan on");
    await presetToggle(page, "graph").click();
    await expect(page, "Graph pressed again is not at Conversation's address").toHaveURL(
      addressOf(seeded.key, "conversation")
    );
    await expectOneActive(page, "conversation", "a second press of Graph");
    // Conversation's press returns to the page with no filter on.
    await presetToggle(page, "decisions").click();
    await expectOneActive(page, "decisions", "a press of Decisions");
    await presetToggle(page, "conversation").click();
    await expect(page, "Conversation pressed is not at the issue's own address").toHaveURL(
      addressOf(seeded.key, "conversation")
    );
    await expectOneActive(page, "conversation", "a press of Conversation with Decisions on");

    // `t g` opens Graph.
    await gotoIssue(page, presetPath(seeded.key, "conversation"));
    await expectOpeningLanded(page);
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("g");
    await expect(page, "t g did not open Graph").toHaveURL(addressOf(seeded.key, "graph"));
    await expectOneActive(page, "graph", "t g");
  });
});
