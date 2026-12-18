/** The pages the layout layer reads against the layout rule: every reviewed page of
 *  `e2e/review-routes.ts`, the pages that list excludes only because a pixel comparison or a scan
 *  would not read them the same twice, two pages a reader's choice in this browser draws another
 *  way - the new issue page and the project's board - the project page and its Architecture
 *  tab, which draw from the architecture source the stress layer syncs on the server, and a
 *  document and a comment that each hold a display formula wider than its column (the math
 *  routes). A route may also carry states - what the page draws once the reader has acted on it -
 *  each read at every width after the plain load, facts each of its readings must show beyond
 *  the rule (`holds`), and the mark that lets its widest two widths resize the page it read at
 *  1280 px rather than load it again (`reuseWide`).
 *
 *  `e2e/layout-rule.stub.e2e.ts` reads them all, against a recording of their HTTP answers and of
 *  the document and live sockets they draw from (`e2e/layout-sockets.ts`), on every pull request.
 *
 *  Data and locators only, as `e2e/review-routes.ts` is, so `e2e/__tests__/layout-routes.test.ts`
 *  reads it without a browser or a harness: it imports Playwright, a key builder of the app's
 *  own, and modules of data, locators and the waits built from them, none of which starts a
 *  server or reaches `./psql`. */
import type { BrowserContext, Locator, Page } from "@playwright/test";

import { userPreferenceStorageKey } from "../web/src/features/shell/userPreference";
import { openIssueDetails } from "./issue-details";
import { withIssuePage } from "./issue-page-option";
import { hasReadingPane } from "./reading-pane";
import {
  inboxApprovalDrawn,
  type ReviewedRoute,
  type ReviewSeed,
  reviewRoutes,
} from "./review-routes";
import { clickWithRendererDiagnosis } from "./settled";
import type { WalkRoutePath } from "./two-builds-routes";

/** The ids the stress layer (`e2e/layout-seed.ts`) adds to the review corpus's. */
export interface LayoutSeed extends ReviewSeed {
  /** The live session `/agents/:sessionId/live` and `/agents/:sessionId/artifacts/:slug` open. */
  readonly agentSession: string;
  /** The picture uploaded to that session's conversation. */
  readonly agentArtifactSlug: string;
  /** The answered ask whose three options run to 160 characters, which Done's `answered-opened`
   *  state opens: its ask, which is its row's id in Done. */
  readonly doneAnswered: string;
  /** The open approval request over a spec and its Verification document that the Inbox's
   *  `approval-opened` state opens: its ask, which is its Inbox row's id. */
  readonly inboxApproval: string;
  /** When the stress layer finished writing, ISO 8601. The rows pin their page clock a minute
   *  after it, so every relative time a page draws ("2 minutes ago") reads the same gap on every
   *  run, and a replay of an old recording does not widen it to "3 weeks ago". */
  readonly seededAt: string;
  /** The issue the two math routes open (`math-document`, `math-comment`), whose document and
   *  comment each hold `WIDE_FORMULA_MARKDOWN`. */
  readonly mathIssue: string;
  /** That document's slug. */
  readonly mathDocumentSlug: string;
  /** That comment's id. */
  readonly mathComment: string;
}

/** The name of that picture, which its page draws as its heading. */
export const AGENT_PICTURE = "layout-stress-screenshot-of-the-issue-header-at-1280.png";
/** The first words of the live session's reply, which its live view draws once the replay lands. */
export const AGENT_REPLY_OPENING = "The audit is read.";
/** The repository CORE's architecture source is read from. */
export const ARCHITECTURE_REPO = "acme/layout-architecture";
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

/** The display formula the math routes' document and comment hold, on lines of their own: forty
 *  fractions and powers in one sum, which KaTeX draws on one line wider than the widest column
 *  the five widths draw, so it scrolls sideways in its own box at every width. */
export const WIDE_FORMULA = Array.from(
  { length: 40 },
  (_, index) => String.raw`\frac{a_{${index + 1}}}{b_{${index + 1}}} x^{${index + 1}}`
).join(" + ");
/** The paragraphs before and after that formula, each long enough that its column wraps it at
 *  every width, and each with no character markdown reads as a mark. */
export const FORMULA_PROSE = [
  "Above the formula: a display formula wider than its column scrolls sideways inside its own box, at the size its author wrote it, and nothing else moves for it. These words wrap inside the same column at every width from a phone to a wide screen, so no line of them runs past the edge of the column however wide the formula below them draws.",
  "Below the formula: the column keeps the width the page gives it, and the words after the formula wrap inside it as the words before it do. Neither the thread nor the document around the formula scrolls sideways, and the page itself never grows wider than the window the reader set, at any of the five widths the layout rule reads.",
] as const;
/** The text of the math routes' document and comment: a paragraph, the formula, a paragraph. */
export const WIDE_FORMULA_MARKDOWN = `${FORMULA_PROSE[0]}\n\n$$\n${WIDE_FORMULA}\n$$\n\n${FORMULA_PROSE[1]}\n`;
/** One unbreakable inline piece wider than even the widest comment column. */
export const WIDE_INLINE_FORMULA = String.raw`\text{${Array(4)
  .fill("the number of open questions in this release")
  .join(" and ")}}`;
/** A display formula's own box: the preview `packages/proof-editor/src/math-katex.css` lets
 *  scroll sideways, the one box `measureLayout` lets scroll for a formula (its `SCROLLS_FOR`). */
const FORMULA_BOX = "[data-math='block'] > [data-math-preview]";

