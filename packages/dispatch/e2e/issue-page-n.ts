/*
 * The helpers part N's rows read (the parts' decision 2): each helper of the checkpoint's
 * `e2e/issue-page.ts` that no earlier part's helper file holds, and the inventory row's reading of
 * what the new page carries, over `e2e/page-inventory.ts`, which reads what a page offers for that
 * row and the recorder. The helpers of piece 7's rows are in `e2e/issue-page-n-documents.ts`, and
 * this module imports from there those it reads. Every other helper is imported from the part
 * that brought it.
 */

import {
  expect,
  type Locator,
  type Page,
  type Request,
  type Response,
  type Route,
  test,
} from "@playwright/test";
import {
  CLEARANCE,
  FOOT_HEIGHT_PROPERTY,
  IDENTITY_HEIGHT_PROPERTY,
} from "../web/src/features/issue-page/identity-block";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { KEY_REPORTS, PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  DASHBOARD_WORDS,
  NODE_TYPE_NAMES,
  PRESET_NAMES,
  type Preset,
} from "../web/src/features/issue-page/page-words";
import { showMoreName } from "../web/src/features/issue-page/show-more-fixture";
import { getMyState } from "./api";
import { connectedDot, documentEditor } from "./editor";
import { nextFrames } from "./frames";
import {
  gotoIssue,
  issuePage,
  marginShell,
  openDetails,
  outlineSheet,
  presetChooser,
  presetMenu,
  presetToolbar,
} from "./issue-page";
import { expectIssuePageDrawn, rowAct } from "./issue-page-g";
import { briefRow } from "./issue-page-j";
import {
  historyEntries,
  historyPanel,
  historyShowMore,
  historyShowMoreState,
} from "./issue-page-m";
import {
  dashboardWaiting,
  documentsList,
  documentsRows,
  drawnColours,
  expectActiveControl,
  expectDashboardDrawn,
  filterBox,
  offPalette,
  openVersionControl,
  SELECTORS,
  showMoreControl,
  specAddress,
  versionControl,
  versionPicker,
} from "./issue-page-n-documents";
import { propertiesLine } from "./issue-page-p";
import {
  describe,
  entryKey,
  entryOf,
  type InventoryEntry,
  type MeasuredEntry,
  measured,
  settled,
} from "./page-inventory";
import { SCALE_COPIES, type ScaleCopy, type ScaleNodes } from "./scale-seed";
import { navigateInApp } from "./sends";
import { settledValue } from "./settled";
import {
  type ApiRequest,
  apiRoute,
  expectLoadSettled,
  isLiveSocket,
  watchApiRequests,
} from "./traffic";
import { assertPageFits } from "./unclipped";

// INV-3's colour states and the parts the colours row reads them in are `e2e/colour-states.ts`'s,
// data the bun case `colour-state-parts.test.ts` reads too; this module passes them on to its rows.
export { COLOUR_STATE_PARTS, COLOUR_STATES } from "./colour-states";

/** Opens an issue's spec at its own address and waits until its editor shows `text` and its
 *  document is connected (`expectDocumentConnected`), so a selection or a margin card the row
 *  reaches for next is live. `e2e/editor.ts`'s `openSpec` opens `/spec`, which on the new page is
 *  the Spec view and draws no editor. */
export async function openSpecDocument(page: Page, issueKey: string, text: string): Promise<void> {
  await page.goto(await specAddress(issueKey));
  await expect(documentEditor(page)).toContainText(text);
  await expectDocumentConnected(page);
}

/** Waits until the opened document's editor is live: its connection dot reads "connected".
 *  Today's page draws the dot in the document's own toolbar; the new page draws it in the
 *  version control, beside an open editor alone (part N's R3), and the version control stands
 *  behind its small control in the filter row (R4), so the dot is read with the control open, as
 *  a reader sees it. The control is left open. */
export async function expectDocumentConnected(page: Page): Promise<void> {
  await openVersionControl(page);
  await expect(connectedDot(versionControl(page))).toHaveText("connected");
}

// ---------------------------------------------------------------------------------------------
// The page's parts, as locators.
// ---------------------------------------------------------------------------------------------

/** The crumbs of the outline's zoom: none while the outline draws the whole issue, and at least
 *  one once a twisty below 1024 px has zoomed it into a node. */
export function zoomCrumbs(page: Page): Locator {
  return issuePage(page).locator(SELECTORS.crumb);
}

/** The elements drawn in a colour a person or an agent chose, which R13 lets the page draw (a
 *  label's or a project's own colour, a picture): none. Dispatch stores no colour of a label or
 *  of a project - no read of its API carries one, and the page draws every label in its own
 *  `pageLabelChip` - and a picture's pixels are no colour the browser computes for its element,
 *  so no element is left out. A part that lets a person choose a colour names the element it
 *  draws that colour on here, by its selector. */
const CHOSEN_COLOURS: readonly string[] = [];

/** The popover the asker's name opens on a question's card (`AskAsker`): the dialog that holds
 *  the card's Recipients list, the list `openAskRecipients` answers. `PanelTrigger` draws it
 *  through `AnchoredPanel`, in a portal on the page's body, outside `[data-issue-page]`. Unfollow's
 *  confirmation is drawn inside that list (`AskRecipients`), so inside the popover too. */
export const RECIPIENTS_POPOVER = '[role="dialog"]:has([aria-label="Recipients"])';

/** Each colour an element of the new page (`[data-issue-page]`), of Details' drawer
 *  (`aside[data-details]`) or of each of `portals` draws that is none of B's `PAGE_COLORS` in
 *  `scheme`, not transparent, on no element of `CHOSEN_COLOURS`, and under neither of R13's two
 *  exceptions (part N's R13), named with the element and the property it is drawn in
 *  (`offPalette`). The exceptions are a page colour drawn part transparent as a modal dialog's
 *  backdrop, and the focus indicator as a border of the element that holds the focus. A closed
 *  Details is hidden and draws nothing. A portal is the selector of a popover the page opened and
 *  drew on the page's body, outside both of the page's roots (`RECIPIENTS_POPOVER`), which the
 *  caller keeps open. `drawnColours` passes over a root that selects nothing, so the reading fails
 *  unless each portal is open, as one drawn element, both before it and after it. */
export async function pageOffThePalette(
  page: Page,
  scheme: "dark" | "light",
  portals: readonly string[]
): Promise<string[]> {
  await expectPortalsOpen(page, portals, "before");
  const colours = await drawnColours(
    page,
    [SELECTORS.issuePage, SELECTORS.detailsDrawer, ...portals],
    CHOSEN_COLOURS
  );
  await expectPortalsOpen(page, portals, "after");
  return offPalette(colours, scheme, ["modal-backdrop", "focus-border"]);
}

/** Fails unless each of `portals` selects one element and that element is drawn. The locator is
 *  strict, so a selector that selects two elements fails, as one that selects none does. */
async function expectPortalsOpen(
  page: Page,
  portals: readonly string[],
  when: "after" | "before"
): Promise<void> {
  for (const portal of portals) {
    await expect(
      page.locator(portal),
      `${portal} is not open, as one drawn element, ${when} its colours are read`
    ).toBeVisible();
  }
}

/** Holds each read of `reads`, by its path, from the page's next request on. `seen` names each
 *  held read that has gone out; `release` lets them all go, and takes the hold off only once each
 *  has gone on: a hold taken off while its reads still wait hands them on itself, and the wait's
 *  own `continue` then finds them handled. */
export async function holdReads(
  page: Page,
  reads: readonly string[]
): Promise<{ readonly release: () => Promise<void>; readonly seen: ReadonlySet<string> }> {
  const released = Promise.withResolvers<void>();
  const seen = new Set<string>();
  const matchReads = ({ pathname }: URL) => reads.includes(pathname);
  const going: Promise<void>[] = [];
  const hold = (route: Route) => {
    seen.add(new URL(route.request().url()).pathname);
    const goes = released.promise.then(() => route.continue());
    going.push(goes);
    return goes;
  };
  await page.route(matchReads, hold);
  return {
    release: async () => {
      released.resolve();
      await Promise.all(going);
      await page.unroute(matchReads, hold);
    },
    seen,
  };
}

// ---------------------------------------------------------------------------------------------
// Opening the page.
// ---------------------------------------------------------------------------------------------

/** Opens one of the addresses the old tabs answered, from wherever the page is on that issue:
 *  every one of them still resolves (R19, c-urls), and a spec that only needs to be there goes
 *  straight to it rather than pressing a control that no longer exists. The move is inside the
 *  page, as the tab it replaces was: a reload would drop a staged upload, a held transport and
 *  everything else the page is holding. */
export async function openIssueAddress(page: Page, tab: string): Promise<void> {
  const key = new URL(page.url()).pathname.match(/^\/issues\/([A-Z][A-Z0-9]*-\d+)/)?.[1] ?? "";
  await navigateInApp(page, `/issues/${key}/${tab}`);
}

/**
 * One link of the old page from a node to another node, which the new page carries by drawing
 * the target as that node's parent row, the row the left arrow reaches from it - the one form of
 * carrying an entry that is no landmark and no control of its own. A decision's card linked the
 * ask it answers; the outline draws the decision under that ask instead (R4), so the link's job
 * is done by the tree itself, and the entry is carried exactly when the tree does it.
 */
export interface ParentRowMapping {
  /** Words of the node the old link sat on, which its row holds. */
  readonly node: string;
  /** Words of the node the old link pointed at, which the node's parent row holds. */
  readonly parent: string;
  /** Why the parent row stands in for the link. */
  readonly reason: string;
}

/**
 * One entry of the old page that is the job of a row of the outline on the new page, which the
 * entry's own role and name no longer show: a link to a node that is now the node's row, a
 * thread's header that is now the comment's row, an event's link to a comment that is now the
 * comment's row (the Design's "Where each thing goes"). The entry is carried exactly when a row
 * of the outline that holds `words` is drawn in one of the views the check reads.
 */
export interface CarriedByRow {
  /** Why the row stands in for the entry. */
  readonly reason: string;
  /** Words of the node whose row carries the entry, which that row holds. */
  readonly words: string;
}

export interface CarriedOptions {
  /**
   * The fixture's rename table: each recorded entry, written as the `role "name"` a failure
   * prints it as, mapped to the entry the page offers in its place, in the same form. One form
   * serves a name that changed and a role that changed with it - `tab "Children"` became
   * `button "Children"` when the tabs became presets - and a rename is pasted straight from
   * the failure that named it. Where the page offers a different entry at a different width -
   * the preset row is a row of tabs on a desktop and one menu on a phone - the value names
   * each of them, joined by ` | `, and the entry is carried while any one of them is there. A
   * renamed entry is looked for as the entries it maps to and nothing else, so a rename is not
   * reported as a loss; a value that is not that form fails the check rather than quietly
   * matching nothing.
   */
  readonly renames: Readonly<Record<string, string>>;
  /** Recorded entries, in the same `role "name"` form, that only a part not yet on the page
   *  carries (`AWAITING_THREADS`, for Threads): none is looked for, and one the page offers fails
   *  the check, since that part's own pull request is what moves it back into the reading. */
  readonly awaiting?: readonly string[];
  /**
   * The fixture's links carried by a parent row (`ParentRowMapping`), keyed by the recorded
   * entry in the same `role "name"` form. Such an entry is looked for in the outline's
   * `treeitem` rows and nowhere else: it is carried when a row holding the node's words is drawn
   * under a row holding the target's words, one level up, and the left arrow from that row
   * reaches that parent. Every other entry is read as a landmark or a control, as above.
   */
  readonly parentRows?: Readonly<Record<string, ParentRowMapping>>;
  /**
   * The fixture's entries carried by a row of the outline (`CarriedByRow`), keyed by the
   * recorded entry in the same `role "name"` form. Such an entry is looked for in the rows of the
   * outline and nowhere else.
   */
  readonly rows?: Readonly<Record<string, CarriedByRow>>;
  /** Puts the page where the outline draws the rows a parent-row mapping names, both of them:
   *  the walk's own views leave the page wherever the last one did. It returns once that outline
   *  is drawn - a load whose reads went quiet with every branch open, or below 1024 px the
   *  parent's own zoom drawn - since its rows are read the moment it returns. */
  readonly outline?: (mapping: ParentRowMapping) => Promise<void>;
  /** Which recorded state this is (`open-1440`), named in every failure. */
  readonly state: string;
  /**
   * The page's own views, each a call that puts the page in one of them and answers whether
   * that view is there. The recording is the merge of the views the old page had - its nine
   * tab panels, one at a time, because a page renders one and hides the rest
   * (`record-page-inventory.e2e.ts`) - so the page it is read against is merged the same way,
   * or a page that still offers everything would be read as having lost whatever its first
   * view does not show. Each view is read in turn and the readings merged, and every one of
   * them passes `assertPageFits` on its own.
   *
   * A view the page does not have at this width - the eighth row of a tree that draws five, a
   * control a wider page never folds away - answers `false` and leaves the page exactly as the
   * view before it left it, and the walk reads nothing for it: a reading there would record the
   * view before it a second time, under its own settle and its own fit. So a walk may name
   * more views than a width has without paying for the ones it does not, and a walk that
   * reaches no view at all fails the check below for want of anything to merge.
   *
   * A view that only moved the focus to one row of a tree a view before it loaded and waited
   * out answers that row instead of `true`. The focus draws nothing outside the row: the body
   * and the acts it opens are drawn inside it (`NodeRow.tsx`'s `NodeBody` and `RowActs`), from
   * reads the page has already answered. So the row is read alone, once it holds its tree's
   * one tab stop, which its tree gives it in the commit that draws its body, and read once,
   * with no settle: the rest of the page is as the views before it read it. Its boxes are the
   * page's own (`getBoundingClientRect`), so the sideways rule below reads them as it reads a
   * whole page's, and the page is still fitted to its viewport first.
   */
  readonly views: readonly (() => Promise<boolean | Locator>)[];
}

/** How many presses of the left arrow reach a parent row: a row that holds rows of its own and
 *  is open folds on the first press, and moves to its parent on the second. */
const LEFT_ARROW_PRESSES = 2;

/**
 * Whether the outline carries one parent-row mapping: a `treeitem` holding the node's words,
 * drawn one level under the nearest `treeitem` above it that holds the target's words, from
 * which the left arrow moves the focus to that parent. Undefined where it does, and otherwise
 * what the rows showed instead.
 */
async function parentRowMissing(
  page: Page,
  mapping: ParentRowMapping
): Promise<string | undefined> {
  const rows = page.getByRole("treeitem");
  // The outline callback returns once the outline it opens is drawn (`CarriedOptions.outline`),
  // so one read lists every row it draws.
  const drawn = await rows.evaluateAll((items) =>
    items.map((item) => ({
      level: Number(item.getAttribute("aria-level")),
      text: (item.textContent ?? "").replace(/\s+/g, " "),
    }))
  );
  const placements = drawn.flatMap((row, at) => {
    if (!row.text.includes(mapping.node)) return [];
    let parent = at - 1;
    while (parent >= 0 && drawn[parent]?.level !== row.level - 1) parent -= 1;
    return [{ at, parent }];
  });
  if (placements.length === 0) return `no row of the outline holds "${mapping.node}"`;
  const under = placements.find(
    ({ parent }) => drawn[parent]?.text.includes(mapping.parent) === true
  );
  if (under === undefined) {
    const parents = placements.map(({ parent }) => drawn[parent]?.text ?? "the outline's top");
    return `"${mapping.node}" is drawn under ${JSON.stringify(parents)}, not under "${mapping.parent}"`;
  }
  await rows.nth(under.at).focus();
  for (let press = 0; press < LEFT_ARROW_PRESSES; press += 1) {
    await page.keyboard.press("ArrowLeft");
    // Where the whole tree is drawn the arrow moves the focus inside its own keydown, and in the
    // parent's zoom the callback opened below 1024 px it moves none, so one read is settled.
    const reached = await rows
      .nth(under.parent)
      .evaluate((row) => row === document.activeElement || row.contains(document.activeElement));
    if (reached) return undefined;
  }
  // Below 1024 px the tree is read one node at a time, and a node's parent is the zoom's own first
  // row, drawn above it: the key moves nothing there and says so at the row (`useTreeKeymap`'s
  // `tree-fold`), which is the parent the mapping names reached, since it is the row the page is
  // zoomed to.
  const said = await rows.nth(under.at).locator("[data-row-report]").allTextContents();
  if (under.parent === 0 && said.includes(KEY_REPORTS.parent_zoomed)) return undefined;
  return `the left arrow from "${mapping.node}" does not reach its parent row "${mapping.parent}"`;
}

