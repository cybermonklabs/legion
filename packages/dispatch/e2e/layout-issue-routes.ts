/** The new issue page's part of the layout routes: the stress issue's title and labels that its
 *  ready locators name (`outlineReady`), its presets' routes (`outlineViews`), the widths and body
 *  frames they are read at, the long paragraph whose last word the whole-text reading looks for,
 *  the body states each preset is read in, and the reader's way to the anchored document and its
 *  comment drawer, with the drawer's resize states. `e2e/layout-routes.ts` builds the new issue
 *  page's routes from them; this module takes only types from it, so the two form no import
 *  cycle. Like that module, it starts no server and does not import `./psql`, since the harness's
 *  own unit tests read it without a browser. */
import { expect, type Locator, type Page } from "@playwright/test";

import type { Preset } from "../web/src/features/issue-page/page-words";
import { expectTimeout } from "./expect-timeout";
import { marginResizeHandle, marginShell } from "./issue-page";
import { expectOpeningLanded, focusRow } from "./issue-page-g";
import type { LayoutSeed, LayoutState } from "./layout-routes";
import { settledValue } from "./settled";

/** The stress issue's title and labels, as `e2e/layout-seed.ts` writes them (its `prose(…, 170)`
 *  title, and these labels): the new issue page's ready locators name them, so a page that drew
 *  another issue, or this one without its stress data, never settles. */
export const STRESS_TITLE =
  "Local testing workflow for Dispatch, with every header property production holds - measured on production at every width from 360 to 1920 pixels, where a row of elements";
export const STRESS_LABELS = [
  "dispatch",
  "layout",
  "issue-header",
  "inbox",
  "accessibility",
  "regression",
  "phone-width",
  "needs-design-review",
  "customer-visible",
  "performance-budget",
  "browser-test",
  "priority-escalation",
  // A label of 40 wide characters with no break, the most the server takes (`maxIssueLabel16`).
  "mw".repeat(20),
];

/** Any one of the stress issue's labels, drawn whole. */
const STRESS_LABEL_TEXT = new RegExp(`^(${STRESS_LABELS.join("|")})$`);

const STATE_WAIT = { timeout: expectTimeout };

async function expectClassicScrollbar(page: Page): Promise<void> {
  const { clientWidth, innerWidth } = await page.evaluate(() => ({
    clientWidth: document.documentElement.clientWidth,
    innerWidth: window.innerWidth,
  }));
  expect(clientWidth, "the resize reading requires a classic page scrollbar").toBeLessThan(
    innerWidth
  );
}

/** Opens the anchored block's row for editing, the one way this source draws a document on the
 *  new issue page (`StagedDocument`), and answers that drawn document. It waits for the page's
 *  own opening to land first, since that opening moves the focus (`expectOpeningLanded`), then
 *  puts the focus on the row and presses Enter, which edits it. The route holds the page to no
 *  write meanwhile (`armWrites`): the editor sends presence, and nothing it stores. */
async function openAnchoredBlock(page: Page, seed: LayoutSeed): Promise<Locator> {
  await expectOpeningLanded(page);
  const row = await focusRow(page, seed.documentCommentNode);
  await page.keyboard.press("Enter");
  const drawn = row.locator("[data-editor-box] [data-document-drawn]");
  await expect(drawn, "Enter draws the anchored block's document").toBeVisible(STATE_WAIT);
  return drawn;
}

/** Draws the anchored block's document by editing its row (`openAnchoredBlock`), then presses
 *  the first anchored thread's mark in it, as a reader does, which opens the retained comment
 *  drawer (a modal sheet through 761 px) with the document's cards. A body-only load stops at
 *  the drawn document and leaves the drawer closed. */
export async function openAnchoredComment(
  page: Page,
  seed: LayoutSeed,
  { bodyOnly }: { readonly bodyOnly: boolean }
): Promise<void> {
  const drawn = await openAnchoredBlock(page, seed);
  if (bodyOnly) return;
  await drawn
    .locator(`[data-id=${JSON.stringify(seed.documentMark)}]`)
    .first()
    .click(STATE_WAIT);
  await expect(marginShell(page), "the mark opens the comment drawer").toBeVisible(STATE_WAIT);
}

/** Drags Details' resize handle to the left edge, holds the drawn drawer to the widest the handle
 *  then declares (`aria-valuemax`), and answers that widest. */
async function dragDetailsWide(page: Page): Promise<number> {
  const handle = marginResizeHandle(page);
  await handle.hover(STATE_WAIT);
  // Hover waits for a stable, visible handle, so its current box gives the drag's start.
  const box = await handle.boundingBox(STATE_WAIT);
  if (box === null) throw new Error("Details' resize handle has no box");
  const y = box.y + 2;
  await page.mouse.move(box.x + box.width / 2, y);
  await page.mouse.down();
  try {
    await page.mouse.move(0, y);
  } finally {
    await page.mouse.up();
  }
  const widest = await handle.getAttribute("aria-valuemax", STATE_WAIT);
  await expect(handle, "dragging to the left edge reaches Details' widest").toHaveAttribute(
    "aria-valuenow",
    widest ?? ""
  );
  const width = await marginShell(page).evaluate((el) => el.getBoundingClientRect().width);
  expect(
    Math.abs(width - Number(widest)),
    "the drawn comment drawer reaches its declared maximum"
  ).toBeLessThanOrEqual(1);
  return Number(widest);
}