/** Opens every closed `CappedGroup` in `scope`, one "+N" press at a time, until none is closed,
 *  and answers how many presses that took. It reads the component's own contract: a closed group
 *  is `[data-layout-group]` with no `data-layout-open`, and its "+N" control is the button marked
 *  `data-layout-more` (or the one inside the `li` so marked, for a named list), which reads
 *  `aria-expanded="false"` while the group is closed and names the group in `aria-controls`.
 *  Each press waits for its own group to open before the next is read, and a press may draw
 *  groups that were folded inside the one it opened, which the next round finds. `group` keeps
 *  it to the groups of that name. Fewer presses than `atLeast` throws: a state that opened
 *  nothing would read the folded page again. Past `maxPresses` presses it throws, since a group
 *  that never stays open would otherwise be pressed for ever. */
export async function openCappedGroups(
  scope: Page | Locator,
  {
    atLeast,
    group,
    maxPresses = 50,
  }: { readonly atLeast: number; readonly group?: string; readonly maxPresses?: number }
): Promise<number> {
  const groups =
    group === undefined
      ? "[data-layout-group]:not([data-layout-open])"
      : `[data-layout-group=${JSON.stringify(group)}]:not([data-layout-open])`;
  const closed = scope
    .locator(
      `${groups} :is(button[data-layout-more], [data-layout-more] > button)[aria-expanded="false"]`
    )
    .filter({ visible: true });
  for (let presses = 0; ; presses += 1) {
    // The caller settled the page, and each press below waits for its own group to open.
    const left = await closed.count();
    if (left === 0) {
      if (presses < atLeast) {
        throw new Error(
          `openCappedGroups: ${presses} "+N" press(es) of ${group ?? "any"} group, fewer than ${atLeast}; the page drew no group past its cap to open`
        );
      }
      return presses;
    }
    if (presses >= maxPresses) {
      throw new Error(
        `openCappedGroups: ${left} group(s) still closed after ${maxPresses} presses of "+N"`
      );
    }
    const control = closed.first();
    // The control's own attribute, read once to find the group this one press opens.
    const opened = await control.getAttribute("aria-controls");
    await clickWithRendererDiagnosis("the capped group's +N", control);
    await scope
      .locator(`[id=${JSON.stringify(opened ?? "")}][data-layout-open]`)
      .waitFor({ state: "attached" });
  }
}

/** What the page draws once the reader has acted on it: a drawer open, rows selected, a group
 *  expanded. `act` runs on the settled page, with the seed the row read it from, and returns once
 *  what it opened is drawn. */
export interface LayoutState {
  /** The state's own name, which a failing reading names it by. */
  readonly name: string;
  readonly act: (page: Page, seed: LayoutSeed) => Promise<void>;
  /** The `data-layout-group` names the page must mark in this state beyond its route's own: a
   *  state draws on the page its route loads, so a state reading requires the route's groups
   *  (`LayoutRoute.requiredGroups`) and these (`requiredGroupsOf` in `e2e/layout-check.ts`). */
  readonly requiredGroups?: readonly string[];
}

export interface LayoutRoute {
  /** The route's own name, which a row's title and a failing reading name it by. */
  readonly name: string;
  readonly pattern: WalkRoutePath;
  readonly path: (seed: LayoutSeed) => string;
  /** What has to be on the screen before the page has settled (`waitForRouteSettled`, which waits
   *  for no paint on a layout row's page, answered from routes): content alone, never a state that
   *  is paint alone, which moves no box a reading measures. */
  readonly ready: (page: Page) => readonly Locator[];
  /** A choice the reader made in this browser that the page reads, set on the row's context
   *  before its first load. */
  readonly prepare?: (context: BrowserContext) => Promise<void>;
  /** The states read after the plain load, at every width. */
  readonly states?: readonly LayoutState[];
  /** The `data-layout-group` names the page must mark as it loads with the stress layer, so a
   *  growing group nobody marked fails rather than passing unmeasured. */
  readonly requiredGroups?: readonly string[];
  /** The fewest elements the page's own region (`[data-testid="main-content"]`) holds once drawn,
   *  where it is fewer than `MIN_ELEMENTS` (`e2e/layout-check.ts`), with why. The route's ready
   *  locators still have to be on the screen first, so a sign-in page or a skeleton still fails. */
  readonly minElements?: { readonly count: number; readonly reason: string };
  /** Read at 1440 and 1920 px by resizing the page read at 1280 px, not by loading it again
   *  (`RESIZED_WIDTHS` in `e2e/layout-check.ts`). Set only on a route whose page, from 1280 px
   *  up, follows a change of width - in CSS, or in code that listens for the resize - and holds
   *  nothing a resize keeps from the width before: no state, no width read once as it loads, no
   *  placement made once, no measurement kept for what is not drawn. A route without it loads
   *  fresh at every width, which is what a new route does until its page is checked; a route with
   *  states never carries it (`checkLayout` refuses that). */
  readonly reuseWide?: true;
  /** What each reading of the route must show beyond the rule, read on the settled page after
   *  its layout reading (`checkLayout` in `e2e/layout-check.ts`). */
  readonly holds?: (page: Page) => Promise<RouteFacts>;
}

/** What a route's `holds` read: its readings, as the words of the row's printed line, and a
 *  sentence for each fact the page does not show. */
export interface RouteFacts {
  readonly read: string;
  readonly unheld: readonly string[];
}

/** The Peek drawer, the Inbox over the page it is opened from: the compact header's Peek below
 *  the wide layout, the sidebar's from it up (`app.tsx`, `Sidebar.tsx`). */