/** What one row offers once a view moved the focus to it on a settled page
 *  (`CarriedOptions.views`): its `treeitem` and every landmark and control inside it, read once
 *  the row holds its tree's one tab stop, which the tree gives it in the commit that draws what
 *  the focus opens in it. */
async function focusedRowEntries(row: Locator): Promise<MeasuredEntry[]> {
  await expect(
    row,
    "the row a view focused never took its tree's tab stop, so its focus was never drawn"
  ).toHaveAttribute("tabindex", "0");
  return measured(row.ariaSnapshotJSON({ boxes: true }), true);
}

/**
 * Nothing recorded was lost: every recorded `{role, name}`, under the name the rename table gives
 * it, is a landmark or control of the page as it stands, and a reader reaches each of them
 * without scrolling sideways - the page is no wider than its viewport (`assertPageFits`) and
 * every instance of the entry sits inside the viewport's own width, so nothing is reached by
 * scrolling a row or a card sideways.
 *
 * What a state lost fails the row softly (`expect.soft`): the row goes on to the next state it
 * reads and fails at its end, so one run names the losses of every state rather than those of
 * the first state that lost anything.
 *
 * It asserts nothing about the redesign: a page may offer more than it did, in any order.
 */
export async function assertInventoryCarried(
  page: Page,
  recorded: readonly InventoryEntry[],
  options: CarriedOptions
): Promise<void> {
  // One row per recorded entry, each naming every entry that carries it: itself, or whatever
  // the rename table says stands in its place. An entry a parent row carries is read off the
  // outline's rows below, and is no row of this list.
  const seen = new Set<string>();
  const wanted: { carried: InventoryEntry[]; described: string; instances: MeasuredEntry[] }[] = [];
  const byParentRow: { described: string; mapping: ParentRowMapping }[] = [];
  const byRow: { described: string; row: CarriedByRow }[] = [];
  for (const entry of recorded) {
    const described = describe(entry);
    if (seen.has(described)) continue;
    seen.add(described);
    if (options.awaiting?.includes(described) === true) continue;
    const mapping = options.parentRows?.[described];
    if (mapping !== undefined) {
      byParentRow.push({ described, mapping });
      continue;
    }
    const row = options.rows?.[described];
    if (row !== undefined) {
      byRow.push({ described, row });
      continue;
    }
    const renamed = options.renames[described];
    const carried =
      renamed === undefined ? [entry] : renamed.split(" | ").map((one) => entryOf(one));
    expect(
      carried.every((one) => one !== undefined),
      `${options.state}: the rename of ${described} reads ${JSON.stringify(renamed)}, which is no \`role "name"\``
    ).toBe(true);
    wanted.push({
      carried: carried.filter((one): one is InventoryEntry => one !== undefined),
      described,
      instances: [],
    });
  }
  const present = new Map<string, MeasuredEntry[]>();
  let read = 0;
  for (const view of options.views) {
    const shown = await view();
    if (shown === false) continue;
    await assertPageFits(page);
    read += 1;
    for (const entry of shown === true
      ? await settled(() => measured(page.ariaSnapshotJSON({ boxes: true }), true))
      : await focusedRowEntries(shown)) {
      const key = entryKey(entry);
      present.set(key, [...(present.get(key) ?? []), entry]);
    }
  }
  expect(
    read,
    `${options.state}: every one of the ${options.views.length} views answered that it is not there, so nothing was read`
  ).toBeGreaterThan(0);
  for (const one of wanted) {
    one.instances = one.carried.flatMap((entry) => present.get(entryKey(entry)) ?? []);
  }
  const lost = wanted.filter((one) => one.instances.length === 0).map((one) => one.described);
  for (const { described, row } of byRow) {
    const held = [...present.keys()].some(
      (key) => key.startsWith("treeitem\u0000") && key.includes(row.words)
    );
    if (!held) lost.push(`${described} (no row of the outline holds "${row.words}")`);
  }
  // Each link a parent row carries, read once the views are done: the left arrow moves the
  // focus and may fold a row, which no view's own reading should meet.
  for (const { described, mapping } of byParentRow) {
    expect(
      options.outline,
      `${options.state}: ${described} is carried by a parent row, and the check names no way to the outline`
    ).toBeDefined();
    await options.outline?.(mapping);
    const missing = await parentRowMissing(page, mapping);
    if (missing !== undefined) lost.push(`${described} (${missing})`);
  }
  expect.soft(lost, `${options.state} no longer offers: ${lost.join(", ")}`).toEqual([]);
  const early = (options.awaiting ?? []).filter((described) => {
    const entry = entryOf(described);
    return entry !== undefined && (present.get(entryKey(entry)) ?? []).length > 0;
  });
  expect
    .soft(
      early,
      `${options.state} offers what only a part not yet on the page carries (Threads): ${early.join(", ")}`
    )
    .toEqual([]);

  const viewport = await page.evaluate(() => document.documentElement.clientWidth);
  const sideways = wanted
    .filter((one) => {
      // A control a page hides from sight and keeps for the keyboard - the shell's "Skip to
      // content" and Documents' file input, which are `sr-only` until they are focused - is a box
      // one pixel left of its container (`-m-px`), 1 by 1 and clipped, and below 1280 px
      // `styles.css`'s 44 px minimum makes it 44 by 44. It is reached by Tab and not by
      // scrolling, which cannot reach left of the page's start either, so that one pixel says
      // nothing about scrolling sideways and the rule passes over it.
      const placed = one.instances.filter(
        (instance) =>
          instance.box !== undefined && instance.box.width > 1 && instance.box.height > 1
      );
      return (
        placed.length > 0 &&
        placed.every(({ box }) => box !== undefined && (box.x < -1 || box.x + box.width > viewport))
      );
    })
    .map((one) => one.described);
  expect(
    sideways,
    `${options.state} reaches these only by scrolling sideways in a ${viewport}px viewport: ${sideways.join(", ")}`
  ).toEqual([]);
}

/**
 * The rename table of the inventory row (part N's R7): each entry today's page offered, written
 * as the `role "name"` a failure prints it as, mapped to what the new page offers in its place,
 * from the Design's table "Where each thing goes" and ruling 5, and with root version 183's
 * renames: tab Artifacts to Documents (R2); part M's four, the Activity tab to History, the
 * Collaborators tab, the Steps tab to the runs in Details' History (`main` draws each run as an
 * entry of the history, with no Steps section) and a block's "Referenced by" to
 * "What references this row"; the margin's Comments to the margin beside their node; part L's,
 * today's composer's form to the box at the foot's, Draft; and Dashboard's, today's
 * Dashboard tab to the view row's Dashboard control, its first. Each rename's reason is in
 * `INVENTORY_RENAME_REASONS`, under the same key. The fixture is recorded again after each merge
 * of `main`; the table is declared here, so a new recording does not lose it.
 *
 * The ask body of Dashboard's part, which this stack holds, draws an ask on every surface of
 * the new page, and `main`'s today page draws the same ask body. Both pages put Decline and
 * Hand on in More actions and recipients in the asker's popover; the menu and popover are
 * closed in the recording. The settled ask's record ("Change answer") and answer box under
 * the options keep their names, so those controls stand unrenamed. Part M's Details facts of
 * the focused ask carry its edit history and copy handles under their own names, which the
 * fixture holds unchanged.
 */
export const INVENTORY_RENAMES: Readonly<Record<string, string>> = {
  'tab "Dashboard"': 'button "Dashboard" | radio "Dashboard"',
  'tab "Spec"': 'button "Spec" | menuitem "Spec" | radio "Spec"',
  'tab "Verification"': 'button "Verification" | menuitem "Verification" | radio "Verification"',
  'tab "Plan"': 'button "Plan" | menuitem "Plan" | radio "Plan"',
  'tab "Steps"': 'region "History"',
  'region "Steps empty state"': 'region "History"',
  'tab "Conversation"': 'button "Conversation" | menuitem "Conversation"',
  'region "Conversation"': 'button "Conversation" | menuitem "Conversation"',
  'tab "Artifacts 6"': 'button "Documents" | menuitem "Documents"',
  'tab "Activity"': 'region "History"',
  'region "Activity"': 'region "History"',
  'tab "Decisions"': 'button "Decisions" | menuitem "Decisions" | radio "Decisions"',
  'tab "Collaborators"': 'button "Collaborators"',
  'button "All"': 'button "Filter"',
  'button "Open"': 'button "Filter"',
  'button "Closed"': 'button "Filter"',
  'button "Show fields"': 'button "Hide fields"',
  'button "Referenced by (2)"': 'button "What references this row" | button "Referenced by"',
  'button "Referenced by (13)"': 'button "Referenced by"',
  'button "Write a reply"': 'button "Reply"',
  'form "Comment composer"': 'form "Draft"',
  'button "Copy reference dispatch://LAY-2/comment/<id>"': 'button "Copy reference"',
  'button "Copy reference dispatch://LAY-2/message/<id>"': 'button "Copy reference"',
  'button "Reopen issue"': 'button "Reopen into Backlog"',
  'button "Upload artifact"': 'button "Upload a file"',
  'searchbox "Filter artifacts"': 'searchbox "Filter files and documents"',
  'button "Repository of LAY-2 acme/issue-layout-<run>"':
    'button "acme/issue-layout-<run>, Repository of LAY-2"',
  'button "Status In progress"': 'combobox "Status"',
  'button "Status Done"': 'combobox "Status"',
  'textbox "Due date of LAY-2"': 'button "None, Due date of LAY-2"',
  'link "#11 acme/issue-layout-<run>"': 'link "#11 Merged"',
  'link "#2 Keep every old address, inherited"': 'link "#2 Keep every old address"',
  'region "Open questions"': 'region "Decisions"',
  'region "Waiting for your review"': 'region "Decisions"',
  'region "Your decisions"': 'region "Decisions"',
  'region "Replaced"': 'region "Decisions"',
  'button "Hide margin"': 'button "Close"',
  'button "Hide sidebar"': 'button "Open navigation"',
  'complementary "Navigation"': 'navigation "App"',
  'banner ""': 'navigation "Navigation"',
  'button "Open review panel (1 open ask)"': 'button "Details"',
  'button "Open review panel (0 open asks)"': 'button "Details"',
  'complementary "Review panel"': 'complementary "Review margin"',
};

/** Why a child of the issue's link is the child's row on the new page. */
const CHILD_ROW_REASON =
  "The children are rows of the outline, not a section of their own (no children's section is drawn, root version 183's 'Children tab → the children's section'): a child's link is carried by the child's row, whose words are its title.";

/** Why the conversation's All, Open and Closed are one control on the new page. */
const FILTER_REASON =
  "The conversation's All, Open and Closed choice is the filter by words, which also matches a node's state word such as Open or Resolved (the Design's table 'Where each thing goes').";

/** Why a name of the Repository control is the row's text button on the new page. */
const REPOSITORY_REASON =
  "Details draws the repository as text, whose button opens the box and its clear control in its place (`RepoControl`'s `inRow`); the row's one control is that button, named by the repository and 'Repository of <key>' (R13).";

/** Why the due date's box is the row's text button on the new page. */
const DUE_DATE_REASON =
  "Details draws the due date as text, whose button opens the date box and its clear control in its place (`DueDateControl`'s `inRow`); the row's one control is that button, named by the day, or None, and 'Due date of <key>'.";

/** Why today's Status list is the properties row's status select on the new page. */
const STATUS_REASON =
  "The properties row's pill holds the status's select (root version 183's `.pill`, `IssuePropertiesRow.tsx`), named Status, which offers every status today's list offers.";

/** Why a name is part M's, from the Details panel (root version 183). */
const DETAILS_FACTS_REASON =
  "A block's 'Referenced by' list stands in the focused node's facts in Details as 'What references this row', and the issue's own is Details' 'Referenced by' row, which draws no count until its list is read (part M, root version 183).";

/** Why a card's copy control is the row's Copy reference. */
const COPY_REFERENCE_REASON =
  "A comment's or a message's copy control is the Copy reference of its row, which copies the node's address and is named by its words alone (part G's R6, root R19).";

/** Why a rename is the same control under a new name, keyed as `INVENTORY_RENAMES` is. */
export const INVENTORY_RENAME_REASONS: Readonly<Record<string, string>> = {
  'tab "Dashboard"':
    "Today's Dashboard tab is the Dashboard control of the view row, its first control, which the issue's bare address opens (R2, Dashboard's spec): a button in the toolbar and a radio in the one control's menu.",
  'tab "Spec"':
    "The Spec tab is the Spec view of the view row (R2), a button in the toolbar and a radio in the one control's menu.",
  'tab "Verification"': "The Verification tab is the Verification view of the view row (R2).",
  'tab "Plan"': "The Plan tab is the Plan view of the view row (R2).",
  'tab "Steps"':
    "The Steps tab is the runs of the issue's steps, each an entry of Details' History, which `/steps` and `t e` open at the newest run (`IssueHistory.tsx`).",
  'region "Steps empty state"':
    "The Steps tab's empty line is Details' History with no run among its entries, which `/steps` opens at its heading.",
  'tab "Conversation"':
    "The Conversation tab is Conversation, the control of the view row that turns every view off (R2).",
  'region "Conversation"':
    "The Conversation tab's panel is Conversation, the control of the view row that turns every view off (R2).",
  'tab "Artifacts 6"':
    "The Artifacts tab is Documents (root version 183, R2): the view row's control for the issue's documents and files.",
  'tab "Activity"': "The Activity tab is Details' History (part M, root version 183).",
  'region "Activity"': "The Activity tab's list is Details' History (part M, root version 183).",
  'tab "Decisions"': "The Decisions tab is the Decisions view of the view row (R2).",
  'tab "Collaborators"':
    "The Collaborators tab is Details' Collaborators control (part M, root version 183).",
  'button "All"': FILTER_REASON,
  'button "Open"': FILTER_REASON,
  'button "Closed"': FILTER_REASON,
  'button "Show fields"':
    "The conversation's handoff cards are the history's handoff lines, whose fields are drawn open until the reader folds them, so the toggle reads Hide fields (R15, `HistoryHandoff`).",
  'button "Referenced by (2)"': DETAILS_FACTS_REASON,
  'button "Referenced by (13)"': DETAILS_FACTS_REASON,
  'button "Write a reply"':
    "A collapsed thread's Write a reply is the Reply of the row that takes a reply, which sets the line of the box at the foot of the page (R16, part L's `IssueComposer`).",
  'form "Comment composer"':
    "Today's composer is the box at the foot of the page (part L's `IssueComposer`), whose form a screen reader reads by the page's word for it, Draft (`CONTROL_LABELS.composer_form`, decision 527); its field and its Send keep their names, Comment and Send.",
  'button "Copy reference dispatch://LAY-2/comment/<id>"': COPY_REFERENCE_REASON,
  'button "Copy reference dispatch://LAY-2/message/<id>"': COPY_REFERENCE_REASON,
  'button "Reopen issue"':
    "Close and Reopen are behind the identity block's one actions control (R11).",
  'button "Upload artifact"':
    "The upload's file chooser is Documents' own (R2), named by its page word.",
  'searchbox "Filter artifacts"':
    "The Artifacts list's filter is Documents' filter (R2), named by its page word.",
  'button "Repository of LAY-2 acme/issue-layout-<run>"': REPOSITORY_REASON,
  'button "Status In progress"': STATUS_REASON,
  'button "Status Done"': STATUS_REASON,
  'textbox "Due date of LAY-2"': DUE_DATE_REASON,
  'link "#11 acme/issue-layout-<run>"':
    "The header's pull request link names its number and how it stands, Open, Merged or Closed (R22), where it named its number and repository.",
  'link "#2 Keep every old address, inherited"':
    "A priority the issue advances because an issue above it does is named by the priority alone; the row marks it inherited in words beside the link (R13).",
  'region "Open questions"':
    "The Decisions tab's four lists are the Decisions view's own parts (R2).",
  'region "Waiting for your review"': "As above: the part for a decision waiting on the reader.",
  'region "Your decisions"': "As above: the reader's own decisions.",
  'region "Replaced"': "As above: the decisions another replaced.",
  'button "Hide margin"':
    "The margin's collapse is Details' Close now: the panel opens over the right of the page as a drawer and closing it is its collapse (R14), the same control under the drawer's word.",
  'button "Hide sidebar"':
    "On the issue page the sidebar is the 56 px icon rail (R14), already collapsed; its one control over the navigation is the rail's foot, Open navigation, which opens the whole list over the page, or the header's on a phone.",
  'complementary "Navigation"':
    "The sidebar's landmark on the issue page is the icon rail's (R14), a navigation landmark named App so it is not taken for the whole navigation the rail's foot opens.",
  'banner ""':
    "On a phone the shell's bar was the issue page's banner, holding Dispatch, the inbox count and Menu; on the issue page the header's `☰` opens the navigation that holds them (R14), so the bar is that navigation now.",
  'button "Open review panel (1 open ask)"':
    "The phone's control that opened the panel is the header's Details control (R14); the panel it opens is the same.",
  'button "Open review panel (0 open asks)"':
    "As above, on the closed issue, which waits on no ask.",
  'complementary "Review panel"':
    "The phone's review sheet is the margin inside Details, which on the issue page is one box at every width and named as the margin is (R14); Details opens it over the whole screen.",
};

