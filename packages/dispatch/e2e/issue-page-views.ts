/*
 * How the rows of `e2e/issue-page-views.e2e.ts` open the new issue page on the views seed and
 * read it: the sizes and pointers the design's part 8 names, the context each row makes, the
 * controls the rows find by role and name, and the measures they take. The hooks these read
 * that the page does not draw yet are listed, with the design part that draws each, at the top
 * of the rows file ("What these rows read").
 *
 * It runs at this part's base on `main` and, carried by a patch, at part N's head, so it imports
 * only what both trees hold. What it needs of part N's inventory helpers (`e2e/page-inventory.ts`,
 * on N's branch alone) is copied into the inventory section at its end, as N's recorder
 * (`e2e/record-page-inventory.e2e.ts`) reads a page: Playwright's accessibility snapshot, its
 * landmarks and controls, each as a role and the name a screen reader announces.
 */

import {
  type Browser,
  type BrowserContext,
  errors,
  expect,
  type Locator,
  type Page,
  type Route,
} from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  CONTROL_LABELS,
  DECISIONS_WORDS,
  EMPTY_STATE_LINES,
  FILTER_SIGNAL_WORDS,
  NODE_STATE_WORDS,
  PLAN_WORDS,
  PRESET_NAMES,
  SPEC_WORDS,
  VERIFICATION_WORDS,
} from "../web/src/features/issue-page/page-words";
import { ROWS_PENDING, ROWS_PENDING_ATTRIBUTE } from "../web/src/features/issue-page/row-chunks";
import type { ActReading, ActTimeout } from "./acts-interval";
import {
  contentsPane,
  expectRowsDrawn,
  gotoIssue,
  issuePage,
  outlineSheet,
  presetChooser,
} from "./issue-page";
import { pickPreset } from "./issue-page-i";
import { withIssuePage } from "./issue-page-option";
import { VIEWS_READER, type ViewsSeed } from "./issue-page-views-seed";
import { settledState, settledValue } from "./settled";
import { type ApiRequests, expectLoadSettled, LOAD_QUIET_MS, watchApiRequests } from "./traffic";
import { asUser } from "./users";

// ---------------------------------------------------------------------------------------------
// Sizes and pointers.

/** One size of the design's part 8, with the pointer it is read with. */
export interface ViewSize {
  readonly height: number;
  readonly touch: boolean;
  readonly width: number;
}

/** A1's four sizes, by touch. */
export const TOUCH_SIZES: readonly ViewSize[] = [
  { height: 844, touch: true, width: 390 },
  { height: 1000, touch: true, width: 900 },
  { height: 768, touch: true, width: 1024 },
  { height: 800, touch: true, width: 1280 },
];

/** A2's three sizes, with a mouse. */
export const MOUSE_SIZES: readonly ViewSize[] = [
  { height: 768, touch: false, width: 1024 },
  { height: 900, touch: false, width: 1440 },
  { height: 2160, touch: false, width: 3840 },
];

/** Every size of A1 and A2. */
export const EVERY_SIZE: readonly ViewSize[] = [...TOUCH_SIZES, ...MOUSE_SIZES];

export const PHONE: ViewSize = { height: 844, touch: true, width: 390 };
export const DESKTOP: ViewSize = { height: 900, touch: false, width: 1440 };
export const LANDSCAPE_TABLET: ViewSize = { height: 768, touch: false, width: 1024 };

/** A size as a failure names it: `390×844 by touch`. */
export function sizeName(size: ViewSize): string {
  return `${size.width}×${size.height} ${size.touch ? "by touch" : "with a mouse"}`;
}

/** The views the design's part 5 draws, by the view row's token for each. */
export const VIEWS = ["conversation", "spec", "verification", "plan", "decisions"] as const;
export type View = (typeof VIEWS)[number];

// ---------------------------------------------------------------------------------------------
// The context every row makes.

/** The results read the seventh state is made in (the seed's head says why). */
const RESULTS_ROUTE = "**/api/v1/issues/*/results";

/**
 * A context of the reader's at `size`, with the new page turned on (`withIssuePage`), a touch
 * screen where the size is read by touch (`hasTouch`, `isMobile`), and the seed's seventh check
 * state: its results answer with no `pass_stands` for the seed's unreadable check, which is how
 * a page meets a server that does not send it. The row's first assertion is the pointer the
 * page sees, `(any-pointer: coarse)` true by touch and false with a mouse, so a size read with
 * the wrong pointer fails there and not at a height. The context is closed when `body` returns.
 */
export async function withViews(
  browser: Browser,
  seed: ViewsSeed,
  size: ViewSize,
  body: (page: Page, context: BrowserContext) => Promise<void>,
  reader: string = VIEWS_READER
): Promise<void> {
  const viewport = { height: size.height, width: size.width };
  const context = await asUser(
    browser,
    reader,
    size.touch ? { hasTouch: true, isMobile: true, viewport } : { viewport }
  );
  try {
    await withIssuePage(context, reader);
    const own = `/api/v1/issues/${seed.key}/results`;
    await context.route(RESULTS_ROUTE, async (route) => {
      if (new URL(route.request().url()).pathname !== own) {
        await route.fallback();
        return;
      }
      const answer = await route.fetch();
      // The results answer as the server sends it, of which this handler reads two fields.
      const read: { checks?: { block_id: string; pass_stands?: unknown }[] } = await answer.json();
      for (const check of read.checks ?? []) {
        if (check.block_id === seed.unreadable.block) delete check.pass_stands;
      }
      await route.fulfill({ json: read, response: answer });
    });
    const page = await context.newPage();
    expect(
      await page.evaluate(() => window.matchMedia("(any-pointer: coarse)").matches),
      `the page at ${sizeName(size)} reads (any-pointer: coarse) ${size.touch ? "false" : "true"}`
    ).toBe(size.touch);
    await body(page, context);
  } finally {
    try {
      // Closing the context disposes fetched responses; let their route handlers finish first.
      await context.unrouteAll({ behavior: "wait" });
    } finally {
      await context.close();
    }
  }
}

/** How long the seed's outline may take to draw every row, in ms, where a row waits for it
 *  (`expectRowsDrawn`). The seed's Conversation holds 2,244 rows, about twice INFRA-1196's, and
 *  the rows after the first screens come in chunks: in a builds Job of 4 CPUs at efb55fbf the last
 *  row was drawn 18.7 s after the navigation at 1440 px and 13.9 s at 390 px (Job e2e-rows-899mv),
 *  past the expect timeout of 15 s. A press of a view draws its rows in chunks again. This is the
 *  rows' wait, not a bound on the page's speed: A29 holds the load's end, and A30 its times
 *  against the base. */
export const SEED_ROWS_MS = 60_000;

/** Opens `view` of issue `key` (the seed's parent where none is named) and waits until the
 *  page's reads have gone quiet and the outline has drawn every row, so what the row reads next
 *  is the whole seed drawn. `search` is what follows the view's path: the address's query,
 *  `?state=unreadable` or `?comment=<id>`, or a group's fragment, `#part-yours`. */
export async function openView(
  page: Page,
  seed: ViewsSeed,
  view: View,
  options: { readonly key?: string; readonly search?: string } = {}
): Promise<void> {
  const traffic = watchApiRequests(page);
  await gotoIssue(
    page,
    `${presetPath(options.key ?? seed.key, view)}${options.search ?? ""}`,
    SEED_ROWS_MS
  );
  await expectLoadSettled(traffic);
  // The first frame's gate opens after the reads answer on the wire, in a commit that mounts the
  // view row's controls and the view's first rows together (`FirstFrameGate`). Waiting for a
  // control before `expectRowsDrawn` stops the wait from seeing zero pending marks while the gate
  // is still closed and no view body is mounted yet (A7 failed in `q51` when `decisionGaps` polled
  // across arriving chunks).
  await expect(
    viewRow(page).locator("a, button").first(),
    `${view}'s view row drew no control`
  ).toBeVisible({ timeout: SEED_ROWS_MS });
  // The outline's rows come after the reads, in chunks (`useRowChunks.ts`).
  await expectRowsDrawn(page, SEED_ROWS_MS);
}

/** Waits until the page's reads have gone quiet after an act, and the outline has drawn every
 *  row the act drew, within `SEED_ROWS_MS`, which is sized for the processor's own speed. A30
 *  (`takeActs`), whose processor is slowed four times, waits through `settleBeforeAct` instead,
 *  which reads the same two things and more, within its own bound. */
export async function settleAfter(page: Page, act: () => Promise<void>): Promise<void> {
  const traffic = watchApiRequests(page);
  await act();
  await expectLoadSettled(traffic);
  await expectRowsDrawn(page, SEED_ROWS_MS);
}

/** Presses the chord `keys` (letters) as a reader's keyboard does: every key's down and up is
 *  sent at once, before the page has taken the first, and the page hears them in order.
 *  `keyboard.press` sends a key only once the page has taken the one before, so a page busy for
 *  a second over the first key let the chord's 1000 ms (`features/shell/keymap.ts`) run out
 *  before the second was sent, where a reader's second key already waits in the browser's
 *  input queue. */
export async function pressChord(page: Page, keys: readonly string[]): Promise<void> {
  const cdp = await page.context().newCDPSession(page);
  try {
    await Promise.all(
      keys.flatMap((key) => {
        const press = {
          code: `Key${key.toUpperCase()}`,
          key,
          windowsVirtualKeyCode: key.toUpperCase().charCodeAt(0),
        };
        return [
          cdp.send("Input.dispatchKeyEvent", {
            ...press,
            text: key,
            type: "keyDown",
            unmodifiedText: key,
          }),
          cdp.send("Input.dispatchKeyEvent", { ...press, type: "keyUp" }),
        ];
      })
    );
  } finally {
    await cdp.detach();
  }
}

/** Scrolls the document so `top` of it stands at the top of the screen (or as far as it
 *  scrolls), as a reader's scroll does, and waits until it has stood there for two frames, for
 *  what sticks to follow. A scroll the page was still to make lands after a single `scrollTo`: a
 *  row's turn of the wheel just before, while the page draws its rows in chunks, left B1's page
 *  at 1 px where it was put at 0 (at 94d65d1a), so the place is set again until it holds. */
export async function scrollDocumentTo(page: Page, top: number): Promise<void> {
  await page.evaluate(async (y) => {
    const frame = async () => {
      const drawn = Promise.withResolvers<void>();
      requestAnimationFrame(() => drawn.resolve());
      await drawn.promise;
    };
    const wanted = () =>
      Math.max(0, Math.min(y, document.documentElement.scrollHeight - window.innerHeight));
    for (let attempt = 0; attempt < 20; attempt += 1) {
      window.scrollTo(0, y);
      await frame();
      await frame();
      if (Math.abs(window.scrollY - wanted()) < 1) return;
    }
    throw new Error(`the document never stood at ${y} px: it stands at ${window.scrollY} px`);
  }, top);
}

/** A reader's turn of the wheel, 1 px down, over the column, once the page has scrolled by it: a
 *  reader who scrolls the page turns the wheel over its column, where at 1440 px a pointer left
 *  over the Contents pane turns the pane's own scroll (B2), and `mouse.wheel` returns before the
 *  scroll it makes lands, which a page drawing its rows in chunks makes later, and a place set
 *  before it lands is moved by it. */
export async function turnWheel(page: Page): Promise<void> {
  // The column stands once the view has opened (`openView`) and does not move sideways, so one read of its box is where the pointer goes.
  const column = await page.getByTestId("issue-column").boundingBox();
  const height = page.viewportSize()?.height ?? 0;
  if (column !== null) await page.mouse.move(column.x + column.width / 2, height / 2);
  const before = await page.evaluate(() => window.scrollY);
  await page.mouse.wheel(0, 1);
  await expect
    .poll(() => page.evaluate(() => window.scrollY), {
      message: "the turn of the wheel never scrolled the page",
    })
    .not.toBe(before);
}

/** The document's height less the screen's: how far down it scrolls. */
export function scrollRoom(page: Page): Promise<number> {
  return settledValue("how far the document scrolls", () =>
    page.evaluate(() => document.documentElement.scrollHeight - window.innerHeight)
  );
}

/** Scrolls the document so row `id` stands just under what sticks at the top of the screen. The
 *  view row sticks only once the page has scrolled past its place: below 761 px the header above
 *  it scrolls away (design part 3), so at the page's top the row's lower edge stands under the
 *  header, where it will not stay. The band is read again after the first scroll, where it has
 *  stuck, and the row is placed under it there. */
export async function scrollRowToTop(page: Page, id: string): Promise<void> {
  await expect(rowOf(page, id), `the page draws no row of ${id}`).toHaveCount(1);
  await page.evaluate(
    async ({ id, sticky }) => {
      const row = document.querySelector(`[data-node-row][data-node-id="${CSS.escape(id)}"]`);
      if (row === null) return;
      for (const _pass of ["to the band as it stands", "to the band where it stuck"]) {
        const band = [...document.querySelectorAll(sticky)].reduce(
          (bottom, element) => Math.max(bottom, element.getBoundingClientRect().bottom),
          0
        );
        window.scrollBy(0, row.getBoundingClientRect().top - band);
        for (let frame = 0; frame < 2; frame += 1) {
          const drawn = Promise.withResolvers<void>();
          requestAnimationFrame(() => drawn.resolve());
          await drawn.promise;
        }
      }
    },
    { id, sticky: "[data-filter-row]" }
  );
}

// ---------------------------------------------------------------------------------------------
// What the rows find by role and name, and the hooks they read.

/** The view row, at the top of the screen at every width. */
export function viewRow(page: Page): Locator {
  return page.locator("[data-issue-page] [data-filter-row]");
}

/** The Outline control: a button named "Outline", the view row's first control (part 3.1). */
export function outlineControl(page: Page): Locator {
  return viewRow(page).getByRole("button", { exact: true, name: CONTROL_LABELS.outline });
}

/** The view row's one Filter control (part 5): "Filter", "Filter · Failed", or in its icon form
 *  "Filter: Could not read". */
export function filterControl(page: Page): Locator {
  return viewRow(page).getByRole("button", { name: /^Filter(?: · .+|: .+)?$/ });
}

/** Every Filter control the page draws, the view row's and any other. */
export function everyFilterControl(page: Page): Locator {
  return issuePage(page)
    .getByRole("button", { name: /^Filter(?: · .+|: .+)?$/ })
    .or(issuePage(page).getByRole("searchbox", { exact: true, name: "Filter" }));
}

/** The Filter control's menu: a dialog named "Filter" (part 5). */
export function filterMenu(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: CONTROL_LABELS.filter });
}

/** The menu's words box, today's `?q=` filter (b.1 #8). */
export function wordsBox(page: Page): Locator {
  return filterMenu(page).getByRole("searchbox", { exact: true, name: CONTROL_LABELS.filter });
}

/** One state of the Filter menu, a radio named by the state's word and then its count. */
export function stateChoice(page: Page, word: string): Locator {
  return filterMenu(page).getByRole("radio", { name: new RegExp(`^${escaped(word)}(?: |$)`) });
}

/** A section's heading line in the pane or the sheet, which folds and opens it (part 3.2). */
export function sectionHeading(scope: Locator, name: string): Locator {
  return scope.getByRole("button", { exact: true, name });
}

/** The words of the section headings the design names (part 3.2): In short, the index of each
 *  view that has one, and Contents. */
export const SECTIONS = {
  contents: CONTROL_LABELS.contents,
  in_short: CONTROL_LABELS.in_short,
  index: { decisions: "Parts", spec: "Statements", verification: "Checks" },
} as const;

/** Hide, in the pane's head (part 3). */
export function hideControl(page: Page): Locator {
  return contentsPane(page).getByRole("button", { exact: true, name: "Hide" });
}

/** The three sentences and two rows of root R8, wherever the page shows them: the In short of a
 *  pane hidden under a view that draws none (`contents-frame.tsx`) is none. */
export function inShort(page: Page): Locator {
  return page.getByTestId("issue-three-things").filter({ visible: true });
}

/** The row of node `id`, in the outline or a view: one attribute selector, which the browser
 *  answers at once on a page of thousands of rows, where a filter over every row (`nodeRow` of
 *  `issue-page-g.ts`) is read too slowly for `settledValue`'s two reads a poll apart to agree. */
