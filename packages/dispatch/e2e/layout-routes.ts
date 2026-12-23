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

export interface LayoutSeed extends ReviewSeed {
  readonly agentSession: string;
  readonly agentArtifactSlug: string;
  readonly doneAnswered: string;
  readonly inboxApproval: string;
  readonly seededAt: string;
}

export const AGENT_PICTURE = "layout-stress-screenshot-of-the-issue-header-at-1280.png";
export const AGENT_REPLY_OPENING = "The audit is read.";
export const ARCHITECTURE_REPO = "acme/layout-architecture";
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
  "mw".repeat(20),
];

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
    const opened = await control.getAttribute("aria-controls");
    await clickWithRendererDiagnosis("the capped group's +N", control);
    await scope
      .locator(`[id=${JSON.stringify(opened ?? "")}][data-layout-open]`)
      .waitFor({ state: "attached" });
  }
}

export interface LayoutState {
  readonly name: string;
  readonly act: (page: Page, seed: LayoutSeed) => Promise<void>;
  readonly after?: string;
  readonly requiredGroups?: readonly string[];
}

export interface LayoutRoute {
  readonly name: string;
  readonly pattern: WalkRoutePath;
  readonly path: (seed: LayoutSeed) => string;
  readonly ready: (page: Page) => readonly Locator[];
  readonly prepare?: (context: BrowserContext) => Promise<void>;
  readonly states?: readonly LayoutState[];
  readonly requiredGroups?: readonly string[];
  readonly minElements?: { readonly count: number; readonly reason: string };
  readonly reuseWide?: true;
  readonly fillsWidth?: true;
}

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

const boardLabelsOpened: LayoutState = {
  act: async (page) => {
    await openCappedGroups(page, { atLeast: 1, group: "labels" });
  },
  name: "labels-opened",
  requiredGroups: ["labels"],
};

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

const sessionGroupsOpened: LayoutState = {
  act: async (page) => {
    await openCappedGroups(page.getByRole("dialog", { name: "Session groups" }), {
      atLeast: 1,
      group: "group-sessions",
    });
  },
  after: sessionGroupsEdited.name,
  name: "session-groups-opened",
  requiredGroups: ["group-sessions"],
};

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

const allAgentsSelected: LayoutState = {
  act: async (page) => {
    await page.getByRole("checkbox", { name: "Select all matching agents" }).check();
    await page.getByRole("region", { exact: true, name: "Broadcast" }).waitFor();
  },
  name: "all-agents-selected",
  requiredGroups: ["chosen-agents"],
};

async function openInboxRow(page: Page, id: string): Promise<void> {
  await page.locator(`[data-inbox-row="${id}"]`).first().locator("time").first().click();
  await (hasReadingPane(page)
    ? page.locator(`[data-inbox-row="${id}"][data-inbox-selected="true"]`)
    : page.locator(`[data-inbox-reading-row="${id}"]`)
  ).waitFor();
}

const inboxItemOpened: LayoutState = {
  act: async (page) => {
    // The list has settled before a state acts, and a row carries its id from its first frame.
    const id = await page.locator("[data-inbox-row]").first().getAttribute("data-inbox-row");
    if (id === null) throw new Error("the Inbox's first row carries no data-inbox-row id");
    await openInboxRow(page, id);
  },
  name: "item-opened",
};

const inboxApprovalOpened: LayoutState = {
  act: async (page, seed) => {
    await openInboxRow(page, seed.inboxApproval);
    await inboxApprovalDrawn(page).first().waitFor();
  },
  name: "approval-opened",
};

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

const inboxBackToList: LayoutState = {
  act: async (page) => {
    if (hasReadingPane(page)) return;
    await page
      .getByTestId("inbox-reading-view")
      .getByRole("button", { exact: true, name: "Back to the Inbox list" })
      .click();
    await page.getByTestId("inbox-reading-view").waitFor({ state: "detached" });
    await page.getByTestId("inbox-list").waitFor();
  },
  after: inboxItemOpened.name,
  name: "back-to-list",
};

const ISSUE_HEADER_GROUPS = ["labels"];
const ISSUE_DETAILS_GROUPS = [...ISSUE_HEADER_GROUPS, "components", "pull-requests", "links"];

async function openIssueHeaderDetails(page: Page): Promise<void> {
  await openIssueDetails(page);
  const prefix = userPreferenceStorageKey("", "issue.details");
  await page.evaluate((keyPrefix) => {
    for (const key of Object.keys(window.localStorage)) {
      if (key.startsWith(keyPrefix)) window.localStorage.removeItem(key);
    }
  }, prefix);
}

const issueDetailsOpen: LayoutState = {
  act: openIssueHeaderDetails,
  name: "details-open",
  requiredGroups: ISSUE_DETAILS_GROUPS,
};