/** Links of today's page that a parent row of the outline carries (`ParentRowMapping`), keyed
 *  as `INVENTORY_RENAMES` is. */
export const INVENTORY_PARENT_ROWS: Readonly<Record<string, ParentRowMapping>> = {
  'link "The ask it answers"': {
    node: "Keep every address the old page answered",
    parent: "Which addresses must the new page still answer?",
    reason:
      "A decision's card linked the ask it answers; the outline draws the decision under that ask, its parent row, which the left arrow reaches (R4).",
  },
};

/** Why a link to a node of the old page's lists is the node's row on the new page. */
const NODE_ROW_REASON =
  "A link to a node's own block in its document is the node's row in the outline, which focus reaches (the Design's table 'Where each thing goes').";

/** Why the heading link of an agent's decision that no statement rests on is its row. */
const AGENTS_DECISION_ROW_REASON =
  "Today's Decisions tab draws each decision's heading as a link to its block of the spec. On the new page the margin's decision cards carry that link only for a decision beside the statement it shaped (`DecisionList`), so an agent's decision that no statement rests on is its own row at the Decisions view's foot, drawn when the view opens (R26), which holds the address of that block (`issue-page-n-inventory.e2e.ts`'s `expectFootRowsAddressTheirBlocks`).";

/** The headings of R7's seed's two agent's decisions that no statement rests on, which today's
 *  Decisions tab draws as links and the new page draws as rows of the Decisions view's foot. */
export const INVENTORY_FOOT_DECISIONS: readonly string[] = [
  "Fold to the frontier and not to a depth",
  "Name every state with a word and a shape",
];

/** Why a thread's header is the comment's row on the new page. */
const THREAD_ROW_REASON =
  "The spec conversation's threads are rows of the outline, a comment with its replies under its twisty (R1); the old thread card's header is the comment's row.";

/** Why a reply's link is the reply's row on the new page. */
const REPLY_ROW_REASON =
  "A reply the old thread card linked is a row of the outline, under its comment's twisty (R1).";

/** The entries of today's page that a row of the outline carries (`CarriedByRow`), keyed as
 *  `INVENTORY_RENAMES` is. */
export const INVENTORY_ROWS: Readonly<Record<string, CarriedByRow>> = {
  'tab "Children"': {
    reason:
      "The Children tab is the issue's children as rows of the outline (no children's section is drawn, root version 183's 'The children's section').",
    words: "Child 1 of the redesign",
  },
  'button "Expand thread"': { reason: THREAD_ROW_REASON, words: "Thread 1 opens here." },
  'link "View in document"': {
    reason: NODE_ROW_REASON,
    words: "This requirement is the one the tree reads first.",
  },
  'link "LAY-3 · Child 1 of the redesign"': {
    reason: CHILD_ROW_REASON,
    words: "Child 1 of the redesign",
  },
  'link "LAY-4 · Child 2 of the redesign"': {
    reason: CHILD_ROW_REASON,
    words: "Child 2 of the redesign",
  },
  'link "LAY-5 · Child 3 of the redesign"': {
    reason: CHILD_ROW_REASON,
    words: "Child 3 of the redesign",
  },
  'link "LAY-6 · Child 4 of the redesign"': {
    reason: CHILD_ROW_REASON,
    words: "Child 4 of the redesign",
  },
  'link "LAY-7 · Child 5 of the redesign"': {
    reason: CHILD_ROW_REASON,
    words: "Child 5 of the redesign",
  },
  'link "LAY-8 · Child 6 of the redesign"': {
    reason: CHILD_ROW_REASON,
    words: "Child 6 of the redesign",
  },
  'link "LAY-9 · Child 7 of the redesign"': {
    reason: CHILD_ROW_REASON,
    words: "Child 7 of the redesign",
  },
  'button "Thread 1 opens here. Its second paragraph is a block of its own. 2 replies · last reply <time>"':
    { reason: THREAD_ROW_REASON, words: "Thread 1 opens here." },
  'button "Thread 2 opens here. Its second paragraph is a block of its own. 1 reply · last reply <time>"':
    { reason: THREAD_ROW_REASON, words: "Thread 2 opens here." },
  'link "— The fold budget counts no question."': {
    reason: REPLY_ROW_REASON,
    words: "The fold budget counts no question.",
  },
  'link "— Which is why the deepest question is still on the first screen."': {
    reason: REPLY_ROW_REASON,
    words: "Which is why the deepest question is still on the first screen.",
  },
  'link "view"': {
    reason:
      "The Activity tab's link to the comment an event made: the history leaves out each event of a row the outline draws, a comment created among them, so the comment's row is where it stands (`history-model.ts`, part M's R15).",
    words: "Thread 1 opens here.",
  },
  'link "Recorder (issue layout)"': {
    reason:
      "The Activity tab's link to the session that recorded a result: the history leaves out a result recorded against a check, so the result's row, which names who wrote it, is where it stands (`history-model.ts`, part M's R15).",
    words: "Written by an agent Recorder (issue layout)",
  },
  'link "Requirement 6 of the redesign stands on a row of its own."': {
    reason: NODE_ROW_REASON,
    words: "Requirement 6 of the redesign stands on a row of its own.",
  },
  'link "Requirement 7 of the redesign stands on a row of its own."': {
    reason: NODE_ROW_REASON,
    words: "Requirement 7 of the redesign stands on a row of its own.",
  },
  'link "Requirement 8 of the redesign stands on a row of its own."': {
    reason: NODE_ROW_REASON,
    words: "Requirement 8 of the redesign stands on a row of its own.",
  },
  'link "Task 1 of the redesign is one step of the build."': {
    reason: NODE_ROW_REASON,
    words: "Task 1 of the redesign is one step of the build.",
  },
  'link "Task 2 of the redesign is one step of the build."': {
    reason: NODE_ROW_REASON,
    words: "Task 2 of the redesign is one step of the build.",
  },
  'link "Task 3 of the redesign is one step of the build."': {
    reason: NODE_ROW_REASON,
    words: "Task 3 of the redesign is one step of the build.",
  },
  'link "Task 4 of the redesign is one step of the build."': {
    reason: NODE_ROW_REASON,
    words: "Task 4 of the redesign is one step of the build.",
  },
  'link "Task 5 of the redesign is one step of the build."': {
    reason: NODE_ROW_REASON,
    words: "Task 5 of the redesign is one step of the build.",
  },
  'link "Task 6 of the redesign is one step of the build."': {
    reason: NODE_ROW_REASON,
    words: "Task 6 of the redesign is one step of the build.",
  },
  'link "Task 7 of the redesign is one step of the build."': {
    reason: NODE_ROW_REASON,
    words: "Task 7 of the redesign is one step of the build.",
  },
  'link "Task 8 of the redesign is one step of the build."': {
    reason: NODE_ROW_REASON,
    words: "Task 8 of the redesign is one step of the build.",
  },
  'link "Task 9 of the redesign is one step of the build."': {
    reason: NODE_ROW_REASON,
    words: "Task 9 of the redesign is one step of the build.",
  },
  ...Object.fromEntries(
    INVENTORY_FOOT_DECISIONS.map((heading) => [
      `link "${heading}"`,
      { reason: AGENTS_DECISION_ROW_REASON, words: heading },
    ])
  ),
};

/**
 * What only part L's box carries (part N's R11). Part L is on `main`, and `slots/foot.tsx` draws
 * its box at the foot of the page, so the list is empty: the inventory row reads each name of
 * today's composer again, as the fixture recorded it in every state, in the box or under the
 * name `INVENTORY_RENAMES` gives it there. The message route's button, `Messages default to
 * <agent>`, is no name of the box: Details' Route row carries it (R13), so it is read there.
 */
export const AWAITING_THE_BOX: readonly string[] = [];

/**
 * What only Threads carries (part N's R11), which follows this part: the names of today's page,
 * as the fixture records them, whose only new home is Threads. The inventory row looks for none
 * of them and fails if the page offers one; Threads' pull request empties this list, and the row
 * then reads each of them again. It is empty: the fixture holds no name that is New thread's
 * alone. New thread, the control that sends a message to an agent with an @ mention from
 * Threads, is a control of the new page that the old page did not draw, so no recording holds
 * it; today's composer, which also sends such a message, is carried by part L's box, which is on
 * `main` and offers its names, so listing them here would make this row fail.
 */
export const AWAITING_THREADS: readonly string[] = [];

// ---------------------------------------------------------------------------------------------
// R21: the load bound on the largest issues (`c-scale-whole`, the plan's g14).
// ---------------------------------------------------------------------------------------------

/** R21's numbers, which no copy, control or width moves. */
const SCALE_LIMITS = {
  /** The rows Dashboard's list draws before the control that draws its next five. */
  dashboardPage: 5,
  /** The rows a list of Details draws before the control that draws its next 20. */
  detailsPage: 20,
  /** The rows Documents' list draws before the control that draws its next 20. */
  documentsPage: 20,
  /** Milliseconds to the first byte of a read's answer, at the 90th percentile of its timed
   *  sends. */
  firstByteMs: 200,
  /** The entries the history draws before the control that draws its next 20. */
  historyPage: 20,
  /** Bytes of JSON one cold load receives, summed from the decoded bodies of its answers: 2 MB. */
  jsonBytes: 2_000_000,
  /** Requests under `/api/` one cold load sends between navigation and network idle. */
  requests: 40,
  /** How many times the row sends each read of a load through the page's own session... */
  sends: 35,
  /** ...of which the first are warm-ups, left out of its times: 30 are timed. */
  warmUps: 5,
} as const;

/**
 * The bounds of R21 that a part's code holds, by the names `AWAITING_SCALE` gives them and a
 * failure prints: Dashboard's list of five; Documents' list of 20 (R2's); part M's, the history's
 * 20 entries and Details' lists of 20, which the row reads in Details opened after the
 * Conversation's cold load, since Details draws closed on every load (`openDetails` in
 * `e2e/issue-page.ts`); and part T's: the comments read 200 at a time and, on each load whose
 * tree holds every comment, its 2 MB, its 40 requests and the 200 ms of its names reads
 * (`GET /api/v1/reference-targets`), a node's first 50 children and the children's section's 20
 * rows. Threads' 20 rows wait with `AWAITING_THREADS` (R11): the view row draws no Threads on
 * this branch.
 */
const SCALE_BOUNDS = [
  "Dashboard's list",
  "Documents' list",
  "the history",
  "Details' lists",
  "the comments read",
  "the 2 MB of a load whose tree holds every comment",
  "the 40 requests of a load whose tree holds every comment",
  "the 200 ms of the names reads of a load whose tree holds every comment",
  "a node's first 50 children",
  "the children's section's 20 rows",
] as const;

export type ScaleBound = (typeof SCALE_BOUNDS)[number];

/** The bounds of `SCALE_BOUNDS` the row reads wherever `AWAITING_SCALE` does not name them. A
 *  node's first 50 children and the children's section's 20 rows are not among them: the outline
 *  of this branch draws every child of a node and no children's section, so the control their
 *  reading finds is part T's own, and part T's pull request adds their reading here as it takes
 *  their entries off `AWAITING_SCALE`. Until one of the two holds each bound, the row fails
 *  (`unheldScaleBounds`). */
const SCALE_BOUNDS_READ: readonly ScaleBound[] = [
  "Dashboard's list",
  "Documents' list",
  "the history",
  "Details' lists",
  "the comments read",
  "the 2 MB of a load whose tree holds every comment",
  "the 40 requests of a load whose tree holds every comment",
  "the 200 ms of the names reads of a load whose tree holds every comment",
];

/** How the row finds that a bound's owner's code is under the tested head: a read that only the
 *  owner's code makes, in the load of any of `controls`; a control that only the owner's code
 *  draws, in the load of `preset`; or one that it draws in Details, which the row opens after the
 *  Conversation's cold load (`readScaleLoad`). */
export type OwnerSign =
  | {
      readonly controls: readonly Preset[];
      readonly kind: "read";
      readonly method: string;
      /** The read's route as `apiRoute` (`e2e/traffic.ts`) writes it. */
      readonly route: string;
    }
  | {
      readonly control: (page: Page) => Locator;
      readonly kind: "control";
      readonly preset: Preset;
    }
  | {
      readonly control: (page: Page) => Locator;
      readonly kind: "details";
    };

/** One bound whose owner's code is not under the tested head (`AWAITING_SCALE`). */
export interface AwaitedBound {
  readonly bound: ScaleBound;
  /** The part that brings the bound's code. */
  readonly owner: string;
  readonly sign: OwnerSign;
}

/** The controls of the view row that draw the outline. */
const OUTLINE_CONTROLS: readonly Preset[] = [
  "conversation",
  "spec",
  "verification",
  "plan",
  "decisions",
];

/** Part T's sign (R21): the tree read, which only part T's code makes, in the load of a control
 *  that draws the outline. `main`'s outline reads the comments whole instead
 *  (`useIssueTree.ts`' `issueCommentsQuery`). */
const TREE_READ: OwnerSign = {
  controls: OUTLINE_CONTROLS,
  kind: "read",
  method: "GET",
  route: "/api/v1/issues/:id/tree",
};

/** Part T of the root issue, which brings the tree read. */
const PART_T = "part T";

/**
 * Each bound of R21 whose owner's code is not under the tested head, on `main` or on a branch
 * this part holds, with its owner and its sign (spec version 85's R21). Of the owners INV-7 names,
 * part T's entries alone are here: part M's code and Dashboard's are under this part's head, so
 * the row reads Dashboard's list, whose sign is the control that draws its next five
 * (`dashboardNextFive`), and the history and Details' lists, whose sign is a control of theirs
 * that says how many are left. The row reads no bound listed here, and fails with
 * `AWAITING_SCALE names a bound whose owner is under the head: <bound>` wherever it finds the
 * bound's sign, so each bound is held from the merge that brings its owner, of `main` or of the
 * owner's branch: part T's pull request empties this list.
 */
export const AWAITING_SCALE: readonly AwaitedBound[] = [
  { bound: "the comments read", owner: PART_T, sign: TREE_READ },
  { bound: "the 2 MB of a load whose tree holds every comment", owner: PART_T, sign: TREE_READ },
  {
    bound: "the 40 requests of a load whose tree holds every comment",
    owner: PART_T,
    sign: TREE_READ,
  },
  {
    bound: "the 200 ms of the names reads of a load whose tree holds every comment",
    owner: PART_T,
    sign: TREE_READ,
  },
  { bound: "a node's first 50 children", owner: PART_T, sign: TREE_READ },
  { bound: "the children's section's 20 rows", owner: PART_T, sign: TREE_READ },
];

/** Whether `AWAITING_SCALE` names `bound`. */
function awaitsScale(bound: ScaleBound): boolean {
  return AWAITING_SCALE.some((entry) => entry.bound === bound);
}

/** Each bound of R21 that the row does not read and `AWAITING_SCALE` does not name. */
export function unheldScaleBounds(): ScaleBound[] {
  return SCALE_BOUNDS.filter((bound) => !SCALE_BOUNDS_READ.includes(bound) && !awaitsScale(bound));
}

/** The control under Dashboard's list that draws its next five and says how many are left,
 *  "Show the next five · 1 left" (`WaitingList.tsx`): what the row reads the list's count by, and
 *  Dashboard's sign. */
function dashboardNextFive(page: Page): Locator {
  return dashboardWaiting(page).getByRole("button", {
    name: new RegExp(`^${DASHBOARD_WORDS.next_five}\\b`, "u"),
  });
}

/** Prints one reading of R21's row and keeps it among the row's annotations, under `type`. */
function report(type: string, line: string): void {
  console.log(line);
  test.info().annotations.push({ description: line, type });
}