export function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-issue-page] [data-node-row][data-node-id="${cssValue(id)}"]`);
}

/** The Contents entry of node `id`, and the index entry of group `id`. */
export function contentsEntry(scope: Locator, id: string): Locator {
  return scope.locator(`[data-contents-entry="${cssValue(id)}"]`);
}

export function indexEntry(scope: Locator, id: string): Locator {
  return scope.locator(`[data-index-entry="${cssValue(id)}"]`);
}

/** The heading line of group `id` (part 5), and the group itself. */
export function headingLine(page: Page, id: string): Locator {
  return page.locator(`[data-issue-page] [data-heading-line="${cssValue(id)}"]`);
}

export function group(page: Page, id: string): Locator {
  return page.locator(`[data-issue-page] [data-group="${cssValue(id)}"]`);
}

/** Each view's header (part 5). */
export function viewHeader(page: Page): Locator {
  return page.locator("[data-issue-page] [data-view-header]");
}

/** The group id of the checks that serve no statement (part 5.3). */
export const NO_STATEMENT_GROUP = "no-statement";

/** `value` as a CSS attribute value inside double quotes. */
function cssValue(value: string): string {
  return value.replaceAll("\\", "\\\\").replaceAll('"', '\\"');
}

/** `words` as a regular expression matching them literally. */
function escaped(words: string): string {
  return words.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** The words the design's states are named by in the Filter menu (parts 5.2, 5.3). */
export const STATE_WORDS = {
  spec: [
    VERIFICATION_WORDS.states.met,
    VERIFICATION_WORDS.states.not_met,
    VERIFICATION_WORDS.states.unknown,
    "No check",
  ],
  verification: [
    ...Object.values(NODE_STATE_WORDS.check),
    VERIFICATION_WORDS.states.met,
    VERIFICATION_WORDS.states.not_met,
    VERIFICATION_WORDS.states.unknown,
  ],
} as const;

// ---------------------------------------------------------------------------------------------
// Measures.

/** The parts of the page a row of A1 and A2 reads the controls of: the views' own page, less
 *  the header and Details, and every menu and dialog these open, which the page draws over it. */
const CONTROL_REGIONS = [
  "[data-issue-page]",
  '[role="menu"]',
  '[role="dialog"]',
  '[role="listbox"]',
] as const;

/** A line of a list that is its own target (part 4's fourth row): a Contents or index entry, a
 *  menu item, a view of the view menu, a state of the Filter menu, a row of Plan's chart, and the
 *  two rows of In short, "How it gets done" and "What you will be shown", each one line of its
 *  list whose whole line is its target (`[data-brief-row]`). A view of the view menu and a state
 *  of the Filter menu are the shared display menu's choice (`DisplayMenu.tsx`'s `Choice`): a
 *  `label` whose whole line holds its native radio, so the line is the label, and the radio,
 *  16 px, only its mark. */
const LIST_LINES =
  '[data-contents-entry], [data-index-entry], [role="menuitem"], ' +
  '[role="menuitemcheckbox"], [role="option"], [role="dialog"] [role="radio"], ' +
  '[role="dialog"] label:has(input[type="radio"]), ' +
  "[data-plan-chart] [data-node-row], [data-brief-row]";

/** A text box (part 4's third row): the Filter menu's words box, a search in a menu. A1 and A2
 *  read no height of it, which part 4 gives apart from the first row's; a layer that holds it
 *  alone, as Conversation's Filter menu does with no state to offer, still stands. */
const TEXT_BOXES = 'input[type="search"], input[type="text"], textarea';

/** The links that stand on their own in a line of links (part 4's last row, the architect's
 *  correction, dispatch://INFRA-6968/comment/84a3a316-c313-404d-8243-8320fdf38494), each a target
 *  of R2k by touch: a 44 px hit area that no other target overlaps. By the group each belongs to,
 *  which A1 names where one is missing from a state it must stand in:
 *  - `chip`: a chip of a row's trail, which holds a row's other parents ("Also under"), the
 *    chips naming what it needs or serves, and a step's line under Plan's Steps;
 *  - `parent`: the statement a step's line under Plan's Steps names;
 *  - `count`: each count of Decisions' header ("1 open question · 52 yours");
 *  - `serves`: each statement an opened chart row serves;
 *  - `also-serves`: each statement number of a check's "Also serves".
 *  Each is a link in a line of links and none is in a sentence. */
export const STANDALONE_LINKS = {
  "also-serves": "[data-check-also-serves] a",
  chip: "[data-node-chip] a",
  count: "[data-view-header] a[data-decisions-header-part]",
  parent: "[data-node-trail-line] [data-node-parent-line] a",
  serves: "[data-plan-opened] [data-plan-serve] a",
} as const;

/** One group of `STANDALONE_LINKS`. */
export type StandaloneLink = keyof typeof STANDALONE_LINKS;

/** Part 4's first row, found by role: a button, a toggle and a menu's control, and the Outline
 *  control, Hide, Close and a section's heading, which are buttons; and the links that stand on
 *  their own (`STANDALONE_LINKS`), which part 4 gives a hit area as it gives a control. A chip
 *  that is no link, an address as its author wrote it, is no control. */
const FIRST_ROW_CONTROLS =
  'button, [role="button"], [role="switch"], [role="checkbox"], [role="combobox"], ' +
  `[role="tab"], ${Object.values(STANDALONE_LINKS).join(", ")}`;

/** What is no part of the views: the header, which INFRA-6758 draws, and Details. */
const OUTSIDE_THE_VIEWS =
  '[data-issue-header], [data-testid="desktop-margin-shell"], [data-details]';

/** What holds a link inside a sentence, which part 4's last row leaves as today: the words of a
 *  node's own text (`.dispatch-markdown`, which a row's words, an answer and a decision's line
 *  draw their markdown in), an answer's own text, and the "whole answer ›" and "whole decision ›"
 *  link of a decision's line. WCAG 2.2's 2.5.5 and 2.5.8 do not count a link inside a sentence,
 *  and the architect's correction keeps R2k's 44 px for every other link, which stands on its own
 *  in a line of links (`STANDALONE_LINKS`): a row's other parents are one, "Also under 7, 8, 9,
 *  21", and no longer a sentence. A chip in a row's trail is outside the words' markdown. */
const IN_A_SENTENCE = ".dispatch-markdown, [data-answer-text], [data-spec-whole]";

/** The other targets of a row that a link's words are read against besides the controls and
 *  links A1 and A2 read: the row's kind tag, "plan task" on a step's row, which design part 8's
 *  A22 counts among the targets of the row. */
const KIND_TAG = "[data-node-tag]";

/** The words of a link that stands on its own (`STANDALONE_LINKS`), as A1, A2 and A22 read them:
 *  the design's part 8 bounds such a link's box by its words' own line boxes and holds each of
 *  those clear of the other targets of its row (the architect's ruling,
 *  dispatch://INFRA-6968/comment/4b97977e-6529-4a50-8335-5d8a40758dee). */
export interface LinkWords {
  /** Its words, their white space collapsed, whole. */
  readonly text: string;
  /** How many lines its words take: one for each top of their line boxes (`getClientRects` of
   *  its text) more than 4 px under the one before. */
  readonly lines: number;
  /** The height of its words' own line boxes, from the first line's top to the last line's foot,
   *  each the box `getClientRects` gives its text grown by half of what the text's line-height is
   *  taller: the line it stands in, 20 px for 12 px words in a line of `leading-5`, whose letters
   *  stand 2.7 px inside it. */
  readonly height: number;
  /** The other targets of its row that its line boxes are read against, each named as a failure
   *  names it: every control and link A1 and A2 read (`isRead` in `controlTargets`) in its row
   *  (`[data-node-row]`), or, where it stands in no row, in its view's header or its own line of
   *  links; and that row's kind tag (`KIND_TAG`). */
  readonly targets: readonly string[];
  /** Each line box of its words (`getClientRects` of its text, the box its letters are drawn in)
   *  that overlaps the drawn box (`getBoundingClientRect`) of one of `targets` by more than 1 px
   *  each way: its words run under another target there. */
  readonly overlaps: readonly string[];
  /** Whether a line clamp (`-webkit-line-clamp`) holds the link or an element between its text
   *  and it. */
  readonly clamped: boolean;
  /** Each line box of its words at whose middle `elementFromPoint` answers no node of the link:
   *  a line cut away by a box that hides its overflow, or drawn over. */
  readonly hidden: readonly string[];
}

/** One control of part 4's first row, as A1 and A2 read it. */
export interface ControlTarget {
  /** The control as a failure names it: its role, its name and the part of the page it is in. */
  readonly control: string;
  /** Its drawn box's height, by `getBoundingClientRect`. */
  readonly height: number;
  /** The group of `STANDALONE_LINKS` it belongs to where it is a link that stands on its own;
   *  undefined for a control of part 4's first row by role. */
  readonly link: StandaloneLink | undefined;
  /** Its words where it is a link that stands on its own (`LinkWords`); undefined for a control
   *  of part 4's first row by role. */
  readonly words: LinkWords | undefined;
  /** Whether it stands in the box at the foot of Conversation (`[data-issue-composer]`): its
   *  Send and its kind chips, which A1 and A2 find by that and by their words. */
  readonly composer: boolean;
  /** Each corner of the 44 px square centred on it, 1 px inside, at which `elementFromPoint`
   *  answered neither the control nor a node inside it, with what it answered there. */
  readonly missed: readonly string[];
}

/**
 * Every control of part 4's first row the page draws now, in the parts `regions` names - the
 * views' page and every layer drawn over it (`CONTROL_REGIONS`), or, while a layer is open, that
 * layer alone, since it covers the page's controls under it, which the state without it reads -
 * each brought to the middle of the screen and measured there: its drawn box, and
 * `elementFromPoint` at the four corners of the 44 px square centred on it, 1 px inside. Where
 * bringing it there scrolled the page, the corners are read two frames later, once what sticks
 * has followed the scroll: a view's heading line, which hangs under the view row, is drawn for
 * the place the page stood at until a frame after a scroll reads the new one, so read at once it
 * stood over a control that the scroll brought to the page's top (In short above Verification's
 * first group, the page scrolled down to a check's facts). A line of a list, and a control inside
 * one, is read by `listLines` instead, and a link inside a sentence is read by neither
 * (`IN_A_SENTENCE`). A link that stands on its own in a line of links is read as a control is,
 * by the corners of its 44 px square (`STANDALONE_LINKS`), and its words are read where it
 * stands, against the other targets of its row (`LinkWords`).
 */
export function controlTargets(
  page: Page,
  regions: readonly string[] = CONTROL_REGIONS
): Promise<ControlTarget[]> {
  return page.evaluate(
    async ({ controls, groups, lists, outside, regions, sentence, tag }) => {
      const seen = new Set<Element>();
      const found: {
        composer: boolean;
        control: string;
        height: number;
        link: StandaloneLink | undefined;
        missed: string[];
        words: LinkWords | undefined;
      }[] = [];
      const words = (element: Element) =>
        (element.getAttribute("aria-label") ?? element.textContent ?? "")
          .replace(/\s+/g, " ")
          .trim()
          .slice(0, 60);
      const standsAlone = (element: Element) =>
        groups.some(([, selector]) => element.matches(selector));
      // What A1 and A2 read as a control: outside the header and Details, and outside a line of a
      // list (`listLines` reads that) unless it is a link that stands on its own, which is a
      // target in its own right wherever it stands - in a chart row opened in place, which is a
      // line of a list, the statements it serves are links of their own (part 4's last row), and
      // not the line's second target - and outside a sentence.
      const isRead = (element: HTMLElement) =>
        element.closest(outside) === null &&
        (standsAlone(element) || element.closest(lists) === null) &&
        element.closest(sentence) === null &&
        element.checkVisibility({ visibilityProperty: true });
      const targetName = (element: Element) =>
        element.matches(tag)
          ? `kind tag "${words(element)}"`
          : `${element.getAttribute("role") ?? element.tagName.toLowerCase()} "${words(element)}"`;
      const round = (value: number) => Math.round(value * 10) / 10;
      // A link's words where it stands now (`LinkWords`), read in the frame its box is read in.
      const linkWords = (link: HTMLElement): LinkWords => {
        const boxes: DOMRect[] = [];
        let top = Number.POSITIVE_INFINITY;
        let bottom = Number.NEGATIVE_INFINITY;
        let clamped = false;
        const walker = document.createTreeWalker(link, NodeFilter.SHOW_TEXT);
        for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
          const parent = text.parentElement;
          if ((text.textContent ?? "").trim() === "" || parent === null) continue;
          if (!parent.checkVisibility({ visibilityProperty: true })) continue;
          for (let at: Element | null = parent; at !== null; at = at.parentElement) {
            if (getComputedStyle(at).getPropertyValue("-webkit-line-clamp") !== "none") {
              clamped = true;
            }
            if (at === link) break;
          }
          const range = document.createRange();
          range.selectNodeContents(text);
          const lineHeight = Number.parseFloat(getComputedStyle(parent).lineHeight);
          for (const rect of range.getClientRects()) {
            if (rect.width <= 2 || rect.height <= 2) continue;
            boxes.push(rect);
            const leading = Number.isNaN(lineHeight)
              ? 0
              : Math.max(0, (lineHeight - rect.height) / 2);
            top = Math.min(top, rect.top - leading);
            bottom = Math.max(bottom, rect.bottom + leading);
          }
        }
        let lines = 0;
        let lineTop = Number.NEGATIVE_INFINITY;
        for (const boxTop of boxes.map((rect) => rect.top).sort((a, b) => a - b)) {
          if (boxTop - lineTop > 4) {
            lines += 1;
            lineTop = boxTop;
          }
        }
        // The other targets of its row: in its row, or where it stands in no row, in its view's
        // header (Decisions' counts) or else its own line of links.
        const row = link.closest("[data-node-row]");
        const line = row ?? link.closest("[data-view-header]") ?? link.parentElement;
        const others = [
          ...(line?.querySelectorAll<HTMLElement>(`${controls}, ${tag}`) ?? []),
        ].filter(
          (other) =>
            other !== link &&
            !other.contains(link) &&
            !link.contains(other) &&
            other.closest("[data-node-row]") === row &&
            (other.matches(tag)
              ? other.checkVisibility({ visibilityProperty: true })
              : isRead(other))
        );
        const overlaps: string[] = [];
        for (const other of others) {
          const box = other.getBoundingClientRect();
          if (box.width === 0 || box.height === 0) continue;
          for (const [at, rect] of boxes.entries()) {
            const wide = Math.min(rect.right, box.right) - Math.max(rect.left, box.left);
            const tall = Math.min(rect.bottom, box.bottom) - Math.max(rect.top, box.top);
            if (wide > 1 && tall > 1) {
              overlaps.push(
                `its words' line box ${at + 1} of ${boxes.length} runs under ${targetName(other)} by ${round(wide)} by ${round(tall)} px`
              );
            }
          }
        }
        const hidden = boxes.flatMap((rect, at) => {
          const hit = document.elementFromPoint(
            rect.left + rect.width / 2,
            rect.top + rect.height / 2
          );
          if (hit !== null && link.contains(hit)) return [];
          return [
            `line box ${at + 1} of ${boxes.length} (${hit === null ? "nothing" : targetName(hit)})`,
          ];
        });
        return {
          clamped,
          height: boxes.length === 0 ? 0 : round(bottom - top),
          hidden,
          lines,
          overlaps,
          targets: others.map(targetName),
          text: (link.textContent ?? "").replace(/\s+/g, " ").trim(),
        };
      };
      for (const region of regions) {
        for (const scope of document.querySelectorAll(region)) {
          for (const control of scope.querySelectorAll<HTMLElement>(controls)) {
            if (seen.has(control)) continue;
            seen.add(control);
            if (!isRead(control)) continue;
            const before = window.scrollY;
            control.scrollIntoView({ block: "center", inline: "center" });
            if (window.scrollY !== before) {
              for (let frame = 0; frame < 2; frame += 1) {
                const drawn = Promise.withResolvers<void>();
                requestAnimationFrame(() => drawn.resolve());
                await drawn.promise;
              }
            }
            // The heading line's press while the next group's first line pushes the line up under
            // the view row (part 5, `headingAt`): the line is leaving the screen, its box moved
            // up by a transform and its top clipped by the row it hangs from, so the top of its
            // 44 px square stands over the row and no hit area of the press is the page's to give
            // there. Read at rest, with no push, it is a control like any other. The push is read
            // here, after the scroll, and not before it: the line reads the heads' places in the
            // frame after a scroll and draws its push in a render after that, so the scroll this
            // read made can start a push the line did not have before it. At 1280×800 by touch a
            // push read before the scroll let A1 read the press 3 px under the view row (Job
            // e2e-rows-6dvtc at cbe49f5b).
            const line = control.closest<HTMLElement>("[data-heading-line]");
            if (line !== null) {
              for (let frame = 0; frame < 2; frame += 1) {
                const drawn = Promise.withResolvers<void>();
                requestAnimationFrame(() => drawn.resolve());
                await drawn.promise;
              }
              if (!line.isConnected || line.style.transform !== "") continue;
            }
            const box = control.getBoundingClientRect();
            if (box.width === 0 || box.height === 0) continue;
            const x = box.left + box.width / 2;
            const y = box.top + box.height / 2;
            const corners: [string, number, number][] = [
              ["top left", x - 21, y - 21],
              ["top right", x + 21, y - 21],
              ["bottom left", x - 21, y + 21],
              ["bottom right", x + 21, y + 21],
            ];
            const missed = corners.flatMap(([corner, cx, cy]) => {
              const hit = document.elementFromPoint(cx, cy);
              if (hit !== null && (hit === control || control.contains(hit))) return [];
              if (hit === null) return [`${corner} (nothing)`];
              const row = hit.closest<HTMLElement>("[data-node-row], [data-thread-row]");
              const name = (hit.getAttribute("aria-label") ?? hit.textContent ?? "")
                .replace(/\s+/g, " ")
                .trim()
                .slice(0, 40);
              return [
                `${corner} (${hit.tagName.toLowerCase()} "${name}" in ${row?.dataset.nodeId ?? row?.dataset.threadRow ?? "no row"}, ${Math.round(cy - box.top)} px from the control's top)`,
              ];
            });
            const role = control.getAttribute("role") ?? control.tagName.toLowerCase();
            found.push({
              composer: control.closest("[data-issue-composer]") !== null,
              control: `${role} "${words(control)}" in ${region}`,
              height: round(box.height),
              link: groups.find(([, selector]) => control.matches(selector))?.[0] as
                | StandaloneLink
                | undefined,
              missed,
              words: standsAlone(control) ? linkWords(control) : undefined,
            });
          }
        }
      }
      return found;
    },
    {
      controls: FIRST_ROW_CONTROLS,
      groups: Object.entries(STANDALONE_LINKS),
      lists: LIST_LINES,
      outside: OUTSIDE_THE_VIEWS,
      regions: [...regions],
      sentence: IN_A_SENTENCE,
      tag: KIND_TAG,
    }
  );
}

/**
 * What part 4 refuses of one control as A1 and A2 read it (`controlTargets`), where `bound` is
 * the page's control height, 36 px by touch and 28 px with a mouse: a control of part 4's first
 * row drawn taller than `bound`; a link that stands on its own drawn taller than the larger of
 * `bound` and its words' own line boxes (`LinkWords.height`, within 1 px), since it adds no height
 * beyond its words; and each line box of such a link's words that runs under another target of
 * its row (`LinkWords.overlaps`), which reaches a wrapped link's last line where the corners of
 * its 44 px square do not (design part 8, rows A1 and A2; the architect's ruling,
 * dispatch://INFRA-6968/comment/4b97977e-6529-4a50-8335-5d8a40758dee, and its ruling on A2).
 */
export function heightFailures(target: ControlTarget, bound: number): string[] {
  const { control, height, words } = target;
  if (words === undefined) return height > bound ? [`${control} is ${height} px tall`] : [];
  return [
    ...(height > Math.max(bound, words.height + 1)
      ? [
          `${control} is ${height} px tall, taller than ${bound} px and than its words' line boxes, ${words.height} px`,
        ]
      : []),
    ...words.overlaps.map((overlap) => `${control}: ${overlap}`),
  ];
}

/** One line of a list that is its own target, by its drawn height. */
export interface ListLine {
  readonly height: number;
  readonly line: string;
}

/** Every line of a list the page draws now (`LIST_LINES`), each brought on screen and measured:
 *  inside `scope`, the whole document, or the layer open over the page, which covers the rest. */
export function listLines(page: Page, scope = "body"): Promise<ListLine[]> {
  return page.evaluate(
    ({ lists, outside, scope }) =>
      [...document.querySelectorAll(scope)]
        .flatMap((root) => [...root.querySelectorAll<HTMLElement>(lists)])
        .filter(
          (line) =>
            line.closest(outside) === null && line.checkVisibility({ visibilityProperty: true })
        )
        .map((line) => {
          line.scrollIntoView({ block: "center" });
          const box = line.getBoundingClientRect();
          const words = (line.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 60);
          return { height: Math.round(box.height * 10) / 10, line: `"${words}"` };
        }),
    { lists: LIST_LINES, outside: OUTSIDE_THE_VIEWS, scope }
  );
}

/** How many text boxes (`TEXT_BOXES`) `scope` draws now, the layer open over the page among
 *  them: the words box a Filter menu holds even where it offers no state. */
export function textBoxCount(page: Page, scope: string): Promise<number> {
  return page.evaluate(
    ({ boxes, scope }) =>
      [...document.querySelectorAll(scope)]
        .flatMap((root) => [...root.querySelectorAll<HTMLElement>(boxes)])
        .filter((box) => box.checkVisibility({ visibilityProperty: true })).length,
    { boxes: TEXT_BOXES, scope }
  );
}

/** What one scroller of the pane or the sheet is, for A3: every element of `scope`, `scope`
 *  itself included, that scrolls on its own, and whether it holds the head's control
 *  (`headName`, Close or Hide). */
export function scrollersOf(
  scope: Locator,
  headName: string
): Promise<{ readonly holdsHead: boolean; readonly scroller: string }[]> {
  return settledValue("the scrollers of the pane or the sheet", () =>
    scope.evaluate((root, head) => {
      const all = [root, ...root.querySelectorAll<HTMLElement>("*")];
      return all
        .filter((element) => {
          const overflow = getComputedStyle(element).overflowY;
          return (
            (overflow === "auto" || overflow === "scroll") &&
            element.scrollHeight > element.clientHeight + 1
          );
        })
        .map((element) => ({
          holdsHead: [...element.querySelectorAll("button")].some(
            (button) =>
              (button.getAttribute("aria-label") ?? button.textContent ?? "").trim() === head
          ),
          scroller: `${element.tagName.toLowerCase()}${element.getAttribute("data-testid") === null ? "" : `[data-testid="${element.getAttribute("data-testid")}"]`} of ${element.scrollHeight} px in ${element.clientHeight} px`,
        }));
    }, headName)
  );
}

/** The entries of `scope` a reader sees whole now: a Contents entry or an index entry whose top,
 *  middle and bottom `elementFromPoint` answers inside it, so nothing stuck over it and no edge
 *  of a scroller cuts it; and the one line the current mark stands on, the reader's place: a
 *  Contents entry's `aria-selected`, or under a view with an index its line's `aria-current`
 *  (the architect's ruling 1). */
export interface ShownEntries {
  readonly current: string | null;
  readonly shown: readonly string[];
}

export function shownEntries(scope: Locator): Promise<ShownEntries> {
  return settledValue("the entries the pane or the sheet shows", () =>
    scope.evaluate((root) => {
      const entries = [
        ...root.querySelectorAll<HTMLElement>("[data-contents-entry], [data-index-entry]"),
      ];
      const idOf = (entry: Element) =>
        entry.getAttribute("data-contents-entry") ?? entry.getAttribute("data-index-entry") ?? "";
      const whole = (entry: HTMLElement) => {
        const box = entry.getBoundingClientRect();
        if (box.height === 0 || box.top < 0 || box.bottom > window.innerHeight) return false;
        const x = box.left + Math.min(box.width / 2, 24);
        return [box.top + 1, box.top + box.height / 2, box.bottom - 1].every((y) => {
          const hit = document.elementFromPoint(x, y);
          return hit !== null && entry.contains(hit);
        });
      };
      const current = entries.filter(
        (entry) =>
          entry.getAttribute("aria-selected") === "true" ||
          (entry.hasAttribute("aria-current") && entry.getAttribute("aria-current") !== "false")
      );
      return {
        // Every line that carries the mark, which is one: a second would read as two ids.
        current: current.length === 0 ? null : current.map(idOf).join(" "),
        shown: entries.filter(whole).map(idOf),
      };
    })
  );
}

/** One entry of the pane or the sheet as A3 reads its one line (the architect's ruling 4): how
 *  many lines its text's box takes, the words it draws, and, where it draws its first line cut,
 *  the whole first line its accessible name holds (`null` where it draws it whole). */
export interface EntryLine {
  readonly drawn: string;
  readonly id: string;
  readonly lines: number;
  readonly named: string | null;
}

export function entryLines(scope: Locator): Promise<readonly EntryLine[]> {
  return settledValue("each entry's one line", () =>
    scope.evaluate((root) =>
      [...root.querySelectorAll<HTMLElement>("[data-contents-entry], [data-index-entry]")]
        .filter((entry) => entry.checkVisibility())
        .map((entry) => {
          const line = entry.querySelector<HTMLElement>("[data-contents-line]");
          const height = Number.parseFloat(line === null ? "0" : getComputedStyle(line).lineHeight);
          const box = line?.getBoundingClientRect().height ?? 0;
          // Where the line is drawn cut, the whole first line stands just before it, for the
          // entry's accessible name alone (`IssueContents.tsx`'s `EntryWords`).
          const before = line?.previousElementSibling;
          const named =
            line?.getAttribute("aria-hidden") === "true" && before?.classList.contains("sr-only")
              ? (before.textContent ?? "")
              : null;
          return {
            drawn: (line?.textContent ?? "").replace(/\s+/g, " ").trim(),
            id:
              entry.getAttribute("data-contents-entry") ??
              entry.getAttribute("data-index-entry") ??
              "",
            lines: height > 0 ? Math.round(box / height) : 0,
            named: named === null ? null : named.replace(/\s+/g, " ").trim(),
          };
        })
    )
  );
}

/** One line that says a state (the architect's rulings 2 and 3, design part 5), as A27 reads it:
 *  whether its number, its parts and its first line stand in that order, left to right; its
 *  first line's left edge, the room from there to the line's right end that its number and its
 *  parts leave it, the line's room inside its padding, its whole width, and whether its first
 *  line is drawn cut; the parts it
 *  draws and every part it holds, in order; whether it draws an ellipsis after its parts; and its
 *  whole text, which its accessible name is read from. */
export interface StatedLineReading {
  readonly all: readonly string[];
  readonly cut: boolean;
  readonly drawn: readonly string[];
  readonly id: string;
  readonly inOrder: boolean;
  readonly more: boolean;
  readonly room: number;
  readonly text: string;
  /** The line's whole width, its padding included: its first line keeps a third of it. */
  readonly width: number;
  readonly wordsLeft: number;
  readonly wordsRoom: number;
}

/** Every line `selector` finds in `scope` that says a state: an index line of Spec or
 *  Verification (`[data-index-entry]`, its parts `[data-index-part]`), or a Verification group's
 *  heading (`[data-heading-line]`, its counts `[data-count-part]`), whose first line is
 *  `[data-contents-line]` or `[data-heading-words]` and whose ellipsis after its parts is
 *  `[data-more-parts]`. A statement's line is one by its number, whatever it holds: a statement
 *  no check of the issue serves has no count to say, and its line is its number and its first
 *  line. A line with no number - the checks that serve no statement, a Decisions part - is no
 *  line that says a state. */
export function statedLineReadings(
  scope: Locator,
  selector: string
): Promise<readonly StatedLineReading[]> {
  return settledValue("the lines that say a state", () =>
    scope.evaluate((root, lines) => {
      const words = (element: Element | null | undefined) =>
        (element?.textContent ?? "").replace(/\s+/g, " ").replace(/^·\s*/u, "").trim();
      return [...root.querySelectorAll<HTMLElement>(lines)]
        .filter((line) => line.checkVisibility() && line.querySelector(".font-semibold") !== null)
        .map((line) => {
          const lead = line.querySelector<HTMLElement>(".font-semibold");
          const first = line.querySelector<HTMLElement>(
            "[data-contents-line], [data-heading-words]"
          );
          const parts = [
            ...line.querySelectorAll<HTMLElement>("[data-index-part], [data-count-part]"),
          ];
          const drawn = parts.filter((part) => !part.classList.contains("sr-only"));
          const box = first?.getBoundingClientRect();
          const leadBox = lead?.getBoundingClientRect();
          const partBoxes = drawn.map((part) => part.getBoundingClientRect());
          const style = getComputedStyle(line);
          const edges = line.getBoundingClientRect();
          const right = edges.right - Number.parseFloat(style.paddingRight);
          const inOrder =
            box !== undefined &&
            (leadBox === undefined || leadBox.right <= (partBoxes[0]?.left ?? box.left) + 1) &&
            partBoxes.every((part) => part.right <= box.left + 1);
          return {
            all: parts.map(words),
            cut: words(first).endsWith("…"),
            drawn: drawn.map(words),
            id:
              line.getAttribute("data-index-entry") ?? line.getAttribute("data-heading-line") ?? "",
            inOrder,
            more: line.querySelector("[data-more-parts]") !== null,
            room: right - edges.left - Number.parseFloat(style.paddingLeft),
            text: (line.textContent ?? "").replace(/\s+/g, " "),
            width: edges.width,
            wordsLeft: Math.round(box?.left ?? 0),
            wordsRoom: box === undefined ? 0 : right - box.left,
          };
        });
    }, selector)
  );
}

/** What stays at the top of the screen and the box at its foot, in px, where the page stands now:
 *  every element stuck at its `top` (or fixed in the screen's upper half) at least 40 % of the
 *  screen wide, and the element stuck at the screen's foot that holds the box to write in. */
export interface StuckBands {
  readonly foot: number;
  readonly height: number;
  readonly top: number;
}