const peekDrawer: LayoutState = {
  act: async (page) => {
    await page
      .getByRole("button", { name: "Peek at the inbox without leaving this page" })
      .filter({ visible: true })
      .first()
      .click();
    const drawer = page.getByTestId("inbox-drawer");
    await drawer.getByRole("checkbox").first().waitFor();
  },
  name: "peek-drawer",
};

/** Two rows of the issues table selected, which draws the selection toolbar over the page. */
const twoRowsSelected: LayoutState = {
  act: async (page) => {
    const rows = page.locator("#project-issues-panel tr[data-issue-row]");
    for (const index of [0, 1]) {
      await rows.nth(index).getByRole("checkbox").check();
    }
    await page.getByRole("toolbar").filter({ hasText: "2 selected" }).waitFor();
  },
  name: "two-rows-selected",
};

/** The issues table searched for the stress issue by its title, which draws that issue's row and
 *  its Labels cell, the stress issue's 13 labels, a list of R3. The table draws only the rows in
 *  its window, and the plain load's window does not reach that row, so the plain load cannot be
 *  held to the group. */
const stressRowSearched: LayoutState = {
  act: async (page) => {
    const words = STRESS_TITLE.slice(0, 40);
    await page.getByRole("searchbox", { name: "Search issues" }).fill(words);
    await page
      .locator("#project-issues-panel tr[data-issue-row]")
      .filter({ hasText: words })
      .first()
      .waitFor();
  },
  name: "stress-row-searched",
  requiredGroups: ["labels"],
};

/** The board with every card's labels opened by its "+N": the stress issue's card holds 13
 *  labels, past the cap, so they wrap inside the card. */
const boardLabelsOpened: LayoutState = {
  act: async (page) => {
    await openCappedGroups(page, { atLeast: 1, group: "labels" });
  },
  name: "labels-opened",
  requiredGroups: ["labels"],
};

/** A priority's issues table with its Labels column ticked under Columns: the table opens with
 *  Labels hidden (`priorities/PriorityPage.tsx`), and the stress issue's row then draws its 13
 *  labels, a list of R3. */
const priorityLabelsShown: LayoutState = {
  act: async (page) => {
    const work = page.getByRole("region", { name: "Priority issues" });
    await work.getByRole("button", { exact: true, name: "Columns" }).click();
    await page
      .getByRole("dialog", { name: "Columns" })
      .getByRole("checkbox", { exact: true, name: "Labels" })
      .check();
    await page.keyboard.press("Escape");
    await work.locator('[data-layout-group="labels"]').first().waitFor();
  },
  name: "labels-shown",
  requiredGroups: ["labels"],
};

/** The Delivery page's session-groups editor, which "Edit groups" opens from the foot of the
 *  page's filter panel (the row's one filter trigger, `data-control="panel-trigger"`): each group
 *  lists its sessions as chips, a list of R3, and the stress layer's group holds eleven, past the
 *  cap. */
const sessionGroupsEdited: LayoutState = {
  act: async (page) => {
    await page.locator('[data-control="control-row"] [data-control="panel-trigger"]').click();
    await page.getByRole("button", { exact: true, name: "Edit groups" }).click();
    await page
      .getByRole("dialog", { name: "Session groups" })
      .locator('[data-layout-group="group-sessions"]')
      .first()
      .waitFor();
  },
  name: "session-groups",
  requiredGroups: ["group-sessions"],
};

/** That editor with every group's sessions opened by its "+N". */
const sessionGroupsOpened: LayoutState = {
  act: async (page, seed) => {
    await sessionGroupsEdited.act(page, seed);
    await openCappedGroups(page.getByRole("dialog", { name: "Session groups" }), {
      atLeast: 1,
      group: "group-sessions",
    });
  },
  name: "session-groups-opened",
  requiredGroups: ["group-sessions"],
};

/** Every capped group of the Agents page opened by its "+N": the roles of each drawn row (the
 *  stress layer's first session holds fourteen), then every agent selected and the composer's
 *  chosen agents. The rows are opened before the selection, so the composer that sticks to the
 *  bottom of a narrow screen covers none of their controls. */
const groupsExpanded: LayoutState = {
  act: async (page) => {
    await openCappedGroups(page, { atLeast: 1, group: "roles" });
    await page.getByRole("checkbox", { name: "Select all matching agents" }).check();
    await page.getByRole("region", { exact: true, name: "Broadcast" }).waitFor();
    await openCappedGroups(page, { atLeast: 1, group: "chosen-agents" });
  },
  name: "groups-expanded",
  requiredGroups: ["roles", "chosen-agents"],
};

/** Every agent selected for a broadcast, which draws the composer and its list of chosen agents
 *  (`AgentsPage.tsx`'s "Selected agents"): the stress layer's 18 sessions are past its cap. */
const allAgentsSelected: LayoutState = {
  act: async (page) => {
    await page.getByRole("checkbox", { name: "Select all matching agents" }).check();
    await page.getByRole("region", { exact: true, name: "Broadcast" }).waitFor();
  },
  name: "all-agents-selected",
  requiredGroups: ["chosen-agents"],
};

/** The Inbox row `id` opened, the way the pointer opens it: below the wide layout its reading
 *  view stands in place of the list, from it up the reading column shows it beside the list. */
async function openInboxRow(page: Page, id: string): Promise<void> {
  await page.locator(`[data-inbox-row="${id}"]`).first().locator("time").first().click();
  await (hasReadingPane(page)
    ? page.locator(`[data-inbox-row="${id}"][data-inbox-selected="true"]`)
    : page.locator(`[data-inbox-reading-row="${id}"]`)
  ).waitFor();
}