/** One GET under `/api/` a cold load sent, as the row sends it again: its path and query, its
 *  route, the headers the page sent it with, and the status the page's own answer took, which
 *  stays undefined where the page's read got none. */
interface ScaleRead {
  readonly address: string;
  readonly headers: Readonly<Record<string, string>>;
  readonly route: string;
  status: number | undefined;
}

/** What one cold load sends and receives, from before its navigation: its requests under
 *  `/api/` (`watchApiRequests`), each distinct GET among them as the row sends it again, and the
 *  bytes of every JSON answer, read from the decoded bodies the browser received, with each answer
 *  whose body could not be read. */
function watchScaleLoad(page: Page) {
  const api = watchApiRequests(page);
  const reads = new Map<string, ScaleRead>();
  const bodies: Promise<number | string>[] = [];
  const onRequest = (request: Request) => {
    const url = new URL(request.url());
    const address = `${url.pathname}${url.search}`;
    if (request.method() !== "GET" || !url.pathname.startsWith("/api/") || reads.has(address)) {
      return;
    }
    const route = apiRoute(url.pathname);
    reads.set(address, { address, headers: request.headers(), route, status: undefined });
  };
  const onResponse = (response: Response) => {
    const url = new URL(response.url());
    if (isLiveSocket(url)) return;
    const read = reads.get(`${url.pathname}${url.search}`);
    if (read !== undefined && read.status === undefined && response.request().method() === "GET") {
      read.status = response.status();
    }
    if (!(response.headers()["content-type"] ?? "").includes("json")) return;
    bodies.push(
      response.body().then(
        (body) => body.length,
        () => response.url()
      )
    );
  };
  page.on("request", onRequest);
  page.on("response", onResponse);
  return {
    api,
    json: async (): Promise<{ readonly bytes: number; readonly unread: readonly string[] }> => {
      const answers = await Promise.all(bodies);
      const sizes = answers.filter((answer) => typeof answer === "number");
      return {
        bytes: sizes.reduce((sum, size) => sum + size, 0),
        unread: answers.filter((answer) => typeof answer === "string"),
      };
    },
    reads: (): readonly ScaleRead[] => [...reads.values()],
    /** Stops the census: no later request or answer of the page is read. */
    stop: (): void => {
      page.off("request", onRequest);
      page.off("response", onResponse);
    },
  };
}

/** Each route of `requests` that addresses, in its path, more than one node of one of `lists`: a
 *  read sent once for each node, which R21 allows a load none of. A batched read names its nodes
 *  in its query, in one request, and is no such read. */
function readsPerNode(requests: readonly ApiRequest[], lists: readonly ScaleNodes[]): string[] {
  const found: string[] = [];
  for (const list of lists) {
    const named = new Map<string, Set<string>>();
    for (const request of requests) {
      const route = `${request.method} ${request.route}`;
      for (const segment of (request.path.split("?")[0] ?? "").split("/")) {
        const id = decodeURIComponent(segment);
        if (list.ids.has(id)) named.set(route, (named.get(route) ?? new Set<string>()).add(id));
      }
    }
    for (const [route, ids] of named) {
      if (ids.size > 1) found.push(`${route}, one for each of ${ids.size} ${list.noun}`);
    }
  }
  return found;
}

/**
 * Sends `read` `SCALE_LIMITS.sends` times, one after another, through the page's own session
 * (`page.request`, with the context's cookies and the headers the page sent it with), and
 * answers the times to the first byte of the answers after the warm-ups: each answer's
 * `responseStart` less its `requestStart` (`APIResponse.timing()`, both in milliseconds from its
 * `startTime`), which is the server's time to its first byte, not the download of the whole body.
 * Every send must be answered as the page's own read was, and a timing that is missing (-1) or
 * runs backwards fails rather than being dropped. Only reads are sent, so no send writes.
 */
async function firstByteTimes(page: Page, read: ScaleRead): Promise<number[]> {
  const times: number[] = [];
  let answered = read.status;
  for (let send = 1; send <= SCALE_LIMITS.sends; send += 1) {
    const response = await page.request.get(read.address, { headers: read.headers });
    const status = response.status();
    const { requestStart, responseStart } = response.timing();
    await response.dispose();
    answered ??= status;
    if (status !== answered) {
      throw new Error(
        `GET ${read.address} was answered ${status} at send ${send}, where ${read.status === undefined ? "its first send" : "the page's own read"} was answered ${answered}`
      );
    }
    if (send <= SCALE_LIMITS.warmUps) continue;
    if (requestStart < 0 || responseStart < requestStart) {
      throw new Error(
        `GET ${read.address}'s send ${send} gives no time to its first byte: its request started at ${requestStart} ms and its answer at ${responseStart} ms`
      );
    }
    times.push(responseStart - requestStart);
  }
  return times;
}

/** Fails, naming each bound of `AWAITING_SCALE` whose owner's sign `place` shows - the load of a
 *  control, or Details opened after the Conversation's - with `AWAITING_SCALE names a bound whose
 *  owner is under the head: <bound>`: the sign's read among `requests`, the load's, or its
 *  control drawn, read once the page has settled on it. */
async function failOnOwnerSigns(
  page: Page,
  place: Preset | "details",
  requests: readonly ApiRequest[]
): Promise<void> {
  const shown: ScaleBound[] = [];
  for (const { bound, sign } of AWAITING_SCALE) {
    if (sign.kind === "read") {
      const { method, route } = sign;
      const sent = requests.some((request) => request.method === method && request.route === route);
      if (sent && place !== "details" && sign.controls.includes(place)) shown.push(bound);
    } else if (sign.kind === "details" ? place === "details" : sign.preset === place) {
      const drawn = await settledValue(`${bound}'s sign`, () => sign.control(page).count());
      if (drawn > 0) shown.push(bound);
    }
  }
  if (shown.length > 0) {
    throw new Error(
      `AWAITING_SCALE names a bound whose owner is under the head: ${shown.join("; ")}`
    );
  }
}

/**
 * Draw wait for the copy of the issue with the most comments alone (`SCALE_COPIES[0]`, decision
 * 503): while `main`'s outline still renders all 9,272 rows of its comments read at once (until
 * part T's tree read lands), probe Job `e2e-rows-9pkrd` at `37d1efb9` measured the view row at
 * 18.7–33.0 s at 1440 px, and at 27.7 s at 390 px (all 9,272 rows drawn). The reads of the active
 * control (`expectActiveControl`) take it too: in run `46010521078` at `d5afe3d2`, shard 1, one
 * `isVisible()` probe of the toolbar answered after 15.0 s while `main`'s outline drew all 9,272
 * rows. That copy's first load takes `gotoIssueOnItsFirstLoad`'s deadline instead. Every other
 * copy (the issue with the most parts, the issue at the 99th percentile) and every other wait
 * keeps the default 15 s.
 */
const MOST_COMMENTS_DRAW_TIMEOUT_MS = 60_000;

/** The one deadline of `gotoIssueOnItsFirstLoad`, counted from just before its navigation. */
const FIRST_LOAD_DEADLINE_MS = 180_000;

/**
 * Opens `path` as `gotoIssue` (`e2e/issue-page.ts`) does, for the first load of a row whose page
 * draws its root and answers its issue read later than `gotoIssue`'s 15 s waits under four
 * workers on 4 CPUs: it waits for `[data-issue-page]` and then for `issueRead`'s column or
 * heading, with `gotoIssue`'s and `issueRead`'s failure messages, each wait taking what is left
 * of one deadline, `FIRST_LOAD_DEADLINE_MS` from just before the navigation, and never less than
 * 1 ms. The navigation takes no timeout here: `playwright.config.ts` sets no `navigationTimeout`,
 * and Playwright then gives a navigation no deadline at all, not the action timeout.
 *
 * The wait is for the first load alone, and every reading after it keeps its own wait. The
 * page's time to its first screen is R43's, owed on the load-time part, and the root's
 * `c-load-time` check reads it. The deadline is twice the slowest answered issue read measured.
 * The loads measured, each by its three times from the navigation (root drawn, issue read sent,
 * issue read answered), in builds Jobs:
 * - `e2e-rows-4h5h9`: no view at 1440 px, 27.2 s, 35.1 s, 86.0 s; at 1280 px, 20.2 s, 30.0 s,
 *   73.4 s;
 * - `e2e-rows-rs5fc`: 1440 px, 24.2 s, 32.0 s, 78.0 s; 1280 px, 20.0 s, 29.4 s, 71.3 s;
 * - `e2e-rows-z9bpp`: 1440 px, 24.5 s, 32.9 s, 79.6 s; 1280 px, 20.9 s, 30.8 s, 75.2 s.
 * The rows that failed `gotoIssue`'s 15 s root wait under four workers: the no-view rows at 1440
 * and 1280 px (builds Job `e2e-rows-tphw7`), the comments copy on chromium and iphone
 * (`e2e-rows-zkn7c`), and "the header fits its labels within 50 ms of a load" on chromium
 * (`e2e-rows-nvhkg`).
 */
export async function gotoIssueOnItsFirstLoad(page: Page, path: string): Promise<void> {
  const deadline = Date.now() + FIRST_LOAD_DEADLINE_MS;
  await page.goto(path);
  await expect(issuePage(page), `${path} drew no [data-issue-page]`).toHaveCount(1, {
    timeout: Math.max(1, deadline - Date.now()),
  });
  await expect(
    page
      .getByTestId("issue-column")
      .or(issuePage(page).getByRole("heading", { level: 1 }))
      .first(),
    `${path} is still loading its issue`
  ).toBeVisible({ timeout: Math.max(1, deadline - Date.now()) });
}

/** Opens `path` for `readScaleLoad`: the copy of the issue with the most comments alone takes
 *  its first load's own deadline (`gotoIssueOnItsFirstLoad`); every other copy uses
 *  `gotoIssue`'s default 15 s. */
async function gotoScaleIssue(page: Page, copy: ScaleCopy, path: string): Promise<void> {
  if (copy.census !== SCALE_COPIES[0]) {
    await gotoIssue(page, path);
    return;
  }
  await gotoIssueOnItsFirstLoad(page, path);
}

/** Waits until the load of `preset` draws what the row reads: Dashboard with its list read
 *  (`expectDashboardDrawn`); else the control on, and Documents' list with its rows, or the
 *  outline under a control that draws it. The longer view-row wait applies only to the
 *  largest comments copy. The outline and list checks keep their own waits. */
async function expectScaleControlDrawn(
  page: Page,
  preset: Preset,
  where: string,
  drawTimeoutMs?: number
): Promise<void> {
  if (drawTimeoutMs !== undefined) {
    await expect(
      presetToolbar(page).or(presetChooser(page)).first(),
      `${where} draws no view row`
    ).toBeVisible({ timeout: drawTimeoutMs });
  }
  if (preset === "dashboard") {
    await expectDashboardDrawn(page, where);
    return;
  }
  // Run `46010521078` at `d5afe3d2`, shard 1: one `isVisible()` probe of the toolbar answered
  // after 15.0 s while `main`'s outline drew all 9,272 rows, so the active control's reads take
  // the view row's wait.
  await expectActiveControl(page, preset, drawTimeoutMs);
  if (preset === "documents") {
    await expect(documentsList(page), `${where} draws no Documents' list`).toBeVisible();
    await expect(documentsRows(page).first(), `${where} draws no row in its list`).toBeVisible();
  } else if (OUTLINE_CONTROLS.includes(preset)) {
    await expectIssuePageDrawn(page);
  }
}

/** Fails unless Dashboard's list draws at most its page of five, with the control that says how
 *  many of the copy's things that wait are left. The count it draws, the seed's six, is what
 *  puts the list past its page, and is asserted first. */
async function expectDashboardPaged(
  page: Page,
  copy: ScaleCopy,
  where: string,
  leg: string
): Promise<void> {
  const waiting = dashboardWaiting(page);
  const reading = await settledValue(`${where}: Dashboard's list`, async () => ({
    count: (await waiting.getByTestId("dashboard-waiting-count").innerText()).trim(),
    drawn: await waiting.locator('[data-testid^="dashboard-item-"]').count(),
    more: await wordsOf(dashboardNextFive(page)),
  }));
  report(
    "scale-list",
    `SCALE list ${leg}: Dashboard's list counts ${reading.count}, draws ${reading.drawn}, under it ${JSON.stringify(reading.more)}`
  );
  expect(
    reading.count,
    `${where} counts ${reading.count} things that wait on the reader, not the ${copy.waiting} the seed wrote`
  ).toBe(String(copy.waiting));
  expect
    .soft(
      reading.drawn,
      `${where}: Dashboard's list draws ${reading.drawn} of its ${copy.waiting} items, more than its page of ${SCALE_LIMITS.dashboardPage}`
    )
    .toBeLessThanOrEqual(SCALE_LIMITS.dashboardPage);
  expect
    .soft(
      reading.more,
      `${where}: Dashboard's list draws no control that says how many of its ${copy.waiting} items are left`
    )
    .toEqual([
      `${DASHBOARD_WORDS.next_five} · ${copy.waiting - reading.drawn} ${DASHBOARD_WORDS.left}`,
    ]);
}

/** Fails unless Documents' list draws at most its page of 20 rows, with the control that says how
 *  many of the documents and files the issue read lists are left (`showMoreControl`). */
async function expectDocumentsPaged(
  page: Page,
  copy: ScaleCopy,
  where: string,
  leg: string
): Promise<void> {
  const reading = await settledValue(`${where}: Documents' list`, async () => ({
    drawn: await documentsRows(page).count(),
    more: await wordsOf(showMoreControl(documentsList(page))),
  }));
  report(
    "scale-list",
    `SCALE list ${leg}: Documents' list draws ${reading.drawn} of ${copy.listed}, under it ${JSON.stringify(reading.more)}`
  );
  expect
    .soft(
      reading.drawn,
      `${where}: Documents' list draws ${reading.drawn} rows of the ${copy.listed} documents and files, more than its page of ${SCALE_LIMITS.documentsPage}`
    )
    .toBeLessThanOrEqual(SCALE_LIMITS.documentsPage);
  expect
    .soft(
      reading.more,
      `${where}: Documents' list draws no control that says how many of its ${copy.listed} documents and files are left`
    )
    .toEqual([showMoreName(copy.listed - reading.drawn)]);
}

/** What each control `controls` finds says, each with its runs of space made one: the words of a
 *  list's Show more. */
async function wordsOf(controls: Locator): Promise<string[]> {
  return (await controls.allTextContents()).map((text) => text.replace(/\s+/gu, " ").trim());
}

/**
 * Opens Details on the page of the Conversation's cold load, whose census `readScaleLoad` has
 * taken, so nothing the open reads counts in that load, and reads each list of Details that holds
 * more than its page on the copy (R21, part M's): the history, which Details draws under its
 * properties 20 entries at a time, under a Show more that says how many of the entries read are
 * left, with "+" while an older page of the log is unread (`IssueHistory.tsx`); its Files, every
 * document and file of the issue, 20 at a time (`IssueMargin.tsx`); and Referenced by, where more
 * than 20 things reference the issue, which its control reads once pressed. Details' other lists -
 * its pull requests, links, components and subscribers, the issues that wait on this one and the
 * reader's pins - hold none of the copy's records. A listed owner's sign that Details shows fails
 * the row (`failOnOwnerSigns`).
 */
