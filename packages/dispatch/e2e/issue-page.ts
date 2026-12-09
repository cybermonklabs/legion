import {
  type Browser,
  expect,
  type Locator,
  type Page,
  type TestInfo,
  test,
} from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import {
  CONTROL_LABELS,
  PRESET_NAMES,
  type Preset,
} from "../web/src/features/issue-page/page-words";
import { withIssuePage } from "./issue-page-option";
import { settledValue } from "./settled";

/**
 * How a browser row opens the new issue page and reads its frame: the
 * page's root, P/B measurement hosts, view row, icon rail, responsive sidebar and comment drawer.
 *
 * A browser row adds the helpers only its own rows read in a file of its own,
 * `e2e/issue-page-<part>.ts`; a helper the rows of more than one file read is kept here, once.
 *
 * - **The page's root** `[data-issue-page]`, which everything the new page draws is inside, a
 *   refused address included (`IssueOutlinePage.tsx`). `gotoIssue` waits for it.
 * - **The view row** `[data-filter-row]`, one line at every width, and in it the five controls
 *   `[data-testid="issue-presets"]`. From 1280 px they are a `toolbar` named
 *   `CONTROL_LABELS.presets` of five toggle `button`s carrying `aria-pressed`, each named by its
 *   view's word and described by its signal, whose count is `[data-preset-count="<view>"]`.
 *   Below 1280 px they are one `button`, the shared display menu's trigger
 *   (`[data-control="display-menu"]`, `PRESET_CHOOSER`), opening its panel, a `dialog` named
 *   `CONTROL_LABELS.presets` that holds one `radio` per view (`IssuePresets.tsx`,
 *   `DisplayMenu.tsx`).
 * - **The icon rail** `nav[data-testid="icon-rail"]`, the shell's navigation on the new page
 *   from 768 px up (`IconRail.tsx`).
 * - **The property sidebar** `[data-issue-sidebar-slot]`, beside the body from 1280 px,
 *   folded above it from 761 to 1279 px, and after it through 760 px.
 *   The middle-band button and Shift+M change no horizontal allocation.
 * - **The retained comment drawer** `[data-testid="desktop-margin-shell"][data-details]`,
 *   opened by a document mark rather than a property opener.
 *   It remains resizable above 761 px and a full-screen modal sheet through 761 px.
 *   Its Close is `[data-testid="details-close"]` (`features/margin/Margin.tsx`).
 * - **The Contents pane** `aside[data-testid="issue-contents"]` and Outline sheet
 *   `[data-testid="issue-outline-sheet"]` share the real Contents slot.
 *   The layout proof measures their allocation independently of the window.
 */

/** The size every row's page opens at. The `iphone` project runs each `@phone` row too, so a
 *  row that asserts another width sets it itself. */
const DESKTOP = { height: 900, width: 1440 } as const;

/** A viewport of `width`: the desktop height from 768 px up, a phone's below. */
export function viewportAt(width: number): { height: number; width: number } {
  return { height: width >= 768 ? 900 : 844, width };
}

/** The viewport width available to the page, excluding the scrollbar. */
export function viewportClientWidth(page: Page): Promise<number> {
  return page.evaluate(() => document.documentElement.clientWidth);
}

/** Independently measured horizontal allocations, never read from the column being judged. */
export interface IssueColumnAllocation {
  readonly clientWidth: number;
  readonly rail: number;
  readonly sidebar: number;
  readonly comment: number;
  readonly contents: number;
  /** The expected shell inset, selected by P rather than the narrower B or the column's padding. */
  readonly inset: number;
}

/** Reads occupied boxes once the allocation settles. Only the beside-body sidebar and desktop
 *  comment drawer take horizontal room; the fold and phone sheet do not. */
export function issueColumnAllocation(page: Page): Promise<IssueColumnAllocation> {
  return settledValue("the issue column's independent allocations", () =>
    page.evaluate(() => {
      const root = document.documentElement;
      const frame = document.querySelector("[data-page-frame]");
      if (frame === null) throw new Error("The issue column has no page frame P");
      const widthOf = (selector: string): number => {
        const element = document.querySelector(selector);
        return element?.checkVisibility({ visibilityProperty: true })
          ? element.getBoundingClientRect().width
          : 0;
      };
      const rem = Number.parseFloat(getComputedStyle(root).fontSize);
      return {
        clientWidth: root.clientWidth,
        comment:
          window.innerWidth > 761
            ? widthOf('[data-testid="desktop-margin-shell"][data-details]')
            : 0,
        contents: widthOf('aside[data-testid="issue-contents"]'),
        inset: (frame.getBoundingClientRect().width >= 48 * rem ? 1.5 : 0.875) * rem,
        rail: widthOf('[data-testid="icon-rail"]'),
        sidebar: window.matchMedia("(min-width: 80rem)").matches
          ? widthOf("[data-issue-sidebar-slot]")
          : 0,
      };
    })
  );
}