export const documentResizeStates = [
  {
    act: async (page) => {
      await expectClassicScrollbar(page);
      await dragDetailsWide(page);
    },
    name: "comment-dragged-wide",
    widths: [1280, 1440],
  },
  {
    act: async (page) => {
      await expectClassicScrollbar(page);
      const handle = marginResizeHandle(page);
      await handle.focus(STATE_WAIT);
      const start = await marginShell(page).evaluate((el) => el.getBoundingClientRect().width);
      // The open drawer's widest follows the root's width, which its ResizeObserver reports a
      // frame after the drawer opened, so it is read once two reads agree.
      const max = Number(
        await settledValue("the comment drawer's widest", () =>
          handle.getAttribute("aria-valuemax", STATE_WAIT)
        )
      );
      for (let presses = 0; presses < 20; presses += 1) {
        await page.keyboard.press("ArrowLeft");
        // ArrowLeft's handler writes the width to a `useSyncExternalStore` store, which React
        // commits in the keydown's own task, so this read holds that press's clamped width.
        const now = Number(await handle.getAttribute("aria-valuenow", STATE_WAIT));
        if (now === max) {
          expect(now, "ArrowLeft widened the comment drawer").toBeGreaterThan(start);
          const drawn = await marginShell(page).evaluate((el) => el.getBoundingClientRect().width);
          expect(
            Math.abs(drawn - max),
            "the drawn keyboard-resized comment drawer reaches its maximum"
          ).toBeLessThanOrEqual(1);
          return;
        }
      }
      throw new Error("The comment drawer did not reach its declared bound in 20 key presses");
    },
    name: "comment-keyed-wide",
    widths: [1280, 1440],
  },
  {
    act: async (page) => {
      await expectClassicScrollbar(page);
      await page.setViewportSize({ height: 900, width: 3840 });
      const wideLimit = await dragDetailsWide(page);
      const handle = marginResizeHandle(page);
      await page.setViewportSize({ height: 900, width: 1280 });
      await expect
        .poll(
          async () => Number(await handle.getAttribute("aria-valuemax", STATE_WAIT)),
          STATE_WAIT
        )
        .toBeLessThan(wideLimit);
      const narrowLimit = await handle.getAttribute("aria-valuemax", STATE_WAIT);
      await expect(handle, "the widest drawer clamps when the window narrows").toHaveAttribute(
        "aria-valuenow",
        narrowLimit ?? ""
      );
      const drawn = await marginShell(page).evaluate((el) => el.getBoundingClientRect().width);
      expect(
        Math.abs(drawn - Number(narrowLimit)),
        "the drawn drawer follows the resized bound"
      ).toBeLessThanOrEqual(1);
    },
    name: "comment-wide-then-window-narrowed",
    widths: [1280],
  },
] satisfies readonly LayoutState[];

const classicConversationResize: LayoutState = {
  act: async (page) => {
    await expectClassicScrollbar(page);
    await page.setViewportSize({ height: 900, width: 3840 });
    await page.setViewportSize({ height: 900, width: 1280 });
  },
  name: "wide-then-window-narrowed",
  widths: [1280],
};

const planChart: LayoutState = {
  act: async (page) => {
    // Chart is the default, but the body can show before the tasks reach it.
    await page.locator('[data-plan-view="chart"][aria-pressed="true"]').waitFor(STATE_WAIT);
    await page.locator("[data-plan-chart] [data-plan-bar-row]").first().waitFor(STATE_WAIT);
  },
  name: "plan-chart",
};

const verificationRows: LayoutState = {
  act: async (page) => {
    // The check and result cells draw after the view's reads. CSS chooses the number of columns.
    await page
      .locator("[data-verification-table] [data-verification-check]")
      .first()
      .waitFor(STATE_WAIT);
  },
  name: "verification-rows",
};

const conversationFoot: LayoutState = {
  act: async (page) => {
    const foot = page.locator("[data-testid='issue-column'] > div:has(> [data-foot-box])");
    await foot.waitFor(STATE_WAIT);
    // Move through the document rather than focus the composer, which changes its contents.
    const scroll = 20;
    await page.evaluate((top) => window.scrollTo({ behavior: "instant", top }), scroll);
    await expect
      .poll(
        () =>
          foot.evaluate(
            (el) => ({
              gap: Math.abs(window.innerHeight - el.getBoundingClientRect().bottom),
              position: getComputedStyle(el).position,
              scroll: window.scrollY,
            }),
            undefined,
            STATE_WAIT
          ),
        {
          message: `Conversation's sticky foot must meet the window bottom after scrolling ${scroll} px`,
        }
      )
      .toEqual({ gap: expect.closeTo(0, 0), position: "sticky", scroll });
  },
  pinnedFoot: true,
  name: "conversation-foot",
};