async function expectDetailsPaged(
  page: Page,
  copy: ScaleCopy,
  where: string,
  leg: string,
  awaited: (bound: ScaleBound) => boolean
): Promise<void> {
  await openDetails(page);
  await failOnOwnerSigns(page, "details", []);
  const opened = `${where}, with Details opened after it`;
  if (!awaited("the history")) {
    await expect(historyPanel(page), `${opened}: Details draws no history`).toBeVisible();
    // What the history's Show more says, read once the history has drawn one of its states.
    const control = await historyShowMoreState(page);
    const history = await settledValue(`${opened}: the history`, async () => ({
      drawn: await historyEntries(page).count(),
      more: await wordsOf(historyShowMore(page)),
    }));
    report(
      "scale-list",
      `SCALE list ${leg} Details: the history draws ${history.drawn} entries, under it ${JSON.stringify(history.more)}, its Show more ${control}`
    );
    expect
      .soft(
        history.drawn,
        `${opened}: the history draws ${history.drawn} entries, more than its page of ${SCALE_LIMITS.historyPage}`
      )
      .toBeLessThanOrEqual(SCALE_LIMITS.historyPage);
    expect
      .soft(
        control,
        `${opened}: the history draws no control that says how many entries are left: ${JSON.stringify(history.more)}`
      )
      .toBe("counted");
  }
  if (awaited("Details' lists")) return;
  const files = marginShell(page).getByTestId("issue-files");
  await expect(files, `${opened}: Details draws no list of the issue's files`).toBeVisible();
  const listed = await settledValue(`${opened}: Details' Files`, async () => ({
    drawn: await files.getByRole("listitem").count(),
    // The list's Show more stands under it, in the row that holds it.
    more: await wordsOf(showMoreControl(files.locator(".."))),
  }));
  report(
    "scale-list",
    `SCALE list ${leg} Details: Files draws ${listed.drawn} of ${copy.listed}, under it ${JSON.stringify(listed.more)}`
  );
  expect
    .soft(
      listed.drawn,
      `${opened}: Details' Files draws ${listed.drawn} rows of the ${copy.listed} documents and files, more than its page of ${SCALE_LIMITS.detailsPage}`
    )
    .toBeLessThanOrEqual(SCALE_LIMITS.detailsPage);
  expect
    .soft(
      listed.more,
      `${opened}: Details' Files draws no control that says how many of its ${copy.listed} documents and files are left`
    )
    .toEqual([showMoreName(copy.listed - listed.drawn)]);
  if (copy.referencedBy <= SCALE_LIMITS.detailsPage) {
    report(
      "scale-list",
      `SCALE list ${leg} Details: Referenced by holds ${copy.referencedBy}, no more than its page`
    );
    return;
  }
  await marginShell(page)
    .getByRole("button", { name: new RegExp(`^${PROPERTY_LABELS.referenced_by}`, "u") })
    .click();
  const references = marginShell(page).getByRole("region", {
    exact: true,
    name: PROPERTY_LABELS.referenced_by,
  });
  const rows = references.locator("[data-reference-rows]");
  await expect(rows.first(), `${opened}: Referenced by draws no row`).toBeVisible();
  const referenced = await settledValue(`${opened}: Referenced by`, async () => ({
    drawn: await rows.count(),
    more: await wordsOf(showMoreControl(references)),
  }));
  report(
    "scale-list",
    `SCALE list ${leg} Details: Referenced by draws ${referenced.drawn} of ${copy.referencedBy}, under it ${JSON.stringify(referenced.more)}`
  );
  expect
    .soft(
      referenced.drawn,
      `${opened}: Referenced by draws ${referenced.drawn} rows, more than its page of ${SCALE_LIMITS.detailsPage}`
    )
    .toBeLessThanOrEqual(SCALE_LIMITS.detailsPage);
  expect
    .soft(
      referenced.more,
      `${opened}: Referenced by draws no control that says how many of what references the issue are left`
    )
    .toHaveLength(1);
}

/**
 * One cold load of `preset`'s address on `copy`, in the new context `page` is the first page of,
 * signed in as `reader`, who has read nothing of the copy, read as R21 reads it: at most 40
 * requests under `/api/` between navigation and network idle (`expectLoadSettled`) and none per
 * node (`readsPerNode`), at most 2 MB of JSON, `assertPageFits`, Dashboard's list and Documents'
 * list each at most its page with the control that says how many are left, and then each distinct
 * read of the load that no load before it made (`timed`) sent 35 times through the page's own
 * session (`firstByteTimes`), each at most 200 ms to its first byte at the 90th percentile of the
 * last 30. After the Conversation's load, and outside its census, it opens Details and reads the
 * history and Details' lists (`expectDetailsPaged`). A bound `AWAITING_SCALE` names is not read,
 * and is printed as awaited where it applies; the load fails at once where it shows a listed
 * owner's sign (`failOnOwnerSigns`). A bound that fails is recorded (`expect.soft`), so one run
 * names every bound a copy, a control and a width breaks, and the row fails at its end. A load
 * reads every comment where it sends the issue's whole comments read, which is how `main`'s
 * outline builds its tree.
 */
export async function readScaleLoad(
  page: Page,
  copy: ScaleCopy,
  preset: Preset,
  reader: string,
  timed: Set<string>
): Promise<void> {
  const width = page.viewportSize()?.width ?? 0;
  const leg = `${copy.census} ${preset} ${width} px`;
  const where = `the cold load of ${PRESET_NAMES[preset]} on the copy of ${copy.census} (${copy.key}) at ${width} px`;
  expect(
    (await getMyState(reader))[copy.key]?.last_read_seq ?? 0,
    `${reader} has read ${copy.key} before ${where}, so it is no load of a person who never read it`
  ).toBe(0);

  const load = watchScaleLoad(page);
  const drawTimeoutMs = copy.census === SCALE_COPIES[0] ? MOST_COMMENTS_DRAW_TIMEOUT_MS : undefined;
  await gotoScaleIssue(page, copy, presetPath(copy.key, preset));
  await expectScaleControlDrawn(page, preset, where, drawTimeoutMs);
  await expectLoadSettled(load.api);
  // What the load sent between navigation and network idle; a poll the page sends later is no
  // part of it.
  const requests = [...load.api.requests];
  const reads = load.reads();
  const routes = load.api.byRoute().map(({ count, route }) => `${count} × ${route}`);
  const json = await load.json();
  load.stop();
  const comments = `/api/v1/issues/${copy.key}/comments`;
  const whole = requests.some((request) => request.method === "GET" && request.path === comments);
  report(
    "scale-load",
    `SCALE load ${leg}: ${requests.length} requests under /api/, ${json.bytes} bytes of JSON (${json.unread.length} answers unread), ${whole ? "its tree holds every comment" : "no read of every comment"}; ${routes.join(", ")}`
  );

  await failOnOwnerSigns(page, preset, requests);
  /** Whether `AWAITING_SCALE` names `bound`, which the load then leaves unread, saying so. */
  const awaited = (bound: ScaleBound): boolean => {
    if (!awaitsScale(bound)) return false;
    report("scale-awaited", `SCALE awaited ${leg}: ${bound}`);
    return true;
  };

  if (!(whole && awaited("the 40 requests of a load whose tree holds every comment"))) {
    expect
      .soft(
        requests.length,
        `${where} sent ${requests.length} requests under /api/ between navigation and network idle, more than ${SCALE_LIMITS.requests}: ${routes.join(", ")}`
      )
      .toBeLessThanOrEqual(SCALE_LIMITS.requests);
  }
  expect.soft(readsPerNode(requests, copy.nodes), `${where} sent a read per node`).toEqual([]);
  if (!(whole && awaited("the 2 MB of a load whose tree holds every comment"))) {
    expect
      .soft(json.unread, `${where}: answers whose JSON was not read, so the load has no total`)
      .toEqual([]);
    expect
      .soft(json.bytes, `${where} received ${json.bytes} bytes of JSON, more than 2 MB`)
      .toBeLessThanOrEqual(SCALE_LIMITS.jsonBytes);
  }

  if (preset === "dashboard" && !awaited("Dashboard's list")) {
    await expectDashboardPaged(page, copy, where, leg);
  }
  if (preset === "documents" && !awaited("Documents' list")) {
    await expectDocumentsPaged(page, copy, where, leg);
  }
  await assertPageFits(page);

  const names =
    whole && awaited("the 200 ms of the names reads of a load whose tree holds every comment");
  for (const read of reads) {
    if (timed.has(read.address)) continue;
    if (
      (read.address === comments && awaitsScale("the comments read")) ||
      (names && read.route === "/api/v1/reference-targets")
    ) {
      report("scale-awaited", `SCALE awaited ${leg}: the 200 ms of GET ${read.address}`);
      continue;
    }
    timed.add(read.address);
    const times = await firstByteTimes(page, read);
    const sorted = [...times].sort((a, b) => a - b);
    // The 90th percentile by nearest rank: the 27th of the 30 times.
    const p90 = sorted[Math.ceil(sorted.length * 0.9) - 1] ?? Number.POSITIVE_INFINITY;
    const spread = `${p90.toFixed(1)} ms at the 90th percentile of ${times.length}, ${sorted[0]?.toFixed(1)} to ${sorted.at(-1)?.toFixed(1)} ms`;
    report("scale-read", `SCALE read ${leg}: GET ${read.address} ${spread}`);
    expect
      .soft(p90, `GET ${read.address}, a read of ${where}, answers its first byte in ${spread}`)
      .toBeLessThanOrEqual(SCALE_LIMITS.firstByteMs);
  }
  if (preset === "conversation") await expectDetailsPaged(page, copy, where, leg, awaited);
}

// ---------------------------------------------------------------------------------------------
// R23: the header draws its first label whole (decision 608, `c-first-label`, the plan's g28).
// ---------------------------------------------------------------------------------------------

/** The words `firstLabelReading` gives the count where it stands after the first chip the
 *  labels' box draws, on that chip's line. */
export const COUNT_AFTER_FIRST_CHIP = "after the first chip, on its line";

/** What the header's properties line draws of its first label (R23), read off the drawn page in
 *  one task. A chip is drawn where the labels' box is not hidden for a reading of its labels and
 *  the chip is not wholly outside the box, on the line the box clips away, as part P's
 *  `labelsReading` (`e2e/issue-page-p.ts`) tells a drawn chip from one the box does not draw. */
export interface FirstLabelReading {
  /** Where the count stands: `COUNT_AFTER_FIRST_CHIP`, its box against the first chip's where it
   *  stands anywhere else, and null where no count is drawn. */
  readonly count: string | null;
  /** Each way the first chip's words are cut: by the labels' box, which clips what it does not
   *  hold, or by the chip's own box. None where they are whole or where no chip is drawn. */
  readonly cuts: readonly string[];
  /** The words of the first chip the box draws, null where it draws none. */
  readonly first: string | null;
  /** Whether the first label's chip, at its own width, fits on the line beside the field before
   *  the labels group: the last item the line lays out before the item that holds the labels'
   *  box, then the line's gap. True where no field comes before the group, and null where the
   *  line lays out no chip. */
  readonly firstFitsBeside: boolean | null;
  /** The first chip's box against the properties line's where it is not inside it, and null
   *  where it is or where no chip is drawn. */
  readonly outsideLine: string | null;
  /** Whether the labels' box stands on a line below the field before the labels group, a line of
   *  its own; true where no field comes before the group. */
  readonly ownLine: boolean;
}

/** Reads `FirstLabelReading` on the header's properties line (`propertiesLine`). */
export function firstLabelReading(page: Page): Promise<FirstLabelReading> {
  return propertiesLine(page).evaluate((line, after) => {
    const px = (value: string) => {
      const read = Number.parseFloat(value);
      return Number.isFinite(read) ? read : 0;
    };
    const edges = (rect: DOMRect) =>
      `${rect.left.toFixed(1)}-${rect.right.toFixed(1)} x ${rect.top.toFixed(1)}-${rect.bottom.toFixed(1)}`;
    const inside = (inner: DOMRect, outer: DOMRect) =>
      inner.left >= outer.left - 0.5 &&
      inner.right <= outer.right + 0.5 &&
      inner.top >= outer.top - 0.5 &&
      inner.bottom <= outer.bottom + 0.5;
    const box = line.querySelector('[data-testid="issue-header-labels"]');
    if (box === null) throw new Error("the header draws no labels' box");
    const outer = box.getBoundingClientRect();
    const chips = [...box.querySelectorAll("[data-header-label]")];
    const drawn =
      getComputedStyle(box).visibility === "visible"
        ? chips.find((chip) => {
            const rect = chip.getBoundingClientRect();
            return !(
              rect.right <= outer.left + 0.5 ||
              rect.left >= outer.right - 0.5 ||
              rect.bottom <= outer.top + 0.5 ||
              rect.top >= outer.bottom - 0.5
            );
          })
        : undefined;
    // The line's items in the order it lays them out: an item drawn as `display: contents` lays
    // its own items out in its place. The labels group is the item that holds the box, the box
    // itself where nothing wraps it, and the field before it is the last item before that one
    // that the line lays out.
    const itemsOf = (parent: Element): Element[] =>
      [...parent.children].flatMap((child) =>
        getComputedStyle(child).display === "contents" ? itemsOf(child) : [child]
      );
    const items = itemsOf(line);
    const field = items
      .slice(
        0,
        items.findIndex((item) => item.contains(box))
      )
      .map((item) => item.getBoundingClientRect())
      .filter((rect) => rect.width > 0 && rect.height > 0)
      .at(-1);
    // Where the line's items may end: its right edge, inside its padding and its rule.
    const style = getComputedStyle(line);
    const across =
      line.getBoundingClientRect().right - px(style.paddingRight) - px(style.borderRightWidth);
    const firstWidth = chips[0]?.getBoundingClientRect().width;
    const firstFitsBeside =
      firstWidth === undefined
        ? null
        : field === undefined || field.right + px(style.columnGap) + firstWidth <= across + 0.5;
    const ownLine = field === undefined || outer.top >= field.bottom - 0.5;
    const counter = line
      .querySelector('[data-testid="issue-labels-left"]')
      ?.getBoundingClientRect();
    if (drawn === undefined) {
      return {
        count: counter === undefined ? null : `${edges(counter)}, beside no chip`,
        cuts: [],
        first: null,
        firstFitsBeside,
        outsideLine: null,
        ownLine,
      };
    }
    const rect = drawn.getBoundingClientRect();
    // The chip clips its words at its padding's edge, inside its rule.
    const chipStyle = getComputedStyle(drawn);
    const clipLeft = rect.left + px(chipStyle.borderLeftWidth);
    const clipRight = rect.right - px(chipStyle.borderRightWidth);
    const range = document.createRange();
    range.selectNodeContents(drawn);
    const words = range.getBoundingClientRect();
    const cuts: string[] = [];
    if (!inside(rect, outer)) {
      cuts.push(`the labels' box cuts it: ${edges(rect)} in ${edges(outer)}`);
    }
    if (words.left < clipLeft - 0.5 || words.right > clipRight + 0.5) {
      cuts.push(`its words run past its box: ${edges(words)} in ${edges(rect)}`);
    }
    let count: string | null = null;
    if (counter !== undefined) {
      const beside =
        counter.left >= rect.right - 0.5 && counter.top < rect.bottom && counter.bottom > rect.top;
      count = beside ? after : `${edges(counter)}, the first chip ${edges(rect)}`;
    }
    const lineBox = line.getBoundingClientRect();
    return {
      count,
      cuts,
      first: (drawn.textContent ?? "").trim(),
      firstFitsBeside,
      outsideLine: inside(rect, lineBox) ? null : `${edges(rect)} in ${edges(lineBox)}`,
      ownLine,
    };
  }, COUNT_AFTER_FIRST_CHIP);
}

/** The header's size as root R13 states it: the height from the top of the identity block to
 *  the top of the filter row, and the lines of text and control values drawn between the two,
 *  each as the words it holds, left to right. */
export interface HeaderSize {
  readonly height: number;
  readonly lines: readonly string[];
}

/** The selectors `headerSize` passes into the page. */
const HEADER_SIZE_SELECTORS = {
  filterRow: SELECTORS.filterRow,
  /** The part of the identity block that stays at the top of the screen from 761 px up: the
   *  key's row and the title (`IssueHeader.tsx`). */
  identityBand: "[data-identity-block]",
  identityBlock: SELECTORS.identityBlock,
  issuePage: SELECTORS.issuePage,
} as const;

/**
 * The header as it is drawn now, with the page at its top, counted as `headerSize` of `main`'s
 * `e2e/issue-page-n-header.e2e.ts` counts it (that row file exports nothing): the lines are those
 * of the text nodes and the controls' values that stand between the top of the identity block and
 * the top of the filter row, each text that wraps counted line by line, and a line is every piece
 * whose top lies above the lowest bottom of the pieces gathered into it. Text laid out unseen
 * (hidden, transparent, or a clipped box a pixel wide or high) is left out, as are the options of
 * a select, which stand in the list and are drawn as its value. Throws where the page draws no
 * header or no filter row.
 */