/** The client width less each occupied region once and the P-derived inset on each side. */
export function issueColumnWidth({
  clientWidth,
  comment,
  contents,
  inset,
  rail,
  sidebar,
}: IssueColumnAllocation): number {
  return clientWidth - rail - sidebar - comment - contents - 2 * inset;
}

/** Whether the page is at a phone's width for the issue page and its dialogs: below 768 px,
 *  where the design gives every control its phone height (Part 3, 15.1). The Inbox splits its
 *  own layout at another width (`reading-pane.ts`'s `SPLIT_WIDTH`). */
export function issuePagePhone(page: Page): boolean {
  return (page.viewportSize()?.width ?? 0) < 768;
}

/** The rows that have run a `phase`. The automatic `freshDatabase` fixture (`e2e/test.ts`)
 *  empties the database before each row, so a row's first `phase` seeds it as that fixture left
 *  it, and only a later `phase` of the same row empties it again. */
const phasedRows = new WeakSet<TestInfo>();

/**
 * One seeded issue, read by alice with the new page turned on: the database is empty, `seed`
 * writes what the row reads, alice signs in to a new context, `withIssuePage` turns the page on
 * for her, and a page opens at 1440 by 900. A row that reads two seeds runs a `phase` for each,
 * and each `phase` after the row's first resets the database, which ends every session.
 */
export async function phase<T>(
  browser: Browser,
  seed: () => Promise<T>,
  body: (page: Page, seeded: T) => Promise<void>
): Promise<void> {
  // Route inventory readers import the locators without loading real-stack helpers.
  const [{ resetDatabase }, { asUser }] = await Promise.all([import("./seed"), import("./users")]);
  const row = test.info();
  if (phasedRows.has(row)) {
    await resetDatabase();
  }
  phasedRows.add(row);
  const seeded = await seed();
  const context = await asUser(browser, "alice");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await page.setViewportSize(DESKTOP);
    await body(page, seeded);
  } finally {
    await context.close();
  }
}

/** Opens `path` and waits for the new page's root, so a row's first failure is an assertion of
 *  its own and not a navigation that never settled (decision 26 of the parts). The root is drawn
 *  in its first frame, while it still says "Loading issue…", so this waits on until the read has
 *  answered: for the loaded issue's column, or the refused address's heading. A check of absence
 *  made next reads the page, not its loading state. */
export async function gotoIssue(page: Page, path: string): Promise<void> {
  await page.goto(path);
  await expect(issuePage(page), `${path} drew no [data-issue-page]`).toHaveCount(1);
  await issueRead(page, path);
}

/** Waits until the page's read of its issue has answered, as `gotoIssue` does after `goto`: for
 *  a reload or a move back, which reach the page without it. */
export async function issueRead(page: Page, path = page.url()): Promise<void> {
  await expect(
    page
      .getByTestId("issue-column")
      .or(issuePage(page).getByRole("heading", { level: 1 }))
      .first(),
    `${path} is still loading its issue`
  ).toBeVisible();
}

export function issuePage(page: Page): Locator {
  return page.locator("[data-issue-page]");
}

/** The whole view row: the five controls or the one control, Outline, and Keys. */
export function filterRow(page: Page): Locator {
  return page.locator("[data-filter-row]");
}

/** The five controls, in either of their two shapes. */
export function presetRow(page: Page): Locator {
  return page.getByTestId("issue-presets");
}

/** The row of five, from 1280 px up. */
export function presetToolbar(page: Page): Locator {
  return page.getByRole("toolbar", { exact: true, name: CONTROL_LABELS.presets });
}

/** The five toggles of the row, from 1280 px up. */
export function presetToggles(page: Page): Locator {
  return presetRow(page).locator("button[aria-pressed]");
}

export function presetToggle(page: Page, preset: Preset): Locator {
  return presetRow(page).getByRole("button", { exact: true, name: PRESET_NAMES[preset] });
}

/** The count one control draws: beside its toggle from 1280 px up, and inside the one control
 *  below that. */
export function presetCount(page: Page, preset: Preset): Locator {
  return presetRow(page).locator(`[data-preset-count="${preset}"]`);
}

/** The one control the row is below 1280 px, inside the row: the shared display menu's trigger
 *  (`DisplayMenu`). */
export const PRESET_CHOOSER = `button[data-control="${CONTROL.displayMenu}"]`;

/** The one control the row is below 1280 px, named by the view that is on and its signal. */
export function presetChooser(page: Page): Locator {
  return presetRow(page).locator(PRESET_CHOOSER);
}

/** The one control's menu while it is open: the shared display menu's panel, a `dialog` named
 *  `CONTROL_LABELS.presets`, which the page draws in the document's body. */
