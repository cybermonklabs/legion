/** @stack real
 * The 44 px floor of `styles.css` below 1280 px holds only where a pointer of the device is coarse.
 * With a mouse alone each control takes the size its own classes give it, as at 1280 px.
 * With touch the floor holds, and from 1280 px nothing changes.
 *
 * The size checks read a seeded issue's Conversation opened at `?issue_page=new`, the one view
 * that draws the outline and its Contents list. They also read today's Inbox.
 * The controls they read, with the size their own classes give them:
 *
 * - the Focus branch toggle above the Contents list (`IssueContents.tsx`): `text-xs leading-5`,
 *   `py-px` and a 1 px border, 24 px tall at every width;
 * - the view row's Outline control (`OutlineSheet` in `contents-frame.tsx`), which stands in the
 *   Contents pane's place where the pane does not fit the body frame: `text-sm leading-5`,
 *   `py-1.5` and a 1 px border, 34 px tall;
 * - each view menu row below 1280 px: the shared `DisplayMenu` label around its radio.
 *   From 768 px without the touch floor, `IssuePresets.tsx` gives it 7 px of padding
 *   above and below the 20 px text line, for a total of 34 px;
 * - the owner link of a row of today's Inbox list, whose height at 1280 px is the one its classes
 *   give it, read there. Under touch that link keeps its words' height because the row itself is
 *   its target: below the Inbox's split width it is a phone row's key (`PhoneRowKey`), and from
 *   it the key of a compact row beside the reading pane (`ShortRowFrame` in `Inbox.tsx`);
 * - with a mouse, the seeded question's answer box in the reading pane or reading view, whose
 *   height at 1280 px is the one its classes give it, read there.
 *
 * The touch row measures the labels a reader can tap to pick a view, not the Keys dialog.
 * The dialog's controls are already 44 px tall by their own `min-h-11`.
 *
 * Chromium's emulation reads touch as a coarse primary pointer, and its media-feature overrides
 * do not take `any-pointer`, so no row can drive a device whose primary pointer is a mouse and
 * which also has a touch screen. The CSSOM row checks the media conditions in the built stylesheet.
 * It checks the whole selector for the view row's rule under the coarse condition, including
 * `:not([role="menu"] *):not([role="dialog"] *)`.
 */

import type { Locator, Page } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { PRESET_ORDER } from "../web/src/features/issue-page/page-words";
import { createAsk, createIssue, createProject } from "./api";
import { askCard, inboxRow, readingView, selectRow } from "./inbox-pane";
import {
  contentsPane,
  gotoIssue,
  outlineControl,
  outlineSheet,
  presetChooser,
  presetMenu,
  presetToggles,
  presetToolbar,
  viewportAt,
} from "./issue-page";
import { focusBranchControl } from "./issue-page-j";
import { SPLIT_WIDTH } from "./reading-pane";
import { expect, test } from "./test";
import { asUser } from "./users";

const SPEC = "# Control floor\n\n## Requirements\n\nThe controls take their own size.\n";
const QUESTION = "Which size does a control take with a mouse?";
/** The touch row's second question: from the split width the reading pane always shows a row, so
 *  the key's tap there is read on a row the pane is not showing yet. */
const OTHER_QUESTION = "Which row does a tap on its key open?";
/** Who asks the seeded questions. */
const ASKER = { actor: { id: "e2e-control-floor", kind: "session" }, as: "agent" } as const;

interface FloorSeed {
  readonly askId: string;
  readonly key: string;
}

/** One issue with a spec, assigned to alice, and one open question of hers on it, which today's
 *  Inbox lists. */
async function seedFloor(): Promise<FloorSeed> {
  await createProject({ key: "FLR", name: "Control floor" });
  const issue = await createIssue({
    assignee: "alice",
    project: "FLR",
    spec: SPEC,
    title: "Floor",
  });
  const ask = await createAsk(issue.key, { question: QUESTION }, ASKER);
  return { askId: ask.id, key: issue.key };
}

/** The box of `control`, which must be drawn. */
async function box(control: Locator, what: string): Promise<{ height: number; width: number }> {
  await expect(control, `${what} is not drawn`).toBeVisible();
  // The control is drawn, waited for above, so its box is the drawn one.
  const read = await control.boundingBox();
  if (read === null) throw new Error(`${what} has no box`);
  return { height: read.height, width: read.width };
}

/** The seeded issue's Conversation on the new page: the issue's own address opens Dashboard,
 *  which draws no outline and no Contents list (`contents-frame.tsx`). */