/** The first row of the Inbox opened. */
const inboxItemOpened: LayoutState = {
  act: async (page) => {
    // The list has settled before a state acts, and a row carries its id from its first frame.
    const id = await page.locator("[data-inbox-row]").first().getAttribute("data-inbox-row");
    if (id === null) throw new Error("the Inbox's first row carries no data-inbox-row id");
    await openInboxRow(page, id);
  },
  name: "item-opened",
};

/** The stress layer's open approval over a spec and its Verification document opened by its own
 *  row, which the fresh seed lists under No priority, a band that opens unfolded, so the reading
 *  does not depend on what the Inbox lists first. The page is read once the approval is drawn
 *  (`inboxApprovalDrawn`): until its document's read lands, the item holds no line of the
 *  request's state to measure. */
const inboxApprovalOpened: LayoutState = {
  act: async (page, seed) => {
    await openInboxRow(page, seed.inboxApproval);
    await inboxApprovalDrawn(page).first().waitFor();
  },
  name: "approval-opened",
};

/** The stress layer's answered ask whose three options run to 160 characters, opened in Done by
 *  its own row: the reading column, or below the wide layout the reading view, draws the ask's
 *  card and the record of the reader's answer, whose chosen option is a pill of those 160
 *  characters in a list of R3 (`DonePane.tsx`). The page is read once that record is drawn. */
const doneAnsweredOpened: LayoutState = {
  act: async (page, seed) => {
    await openInboxRow(page, seed.doneAnswered);
    await page
      .locator(`[data-done-record] li[data-answer-row="${seed.doneAnswered}"]`)
      .first()
      .waitFor();
  },
  name: "answered-opened",
  requiredGroups: ["options"],
};

/** That row opened and left again by the reading view's own Inbox control, which brings the
 *  list back at the row: below the wide layout alone, where the list gave way to the view; from
 *  it up the list never left, so this reads the opened row beside it. */
const inboxBackToList: LayoutState = {
  act: async (page, seed) => {
    await inboxItemOpened.act(page, seed);
    if (hasReadingPane(page)) return;
    await page
      .getByTestId("inbox-reading-view")
      .getByRole("button", { exact: true, name: "Back to the Inbox list" })
      .click();
    await page.getByTestId("inbox-reading-view").waitFor({ state: "detached" });
    await page.getByTestId("inbox-list").waitFor();
  },
  name: "back-to-list",
};

/** The lists of chips today's issue page draws from the stress issue's data: its 13 labels, its
 *  13 components, its 15 pull requests, and its links that are no pull request. Each is a list of
 *  R3, which `components/CappedGroup.tsx` marks with these names. The header draws the labels as
 *  the page loads; the components, the pull requests and the links are rows of its Details, which
 *  the reader opens (`issueDetailsOpen`). */
const ISSUE_HEADER_GROUPS = ["labels"];
const ISSUE_DETAILS_GROUPS = [...ISSUE_HEADER_GROUPS, "components", "pull-requests", "links"];

/** Opens today's issue header's Details as a reader does. Whether it is open is the reader's
 *  choice, kept in this browser (`issue.details`), so once Details is drawn the choice is
 *  forgotten again: the row's next fresh load reads the page as it loads for a reader who never
 *  opened it. */
async function openIssueHeaderDetails(page: Page): Promise<void> {
  await openIssueDetails(page);
  // Every login's choice: the key is the preference's and then the login
  // (`userPreferenceStorageKey`).
  const prefix = userPreferenceStorageKey("", "issue.details");
  await page.evaluate((keyPrefix) => {
    for (const key of Object.keys(window.localStorage)) {
      if (key.startsWith(keyPrefix)) window.localStorage.removeItem(key);
    }
  }, prefix);
}

/** Today's issue header with its Details open. */
const issueDetailsOpen: LayoutState = {
  act: openIssueHeaderDetails,
  name: "details-open",
  requiredGroups: ISSUE_DETAILS_GROUPS,
};

/** Details open, and every capped group on the page opened by its "+N", each then showing every
 *  entry by the reader's own choice (`data-layout-open`). */
const issueGroupsExpanded: LayoutState = {
  act: async (page) => {
    await openIssueHeaderDetails(page);
    await openCappedGroups(page, { atLeast: 1 });
  },
  name: "groups-expanded",
  requiredGroups: ISSUE_DETAILS_GROUPS,
};

/** The states every route of today's issue page is read in, after its plain load. */
const ISSUE_STATES = [issueDetailsOpen, issueGroupsExpanded];

/** The names of Dashboard's four Progress tiles, in their order (`DASHBOARD_WORDS.tiles`,
 *  `web/src/features/issue-page/page-words-dashboard.ts`): each tile is a button its name opens,
 *  and the list it opens is named the same. */
const DASHBOARD_TILES = [
  "Statements met",
  "Checks passed",
  "Children done",
  "Questions waiting on others",
];

/** Every tile of Dashboard's Progress part opened, as a reader presses each: a tile draws the
 *  list of what its number counts only once it is pressed (`dashboard/ProgressTiles.tsx`), and
 *  that list names each statement, check, child or question by its whole name, which on the
 *  stress issue is a sentence. A tile that counts nothing opens an empty list. The state waits
 *  for one entry of them all, so a state that drew no entry fails rather than read the closed
 *  tiles again, and then for every entry's own name: an entry stands in the page's word for its
 *  kind ("check"), marked as the page's own words, until Dashboard's batched read of names
 *  answers, and a reading of that short word would miss a name too long for its tile. */