export function headerSize(page: Page): Promise<HeaderSize> {
  return page.evaluate((selectors) => {
    window.scrollTo(0, 0);
    const header = document.querySelector(`${selectors.issuePage} ${selectors.identityBlock}`);
    const band = header?.querySelector(selectors.identityBand) ?? null;
    const row = document.querySelector(`${selectors.issuePage} ${selectors.filterRow}`);
    if (header === null || band === null || row === null) {
      throw new Error("the page draws no header or no filter row");
    }
    const top = band.getBoundingClientRect().top;
    const bottom = row.getBoundingClientRect().top;
    const inBand = (box: DOMRect): boolean =>
      box.width > 0 && box.height > 0 && box.bottom > top && box.top < bottom;
    const drawn = (element: Element): boolean => {
      for (let at: Element | null = element; at !== null; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (style.visibility !== "visible" || style.opacity === "0") return false;
        const box = at.getBoundingClientRect();
        if (style.overflow !== "visible" && (box.width <= 1 || box.height <= 1)) return false;
      }
      return true;
    };
    const pieces: { bottom: number; left: number; text: string; top: number }[] = [];
    const range = document.createRange();
    const walker = document.createTreeWalker(header, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const content = node.textContent ?? "";
      const element = node.parentElement;
      if (content.trim() === "" || element === null || element.closest("select") !== null) continue;
      range.selectNodeContents(node);
      const boxes = [...range.getClientRects()].filter(inBand);
      if (boxes.length === 0 || !drawn(element)) continue;
      // A text that wraps is one box per line: each line is given the characters drawn in it.
      const words = boxes.length === 1 ? [content] : boxes.map(() => "");
      for (let at = 0; boxes.length > 1 && at < content.length; at += 1) {
        range.setStart(node, at);
        range.setEnd(node, at + 1);
        const glyph = range.getClientRects()[0];
        if (glyph === undefined) continue;
        const line = boxes.findIndex(
          (box) => glyph.top >= box.top - 1 && glyph.bottom <= box.bottom + 1
        );
        if (line >= 0) words[line] += content[at];
      }
      boxes.forEach((box, line) => {
        const text = (words[line] ?? "").replace(/\s+/g, " ").trim();
        pieces.push({ bottom: box.bottom, left: box.left, text, top: box.top });
      });
    }
    for (const control of header.querySelectorAll("select, input:not([type='hidden']), textarea")) {
      const box = control.getBoundingClientRect();
      if (!inBand(box) || !drawn(control)) continue;
      const size = Number.parseFloat(getComputedStyle(control).fontSize);
      const middle = (box.top + box.bottom) / 2;
      const text =
        control instanceof HTMLSelectElement
          ? (control.selectedOptions[0]?.textContent ?? "").trim()
          : (control as HTMLInputElement).value;
      pieces.push({ bottom: middle + size / 2, left: box.left, text, top: middle - size / 2 });
    }
    pieces.sort((a, b) => a.top - b.top);
    const lines: (typeof pieces)[] = [];
    let lineBottom = Number.NEGATIVE_INFINITY;
    for (const piece of pieces) {
      const line = lines.at(-1);
      if (line !== undefined && piece.top < lineBottom - 1) {
        line.push(piece);
        lineBottom = Math.max(lineBottom, piece.bottom);
      } else {
        lines.push([piece]);
        lineBottom = piece.bottom;
      }
    }
    return {
      height: bottom - top,
      lines: lines.map((line) =>
        line
          .sort((a, b) => a.left - b.left)
          .map((piece) => piece.text)
          .join(" ")
      ),
    };
  }, HEADER_SIZE_SELECTORS);
}

// ---------------------------------------------------------------------------------------------
// R24: each view keeps its phone column below 762 px (the plan's g33).
// ---------------------------------------------------------------------------------------------

/** Where a view's content column stands at 390 by 844 px, in CSS pixels: its left and right edges
 *  across the window, and its top edge in the document's coordinates, which a scroll does not
 *  move. */