export function presetMenu(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: CONTROL_LABELS.presets });
}

/** The one menu the page has open: the page opens at most one at a time. It is the one control's
 *  (`presetMenu`) or another `menu` the page opens. */
export function openMenu(page: Page): Locator {
  return page.getByRole("menu").or(presetMenu(page));
}

/** One choice of the one control's menu: a `radio`, checked where it is the view on, named by
 *  its view's word and then its signal. */
export function presetMenuItem(page: Page, preset: Preset): Locator {
  return presetMenu(page).getByRole("radio", {
    name: new RegExp(`^${PRESET_NAMES[preset]}( |$)`),
  });
}

/** The icon rail the shell draws on the new page in place of its sidebar. */
export function iconRail(page: Page): Locator {
  return page.getByTestId("icon-rail");
}

/** The shell's retained comment margin, separate from the issue's property sidebar. */
export function marginShell(page: Page): Locator {
  return page.getByTestId("desktop-margin-shell");
}

export function marginResizeHandle(page: Page): Locator {
  return page.getByLabel("Resize margin");
}

/** The shell margin's own Close, in its head: the margin still draws a document's threads on
 *  the new page, and a card inside it can carry a control of that name. */
export function detailsClose(page: Page): Locator {
  return marginShell(page)
    .getByTestId("details-close")
    .and(page.getByRole("button", { exact: true, name: CONTROL_LABELS.close }));
}

/** The issue page's sidebar, where every property the Details panel held now stands (the
 *  design's Part 2, 11.2): the box its groups are drawn into, at whichever of its three places
 *  the width puts it. */
export function issueSidebar(page: Page): Locator {
  return page.locator("[data-issue-sidebar]").first();
}

/** The control that opens and closes the sidebar where the page folds it to one line of its
 *  group names, from 761 to 1279 px (`SidebarFold`); absent at every other width, where the
 *  groups are always drawn. */
export function sidebarFold(page: Page): Locator {
  return page.locator("[data-sidebar-fold] > button[aria-controls]");
}

/** Opens the sidebar's groups, unless they are drawn already: the key that opened Details,
 *  `Shift+M`, opens the fold where the page folds them away (the design's 11.5). */
export async function openDetails(page: Page): Promise<void> {
  // Whether the groups stand drawn is the width's own answer, settled before this is called:
  // the page draws them folded from 761 to 1279 px and open at every other width.
  if (await issueSidebar(page).isVisible()) return;
  await page.keyboard.press("Shift+M");
  await expect(issueSidebar(page), "Shift+M did not open the sidebar").toBeVisible();
}

/** The sidebar's History group as a whole list: the group draws the three newest events and
 *  "Show the history", which draws the whole list in their place (the design's Part 2, 11.2),
 *  so a row that reads the log, the runs, the handoffs or the Legion block presses it. Opens the
 *  sidebar first where the page folds it, and does nothing where the whole list is drawn
 *  already - an address of the history draws it at once (`details-more.tsx`). The group's own
 *  read of its three events draws the control, so this waits for whichever of the two the group
 *  is at rather than passing over a group whose read is still out. */
export async function showWholeHistory(page: Page): Promise<void> {
  await openDetails(page);
  const whole = page.getByTestId("issue-history");
  const showHistory = issueSidebar(page).getByRole("button", {
    exact: true,
    name: CONTROL_LABELS.show_history,
  });
  await expect(
    whole.or(showHistory).first(),
    "the History group drew neither the whole list nor Show the history"
  ).toBeVisible();
  // The wait above drew one of the two, so this reads which of them the group is at.
  if (await whole.isVisible()) return;
  await showHistory.click();
  await expect(whole, "Show the history drew no history").toBeVisible();
}

/** Folds the sidebar's groups away again, where the page folds them; where it does not they
 *  stay drawn, as nothing hides them there. */
export async function closeDetails(page: Page): Promise<void> {
  // The fold is the width's own control, drawn with the page and by no read of this one's.
  if ((await sidebarFold(page).count()) === 0) return;
  // The groups are open only where a row opened them, so this reads that row's own state.
  if (!(await issueSidebar(page).isVisible())) return;
  await sidebarFold(page).click();
  await expect(issueSidebar(page), "the sidebar did not fold away").toBeHidden();
}

/** The Contents pane where its quarter share fits beside the body (`useContentsPaneFit`). */
export function contentsPane(page: Page): Locator {
  return page.getByTestId("issue-contents");
}

/** The Outline control where Contents does not fit beside the conversation. */
export function outlineControl(page: Page): Locator {
  return page.getByRole("button", { exact: true, name: CONTROL_LABELS.outline });
}

/** The sheet the Outline control opens. */
export function outlineSheet(page: Page): Locator {
  return page.getByTestId("issue-outline-sheet");
}