const dashboardTilesOpen: LayoutState = {
  act: async (page) => {
    const progress = page
      .locator("#issue-dashboard-panel")
      .getByRole("region", { exact: true, name: "Progress" });
    for (const name of DASHBOARD_TILES) {
      await progress.getByRole("button", { name: new RegExp(`^${name}`) }).click();
      await progress.getByRole("list", { exact: true, name }).waitFor({ state: "attached" });
    }
    await progress.getByRole("listitem").first().waitFor();
    await progress.locator("li[data-page-chrome]").first().waitFor({ state: "detached" });
  },
  name: "tiles-open",
};

/** A short page's floor: four fifths of what its own region drew at its narrowest width on the
 *  stress seed, so a page that drew a heading and nothing else still fails. */
function shortPage(measured: number): NonNullable<LayoutRoute["minElements"]> {
  return {
    count: Math.max(3, Math.floor(measured * 0.8)),
    reason: `a short page: ${measured} elements in its own region at its narrowest, on the stress seed`,
  };
}

/** What a reviewed route adds here: its states, the groups it must mark, its floor, and whether
 *  its widest widths resize the page (`reuseWide`). A route that is not marked, here or in
 *  `layoutRoutes` below, loads fresh at every width, each for its reason:
 *  - every route with states: a state leaves the page changed - a drawer or a dialog open, rows
 *    selected or searched, a capped list opened - where the next width would resize it, so
 *    `checkLayout` refuses the mark on such a route. Among them are `agents`, `project-issues`,
 *    every `issue-` route (`ISSUE_STATES`), `delivery`, whose states open its session-groups
 *    editor, and `project-board`, whose state opens the labels of every card.
 *  - `priorities`, `priorities-in-flight`, `priorities-backlog` and `priority`: their tables
 *    (`useTableLayout`, `web/src/components/table-layout.ts`) keep the measurements of rows they
 *    do not draw when the window's width changes.
 *  - `inbox`: its reading column places its document at the question's section only while the
 *    placement's hold lasts (`web/src/features/inbox/PaneDocument.tsx`), so a resized column
 *    keeps the place the width before chose, and its ready locator, "Skip to the answer", would
 *    prove that placement rather than one at the new width.
 *  - `issue-conversation`: it places the reader at the newest turn once
 *    (`web/src/features/conversation/use-follow-latest.ts`, whose placement follows no resize),
 *    and a scroll it did not make after that is read as the reader's own, which draws "Jump to
 *    latest". */
const additions: Readonly<
  Record<string, Pick<LayoutRoute, "minElements" | "requiredGroups" | "reuseWide" | "states">>
> = {
  "agent-workspace": { minElements: shortPage(7) },
  agents: {
    requiredGroups: ["roles"],
    states: [peekDrawer, allAgentsSelected, groupsExpanded],
  },
  broadcast: { minElements: shortPage(48), reuseWide: true },
  broadcasts: { minElements: shortPage(14), reuseWide: true },
  "credentials-machine": { minElements: shortPage(24), reuseWide: true },
  // The editor that holds the session-group chips draws only once "Edit groups" opens it, so
  // the group is required of those states and not of the plain page.
  delivery: { states: [sessionGroupsEdited, sessionGroupsOpened] },
  // Done's answered ask opened, whose record draws the chosen option of 160 characters. Its own
  // region drew 111 elements at 360 px on the stress seed, and 108 at 900 px, close to
  // MIN_ELEMENTS (measured: builds Job infra-8121-done-e2e-measure-done-floor-979vk).
  done: { minElements: shortPage(111), states: [doneAnsweredOpened] },
  // Each child's links are a capped group of their own, in every state: a state's groups replace
  // the route's.
  "issue-children": {
    requiredGroups: [...ISSUE_HEADER_GROUPS, "child-links"],
    states: ISSUE_STATES.map((state) => ({
      ...state,
      requiredGroups: [...(state.requiredGroups ?? []), "child-links"],
    })),
  },
  // Dashboard's tiles draw their lists only once pressed, beside the states of every issue tab.
  "issue-dashboard": { states: [...ISSUE_STATES, dashboardTilesOpen] },
  inbox: { states: [inboxItemOpened, inboxBackToList, inboxApprovalOpened] },
  machine: { minElements: shortPage(46), reuseWide: true },
  machines: { minElements: shortPage(15), reuseWide: true },
  "not-found": { minElements: shortPage(4), reuseWide: true },
  person: { minElements: shortPage(27), reuseWide: true },
  pipeline: { reuseWide: true },
  // The priority page's issues table opens with Labels hidden, so the page as it loads draws no
  // labels list; the reader who ticks Labels under Columns gets one.
  priority: { states: [priorityLabelsShown] },
  "project-document": { minElements: shortPage(49), reuseWide: true },
  "project-documents": { minElements: shortPage(40), reuseWide: true },
  // The Labels cell of the stress issue's row, which the searched table draws.
  "project-issues": { states: [twoRowsSelected, stressRowSearched] },
  settings: { reuseWide: true },
};

const reviewed: readonly LayoutRoute[] = reviewRoutes
  .filter((route): route is ReviewedRoute => route.kind === "reviewed")
  .map(({ name, path, pattern, ready }) => ({
    name,
    path,
    pattern,
    ready,
    // Today's issue page, whichever tab: the header draws the labels as it loads, and its Details
    // the components and the pull requests.
    ...(name.startsWith("issue-")
      ? { requiredGroups: ISSUE_HEADER_GROUPS, states: ISSUE_STATES }
      : {}),
    ...additions[name],
  }));