export function stuckBands(page: Page): Promise<StuckBands> {
  return settledValue("what stays at the top and the foot of the screen", () =>
    page.evaluate(() => {
      const height = window.innerHeight;
      let top = 0;
      let footTop = height;
      for (const element of document.querySelectorAll<HTMLElement>("body *")) {
        const style = getComputedStyle(element);
        if (style.position !== "sticky" && style.position !== "fixed") continue;
        if (!element.checkVisibility({ visibilityProperty: true })) continue;
        const box = element.getBoundingClientRect();
        if (box.width < window.innerWidth * 0.4 || box.height === 0 || box.height >= height)
          continue;
        const offsetTop = Number.parseFloat(style.top);
        const offsetBottom = Number.parseFloat(style.bottom);
        const atTop =
          box.top < height / 2 &&
          (style.position === "fixed" ||
            (!Number.isNaN(offsetTop) && Math.abs(box.top - offsetTop) <= 1));
        const atFoot =
          box.top >= height / 2 &&
          (style.position === "fixed" ||
            (!Number.isNaN(offsetBottom) && Math.abs(height - box.bottom - offsetBottom) <= 1)) &&
          element.querySelector('textarea, input, [contenteditable="true"]') !== null;
        if (atTop) top = Math.max(top, box.bottom);
        if (atFoot) footTop = Math.min(footTop, box.top);
      }
      return { foot: Math.round(height - footTop), height, top: Math.round(top) };
    })
  );
}

/** The view row as it is drawn (root R2, R18): its controls' names left to right, how many lines
 *  they stand on, how far they run past its right edge, and each control whose words are cut.
 *  A control in a menu, a dialog or a part kept shut is no control of the row's. */
export interface ViewRowReading {
  readonly controls: readonly string[];
  readonly cut: readonly string[];
  readonly lines: number;
  readonly overflow: number;
}

export function viewRowReading(page: Page): Promise<ViewRowReading> {
  return settledValue("the view row", () =>
    viewRow(page).evaluate((row) => {
      const controls = [...row.querySelectorAll<HTMLElement>("button, input, select, a")]
        .filter(
          (control) =>
            control.checkVisibility({ visibilityProperty: true }) &&
            control.closest('[role="menu"], [role="dialog"], [hidden]') === null &&
            control.getAttribute("type") !== "file"
        )
        .map((control) => {
          const heard = control.cloneNode(true) as HTMLElement;
          for (const hidden of heard.querySelectorAll('[aria-hidden="true"]')) hidden.remove();
          const name = (control.getAttribute("aria-label") ?? heard.textContent ?? "")
            .replace(/\s+/g, " ")
            .trim();
          const cut = [control, ...control.querySelectorAll<HTMLElement>("*")].some(
            (part) =>
              getComputedStyle(part).overflowX !== "visible" &&
              part.scrollWidth > part.clientWidth + 1
          );
          return { box: control.getBoundingClientRect(), cut, name };
        })
        .sort((a, b) => a.box.left - b.box.left);
      let lines = 0;
      let lineBottom = Number.NEGATIVE_INFINITY;
      for (const { box } of [...controls].sort((a, b) => a.box.top - b.box.top)) {
        if (box.top >= lineBottom - 1) lines += 1;
        lineBottom = Math.max(lineBottom, box.bottom);
      }
      const edge = row.getBoundingClientRect();
      return {
        controls: controls.map((control) => control.name),
        cut: controls.filter((control) => control.cut).map((control) => control.name),
        lines,
        overflow: Math.max(0, ...controls.map((control) => control.box.right - edge.right)),
      };
    })
  );
}

/** The view row's widths as its fit rule reads them (`IssuePresets.tsx`'s `useGivingWay`), for a
 *  failure to say why a part gave way: the row's own width and gap, the sum of what its children
 *  take, each child by its words and width, each part that gives way (`data-row-yields`) by its
 *  width now and its words' width drawn whole in its own face, and whether the page's fonts had
 *  loaded. */
export function viewRowWidths(page: Page): Promise<unknown> {
  return viewRow(page).evaluate((row) => {
    const gap = Number.parseFloat(getComputedStyle(row).columnGap) || 0;
    const children = [...row.children].map((child) => ({
      text: ((child as HTMLElement).innerText ?? "").replace(/\s+/g, " ").trim().slice(0, 40),
      width: Math.round(child.getBoundingClientRect().width * 10) / 10,
    }));
    const canvas = document.createElement("canvas").getContext("2d");
    const wordWidth = (part: Element, words: string): number | null => {
      const button = part.querySelector("button");
      if (canvas === null || button === null) return null;
      const style = getComputedStyle(button);
      canvas.font = `${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
      return Math.round(canvas.measureText(words).width * 10) / 10;
    };
    const words: Readonly<Record<string, string>> = { filter: "Filter", outline: "Outline" };
    const parts = [...row.querySelectorAll("[data-row-yields]")].map((part) => {
      const name = part.getAttribute("data-row-yields") ?? "";
      const whole = words[name];
      return {
        name,
        width: Math.round(part.getBoundingClientRect().width * 10) / 10,
        words: whole === undefined ? null : { [whole]: wordWidth(part, whole) },
      };
    });
    return {
      children,
      fonts: document.fonts.status,
      gap,
      needed:
        Math.round(
          (children.reduce((sum, child) => sum + child.width, 0) +
            gap * Math.max(0, children.length - 1)) *
            10
        ) / 10,
      parts,
      room: Math.round(row.getBoundingClientRect().width * 10) / 10,
    };
  });
}

/** How far the page scrolls sideways: its scroll width less the window's width (root R18). */
export function sidewaysRoom(page: Page): Promise<number> {
  return settledValue("how far the page scrolls sideways", () =>
    page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)
  );
}

/** The ids of the statements and checks a view draws, in the order it draws them (A10). */
export function drawnStatementsAndChecks(page: Page): Promise<string[]> {
  return settledValue("the statements and checks the view draws", () =>
    page.evaluate(() =>
      [
        ...document.querySelectorAll(
          '[data-issue-page] [data-node-row][data-node-type="requirement"], [data-issue-page] [data-node-row][data-node-type="check"]'
        ),
      ]
        .filter((row) => row.closest('[data-testid="issue-contents"]') === null)
        .map((row) => row.getAttribute("data-node-id") ?? "")
    )
  );
}

/** The heading line under the view row now (part 5), and the group whose rows are at the top of
 *  the column: the group around the first row that reaches below the view row's lower edge, or
 *  for Conversation the first-level row it stands under, or the row itself for a statement or a
 *  step. The column's top is that edge, where `scrollRowToTop` puts a row, and not the heading
 *  line's foot: the line names a group once its first line has scrolled above the view row
 *  (design parts 5 and 5.2), and hangs over the column, so a group whose rows are no taller than
 *  the line - a plan step of one line in Conversation - stands under the line that names it, and
 *  the group after it, below the line, is not yet at the top. The line is the one hung under the
 *  view row: a group's own heading in its view's body carries the same mark, by which the line
 *  finds where each group starts (`VerificationFilterBody.tsx`'s `GROUP_HEADS`), and is no heading
 *  line where it passes under the row, a moment before the line takes its name. */
export interface HeadingReading {
  readonly expected: string | null;
  readonly stuck: readonly { readonly id: string; readonly text: string }[];
}

export function headingReading(page: Page, view: View): Promise<HeadingReading> {
  return settledValue(`the heading line of ${view}`, () =>
    page.evaluate(
      ({ bodies, view }) => {
        const row = document.querySelector("[data-issue-page] [data-filter-row]");
        const rowBottom = row?.getBoundingClientRect().bottom ?? 0;
        const lines = [
          ...document.querySelectorAll<HTMLElement>("[data-issue-page] [data-heading-line]"),
        ].filter((line) => line.closest(bodies) === null);
        const drawn = lines
          .filter((line) => line.checkVisibility() && line.getBoundingClientRect().height > 0)
          .map((line) => {
            const box = line.getBoundingClientRect();
            return {
              id: line.getAttribute("data-heading-line") ?? "",
              pushed: box.top < rowBottom - 1 && box.bottom > rowBottom + 1,
              text: (line.textContent ?? "").replace(/\s+/g, " ").trim(),
              top: box.top,
            };
          });
        const stuck = drawn.filter((line) => line.pushed || Math.abs(line.top - rowBottom) <= 1);
        const rows = [
          ...document.querySelectorAll<HTMLElement>("[data-issue-page] [data-node-row]"),
        ].filter(
          (one) => one.closest('[data-testid="issue-contents"], [data-heading-line]') === null
        );
        // The view row's foot: the sticky row's lower edge, its rule included, which is where a
        // group brought to the column's top stands and the edge the line reads a group's first
        // line against (`heading-line.tsx`'s `lineFoot`, `headingAt`: a first line at or above it,
        // within a pixel). The filter row ends a pixel above it, over the row's rule.
        const foot = rowBottom + 1;
        const at = rows.findIndex((one) => one.getBoundingClientRect().bottom > foot);
        /** The group a row stands in, and the element whose first line starts that group. */
        const groupAt = (index: number): { id: string | null; start: Element | null } => {
          const row = rows[index];
          if (row === undefined) return { id: null, start: null };
          const grouped = row.closest("[data-group]");
          if (grouped !== null) return { id: grouped.getAttribute("data-group"), start: grouped };
          if (view === "conversation") {
            for (let above = index; above >= 0; above -= 1) {
              if (rows[above]?.getAttribute("aria-level") === "1") {
                return {
                  id: rows[above]?.getAttribute("data-node-id") ?? null,
                  start: rows[above] ?? null,
                };
              }
            }
            return { id: null, start: null };
          }
          return { id: row.getAttribute("data-node-id"), start: row };
        };
        let named = groupAt(at);
        // The first row below the foot may start a group whose first line is still under it: in
        // the room between two groups, the group the line names is the one whose first line has
        // gone under the row, the group before (`headingAt`), and that is the group at the top.
        if (at > 0 && named.start !== null && named.start.getBoundingClientRect().top > foot + 1) {
          named = groupAt(at - 1);
        }
        const expected = named.id;
        return { expected, stuck: stuck.map(({ id, text }) => ({ id, text })) };
      },
      { bodies: Object.values(VIEW_BODIES).join(", "), view }
    )
  );
}

/** Each row of a view's body against the body's column (A8): its left and right edges, its level
 *  and its top and bottom, in the order the view draws them. */
export interface RowEdges {
  readonly bottom: number;
  readonly column: { readonly left: number; readonly right: number };
  readonly id: string;
  /** Each row this one is drawn inside, by its id: a row and a row inside it never stand side
   *  by side, whatever their boxes. */
  readonly inside: readonly string[];
  readonly left: number;
  readonly level: number;
  readonly right: number;
  readonly top: number;
}

/** The body each view draws its rows in, which the base and the build both mark. */
export const VIEW_BODIES: Readonly<Record<Exclude<View, "conversation">, string>> = {
  decisions: "[data-decisions-body]",
  plan: "[data-plan-body]",
  spec: "[data-spec-body]",
  verification: "[data-verification-body]",
};

export function rowEdges(page: Page, body: string): Promise<RowEdges[]> {
  return settledValue(`the rows of ${body}`, () =>
    page.evaluate((body) => {
      const column = document.querySelector(`[data-issue-page] ${body}`);
      if (column === null) return [];
      const edge = column.getBoundingClientRect();
      return [...column.querySelectorAll<HTMLElement>("[data-node-row]")]
        .filter((row) => row.checkVisibility())
        .map((row) => {
          const box = row.getBoundingClientRect();
          const inside: string[] = [];
          for (
            let outer = row.parentElement?.closest("[data-node-row]") ?? null;
            outer !== null;
            outer = outer.parentElement?.closest("[data-node-row]") ?? null
          ) {
            inside.push(outer.getAttribute("data-node-id") ?? "");
          }
          return {
            bottom: box.bottom,
            column: { left: edge.left, right: edge.right },
            id: row.getAttribute("data-node-id") ?? "",
            inside,
            left: box.left,
            level: Number(row.getAttribute("aria-level") ?? "1"),
            right: box.right,
            top: box.top,
          };
        });
    }, body)
  );
}

/** Each Spec statement whose state and checks' link, at the right end of its first line
 *  (`[data-spec-standing]`), stand in a box taller than one line of its words: the words' first
 *  two lines then run beside it, where part 5.2 wraps them under it at the row's whole width
 *  after the first. Each named with the two heights. */
export function tallStandings(page: Page): Promise<string[]> {
  return settledValue("the height of each statement's state and checks' link", () =>
    page.evaluate(() =>
      [...document.querySelectorAll<HTMLElement>("[data-issue-page] [data-spec-statement]")]
        .filter((row) => row.checkVisibility())
        .flatMap((row) => {
          const standing = row.querySelector("[data-spec-standing]");
          const words = row.querySelector("[data-node-words]");
          if (standing === null || words === null) return [];
          const line = Number.parseFloat(getComputedStyle(words).lineHeight);
          const tall = standing.getBoundingClientRect().height;
          return tall > line + 1
            ? [`${row.getAttribute("data-node-id")}: ${tall} px, its words' lines ${line} px`]
            : [];
        })
    )
  );
}

/** Each pair of a row and the row under it one level deeper, by the left of each one's text: the
 *  outline's rows (`[data-node-words]`) or the Contents entries (`[data-contents-line]`), with the
 *  child's level (`aria-level`, the first level at 1). */
export interface IndentPair {
  readonly child: string;
  readonly childLeft: number;
  readonly childLevel: number;
  readonly column: number;
  readonly parent: string;
  readonly parentLeft: number;
}

export function indentPairs(scope: Locator, rows: string, words: string): Promise<IndentPair[]> {
  return settledValue(`the indent of ${rows}`, () =>
    scope.evaluate(
      (root, { rows, words }) => {
        const drawn = [...root.querySelectorAll<HTMLElement>(rows)].filter((row) =>
          row.checkVisibility()
        );
        const pairs: IndentPair[] = [];
        const idOf = (row: Element) =>
          row.getAttribute("data-node-id") ?? row.getAttribute("data-contents-entry") ?? "";
        for (const [at, row] of drawn.entries()) {
          const next = drawn[at + 1];
          if (next === undefined) continue;
          const level = Number(row.getAttribute("aria-level") ?? "0");
          if (Number(next.getAttribute("aria-level") ?? "0") !== level + 1) continue;
          const left = (element: Element) =>
            (element.querySelector(words) ?? element).getBoundingClientRect().left;
          pairs.push({
            child: idOf(next),
            childLeft: left(next),
            childLevel: level + 1,
            column: root.getBoundingClientRect().width,
            parent: idOf(row),
            parentLeft: left(row),
          });
        }
        return pairs;
      },
      { rows, words }
    )
  );
}

/** The ids of the rows that hold rows and draw no fold control of their own ("Fold" or "Unfold"). */
export function rowsWithoutFold(scope: Locator, rows: string): Promise<string[]> {
  return settledValue(`the fold controls of ${rows}`, () =>
    scope.evaluate(
      (root, { names, rows }) => {
        const drawn = [...root.querySelectorAll<HTMLElement>(rows)].filter((row) =>
          row.checkVisibility()
        );
        return drawn
          .filter((row, at) => {
            const level = Number(row.getAttribute("aria-level") ?? "0");
            const next = drawn[at + 1];
            const holds =
              row.getAttribute("aria-expanded") !== null ||
              (next !== undefined && Number(next.getAttribute("aria-level") ?? "0") > level);
            if (!holds) return false;
            return ![...row.querySelectorAll("button")].some((button) =>
              names.includes((button.getAttribute("aria-label") ?? button.textContent ?? "").trim())
            );
          })
          .map(
            (row) =>
              row.getAttribute("data-node-id") ?? row.getAttribute("data-contents-entry") ?? ""
          );
      },
      { names: [CONTROL_LABELS.fold, CONTROL_LABELS.unfold] as readonly string[], rows }
    )
  );
}

/** Plan's chart as A6 reads it: each row's height, its label's lines, its track cell's words, and
 *  each element of the chart drawn with a dashed border. */
export interface ChartReading {
  readonly dashed: number;
  readonly rows: readonly {
    readonly bottom: number;
    readonly height: number;
    readonly id: string;
    readonly labelLines: number | null;
    readonly top: number;
    readonly track: string | null;
  }[];
}

export function settledChart(page: Page): Promise<ChartReading> {
  return settledValue("Plan's chart", () =>
    page.evaluate(() => {
      const chart = document.querySelector("[data-issue-page] [data-plan-chart]");
      if (chart === null) return { dashed: 0, rows: [] };
      const dashed = [chart, ...chart.querySelectorAll("*")].filter((element) => {
        const style = getComputedStyle(element);
        return [
          style.borderTopStyle,
          style.borderRightStyle,
          style.borderBottomStyle,
          style.borderLeftStyle,
        ].includes("dashed");
      }).length;
      const rows = [...chart.querySelectorAll<HTMLElement>("[data-node-row]")].map((row) => {
        const box = row.getBoundingClientRect();
        const label = row.querySelector<HTMLElement>("[data-plan-label]");
        const lineHeight =
          label === null ? 0 : Number.parseFloat(getComputedStyle(label).lineHeight);
        const track = row.querySelector("[data-plan-track]");
        return {
          bottom: box.bottom,
          height: Math.round(box.height * 10) / 10,
          id: row.getAttribute("data-node-id") ?? "",
          labelLines:
            label === null || !(lineHeight > 0)
              ? null
              : Math.round(label.getBoundingClientRect().height / lineHeight),
          top: box.top,
          track: track === null ? null : (track.textContent ?? "").replace(/\s+/g, " ").trim(),
        };
      });
      return { dashed, rows };
    })
  );
}

/** The lines Plan's chart draws for what steps need, each by the two steps it joins
 *  (`data-plan-link`), that are drawn on the screen now. */
export function drawnNeedLines(page: Page): Promise<string[]> {
  return settledValue("the lines of what steps need", () =>
    page.evaluate(() =>
      [...document.querySelectorAll<SVGElement>("[data-issue-page] [data-plan-link]")]
        .filter((line) => {
          const box = line.getBoundingClientRect();
          return line.checkVisibility() && (box.width > 0 || box.height > 0);
        })
        .map((line) => line.getAttribute("data-plan-link") ?? "")
    )
  );
}

/** Between each two entries of a part of Decisions (A7): the space between one entry's bottom
 *  and the next one's top, and what is wrong with the 1 px line the next entry's `::before` draws
 *  in that space, or null where that line stands: 1 px tall, in a colour, across the middle of
 *  the entries and inside the space. */
export interface EntryGap {
  readonly between: string;
  readonly lineFault: string | null;
  readonly space: number;
}

export function decisionGaps(page: Page): Promise<EntryGap[]> {
  return settledValue("the space between Decisions' entries", () =>
    page.evaluate(() => {
      // What is wrong with the line `next`'s `::before` draws between `above` and `next`, or null
      // where it stands. The pseudo-element is placed against `next`'s padding box, and its
      // computed size and offsets are the ones the browser laid it out at.
      const lineFault = (above: DOMRect, next: HTMLElement): string | null => {
        const below = next.getBoundingClientRect();
        const line = getComputedStyle(next, "::before");
        if (line.content === "none" || line.content === "normal" || line.display === "none") {
          return "no ::before";
        }
        const height = Number.parseFloat(line.height);
        if (!(height > 0 && height <= 1.5)) return `a ::before ${line.height} tall`;
        if (line.backgroundColor === "rgba(0, 0, 0, 0)" || line.backgroundColor === "transparent") {
          return "a ::before with no colour";
        }
        const left = below.left + next.clientLeft + Number.parseFloat(line.left);
        const right = left + Number.parseFloat(line.width);
        const middle = above.left + above.width / 2;
        if (!(left <= middle && right >= middle)) {
          return `a ::before from ${left} px to ${right} px, not across the entries' middle at ${middle} px`;
        }
        const top = below.top + next.clientTop + Number.parseFloat(line.top);
        if (!(top >= above.bottom - 0.75 && top + height <= below.top + 0.75)) {
          return `a ::before at ${top} px, outside the space from ${above.bottom} px to ${below.top} px`;
        }
        return null;
      };
      const gaps: { between: string; lineFault: string | null; space: number }[] = [];
      // A part of Decisions: the build's group (`data-group`), or the base's own part
      // (`data-decisions-part`), so the rule is read on the entries whichever draws them.
      for (const part of document.querySelectorAll(
        "[data-issue-page] [data-decisions-body] :is([data-group], [data-decisions-part])"
      )) {
        const entries = [...part.querySelectorAll<HTMLElement>("[data-node-row]")].filter(
          (row) => row.checkVisibility() && row.parentElement?.closest("[data-node-row]") === null
        );
        for (const [at, entry] of entries.entries()) {
          const next = entries[at + 1];
          if (next === undefined) continue;
          const above = entry.getBoundingClientRect();
          gaps.push({
            between: `${entry.getAttribute("data-node-id")} and ${next.getAttribute("data-node-id")}`,
            lineFault: lineFault(above, next),
            space: Math.round((next.getBoundingClientRect().top - above.bottom) * 10) / 10,
          });
        }
      }
      return gaps;
    })
  );
}

/** Where the command of a check's facts breaks its lines (A22's V5): each break whose character on
 *  either side is not a space, and each fact's width. */
export interface FactsReading {
  readonly breaksInWords: readonly string[];
  readonly factWidths: readonly number[];
  readonly factsBeside: number;
}

export function factsReading(row: Locator): Promise<FactsReading> {
  return settledValue("a check's facts", () =>
    row.evaluate((check) => {
      const command = check.querySelector("[data-node-command]");
      const breaksInWords: string[] = [];
      if (command !== null) {
        const text = command.textContent ?? "";
        const walker = document.createTreeWalker(command, NodeFilter.SHOW_TEXT);
        const range = document.createRange();
        let lastTop: number | null = null;
        let offsetInCommand = 0;
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const length = node.textContent?.length ?? 0;
          for (let at = 0; at < length; at += 1) {
            range.setStart(node, at);
            range.setEnd(node, at + 1);
            const top = range.getBoundingClientRect().top;
            const index = offsetInCommand + at;
            if (lastTop !== null && top > lastTop + 1) {
              const before = text[index - 1] ?? " ";
              const here = text[index] ?? " ";
              if (!/\s/.test(before) && !/\s/.test(here)) {
                breaksInWords.push(text.slice(Math.max(0, index - 12), index + 12));
              }
            }
            lastTop = top;
          }
          offsetInCommand += length;
        }
      }
      const facts = [...check.querySelectorAll<HTMLElement>("dl dd")].filter((fact) =>
        fact.checkVisibility()
      );
      const factsBeside = facts.filter((fact) => {
        const term = fact.previousElementSibling;
        if (term === null) return false;
        const a = term.getBoundingClientRect();
        const b = fact.getBoundingClientRect();
        return a.bottom > b.top + 1 && b.bottom > a.top + 1;
      }).length;
      return {
        breaksInWords,
        factWidths: facts.map((fact) => Math.round(fact.getBoundingClientRect().width)),
        factsBeside,
      };
    })
  );
}

/**
 * The lines a row draws its other parents on (A22's C6), and how many it names: the links of the
 * one line `data-other-parents` holds, or where no such line is drawn, the "Also under" chips a
 * row draws one for each other parent (`NodeRow.tsx`), so the rule is read on whichever the page
 * draws. The lines are the distinct tops of every line box those draw, a chip that wraps
 * counting each of its lines. Null where the page draws no such row; read with no wait, so a
 * row the page does not draw answers at once.
 */