export interface PhoneColumn {
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

/** A view whose content column the phone row reads: each control of the view row by its token,
 *  and `document` for a document opened from Documents' list. */
export type PhoneView = Preset | "document";

/**
 * Where each view's content column stands at 390 by 844 px (`PhoneColumn`), one entry per
 * `PhoneView`. R24 drew every view's content at one width from 762 px up and kept each view's own
 * phone rules, so the row "each view keeps its phone column below 762 px"
 * (`e2e/issue-page-n-views.e2e.ts`) finds each edge here, within 1 px.
 *
 * The numbers are that row's own readings with R24's change reverted. After a change that moves a
 * phone column, run the row with R24 reverted and `RECORD_PHONE_COLUMNS=1`: it compares nothing
 * and prints one line, `PHONE-COLUMNS <json>`, whose object, each edge rounded to one decimal, is
 * this table. A view the table has no entry for fails the row, which says to record it.
 */
export const PHONE_COLUMNS: Readonly<Partial<Record<PhoneView, PhoneColumn>>> = Object.freeze({
  dashboard: { left: 14, right: 376, top: 326 },
  conversation: { left: 4, right: 380, top: 326 },
  spec: { left: 4, right: 380, top: 326 },
  verification: { left: 24, right: 366, top: 336 },
  plan: { left: 24, right: 366, top: 326 },
  decisions: { left: 14, right: 376, top: 336 },
  threads: { left: 14, right: 376, top: 326 },
  documents: { left: 14, right: 376, top: 326 },
  document: { left: 14, right: 376, top: 364 },
});
// ---------------------------------------------------------------------------------------------
// R25: every act of a tall focused row stays above the box and takes a press where it is drawn.
// ---------------------------------------------------------------------------------------------

/** Which kind of seeded row draws one act of `ROW_ACTS`: an open question, or a question answered
 *  by the reader. */
export type RowActKind = "answered_own_question" | "open_question";

/** What visible effect the page draws after a press on one act of `ROW_ACTS`: aiming the box at
 *  the foot at the row, showing "Copied" beside the act, or none (Answer and Change answer set
 *  the page's writer with no caret and no target line). */
export type RowActEffect = "composer_target" | "copied" | "none";

/** One act that `RowActs` (`web/src/features/issue-page/NodeRow.tsx`) draws on a focused row. */
export interface RowActSpec {
  readonly act: "answer" | "change-answer" | "copy" | "reply";
  readonly effect: RowActEffect;
  readonly kind: RowActKind;
  readonly label: string;
  readonly selector: string;
}

/**
 * Every act `RowActs` (`web/src/features/issue-page/NodeRow.tsx`) draws under a focused row:
 * `answer` on an open question, `change-answer` on an answered question whose answer is the
 * reader's own, `reply` on any replyable row, and Copy reference (`data-row-copy`). Row 3
 * ("RowActs draws only the acts ROW_ACTS lists") fails on any button drawn inside
 * `[data-row-acts]` that is missing here, so an act added later is read at every width too.
 */
export const ROW_ACTS: readonly RowActSpec[] = [
  {
    act: "answer",
    effect: "none",
    kind: "open_question",
    label: CONTROL_LABELS.answer,
    selector: 'button[data-row-act="answer"]',
  },
  {
    act: "change-answer",
    effect: "none",
    kind: "answered_own_question",
    label: CONTROL_LABELS.change_answer,
    selector: 'button[data-row-act="change-answer"]',
  },
  {
    act: "reply",
    effect: "composer_target",
    kind: "open_question",
    label: CONTROL_LABELS.reply,
    selector: 'button[data-row-act="reply"]',
  },
  {
    act: "copy",
    effect: "copied",
    kind: "open_question",
    label: CONTROL_LABELS.copy_reference,
    selector: "button[data-row-copy]",
  },
] as const;

/**
 * Every width at which a tall focused row's acts are read against the band at the top and the box
 * at the foot (spec R25).
 *
 * - 320 and 1920: R25's two ends (320 px to 1920 px).
 * - 390: the phone (`iphone` project runs 390 px alone, tapping with touch).
 * - 760 and 761: either side of `HEADER_SCROLLS_QUERY` (`identity-block.ts`), where the band that
 *   stays at the top switches between the filter row (<= 760 px) and the identity block (>= 761 px).
 * - 1023 and 1024: either side of `CONTENTS_PANE_QUERY` (`contents-frame.tsx`), where the Contents
 *   pane stands beside the outline (>= 1024 px) or behind its sheet (<= 1023 px).
 * - 1440: the desktop reading width.
 *
 * 767/768 (`PHONE_VIEWPORT_QUERY`, the rail) and 1279/1280 (the view row) move neither the band
 * at the top nor the box at the foot, only the column's width, so they need no pair of their own.
 */
export const ACT_WIDTHS = [320, 390, 760, 761, 1023, 1024, 1440, 1920] as const;

/** The height every width of `ACT_WIDTHS` is read at in the tall-row acts check. */
export const ACT_VIEWPORT_HEIGHT = 844;

/** Plain words in paragraphs, with no link and no mark, sized to about 5,000 characters so a
 *  focused question row is taller than the room between the top band and the foot box at every
 *  width up to 1920 px, where the content column, the width inside the page's inset, is 1808 px
 *  (at 1440 px a 1,150-character question with three options was measured at 427 px against a
 *  783 px room). */
export function tallQuestionText(opening: string): string {
  const paragraph =
    "Each paragraph of this question states the facts in plain words, with no links and no marks, " +
    "so the focused row stands taller than the room between the band at the top of the screen and " +
    "the box at its foot at every width the page draws, from a narrow phone to a wide desktop " +
    "screen, leaving room to spare when the column reaches its full measure.";
  return [
    opening,
    ...Array.from({ length: 15 }, (_, index) => `Section ${index + 1}. ${paragraph}`),
  ].join("\n\n");
}

/** Three plain options for a tall question, matching the shape of the measured preview question. */
export const TALL_QUESTION_OPTIONS = [
  { label: "Keep the existing boundary" },
  { label: "Lift the acts above the box" },
  { label: "Split the row at the fold" },
] as const;

/** The box of one element in viewport coordinates, rounded to a tenth of a pixel so two frames
 *  that settled on the same layout compare equal. */
export interface SettledBox {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

/**
 * Waits until `control` is visible and two readings of its viewport box a few frames apart
 * (`nextFrames`) agree, so the focused row's resize observer (`useRowOnScreen`) has finished
 * placing the page before the caller reads `elementFromPoint` or presses where the control is
 * drawn. Scrolls nothing itself.
 */
export async function settledControlBox(control: Locator, what: string): Promise<SettledBox> {
  await expect(control, `${what} is not visible`).toBeVisible();
  let settled: SettledBox | undefined;
  await expect
    .poll(
      async () => {
        const read = async (): Promise<SettledBox | null> => {
          const box = await control.boundingBox();
          if (box === null || box.width === 0 || box.height === 0) return null;
          return {
            height: Math.round(box.height * 10) / 10,
            width: Math.round(box.width * 10) / 10,
            x: Math.round(box.x * 10) / 10,
            y: Math.round(box.y * 10) / 10,
          };
        };
        const first = await read();
        if (first === null) return false;
        await nextFrames(control.page());
        const second = await read();
        if (
          second === null ||
          first.x !== second.x ||
          first.y !== second.y ||
          first.width !== second.width ||
          first.height !== second.height
        ) {
          return false;
        }
        settled = second;
        return true;
      },
      { message: `${what} never settled in one place` }
    )
    .toBe(true);
  if (settled === undefined) throw new Error(`${what} never settled in one place`);
  return settled;
}

/** The band at the top, the box at the foot, the room between them, and the focused row's own
 *  viewport height and top edge, read from the page's published custom properties. */
export interface TallRowRoom {
  readonly band: number;
  readonly foot: number;
  readonly innerHeight: number;
  readonly room: number;
  readonly rowHeight: number;
  readonly rowTop: number;
}

/** Reads the focused `row`'s height and top against the room between `--issue-identity-height`
 *  and `--issue-composer-height` (an unset property reads as 0). */
export function readTallRowRoom(row: Locator): Promise<TallRowRoom> {
  return row.evaluate(
    (element, properties) => {
      const published = getComputedStyle(document.documentElement);
      const read = (property: string): number => {
        const value = Number.parseFloat(published.getPropertyValue(property));
        return Number.isFinite(value) ? value : 0;
      };
      const band = read(properties.band);
      const foot = read(properties.foot);
      const box = element.getBoundingClientRect();
      return {
        band,
        foot,
        innerHeight: window.innerHeight,
        room: window.innerHeight - band - foot,
        rowHeight: box.height,
        rowTop: box.top,
      };
    },
    { band: IDENTITY_HEIGHT_PROPERTY, foot: FOOT_HEIGHT_PROPERTY }
  );
}

/** How far inside each edge of the box at the foot the c-phone-reply row holds Reply's natural
 *  centre, so the press it reads lands in the box and not on the box's edge. */
export const REPLY_INSIDE_BOX = 4;

/** The words of one resolved question of the c-phone-reply row: `paragraphs` paragraphs of one
 *  short line each, the first naming `what`, and every one naming `width`, so one width's
 *  questions never read as another's. Each line stays one line at 320 px, so each paragraph adds
 *  one fixed step of height to the focused row at every width (`replySizing`). */
export function lineParagraphs(what: string, width: number, paragraphs: number): string {
  return Array.from({ length: paragraphs }, (_, index) =>
    index === 0 ? `${what} at ${width} px.` : `Line ${index + 1} at ${width} px.`
  ).join("\n\n");
}

/** A focused row that fits between the band at the top and the box at the foot, read for the
 *  c-phone-reply row's sizing: its room reading (`readTallRowRoom`), and how far above the row's
 *  bottom edge Reply's centre stands (`offset`, in px). */
export interface ReplyProbe {
  readonly offset: number;
  readonly room: TallRowRoom;
}

/**
 * Reads the focused `row` once its Reply has settled (`settledControlBox`), and fails unless the
 * whole row stands between the band at the top and the box at the foot. There nothing of the row
 * lies under the box, so Reply stands at its natural place under the row whether or not the acts
 * line stays above the box, and its distance above the row's bottom edge is the one a taller row
 * drawing the same parts has.
 */
export async function readReplyProbe(row: Locator, what: string): Promise<ReplyProbe> {
  const reply = await settledControlBox(rowAct(row, "reply"), `${what}'s Reply`);
  const room = await readTallRowRoom(row);
  const bottom = room.rowTop + room.rowHeight;
  const floor = room.innerHeight - room.foot;
  const place =
    `the row stands from y ${room.rowTop.toFixed(1)} to ${bottom.toFixed(1)}, and the room ` +
    `from the band's ${room.band.toFixed(1)} px to the box's top at y ${floor.toFixed(1)}`;
  expect(room.rowTop, `${what} does not fit under the band: ${place}`).toBeGreaterThanOrEqual(
    room.band - 1
  );
  expect(bottom, `${what} does not fit above the box at the foot: ${place}`).toBeLessThanOrEqual(
    floor + 1
  );
  return { offset: bottom - (reply.y + reply.height / 2), room };
}

/** What the c-phone-reply row sizes its resolved question by at one width. */
export interface ReplySizing {
  /** How far above a focused row's bottom edge Reply's natural centre stands, in px. */
  readonly offset: number;
  /** How many one-line paragraphs (`lineParagraphs`) put Reply's natural centre nearest the
   *  middle of the box at the foot, with the row's start at the band plus `CLEARANCE`. */
  readonly paragraphs: number;
  /** How much taller the focused row draws for each paragraph more, in px. */
  readonly step: number;
}

/**
 * Sizes the c-phone-reply row's resolved question from two probes read at one width
 * (`readReplyProbe`), `one` of one paragraph and `two` of two: the step is their difference in
 * height, and the offset is Reply's distance above the row's bottom edge, which the two share. A
 * focused row taller than the room stands with its start at the band plus `CLEARANCE`
 * (`bringOnScreen`), so with k paragraphs Reply's natural centre stands at that start, plus
 * `one`'s height and k - 1 steps, less the offset. The k returned puts it within half a step of
 * the middle of the box at the foot.
 */
export function replySizing(one: ReplyProbe, two: ReplyProbe, where: string): ReplySizing {
  const step = two.room.rowHeight - one.room.rowHeight;
  expect(
    step,
    `${where}: a second paragraph made the focused row ${step.toFixed(1)} px taller ` +
      `(${one.room.rowHeight.toFixed(1)} px to ${two.room.rowHeight.toFixed(1)} px)`
  ).toBeGreaterThan(0);
  expect(
    Math.abs(two.offset - one.offset),
    `${where}: Reply's centre stands ${one.offset.toFixed(1)} px above the bottom of the ` +
      `one-paragraph probe and ${two.offset.toFixed(1)} px above the two-paragraph one's`
  ).toBeLessThanOrEqual(1);
  const top = one.room.band + TALL_ROW_CLEARANCE;
  const middle = one.room.innerHeight - one.room.foot / 2;
  const paragraphs = 1 + Math.round((middle - top - one.room.rowHeight + one.offset) / step);
  return { offset: one.offset, paragraphs, step };
}

/** The link the c-phone-reply row's keyboard question holds in its last paragraph: its words,
 *  which no other control of the row carries, and an address off the page, which the row never
 *  follows. */
export const LAST_LINE_LINK = { href: "https://example.com/record", words: "Record" } as const;

/** The words of the c-phone-reply row's keyboard question: `lineParagraphs` of `paragraphs`
 *  paragraphs, at least two, whose last one starts with a link (`LAST_LINE_LINK`) where the
 *  others say `Line n`. It is shorter than the line it stands for, so it stays one line too. */
export function linkedLineParagraphs(what: string, width: number, paragraphs: number): string {
  return [
    lineParagraphs(what, width, paragraphs - 1),
    `[${LAST_LINE_LINK.words}](${LAST_LINE_LINK.href}) at ${width} px.`,
  ].join("\n\n");
}

/** What the c-phone-reply row sizes its keyboard question by, read off a focused row that fits
 *  on the screen, in px. */
export interface LastLineProbe {
  /** How tall the row's line of acts draws. */
  readonly acts: number;
  /** How far above the row's bottom edge the middle of the last paragraph of its words stands. */
  readonly offset: number;
}

/** Reads the focused `row`'s line of acts and the last paragraph of its words (`LastLineProbe`),
 *  after `readReplyProbe` has seen the row settled. A last paragraph that a trail follows flows
 *  inline (`styles.css`), and its box is then its one line's, with the same middle. */
export function readLastLineProbe(row: Locator, what: string): Promise<LastLineProbe> {
  return row.evaluate((element, name) => {
    const acts = element.querySelector("[data-row-acts]");
    const paragraphs = element.querySelectorAll("[data-node-words] p");
    const last = paragraphs[paragraphs.length - 1];
    if (acts === null || last === undefined) {
      throw new Error(`${name} draws no line of acts or no paragraph`);
    }
    const line = last.getBoundingClientRect();
    return {
      acts: acts.getBoundingClientRect().height,
      offset: element.getBoundingClientRect().bottom - (line.top + line.bottom) / 2,
    };
  }, what);
}

/**
 * How many one-line paragraphs (`linkedLineParagraphs`) put the link in the last paragraph of
 * the c-phone-reply row's keyboard question under the row's held line of acts. `one` and
 * `sizing` are that width's probe and its sizing (`replySizing`), and `lines` the two probes'
 * last lines, which stand equally far above their rows' bottom edges. A focused row taller than
 * the room stands with its start at the band plus `CLEARANCE` and holds its line of acts at the
 * top edge of the box at the foot, so with k paragraphs the middle of the last one stands at
 * that start, plus `one`'s height and k - 1 steps, less the offset. The k returned puts it
 * within half a step of the middle of the held line.
 */
export function heldLineParagraphs(
  one: ReplyProbe,
  sizing: ReplySizing,
  lines: readonly [LastLineProbe, LastLineProbe],
  where: string
): number {
  const [first, second] = lines;
  expect(
    Math.abs(second.offset - first.offset),
    `${where}: the last paragraph's middle stands ${first.offset.toFixed(1)} px above the bottom ` +
      `of the one-paragraph probe and ${second.offset.toFixed(1)} px above the two-paragraph one's`
  ).toBeLessThanOrEqual(1);
  const top = one.room.band + TALL_ROW_CLEARANCE;
  const middle = one.room.innerHeight - one.room.foot - first.acts / 2;
  return 1 + Math.round((middle - top - one.room.rowHeight + first.offset) / sizing.step);
}

/** Where one control of a focused row stands against the row's line of acts and the box at the
 *  foot, in viewport px rounded to a tenth. */
export interface HeldLineReading {
  /** The line of acts: its top and bottom edges. */
  readonly acts: { readonly bottom: number; readonly top: number };
  /** The control: its words, its top and bottom edges, and whether it is a control of the line
   *  itself. Null where the row draws no such control, or where the focus is on the row itself
   *  or outside it. */
  readonly control: {
    readonly bottom: number;
    readonly inActs: boolean;
    readonly name: string;
    readonly top: number;
  } | null;
  /** The top edge of the box at the foot: `innerHeight` less `--issue-composer-height`. */
  readonly floor: number;
  /** How far down the page is scrolled. */
  readonly scrollY: number;
  /** How far the control reaches under the top edge of the box at the foot, and 0 where it ends
   *  above it. */
  readonly underBox: number;
  /** How much of the control the line of acts covers: the lesser of the width and the height
   *  the two boxes share, and 0 where they share none or the control is the line's own. */
  readonly underLine: number;
}

/** Reads where a control of the focused `row` stands against the row's line of acts and the box
 *  at the foot (`HeldLineReading`): the control `selector` finds in the row, or with `null` the
 *  one that holds the focus inside it. Scrolls nothing. */
export function readAgainstHeldLine(
  row: Locator,
  selector: string | null
): Promise<HeldLineReading> {
  return row.evaluate(
    (element, args) => {
      const round = (value: number) => Math.round(value * 10) / 10;
      const line = element.querySelector("[data-row-acts]");
      if (line === null) throw new Error("the focused row draws no line of acts");
      const acts = line.getBoundingClientRect();
      const foot = Number.parseFloat(
        getComputedStyle(document.documentElement).getPropertyValue(args.foot)
      );
      const floor = window.innerHeight - (Number.isFinite(foot) ? foot : 0);
      const focused = document.activeElement;
      const found =
        args.selector !== null
          ? element.querySelector(args.selector)
          : focused !== null && focused !== element && element.contains(focused)
            ? focused
            : null;
      const inActs = found !== null && line.contains(found);
      const box = found?.getBoundingClientRect();
      const shared =
        box === undefined || inActs
          ? 0
          : Math.min(
              Math.min(box.right, acts.right) - Math.max(box.left, acts.left),
              Math.min(box.bottom, acts.bottom) - Math.max(box.top, acts.top)
            );
      return {
        acts: { bottom: round(acts.bottom), top: round(acts.top) },
        control:
          found === null || box === undefined
            ? null
            : {
                bottom: round(box.bottom),
                inActs,
                name: (found.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 60),
                top: round(box.top),
              },
        floor: round(floor),
        scrollY: round(window.scrollY),
        underBox: box === undefined ? 0 : round(Math.max(box.bottom - floor, 0)),
        underLine: round(Math.max(shared, 0)),
      };
    },
    { foot: FOOT_HEIGHT_PROPERTY, selector }
  );
}

/** One reading of `readAgainstHeldLine` in words, for a failure and for the Job's log. */
export function heldLinePlace(reading: HeldLineReading): string {
  const control =
    reading.control === null
      ? "no control"
      : `${reading.control.name} from y ${reading.control.top} to ${reading.control.bottom}, ` +
        `${reading.underLine} px of it under the line and ${reading.underBox} px under the box`;
  return (
    `${control}; the held line of acts from y ${reading.acts.top} to ${reading.acts.bottom}, ` +
    `the box at the foot from y ${reading.floor}, the page scrolled to y ${reading.scrollY}`
  );
}

/** What `document.elementFromPoint(x, y)` hit at the centre of an act, and whether it is the act
 *  itself or inside it. */
export interface PointHit {
  readonly description: string;
  readonly onScreen: boolean;
  readonly reached: boolean;
}

/** Reads `document.elementFromPoint(x, y)` against `act`, answering whether the hit is `act`
 *  itself or inside it, and a plain description of what stands there otherwise. */
export function hitAtActCentre(act: Locator, x: number, y: number): Promise<PointHit> {
  return act.evaluate(
    (element, args) => {
      const describeElement = (target: Element | null): string => {
        if (target === null) return "off the screen (elementFromPoint answered null)";
        const tag = target.tagName.toLowerCase();
        const placeholder = target.getAttribute("placeholder");
        if (placeholder !== null && placeholder !== "") {
          return `${tag} "${placeholder}"`;
        }
        const dataMarks = [...target.attributes]
          .filter((attr) => attr.name.startsWith("data-"))
          .map((attr) => (attr.value === "" ? attr.name : `${attr.name}="${attr.value}"`));
        if (dataMarks.length > 0) return `${tag}[${dataMarks.join(" ")}]`;
        const text = (target.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40);
        return text === "" ? tag : `${tag} "${text}"`;
      };
      const hit = document.elementFromPoint(args.x, args.y);
      const reached = hit !== null && (hit === element || element.contains(hit));
      return {
        description: describeElement(hit),
        onScreen: hit !== null,
        reached,
      };
    },
    { x, y }
  );
}

/** Describes what currently holds `document.activeElement` (its tag and placeholder or `data-*`
 *  mark), for a failure when a press missed an act and left focus elsewhere. */
export function describeActiveElement(page: Page): Promise<string> {
  return page.evaluate(() => {
    const target = document.activeElement;
    if (target === null) return "nothing";
    const tag = target.tagName.toLowerCase();
    const placeholder = target.getAttribute("placeholder");
    if (placeholder !== null && placeholder !== "") {
      return `${tag} "${placeholder}"`;
    }
    const dataMarks = [...target.attributes]
      .filter((attr) => attr.name.startsWith("data-"))
      .map((attr) => (attr.value === "" ? attr.name : `${attr.name}="${attr.value}"`));
    if (dataMarks.length > 0) return `${tag}[${dataMarks.join(" ")}]`;
    const text = (target.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40);
    return text === "" ? tag : `${tag} "${text}"`;
  });
}

/** The expected start of the box's target line for an unnamed agent's question (`TargetNamed` in
 *  `IssueComposer.tsx`): what the box does, the unnamed-agent author, the separator, and the
 *  question's kind word. */
export const UNNAMED_QUESTION_TARGET = [
  CONTROL_LABELS.replying_to,
  CONTROL_LABELS.unnamed_author,
  CONTROL_LABELS.target_separator,
  NODE_TYPE_NAMES.ask,
].join(" ");

/** The clearance `bringOnScreen` leaves between the top band and a tall focused row's top edge
 *  (`identity-block.ts`'s `CLEARANCE`), re-exported so specs read the same number. */
export const TALL_ROW_CLEARANCE = CLEARANCE;

/** The word `RowActs` draws beside Copy reference once the clipboard write lands. */
export const ROW_COPIED_WORD = ANSWER_LINES.copied;

/** What a capture-phase document `click` listener recorded for a raw press at an act's centre. */
export interface RecordedClick {
  readonly description: string;
  readonly fired: boolean;
  readonly reached: boolean;
}

/** Installs a one-shot capture-phase `click` listener on `document` that records whether the next
 *  click's target is `act` itself or inside it, and describes the target otherwise. Call
 *  `press()` while the listener is installed, then read what it recorded. */
export async function recordClickAtAct(
  act: Locator,
  press: () => Promise<void>
): Promise<RecordedClick> {
  // The caller settled `act` visible and still in place (`settledControlBox`), so it is attached.
  const handle = await act.elementHandle();
  if (handle === null) throw new Error("expected act element to be attached before pressing");
  try {
    await act.page().evaluate((element) => {
      const store = window as Window & {
        __dispatchR25Click?: {
          cleanup: () => void;
          description: string;
          fired: boolean;
          reached: boolean;
        };
      };
      store.__dispatchR25Click?.cleanup();
      const describeElement = (target: EventTarget | null): string => {
        if (!(target instanceof Element)) return String(target);
        const tag = target.tagName.toLowerCase();
        const placeholder = target.getAttribute("placeholder");
        if (placeholder !== null && placeholder !== "") {
          return `${tag} "${placeholder}"`;
        }
        const dataMarks = [...target.attributes]
          .filter((attr) => attr.name.startsWith("data-"))
          .map((attr) => (attr.value === "" ? attr.name : `${attr.name}="${attr.value}"`));
        if (dataMarks.length > 0) return `${tag}[${dataMarks.join(" ")}]`;
        const text = (target.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40);
        return text === "" ? tag : `${tag} "${text}"`;
      };
      const record = {
        cleanup: () => {},
        description: "no click fired",
        fired: false,
        reached: false,
      };
      const onClick = (event: MouseEvent) => {
        record.fired = true;
        const target = event.target;
        record.reached = target instanceof Node && (target === element || element.contains(target));
        record.description = describeElement(target);
      };
      document.addEventListener("click", onClick, { capture: true, once: true });
      record.cleanup = () => document.removeEventListener("click", onClick, { capture: true });
      store.__dispatchR25Click = record;
    }, handle);
    await press();
    await nextFrames(act.page());
    return await act.page().evaluate(() => {
      const store = window as Window & {
        __dispatchR25Click?: {
          cleanup: () => void;
          description: string;
          fired: boolean;
          reached: boolean;
        };
      };
      const record = store.__dispatchR25Click;
      record?.cleanup();
      delete store.__dispatchR25Click;
      return {
        description: record?.description ?? "no click fired",
        fired: record?.fired ?? false,
        reached: record?.reached ?? false,
      };
    });
  } finally {
    await handle.dispose();
  }
}

/** Every button drawn inside `row`'s `[data-row-acts]`, with its visible text, its `data-*`
 *  attributes, and whether it matches any selector in `ROW_ACTS`. */
export interface DrawnRowActButton {
  readonly matched: boolean;
  readonly marks: string;
  readonly text: string;
}

/** Reads every `button` drawn inside `row`'s `[data-row-acts]` and checks each against `ROW_ACTS`'
 *  selectors. */
export function readDrawnRowActs(row: Locator): Promise<DrawnRowActButton[]> {
  const selectors = ROW_ACTS.map((entry) => entry.selector);
  return row.evaluate((element, allowed) => {
    const buttons = [...element.querySelectorAll("[data-row-acts] button")];
    return buttons.map((button) => {
      const marks = [...button.attributes]
        .filter((attr) => attr.name.startsWith("data-"))
        .map((attr) => (attr.value === "" ? attr.name : `${attr.name}="${attr.value}"`))
        .join(" ");
      return {
        matched: allowed.some((selector) => button.matches(selector)),
        marks,
        text: (button.textContent ?? "").replace(/\s+/g, " ").trim(),
      };
    });
  }, selectors);
}
// ---------------------------------------------------------------------------------------------
// R12 / INV-13: every place Details draws a stored text as HTML follows its links in the page.
// ---------------------------------------------------------------------------------------------

/** Identifier of one place in the new page's Details drawer (`[data-details]`) that draws a stored
 *  text as HTML (`DETAILS_TEXT_PLACES`). */
export type DetailsTextPlaceId =
  | "approval_reason"
  | "components"
  | "document_ask_card"
  | "document_decision_card"
  | "document_pinned_tab"
  | "document_thread_card"
  | "focused_ask_facts"
  | "history_event_line"
  | "history_handoff"
  | "history_turn"
  | "pins_event_line"
  | "referenced_by";

/** One place of the new page's Details drawer that draws a stored text as HTML (INV-13). */
export interface DetailsTextPlace {
  readonly id: DetailsTextPlaceId;
  /** Locator for the drawn stored-text container, rooted inside `[data-details]`. */
  readonly locate: (page: Page) => Locator;
  /** The renderer mount(s) that draw stored text as HTML at this place. */
  readonly source: string;
  /** Whether Details draws this place on Conversation or while a document is open. */
  readonly surface: "conversation" | "document";
  /** Why no seed can place an author's link here, or undefined where a seed can. */
  readonly unseedableReason?: string;
  /** Plain name of this place, used in assertion messages. */
  readonly what: string;
}

/**
 * Every place of the new page's Details drawer (`aside[data-details]`, `Margin.tsx:393-400`) that
 * draws a stored text as HTML (`MarkdownBody`, `PostBody`, `PostPreview`, `SentenceParts`,
 * `EventBody`), verified at the head:
 *
 * Places inside Details that draw NO stored text as HTML (plain text or router `<Link>`s alone)
 * and therefore hold no entry here:
 * - people (`DetailsPeople`: opened by, assignee, subscribers, collaborators);
 * - `LegionBlock` (`features/issue-page/LegionBlock.tsx`);
 * - the run fields (`features/issue-page/history-entries.tsx`'s `StepRun` / `RunFields`);
 * - uploads (`features/issue-page/history-entries.tsx`'s `[data-history-uploads]`);
 * - Files (`features/issue-page/IssueMargin.tsx`'s `[data-testid="issue-files"]`);
 * - Parent (`features/issue-page/IssueMargin.tsx`'s parent `<Link>`);
 * - `NodeReferences` (`features/issue-page/node-references/NodeReferences.tsx`, plain-text lines
 *   inside router `<Link>`s);
 * - `GitHubLink` (`features/issue-page/IssueMargin.tsx`'s repository, PR and external links).
 *
 * Modal dialogs excluded from this list because they render as separate modal dialogs over the
 * page or sheet rather than as Details' own body (under `?issue_page=new` a link inside a modal
 * dialog loads the kept address so the dialog goes with the document, `new-page-parameter.tsx`):
 * - the Reviews dialog (`features/doc/ApprovalChip.tsx:176-181`);
 * - the phone thread dialog (`features/margin/MarginSheet.tsx:510-528`).
 */
export const DETAILS_TEXT_PLACES: readonly DetailsTextPlace[] = [
  {
    id: "components",
    locate: (page) => page.locator(`${SELECTORS.detailsDrawer} [data-testid="issue-components"]`),
    source: "features/issue/IssueComponentsLine.tsx:196",
    surface: "conversation",
    what: "Development's Components reason",
  },
  {
    id: "approval_reason",
    locate: (page) => page.locator(`${SELECTORS.detailsDrawer} [data-approval-step-reason]`),
    source: "features/issue/ApprovalSteps.tsx:195",
    surface: "conversation",
    what: "References' approval reason",
  },
  {
    id: "referenced_by",
    locate: (page) =>
      page.locator(
        `${SELECTORS.detailsDrawer} section[aria-label="Referenced by"] [data-node-words]`
      ),
    source: "features/refs/ReferencedBy.tsx:296 (IssueMargin.tsx:917-919)",
    surface: "conversation",
    what: "References' Referenced by excerpt",
  },
  {
    id: "focused_ask_facts",
    locate: (page) =>
      page.locator(`${SELECTORS.detailsDrawer} [data-testid="focused-node-facts"] details`),
    source:
      "features/issue-page/FocusedNodeFacts.tsx:278 (AskCompletionCard.tsx:126, AskOptionRow.tsx:77,87)",
    surface: "conversation",
    what: "the focused row's facts (question edit history and options)",
  },
  {
    id: "pins_event_line",
    locate: (page) =>
      page.locator(`${SELECTORS.detailsDrawer} [data-testid="issue-pins"] [data-node-words]`),
    source: "features/issue-page/IssuePins.tsx:230 (activity/SentenceParts.tsx:92)",
    surface: "conversation",
    what: "the Pins' event line",
  },
  {
    id: "history_event_line",
    locate: (page) =>
      page.locator(
        `${SELECTORS.detailsDrawer} [data-testid="issue-history"] li[data-event-seq] [data-node-words]`
      ),
    source:
      "features/issue-page/history-entries.tsx:229-233,530,565 (ActivityLine.tsx, SentenceParts.tsx:92)",
    surface: "conversation",
    what: "the history's event line",
  },
  {
    id: "history_turn",
    locate: (page) =>
      page.locator(
        `${SELECTORS.detailsDrawer} [data-testid="issue-history"] [data-history-item] [data-node-words]`
      ),
    source: "features/issue-page/history-entries.tsx:647",
    surface: "conversation",
    what: "the history's thread turn",
  },
  {
    id: "history_handoff",
    locate: (page) =>
      page.locator(
        `${SELECTORS.detailsDrawer} [data-testid="issue-history"] [data-handoff-field] [data-node-words]`
      ),
    source: "features/issue-page/HistoryHandoff.tsx:264,300",
    surface: "conversation",
    what: "the history's handoff",
  },
  {
    id: "document_ask_card",
    locate: (page) =>
      page.locator(
        `${SELECTORS.detailsDrawer} section[aria-label="Margin review items"] [data-margin-section]`
      ),
    source: "features/ask-body/AskBody.tsx:672, features/inbox/AskThread.tsx:70 (PostBody.tsx:22)",
    surface: "document",
    what: "the document margin's ask card",
  },
  {
    id: "document_thread_card",
    locate: (page) =>
      page.locator(
        `${SELECTORS.detailsDrawer} section[aria-label="Margin review items"] [data-testid^="margin-comment-"]`
      ),
    source: "features/margin/ThreadCard.tsx:257,270,765",
    surface: "document",
    what: "the document margin's thread card",
  },
  {
    id: "document_decision_card",
    locate: (page) =>
      page.locator(
        `${SELECTORS.detailsDrawer} section[aria-label="Margin review items"] article[data-margin-item^="decision:"]`
      ),
    source: "features/margin/DecisionCard.tsx:62,122",
    surface: "document",
    what: "the document margin's decision card",
  },
  {
    id: "document_pinned_tab",
    locate: (page) =>
      page.locator(
        `${SELECTORS.detailsDrawer} [data-testid="margin-sheet"] article:not([data-history-item]):not([data-margin-item])`
      ),
    source: "features/margin/PinnedTab.tsx:41,71 (activity/EventBody.tsx)",
    surface: "document",
    what: "the document margin's Pinned tab",
  },
] as const;

// ---------------------------------------------------------------------------------------------
// R4 / INV-17: what a reader can press while the Outline sheet is open at 390 px.
// ---------------------------------------------------------------------------------------------

/** Identifier of one entry of `OUTLINE_SHEET_ACTS`. */
export type OutlineSheetActId =
  | "brief_row"
  | "contents_entry"
  | "copy_reference"
  | "details"
  | "diff_vs_current"
  | "edit_title"
  | "focus_branch"
  | "issue_actions"
  | "name_version"
  | "navigation"
  | "version_pick"
  | "view_menu"
  | "words_filter";

/** One act the open Outline sheet draws itself (INV-17's (1) to (4)). */
export interface OutlineSheetOwnAct {
  /** Locator for the act's control, or each of its controls, rooted in the open sheet. */
  readonly control: (page: Page) => Locator;
  readonly id: OutlineSheetActId;
  readonly kind: "sheet";
  /** Whether the sheet draws it only while the address pins a version (`?v=`). */
  readonly pinned?: true;
  /** Where the code draws it, under `web/src`. */
  readonly source: string;
  /** The views under which the sheet draws it. */
  readonly views: readonly Preset[];
  /** Plain name of the act, used in assertion messages. */
  readonly what: string;
}

/** Where the page stands when a layer's control is read: at its top, or scrolled 900 px, where
 *  the header has scrolled away and the view row stays at the top of the screen. */
export type OutlineSheetPlace = "scrolled" | "top";

/** One layer a reader can open while the Outline sheet is open (INV-17's (5)): a control that
 *  stands above the sheet's top edge and opens a menu, a drawer, a dialog or the title's editor. */
export interface OutlineSheetLayer {
  /** Locator for the control that opens the layer. */
  readonly control: (page: Page) => Locator;
  /** Locator for the layer's controls, in the order the layer draws them. A reading takes the
   *  first one whose centre stands at or under the sheet's top edge, where the sheet is drawn: a
   *  control above that edge is on the screen whether or not the sheet covers the layer. */
  readonly controls: (page: Page) => Locator;
  readonly id: OutlineSheetActId;
  readonly kind: "layer";
  /** Locator for the layer the control opens. */
  readonly layer: (page: Page) => Locator;
  /** Plain name of the layer, used in assertion messages. */
  readonly opens: string;
  /** Where the control stands above the sheet's top edge at 390 by 844 px, as its code draws it. */
  readonly places: readonly OutlineSheetPlace[];
  /** Where the code draws the control and the layer, under `web/src`. */
  readonly source: string;
  /** Plain name of the control, used in assertion messages. */
  readonly what: string;
}

/** One entry of `OUTLINE_SHEET_ACTS`. */
export type OutlineSheetAct = OutlineSheetLayer | OutlineSheetOwnAct;

/** What a layer of `OUTLINE_SHEET_ACTS` draws as a control: an element that takes a press. */
const LAYER_CONTROLS = 'a[href], button, input, select, textarea, [role^="menuitem"]';

/**
 * INV-17: every act a reader can make while the Outline sheet is open at 390 by 844 px
 * (`features/issue-page/contents-frame.tsx`'s `OutlineSheet`, drawn where
 * `slots/view-row.tsx:68`'s `drawsOutline` holds). The sheet is a dialog drawn in the page's
 * body, `fixed inset-x-0 top-14 bottom-0 z-50` (`contents-frame.tsx:139-148`), with no backdrop,
 * so the 56 px above it stay on the screen and take a press. Verified at the head:
 *
 * The sheet's own acts (`kind: "sheet"`):
 * 1. each Contents entry, which closes the sheet as it takes the outline to its node;
 * 2. Focus branch, on Conversation only, which zooms the outline and leaves the sheet open;
 * 3. each brief row under "In short", which turns its view on;
 * 4. the sheet's tools, the view row's small controls it holds (part N's R4): the version
 *    control's pick, Name version, its Copy reference and Diff vs current, under a view whose
 *    document the control reads (`view-row-tools.tsx:122-133`), Diff vs current only while the
 *    address pins a version; and the filter by words, under every view that draws the sheet.
 *
 * 5. The layers a reader can open while the sheet is open (`kind: "layer"`): every control that
 *    stands above the sheet's top edge, with the page at its top or scrolled 900 px, and opens a
 *    menu, a drawer, a dialog or the title's editor. At the page's top those are on row one of
 *    the header and on its title. Scrolled 900 px, the header has scrolled away (it stays at the
 *    top only from 761 px, `IssueHeader.tsx:196`) and the view row stays at the top of the screen
 *    (`slots/view-row.tsx:71`), where it draws the one view control and Outline alone
 *    (`IssuePresets.tsx:126-127`).
 *
 * Controls above the sheet's top edge that open no layer, and so hold no entry:
 * - the crumbs: the project's words, and the parent's link, a move, which closes the sheet with
 *   the address it was opened at (`contents-frame.tsx:109-112`);
 * - Copy issue key (`IssueIdentityRow.tsx:84-88`), which copies;
 * - the Outline control (`contents-frame.tsx:124-133`), which opens this same sheet.
 * Every other control of the header - its properties line, and the approval control below
 * 1024 px - stands under the sheet's top edge, where the sheet covers it.
 *
 * Keys need no entry: while the sheet is open its dialog pushes the `dialog` keymap scope
 * (`features/shell/useDialog.ts:221`), which masks every page and global binding
 * (`useDialog.ts:204-206`), so no key opens a layer under it, and Escape closes the sheet itself.
 */
export const OUTLINE_SHEET_ACTS: readonly OutlineSheetAct[] = [
  {
    control: (page) => outlineSheet(page).locator("[data-contents-entry]"),
    id: "contents_entry",
    kind: "sheet",
    source:
      "features/issue-page/IssueContents.tsx:392-413 (closes the sheet: slots/contents.tsx:78-81)",
    views: ["conversation"],
    what: "each Contents entry",
  },
  {
    control: (page) =>
      outlineSheet(page).getByRole("button", {
        exact: true,
        name: CONTROL_LABELS.focus_branch,
      }),
    id: "focus_branch",
    kind: "sheet",
    source:
      "features/issue-page/IssueContents.tsx:355-375 (slots/contents.tsx:74-77, IssueTree.tsx:729-733)",
    views: ["conversation"],
    what: "Focus branch",
  },
  {
    control: (page) =>
      briefRow(outlineSheet(page), "plan").or(briefRow(outlineSheet(page), "verification")),
    id: "brief_row",
    kind: "sheet",
    source: "features/issue-page/IssueThreeThings.tsx:243-269",
    views: ["conversation"],
    what: 'each brief row under "In short"',
  },
  {
    control: (page) => outlineSheet(page).locator(versionPicker(page)),
    id: "version_pick",
    kind: "sheet",
    source: "features/issue-page/VersionControl.tsx:97-119 (view-row-tools.tsx:149-171)",
    views: ["spec", "plan", "verification"],
    what: "the version control's pick",
  },
  {
    control: (page) =>
      outlineSheet(page)
        .locator(versionControl(page))
        .getByRole("button", { exact: true, name: CONTROL_LABELS.name_version }),
    id: "name_version",
    kind: "sheet",
    source: "features/issue-page/VersionControl.tsx:120-128,182-206,214-264",
    views: ["spec", "plan", "verification"],
    what: "the version control's Name version",
  },
  {
    control: (page) =>
      outlineSheet(page).locator(versionControl(page)).locator("[data-copy-ref] button"),
    id: "copy_reference",
    kind: "sheet",
    source: "features/issue-page/VersionControl.tsx:132",
    views: ["spec", "plan", "verification"],
    what: "the version control's Copy reference",
  },
  {
    control: (page) =>
      outlineSheet(page)
        .locator(versionControl(page))
        .getByRole("button", { exact: true, name: CONTROL_LABELS.diff_vs_current }),
    id: "diff_vs_current",
    kind: "sheet",
    pinned: true,
    source: "features/issue-page/VersionControl.tsx:133-141 (view-row-tools.tsx:155-158)",
    views: ["spec", "plan", "verification"],
    what: CONTROL_LABELS.diff_vs_current,
  },
  {
    control: (page) => outlineSheet(page).locator(filterBox(page)),
    id: "words_filter",
    kind: "sheet",
    source: "features/issue-page/IssuePresets.tsx:455-457",
    views: ["conversation", "spec", "plan", "verification", "decisions"],
    what: "the filter by words",
  },
  {
    control: presetChooser,
    controls: (page) => presetMenu(page).getByRole("radio"),
    id: "view_menu",
    kind: "layer",
    layer: presetMenu,
    opens: "view chooser's menu",
    places: ["scrolled"],
    source:
      "features/issue-page/IssuePresets.tsx (the control, `DisplayMenu`'s trigger, in the view row slots/view-row.tsx) and components/AnchoredPanel.tsx (the menu, the shared display menu's panel, drawn in the document's body)",
    what: "the view chooser",
  },
  {
    control: (page) =>
      page
        .locator(SELECTORS.identityBlock)
        .getByRole("button", { exact: true, name: CONTROL_LABELS.details }),
    controls: (page) => marginShell(page).locator(LAYER_CONTROLS),
    id: "details",
    kind: "layer",
    layer: marginShell,
    opens: "Details sheet",
    places: ["top"],
    source:
      "features/issue-page/IssueIdentityRow.tsx:100-115 (the control) and features/margin/Margin.tsx:389-394,397-416 (its shade and its aside[data-details], z-40)",
    what: "Details",
  },
  {
    control: (page) =>
      page
        .locator(SELECTORS.identityBlock)
        .getByRole("button", { exact: true, name: CONTROL_LABELS.issue_actions }),
    controls: (page) =>
      page
        .locator(`${SELECTORS.identityBlock} div:has(> button[data-issue-action])`)
        .locator("button"),
    id: "issue_actions",
    kind: "layer",
    layer: (page) =>
      page.locator(`${SELECTORS.identityBlock} div:has(> button[data-issue-action])`),
    opens: "issue's actions",
    places: ["top"],
    source:
      "features/issue-page/IssueActionsMenu.tsx:99-123 (the control) and :132-158 (its group, fixed and z-30)",
    what: "Issue actions",
  },
  {
    control: (page) =>
      page
        .locator(SELECTORS.identityBlock)
        .getByRole("button", { exact: true, name: "Open navigation" }),
    controls: (page) =>
      page.getByRole("dialog", { exact: true, name: "Navigation" }).locator(LAYER_CONTROLS),
    id: "navigation",
    kind: "layer",
    layer: (page) => page.getByRole("dialog", { exact: true, name: "Navigation" }),
    opens: "navigation drawer",
    places: ["top"],
    source:
      "features/shell/shell-navigation.tsx:35-42 (the control, IssueIdentityRow.tsx:50) and app.tsx:1088-1105 (its backdrop, z-20, and its drawer, z-30)",
    what: "Open navigation",
  },
  {
    control: (page) =>
      page
        .locator(SELECTORS.identityBlock)
        .getByRole("button", { exact: true, name: CONTROL_LABELS.edit_title }),
    controls: (page) =>
      page
        .locator(SELECTORS.identityBlock)
        .getByRole("textbox", { exact: true, name: "Issue title" }),
    id: "edit_title",
    kind: "layer",
    layer: (page) =>
      page
        .locator(SELECTORS.identityBlock)
        .getByRole("textbox", { exact: true, name: "Issue title" }),
    opens: "title's editor",
    places: ["top"],
    source:
      "features/issue-page/IssueTitleRow.tsx:242-249 (the control, laid over the title) and :254-297 (the editor)",
    what: "Edit title",
  },
];

/** The entry `id` of `OUTLINE_SHEET_ACTS`. */
export function outlineSheetAct(id: OutlineSheetActId): OutlineSheetAct {
  const act = OUTLINE_SHEET_ACTS.find((entry) => entry.id === id);
  if (act === undefined) throw new Error(`OUTLINE_SHEET_ACTS holds no entry ${id}`);
  return act;
}