const issueGroupsExpanded: LayoutState = {
  act: async (page) => {
    await openCappedGroups(page, { atLeast: 1 });
  },
  after: issueDetailsOpen.name,
  name: "groups-expanded",
  requiredGroups: ISSUE_DETAILS_GROUPS,
};

const ISSUE_STATES = [issueDetailsOpen, issueGroupsExpanded];

const DASHBOARD_TILES = [
  "Statements met",
  "Checks passed",
  "Children done",
  "Questions waiting on others",
];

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

function shortPage(measured: number): NonNullable<LayoutRoute["minElements"]> {
  return {
    count: Math.max(3, Math.floor(measured * 0.8)),
    reason: `a short page: ${measured} elements in its own region at its narrowest, on the stress seed`,
  };
}

const additions: Readonly<
  Record<
    string,
    Pick<LayoutRoute, "fillsWidth" | "minElements" | "requiredGroups" | "reuseWide" | "states">
  >
> = {
  "agent-workspace": { minElements: shortPage(7) },
  agents: {
    requiredGroups: ["roles"],
    states: [peekDrawer, allAgentsSelected, groupsExpanded],
  },
  broadcast: { minElements: shortPage(48), reuseWide: true },
  broadcasts: { minElements: shortPage(14), reuseWide: true },
  "credentials-machine": { fillsWidth: true, minElements: shortPage(24), reuseWide: true },
  delivery: {
    fillsWidth: true,
    minElements: shortPage(86),
    states: [sessionGroupsEdited, sessionGroupsOpened],
  },
  done: { minElements: shortPage(111), states: [doneAnsweredOpened] },
  "issue-children": {
    requiredGroups: [...ISSUE_HEADER_GROUPS, "child-links"],
    states: ISSUE_STATES.map((state) => ({
      ...state,
      requiredGroups: [...(state.requiredGroups ?? []), "child-links"],
    })),
  },
  "issue-dashboard": { states: [...ISSUE_STATES, dashboardTilesOpen] },
  inbox: { states: [inboxItemOpened, inboxBackToList, inboxApprovalOpened] },
  machine: { minElements: shortPage(46), reuseWide: true },
  machines: { minElements: shortPage(15), reuseWide: true },
  "not-found": { minElements: shortPage(4), reuseWide: true },
  person: { minElements: shortPage(27), reuseWide: true },
  priority: { states: [priorityLabelsShown] },
  "project-document": { minElements: shortPage(49), reuseWide: true },
  "project-documents": { minElements: shortPage(40), reuseWide: true },
  "project-issues": { states: [twoRowsSelected, stressRowSearched] },
  settings: { fillsWidth: true, reuseWide: true },
};

const reviewed: readonly LayoutRoute[] = reviewRoutes
  .filter((route): route is ReviewedRoute => route.kind === "reviewed")
  .map(({ name, path, pattern, ready }) => ({
    name,
    path,
    pattern,
    ready,
    ...(name.startsWith("issue-")
      ? { requiredGroups: ISSUE_HEADER_GROUPS, states: ISSUE_STATES }
      : {}),
    ...additions[name],
  }));

export const layoutUnread: Readonly<Record<string, string>> = {
  "answers-redirect":
    "It sends its reader on to Done (`/?show=done`, ROUTES, web/src/route-data.ts), which the done route reads.",
  credentials:
    "It draws InboxPage, the same component as / (the inbox entry of ROUTES, web/src/route-data.ts), which the inbox route reads.",
  "project-delivery":
    "Its numbers come from the telemetry store, which a layout browser's stack runs without, so the tab would read the words telemetry not configured alone; the tab's unit tests draw its tables.",
  "project-pipeline":
    "Its numbers come from the telemetry store, which a layout browser's stack runs without, so the tab would read the words telemetry not configured alone; the tab's unit tests draw its tables.",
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
    path: (seed) => `/issues/${seed.issue}/spec`,
    pattern: "/issues/:key/*",
    prepare: (context) => withIssuePage(context, "alice"),
    ready: (page) => [
      page.getByTestId("issue-column"),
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
  },
  {
    name: "project-board",
    path: (seed) => `/projects/${seed.project}/issues`,
    pattern: "/projects/:key/issues",
    prepare: async (context) => {
      await context.addInitScript(() => {
        try {
          window.localStorage.setItem("dispatch.project.issue-view:alice", "board");
        } catch {}
      });
    },
    ready: (page) => [page.locator("[data-board-card]").first()],
    requiredGroups: ["labels"],
    states: [boardLabelsOpened],
  },
  {
    name: "project",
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
    path: (seed) => `/agents/${seed.agentSession}/artifacts/${seed.agentArtifactSlug}`,
    pattern: "/agents/:sessionId/artifacts/:slug",
    ready: (page) => [
      page.getByRole("heading", { name: AGENT_PICTURE }),
      page.getByRole("img", { name: `${AGENT_PICTURE} version 1` }),
    ],
    reuseWide: true,
  },
];