export function otherParentsLines(row: Locator): Promise<{ links: number; lines: number } | null> {
  return settledValue("a row's other parents", () =>
    row.evaluateAll((elements, alsoUnder) => {
      const element = elements.find((one) => one.checkVisibility());
      if (element === undefined) return null;
      const line = element.querySelector<HTMLElement>("[data-other-parents]");
      const parents =
        line === null
          ? [...element.querySelectorAll<HTMLElement>("[data-node-chip]")].filter((chip) =>
              (chip.textContent ?? "").trim().startsWith(alsoUnder)
            )
          : [...line.querySelectorAll<HTMLElement>("a")];
      const tops: number[] = [];
      for (const parent of parents) {
        for (const box of parent.getClientRects()) {
          if (box.height === 0) continue;
          if (!tops.some((top) => Math.abs(top - box.top) <= 2)) tops.push(box.top);
        }
      }
      return { links: parents.length, lines: tops.length };
    }, CONTROL_LABELS.also_under)
  );
}

/** One link of a row's line of other parents as A22 reads it. */
export interface OtherParentLink {
  /** The link's accessible name: its `aria-label`, else its words. */
  readonly name: string;
  /** What it draws. */
  readonly words: string;
}

/**
 * A row's line of other parents, "Also under 7, 8, 9, 21" (`[data-other-parents]`), as A22 reads
 * it by touch (part 4's last row, part 5.1): each link by what it draws and what it is named, and
 * which of the links' 44 px squares overlap one another. A link's square is its box grown to at
 * least 44 px each way about its middle, as its hit area is (`pageControlHitArea`, and the
 * link's 44 px minimum width), so two links closer than that overlap. Null where the page draws
 * no such line; read with no wait on the row, so a row the page does not draw answers at once.
 */
export function otherParentLinks(
  row: Locator
): Promise<{ links: readonly OtherParentLink[]; overlaps: readonly string[] } | null> {
  return settledValue("a row's other parents' squares", () =>
    row.evaluateAll((elements) => {
      const element = elements.find((one) => one.checkVisibility());
      const line = element?.querySelector<HTMLElement>("[data-other-parents]") ?? null;
      if (line === null) return null;
      const links = [...line.querySelectorAll<HTMLElement>("a")];
      const squares = links.map((link) => {
        const box = link.getBoundingClientRect();
        const x = box.left + box.width / 2;
        const y = box.top + box.height / 2;
        const across = Math.max(box.width, 44) / 2;
        const down = Math.max(box.height, 44) / 2;
        return { bottom: y + down, left: x - across, right: x + across, top: y - down };
      });
      const words = (link: HTMLElement) => (link.textContent ?? "").replace(/\s+/g, " ").trim();
      const overlaps: string[] = [];
      for (let first = 0; first < links.length; first += 1) {
        for (let second = first + 1; second < links.length; second += 1) {
          const a = squares[first];
          const b = squares[second];
          if (a === undefined || b === undefined) continue;
          // Squares that meet along an edge overlap by nothing; 0.5 px is the layout's rounding.
          if (
            Math.min(a.right, b.right) - Math.max(a.left, b.left) > 0.5 &&
            Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 0.5
          ) {
            overlaps.push(
              `"${words(links[first] as HTMLElement)}" and "${words(links[second] as HTMLElement)}"`
            );
          }
        }
      }
      return {
        links: links.map((link) => ({
          name: link.getAttribute("aria-label") ?? words(link),
          words: words(link),
        })),
        overlaps,
      };
    })
  );
}

/**
 * How many section heading lines of the pane or the sheet `scope` a reader sees whole now: each
 * `[data-section-line]` (In short, the view's index, Contents) whose box lies inside the window
 * and whose middle `elementFromPoint` answers inside it, so the head, a heading line stuck over
 * it or the edge of a scroller cuts none. Row A3's bound is one entry less for each of them past
 * the first (part 3.2): the pane or the sheet keeps the name of each section in view.
 */
export function headingsInView(scope: Locator): Promise<number> {
  return settledValue("the section headings the pane or the sheet shows", () =>
    scope.evaluate(
      (root) =>
        [...root.querySelectorAll<HTMLElement>("[data-section-line]")].filter((line) => {
          const box = line.getBoundingClientRect();
          if (box.height === 0 || box.top < 0 || box.bottom > window.innerHeight) return false;
          const hit = document.elementFromPoint(
            box.left + Math.min(box.width / 2, 24),
            box.top + box.height / 2
          );
          return hit !== null && line.contains(hit);
        }).length
    )
  );
}

/** The top of an element on the screen, or null where the page draws none. */
export function settledTop(locator: Locator): Promise<number | null> {
  return settledValue("where an element stands", () =>
    locator.evaluateAll((elements) => {
      const first = elements.find((element) => element.checkVisibility());
      return first === undefined ? null : first.getBoundingClientRect().top;
    })
  );
}

/** The whole visible words of `locator`'s first element. */
export function wordsOf(locator: Locator): Promise<string> {
  return settledValue("the words an element draws", () =>
    locator.evaluateAll((elements) =>
      elements
        .filter((element) => element.checkVisibility())
        .map((element) => ((element as HTMLElement).innerText ?? "").replace(/\s+/g, " ").trim())
        .join(" ")
    )
  );
}

// ---------------------------------------------------------------------------------------------
// The inventory (A16): part N's recorder's reading, copied from `e2e/page-inventory.ts` on N's
// branch, with each link's address and each line of the page's own words beside it.

/** One landmark or control, as its role and the name a screen reader announces (N's
 *  `InventoryEntry`). A link is recorded as an `InventoryLink` instead. */
export interface InventoryEntry {
  readonly name: string;
  readonly role: string;
}

/** One link, by its name and its address with what belongs to the run written as placeholders. */
export interface InventoryLink {
  readonly address: string;
  readonly name: string;
}

/** One line of the page's own words (`[data-page-chrome]`), and the ids of the page-words table
 *  entries that read it, where one does. */
export interface InventoryWords {
  readonly ids: readonly string[];
  readonly text: string;
}

/** What one state of one view offers at one size. */
export interface StateInventory {
  readonly controls: readonly InventoryEntry[];
  readonly links: readonly InventoryLink[];
  readonly words: readonly InventoryWords[];
}

/** One reading of the page as the check reads it: what it offers, and whether the view draws its
 *  header, where part 6 moves the legends and the columns' heads. */
export interface PageReading extends StateInventory {
  readonly header: boolean;
}

/** The fixture the recorder prints: the commit it read, and each state's inventory by its key. */
export interface ViewsInventory {
  readonly commit: string;
  /** The rule by which A16 reads a recording against another view's page, and its sources. */
  readonly notes?: string;
  readonly recordedAt: string;
  readonly states: Readonly<Record<string, StateInventory>>;
}

/** The landmarks and the controls an inventory records (N's `INVENTORY_CONTROLS` and its
 *  landmarks), a link aside, which is recorded with its address. */
const INVENTORY_ROLES: readonly string[] = [
  "banner",
  "complementary",
  "contentinfo",
  "form",
  "main",
  "navigation",
  "region",
  "search",
  "button",
  "checkbox",
  "combobox",
  "menuitem",
  "menuitemradio",
  "option",
  "radio",
  "searchbox",
  "slider",
  "spinbutton",
  "switch",
  "tab",
  "textbox",
];

/** What a name carries that belongs to the run rather than to the page (N's `runSpecific`), with
 *  the repository's suffix the views seed draws for each run. */
const RUN_SPECIFIC: readonly (readonly [RegExp, string])[] = [
  [/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/g, "<id>"],
  [/\b(acme\/issue-views)-[0-9a-f]{8}\b/g, "$1-<run>"],
  [
    /just now|yesterday|tomorrow|(?:last|next) (?:week|month|year)|(?:in )?\d+ (?:second|minute|hour|day|week|month|year)s?(?: ago)?/g,
    "<time>",
  ],
  [/\b\d{1,2} (?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)(?: \d{4})?\b/g, "<day>"],
  [/^(Spec|Verification|Plan|Decisions) \d+(?: [a-z]+)?(?: · .*)?$/, "$1"],
];

function runFree(text: string): string {
  return RUN_SPECIFIC.reduce(
    (written, [carried, placeholder]) => written.replace(carried, placeholder),
    text
  );
}

/** Every string of the page-words tables a view draws its own words from, by its id
 *  (`VERIFICATION_WORDS.earlier_many`). */
const WORD_IDS: ReadonlyMap<string, readonly string[]> = (() => {
  const ids = new Map<string, string[]>();
  const walk = (value: unknown, path: string): void => {
    if (typeof value === "string") {
      ids.set(value, [...(ids.get(value) ?? []), path]);
    } else if (typeof value === "object" && value !== null) {
      for (const [key, held] of Object.entries(value)) walk(held, `${path}.${key}`);
    }
  };
  const tables = {
    CONTROL_LABELS,
    DECISIONS_WORDS,
    EMPTY_STATE_LINES,
    NODE_STATE_WORDS,
    PLAN_WORDS,
    SPEC_WORDS,
    VERIFICATION_WORDS,
  };
  for (const [name, table] of Object.entries(tables)) walk(table, name);
  return ids;
})();

/** `page.ariaSnapshotJSON` answers a free-form value, so every field is read defensively. */
interface SnapshotNode {
  readonly children?: unknown;
  readonly name?: unknown;
  readonly role?: unknown;
  readonly url?: unknown;
}

function collect(node: unknown, controls: InventoryEntry[], links: InventoryLink[]): void {
  if (Array.isArray(node)) {
    for (const child of node) collect(child, controls, links);
    return;
  }
  if (typeof node !== "object" || node === null) return;
  const { children, name, role, url } = node as SnapshotNode;
  const announced = typeof name === "string" ? runFree(name) : "";
  if (role === "link" && typeof url === "string") {
    const address = new URL(url, "http://views.invalid");
    links.push({
      address: runFree(`${address.pathname}${address.search}${address.hash}`),
      name: announced,
    });
  } else if (typeof role === "string" && INVENTORY_ROLES.includes(role)) {
    controls.push({ name: announced, role });
  }
  collect(children, controls, links);
}

function controlKey(entry: InventoryEntry): string {
  return `${entry.role} "${entry.name}"`;
}

function linkKey(link: InventoryLink): string {
  return `link "${link.name}" to ${link.address}`;
}

/** One list out of several readings: every entry once, in one order, so two runs of one page
 *  give the same list (N's `mergeInventory`). */
export function mergeInventories(readings: readonly StateInventory[]): StateInventory {
  const controls = new Map<string, InventoryEntry>();
  const links = new Map<string, InventoryLink>();
  const words = new Map<string, InventoryWords>();
  for (const reading of readings) {
    for (const entry of reading.controls) controls.set(controlKey(entry), entry);
    for (const link of reading.links) links.set(linkKey(link), link);
    for (const line of reading.words) words.set(line.text, line);
  }
  const sorted = <T>(held: Map<string, T>): T[] =>
    [...held.entries()].sort(([a], [b]) => a.localeCompare(b)).map(([, value]) => value);
  return { controls: sorted(controls), links: sorted(links), words: sorted(words) };
}

/** One reading of the page as it stands: its controls and links from the accessibility
 *  snapshot, each line of its own words, and whether the view draws its header. */
async function readOnce(page: Page): Promise<PageReading> {
  const controls: InventoryEntry[] = [];
  const links: InventoryLink[] = [];
  collect(await page.ariaSnapshotJSON(), controls, links);
  const drawn = await page.evaluate(() => ({
    header: document.querySelector("[data-issue-page] [data-view-header]") !== null,
    texts: [...document.querySelectorAll<HTMLElement>("[data-page-chrome]")]
      .filter(
        (element) =>
          element.parentElement?.closest("[data-page-chrome]") === null &&
          element.checkVisibility({ visibilityProperty: true })
      )
      .map((element) => (element.innerText ?? "").replace(/\s+/g, " ").trim())
      .filter((text) => text !== ""),
  }));
  const words = [...new Set(drawn.texts.map(runFree))].map((text) => ({
    ids: WORD_IDS.get(text) ?? [],
    text,
  }));
  return { ...mergeInventories([{ controls, links, words }]), header: drawn.header };
}

/** The page's reading once two readings 400 ms apart agree (N's `settled`): a page still filling
 *  - a chip that arrives with its own read, a row the list mounts late - is read once it has
 *  stopped, and one that never stops fails here rather than being read mid-render. */
export async function readInventory(page: Page): Promise<PageReading> {
  const deadline = Date.now() + 20_000;
  let before = JSON.stringify(await readOnce(page));
  for (;;) {
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, 400);
    await promise;
    const reading = await readOnce(page);
    const after = JSON.stringify(reading);
    if (after === before) return reading;
    expect(Date.now() <= deadline, "what the page offers kept changing for 20 s").toBe(true);
    before = after;
  }
}

/** One state of one view the inventory records (the design's part 5), and the act that puts a
 *  freshly opened view in it; `false` where the page draws nothing of the state at this size. */
export interface InventoryState {
  readonly name: string;
  readonly open: (page: Page, seed: ViewsSeed) => Promise<boolean>;
  readonly view: View;
}

/** The key a state's inventory is written under: `verification with a check's facts open at
 *  390×844`. */
export function stateKey(state: InventoryState, size: ViewSize): string {
  return `${state.view} ${state.name} at ${size.width}×${size.height}`;
}

/** Presses `control` where the page draws it, read through `settledState` against the view row it
 *  stands in, and answers whether it was there to press. */
async function pressWhereDrawn(page: Page, control: Locator, what: string): Promise<boolean> {
  const shown = await settledState(what, [
    ["drawn", control],
    ["none", viewRow(page)],
  ]);
  if (shown === "none") return false;
  await settleAfter(page, () => control.click());
  return true;
}

/** The states the recorder reads and the check reads again: each view at its cold load, the
 *  Outline sheet open where the view row draws its control, a check's facts open, Plan's Steps
 *  and a chart row pressed. */
export const INVENTORY_STATES: readonly InventoryState[] = [
  { name: "loaded", open: async () => true, view: "conversation" },
  {
    name: "with the Outline sheet open",
    open: (page) => pressWhereDrawn(page, outlineControl(page), "the Outline control"),
    view: "conversation",
  },
  { name: "loaded", open: async () => true, view: "spec" },
  { name: "loaded", open: async () => true, view: "verification" },
  {
    name: "with a check's facts open",
    open: async (page, seed) => {
      const words = rowOf(page, seed.command).locator("[data-verification-check-words]").first();
      await expect(words, "the long command's check draws no words to press").toHaveCount(1);
      await settleAfter(page, () => words.click());
      return true;
    },
    view: "verification",
  },
  { name: "loaded", open: async () => true, view: "plan" },
  {
    name: "as Steps",
    open: async (page) => {
      const steps = issuePage(page).getByRole("button", { exact: true, name: PLAN_WORDS.steps });
      await expect(steps, "Plan draws no Steps control").toHaveCount(1);
      await settleAfter(page, () => steps.click());
      return true;
    },
    view: "plan",
  },
  {
    name: "with a chart row pressed",
    open: async (page, seed) => {
      const row = page.locator(
        `[data-issue-page] [data-plan-chart] [data-node-row][data-node-id="${cssValue(seed.sevenParents)}"]`
      );
      await expect(row, "Plan's chart draws no row of the seven-parents step").toHaveCount(1);
      await settleAfter(page, () => row.click());
      return true;
    },
    view: "plan",
  },
  { name: "loaded", open: async () => true, view: "decisions" },
];

/** Closes the Outline sheet where it is open, by Escape (part 3.3), before a press of a control of
 *  the page: below 600 px the sheet stands over the whole screen from its top (part 3.2) and
 *  covers the view row's controls, which a reader closes it to reach. */
async function closeTheSheet(page: Page): Promise<void> {
  // The state this follows has drawn the sheet or not by the time its own open answered, so
  // one count says which: the sheet the Outline control opened is drawn in that same press.
  if ((await outlineSheet(page).count()) > 0) {
    await page.keyboard.press("Escape");
    await expect(outlineSheet(page), "Escape did not close the Outline sheet").toHaveCount(0);
  }
}

/** The view controls whose added words moved to their view's own header (root R2, version 194;
 *  part 6, b.1), in the order `PART_SIX_PRESSES` presses them: Verification's, Plan's and
 *  Decisions', and Threads', whose words stand in its new header line. */
const VIEW_CONTROLS_PRESSED: readonly string[] = [
  PRESET_NAMES.verification,
  PRESET_NAMES.plan,
  PRESET_NAMES.decisions,
  PRESET_NAMES.threads,
];

/** What the base's view controls drew that no page-words table holds any more: the word after the
 *  count of Verification's failing checks (`FILTER_SIGNAL_WORDS.failing` at the base), which the
 *  header's "Failed" says since root R2's version 194. */
const ADDED_WORDS = { failing: "failing" } as const;

/**
 * The presses that reach what part 5 and part 6 put one press away, which the check reads beside
 * each state: the Filter menu, for the words box and the chips of the states (b.1 #8, e.1 #6 to
 * #11); the view row's one control below 1280 px, whose menu draws each view's name and count;
 * each view control that opens its view (`VIEW_CONTROLS_PRESSED`), for the words a view's control
 * drew after its count until root R2's version 194 and its header draws now (design part 6, b.1);
 * each decision line's focus in turn, for a person's whole answer or an agent's whole
 * text and reason (d.1 #15 to #28, #19); a press on a row of Plan's chart that waits on a step,
 * which opens it in place with the names of what it needs and the statements it serves (f.1 E4,
 * E6, E7); and Plan's Steps, whose line of links under each step holds every statement each step
 * serves (f.1 E6, E7, H4). A check's facts and the seven-parents row's press are states of their
 * own above. Each press answers whether its `at`th place is drawn - a control of the page has one,
 * the decision lines one each - and `false` where the page draws no such control, so the check
 * reads each place where it is drawn and stops at the first that is not. A press that only some
 * views draw names its first place (`target`), which the check reads on the state it has loaded
 * already, so it loads the state again only for a press that has something to press there.
 */
export const PART_SIX_PRESSES: readonly {
  readonly name: string;
  readonly press: (page: Page, at: number) => Promise<boolean>;
  readonly target?: (page: Page) => Locator;
}[] = [
  {
    name: "the Filter menu",
    press: async (page, at) => {
      if (at > 0) return false;
      await closeTheSheet(page);
      return pressWhereDrawn(page, filterControl(page), "the Filter control");
    },
  },
  {
    name: "the view row's one control",
    press: async (page, at) => {
      if (at > 0) return false;
      await closeTheSheet(page);
      return pressWhereDrawn(page, presetChooser(page), "the view row's one control");
    },
  },
  {
    // The words a control drew after its count - "failing", "to review", "steps" and "with new
    // replies to you" - stand in its view's own header, one press of the control away (part 6,
    // b.1). Each place is the control of one view, pressed from the page the last left the
    // reader on.
    name: "a view control, which opens its view",
    press: async (page, at) => {
      const name = VIEW_CONTROLS_PRESSED[at];
      if (name === undefined) return false;
      await closeTheSheet(page);
      await settleAfter(page, () => pickPreset(page, name));
      return true;
    },
  },
  {
    name: "a decision line's focus",
    press: async (page, at) => {
      const line = decisionLine(page, at);
      const shown = await settledState(`decision line ${at + 1}`, [
        ["drawn", line],
        ["none", viewRow(page)],
      ]);
      if (shown === "none") return false;
      await line.focus();
      return true;
    },
    target: (page) => decisionLine(page, 0),
  },
  {
    name: "a chart row that waits on a step",
    press: async (page, at) => {
      if (at > 0) return false;
      return pressWhereDrawn(page, waitingChartLabel(page), "a chart row that waits");
    },
    target: waitingChartLabel,
  },
  {
    name: "Plan's Steps",
    press: async (page, at) => {
      if (at > 0) return false;
      return pressWhereDrawn(page, stepsControl(page), "Plan's Steps");
    },
    target: stepsControl,
  },
];

/** The `at`th decision line the page draws (Spec's, part 5.2). */
function decisionLine(page: Page, at: number): Locator {
  return page.locator("[data-issue-page] [data-decision-line]").nth(at);
}

/** The label of the first row of Plan's chart that waits on a step (part 5.5). */
function waitingChartLabel(page: Page): Locator {
  return page
    .locator("[data-issue-page] [data-plan-chart] [data-node-row]")
    .filter({ has: page.locator("[data-plan-track]", { hasText: /^after / }) })
    .first()
    .locator("[data-plan-label]");
}

/** Plan's Steps, the switch from its chart to its steps (part 5.5). */
function stepsControl(page: Page): Locator {
  return issuePage(page).getByRole("button", { exact: true, name: PLAN_WORDS.steps });
}

/** One recorded control, link or line of words, as a move of part 6 reads it. */
export type Recorded =
  | { readonly control: InventoryEntry; readonly kind: "control" }
  | { readonly kind: "link"; readonly link: InventoryLink }
  | { readonly kind: "words"; readonly line: InventoryWords };

/** What a recorded entry says: a control's or a link's name, or a line's words. */
function said(recorded: Recorded): string {
  switch (recorded.kind) {
    case "control":
      return recorded.control.name;
    case "link":
      return recorded.link.name;
    case "words":
      return recorded.line.text;
  }
}

/** Where a link to a decision's own address goes now (design part 6, d.1 #23; the architect's
 *  ruling 5): a person's answer's `/asks/<id>` opens Decisions with `?ask=<id>` beside its
 *  address, and an agent's spec block opens it at the block's `#b-` fragment (`blockPath`).
 *  The recorded inventory still names the retired decisions document; it is read here, never
 *  rewritten. Undefined for any other address. */