/** What `readWideFormula` reads of a page that holds a display formula wider than its column,
 *  every length in CSS pixels. */
interface WideFormulaReading {
  /** Each display formula's own box the page draws: how wide the box is, how wide what it holds
   *  is (its scroll width), how wide the formula is laid out alone, with no column around it, and
   *  the box's two edges. */
  readonly formulas: readonly {
    readonly alone: number;
    readonly box: number;
    readonly content: number;
    readonly left: number;
    readonly right: number;
  }[];
  /** Each drawn paragraph whose words are one of the prose paragraphs, by its index among them:
   *  its own box's edges, which are its column's, the leftmost and rightmost edge of its lines,
   *  its widest line and how many lines it takes. */
  readonly prose: readonly {
    readonly paragraph: number;
    readonly left: number;
    readonly right: number;
    readonly linesLeft: number;
    readonly linesRight: number;
    readonly widestLine: number;
    readonly lines: number;
  }[];
}

/** Reads the page's display formulas in their own boxes (`box`) and the paragraphs of
 *  `paragraphs` around them (`WideFormulaReading`). Runs in the page, so it closes over nothing.
 *  A formula is laid out alone for one measure - a copy of what its box holds, at the box's type
 *  size, in a box as wide as its content under `body`, outside every box of the page - and the
 *  copy is removed in the same task, so no frame draws it. */
function readWideFormula({
  box,
  paragraphs,
}: {
  readonly box: string;
  readonly paragraphs: readonly string[];
}): WideFormulaReading {
  const shown = (el: Element): boolean =>
    el.getClientRects().length > 0 && el.checkVisibility({ visibilityProperty: true });
  const formulas = [...document.querySelectorAll(box)].filter(shown).map((formula) => {
    const edges = formula.getBoundingClientRect();
    const alone = document.createElement("div");
    alone.style.cssText = `font-size: ${getComputedStyle(formula).fontSize}; left: 0; position: absolute; top: 0; visibility: hidden; width: max-content`;
    alone.append(...[...formula.childNodes].map((child) => child.cloneNode(true)));
    document.body.append(alone);
    const width = alone.getBoundingClientRect().width;
    alone.remove();
    return {
      alone: width,
      box: formula.clientWidth,
      content: formula.scrollWidth,
      left: edges.left,
      right: edges.right,
    };
  });
  const words = (el: Element): string => (el.textContent ?? "").replace(/\s+/g, " ").trim();
  const prose = [...document.querySelectorAll("p")]
    .filter((p) => shown(p) && paragraphs.includes(words(p)))
    .map((p) => {
      const edges = p.getBoundingClientRect();
      const range = document.createRange();
      range.selectNodeContents(p);
      const lines = [...range.getClientRects()].filter((rect) => rect.width > 0);
      return {
        left: edges.left,
        lines: new Set(lines.map((rect) => Math.round(rect.top))).size,
        linesLeft: Math.min(...lines.map((rect) => rect.left)),
        linesRight: Math.max(...lines.map((rect) => rect.right)),
        paragraph: paragraphs.indexOf(words(p)),
        right: edges.right,
        widestLine: Math.max(...lines.map((rect) => rect.width)),
      };
    });
  return { formulas, prose };
}

/** One pixel of slack on every edge, as `measureLayout` allows: a box's edges are fractional,
 *  its scroll sizes whole. */
const SLACK_PX = 1;

/** What a page that holds `WIDE_FORMULA_MARKDOWN` shows at every width: the formula draws at its
 *  full size - what its box holds is as wide as the formula laid out alone - and is wider than
 *  that box, so it scrolls sideways inside it. The box stands in the column of the paragraphs
 *  around it, and their lines fit that column. */
async function holdsWideFormula(page: Page): Promise<RouteFacts> {
  // Read after the route settled and its layout reading was taken, as `measureLayout` reads the
  // page: the formula, the paragraphs and every box are drawn by then.
  const reading = await page.evaluate(readWideFormula, {
    box: FORMULA_BOX,
    paragraphs: [...FORMULA_PROSE],
  });
  const px = (length: number): string => `${Math.round(length)}px`;
  const unheld: string[] = [];
  if (reading.formulas.length === 0) unheld.push("the page draws no display formula's box");
  for (const formula of reading.formulas) {
    if (Math.abs(formula.content - formula.alone) > SLACK_PX) {
      unheld.push(
        `the formula's box holds ${px(formula.content)} of a formula ${px(formula.alone)} wide alone, so the formula does not draw at its full size`
      );
    }
    if (formula.content <= formula.box + SLACK_PX) {
      unheld.push(
        `the formula is ${px(formula.content)} in its ${px(formula.box)} box, no wider than its column, so the reading shows no scroll inside its own box`
      );
    }
  }
  const undrawn = FORMULA_PROSE.filter(
    (_, index) => !reading.prose.some((paragraph) => paragraph.paragraph === index)
  );
  if (undrawn.length > 0) {
    unheld.push(`the page draws ${undrawn.length} of the paragraphs around the formula nowhere`);
  }
  for (const paragraph of reading.prose) {
    const column = `${px(paragraph.left)}-${px(paragraph.right)}`;
    if (
      paragraph.linesLeft < paragraph.left - SLACK_PX ||
      paragraph.linesRight > paragraph.right + SLACK_PX
    ) {
      unheld.push(
        `the lines of a paragraph span ${px(paragraph.linesLeft)}-${px(paragraph.linesRight)}, past its ${column} column`
      );
    }
    for (const formula of reading.formulas) {
      if (formula.left < paragraph.left - SLACK_PX || formula.right > paragraph.right + SLACK_PX) {
        unheld.push(
          `the formula's box spans ${px(formula.left)}-${px(formula.right)}, outside the ${column} column of the paragraphs around it`
        );
      }
    }
  }
  const read = [
    ...reading.formulas.map(
      (formula) =>
        `formula box=${px(formula.box)} content=${px(formula.content)} alone=${px(formula.alone)}`
    ),
    ...reading.prose.map(
      (paragraph) =>
        `prose${paragraph.paragraph + 1} widest-line=${px(paragraph.widestLine)} lines-span=${px(paragraph.linesRight - paragraph.linesLeft)} column=${px(paragraph.right - paragraph.left)} lines=${paragraph.lines}`
    ),
  ].join(" ");
  return { read, unheld };
}