function conversationPath(key: string): string {
  return `${presetPath(key, "conversation")}?issue_page=new`;
}

/** The new page of the seeded issue at `width`, with the Contents list's Focus branch toggle: the
 *  pane's where the pane stands, from 1024 to 1279 px and from 1376 px (`useContentsPaneFit`),
 *  and the Outline sheet's below 1024 px. */
async function focusToggle(page: Page, key: string, width: number): Promise<Locator> {
  await page.setViewportSize(viewportAt(width));
  await gotoIssue(page, conversationPath(key));
  if (width >= 1024) return focusBranchControl(contentsPane(page));
  await outlineControl(page).click();
  return focusBranchControl(outlineSheet(page));
}

/** The new page of the seeded issue at `width`, with the control the Contents list is reached by
 *  there and its name. The pane stands only where the body frame B reaches 64rem and keeps the
 *  body's 600 px (`useContentsPaneFit`), and the view row draws its Outline control wherever the
 *  pane does not, never both. At 1280 px B is the window less the sidebar's 22rem column, under
 *  64rem, so the control is the Outline control; at 1440 px the pane stands, and the control is
 *  its Focus branch. The control is waited for before the other is counted, so the count is read
 *  on the page that made the decision, not on one still loading. */
async function contentsControl(
  page: Page,
  key: string,
  width: 1280 | 1440
): Promise<{ control: Locator; name: string }> {
  if (width === 1440) {
    const control = await focusToggle(page, key, width);
    await expect(control, `Focus branch at ${width} is not drawn`).toBeVisible();
    await expect(
      outlineControl(page),
      `the Outline control is drawn at ${width} px, where the Contents pane stands`
    ).toHaveCount(0);
    return { control, name: "Focus branch" };
  }
  await page.setViewportSize(viewportAt(width));
  await gotoIssue(page, conversationPath(key));
  const control = outlineControl(page);
  await expect(control, `the Outline control at ${width} is not drawn`).toBeVisible();
  await expect(
    contentsPane(page),
    `the Contents pane is drawn at ${width} px, where it does not fit the body frame`
  ).toHaveCount(0);
  return { control, name: "the Outline control" };
}

/** The choices of the view row's menu, which the row's one control opens below 1280 px: the
 *  shared display menu's rows, each a label around its radio (`DisplayMenu.tsx`). */
async function menuItems(page: Page): Promise<Locator> {
  await presetChooser(page).click();
  const items = presetMenu(page).locator("label:has(input[type='radio'])");
  await expect(items.first()).toBeVisible();
  await expect(items).toHaveCount(PRESET_ORDER.length);
  return items;
}

/** The owner link of the seeded question's row in today's Inbox, at `width`. */
async function inboxLink(page: Page, askId: string, width: number): Promise<Locator> {
  await page.setViewportSize(viewportAt(width));
  await page.goto("/?assignee=everyone");
  return inboxRow(page, askId).locator("a[data-inbox-owner]").first();
}

