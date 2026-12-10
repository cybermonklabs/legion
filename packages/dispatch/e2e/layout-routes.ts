/** This module defines the routes the layout layer checks and their browser setup.
 *  It includes every reviewed page of `e2e/review-routes.ts` and pages that list excludes
 *  only because a pixel comparison or scan would not read them the same twice.
 *  It also covers the new issue page, the project board, the project page and its
 *  Architecture tab, plus `delivery-not-set-up` and `sign-in`.
 *  Reader states follow the plain load; body states run on both loads at comparison widths.
 *
 *  `e2e/layout-rule.stub.e2e.ts` reads them all, against a recording of their HTTP answers and of
 *  the document and live sockets they draw from (`e2e/layout-sockets.ts`), on every pull request.
 *
 *  `e2e/__tests__/layout-routes.test.ts` reads the route definitions without a browser or test
 *  harness. This module imports Playwright and route helpers, but it starts no server
 *  and does not import `./psql`. */
import { type BrowserContext, expect, type Locator, type Page } from "@playwright/test";

import type { RecordResponse } from "../web/src/api/types";
import type { Preset } from "../web/src/features/issue-page/page-words";
import { REF_PREVIEW_CARD_ID } from "../web/src/features/refs/ref-preview-card";
import { userPreferenceStorageKey } from "../web/src/features/shell/userPreference";
import { expectTimeout } from "./expect-timeout";
import { openDisplayMenu } from "./filters";
import { showPhoneOptions } from "./inbox-filter";
import { openIssueDetails } from "./issue-details";
import { marginResizeHandle, marginShell } from "./issue-page";
import { expectOpeningLanded, focusRow } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import { isLiveSocketUrl } from "./live-socket-watch";
import { hasReadingPane } from "./reading-pane";
import {
  inboxApprovalDrawn,
  type ReviewedRoute,
  type ReviewSeed,
  reviewRoutes,
} from "./review-routes";
import { settledValue } from "./settled";
import { answerTo, type LiveClientFrame } from "./stub/live-frames";
import type { WalkRoutePath } from "./two-builds-routes";

/** The ids the stress layer (`e2e/layout-seed.ts`) adds to the review corpus's. */
export interface LayoutSeed extends ReviewSeed {
  /** The live session `/agents/:sessionId/live` and `/agents/:sessionId/artifacts/:slug` open. */
  readonly agentSession: string;
  /** The picture uploaded to that session's conversation. */
  readonly agentArtifactSlug: string;
  /** The open approval request over a spec and its Verification document that the Inbox's
   *  `approval-opened` state opens: its ask, which is its Inbox row's id. */
  readonly inboxApproval: string;
  /** Real anchored threads on the document used by the preservation route. */
  readonly documentComment: string;
  readonly documentCommentOther: string;
  readonly documentMark: string;
  /** The outline node of the stress issue's Verification check `c-routes`, whose paragraph the
   *  first of those threads quotes: the row the document route edits to draw the document. */
  readonly documentCommentNode: string;
  /** Actual primary-spec node ids, rather than an artifact the outline never reads. */
  readonly wholeTextStatement: string;
  readonly wholeTextDecision: string;
  /** The root comment the new issue page's Threads view opens. */
  readonly issueThread: string;
  /** When the stress layer finished writing, ISO 8601. The rows pin their page clock a minute
   *  after it, so every relative time a page draws ("2 minutes ago") reads the same gap on every
   *  run, and a replay of an old recording does not widen it to "3 weeks ago". */
  readonly seededAt: string;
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

/** Any one of the stress issue's labels, drawn whole. */
const STRESS_LABEL_TEXT = new RegExp(`^(${STRESS_LABELS.join("|")})$`);

/** Opens every closed `CappedGroup` in `scope`, one "+N" press at a time, until none is closed,
 *  and answers how many presses that took. It reads the component's own contract: a closed group
 *  is `[data-layout-group]` with no `data-layout-open`, and its "+N" control is the button marked
 *  `data-layout-more` (or the one inside the `li` so marked, for a named list), which reads
 *  `aria-expanded="false"` while the group is closed and names the group in `aria-controls`.
 *  Each press waits for its own group to open before the next is read, and a press may draw
 *  groups that were folded inside the one it opened, which the next round finds. `group` keeps
 *  it to the groups of that name. Fewer presses than `atLeast` throws: a state that opened
 *  nothing would read the folded page again. Past `maxPresses` presses it throws, since a group
 *  that never stays open would otherwise be pressed for ever. `eachPress`, where given, makes
 *  each press: it is handed that one press, the click of the "+N" control and the wait for its
 *  group to open, and awaits what its caller does around it, such as a phone row that closes a
 *  modal sheet before the press and opens it again after. The next count reads the page it
 *  leaves. */
export async function openCappedGroups(
  scope: Page | Locator,
  {
    atLeast,
    group,
    maxPresses = 50,
    eachPress = (press) => press(),
  }: {
    readonly atLeast: number;
    readonly group?: string;
    readonly maxPresses?: number;
    readonly eachPress?: (press: () => Promise<void>) => Promise<void>;
  }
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
    // The caller settled the page, and each press below, with whatever `eachPress` does around
    // it, waits for its own group to open.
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
    await eachPress(async () => {
      await control.click();
      await scope
        .locator(`[id=${JSON.stringify(opened ?? "")}][data-layout-open]`)
        .waitFor({ state: "attached" });
    });
  }
}