function decisionsAddress(address: string): string | undefined {
  const ask = /^(\/issues\/[^/?#]+)\/asks\/([^/?#]+)$/.exec(address);
  if (ask !== null) return `${ask[1]}/decisions?ask=${ask[2]}`;
  const block = /^(\/issues\/[^/?#]+)\/(?:spec|artifacts\/decisions-md)(#b-.+)$/.exec(address);
  return block === null ? undefined : `${block[1]}/decisions${block[2]}`;
}

/** The moves of the design's part 6 that change an entry's role, name, words or address: each
 *  names what it moves, the place that carries it, and whether a reading of the page holds that
 *  place. A recorded entry a move names is carried where the page holds it as it was or where the
 *  move's place is drawn. */
const PART_SIX_MOVES: readonly {
  readonly carried: (reading: PageReading, recorded: Recorded) => boolean;
  readonly moves: (recorded: Recorded) => boolean;
  readonly to: string;
}[] = [
  {
    // e.1 #6 to #11: the chips All, Met, Not met and Unknown, and their words, are the Filter
    // menu's states, each a radio named by its word and then its count.
    carried: (reading, recorded) => {
      const name = said(recorded);
      return reading.controls.some(
        (entry) => entry.role === "radio" && entry.name.split(" ")[0] === name.split(" ")[0]
      );
    },
    moves: (recorded) =>
      (recorded.kind === "words" ||
        (recorded.kind === "control" && recorded.control.role === "button")) &&
      [VERIFICATION_WORDS.all, ...Object.values(VERIFICATION_WORDS.states)].some((word) =>
        new RegExp(`^${escaped(word)} \\d+$`).test(said(recorded))
      ),
    to: "a state of the Filter menu (part 6, e.1 #6 to #11)",
  },
  {
    // e.1 #14 to #17: the statement's card, its text cut at six lines and its "more · N words",
    // go; its text is Spec's, drawn whole there, and the group's heading is a link to it in Spec.
    carried: (reading) => reading.links.some((link) => /\/spec#b-/.test(link.address)),
    moves: (recorded) =>
      recorded.kind !== "link" &&
      new RegExp(
        `^${escaped(CONTROL_LABELS.read_more)} · [\\d,]+ ${escaped(CONTROL_LABELS.read_more_words)}$`
      ).test(said(recorded)),
    to: "the statement's text in Spec, a link away (part 6, e.1 #14 to #17)",
  },
  {
    // e.1 #20: "N more checks elsewhere" is "N checks of child issues, not drawn here". The base
    // recorded it with its count, which no page word holds, so it is read by its words.
    carried: (reading) =>
      reading.words.some((line) =>
        new RegExp(
          `(?:${escaped(VERIFICATION_WORDS.children_many)}|${escaped(VERIFICATION_WORDS.children_one)})$`
        ).test(line.text)
      ),
    moves: (recorded) =>
      recorded.kind === "words" &&
      (recorded.line.ids.some((id) => id.startsWith("VERIFICATION_WORDS.elsewhere")) ||
        new RegExp(
          `^[\\d,]+ (?:${escaped(VERIFICATION_WORDS.elsewhere_many)}|${escaped(VERIFICATION_WORDS.elsewhere_one)})$`
        ).test(recorded.line.text)),
    to: "the group's last line (part 6, e.1 #20)",
  },
  {
    // e.1 #26: "Also under" on a check is "Also serves" on its 12 px line.
    carried: (reading) =>
      reading.words.some((line) => line.text === VERIFICATION_WORDS.also_serves),
    moves: (recorded) =>
      recorded.kind === "words" && recorded.line.text === CONTROL_LABELS.also_under,
    to: "a check's 12 px line (part 6, e.1 #26)",
  },
  {
    // f.1 E6, E7 and H4: the chart's cards drew a step's other parents, "Also under"; Steps draws
    // them on the one line of links under each step, one press of the Chart and Steps switch away.
    carried: (reading) =>
      reading.controls.some((entry) => entry.role === "button" && entry.name === PLAN_WORDS.steps),
    moves: (recorded) =>
      recorded.kind === "words" && recorded.line.text === CONTROL_LABELS.also_under,
    to: "Steps' line of links under each step (part 6, f.1 E6, E7, H4)",
  },
  {
    // f.1 E3: "No size" on every row is "No estimate" in the track.
    carried: (reading) => reading.words.some((line) => line.text === PLAN_WORDS.no_estimate),
    moves: (recorded) =>
      recorded.kind === "words" && recorded.line.ids.includes("PLAN_WORDS.no_size"),
    to: "the track cell's words (part 6, f.1 E3)",
  },
  {
    // d.1 #16: "No decision shaped these statements" is "No decision" at a statement's end, or
    // once in the header where no statement has a decision.
    carried: (reading) =>
      reading.words.some((line) => line.text.startsWith(SPEC_WORDS.no_decision)) || reading.header,
    moves: (recorded) =>
      recorded.kind === "words" &&
      recorded.line.ids.some((id) => id.startsWith("EMPTY_STATE_LINES.spec_no_decision")),
    to: "a statement's end or the header (part 6, d.1 #16)",
  },
  {
    // d.1 #15 to #28: the decision cell beside a run of statements and its "because:" line, with
    // "informed by", the dash between the line's quote and who decided, and the "whole answer"
    // and "whole decision" links, are one line for each decision under the statement it shaped,
    // its parts a dot apart, its whole answer or text on the line's focus.
    carried: (reading) =>
      reading.words.some((line) =>
        [SPEC_WORDS.said_you, SPEC_WORDS.said_person, SPEC_WORDS.said_agent].some(
          (words) => words === line.text
        )
      ),
    moves: (recorded) =>
      recorded.kind === "words" &&
      (recorded.line.ids.includes("SPEC_WORDS.because") ||
        recorded.line.text === "—" ||
        [SPEC_WORDS.informed_by, SPEC_WORDS.whole_answer, SPEC_WORDS.whole_decision].some(
          (words) => recorded.line.text.replace(/^· | ›$/g, "") === words
        )),
    to: "a decision's line under its statement (part 6, d.1 #15 to #28)",
  },
  {
    // d.1 #23: "whole answer ›" and "whole decision ›" opened the decision's own address, as the
    // because line's quote and its "informed by" links did (d.1 #27, #28), which are parts of the
    // same line now (d.1 #15 to #28). That line's one link opens Decisions at the decision's
    // entry, where the decision is whole, with its place in Conversation one press on (part 5.2,
    // root R6, the architect's ruling 5): a link to a decision is carried where the page links its
    // entry in Decisions, and lost where it does not.
    carried: (reading, recorded) => {
      if (recorded.kind !== "link") return false;
      const moved = decisionsAddress(recorded.link.address);
      return reading.links.some((link) => link.address === moved);
    },
    moves: (recorded) =>
      recorded.kind === "link" && decisionsAddress(recorded.link.address) !== undefined,
    to: "the decision's entry in Decisions (part 6, d.1 #23)",
  },
  {
    // d.1 #7, #8, e.1 #6 to #12, f.1 D2, D5: the legends, the covered count, the commit and the
    // columns' heads go to the view's header, whose counts say what the rows are. The base drew
    // the heads in capitals, which the inventory recorded with no page word's id, so a head is
    // read by its words as well, whatever their case.
    carried: (reading) => reading.header,
    moves: (recorded) =>
      recorded.kind === "words" &&
      (recorded.line.ids.some((id) =>
        [
          "SPEC_WORDS.decided_by",
          "SPEC_WORDS.no_check",
          "VERIFICATION_WORDS.checks",
          "VERIFICATION_WORDS.commit",
          "VERIFICATION_WORDS.covered",
          "VERIFICATION_WORDS.latest_result",
          "PLAN_WORDS.serves",
        ].includes(id)
      ) ||
        [
          SPEC_WORDS.decided_by,
          VERIFICATION_WORDS.checks,
          VERIFICATION_WORDS.latest_result,
          PLAN_WORDS.serves,
          PLAN_WORDS.steps,
          // The base's head of the statements' column in Spec and in Verification.
          "statement",
        ].some((words) => words.toLowerCase() === recorded.line.text.toLowerCase())),
    to: "the view's header (part 6, d.1 #7, #8, e.1 #6 to #12, f.1 D2, D5)",
  },
  {
    // a.2 `NARROW_LEVELS`: the base folded a branch the frontier did not open, a row's "Unfold"
    // and its "N rows hidden inside"; every level is drawn now, so a folded row, its "Unfold"
    // and its count, the design's "N rows inside" (part 5.1), are one press away, a press on a
    // row's "Fold". A "Fold" that is gone from the page is no move, and still fails.
    carried: (reading) =>
      reading.controls.some(
        (entry) => entry.role === "button" && entry.name === CONTROL_LABELS.fold
      ) ||
      [
        ...reading.controls.map((entry) => entry.name),
        ...reading.words.map((line) => line.text),
      ].some((words) =>
        new RegExp(
          `^[\\d,]+ (?:${escaped(CONTROL_LABELS.folded_row)}|${escaped(CONTROL_LABELS.folded_rows)})$`
        ).test(words)
      ),
    moves: (recorded) =>
      recorded.kind === "control"
        ? recorded.control.role === "button" && recorded.control.name === CONTROL_LABELS.unfold
        : recorded.kind === "words" && /^[\d,]+ rows? hidden inside$/.test(recorded.line.text),
    to: "a folded row, one press on a row's Fold away (part 6, a.2)",
  },
  {
    // b.1, the view control's added words: "2 failing" on Verification's control is the count of
    // Failed in Verification's header, which draws the state's word beside its count.
    carried: (reading) =>
      reading.header && reading.words.some((line) => line.text === NODE_STATE_WORDS.check.failed),
    moves: (recorded) =>
      recorded.kind === "words" &&
      new RegExp(`^· [\\d,]+ ${ADDED_WORDS.failing}$`).test(said(recorded)),
    to: "Verification's header, its count of Failed (part 6, b.1)",
  },
  {
    // b.1: "6 to review" on Decisions' control is the "to review" of Decisions' header, which
    // counts each part of the view.
    carried: (reading) =>
      reading.header && reading.words.some((line) => line.text === FILTER_SIGNAL_WORDS.to_review),
    moves: (recorded) =>
      recorded.kind === "words" &&
      new RegExp(`^· [\\d,]+ ${escaped(FILTER_SIGNAL_WORDS.to_review)}$`).test(said(recorded)),
    to: 'Decisions\' header, its "to review" (part 6, b.1)',
  },
  {
    // b.1: "13 steps" on Plan's control is the "steps" of Plan's header, "33 steps · longest
    // chain 13".
    carried: (reading) =>
      reading.header && reading.words.some((line) => line.text === FILTER_SIGNAL_WORDS.steps),
    moves: (recorded) => recorded.kind === "words" && said(recorded) === FILTER_SIGNAL_WORDS.steps,
    to: 'Plan\'s header, its "steps" (part 6, b.1)',
  },
  {
    // b.1, root R37 version 194: "3 with new replies to you" on Threads' control is the line
    // Threads' view draws at its top (`threads/ThreadsView.tsx`), whose number is the control's.
    carried: (reading) =>
      reading.header && reading.words.some((line) => line.text === FILTER_SIGNAL_WORDS.new_replies),
    moves: (recorded) =>
      recorded.kind !== "link" &&
      new RegExp(`^(?:Threads [\\d,]+ )?${escaped(FILTER_SIGNAL_WORDS.new_replies)}$`).test(
        said(recorded)
      ),
    to: "Threads' header line (part 6, b.1; root R37, version 194)",
  },
];

/** `text` with each number in it - a count, a day's date, a decimal - read as any number: a count
 *  is data that moves with the issue's state (what waits on the reader, the Inbox's unread), and
 *  no control or line of words is a different one for holding another number. */
function anyNumber(text: string): string {
  return text.replace(/\d+(?:[.,]\d+)*/g, "<n>");
}

/**
 * Every entry of `recorded` the page does not carry, each named with where it was recorded: a
 * control is carried where `reading` holds its role and its name, with its numbers read as any
 * number (`anyNumber`), so "Waiting on you (82)" is carried by "Waiting on you (81)", while
 * "7 earlier results" is still lost where the page draws no "N earlier results" at all; a
 * control's name keeps its case, so a control that is gone is lost whatever case it was named
 * in. A line of words is carried where `reading` holds the same words, its numbers read as any
 * number and its letters compared with no regard to their case, which is a style: the base drew
 * the pane's headings "CONTENTS" and "IN SHORT" in capitals by a `text-transform`, which
 * `innerText` returns, and the build draws the same words, "Contents" and "In short", on its
 * sections' heading lines. A link is carried where `reading` holds a link to the same address,
 * whatever its name says now. And each of them is carried where a move of part 6 that names it
 * finds its place drawn.
 */
export function notCarried(
  recorded: StateInventory,
  reading: PageReading,
  where: string
): string[] {
  const controls = new Set(reading.controls.map((entry) => anyNumber(controlKey(entry))));
  const addresses = new Set(reading.links.map((link) => link.address));
  const words = new Set(reading.words.map((line) => anyNumber(line.text).toLowerCase()));
  const moved = (entry: Recorded) =>
    PART_SIX_MOVES.some((move) => move.moves(entry) && move.carried(reading, entry));
  return [
    ...recorded.controls
      .filter(
        (control) =>
          !controls.has(anyNumber(controlKey(control))) && !moved({ control, kind: "control" })
      )
      .map((control) => `${where}: ${controlKey(control)}`),
    ...recorded.links
      .filter((link) => !addresses.has(link.address) && !moved({ kind: "link", link }))
      .map((link) => `${where}: ${linkKey(link)}`),
    ...recorded.words
      .filter(
        (line) => !words.has(anyNumber(line.text).toLowerCase()) && !moved({ kind: "words", line })
      )
      .map(
        (line) =>
          `${where}: the words "${line.text}"${line.ids.length === 0 ? "" : ` (${line.ids.join(", ")})`}`
      ),
  ];
}

// ---------------------------------------------------------------------------------------------
// The view row's counts, frame by frame (row A28; A5's cold-load read).

/** One control of the view row in one frame: a view control (a child of the row's
 *  `[data-testid="issue-presets"]`: the row of seven's toggles, or the one control below 1280 px)
 *  or another control of the row (Outline, Filter, Keys). */
export interface RowControl {
  readonly height: number;
  readonly kind: "other" | "view";
  readonly left: number;
  /** The widest stretch of its box, in px, that no word, shape or padding of its own holds: the
   *  room a `min-width` or a grown box leaves empty, and the element that leaves it. */
  readonly room: number;
  readonly roomAt: string;
  readonly top: number;
  readonly width: number;
  /** The words it draws, each text node trimmed, left to right: its name, then its count and
   *  anything after it. */
  readonly words: readonly string[];
  /** The left edge of its first word and the right edge of its last. */
  readonly wordsLeft: number;
  readonly wordsRight: number;
}

/** The view row as one frame drew it (`recordViewRow`). */
export interface RowFrame {
  /** The frame's number, from 1 at the document's first animation frame. */
  readonly at: number;
  readonly controls: readonly RowControl[];
  /** Whether the page's typeface ("Dispatch Inter") has arrived. */
  readonly fonts: boolean;
  /** The height the row's band publishes (`--issue-view-row-height`), null while no band is
   *  drawn. */
  readonly height: number | null;
  /** The rows the view's body draws, the issue's own row and Plan's chart rows aside. */
  readonly rows: number;
  /** When the recorder read the frame, in ms from the navigation's start: `performance.now()` at
   *  its animation frame. A frame kept only where it differs carries the time of the frame that
   *  first drew its state, and so does a frame `framesFrom` moves to a later number. */
  readonly time: number;
  readonly window: { readonly height: number; readonly width: number };
}

/** What the recorder keeps: each frame that differs from the one before it, and the marks a row
 *  put between frames. */
export interface RowRecord {
  readonly frames: readonly RowFrame[];
  readonly marks: readonly { readonly at: number; readonly label: string }[];
}

declare global {
  interface Window {
    /** The frames the view row drew since the document loaded (`recordViewRow`). */
    __rowRecord?: {
      readonly frames: RowFrame[];
      readonly marks: { at: number; label: string }[];
      now(): number;
    };
    __markRow?: (label: string) => void;
  }
}

/** The recorder, run in the page before its scripts: at every animation frame it reads the view
 *  row (each control's box and words, the band's height, whether the view drew its rows, whether
 *  the typeface has arrived) and keeps the frame, with its number and its time, where it differs
 *  from the one before; the time is no part of what differs. It is written to be serialized: it
 *  holds no name of this module. */
function recordRowFramesInPage(): void {
  if (window.top !== window) return;
  const frames: RowFrame[] = [];
  const marks: { at: number; label: string }[] = [];
  let number = 0;
  window.__rowRecord = { frames, marks, now: () => number };
  window.__markRow = (label: string) => {
    marks.push({ at: number, label });
  };
  const round = (value: number) => Math.round(value * 100) / 100;
  const wordsOf = (root: Element) => {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    const words: string[] = [];
    let left = Number.POSITIVE_INFINITY;
    let right = Number.NEGATIVE_INFINITY;
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const text = node.textContent ?? "";
      const trimmed = text.trim();
      const parent = node.parentElement;
      if (
        trimmed === "" ||
        parent === null ||
        !parent.checkVisibility({ visibilityProperty: true })
      )
        continue;
      const range = document.createRange();
      range.setStart(node, text.indexOf(trimmed));
      range.setEnd(node, text.indexOf(trimmed) + trimmed.length);
      const box = range.getBoundingClientRect();
      words.push(trimmed.replace(/\s+/g, " "));
      left = Math.min(left, box.left);
      right = Math.max(right, box.right);
    }
    return { left, right, words };
  };
  // The boxes an element holds: its words and its child elements', a child drawn at no size
  // none, and a `display: contents` child's own.
  const piecesOf = (element: Element): DOMRect[] => {
    const pieces: DOMRect[] = [];
    for (const node of element.childNodes) {
      if (node.nodeType === Node.TEXT_NODE) {
        const text = node.textContent ?? "";
        const trimmed = text.trim();
        if (trimmed === "") continue;
        const range = document.createRange();
        range.setStart(node, text.indexOf(trimmed));
        range.setEnd(node, text.indexOf(trimmed) + trimmed.length);
        pieces.push(range.getBoundingClientRect());
      } else if (node instanceof Element) {
        const display = getComputedStyle(node).display;
        if (display === "none") continue;
        if (display === "contents") {
          pieces.push(...piecesOf(node));
          continue;
        }
        const box = node.getBoundingClientRect();
        if (box.width > 0 || box.height > 0) pieces.push(box);
      }
    }
    return pieces;
  };
  // The widest empty stretch inside `root`: an element's content box (its box less its padding
  // and border) beyond the hull of what it holds. An element that holds nothing and has a width
  // is all room. An inline element is its words; a shape (`svg`) is its own.
  const roomOf = (root: Element): { at: string; px: number } => {
    let worst = { at: "", px: 0 };
    const visit = (element: Element) => {
      if (element instanceof SVGElement) return;
      const style = getComputedStyle(element);
      if (style.display !== "none" && style.display !== "contents" && style.display !== "inline") {
        const box = element.getBoundingClientRect();
        const frame =
          Number.parseFloat(style.paddingLeft) +
          Number.parseFloat(style.paddingRight) +
          Number.parseFloat(style.borderLeftWidth) +
          Number.parseFloat(style.borderRightWidth);
        const pieces = piecesOf(element);
        const hull =
          pieces.length === 0
            ? 0
            : Math.max(...pieces.map((piece) => piece.right)) -
              Math.min(...pieces.map((piece) => piece.left));
        const room = box.width - frame - hull;
        if (room > worst.px) {
          const mark = [...element.attributes].find((one) => one.name.startsWith("data-"));
          worst = {
            at: `${element.tagName.toLowerCase()}${mark === undefined ? "" : `[${mark.name}]`}`,
            px: round(room),
          };
        }
      }
      for (const child of element.children) visit(child);
    };
    visit(root);
    return worst;
  };
  const controlOf = (root: Element, kind: "other" | "view") => {
    const box = root.getBoundingClientRect();
    const words = wordsOf(root);
    const room = roomOf(root);
    return {
      height: round(box.height),
      kind,
      left: round(box.left),
      room: room.px,
      roomAt: room.at,
      top: round(box.top),
      width: round(box.width),
      words: words.words,
      wordsLeft: words.words.length === 0 ? 0 : round(words.left),
      wordsRight: words.words.length === 0 ? 0 : round(words.right),
    };
  };
  const read = () => {
    const row = document.querySelector("[data-issue-page] [data-filter-row]");
    const property = document.documentElement.style.getPropertyValue("--issue-view-row-height");
    const roots: { kind: "other" | "view"; root: Element }[] = [];
    if (row !== null) {
      const presets = row.querySelector('[data-testid="issue-presets"]');
      for (const child of presets?.children ?? []) {
        if (child.checkVisibility()) {
          roots.push({ kind: "view", root: child });
        }
      }
      for (const control of row.querySelectorAll("button, a, input, select")) {
        if (
          (presets?.contains(control) ?? false) ||
          control.closest('[role="menu"], [role="dialog"], [hidden]') !== null ||
          !control.checkVisibility({ visibilityProperty: true })
        )
          continue;
        roots.push({ kind: "other", root: control });
      }
    }
    const face = [...document.fonts].find(
      (one) => one.family.replace(/["']/g, "") === "Dispatch Inter"
    );
    return {
      controls: roots
        .map(({ kind, root }) => controlOf(root, kind))
        .sort((a, b) => a.left - b.left),
      fonts: face?.status === "loaded",
      height: property === "" ? null : Number.parseFloat(property),
      rows: document.querySelectorAll(
        '[data-issue-page] [data-node-row]:not([data-node-type="issue"]), [data-issue-page] [data-plan-label]'
      ).length,
      window: { height: window.innerHeight, width: window.innerWidth },
    };
  };
  let last = "";
  const tick = () => {
    number += 1;
    const time = round(performance.now());
    const frame = read();
    const json = JSON.stringify(frame);
    if (json !== last) {
      last = json;
      frames.push({ at: number, time, ...frame });
    }
    requestAnimationFrame(tick);
  };
  requestAnimationFrame(tick);
}

/** Turns the recorder on for every document `page` loads from now: call it before the load whose
 *  frames a row reads. */
export async function recordViewRow(page: Page): Promise<void> {
  await page.addInitScript(recordRowFramesInPage);
}

/** Puts a mark between the frames drawn so far and the ones to come, so a row can read the state
 *  at an act and the frames after it. */
export function markViewRow(page: Page, label: string): Promise<void> {
  return page.evaluate((mark) => window.__markRow?.(mark), label);
}

/** The frames recorded once the page has drawn no different frame for `quiet` frames running (or,
 *  at the end of 600 frames, as they stand), and two reads a poll apart agree: a page still laying
 *  itself out records one. */
export function viewRowRecord(page: Page, quiet = 30): Promise<RowRecord> {
  return settledValue("the view row's frames", () =>
    page.evaluate(async (still) => {
      const record = window.__rowRecord;
      if (record === undefined) throw new Error("the view row's recorder was not turned on");
      for (let frames = 0; frames < 600; frames += 1) {
        const drawn = Promise.withResolvers<void>();
        requestAnimationFrame(() => drawn.resolve());
        await drawn.promise;
        if (record.now() - (record.frames.at(-1)?.at ?? 0) >= still) break;
      }
      // The frames and the marks alone: the frame counter grows between two reads, so a record
      // that held it would never read the same twice.
      return { frames: record.frames, marks: record.marks };
    }, quiet)
  );
}

/** Whether the row's band has stood, with the typeface arrived, for ten frames: the state a row
 *  that holds the page's reads waits for before it reads the frames. */
export function rowStood(page: Page): Promise<boolean> {
  return page.evaluate(() => {
    const record = window.__rowRecord;
    const band = record?.frames.find((frame) => frame.fonts && frame.height !== null);
    return record !== undefined && band !== undefined && record.now() >= band.at + 10;
  });
}

/** The newest frame recorded, once two reads a poll apart agree. */
export function lastRowFrame(page: Page): Promise<RowFrame | undefined> {
  return settledValue("the newest frame of the view row", () =>
    page.evaluate(() => window.__rowRecord?.frames.at(-1))
  );
}

/** Holds every request that matches `patterns` until the returned release is called, then lets
 *  it and every later one go on to the server. */
export async function holdReads(page: Page, patterns: readonly string[]): Promise<() => void> {
  const gate = Promise.withResolvers<void>();
  const hold = async (route: Route) => {
    await gate.promise;
    await route.fallback();
  };
  for (const pattern of patterns) await page.route(pattern, hold);
  return () => gate.resolve();
}

/** The frames `record` holds from the frame after the typeface arrived: the state in force at
 *  that frame, then each later frame that differs. Empty where the typeface never arrived. */
export function framesAfterTypeface(record: RowRecord): readonly RowFrame[] {
  const arrived = record.frames.find((frame) => frame.fonts);
  return arrived === undefined ? [] : framesFrom(record.frames, arrived.at + 1);
}

/** The state in force at frame `at`, then each later frame that differs. */
export function framesFrom(frames: readonly RowFrame[], at: number): readonly RowFrame[] {
  const inForce = [...frames].reverse().find((frame) => frame.at <= at);
  return [
    ...(inForce === undefined ? [] : [{ ...inForce, at }]),
    ...frames.filter((frame) => frame.at > at),
  ];
}

/** The frames from the mark `label`, as `framesFrom` reads them, the typeface long arrived. */
export function framesFromMark(record: RowRecord, label: string): readonly RowFrame[] {
  const mark = record.marks.find((one) => one.label === label);
  return mark === undefined ? [] : framesFrom(record.frames, mark.at);
}

/** A view control read as its name, its count where it draws one, and what stands after it. */
export function readViewControl(control: RowControl): {
  readonly added: readonly string[];
  readonly count: string | undefined;
  readonly name: string;
} {
  const [name = "", ...rest] = control.words;
  const counted = rest[0] !== undefined && /^\d[\d,]*$/.test(rest[0]);
  return { added: counted ? rest.slice(1) : rest, count: counted ? rest[0] : undefined, name };
}

/** The view controls of a frame, in order. */
export function viewControlsOf(frame: RowFrame): readonly RowControl[] {
  return frame.controls.filter((control) => control.kind === "view");
}

/** The controls' words in a frame, as one line, for a failure. */
export function wordsLine(frame: RowFrame): string {
  return JSON.stringify(frame.controls.map((control) => control.words.join(" ")));
}

/** The view row's boxes, in every frame of `frames` that holds a view control (design part 5,
 *  root R2 version 194): each view control draws its name and its count and no word more; no
 *  box holds room that no word of it, no shape and no padding of it holds; the words of each
 *  stand as far from the box's edges as the first control's do, so each box is its name and its
 *  count with the same padding, to 1 px; and the gaps between the view controls are equal, to
 *  1 px. A failure is named once, with the first frame that shows it. */
export function boxFailures(frames: readonly RowFrame[], where: string): string[] {
  const failures = new Map<string, number>();
  const say = (message: string, frame: RowFrame) => {
    if (!failures.has(message)) failures.set(message, frame.at);
  };
  const names: readonly string[] = Object.values(PRESET_NAMES);
  let reference: { left: number; right: number } | undefined;
  for (const frame of frames) {
    const controls = viewControlsOf(frame);
    for (const control of controls) {
      const { added, name } = readViewControl(control);
      const holds = control.words.join(" ");
      if (!names.includes(name)) {
        say(`${where}: a view control draws "${holds}", which starts with no view's name`, frame);
        continue;
      }
      if (added.length > 0) {
        say(
          `${where}: the ${name} control holds "${holds}": "${added.join(" ")}" is more than its name and its count, and stands in the view's own header`,
          frame
        );
      }
      if (control.room > 1) {
        say(
          `${where}: the ${name} control holds ${control.room} px of room that nothing of it fills, in its ${control.roomAt}`,
          frame
        );
      }
      const inset = {
        left: control.wordsLeft - control.left,
        right: control.left + control.width - control.wordsRight,
      };
      reference ??= inset;
      if (
        Math.abs(inset.left - reference.left) > 1 ||
        Math.abs(inset.right - reference.right) > 1
      ) {
        say(
          `${where}: the ${name} control's words stand ${Math.round(inset.left * 10) / 10} and ${Math.round(inset.right * 10) / 10} px from its box's edges, where the first control's stand ${Math.round(reference.left * 10) / 10} and ${Math.round(reference.right * 10) / 10}`,
          frame
        );
      }
    }
    const gaps = controls.slice(1).map((control, at) => {
      const before = controls[at];
      return before === undefined ? 0 : control.left - (before.left + before.width);
    });
    const [first = 0] = gaps;
    if (gaps.some((gap) => Math.abs(gap - first) > 1)) {
      say(
        `${where}: the gaps between the view controls are ${gaps.map((gap) => Math.round(gap * 10) / 10).join(", ")} px, not equal`,
        frame
      );
    }
  }
  return [...failures].map(([message, at]) => `${message} (from frame ${at})`);
}

/** The first frame of `frames` that holds a control, or undefined. */
export function firstDrawn(frames: readonly RowFrame[]): RowFrame | undefined {
  return frames.find((frame) => frame.controls.length > 0);
}

/** Fails where a left edge of the controls moves in a frame after `drawn`: no control of the
 *  row moves once the row has drawn, and each control keeps the words it had, but for
 *  `movable`'s, whose count may come after. The row holds the controls it drew. */
export function stillFailures(
  frames: readonly RowFrame[],
  drawn: RowFrame,
  where: string,
  movable: readonly string[] = []
): string[] {
  const failures = new Map<string, number>();
  for (const frame of frames.filter((one) => one.at > drawn.at)) {
    if (frame.controls.length !== drawn.controls.length) {
      failures.set(
        `${where}: the row drew ${wordsLine(drawn)} in frame ${drawn.at} and ${wordsLine(frame)} later`,
        frame.at
      );
      continue;
    }
    frame.controls.forEach((control, at) => {
      const was = drawn.controls[at];
      if (was === undefined) return;
      const name = was.words[0] ?? "a control";
      if (Math.abs(control.left - was.left) > 0.5) {
        failures.set(
          `${where}: the ${name} control's left edge moved from ${was.left} to ${control.left} px after the row drew in frame ${drawn.at}`,
          frame.at
        );
      }
      if (!movable.includes(name) && control.words.join(" ") !== was.words.join(" ")) {
        failures.set(
          `${where}: the ${name} control drew "${was.words.join(" ")}" in frame ${drawn.at} and "${control.words.join(" ")}" later`,
          frame.at
        );
      }
    });
  }
  return [...failures].map(([message, at]) => `${message} (in frame ${at})`);
}

/** The frames at which the controls' words change, among `frames` (the first is the state
 *  before). */
export function wordChanges(frames: readonly RowFrame[]): RowFrame[] {
  return frames.filter((frame, at) => {
    const before = frames[at - 1];
    return before !== undefined && wordsLine(before) !== wordsLine(frame);
  });
}

/** Fails unless the controls move as design part 5's table says after a count changes, read
 *  over `frames` (the first is the state before the change): at least one view control changes
 *  its width; no control before the first that changes moves; each control moves at most once;
 *  and each view control after the first that changes ends where the widths added before it put
 *  it, to 1 px, having moved once. The controls at the row's right end are held by it and move
 *  by nothing of the counts. */
export function moveFailures(frames: readonly RowFrame[], where: string): string[] {
  const first = frames[0];
  const last = frames.at(-1);
  if (first === undefined || last === undefined) return [`${where}: no frame was recorded`];
  if (frames.some((frame) => frame.controls.length !== first.controls.length)) {
    return [`${where}: the row held ${wordsLine(first)} and later ${wordsLine(last)}`];
  }
  const failures: string[] = [];
  const width = first.controls.map(
    (control, at) => (last.controls[at]?.width ?? 0) - control.width
  );
  const changed = width.findIndex((delta, at) => {
    return first.controls[at]?.kind === "view" && Math.abs(delta) > 1;
  });
  if (changed === -1) {
    failures.push(
      `${where}: no view control changed its width, the row went from ${wordsLine(first)} to ${wordsLine(last)}`
    );
  }
  first.controls.forEach((control, at) => {
    const name = control.words[0] ?? "a control";
    const moves = frames.filter((frame, index) => {
      const before = frames[index - 1];
      const now = frame.controls[at];
      const was = before?.controls[at];
      return was !== undefined && now !== undefined && Math.abs(now.left - was.left) > 0.5;
    }).length;
    const shift = (last.controls[at]?.left ?? control.left) - control.left;
    if (moves > 1) {
      failures.push(
        `${where}: the ${name} control moved ${moves} times after the change, in frames ${frames
          .filter((frame, index) => {
            const was = frames[index - 1]?.controls[at];
            const now = frame.controls[at];
            return was !== undefined && now !== undefined && Math.abs(now.left - was.left) > 0.5;
          })
          .map((frame) => frame.at)
          .join(", ")}`
      );
    }
    if (changed === -1) return;
    if (at <= changed && moves > 0) {
      failures.push(
        `${where}: the ${name} control moved by ${Math.round(shift * 10) / 10} px though no control before it changed its width`
      );
    }
    if (at > changed && control.kind === "view") {
      const expected = width.slice(0, at).reduce((sum, delta, index) => {
        return first.controls[index]?.kind === "view" ? sum + delta : sum;
      }, 0);
      if (Math.abs(shift - expected) > 1 || (Math.abs(expected) > 1 && moves !== 1)) {
        failures.push(
          `${where}: the ${name} control moved ${Math.round(shift * 10) / 10} px in ${moves} moves, where the widths added before it say ${Math.round(expected * 10) / 10} px in one`
        );
      }
    }
  });
  return failures;
}

/** The count the Threads view's header line draws ("N with new replies to you") in the page
 *  outside the view row, each line that matches by the smallest element that holds it. */
export function threadsHeaderCounts(page: Page): Promise<number[]> {
  return settledValue("Threads' header line", () =>
    page.evaluate(() => {
      const line = /^\s*(\d+) with new replies to you\s*$/;
      const matches = [...document.querySelectorAll("[data-issue-page] *")].filter(
        (element) =>
          element.closest("[data-filter-row]") === null && line.test(element.textContent ?? "")
      );
      return matches
        .filter((element) => !matches.some((other) => other !== element && element.contains(other)))
        .map((element) => Number(line.exec(element.textContent ?? "")?.[1]));
    })
  );
}

// ---------------------------------------------------------------------------------------------
// The first screen at a cold load and the acts, with the processor slowed (rows A29 and A30).
//
// The two rows read the same load record (`loadCold`) and hold different things, as this issue's
// architect ruled (dispatch://INFRA-6968, plan version 60):
// - A29 holds what the part is designed to meet, whatever `main` does: the load's layout shifts
//   sum to at most `LAYOUT_SHIFT_SUM`, no row of the first drawing moves or goes, the landing row
//   is in the viewport at the first drawing of the rows, the load ends with every row in the
//   document within `LOAD_BOUND_MS`, and `window.find` finds the last row's last word. It holds no
//   time of the first screen and no bound on a task.
// - A30 holds the times against the base: the first screen (`firstScreen`), the longest task after
//   the view row's first drawing (`longestTaskAfterRow`), Enter into the editor and each view
//   control's press, each no slower at the head than at the base.

/** How many times slower the processor runs in A29 and A30 (design part 8): CDP's
 *  `Emulation.setCPUThrottlingRate`. */
export const PROCESSOR_SLOWED = 4;

/** What A29 holds of a cold load's movement: its layout shifts sum to at most 0.1, and a row in
 *  the viewport at the first drawing keeps its top within 1 px. */
export const LAYOUT_SHIFT_SUM = 0.1;
export const ROW_STILL_PX = 1;

/** The load's own bound, in ms: `loadCold` waits this long for the load to end, with every row of
 *  the view in the document and the rows' count and the page's height unchanged for a second.
 *  A29 holds the load to it: a load still changing at the bound fails, naming what kept changing. */
export const LOAD_BOUND_MS = 120_000;

/** A30's (check `c-acts`) load-end wait, in ms (INFRA-1196's architect, through this issue's
 *  architect, 2026-12-04): slowed four times, Conversation's 24-row chunks still drew past
 *  `LOAD_BOUND_MS` (A30 at cbe49f5b reached 2,244 rows at 123.3 s and ended around 125 s), so
 *  `takeActs` passes this bound to `loadCold` while A29 keeps `LOAD_BOUND_MS`. It is also the
 *  bound of each step of `takeActs` before an act's press (Verification version 26, as this
 *  issue's architect read it): the presses of `z` (`unfoldMainOutline`) and the wait for the page
 *  to settle (`settleBeforeAct`) take what is left of it since the step began (`boundLeft`). */
export const ACTS_LOAD_BOUND_MS = 300_000;

/** Thrown by `loadCold` when the load does not end within its bound (`LOAD_BOUND_MS` or
 *  `ACTS_LOAD_BOUND_MS`), so `takeActs` can tell a load-end timeout apart from any other error. */
export class LoadTimeout extends Error {
  constructor(message: string, options?: ErrorOptions) {
    super(message, options);
    this.name = "LoadTimeout";
  }
}

/** Thrown by `settleBeforeAct` when the page has not settled within what is left of its step's
 *  `ACTS_LOAD_BOUND_MS`, so `takeActs` records it on the act as a timeout, as it does a
 *  `LoadTimeout`. */
export class SettleTimeout extends Error {
  constructor(message: string, options?: ErrorOptions) {
    super(message, options);
    this.name = "SettleTimeout";
  }
}

/** A thing the page drew: the frame whose DOM first held it, as `performance.now()` read it (so
 *  in ms from the navigation's start), and the frame after that one, which had it on the screen,
 *  null until that frame has come. A frame's DOM is read at its animation frame's callback,
 *  before the browser styles, lays out and paints it, so the frame after is the first that is
 *  known to have been drawn: the implementer's readings of the first frame (`58fcc420`: 3.3 to
 *  3.6 s on the preview's copy, against `main`'s 0.5 to 1.4 s) are the time of that frame. */
export interface Drawn {
  readonly onScreen: number | null;
  readonly seen: number;
}

/** A row of the view that stood in the viewport at the first drawing, with its top then. */
export interface DrawnRow {
  readonly id: string;
  readonly top: number;
}

/** One change of the view row's visible words: the row's words as they stood from the frame whose
 *  DOM first held them (`seen`), `onScreen` the frame after. */
export interface DrawnWords extends Drawn {
  readonly words: string;
}

/** One change of the rows' count or the document's height, which `trail` keeps the last of: the
 *  frame whose tick saw it, as `performance.now()` read it. Observers keep the count and the
 *  height as the DOM and the layout change, and no frame asks the document for them: that read
 *  was itself a long task on the views seed (see `recordActsInPage`). */
export interface RowsChange {
  readonly at: number;
  readonly height: number;
  readonly rows: number;
}

/** What the recorder says of a load that has not ended (`loadCold`): the time of the read, the
 *  view's rows and the document's height as the observers last had them (neither is asked of the
 *  document at the read), whether an outline still carries `ROWS_PENDING`, and the last changes
 *  of the rows' count and the height. */
export interface LoadTrail {
  readonly at: number;
  readonly changes: readonly RowsChange[];
  readonly height: number;
  readonly pending: boolean;
  readonly rows: number;
}

/** What one document recorded of its own load (`recordActs`), each time in ms from the
 *  navigation's start. */
export interface LoadRecord {
  /** The view row's first drawing: the first frame whose DOM held a control of it. A30's longest
   *  task is the longest one that starts after its `seen` (`longestTaskAfterRow`). */
  readonly controls: Drawn | null;
  /** The view row's controls and the view's first rows in the viewport, in one frame: the frame
   *  whose rows A29 holds in place (`moved`, `gone`) and the landing row's place
   *  (`landingFailures`). It is no reading of the first screen: that is `firstScreen`'s. */
  readonly drawn: (Drawn & { readonly rows: readonly DrawnRow[]; readonly scrollY: number }) | null;
  /** Each row of `drawn` that has left the document since. */
  readonly gone: readonly { readonly at: number; readonly id: string }[];
  /** Every `longtask` entry of the load. */
  readonly longTasks: readonly { readonly duration: number; readonly start: number }[];
  /** Each row of `drawn` whose top moved by more than `ROW_STILL_PX` since, once. */
  readonly moved: readonly {
    readonly at: number;
    readonly from: number;
    readonly id: string;
    /** The document's scroll when the row was read away from its place, beside `drawn`'s: a
     *  failure says whether the page scrolled or what stood above the row grew. */
    readonly scrollY: number;
    readonly to: number;
  }[];
  /** Whether an outline still carried `ROWS_PENDING` once the load had ended: rows still to come
   *  (A29 fails it). The base on `main` has no such mark, so it reads false there. */
  readonly pending: boolean;
  /** The view row's visible words at each frame of the load, each change kept. The last is the
   *  words as they finally stand (`firstScreen`). Empty where the document never held the row. */
  readonly rowWords: readonly DrawnWords[];
  /** The view's first rows in the viewport, whatever the view row drew. */
  readonly rows: Drawn | null;
  /** Every `layout-shift` entry without recent input. */
  readonly shifts: readonly { readonly at: number; readonly value: number }[];
  /** The view the document's address names. */
  readonly view: string;
}

/** The load's first screen, as A30 reads it at the base and at the head alike: the time on the
 *  screen of the first frame that holds the view's first rows in the viewport (`rows`) and the
 *  view row's words as they finally stand (the last of `rowWords`). `main`'s earlier frame holds
 *  rows with no counts and its view row moves after it, so this is the moment its rows and its
 *  counts both stand; where the row draws no count (the head at 390 px) it is the rows' frame with
 *  the row's final words. Undefined where the view's first rows were never in the viewport, where
 *  the row drew no word, or where that frame had not come. */
export function firstScreen(record: LoadRecord): number | undefined {
  const { rows } = record;
  const words = record.rowWords.at(-1);
  if (rows === null || words === undefined) return undefined;
  return (words.seen <= rows.seen ? rows.onScreen : words.onScreen) ?? undefined;
}

/** The longest `longtask` that starts after the view row's first drawing (`controls.seen`): that
 *  frame's own style, layout and paint is one task with the callback that read it, which starts no
 *  later than `seen`, so a task that starts after it is one the page ran once the row was drawn,
 *  the first chunk of later rows included. 0 where none starts after it; undefined where the view
 *  row drew no control. */
export function longestTaskAfterRow(record: LoadRecord): number | undefined {
  const { controls } = record;
  if (controls === null) return undefined;
  return record.longTasks.reduce(
    (longest, task) => (task.start > controls.seen ? Math.max(longest, task.duration) : longest),
    0
  );
}

/** One act the reader makes, as the page saw it. `start` is the time of the press's `click` or of
 *  the Enter's `keydown`, as the event's own timestamp says, so a page too busy to hear the act
 *  at once is held to that wait. A press reads `onScreen` (the frame after the first that held the
 *  target view's first rows in the viewport), Enter reads `end` (the editor's `focusin`). */
export interface ActRecord {
  readonly end: number | null;
  readonly onScreen: number | null;
  readonly seen: number | null;
  readonly start: number | null;
}

/** What `window.find` answered for the last row's last word, searched backwards from the
 *  document's end: the word, whether it was found, whether the selection's anchor stands inside
 *  the last row, and where the anchor stood if it did not. */
export interface FindReading {
  readonly at: string | null;
  readonly found: boolean;
  readonly inside: boolean;
  readonly word: string | null;
}

/** The browser's find-in-page as a script calls it, which the DOM typings leave out: the word,
 *  whether the case matters, whether it searches backwards, wraps around, takes whole words only,
 *  searches frames and shows its dialog. */
interface WindowWithFind extends Window {
  find(
    word: string,
    caseSensitive: boolean,
    backwards: boolean,
    wrapAround: boolean,
    wholeWord: boolean,
    searchInFrames: boolean,
    showDialog: boolean
  ): boolean;
}

/** How long the page has stood still, as the recorder reads it before an act's press
 *  (`settleBeforeAct`): the ms since the view's rows' count or the document's height last changed
 *  (`rows`), the ms since the last long task ended (`longTask`), and whether the rows' count is
 *  known (`counted`: false while the observer has asked the next frame to count again). */
interface Stillness {
  readonly counted: boolean;
  readonly longTask: number;
  readonly rows: number;
}

/** What the recorder offers the row, inside the page. */
interface ActsInPage {
  act(): ActRecord | null;
  arm(kind: "enter" | "press", target: string): void;
  done(): boolean;
  ended(ms: number): boolean;
  find(): FindReading;
  load(rowsPending: string): LoadRecord;
  still(): Stillness;
  stop(): void;
  trail(rowsPending: string): LoadTrail;
}

declare global {
  interface Window {
    /** The recorder of A29 and A30 (`recordActs`). */
    __acts?: ActsInPage;
  }
}

/**
 * The recorder of A29 and A30, run in the page before its scripts, so its clock is the
 * navigation's: at every animation frame it reads where the load stands and keeps the first
 * frame of each thing the rows time. It is written to be serialized: it holds no name of this
 * module, so the name of the attribute that marks rows to come is its argument (`recordActs`).
 *
 * - The view's rows are the nodes the view draws, by the body each view draws them in, which the
 *   base and the build both mark; Conversation's are the outline's rows that stand in no view's
 *   body, and Threads' the list's rows. The view row's controls are as the row's own recorder
 *   (`recordViewRow`) takes them. A row is in the viewport where the browser's own hit test finds
 *   it, or a row inside it, at a point down the middle of the column, every 8 px from the view
 *   row's foot to the screen's foot. Threads' point is down the middle of its list
 *   (`[data-thread-list]`), since at 1440 px its view holds two columns, the list and the reader,
 *   and the column's middle can fall on the reader. The recorder asks the box of a row only for a
 *   row it has found there, and otherwise that of the column or of the list, which hold them.
 * - The view row's words are read at each frame while the load is open: the text of the text
 *   nodes under the row whose parent element is visible and stands in no menu, dialog or hidden
 *   element, joined with single spaces. Each change is kept, as the other moments are
 *   (`rowWords`).
 * - `longtask` and `layout-shift` entries are read as the browser reports them, `buffered`.
 * - An act is armed by the row (`arm`) just before it presses: a press takes the time of the
 *   last `click` it hears, since below 1280 px the view control is a menu whose first press
 *   opens it, and reads the frame after the one that held the target view's first rows in the
 *   viewport; Enter takes its own `keydown` and the editor's `focusin`.
 * - `ended(ms)` says, for a load, that nothing of the view's rows, the document's height or the
 *   main thread has changed for `ms`, that the view's first rows have been drawn (or that the load
 *   has run 30 s without them) and that no outline carries the mark of rows to come
 *   (`pendingAttribute`). `still()` says, before an act's press, how long it has been since the
 *   view's rows' count or the document's height last changed and since the last long task ended.
 *   The load's own `longtask` observer ends with the load (`stop`), so `still` reads the main
 *   thread through an observer of its own, which nothing stops, and takes what it holds that the
 *   browser has not handed it yet (`takeRecords`). A `longtask` entry sets the time of the last
 *   change of a load, so the recorder's own work must stay small: on the views seed (2,244 rows)
 *   with the processor slowed four times, a `querySelectorAll` of the rows over the whole
 *   document at every frame took 300 to 540 ms, so every frame was a long task and the load never
 *   ended. So no frame asks the document for the count or the height, or for the mark. A
 *   `MutationObserver` on the document keeps the count: it adds the rows that each added node
 *   holds, and a removed row, or a change of the view, asks for one whole recount at the next
 *   frame. The same observer keeps the count of the elements that carry the mark: it takes the
 *   attribute's changes (`attributeFilter`), adds the marks that each added node holds, and asks
 *   for the recount when a removed node held one. A `ResizeObserver` on the root element reads
 *   the height in its callback, which runs after the browser's layout, so the read forces none. A
 *   still page then makes no query of the document, no layout read and no long task of its own.
 * - `trail` is what a load that does not end shows of what kept it from ending: the last 20
 *   changes of the view's rows' count and of the document's height, each with its time, and
 *   whether an outline still carries the mark of rows to come, which the caller names. That
 *   read, and `load`'s `pending`, ask the document once, when the load has been stopped or has
 *   run to its bound, and not the count that `ended` reads: they are the check on that count.
 * - `find` is the browser's own find-in-page over the last row's last drawn word.
 */
function recordActsInPage(pendingAttribute: string): void {
  if (window.top !== window) return;
  const MARKED = `[${pendingAttribute}]`;
  const GIVE_UP = 30_000;
  const TRAIL = 20;
  const BODIES =
    "[data-spec-body], [data-verification-body], [data-plan-body], [data-decisions-body]";
  const ROWS: Record<string, string> = {
    conversation: `[data-testid="issue-column"] [data-node-row]:not([data-node-type="issue"]):not(:is(${BODIES}) *)`,
    decisions: "[data-decisions-body] [data-node-row]",
    plan: "[data-plan-chart] [data-node-row]",
    spec: "[data-spec-body] [data-node-row]",
    threads: "[data-thread-list] [data-thread-row]",
    verification: "[data-verification-body] [data-node-row]",
  };
  const round = (value: number) => Math.round(value * 10) / 10;
  const viewOf = () => location.pathname.split("/")[3] ?? "conversation";
  const rowsInViewport = (view: string): HTMLElement[] => {
    const selector = ROWS[view];
    const column = document.querySelector('[data-testid="issue-column"]');
    const list = view === "threads" ? document.querySelector("[data-thread-list]") : null;
    const within = list ?? column;
    if (selector === undefined || within === null) return [];
    const band =
      document.querySelector("[data-issue-page] [data-filter-row]")?.getBoundingClientRect()
        .bottom ?? 0;
    const box = within.getBoundingClientRect();
    const found = new Set<HTMLElement>();
    for (let y = Math.max(band, 0) + 1; y < window.innerHeight; y += 8) {
      let row = document
        .elementFromPoint(box.left + box.width / 2, y)
        ?.closest<HTMLElement>(selector);
      while (row !== null && row !== undefined) {
        found.add(row);
        row = row.parentElement?.closest<HTMLElement>(selector);
      }
    }
    return [...found];
  };
  const controlsDrawn = () => {
    const row = document.querySelector("[data-issue-page] [data-filter-row]");
    if (row === null) return false;
    for (const control of row.querySelectorAll("button, a, input, select")) {
      if (
        control.closest('[role="menu"], [role="dialog"], [hidden]') === null &&
        control.checkVisibility({ visibilityProperty: true })
      ) {
        return true;
      }
    }
    return false;
  };
  const rowWordsNow = (): string | null => {
    const row = document.querySelector("[data-issue-page] [data-filter-row]");
    if (row === null) return null;
    const words: string[] = [];
    const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const text = (node.textContent ?? "").replace(/\s+/g, " ").trim();
      const parent = node.parentElement;
      if (
        text !== "" &&
        parent !== null &&
        parent.closest('[role="menu"], [role="dialog"], [hidden]') === null &&
        parent.checkVisibility({ visibilityProperty: true })
      ) {
        words.push(text);
      }
    }
    return words.join(" ");
  };

  type Moment = { onScreen: number | null; seen: number };
  const load = {
    controls: null as Moment | null,
    drawn: null as (Moment & { rows: { id: string; top: number }[]; scrollY: number }) | null,
    gone: [] as { at: number; id: string }[],
    longTasks: [] as { duration: number; start: number }[],
    moved: [] as { at: number; from: number; id: string; scrollY: number; to: number }[],
    rows: null as Moment | null,
    rowWords: [] as { onScreen: number | null; seen: number; words: string }[],
    shifts: [] as { at: number; value: number }[],
    view: viewOf(),
  };
  let tracking: { element: HTMLElement; gone: boolean; id: string; moved: boolean; top: number }[] =
    [];
  let act: {
    end: number | null;
    kind: "enter" | "press";
    onScreen: number | null;
    seen: number | null;
    start: number | null;
    target: string;
  } | null = null;
  let loadOpen = true;
  let changedAt = 0;
  // When the view's rows' count or the document's height last changed, which `still` reads apart
  // from the long tasks that `changedAt` also takes while the load is open.
  let rowsChangedAt = 0;
  let rowCount = -1;
  let carriers = 0;
  let height = -1;
  let counted: string | null = null;
  let recount = true;
  let watching = false;
  const pending: ((at: number) => void)[] = [];
  const trail: { at: number; height: number; rows: number }[] = [];

  const observers: { observer: PerformanceObserver; take: (entry: PerformanceEntry) => void }[] =
    [];
  const observe = (type: string, take: (entry: PerformanceEntry) => void) => {
    if (!PerformanceObserver.supportedEntryTypes.includes(type)) {
      throw new Error(`this browser reports no ${type} entries`);
    }
    const observer = new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) take(entry);
    });
    observer.observe({ buffered: true, type });
    observers.push({ observer, take });
  };
  observe("longtask", (entry) => {
    changedAt = Math.max(changedAt, round(entry.startTime + entry.duration));
    if (loadOpen) {
      load.longTasks.push({ duration: round(entry.duration), start: round(entry.startTime) });
    }
  });
  observe("layout-shift", (entry) => {
    const shift = entry as PerformanceEntry & { hadRecentInput: boolean; value: number };
    if (loadOpen && !shift.hadRecentInput) {
      load.shifts.push({ at: round(entry.startTime), value: shift.value });
    }
  });
  // The end of the last long task the page ran, for `still`: an observer of its own, which `stop`
  // does not take out, since the wait before an act's press reads the main thread after the load.
  let longTaskEnd = 0;
  const longTaskEnded = (entry: PerformanceEntry) => {
    longTaskEnd = Math.max(longTaskEnd, entry.startTime + entry.duration);
  };
  const mainThread = new PerformanceObserver((list) => {
    for (const entry of list.getEntries()) longTaskEnded(entry);
  });
  mainThread.observe({ buffered: true, type: "longtask" });

  // The count of the view's rows `counted` names and the count of the elements that carry the mark
  // of rows to come (`carriers`), kept as nodes and attributes change: each added node adds the
  // rows it holds and the marks it holds, once, even when an ancestor of it came in the same
  // batch (`matches` and `querySelectorAll` on its subtree); an element that gains or loses the
  // mark adds or takes one, unless it stands in a node added in the same batch, which counts it
  // as it is. A removed node that is or holds a row or the mark, or a view other than `counted`,
  // asks the next frame for a whole recount of both, and the observer does no more until then.
  const ANY_ROW = "[data-node-row], [data-thread-row]";
  const COUNTED = `${ANY_ROW}, ${MARKED}`;
  const insideAnother = (node: Element, nodes: Set<Element>) => {
    for (let up = node.parentElement; up !== null; up = up.parentElement) {
      if (nodes.has(up)) return true;
    }
    return false;
  };
  new MutationObserver((records) => {
    const view = viewOf();
    if (view !== counted) recount = true;
    if (recount) return;
    const selector = ROWS[view];
    const added = new Set<Element>();
    // Each element whose mark changed in the batch, with whether it carried the mark before the
    // batch's first change of it.
    const changed = new Map<Element, boolean>();
    for (const record of records) {
      if (record.type === "attributes") {
        if (record.target instanceof Element && !changed.has(record.target)) {
          changed.set(record.target, record.oldValue !== null);
        }
        continue;
      }
      for (const node of record.removedNodes) {
        if (node instanceof Element && (node.matches(COUNTED) || node.querySelector(COUNTED))) {
          recount = true;
          return;
        }
      }
      for (const node of record.addedNodes) {
        if (node instanceof Element) added.add(node);
      }
    }
    for (const [element, carried] of changed) {
      if (added.has(element) || insideAnother(element, added)) continue;
      carriers += (element.hasAttribute(pendingAttribute) ? 1 : 0) - (carried ? 1 : 0);
    }
    for (const node of added) {
      if (insideAnother(node, added)) continue;
      if (selector !== undefined) {
        rowCount += (node.matches(selector) ? 1 : 0) + node.querySelectorAll(selector).length;
      }
      carriers += (node.matches(MARKED) ? 1 : 0) + node.querySelectorAll(MARKED).length;
    }
  }).observe(document, {
    attributeFilter: [pendingAttribute],
    attributeOldValue: true,
    attributes: true,
    childList: true,
    subtree: true,
  });
  // The height, read in the callback, which runs after the frame's layout. The root element is
  // observed from the first frame that has one: there is none when this script runs.
  const resizes = new ResizeObserver(() => {
    height = Math.round(document.documentElement.scrollHeight);
  });

  window.addEventListener(
    "click",
    (event) => {
      if (act !== null && act.kind === "press" && act.onScreen === null) {
        act.start = round(event.timeStamp);
        act.seen = null;
      }
    },
    true
  );
  window.addEventListener(
    "keydown",
    (event) => {
      if (act !== null && act.kind === "enter" && act.start === null && event.key === "Enter") {
        act.start = round(event.timeStamp);
      }
    },
    true
  );
  window.addEventListener(
    "focusin",
    (event) => {
      const target = event.target;
      if (
        act !== null &&
        act.kind === "enter" &&
        act.start !== null &&
        act.end === null &&
        target instanceof Element &&
        target.matches('[contenteditable="true"]') &&
        target.closest(`[data-node-row][data-node-id="${CSS.escape(act.target)}"]`) !== null
      ) {
        act.end = round(event.timeStamp);
      }
    },
    true
  );

  const tick = () => {
    const now = round(performance.now());
    for (const done of pending.splice(0)) done(now);
    if (!watching && document.documentElement !== null) {
      resizes.observe(document.documentElement);
      watching = true;
    }
    const view = viewOf();
    if (recount || view !== counted) {
      const selector = ROWS[view];
      rowCount = selector === undefined ? 0 : document.querySelectorAll(selector).length;
      carriers = document.querySelectorAll(MARKED).length;
      counted = view;
      recount = false;
    }
    const last = trail.at(-1);
    if (last === undefined || last.rows !== rowCount || last.height !== height) {
      changedAt = now;
      rowsChangedAt = now;
      trail.push({ at: now, height, rows: rowCount });
      if (trail.length > TRAIL) trail.shift();
    }
    if (loadOpen) {
      if (load.controls === null && controlsDrawn()) {
        const moment: Moment = { onScreen: null, seen: now };
        load.controls = moment;
        pending.push((at) => {
          moment.onScreen = at;
        });
      }
      const words = rowWordsNow();
      if (words !== null && words !== load.rowWords.at(-1)?.words) {
        const moment = { onScreen: null as number | null, seen: now, words };
        load.rowWords.push(moment);
        pending.push((at) => {
          moment.onScreen = at;
        });
      }
      if (load.rows === null || load.drawn === null) {
        const inView = rowsInViewport(load.view);
        if (load.rows === null && inView.length > 0) {
          const moment: Moment = { onScreen: null, seen: now };
          load.rows = moment;
          pending.push((at) => {
            moment.onScreen = at;
          });
        }
        if (load.drawn === null && load.controls !== null && inView.length > 0) {
          tracking = inView.map((element) => ({
            element,
            gone: false,
            id: element.dataset.nodeId ?? element.dataset.threadRow ?? "",
            moved: false,
            top: round(element.getBoundingClientRect().top),
          }));
          const moment = {
            onScreen: null as number | null,
            rows: tracking.map(({ id, top }) => ({ id, top })),
            scrollY: round(window.scrollY),
            seen: now,
          };
          load.drawn = moment;
          pending.push((at) => {
            moment.onScreen = at;
          });
        }
      } else if (load.drawn.seen < now) {
        for (const row of tracking) {
          if (row.gone) continue;
          const element = row.element.isConnected
            ? row.element
            : document.querySelector<HTMLElement>(
                `[data-node-row][data-node-id="${CSS.escape(row.id)}"], [data-thread-row="${CSS.escape(row.id)}"]`
              );
          if (element === null) {
            row.gone = true;
            load.gone.push({ at: now, id: row.id });
            continue;
          }
          row.element = element;
          const top = round(element.getBoundingClientRect().top);
          if (!row.moved && Math.abs(top - row.top) > 1) {
            row.moved = true;
            load.moved.push({
              at: now,
              from: row.top,
              id: row.id,
              scrollY: round(window.scrollY),
              to: top,
            });
          }
        }
      }
    }
    // A press's hit tests (`rowsInViewport`, about a hundred `elementFromPoint` calls) run only once
    // the target view has drawn a row in the document: before that no row of it can be on the
    // screen, and each test over the view being left made every frame a long task, from the
    // press's first click (the menu's, below 1280 px) on, so the press's own click waited out the
    // rest of a frame of the recorder's (INFRA-6968's SPEC390-DIAG Job).
    const target = act === null ? undefined : ROWS[act.target];
    if (
      act !== null &&
      act.kind === "press" &&
      act.start !== null &&
      act.seen === null &&
      target !== undefined &&
      document.querySelector(target) !== null &&
      rowsInViewport(act.target).length > 0
    ) {
      const mine = act;
      mine.seen = now;
      pending.push((at) => {
        if (mine.seen === now && mine.onScreen === null) mine.onScreen = at;
      });
    }
    requestAnimationFrame(tick);
  };

  window.__acts = {
    act: () => (act === null ? null : structuredClone(act)),
    arm: (kind, target) => {
      act = { end: null, kind, onScreen: null, seen: null, start: null, target };
    },
    done: () => act !== null && (act.kind === "press" ? act.onScreen !== null : act.end !== null),
    // An outline that still carries the mark of rows to come keeps the load open, however long the
    // page has stood still: on the seed slowed four times, a load was read as ended with rows
    // still to come. A count that the observer has asked to redo is not known yet.
    ended: (ms) =>
      (load.rows !== null || performance.now() > GIVE_UP) &&
      performance.now() - changedAt >= ms &&
      !recount &&
      carriers === 0,
    find: () => {
      const selector = ROWS[viewOf()];
      const rows = selector === undefined ? null : document.querySelectorAll(selector);
      const last = rows?.item(rows.length - 1) ?? null;
      const none = { at: null, found: false, inside: false, word: null };
      if (last === null) return none;
      const walker = document.createTreeWalker(last, NodeFilter.SHOW_TEXT);
      let word: string | null = null;
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const text = (node.textContent ?? "").trim();
        if (text !== "" && node.parentElement?.checkVisibility({ visibilityProperty: true })) {
          word = text.split(/\s+/).at(-1) ?? null;
        }
      }
      const selection = window.getSelection();
      if (word === null || selection === null) return none;
      // The caret goes to the document's end, and the browser searches backwards from there.
      const end = document.createRange();
      end.selectNodeContents(document.body);
      end.collapse(false);
      selection.removeAllRanges();
      selection.addRange(end);
      const finder = window as unknown as WindowWithFind;
      const found = finder.find(word, true, true, false, false, false, false);
      const anchor = selection.anchorNode;
      const inside = found && anchor !== null && last.contains(anchor);
      const where = anchor instanceof Element ? anchor : (anchor?.parentElement ?? null);
      const row = where?.closest<HTMLElement>("[data-node-row]")?.dataset.nodeId;
      const tag = where === null ? null : where.tagName.toLowerCase();
      return {
        at: found && !inside ? (row ?? tag) : null,
        found,
        inside,
        word,
      };
    },
    load: (rowsPending) => ({
      ...structuredClone(load),
      pending: document.querySelector(rowsPending) !== null,
    }),
    // The main thread's observer hands over what the browser holds for it and has not delivered
    // yet, so a long task that ended just before this read is counted.
    still: () => {
      for (const entry of mainThread.takeRecords()) longTaskEnded(entry);
      const now = performance.now();
      return {
        counted: !recount,
        longTask: round(now - longTaskEnd),
        rows: round(now - rowsChangedAt),
      };
    },
    // The load's record is read once it is stopped, so its performance observers are taken out
    // with what they hold: on a page that stays busy, a long task after the load's end still came
    // in, and two reads a poll apart never agreed (`loadCold`). The observers of the rows' count
    // and the height stay, and so does the main thread's own, since `still` reads them after the
    // load.
    stop: () => {
      for (const { observer, take } of observers) {
        for (const entry of observer.takeRecords()) take(entry);
        observer.disconnect();
      }
      loadOpen = false;
    },
    trail: (rowsPending) => ({
      at: round(performance.now()),
      changes: structuredClone(trail),
      height,
      pending: document.querySelector(rowsPending) !== null,
      rows: rowCount,
    }),
  };
  requestAnimationFrame(tick);
}

/** Turns A29's and A30's recorder on for every document `page` loads from now: call it before the
 *  load whose record a row reads. The recorder holds no name of this module, so it is given the
 *  name of the attribute that marks an outline's rows to come (`ROWS_PENDING_ATTRIBUTE`). */
export async function recordActs(page: Page): Promise<void> {
  await page.addInitScript(recordActsInPage, ROWS_PENDING_ATTRIBUTE);
}

/**
 * Runs `body` with the page's processor slowed `PROCESSOR_SLOWED` times, on a CDP session of the
 * page that stays attached until `body` returns: an emulation override ends with the session that
 * set it. It is set before any navigation `body` makes, and holds across them.
 */
export async function withSlowedProcessor(page: Page, body: () => Promise<void>): Promise<void> {
  const session = await page.context().newCDPSession(page);
  try {
    await session.send("Emulation.setCPUThrottlingRate", { rate: PROCESSOR_SLOWED });
    await body();
  } finally {
    await session.detach();
  }
}

/** How long the page stands still before an act's press (Verification version 26): no change of
 *  the view's rows' count or the document's height, and no long task, for the last second. */
export const SETTLED_MS = 1_000;

/** What is left, in ms, of `ACTS_LOAD_BOUND_MS` since `since` (`Date.now()` at the start of a step
 *  of `takeActs`: an act's load, or a press's step in the chain), and at least 1, since Playwright
 *  reads a bound of 0 as none. */
function boundLeft(since: number): number {
  return Math.max(ACTS_LOAD_BOUND_MS - (Date.now() - since), 1);
}

/**
 * Waits, before an act's press, until the page has settled (Verification version 26), on both
 * builds, after the load and after any presses of `z`: its reads have gone quiet and the outline
 * has drawn every row, as `settleAfter` reads them (nothing in flight for `LOAD_QUIET_MS`, as
 * `expectLoadSettled` reads it, and no outline the reader sees carrying `ROWS_PENDING`, as
 * `expectRowsDrawn` reads it), the view's rows' count and the document's height have not changed
 * for `SETTLED_MS`, and no long task has ended in the last `SETTLED_MS` (the recorder's `still`,
 * whose observer of `longtask` entries outlives the load). So no work left from the load or from
 * `z` is timed into the act on one build. `traffic` watches from the start of the step, before its
 * load or before the press that ended the step before, so every read the step sent counts.
 *
 * Its bound is what is left of `ACTS_LOAD_BOUND_MS` (300 s) since `since`, the start of the step
 * (`boundLeft`), as this issue's architect read version 26: the wait counts inside the sample's
 * 300 s. Where it reaches that bound it throws `SettleTimeout`, naming `what` and what last kept
 * the page from settling, which `takeActs` records on the act as a timeout (`sampleTimeout`).
 */
export async function settleBeforeAct(
  page: Page,
  traffic: ApiRequests,
  since: number,
  what: string
): Promise<void> {
  const bound = boundLeft(since);
  let moving = "the page was never read";
  try {
    await expect
      .poll(
        async () => {
          if (!traffic.quietFor(LOAD_QUIET_MS)) {
            moving = `a read was in flight within the last ${LOAD_QUIET_MS} ms`;
            return false;
          }
          if ((await page.locator(ROWS_PENDING).filter({ visible: true }).count()) > 0) {
            moving = "an outline was still drawing the rest of its rows in chunks";
            return false;
          }
          const still = await page.evaluate(() => {
            if (window.__acts === undefined) throw new Error("the acts recorder was not turned on");
            return window.__acts.still();
          });
          moving = still.counted
            ? `the view's rows or the document's height had changed ${still.rows} ms before, and the last long task had ended ${still.longTask} ms before`
            : "the view's rows were still to be counted again";
          return still.counted && still.rows >= SETTLED_MS && still.longTask >= SETTLED_MS;
        },
        { intervals: [100, 250, 500], message: `${what}: the page never settled`, timeout: bound }
      )
      .toBe(true);
  } catch (error) {
    // Only the wait that ran to its bound is a timeout; an error the poll's read threw before it
    // (the recorder off, the page gone) fails the sample.
    if (Date.now() - since < ACTS_LOAD_BOUND_MS) throw error;
    throw new SettleTimeout(
      `${what}: the page did not settle within ${bound} ms, what was left of ${ACTS_LOAD_BOUND_MS} ms since the step began: ${moving}`,
      { cause: error }
    );
  }
}

/**
 * One cold load of `path`, as A29 and A30 read it: the document before it is dropped
 * (`about:blank`), the navigation starts, and the record is read once the page's reads have gone
 * quiet and its first rows have been drawn and stood for a second (`ended`): the load's end, with
 * every row drawn, within `boundMs` (`LOAD_BOUND_MS` where none is given; A30 passes
 * `ACTS_LOAD_BOUND_MS`). The row's own chunks, if the page draws them in chunks, are inside that
 * wait; the record says whether any outline still carries `ROWS_PENDING` once it has ended
 * (`pending`), which the base on `main` never does. A load that does not end within the bound
 * throws `LoadTimeout` naming the path, the bound, the rows' count and the height, whether an
 * outline still carries `ROWS_PENDING`, and the last changes of the rows' count and the height
 * (`trail`).
 */
export async function loadCold(
  page: Page,
  path: string,
  boundMs = LOAD_BOUND_MS
): Promise<LoadRecord> {
  await page.goto("about:blank");
  const traffic = watchApiRequests(page);
  await page.goto(path);
  await expectLoadSettled(traffic);
  try {
    await expect
      .poll(
        () =>
          page.evaluate(() => {
            if (window.__acts === undefined) throw new Error("the acts recorder was not turned on");
            return window.__acts.ended(1_000);
          }),
        {
          intervals: [100, 250, 500],
          message: `${path} never ended its load: its rows kept changing, or none were drawn`,
          timeout: boundMs,
        }
      )
      .toBe(true);
  } catch (error) {
    // This read fills the words of the error that follows and no later step branches on it, so
    // the instant it is read at is safe: it is the page as the bound found it.
    const standing = await page.evaluate((rowsPending) => {
      if (window.__acts === undefined) throw new Error("the acts recorder was not turned on");
      return window.__acts.trail(rowsPending);
    }, ROWS_PENDING);
    const changes = standing.changes
      .map((change) => `${change.rows} rows, ${change.height} px at ${change.at} ms`)
      .join("; ");
    throw new LoadTimeout(
      `${path} never ended its load within ${boundMs} ms: its rows kept changing, or none were drawn. At ${standing.at} ms the view held ${standing.rows} rows and the document stood ${standing.height} px tall; ${standing.pending ? "an outline still carries" : "no outline carries"} ${ROWS_PENDING}. The last ${standing.changes.length} changes of the rows' count and the height: ${changes === "" ? "none" : changes}`,
      { cause: error }
    );
  }
  await page.evaluate(() => {
    if (window.__acts === undefined) throw new Error("the acts recorder was not turned on");
    window.__acts.stop();
  });
  // The record is frozen once stopped (`stop` takes the observers out and closes the load), so
  // one read is the record: on a page slowed four times that stays busy past the load's end, a
  // second read did not come within a poll's 15 s, and two reads a poll apart never agreed. The
  // mark of rows to come is read in that one read, once the load has ended.
  return page.evaluate((rowsPending) => {
    if (window.__acts === undefined) throw new Error("the acts recorder was not turned on");
    return window.__acts.load(rowsPending);
  }, ROWS_PENDING);
}

/** `window.find` of the last row's last word, searched backwards from the document's end. It is
 *  read once the load has ended (`loadCold`: every row drawn and the rows' count and the page's
 *  height unchanged for a second), so one read is the reading, as `loadCold`'s record is. */
export function findLastWord(page: Page): Promise<FindReading> {
  return page.evaluate(() => {
    if (window.__acts === undefined) throw new Error("the acts recorder was not turned on");
    return window.__acts.find();
  });
}

/** Arms the recorder for an act the row makes next: `press` of the view control that takes the
 *  page to the view `target`, or `enter` on the row of node `target`. */
export function armAct(page: Page, kind: "enter" | "press", target: string): Promise<void> {
  return page.evaluate(
    ({ kind, target }) => {
      if (window.__acts === undefined) throw new Error("the acts recorder was not turned on");
      window.__acts.arm(kind, target);
    },
    { kind, target }
  );
}

/** The armed act, once the page has answered it (the target view's first rows on the screen, or
 *  the editor's focus); `what` names the act and the size for a failure. */
export async function actReading(page: Page, what: string): Promise<ActRecord> {
  await expect
    .poll(
      () =>
        page.evaluate(() => {
          if (window.__acts === undefined) throw new Error("the acts recorder was not turned on");
          return window.__acts.done();
        }),
      {
        intervals: [100, 250, 500],
        message: `the page never answered ${what}: no first rows of the view, or no editor focus`,
        timeout: 120_000,
      }
    )
    .toBe(true);
  // An act's record is frozen once the page has answered it: each of its times is set once. So
  // one read is the record, as `loadCold`'s is.
  return page.evaluate(() => {
    const act = window.__acts?.act();
    if (act === undefined || act === null) throw new Error("no act was armed");
    return act;
  });
}

/** Fails, for each reading of A29 that `record` and `find` break, with the reading named. A29
 *  holds what the part is designed to meet, whatever `main` does: a first drawing, a layout shift
 *  of at most `LAYOUT_SHIFT_SUM`, no row of it that moves or goes, every row in the document
 *  once the load has ended, and `window.find` finding the last row's last word. The times of the
 *  first screen and of the tasks after the view row are A30's, against the base's. */
export function loadFailures(record: LoadRecord, find: FindReading, where: string): string[] {
  const failures: string[] = [];
  const { controls, drawn } = record;
  if (drawn === null || drawn.onScreen === null) {
    failures.push(
      `${where}, first drawing: the view row's controls and the view's first rows stood in the viewport in no frame of the load${controls === null ? " (the row drew no control)" : ""}`
    );
  }
  const shift = record.shifts.reduce((sum, entry) => sum + entry.value, 0);
  if (shift > LAYOUT_SHIFT_SUM) {
    const biggest = [...record.shifts]
      .sort((a, b) => b.value - a.value)
      .slice(0, 3)
      .map((entry) => `${Math.round(entry.value * 1000) / 1000} at ${entry.at} ms`);
    failures.push(
      `${where}, layout shift: the load's entries sum to ${Math.round(shift * 1000) / 1000}, not at most ${LAYOUT_SHIFT_SUM} (the largest: ${biggest.join(", ")})`
    );
  }
  for (const row of record.moved) {
    failures.push(
      `${where}, a row's place: ${row.id}, in the viewport at the first drawing with its top at ${row.from} px, stood at ${row.to} px at ${row.at} ms, more than ${ROW_STILL_PX} px away (the document's scroll: ${record.drawn?.scrollY ?? "?"} px at the first drawing, ${row.scrollY} px then)`
    );
  }
  for (const row of record.gone) {
    failures.push(
      `${where}, a row's place: ${row.id}, in the viewport at the first drawing, left the document by ${row.at} ms`
    );
  }
  if (record.pending) {
    failures.push(
      `${where}, rows: the load ended with rows still to come: an outline still carries ${ROWS_PENDING}`
    );
  }
  if (find.word === null) {
    failures.push(`${where}, find-in-page: the view held no row with a word to look for`);
  } else if (!find.found) {
    failures.push(
      `${where}, find-in-page: window.find did not find "${find.word}", the last row's last word`
    );
  } else if (!find.inside) {
    failures.push(
      `${where}, find-in-page: window.find found "${find.word}", the last row's last word, outside the last row (in ${find.at})`
    );
  }
  return failures;
}

/** Fails where the seed's own reader's landing row is not in the viewport at the first drawing of
 *  the rows (root R7; A29). */
export function landingFailures(record: LoadRecord, landing: string, where: string): string[] {
  if (record.drawn === null) {
    return [`${where}, landing row: the first rows stood in the viewport in no frame of the load`];
  }
  return record.drawn.rows.some((row) => row.id === landing)
    ? []
    : [
        `${where}, landing row: ${landing}, the row the page lands on, is not among the ${record.drawn.rows.length} rows in the viewport at the first drawing of the rows`,
      ];
}

/** A29's and A30's sizes: 1440×900 with a mouse and 390×844 by touch. */
export const ACTS_SIZES: readonly ViewSize[] = [DESKTOP, PHONE];

/** The view controls A30 presses, in the view row's own order (`PRESET_ORDER`), each from the view
 *  before it: Conversation from Dashboard, which each sample loads first, and so on to Threads
 *  from Decisions, but at 390×844 Spec, which is pressed from a fresh load of plain Conversation
 *  (`takeActs`, Verification version 25). A sample starts on a document of its own, so each press
 *  is its view's first in that document. */
export const PRESSED_VIEWS = [
  "conversation",
  "spec",
  "verification",
  "plan",
  "decisions",
  "threads",
] as const;

/** The views whose 12,000-word statement A30 presses Enter into. */
export const ENTER_VIEWS = ["spec", "conversation"] as const;

/** The name of each act A30 times, by the view it is in. Each act is a reading in ms. */
export const ACT_NAMES = {
  coldLoad: (view: View) => `cold load of ${PRESET_NAMES[view]}`,
  enter: (view: (typeof ENTER_VIEWS)[number]) => `Enter in ${PRESET_NAMES[view]}`,
  longestTask: (view: View) => `longest task after the view row in ${PRESET_NAMES[view]}`,
  press: (view: (typeof PRESSED_VIEWS)[number]) => `press of ${PRESET_NAMES[view]}`,
};

/** A30's key for an act at a size. */
export function actKey(act: string, size: ViewSize): string {
  return `${act} at ${size.width} px`;
}

/** The key of each act A30 times at `size`, in the order a sample takes them: 18 of them, the
 *  cold load and the longest task after the view row of each of five views, Enter in two, and the
 *  press of each of six view controls. */
export function actKeys(size: ViewSize): string[] {
  return [
    ...VIEWS.flatMap((view) => [ACT_NAMES.coldLoad(view), ACT_NAMES.longestTask(view)]),
    ...ENTER_VIEWS.map(ACT_NAMES.enter),
    ...PRESSED_VIEWS.map(ACT_NAMES.press),
  ].map((act) => actKey(act, size));
}

/** The width below which `main`'s outline draws one level under the node it is rooted at
 *  (`NARROW_LEVELS = 1` under `ZOOMED_TREE_QUERY`, 1024 px, `IssueTree.tsx` at `a6d47df3`) and
 *  folds every row below it, where this part draws every level (root R6): of A30's sizes,
 *  390×844. */
const MAIN_FOLDS_BELOW_PX = 1024;

/** The acts that start in Conversation (Verification version 25): Enter in it, and the press of
 *  Spec, which the chain makes from it. */
const FROM_CONVERSATION = [ACT_NAMES.enter("conversation"), ACT_NAMES.press("spec")];

/** The keys of the acts at `size` before which a sample loads plain Conversation and both builds
 *  draw every level of its outline (Verification version 25): where `main` folds (390×844), Enter
 *  in Conversation and the press of Spec; at 1440 px, none. A sample records the outline's rows
 *  before each of them (`TakenActs`). */
export function everyLevelActs(size: ViewSize): string[] {
  return size.width < MAIN_FOLDS_BELOW_PX ? FROM_CONVERSATION.map((act) => actKey(act, size)) : [];
}

/** Conversation's outline, at both builds the one tree named `CONTROL_LABELS.tree` that view
 *  draws (`IssueTree.tsx`), whose rows are its `[data-node-row]`s. */
const OUTLINE = `[data-issue-page] [role="tree"][aria-label="${cssValue(CONTROL_LABELS.tree)}"]`;

/** `main`'s marks of the rows its outline does not draw (`NodeRow.tsx` and `TreeRows.tsx` at
 *  `a6d47df3`): a row whose branch is folded, and the one row a branch below the drawn levels is
 *  cut to (`BranchMore`). */
const MAIN_FOLDED_BRANCH = '[data-node-row][aria-expanded="false"]';
const MAIN_ONE_LINE_BRANCH = "[data-branch-more]";

/** A row of `main`'s outline that the cycle key's last state (`EVERYTHING`) still does not draw
 *  open: a folded branch, or a branch cut to one line. None is left once the page has answered the
 *  second `z`. */
const MAIN_NOT_EVERYTHING = `${MAIN_FOLDED_BRANCH}, ${MAIN_ONE_LINE_BRANCH}`;

/**
 * Presses `z` twice in `main`'s Conversation, as Verification version 25 asks of a sample of its
 * build before an act that starts there at 390×844. The cycle key (`tree-cycle`,
 * `useTreeKeymap.ts` at `a6d47df3`) steps from the rows as the fold left them to every body down
 * to the second level, then to everything (`EVERYTHING`, `TreeRows.tsx`), which opens every
 * branch at every depth (`everythingOpened`, `tree-keys.ts`), so `main`'s outline draws the rows
 * this part's does. The key acts only while the focus is on the document or in the tree
 * (`reading`). The page's opening puts it on a row of the outline; where something else holds it
 * before a press, it is put on the tree's tab stop, a row, never a box that types. The cycle steps
 * by a functional update (`setCycle((held) => (held + 1) % CYCLE_STATES)`, `IssueTree.tsx`), so two
 * presses reach the last state whether or not the first has drawn, and the wait is for what the
 * second draws: no folded branch and no branch cut to one line. The presses are not timed. The
 * wait takes what is left of the step's bound since `since` (`boundLeft`), and one that reaches it
 * throws Playwright's `TimeoutError`, which `takeActs` records on the act.
 */
async function unfoldMainOutline(page: Page, since: number): Promise<void> {
  const outline = page.locator(OUTLINE);
  for (const last of [false, true]) {
    await page.evaluate((tree) => {
      const within = document.querySelector(tree);
      if (within === null) throw new Error("the page draws no outline to press z in");
      const focused = document.activeElement;
      if (focused === null || focused === document.body || within.contains(focused)) return;
      const stop = within.querySelector<HTMLElement>('[data-node-row][tabindex="0"]');
      if (stop === null) throw new Error("the outline has no tab stop to put the focus on");
      stop.focus({ preventScroll: true });
    }, OUTLINE);
    await page.keyboard.press("z");
    if (last) {
      await outline
        .locator(MAIN_NOT_EVERYTHING)
        .first()
        .waitFor({ state: "detached", timeout: boundLeft(since) });
    }
  }
}

/**
 * The rows of the outline the page drew before an act of `everyLevelActs`, read once the page
 * has settled (`settleBeforeAct`), so the run shows that both builds drew the same rows
 * (Verification version 25). In a sample of `main`'s build it first holds that the presses of `z`
 * drew every level: its outline holds no folded branch and no branch cut to one line, and the long
 * statement's row is in the document. `what` names the act and the size in a failure.
 */
async function outlineRowsBefore(
  page: Page,
  seed: ViewsSeed,
  mainBuild: boolean,
  what: string
): Promise<number> {
  const outline = page.locator(OUTLINE);
  await expect(outline, `${what}: the page draws no one outline`).toHaveCount(1);
  if (mainBuild) {
    await expect(
      outline.locator(MAIN_FOLDED_BRANCH),
      `${what}, main's build: its outline still folds a branch after z twice`
    ).toHaveCount(0);
    await expect(
      outline.locator(MAIN_ONE_LINE_BRANCH),
      `${what}, main's build: its outline still cuts a branch to one line after z twice`
    ).toHaveCount(0);
    await expect(
      rowOf(page, seed.long).first(),
      `${what}, main's build: no row of the long statement is in the document after z twice`
    ).toBeAttached();
  }
  return outline.locator("[data-node-row]").count();
}

/** If `error` is a wait of a sample that reached its bound (`loadCold`'s load-end wait,
 *  `settleBeforeAct`'s wait or a Playwright `TimeoutError`), returns its timeout value with the
 *  error's first line; otherwise returns undefined so any other error fails the row. */
function sampleTimeout(error: unknown): ActTimeout | undefined {
  if (
    !(
      error instanceof LoadTimeout ||
      error instanceof SettleTimeout ||
      error instanceof errors.TimeoutError
    )
  ) {
    return undefined;
  }
  const firstLine = error.message.split("\n", 1)[0]?.trim() ?? "";
  return { timedOut: firstLine === "" ? error.name : firstLine };
}

/** What one sample read (`takeActs`), each keyed as `actKeys` keys the act: each wanted act's
 *  reading, and for each wanted act of `everyLevelActs` whose step reached it, the rows of the
 *  outline the page drew before the act (`outlineRowsBefore`). */
export interface TakenActs {
  readonly readings: ReadonlyMap<string, ActReading>;
  readonly rowsBefore: ReadonlyMap<string, number>;
}

/**
 * One sample of each act of `wanted` (keys from `actKeys`) in `page`: each act's time in ms or
 * the timeout it hit (`ActReading`), and the outline's rows before each act of `everyLevelActs`
 * (`TakenActs`), taking only the steps those acts need. The page's processor is slowed and its
 * recorder is on (`withSlowedProcessor`, `recordActs`), and it stands where it was made: no
 * document of the seed loaded yet. `mainBuild` says whether the sample's build is `main`'s, whose
 * outline folds every row below the first level below 1024 px (`MAIN_FOLDS_BELOW_PX`); the caller
 * reads it from the run's commits.
 *
 * - A view's cold load and its longest task after the view row come from one cold load of the
 *   view (`loadCold`). Their time starts at the load itself, so nothing comes before it.
 * - Enter is read on the statement of 12,000 words, as A12 and A24 press it: a cold load of the
 *   view, the row focused, then the key, read from the key's `keydown` to the editor's `focusin`.
 * - A press is read in a chain of legs, each from a fresh load, in which each view control is
 *   pressed from the view before it, as far as the last press `wanted` holds, and only the
 *   presses `wanted` holds are read. At 1440 px one leg runs from Dashboard through all six. At
 *   390×844 the press of Conversation is read from Dashboard as at 1440 px, and the press of
 *   Spec from a fresh load of plain Conversation, which takes the place of the chain's step from
 *   Conversation; the chain goes on from Spec to Verification, Plan, Decisions and Threads.
 *
 * At 390×844, before each act that starts in Conversation (Enter in it and the press of Spec,
 * `everyLevelActs`), the sample loads plain Conversation (`loadCold` of the address with no node
 * in it), and a sample of `main`'s build then presses `z` twice (`unfoldMainOutline`), so that
 * both builds draw every level of the outline (Verification version 25): `main` folds every row
 * below the first level there, and this part draws every level, as root R6 asks. A sample of
 * this part's build, the head under test or the control, presses nothing more. The presses of
 * `z` are not timed. Once the page has settled, the sample holds `main`'s outline to every level
 * drawn and records the outline's rows before the act (`outlineRowsBefore`). At 1440 px none of
 * this is done.
 *
 * Before every act's press (Enter, and each press of the chain), on both builds and at both
 * sizes, after the load and after any presses of `z`, the sample waits until the page has
 * settled (`settleBeforeAct`, Verification version 26): its reads quiet, every row of the outline
 * drawn, its rows unchanged and no long task for the last second. The act's time starts at its
 * own press.
 *
 * Cold loads take `ACTS_LOAD_BOUND_MS` (300 s), and so does each step before an act's press,
 * from the start of the act's load or, for a press of the chain after the first of its leg, from
 * the reading of the press before it: the presses of `z` and the settling take what is left of
 * it (`boundLeft`). Every other wait of the slowed sample (Dashboard's rows, the focus, the key,
 * the click and the act's answer) takes `LOAD_BOUND_MS`, and not `SEED_ROWS_MS`, which is sized
 * for the processor's own speed: slowed four times, the seed's rows took longer (A30 at
 * 29d2a97e: "an outline is still drawing the rest of its rows in chunks ... Timeout: 60000ms"),
 * and a press's click did not come within the 45 s of the action timeout (58fcc420).
 *
 * A wait that reaches its bound (`LoadTimeout` from `loadCold`, `SettleTimeout` from
 * `settleBeforeAct` or Playwright's `TimeoutError`) is recorded on the affected act(s) rather
 * than thrown: a view's cold load marks that view's wanted load acts, Enter marks that view's
 * Enter, and a press in the chain marks that press and every later wanted press of its leg, and
 * the sample goes on to its next step. Any other error (an assertion, `main`'s outline not drawn
 * to every level, a missing row, or an act that read no time: the page never had the view's
 * first rows and the view row's words on the screen, never drew the view row, or never answered
 * the act) fails the sample.
 */
export async function takeActs(
  page: Page,
  seed: ViewsSeed,
  size: ViewSize,
  wanted: readonly string[],
  { mainBuild }: { readonly mainBuild: boolean }
): Promise<TakenActs> {
  const readings = new Map<string, ActReading>();
  const rowsBefore = new Map<string, number>();
  const wants = (act: string) => wanted.includes(actKey(act, size));
  const take = (act: string, ms: number | undefined) => {
    if (!wants(act)) return;
    if (ms === undefined) {
      throw new Error(
        `${actKey(act, size)}: a sample read no time: the page never had the view's first rows and the view row's words on the screen, never drew the view row, or never answered the act`
      );
    }
    readings.set(actKey(act, size), ms);
  };
  const recordTimeout = (act: string, timeout: ActTimeout) => {
    if (wants(act)) readings.set(actKey(act, size), timeout);
  };
  const recordRows = (act: string, rows: number) => {
    if (wants(act)) rowsBefore.set(actKey(act, size), rows);
  };
  // Whether `main` folds the outline at this size, so the acts that start in Conversation start
  // from plain Conversation drawn to every level (Verification version 25).
  const levelled = size.width < MAIN_FOLDS_BELOW_PX;
  for (const view of VIEWS) {
    if (!wants(ACT_NAMES.coldLoad(view)) && !wants(ACT_NAMES.longestTask(view))) continue;
    let record: LoadRecord;
    try {
      record = await loadCold(page, presetPath(seed.key, view), ACTS_LOAD_BOUND_MS);
    } catch (error) {
      const timeout = sampleTimeout(error);
      if (timeout === undefined) throw error;
      recordTimeout(ACT_NAMES.coldLoad(view), timeout);
      recordTimeout(ACT_NAMES.longestTask(view), timeout);
      continue;
    }
    take(ACT_NAMES.coldLoad(view), firstScreen(record));
    take(ACT_NAMES.longestTask(view), longestTaskAfterRow(record));
  }
  for (const view of ENTER_VIEWS) {
    if (!wants(ACT_NAMES.enter(view))) continue;
    const what = `Enter in ${PRESET_NAMES[view]} at ${sizeName(size)}`;
    const everyLevel = levelled && view === "conversation";
    let act: ActRecord;
    try {
      const since = Date.now();
      const traffic = watchApiRequests(page);
      await loadCold(page, presetPath(seed.key, view), ACTS_LOAD_BOUND_MS);
      if (everyLevel && mainBuild) await unfoldMainOutline(page, since);
      const statement = rowOf(page, seed.long).first();
      await expect(
        statement,
        `${view} draws no row of the long statement at ${sizeName(size)}`
      ).toHaveCount(1);
      // The focus and the key take the slowed round's bound, `LOAD_BOUND_MS`, as the presses below
      // do: at 58fcc420 the key did not land within the 45 s of the action timeout.
      await statement.focus({ timeout: LOAD_BOUND_MS });
      await settleBeforeAct(page, traffic, since, what);
      if (everyLevel) {
        recordRows(ACT_NAMES.enter(view), await outlineRowsBefore(page, seed, mainBuild, what));
      }
      await armAct(page, "enter", seed.long);
      await statement.press("Enter", { timeout: LOAD_BOUND_MS });
      // The act's record is frozen once the page answered it, which `actReading` waits for.
      act = await actReading(page, what);
    } catch (error) {
      const timeout = sampleTimeout(error);
      if (timeout === undefined) throw error;
      recordTimeout(ACT_NAMES.enter(view), timeout);
      continue;
    }
    take(
      ACT_NAMES.enter(view),
      act.start === null || act.end === null
        ? undefined
        : Math.round((act.end - act.start) * 10) / 10
    );
  }
  // The press chain's legs, each a fresh load and the presses made from it one after another.
  // Where `main` folds, the press of Spec starts from a fresh load of plain Conversation, which
  // takes the place of the chain's step from Conversation (Verification version 25).
  const legs: readonly {
    readonly from: "conversation" | "dashboard";
    readonly presses: readonly (typeof PRESSED_VIEWS)[number][];
  }[] = levelled
    ? [
        { from: "dashboard", presses: PRESSED_VIEWS.slice(0, 1) },
        { from: "conversation", presses: PRESSED_VIEWS.slice(1) },
      ]
    : [{ from: "dashboard", presses: PRESSED_VIEWS }];
  for (const leg of legs) {
    const lastPress = leg.presses.reduce(
      (last, view, at) => (wants(ACT_NAMES.press(view)) ? at : last),
      -1
    );
    if (lastPress < 0) continue;
    const presses = leg.presses.slice(0, lastPress + 1);
    const markLegTimedOut = (from: number, timeout: ActTimeout) => {
      for (const view of presses.slice(from)) recordTimeout(ACT_NAMES.press(view), timeout);
    };
    // The step of the leg's first press starts with the leg's load. Each later press's step starts
    // at the reading of the press before it, its reads watched from before that press.
    let since = Date.now();
    let traffic = watchApiRequests(page);
    try {
      if (leg.from === "dashboard") {
        await page.goto("about:blank");
        await gotoIssue(page, presetPath(seed.key, "dashboard"), LOAD_BOUND_MS);
      } else {
        await loadCold(page, presetPath(seed.key, "conversation"), ACTS_LOAD_BOUND_MS);
        if (mainBuild) await unfoldMainOutline(page, since);
      }
    } catch (error) {
      const timeout = sampleTimeout(error);
      if (timeout === undefined) throw error;
      markLegTimedOut(0, timeout);
      continue;
    }
    for (let at = 0; at < presses.length; at += 1) {
      const view = presses[at];
      if (view === undefined) continue;
      const what = `the press of ${PRESET_NAMES[view]} at ${sizeName(size)}`;
      let act: ActRecord;
      let next: ApiRequests;
      try {
        await settleBeforeAct(page, traffic, since, what);
        if (leg.from === "conversation" && at === 0) {
          recordRows(ACT_NAMES.press(view), await outlineRowsBefore(page, seed, mainBuild, what));
        }
        next = watchApiRequests(page);
        await armAct(page, "press", view);
        await pickPreset(page, PRESET_NAMES[view], LOAD_BOUND_MS);
        // The act's record is frozen once the page answered it, which `actReading` waits for.
        act = await actReading(page, what);
      } catch (error) {
        const timeout = sampleTimeout(error);
        if (timeout === undefined) throw error;
        markLegTimedOut(at, timeout);
        break;
      }
      take(
        ACT_NAMES.press(view),
        act.start === null || act.onScreen === null
          ? undefined
          : Math.round((act.onScreen - act.start) * 10) / 10
      );
      since = Date.now();
      traffic = next;
    }
  }
  return { readings, rowsBefore };
}