/** The comment's wide inline piece is cut with an ellipsis and a source title, while the words
 *  beside it stay in the column. The display formula keeps the same facts as the document's. */
async function holdsWideInlineFormula(page: Page): Promise<RouteFacts> {
  const display = await holdsWideFormula(page);
  // The route settled on the drawn inline formula before its layout and formula readings.
  const inline = await page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>("p [data-math='inline'] > [data-math-preview]")]
      .filter((preview) => preview.checkVisibility({ visibilityProperty: true }))
      .map((preview) => {
        const piece = preview.querySelector(".base");
        const paragraph = preview.closest("p");
        if (piece === null || paragraph === null) return null;
        const edge = piece.getBoundingClientRect();
        const column = paragraph.getBoundingClientRect();
        const words = [...paragraph.childNodes].flatMap((node) => {
          if (node.nodeType !== Node.TEXT_NODE || (node.textContent ?? "").trim() === "") return [];
          const range = document.createRange();
          range.selectNodeContents(node);
          return [...range.getClientRects()].filter((rect) => rect.width > 0);
        });
        return {
          client: piece.clientWidth,
          columnLeft: column.left,
          columnRight: column.right,
          content: piece.scrollWidth,
          ellipsis: getComputedStyle(piece).textOverflow,
          left: edge.left,
          proseLeft: Math.min(...words.map((rect) => rect.left)),
          proseRight: Math.max(...words.map((rect) => rect.right)),
          right: edge.right,
          title: preview.title,
          words: words.length,
        };
      })
  );
  const unheld = [...display.unheld];
  if (inline.length !== 1)
    unheld.push(`the comment draws ${inline.length} inline previews, not one`);
  for (const formula of inline) {
    if (formula === null) {
      unheld.push("the inline preview has no formula piece or paragraph");
      continue;
    }
    if (
      Math.abs(formula.left - formula.columnLeft) > SLACK_PX ||
      Math.abs(formula.right - formula.columnRight) > SLACK_PX
    ) {
      unheld.push("the wide inline formula's piece does not end at its column's edges");
    }
    if (formula.ellipsis !== "ellipsis" || formula.content <= formula.client + SLACK_PX) {
      unheld.push("the wide inline piece is not cut with an ellipsis");
    }
    if (formula.title !== WIDE_INLINE_FORMULA) {
      unheld.push("the inline preview's title is not its whole source");
    }
    if (
      formula.words === 0 ||
      formula.proseLeft < formula.columnLeft - SLACK_PX ||
      formula.proseRight > formula.columnRight + SLACK_PX
    ) {
      unheld.push("the words beside the inline formula do not stay in its column");
    }
  }
  const read = inline
    .filter((formula) => formula !== null)
    .map(
      (formula) =>
        `inline-piece=${Math.round(formula.left)}-${Math.round(formula.right)}px column=${Math.round(formula.columnLeft)}-${Math.round(formula.columnRight)}px content=${formula.content}px client=${formula.client}px text-overflow=${formula.ellipsis} source-title=${formula.title === WIDE_INLINE_FORMULA} prose=${Math.round(formula.proseLeft)}-${Math.round(formula.proseRight)}px`
    )
    .join(" ");
  return { read: `${display.read} ${read}`, unheld };
}

/** The wide formula drawn by KaTeX in its own box, and the paragraph after it. */
function wideFormulaDrawn(page: Page): Locator[] {
  return [
    page.locator(`${FORMULA_BOX} .katex-display`).filter({ visible: true }).first(),
    page.getByText(FORMULA_PROSE[1], { exact: true }).filter({ visible: true }).first(),
  ];
}

/** The routes the review table excludes that this layer does not read either, each with why.
 *  Every other excluded route is read below; `e2e/__tests__/layout-routes.test.ts` holds the two
 *  lists to the table. */
export const layoutUnread: Readonly<Record<string, string>> = {
  "answers-redirect":
    "It sends its reader on to Done (`/?show=done`, ROUTES, web/src/route-data.ts), which the done route reads.",
  credentials:
    "It draws InboxPage, the same component as / (the inbox entry of ROUTES, web/src/route-data.ts), which the inbox route reads.",
  "replies-redirect":
    "It sends its reader on to the Inbox's Reply rows (ROUTES, web/src/route-data.ts), InboxPage, which the inbox route reads.",
  "unsent-edits":
    "It lists only the edits this browser saved and could not send, which a layout browser starts with none of, so it would read the empty state alone; e2e/kept-edits.e2e.ts reads the page with rows in it.",
  "unsent-edits-document":
    "The same page narrowed to one document's saved edits, which a layout browser holds none of (e2e/kept-edits.e2e.ts).",
};