/** A reader action on a fresh, settled route. Body states run on both equal-B loads. */
export interface LayoutState {
  readonly name: string;
  readonly widths?: readonly number[];
  readonly after?: (page: Page) => void;
  readonly requiredGroups?: readonly string[];
  readonly act: (page: Page, seed: LayoutSeed) => Promise<void>;
  readonly pinnedFoot?: boolean;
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
  /** Browser answers or init scripts installed before the first load, after replay routes. */
  readonly setup?: (page: Page) => Promise<void>;
  /** The reader's way to the route's own surface after each fresh load of `path`, before any
   *  reader state: an act the page offers, never a write. Every load of a body-only reading (an
   *  equal-B pair's candidate and reference, and the inset, Contents and text readings) takes it
   *  as `bodyOnly`, which draws the same body with every external panel, the comment drawer
   *  among them, left closed (`readBodyInput`); a route reading takes the whole way in. */
  readonly open?: (
    page: Page,
    seed: LayoutSeed,
    reading: { readonly bodyOnly: boolean }
  ) => Promise<void>;
  /** Extra samples for this route, read in order with the common widths. */
  readonly extraWidths?: readonly number[];
  readonly newIssuePage?: boolean;
  readonly documentComments?: boolean;
  /** The same real body state is prepared on each candidate and reference load. */
  readonly bodyStates?: readonly LayoutState[];
  /** The preset of this route when it reads the new issue page. */
  readonly issueView?: Preset;
  /** Ordinary reader states, read on fresh loads after the plain route. */
  readonly states?: readonly LayoutState[];
  /** The `data-layout-group` names the page must mark as it loads with the stress layer, so a
   *  growing group nobody marked fails rather than passing unmeasured. */
  readonly requiredGroups?: readonly string[];
  /** The fewest elements the page's own region (`[data-testid="main-content"]`) holds once drawn,
   *  where it is fewer than `MIN_ELEMENTS` (`e2e/layout-check.ts`), with why. The route's ready
   *  locators still have to be on the screen first, so a sign-in page or a skeleton still fails. */
  readonly minElements?: { readonly count: number; readonly reason: string };
  /** Why the page has no shell column to measure. */
  readonly noColumn?: { readonly reason: string };
  /** A part of the column whose width the reader sets with a divider, which carries
   *  `data-keeps-width` while `state` holds a row open, so the width rule leaves it out of the
   *  2560-to-3840 px reading. At 3840 px the row reads the part's own elements in two loads in
   *  `state`: at the width the part opens at, and with `divider` dragged to its widest, where the
   *  pane beside it stands at `paneWidth` (`readListParts`, `readWidestList`, `e2e/layout-check.ts`;
   *  Verification v42 of INFRA-6938, `c-width`). */
  readonly readerSetList?: {
    readonly list: string;
    readonly row: string;
    readonly divider: string;
    readonly paneWidth: number;
    readonly state: string;
  };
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

/** The Inbox row `id` opened, the way the pointer opens it: below the split width its reading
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
 *  R3, which `components/CappedGroup.tsx` marks with these names. Every one of them is a row of
 *  the page's sidebar (the design's Part 2, 11.2 and 11.4), and from 761 to 1279 px the page
 *  folds the sidebar to one line of its group names until the reader opens it, so the page as it
 *  loads draws none of them at every width, and the state that opens the sidebar
 *  (`issueDetailsOpen`) requires all four at every width. */
export const ISSUE_DETAILS_GROUPS = ["labels", "components", "pull-requests", "links"];

/** Today's issue page with its sidebar open, as a reader opens it (`openIssueDetails`). */
const issueDetailsOpen: LayoutState = {
  act: async (page) => {
    await openIssueDetails(page);
  },
  name: "details-open",
  requiredGroups: ISSUE_DETAILS_GROUPS,
};

/** The sidebar open, and every capped group on the page opened by its "+N", each then showing
 *  every entry by the reader's own choice (`data-layout-open`). */
const issueGroupsExpanded: LayoutState = {
  act: async (page) => {
    await openIssueDetails(page);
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

const STATE_WAIT = { timeout: expectTimeout };

/** Opens the real groups; the runner then waits for chained reads and stable boxes. */
async function sidebarGroupsDrawn(page: Page): Promise<void> {
  await openIssueDetails(page);
  await page.locator("[data-issue-sidebar]").first().waitFor(STATE_WAIT);
}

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
export async function openAnchoredBlock(page: Page, seed: LayoutSeed): Promise<Locator> {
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
async function openAnchoredComment(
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

async function dragDetailsWide(page: Page): Promise<void> {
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
}

const documentResizeStates = [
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
      await dragDetailsWide(page);
      const handle = marginResizeHandle(page);
      const wideLimit = Number(await handle.getAttribute("aria-valuemax", STATE_WAIT));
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

const bodyState: LayoutState = {
  act: async (page) => {
    await page.locator("[data-body-frame]").waitFor(STATE_WAIT);
  },
  name: "body",
};
const bodyStates: Partial<Record<Preset, readonly LayoutState[]>> = {
  conversation: [bodyState, conversationFoot],
  plan: [planChart],
  verification: [verificationRows],
};

const createIssueOpen: LayoutState = {
  act: async (page) => {
    await page.keyboard.press("c");
    await page.getByRole("dialog", { name: "Create issue" }).waitFor(STATE_WAIT);
  },
  name: "create-issue-dialog",
};

// The Inbox's View panel: the shared display menu (`components/DisplayMenu.tsx`), opened from the
// bar's line or from among More's items (`openDisplayMenu`). On the phone layout, below the split
// width, the bar stands under Inbox options, whose sheet holds View's sections themselves and no
// View trigger (`inbox-filter.ts`'s `phoneOptions`), so opening that sheet opens them.
const inboxViewOpen: LayoutState = {
  act: async (page) => {
    await showPhoneOptions(page);
    if (hasReadingPane(page)) await openDisplayMenu(page);
  },
  name: "view-menu",
};

const referencePreview: LayoutState = {
  act: async (page) => {
    const link = page
      .getByRole("list", { name: "Conversation turns" })
      .locator('a:is([data-dispatch-ref^="dispatch://"], [data-dispatch-href^="dispatch://"])')
      .filter({ visible: true })
      .first();
    const card = page.locator(`[role="tooltip"][id="${REF_PREVIEW_CARD_ID}"]`);
    const attemptWait = { timeout: 1_000 };
    // The header can reflow after load and move the link out from under a still pointer.
    // A pointerout before the preview opens cancels its open timer.
    await expect(async () => {
      await page.mouse.move(0, 0);
      await link.hover(attemptWait);
      await expect(card).toBeVisible(attemptWait);
    }).toPass(STATE_WAIT);
  },
  name: "reference-preview",
};

const MACHINE_HOST = "layout-worker.example.com";
const pendingLogin: RecordResponse = {
  approver: "alice",
  decided: null,
  dispatch_scopes: null,
  enrollment: null,
  expires_at: "2099-01-01T00:00:00Z",
  identifiers: [MACHINE_HOST],
  kind: "launcher_credential",
  lifetime_seconds: 900,
  machine_account: null,
  reason: "",
  record_id: "layout-machine-login",
  requested_at: "2026-12-01T00:00:00Z",
  rules_version: "v3",
  service: null,
  session: { enrollment: null, request: null },
  state: "pending",
  thumbprint: null,
};

const codeLookedUp: LayoutState = {
  act: async (page) => {
    await page.getByLabel("Code shown on the machine").fill("WXYZ-4321", STATE_WAIT);
    await page.getByRole("button", { exact: true, name: "Look up" }).click(STATE_WAIT);
    await page.getByText(MACHINE_HOST, { exact: true }).waitFor(STATE_WAIT);
  },
  name: "code-looked-up",
};

// The review corpus already supplies the 50 timed results and recent failures the tables need.
const pipelineTables: LayoutState = {
  act: async (page) => {
    await Promise.all([
      page.locator('[data-section="slowest-jobs"] [data-job]').first().waitFor(STATE_WAIT),
      page.locator('[data-section="failing-jobs"] [data-failing-job]').first().waitFor(STATE_WAIT),
    ]);
  },
  name: "both-tables",
};

const refusingLive = new WeakSet<Page>();
const DROP_LIVE = "layout-drop-live";

async function setUpSettingsSocket(page: Page): Promise<void> {
  // Watch the native socket without replacing replay. Only future handshakes in the
  // reconnecting reading match this route, which takes precedence over the replay route.
  await page.routeWebSocket(
    (url) => refusingLive.has(page) && url.pathname === "/ws/live",
    (socket) => socket.close({ code: 1012, reason: "layout reconnecting state" })
  );
  await page.addInitScript((dropEvent) => {
    let live: WebSocket | undefined;
    window.WebSocket = new Proxy(window.WebSocket, {
      construct(target, args, newTarget) {
        const socket = Reflect.construct(target, args, newTarget) as WebSocket;
        if (new URL(socket.url).pathname === "/ws/live") live = socket;
        return socket;
      },
    });
    window.addEventListener(dropEvent, () => live?.close());
  }, DROP_LIVE);
}

const reconnecting: LayoutState = {
  act: async (page) => {
    refusingLive.add(page);
    await page.evaluate((event) => window.dispatchEvent(new Event(event)), DROP_LIVE);
    await page
      .getByTestId("connection-pill")
      .filter({ hasText: "Reconnecting…" })
      .waitFor(STATE_WAIT);
  },
  after: (page) => {
    refusingLive.delete(page);
  },
  name: "reconnecting",
};

async function setUpUnconfiguredDelivery(page: Page): Promise<void> {
  await page.route("**/api/v1/settings/delivery", (route) => route.fulfill({ json: null }));
  // Delivery opens the form on the live timeline refusal, not on a settings GET.
  await page.routeWebSocket(isLiveSocketUrl, (socket) => {
    socket.onMessage((message) => {
      if (typeof message !== "string") return;
      const sent = JSON.parse(message) as LiveClientFrame;
      const answer =
        sent.type === "subscribe" && sent.view?.kind === "timeline"
          ? {
              code: "DELIVERY_NOT_CONFIGURED",
              message: "Delivery is not configured",
              sub: sent.sub,
              type: "error",
            }
          : answerTo(sent);
      if (answer !== undefined) socket.send(JSON.stringify(answer));
    });
  });
}

/** A short page's floor: four fifths of what its own region drew at its narrowest width on the
 *  stress seed, so a page that drew a heading and nothing else still fails. */
function shortPage(measured: number): NonNullable<LayoutRoute["minElements"]> {
  return {
    count: Math.max(3, Math.floor(measured * 0.8)),
    reason: `a short page: ${measured} elements in its own region at its narrowest, on the stress seed`,
  };
}

/** What a reviewed route adds here: its states, the groups it must mark, its floor and a part of
 *  its column whose width the reader sets. */
const additions: Readonly<
  Record<
    string,
    Pick<LayoutRoute, "minElements" | "readerSetList" | "requiredGroups" | "setup" | "states">
  >
> = {
  "agent-workspace": { minElements: shortPage(7) },
  agents: {
    requiredGroups: ["roles"],
    states: [peekDrawer, allAgentsSelected, groupsExpanded],
  },
  answers: { minElements: shortPage(32) },
  broadcast: { minElements: shortPage(48) },
  broadcasts: { minElements: shortPage(14) },
  "credentials-machine": {
    minElements: shortPage(24),
    setup: async (page) => {
      await page.route("**/api/v1/credential-requests/machine-lookup", (route) =>
        route.fulfill({ json: pendingLogin })
      );
    },
    states: [codeLookedUp],
  },
  // The editor that holds the session-group chips draws only once "Edit groups" opens it, so
  // the group is required of those states and not of the plain page.
  delivery: { states: [sessionGroupsEdited, sessionGroupsOpened] },
  // Each child's links are a capped group of their own, in every state: a state's groups replace
  // the route's.
  "issue-children": {
    requiredGroups: ["child-links"],
    states: ISSUE_STATES.map((state) => ({
      ...state,
      requiredGroups: [...(state.requiredGroups ?? []), "child-links"],
    })),
  },
  "issue-conversation": { states: [...ISSUE_STATES, referencePreview] },
  // Dashboard's tiles draw their lists only once pressed, beside the states of every issue tab.
  "issue-dashboard": { states: [...ISSUE_STATES, dashboardTilesOpen] },
  // Beside an open row the list keeps the width the reader set with the divider, and the reading
  // pane takes the rest (`PaneDivider.tsx`), so the width rule leaves the list out of its window
  // reading and reads the list's own elements in `item-opened` at 3840 px instead: at the 520 px
  // the list opens at, and with the divider dragged to its widest, where the pane stands at its
  // 480 px minimum (`PANE_MIN_WIDTH` of `PaneDivider.tsx`, which that file does not export).
  inbox: {
    readerSetList: {
      divider: '[data-testid="inbox-pane-divider"]',
      list: '[data-testid="inbox-list"]',
      paneWidth: 480,
      row: "[data-inbox-row]",
      state: inboxItemOpened.name,
    },
    states: [inboxItemOpened, inboxBackToList, inboxApprovalOpened, inboxViewOpen],
  },
  machine: { minElements: shortPage(46) },
  machines: { minElements: shortPage(15) },
  "not-found": { minElements: shortPage(4) },
  person: { minElements: shortPage(27) },
  pipeline: { states: [pipelineTables] },
  // The priority page's issues table opens with Labels hidden, so the page as it loads draws no
  // labels list; the reader who ticks Labels under Columns gets one.
  priority: { states: [priorityLabelsShown] },
  "project-document": { minElements: shortPage(49) },
  "project-documents": { minElements: shortPage(40) },
  // The Labels cell of the stress issue's row, which the searched table draws.
  "project-issues": { states: [twoRowsSelected, stressRowSearched] },
  settings: { setup: setUpSettingsSocket, states: [createIssueOpen, reconnecting] },
};

const reviewed: readonly LayoutRoute[] = reviewRoutes
  .filter((route): route is ReviewedRoute => route.kind === "reviewed")
  .map(({ name, path, pattern, ready }) => ({
    name,
    path,
    pattern,
    ready,
    // Today's issue page, whichever tab: its sidebar draws the labels, the components and the
    // pull requests once the reader has it open, which its states require
    // (`ISSUE_DETAILS_GROUPS`).
    ...(name.startsWith("issue-") ? { states: ISSUE_STATES } : {}),
    ...additions[name],
  }));

/** The routes the review table excludes that this layer does not read either, each with why.
 *  Every other excluded route is read below; `e2e/__tests__/layout-routes.test.ts` holds the two
 *  lists to the table. */
export const layoutUnread: Readonly<Record<string, string>> = {
  credentials:
    "It draws InboxPage, the same component as / (the inbox entry of ROUTES, web/src/route-data.ts), which the inbox route reads.",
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

const outlineViews: readonly {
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
function outlineReady(page: Page, drawn: string): readonly Locator[] {
  return [
    page.getByTestId("issue-column"),
    page.locator(drawn),
    // The stress issue's whole title, and its labels: one of them drawn, or - where the page
    // folds every one of them by width under INFRA-1196's R13, as at 360 px - its count of all
    // thirteen. From 761 to 1279 px the labels stand in the sidebar the page folds to one line
    // of its group names (the design's 11.2), so there the line the issue's read drew is what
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
    // still filling: CI run 47478728527 read the labels' box 10 px wide at 761 px while the
    // count came in, before the labels' fit could read the line again.
    page.locator("[data-issue-page]").getByTestId("issue-whose-turn"),
  ];
}

export const layoutRoutes: readonly LayoutRoute[] = [
  ...reviewed,
  ...outlineViews.map(({ name, view, drawn, states }): LayoutRoute => {
    const pairedStates = bodyStates[view] ?? [bodyState];
    return {
      name,
      extraWidths: ISSUE_PAGE_WIDTHS,
      issueView: view,
      newIssuePage: true,
      bodyStates: pairedStates,
      path: (seed) =>
        `/issues/${seed.issue}/${view}${view === "threads" ? `/${seed.issueThread}` : ""}`,
      pattern: "/issues/:key/*",
      // The new issue page: today's page unless the reader chose it, in this browser.
      prepare: async (context) => {
        await withIssuePage(context, "alice");
        if (view === "conversation") {
          // Every load starts from the same saved comment-drawer preference.
          await context.addInitScript(
            (key) => {
              if (window === window.top) window.localStorage.removeItem(key);
            },
            userPreferenceStorageKey("alice", "shell.margin-width")
          );
        }
      },
      ready: (page) => outlineReady(page, drawn),
      states: [
        {
          act: sidebarGroupsDrawn,
          name: "sidebar-groups-open",
          requiredGroups: ISSUE_DETAILS_GROUPS,
        },
        ...(states ?? []),
      ],
    };
  }),
  {
    name: "issue-document-new",
    newIssuePage: true,
    documentComments: true,
    extraWidths: ISSUE_PAGE_WIDTHS,
    bodyStates: [bodyState],
    // This source mounts a document on the new page only for a block row a reader edits
    // (`StagedDocument`, `IssuePresetPanels.tsx`): an address that names a document draws the
    // outline (`slots/stage.tsx`), and the drawer draws its cards only beside a drawn document.
    // So the route loads the Conversation and `open` edits the anchored block, as a reader does,
    // on every load: the equal-B pair compares that drawn document with the drawer closed.
    path: (seed) => `/issues/${seed.issue}/conversation`,
    pattern: "/issues/:key/*",
    prepare: async (context) => {
      await withIssuePage(context, "alice");
      await context.addInitScript(
        (key) => window.localStorage.removeItem(key),
        userPreferenceStorageKey("alice", "shell.margin-width")
      );
    },
    ready: (page) => outlineReady(page, "[data-issue-body]"),
    open: openAnchoredComment,
    states: documentResizeStates,
  },
  {
    minElements: {
      count: 20,
      reason: "The unconfigured page draws the setup form instead of the timeline.",
    },
    name: "delivery-not-set-up",
    path: (seed) => `/delivery?${seed.deliveryQuery}`,
    pattern: "/delivery",
    ready: (page) => [
      page.getByRole("heading", { name: "Set up the delivery timeline" }),
      page.getByRole("button", { name: "Save delivery settings" }),
    ],
    setup: setUpUnconfiguredDelivery,
  },
  {
    minElements: {
      count: 0,
      reason: "The signed-out card has no shell main-content or page column.",
    },
    name: "sign-in",
    noColumn: { reason: "The signed-out card is rendered outside the shell's page column." },
    path: () => "/",
    pattern: "/",
    ready: (page) => [page.getByRole("link", { exact: true, name: "Sign in with Google" })],
    setup: async (page) => {
      await page.route("**/auth/whoami", (route) =>
        route.fulfill({ json: { code: "UNAUTHENTICATED", error: "sign in required" }, status: 401 })
      );
    },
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
  },
];

/** A case, rather than a route, is the unit of execution, recording and accounting. */
export interface LayoutCase {
  readonly route: LayoutRoute;
  readonly mode: "all" | "unmodified" | "pairs";
  readonly scrollbar: "default" | "classic";
  readonly title: string;
}

export const layoutCases: readonly LayoutCase[] = layoutRoutes.flatMap((route): LayoutCase[] => {
  const classic = route.name === "issue-conversation-new" || route.documentComments === true;
  const standard: LayoutCase = {
    route,
    mode: classic ? "unmodified" : "all",
    scrollbar: classic ? "classic" : "default",
    title: `${route.name} breaks no layout rule from 360 to 3840 px @pr`,
  };
  return classic
    ? [
        standard,
        {
          route,
          mode: "pairs",
          scrollbar: "default",
          title: `${route.name} matches equal-B layout @pr`,
        },
      ]
    : [standard];
});
