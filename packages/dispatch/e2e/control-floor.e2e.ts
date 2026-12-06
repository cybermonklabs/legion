/** @stack real
 * The 44 px floor of `styles.css` below 1280 px holds only where a pointer of the device is coarse.
 * With a mouse alone each control takes the size its own classes give it, as at 1280 px.
 * With touch the floor holds for what is not a control of the page, and a control of the page
 * keeps its own height (28 px with a mouse, 36 px by touch) at every width.
 *
 * The size checks read a seeded issue's Conversation opened at `?issue_page=new`, the one view
 * that draws the outline and its Contents list. They also read today's Inbox.
 * The controls they read, with the size the page gives them (dispatch://INFRA-6968's design,
 * part 4: a control of the page is 28 px tall with a mouse and 36 px by touch, a line of a menu
 * 32 px and 44 px, and the floor does not hold it):
 *
 * - the Focus branch toggle above the Contents list (`IssueContents.tsx`): `pageControlHeight`,
 *   28 px with a mouse and 36 px by touch, at every width;
 * - each view menu row below 1280 px: the shared `DisplayMenu` label around its radio, whose
 *   `optionClassName` in `IssuePresets.tsx` is `pageListLine`, a line of a list, 32 px with a
 *   mouse and 44 px by touch;
 * - the owner link of a row of today's Inbox list, whose height at 1280 px is the one its classes
 *   give it, read there;
 * - with a mouse, the seeded question's answer box in the reading pane or reading view, whose
 *   height at 1280 px is the one its classes give it, read there.
 *
 * The touch row measures the labels a reader can tap to pick a view, not the Keys dialog.
 * The dialog's controls are already 44 px tall by their own `min-h-11`.
 *
 * Chromium's emulation reads touch as a coarse primary pointer, and its media-feature overrides
 * do not take `any-pointer`, so no row can drive a device whose primary pointer is a mouse and
 * which also has a touch screen. The CSSOM row checks the media conditions in the built stylesheet.
 * It finds the view row's rule under the coarse condition by every part of its selector list,
 * each whole, `:not([role="menu"] *):not([role="dialog"] *)` included (`holdsSelector`).
 */

import type { Locator, Page } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { PRESET_ORDER } from "../web/src/features/issue-page/page-words";
import { createAsk, createIssue, createProject } from "./api";
import { askCard, inboxRow } from "./inbox-pane";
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
import { expect, test } from "./test";
import { asUser } from "./users";

const SPEC = "# Control floor\n\n## Requirements\n\nThe controls take their own size.\n";
const QUESTION = "Which size does a control take with a mouse?";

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
  const ask = await createAsk(
    issue.key,
    { question: QUESTION },
    { actor: { id: "e2e-control-floor", kind: "session" }, as: "agent" }
  );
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

/** The new page of the seeded issue at `width`, with the Contents list's Focus branch toggle:
 *  the pane's from 1024 px, the Outline sheet's below it. */