// SLOW(>=2s): seed an issue and a question, then read controls and open the question at three widths.
test("with a mouse below 1280 px a control takes its 1280 px height", async ({ browser }) => {
  const seed = await seedFloor();
  const context = await asUser(browser, "alice", { hasTouch: false });
  try {
    const page = await context.newPage();
    const atDesktop = await box(await inboxLink(page, seed.askId, 1280), "the Inbox link at 1280");
    const answerAtDesktop = await box(
      (await askCard(page, seed.askId)).locator("[data-ask-answer]"),
      "the answer box at 1280"
    );
    for (const width of [1024, 1100]) {
      const toggle = await box(
        await focusToggle(page, seed.key, width),
        `Focus branch at ${width}`
      );
      expect(toggle.height, `Focus branch at ${width} px is not its own 24 px`).toBeCloseTo(24, 0);
      // Wait for every view before measuring its clickable row.
      for (const item of await (await menuItems(page)).all()) {
        expect(
          (await box(item, `a view menu item at ${width}`)).height,
          `a view menu item at ${width} px is not its own 34 px`
        ).toBeCloseTo(34, 0);
      }
      await page.keyboard.press("Escape");
      const link = await box(
        await inboxLink(page, seed.askId, width),
        `the Inbox link at ${width}`
      );
      expect(link.height, `the Inbox link at ${width} px is not its 1280 px height`).toBeCloseTo(
        atDesktop.height,
        0
      );
      const answer = await box(
        (await askCard(page, seed.askId)).locator("[data-ask-answer]"),
        `the answer box at ${width}`
      );
      expect(answer.height, `the answer box at ${width} px is not its 1280 px height`).toBeCloseTo(
        answerAtDesktop.height,
        0
      );
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): an issue and two questions seeded, and each control read with touch on.
test("with touch the floor holds @phone", async ({ browser }, testInfo) => {
  const seed = await seedFloor();
  const other = await createAsk(seed.key, { question: OTHER_QUESTION }, ASKER);
  const width = testInfo.project.name === "iphone" ? 390 : 1024;
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    // Soft, so a run reports every control under the floor, the menu's items after the toggle.
    const atLeast44 = (read: { height: number; width: number }, what: string) => {
      expect
        .soft(read.height, `${what} is under 44 px tall at ${width} px`)
        .toBeGreaterThanOrEqual(44);
      expect
        .soft(read.width, `${what} is under 44 px wide at ${width} px`)
        .toBeGreaterThanOrEqual(44);
    };
    atLeast44(await box(await focusToggle(page, seed.key, width), "Focus branch"), "Focus branch");
    if (width < 1024) await page.keyboard.press("Escape");
    // Wait for every view before measuring its clickable row.
    for (const item of await (await menuItems(page)).all()) {
      expect
        .soft(
          (await box(item, "a view menu item")).height,
          `a view menu item is under 44 px at ${width} px`
        )
        .toBeGreaterThanOrEqual(44);
    }
    await page.keyboard.press("Escape");
    const link = await inboxLink(page, seed.askId, width);
    if (width < SPLIT_WIDTH) {
      // Below the Inbox's split width the key of a phone row keeps its words' height, since the
      // row itself is that link's target: a plain tap on the key opens the same row in place, as
      // a press anywhere else in the row does (`PhoneRowKey` in `PhoneRows.tsx`, and the rule for
      // `[data-inbox-row-head] a[data-inbox-owner][href]` in styles.css). The 44 px is then the
      // row's own box, an equivalent target (WCAG 2.2's 2.5.8), and both halves of that are read
      // here (INFRA-6758's architect's ruling,
      // dispatch://INFRA-6758/comment/fab6ef72-f4f4-4d7f-992d-e39a137887d3).
      atLeast44(
        await box(inboxRow(page, seed.askId).first(), "the Inbox key's row"),
        "the Inbox key's row"
      );
      await link.click();
      await expect(
        readingView(page),
        "a plain tap on the Inbox key opens its own row in place, so the row is the key's target"
      ).toBeVisible();
    } else {
      // From the split width the key is a link in line one of a 56 px compact row, and it keeps
      // its words' height under touch too (the rule for `[data-inbox-compact-row]
      // [data-inbox-row-line] a[href]` in styles.css): a plain tap on the key opens its own row
      // beside the reading pane, as a press anywhere else in the row does (`ShortRowFrame` in
      // `Inbox.tsx`, spec R15), so the row is again the key's equivalent target. Both halves are
      // read here, the tap on a row the pane is not showing yet: the row's box, and that the tap
      // opens that very row on the Inbox's own address rather than following the link.
      atLeast44(
        await box(inboxRow(page, seed.askId).first(), "the Inbox key's row"),
        "the Inbox key's row"
      );
      await selectRow(page, other.id);
      await link.tap();
      const address = () => {
        const url = new URL(page.url());
        return { item: url.searchParams.get("item"), path: url.pathname };
      };
      await expect
        .poll(address, {
          message: "a plain tap on the Inbox key opens its own row and keeps the Inbox's address",
        })
        .toEqual({ item: seed.askId, path: "/" });
      await expect(
        inboxRow(page, seed.askId).first(),
        "a plain tap on the Inbox key selects its own row beside the reading pane"
      ).toHaveAttribute("data-inbox-selected", "true");
    }
  } finally {
    await context.close();
  }
});

/** The heights these controls' own classes give them at 1280 and 1440 px, with a mouse and with
 *  touch alike: the Contents list's control - the Outline control at 1280 px, where the pane does
 *  not fit the body frame, and the pane's Focus branch at 1440 px - then the view row's seven
 *  toolbar toggles, in order, to a tenth of a pixel. */
const BASE_HEIGHTS: Readonly<Record<1280 | 1440, readonly number[]>> = {
  1280: [34, 33, 33, 33, 33, 33, 33, 33],
  1440: [24, 33, 33, 33, 33, 33, 33, 33],
};

// SLOW(>=2s): an issue seeded and read at two widths, with a mouse and with touch.
test("at 1280 px and above nothing changes", async ({ browser }) => {
  const seed = await seedFloor();
  for (const hasTouch of [false, true]) {
    const pointer = hasTouch ? "touch" : "a mouse";
    const context = await asUser(browser, "alice", { hasTouch });
    try {
      const page = await context.newPage();
      for (const width of [1280, 1440] as const) {
        const { control, name } = await contentsControl(page, seed.key, width);
        const read = [(await box(control, `${name} at ${width}`)).height];
        await expect(presetToolbar(page)).toBeVisible();
        // The toolbar is drawn, waited for above, and its toggles are drawn with it.
        for (const one of await presetToggles(page).all()) {
          read.push((await box(one, `a toolbar toggle at ${width}`)).height);
        }
        const tenths = read.map((height) => Math.round(height * 10) / 10);
        test.info().annotations.push({
          description: `${hasTouch ? "touch" : "mouse"} at ${width}: ${tenths.join(" ")}`,
          type: "heights",
        });
        expect
          .soft(
            tenths,
            `${name} and the toolbar's toggles at ${width} px with ${pointer} are not the base's heights`
          )
          .toEqual(BASE_HEIGHTS[width]);
      }
    } finally {
      await context.close();
    }
  }
});

/** A media condition with its width written as Media Queries 4's range, `(width <= Npx)`, as a
 *  minifier may write it, in the form `styles.css` writes it, `(max-width: Npx)`. */
function legacyWidth(condition: string): string {
  return condition.replace(/\(width\s*<=\s*(\d+px)\)/g, "(max-width: $1)");
}

// The stylesheet's `(width < 80rem) and (any-pointer: coarse)`, as the CSSOM serializes it
// (`CSSMediaRule.conditionText`).
const COARSE_FLOOR = "(not (min-width: 80rem)) and (any-pointer: coarse)";
// The Inbox's own phone layout, below its split width (`INBOX_PHONE_VIEWPORT_QUERY`), where a
// row's key takes none of the floor because the row itself is its target.
const COARSE_INBOX_PHONE_FLOOR = "(max-width: 1023px) and (any-pointer: coarse)";
const FLOOR_DIMENSIONS = ["min-height", "min-width"] as const;

/** The floor and the rules that adjust it. Each property identifies a rule with that selector. */
const FLOOR_RULES = [
  {
    selector:
      'button, a:not(.prose a):not(.dispatch-inline-link), input:not([type="checkbox"]):not([type="radio"]), select, textarea',
    property: "min-height",
    condition: COARSE_FLOOR,
  },
  {
    selector:
      '[data-filter-row] :is(button, a, input, select):not([role="menu"] *):not([role="dialog"] *)',
    property: "min-height",
    condition: COARSE_FLOOR,
  },
  // The new page's header draws each of its controls as a design-language control
  // (`ds-control`), which takes its own size back from the floor, so the header has no rule of
  // its own here.
  {
    selector: "button, a:not(.prose a):not(.dispatch-inline-link)",
    property: "display",
    condition: COARSE_FLOOR,
  },
  { selector: ".prose a", property: "padding-block", condition: COARSE_FLOOR },
  { selector: ".dispatch-inline-link", property: "padding-block", condition: COARSE_FLOOR },
  {
    selector: 'label:has(input[type="checkbox"]), label:has(input[type="radio"])',
    property: "min-height",
    condition: COARSE_FLOOR,
  },
  {
    selector:
      "[data-node-row] button:is([data-node-bullet], .dispatch-inline-link), [data-node-words] a[data-row-reference][href]",
    property: "min-height",
    condition: COARSE_FLOOR,
  },
  {
    selector: "[data-node-row] button.dispatch-inline-link:not([data-pick-option])",
    property: "display",
    condition: COARSE_FLOOR,
  },
  {
    selector: "[data-node-row] button[data-pick-option]",
    property: "display",
    condition: COARSE_FLOOR,
  },
  {
    selector: "[data-node-words] a[data-row-reference][href]",
    property: "display",
    condition: COARSE_FLOOR,
  },
  {
    selector: "[data-inbox-row-head] a[data-inbox-owner][href]",
    property: "min-height",
    condition: COARSE_INBOX_PHONE_FLOOR,
  },
  {
    selector:
      '[data-issue-composer] button:not([role="menu"] *):not([role="dialog"] *):not([role="listbox"] *)',
    property: "display",
    condition: COARSE_FLOOR,
  },
  {
    selector: '[data-issue-composer] textarea:not([role="dialog"] *)',
    property: "min-height",
    condition: COARSE_FLOOR,
  },
] as const;

/** Match minified and re-serialized selectors without losing descendant combinators. */
function normalizeSelector(selector: string): string {
  return selector
    .trim()
    .replace(/\s+/g, " ")
    .replace(/\s*,\s*/g, ",")
    .replace(/\[([\w-]+)=(["'])([\w-]+)\2\]/g, "[$1=$3]");
}

/** Whether `ruleSelector`, as the built sheet writes it, is the rule the inventory lists: every
 *  selector the entry names stands in the rule's own list. The build joins neighbouring rules
 *  that set the same thing into one list (`.dispatch-inline-link` and the ask card's copy of
 *  it), so an entry is one of a list's selectors as often as it is the whole list. */
function listsSelector(ruleSelector: string, entrySelector: string): boolean {
  const parts = new Set(ruleSelector.split(","));
  return entrySelector.split(",").every((part) => parts.has(part));
}

interface StyleRuleRead {
  readonly selector: string;
  readonly media: readonly string[];
  readonly declarations: Readonly<Record<string, string>>;
}

function mediaPath(media: readonly string[]): string {
  return media.join(" > ") || "(no media condition)";
}

// SLOW(>=2s): seeds an issue and loads its page to read the built stylesheets.
test("the floor's rule is keyed to any coarse pointer", async ({ browser }) => {
  const seed = await seedFloor();
  const context = await asUser(browser, "alice", { hasTouch: false });
  try {
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${seed.key}?issue_page=new`);
    const properties = [
      ...new Set([...FLOOR_RULES.map(({ property }) => property), ...FLOOR_DIMENSIONS]),
    ];
    const rawRules = await page.evaluate((properties) => {
      const found: StyleRuleRead[] = [];
      const visit = (rules: CSSRuleList, media: readonly string[]) => {
        for (const rule of rules) {
          if (rule instanceof CSSMediaRule) {
            visit(rule.cssRules, [...media, rule.conditionText]);
          } else if (rule instanceof CSSStyleRule) {
            const declarations: Record<string, string> = {};
            for (const property of properties) {
              const value = rule.style.getPropertyValue(property);
              if (value !== "") declarations[property] = value;
            }
            if (Object.keys(declarations).length > 0) {
              found.push({ selector: rule.selectorText, media, declarations });
            }
            if (rule.cssRules.length > 0) visit(rule.cssRules, media);
          } else if ("cssRules" in rule && rule.cssRules instanceof CSSRuleList) {
            visit(rule.cssRules, media);
          }
        }
      };
      for (const sheet of document.styleSheets) visit(sheet.cssRules, []);
      return found;
    }, properties);
    const rules = rawRules.map((rule) => ({
      ...rule,
      selector: normalizeSelector(rule.selector),
      media: rule.media.map(legacyWidth),
    }));

    const buttonFloor = rules
      .filter(
        (rule) =>
          rule.declarations["min-height"] === "44px" && /(^|,)button(,|$)/.test(rule.selector)
      )
      .map((rule) => mediaPath(rule.media));
    expect
      .soft(
        buttonFloor,
        `button (min-height: 44px) found under ${buttonFloor.join(", ") || "(none)"}`
      )
      .toEqual([COARSE_FLOOR]);

    const inventory = FLOOR_RULES.map((rule) => ({
      ...rule,
      selector: normalizeSelector(rule.selector),
    }));
    for (const { selector, property, condition } of inventory) {
      const conditions = [
        ...new Set(
          rules
            .filter(
              (rule) =>
                listsSelector(rule.selector, selector) && rule.declarations[property] !== undefined
            )
            .map((rule) => mediaPath(rule.media))
        ),
      ];
      expect
        .soft(
          conditions,
          `${selector} (${property}) found under ${conditions.join(", ") || "(none)"}`
        )
        .toEqual([condition]);
    }

    const unexpectedFloors: string[] = [];
    for (const { selector, media, declarations } of rules) {
      if (!media.includes(COARSE_FLOOR) && !media.includes(COARSE_INBOX_PHONE_FLOOR)) continue;
      if (
        inventory.some(
          (rule) =>
            listsSelector(selector, rule.selector) && declarations[rule.property] !== undefined
        )
      ) {
        continue;
      }
      for (const property of FLOOR_DIMENSIONS) {
        if (declarations[property] === "44px") {
          unexpectedFloors.push(`${selector} (${property}: 44px) found under ${mediaPath(media)}`);
        }
      }
    }
    expect(unexpectedFloors, "unlisted 44 px floor rules").toEqual([]);
  } finally {
    await context.close();
  }
});