export const bodyState: LayoutState = {
  act: async (page) => {
    await page.locator("[data-body-frame]").waitFor(STATE_WAIT);
  },
  name: "body",
};
export const bodyStates: Partial<Record<Preset, readonly LayoutState[]>> = {
  conversation: [bodyState, conversationFoot],
  plan: [planChart],
  verification: [verificationRows],
};

/** Responsive sidebar boundaries and frame readings, in addition to the shared samples. */
export const ISSUE_PAGE_WIDTHS = [390, 760, 761, 762, 768, 1024, 1279, 1631, 1664];

/** Controlled viewport/body-frame inputs, not a production panel-width formula. */
export const BODY_FRAME_TUPLES = [
  { viewport: 768, body: 384 },
  { viewport: 900, body: 516 },
  { viewport: 1024, body: 640 },
  { viewport: 1279, body: 895 },
  { viewport: 1280, body: 896 },
  { viewport: 1440, body: 1056 },
  { viewport: 1664, body: 1280 },
  { viewport: 1920, body: 1536 },
  { viewport: 2560, body: 2176 },
  { viewport: 3840, body: 3456 },
] as const;
export const LIVE_BODY_WIDTHS = [1280, 1440, 1631] as const;
export const WHOLE_TEXT_LAST_WORD = "layoutlastwordreachable";
export const WHOLE_TEXT = `${"Every rendered word remains readable when the allocated body becomes narrower, without an extra action to reveal it. ".repeat(18)}${WHOLE_TEXT_LAST_WORD}`;

export const outlineViews: readonly {
  name: string;
  view: Preset;
  drawn: string;
  states?: readonly LayoutState[];
}[] = [
  { name: "issue-spec-outline", view: "spec", drawn: "[data-spec-body]" },
  { name: "issue-dashboard-new", view: "dashboard", drawn: "[data-dashboard]" },
  {
    name: "issue-conversation-new",
    view: "conversation",
    drawn: "[data-issue-body]",
    states: [classicConversationResize],
  },
  { name: "issue-verification-new", view: "verification", drawn: "[data-verification-body]" },
  { name: "issue-plan-new", view: "plan", drawn: "[data-plan-body]" },
  { name: "issue-decisions-new", view: "decisions", drawn: "[data-decisions-body]" },
  { name: "issue-threads-new", view: "threads", drawn: "[data-thread-record]" },
];

/** What the new issue page has drawn once its issue's read answered and its header settled, with
 *  `drawn` the stage's own mark. The page's root draws in its first frame, saying "Loading
 *  issue…"; the column and the title are drawn once its read of the issue answered
 *  (`e2e/issue-page.ts`'s `gotoIssue`). */
export function outlineReady(page: Page, drawn: string): readonly Locator[] {
  return [
    page.getByTestId("issue-column"),
    page.locator(drawn),
    // The stress issue's whole title, and its labels: one of them drawn, or - where the page
    // folds every one of them into their count for want of width, as at 360 px - its count of
    // all thirteen. From 761 to 1279 px the labels stand in the sidebar the page folds to one
    // line of its group names (the design's 11.2), so there the line the issue's read drew is what
    // the page shows of them. A controlled equal-B input hides the sidebar slot in its own
    // style (`installBodyProof`), so there the body row that holds the input's allocation
    // stands for the labels, once its hidden sidebar holds them drawn.
    page
      .locator("[data-issue-page]")
      .getByRole("heading", { exact: true, level: 1, name: STRESS_TITLE }),
    page
      .locator("[data-issue-page]")
      .getByText(STRESS_LABEL_TEXT)
      .filter({ visible: true })
      .or(
        page
          .locator("[data-issue-page]")
          .getByRole("button", { exact: true, name: `+${STRESS_LABELS.length} labels` })
      )
      .or(page.locator("[data-issue-page] [data-sidebar-fold] > button[aria-controls]"))
      .or(
        page
          .locator("[data-issue-page] [data-issue-body-row]")
          .filter({ has: page.locator("[data-layout-proof-allocation]") })
          .filter({
            has: page.locator("[data-issue-sidebar-slot]").getByText(STRESS_LABEL_TEXT),
          })
      )
      .first(),
    // The header's count of what waits on the reader: the stress issue gives alice one item,
    // a decision, which `useWaitingItems` draws only once the decisions document's comments
    // answer, a read the page sends after the issue and its decisions answered. Until then the
    // header's first line is one control short, and a reading in that time reads a header
    // still filling: the count takes room on that line as it comes in, and until the labels' fit
    // reads the line again the labels' box stands squeezed to a few pixels.
    page.locator("[data-issue-page]").getByTestId("issue-whose-turn"),
  ];
}