export const layoutRoutes: readonly LayoutRoute[] = [
  ...reviewed,
  {
    name: "issue-spec-outline",
    // The new issue page: today's page unless the reader chose it, in this browser.
    path: (seed) => `/issues/${seed.issue}/spec`,
    pattern: "/issues/:key/*",
    prepare: (context) => withIssuePage(context, "alice"),
    // The page's root draws in its first frame, saying "Loading issue…"; the column and the
    // title are drawn once its read of the issue answered (`e2e/issue-page.ts`'s `gotoIssue`).
    ready: (page) => [
      page.getByTestId("issue-column"),
      // The stress issue's whole title, and its labels: one of them drawn, or - where the page
      // folds every one of them by width under INFRA-1196's R13, as at 360 px - its count of all
      // thirteen.
      page
        .locator("[data-issue-page]")
        .getByRole("heading", { exact: true, level: 1, name: STRESS_TITLE }),
      page
        .locator("[data-issue-page]")
        .getByText(new RegExp(`^(${STRESS_LABELS.join("|")})$`))
        .filter({ visible: true })
        .or(
          page
            .locator("[data-issue-page]")
            .getByRole("button", { exact: true, name: `+${STRESS_LABELS.length} labels` })
        )
        .first(),
    ],
    // Not `reuseWide`: the page's one measurer of cut words (`issue-page/clamp-measurer.ts`)
    // leaves a row in view at the cut it last had, so a resized page keeps the width before's.
  },
  {
    name: "project-board",
    // The project's board: its list unless the reader chose the board, in this browser.
    path: (seed) => `/projects/${seed.project}/issues`,
    pattern: "/projects/:key/issues",
    prepare: async (context) => {
      await context.addInitScript(() => {
        try {
          window.localStorage.setItem("dispatch.project.issue-view:alice", "board");
        } catch {
          // This frame has no storage of its own, and the page reads none from it.
        }
      });
    },
    ready: (page) => [page.locator("[data-board-card]").first()],
    // The stress issue's card draws its 13 labels, a list of R3.
    requiredGroups: ["labels"],
    states: [boardLabelsOpened],
  },
  {
    name: "project",
    // Excluded from the review table because it redirects with no architecture source; the
    // stress layer gives CORE one, so it opens on its Architecture tab.
    path: (seed) => `/projects/${seed.project}`,
    pattern: "/projects/:key",
    ready: (page) => [
      page.getByRole("heading", { exact: true, level: 1, name: "Core" }),
      page.getByRole("tab", { name: "Architecture", selected: true }),
    ],
    reuseWide: true,
  },
  {
    name: "project-architecture",
    // Excluded from the review table for want of a synced architecture source, which the
    // stress layer syncs.
    path: (seed) => `/projects/${seed.project}/architecture`,
    pattern: "/projects/:key/architecture",
    ready: (page) => [
      page.getByTestId("architecture-source").filter({ hasText: `${ARCHITECTURE_REPO}/main` }),
    ],
    reuseWide: true,
  },
  {
    minElements: shortPage(45),
    name: "agent-live",
    // Excluded from the review table because its frames land over a live socket and the view
    // scrolls as they do, so no two shots match; a layout reading taken once the replayed turns
    // are drawn reads the same boxes every time.
    path: (seed) => `/agents/${seed.agentSession}/live`,
    pattern: "/agents/:sessionId/live",
    ready: (page) => [
      page.getByTestId("agent-message-assistant").filter({ hasText: AGENT_REPLY_OPENING }),
    ],
    reuseWide: true,
  },
  {
    minElements: shortPage(41),
    name: "agent-artifact",
    // Excluded from the review table because its chrome is the issue-artifact page's; the
    // layout rule reads that chrome around a picture, which no other route draws.
    path: (seed) => `/agents/${seed.agentSession}/artifacts/${seed.agentArtifactSlug}`,
    pattern: "/agents/:sessionId/artifacts/:slug",
    ready: (page) => [
      page.getByRole("heading", { name: AGENT_PICTURE }),
      page.getByRole("img", { name: `${AGENT_PICTURE} version 1` }),
    ],
    reuseWide: true,
  },
  // The math routes: a display formula wider than its column between two paragraphs, in a
  // document and in a comment. Its own box scrolls, at full size, while the paragraphs stay in
  // their column. The comment also holds an inline formula whose wide piece is cut with an
  // ellipsis and whose preview's title holds its source. The ordinary dashboard draws stored
  // formulas; only staged creation stores them, so the recording run's server is staged.
  {
    holds: holdsWideFormula,
    name: "math-document",
    // The document in its editor, as `issue-artifact` reads it.
    path: (seed) => `/issues/${seed.mathIssue}/artifacts/${seed.mathDocumentSlug}`,
    pattern: "/issues/:key/*",
    // The connection dot, and the header with its arrival ring gone, as the issue-artifact row
    // waits for them; then the formula KaTeX drew and the paragraph after it.
    ready: (page) => [
      page.getByRole("status", { name: "connected" }),
      page.locator('[data-testid="artifact-header"]:not([data-highlighted])'),
      ...wideFormulaDrawn(page),
    ],
  },
  {
    holds: holdsWideInlineFormula,
    name: "math-comment",
    // The comment's own address, which opens its thread as the page lands: in the Conversation's
    // list from 768 px up, and in the thread view that takes the screen below it.
    path: (seed) => `/issues/${seed.mathIssue}/comments/${seed.mathComment}`,
    pattern: "/issues/:key/*",
    ready: (page) => [
      ...wideFormulaDrawn(page),
      page.locator("p [data-math='inline'][data-math-state='ready']").filter({ visible: true }),
    ],
  },
];