async function focusToggle(page: Page, key: string, width: number): Promise<Locator> {
  await page.setViewportSize(viewportAt(width));
  await gotoIssue(page, conversationPath(key));
  if (width >= 1024) return focusBranchControl(contentsPane(page));
  await outlineControl(page).click();
  return focusBranchControl(outlineSheet(page));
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
      expect(toggle.height, `Focus branch at ${width} px is not the page's 28 px`).toBeCloseTo(
        28,
        0
      );
      // Wait for every view before measuring its clickable row.
      for (const item of await (await menuItems(page)).all()) {
        expect(
          (await box(item, `a view menu item at ${width}`)).height,
          `a view menu item at ${width} px is not the page's 32 px line`
        ).toBeCloseTo(32, 0);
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

// SLOW(>=2s): an issue and a question seeded, and each control read with touch on.
test("with touch the floor holds for a control outside the page's own height @phone", async ({
  browser,
}, testInfo) => {
  const seed = await seedFloor();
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
    // Focus branch is a control of the page, drawn 36 px tall by touch; the floor does not hold
    // it, and a 44 px hit area around it makes its target (c-heights reads that area).
    const focus = await box(await focusToggle(page, seed.key, width), "Focus branch");
    expect.soft(focus.height, `Focus branch is not 36 px tall at ${width} px`).toBeCloseTo(36, 0);
    expect
      .soft(focus.width, `Focus branch is under 44 px wide at ${width} px`)
      .toBeGreaterThanOrEqual(44);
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
    atLeast44(
      await box(await inboxLink(page, seed.askId, width), "the Inbox link"),
      "the Inbox link"
    );
  } finally {
    await context.close();
  }
});

/** The heights of the page's controls at 1280 px and above, which the design gives them whatever
 *  the width (dispatch://INFRA-6968's design, part 4): Focus branch, then the view row's seven
 *  toolbar toggles, in order, 28 px with a mouse and 36 px by touch, to a tenth of a pixel. */
const PAGE_HEIGHTS: Readonly<Record<"mouse" | "touch", readonly number[]>> = {
  mouse: [28, 28, 28, 28, 28, 28, 28, 28],
  touch: [36, 36, 36, 36, 36, 36, 36, 36],
};

// SLOW(>=2s): an issue seeded and read at two widths, with a mouse and with touch.
test("at 1280 px and above a page control is 28 px tall with a mouse and 36 px by touch", async ({
  browser,
}) => {
  const seed = await seedFloor();
  for (const hasTouch of [false, true]) {
    const pointer = hasTouch ? "touch" : "a mouse";
    const context = await asUser(browser, "alice", { hasTouch });
    try {
      const page = await context.newPage();
      for (const width of [1280, 1440] as const) {
        const read = [
          (await box(await focusToggle(page, seed.key, width), `Focus branch at ${width}`)).height,
        ];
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
            `Focus branch and the toolbar's toggles at ${width} px with ${pointer} are not the page's control height`
          )
          .toEqual(PAGE_HEIGHTS[hasTouch ? "touch" : "mouse"]);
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
const COARSE_PHONE_FLOOR = "(max-width: 767px) and (any-pointer: coarse)";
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
      ":is([data-issue-page], [data-issue-layer]) :is(button, a[href], input, select, textarea, label).dispatch-page-control",
    property: "min-height",
    condition: COARSE_FLOOR,
  },
  {
    selector:
      '[data-issue-page] [data-issue-header] :is(button, a, select, textarea):not([role="menu"] *):not([role="dialog"] *)',
    property: "min-height",
    condition: COARSE_FLOOR,
  },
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
    condition: COARSE_PHONE_FLOOR,
  },
  {
    selector:
      'html [data-issue-page] [data-issue-composer] button:not([role="menu"] *):not([role="dialog"] *):not([role="listbox"] *)',
    property: "display",
    condition: COARSE_FLOOR,
  },
  {
    selector: 'html [data-issue-page] [data-issue-composer] textarea:not([role="dialog"] *)',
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

/** The parts of a selector list, split at its top-level commas: a comma inside a `:is(...)`,
 *  `:not(...)` or an attribute selector does not split. */
function selectorParts(selector: string): readonly string[] {
  const parts: string[] = [];
  let depth = 0;
  let from = 0;
  for (let at = 0; at < selector.length; at += 1) {
    const char = selector[at];
    if (char === "(" || char === "[") depth += 1;
    else if (char === ")" || char === "]") depth -= 1;
    else if (char === "," && depth === 0) {
      parts.push(selector.slice(from, at));
      from = at + 1;
    }
  }
  parts.push(selector.slice(from));
  return parts;
}

/** Whether the built rule's selector list holds every part of the inventory's selector. The
 *  build's minifier joins two adjacent rules that declare the same values into one rule with a
 *  selector list (the header's `revert-layer` rule and the page's controls' rule are such a
 *  pair), so a rule is found by the parts of its list and not by its whole text. */
function holdsSelector(ruleSelector: string, selector: string): boolean {
  const held = new Set(selectorParts(ruleSelector));
  return selectorParts(selector).every((part) => held.has(part));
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
                holdsSelector(rule.selector, selector) && rule.declarations[property] !== undefined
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
      if (!media.includes(COARSE_FLOOR) && !media.includes(COARSE_PHONE_FLOOR)) continue;
      if (
        inventory.some(
          (rule) =>
            holdsSelector(selector, rule.selector) && declarations[rule.property] !== undefined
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
