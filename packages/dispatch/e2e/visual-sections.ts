/** The section inventory for the visual review (`e2e/visual.e2e.ts`): every shot route's sections
 *  in top-to-bottom order with the feature that owns each baseline, the parts the review seed does
 *  not draw (`unshotParts`), the two kept full-page shell layouts (`fullPageLayouts`), the shell
 *  and layout-frame exclusions (`shellParts`, `frameParts`), and the path and reporting helpers
 *  shared by the browser rows and `e2e/__tests__/visual-sections.test.ts`.
 *
 *  Each section gets its own `locator.toHaveScreenshot` baseline beside its owning feature at
 *  `web/src/features/<owner>/__screenshots__/<project>/<route>-<id>-<scheme>.png`, so edits to two
 *  different sections of one page never rewrite the same PNG.
 *
 *  Like `e2e/review-routes.ts`, this module runs inside the visual container where no `psql`
 *  binary exists, so it imports only `@playwright/test` types, `node:fs`/`node:path` for
 *  `recordShots`, and `./review-routes`. */
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname } from "node:path";
import type { Locator, Page, TestInfo } from "@playwright/test";

import { phoneShotRoutes } from "./review-routes";

/** The Playwright projects that shoot the visual review: the desktop rows, then the phone rows. */
export const VISUAL_PROJECTS = ["visual", "visual-phone"] as const;
export type VisualProject = (typeof VISUAL_PROJECTS)[number];
/** The colour schemes a row draws, in the order it shoots them. */
export const ALL_SCHEMES = ["light", "dark"] as const;
export type VisualScheme = (typeof ALL_SCHEMES)[number];
/** The id and owning feature a full-page layout shot is recorded and stored under. */
export const LAYOUT_ID = "layout";
export const LAYOUT_OWNER = "shell";

export interface ShotSection {
  /** Kebab-case section id, unique within its route. */
  readonly id: string;
  /** Feature directory name under `web/src/features/`. */
  readonly owner: string;
  readonly locate: (page: Page) => Locator;
  /** Projects that shoot this section; omitted defaults to every project that shoots its route. */
  readonly projects?: readonly VisualProject[];
  /** Colour schemes that draw this section; omitted defaults to both `"light"` and `"dark"`. */
  readonly schemes?: readonly VisualScheme[];
  /** Why this section holds two or more parts as one (C3 granularity rule). */
  readonly whole?: string;
}

export interface UnshotPart {
  readonly id: string;
  /** Feature directory name under `web/src/features/`. */
  readonly owner: string;
  readonly reason: string;
  readonly locate: (page: Page) => Locator;
}

export interface FullPageLayout {
  readonly route: string;
  readonly project: VisualProject;
  readonly shows: string;
}

export interface ExpectedShot {
  readonly kind: "section" | "layout";
  readonly project: VisualProject;
  readonly route: string;
  readonly id: string;
  readonly owner: string;
  readonly scheme: VisualScheme;
  /** Path segments passed to Playwright's `toHaveScreenshot`, relative to `web/src/features/`. */
  readonly path: readonly string[];
}

export interface RecordedShot {
  readonly kind: "section" | "layout";
  readonly id: string;
  readonly owner: string;
  readonly scheme: VisualScheme;
  /** Joined relative baseline path. */
  readonly path: string;
}

export interface VisualShotsRecord {
  readonly project: string;
  readonly route: string;
  readonly coverage: readonly string[];
  readonly shots: readonly RecordedShot[];
}

const phoneShotRouteNames: ReadonlySet<string> = new Set(
  phoneShotRoutes.map((route) => route.name)
);

function region(page: Page, name: string): Locator {
  return page.getByRole("region", { exact: true, name });
}

function header(page: Page, title: string): Locator {
  return page
    .getByRole("main")
    .locator("header")
    .filter({ has: page.getByRole("heading", { exact: true, level: 1, name: title }) });
}

function testId(page: Page, id: string): Locator {
  return page.getByTestId(id);
}

function parent(locator: Locator): Locator {
  return locator.locator("xpath=..");
}

function issueHeaderSection(): ShotSection {
  return {
    id: "issue-header",
    locate: (page) => testId(page, "issue-header"),
    owner: "issue",
  };
}

function issueTabsSection(): ShotSection {
  return {
    id: "tabs",
    locate: (page) => testId(page, "issue-tabs"),
    owner: "issue",
  };
}

function reviewMargin(page: Page): Locator {
  return page.getByRole("complementary", { exact: true, name: "Review margin" });
}

const MARGIN_ASK_WHOLE_REASON =
  "AskCard (web/src/features/inbox/AskCard.tsx:368) draws both its answer <form> and its " +
  'Recipients <section aria-label="Recipients"> (plus the HIGH urgency notch on high-urgency ' +
  "asks) inside one <article data-ask-card> card; neither part stands or changes apart from it.";

/** Desktop review-margin panels inside `aside[aria-label="Review margin"]` (`MarginSheet.tsx:297-309`).
 *  The sticky aside (`xl:sticky xl:h-dvh xl:w-full xl:overflow-y-auto`) sits inside the fixed-width
 *  `desktop-margin-shell` (`shrink-0`), so none of these panels follows the main column's height or
 *  takes width from it; the `<aside>` itself is frame, and `<hr aria-label="Resize margin">` is
 *  excluded by `frameParts`. Routes with Decisions (`issue-spec`) split `margin-needs-you`,
 *  `margin-ask` and `margin-decisions` inside `Margin review items`; routes without Decisions keep
 *  `Margin review items` (heading + single AskCard) as `margin-ask`. */
function desktopMarginSections(options?: {
  readonly hasDecisions?: boolean;
  readonly projects?: readonly VisualProject[];
}): readonly ShotSection[] {
  const projectField = options?.projects === undefined ? {} : { projects: options.projects };
  const tabs: ShotSection = {
    id: "margin-tabs",
    locate: (page) => parent(reviewMargin(page).getByRole("tablist")),
    owner: "margin",
    ...projectField,
  };
  if (options?.hasDecisions === true) {
    return [
      tabs,
      {
        id: "margin-needs-you",
        locate: (page) =>
          reviewMargin(page).getByRole("heading", { exact: true, level: 2, name: "Needs you" }),
        owner: "margin",
        ...projectField,
      },
      {
        id: "margin-ask",
        locate: (page) => reviewMargin(page).locator('[data-margin-section="needs-you"]'),
        owner: "margin",
        whole: MARGIN_ASK_WHOLE_REASON,
        ...projectField,
      },
      {
        id: "margin-decisions",
        locate: (page) =>
          reviewMargin(page).getByRole("region", { exact: true, name: "Decisions" }),
        owner: "margin",
        ...projectField,
      },
    ];
  }
  return [
    tabs,
    {
      id: "margin-ask",
      locate: (page) =>
        reviewMargin(page).getByRole("region", { exact: true, name: "Margin review items" }),
      owner: "margin",
      whole: MARGIN_ASK_WHOLE_REASON,
      ...projectField,
    },
  ];
}

const PRIORITIES_WHOLE_REASON =
  "The header and table share the viewport height above the pager, at least 400 px " +
  "(web/src/components/table-layout.ts:400-432, boxHeightNow), so the header's height sets the table's.";

function prioritiesPageSection(): readonly ShotSection[] {
  return [
    {
      id: "page",
      // Route-owned root `<section>` of PrioritiesPage (PrioritiesPage.tsx:280), not `<main>` itself.
      locate: (page) =>
        page
          .getByRole("main")
          .locator(":scope > section")
          .filter({ has: page.getByRole("heading", { level: 1, name: "Priorities" }) }),
      owner: "priorities",
      whole: PRIORITIES_WHOLE_REASON,
    },
  ];
}

/** Every shot route's sections, keyed by the entry's `name` in `e2e/review-routes.ts`, in each
 *  page's top-to-bottom order. */
export const shotSections: Readonly<Record<string, readonly ShotSection[]>> = {
  settings: [
    {
      id: "header",
      locate: (page) => header(page, "Settings"),
      owner: "settings",
    },
    {
      id: "projects-heading",
      locate: (page) => region(page, "Projects").locator(":scope > h2"),
      owner: "settings",
    },
    {
      id: "projects-intro",
      locate: (page) => region(page, "Projects").locator(":scope > p").first(),
      owner: "settings",
    },
    {
      id: "projects",
      locate: (page) => region(page, "Projects").locator(':scope > [data-control="table-shell"]'),
      owner: "settings",
    },
    {
      id: "projects-note",
      locate: (page) => region(page, "Projects").locator(":scope > p").nth(1),
      owner: "settings",
    },
    {
      id: "projects-new",
      locate: (page) => region(page, "Projects").locator(":scope > form"),
      owner: "settings",
    },
    {
      id: "agent-tokens-heading",
      locate: (page) => region(page, "Agent tokens").locator(":scope > h2"),
      owner: "settings",
    },
    {
      id: "agent-tokens-intro",
      locate: (page) => region(page, "Agent tokens").locator(":scope > p"),
      owner: "settings",
    },
    {
      id: "agent-tokens",
      locate: (page) =>
        region(page, "Agent tokens").locator(':scope > [data-control="table-shell"]'),
      owner: "settings",
    },
    {
      id: "agent-tokens-new",
      locate: (page) => region(page, "Agent tokens").locator(":scope > form"),
      owner: "settings",
    },
    {
      id: "live-grants",
      locate: (page) => region(page, "Live grants"),
      owner: "credentials",
    },
    {
      id: "sign-ins",
      locate: (page) => region(page, "Sign-ins"),
      owner: "credentials",
    },
    {
      id: "architecture-sources-heading",
      locate: (page) => region(page, "Architecture sources").locator(":scope > h2"),
      owner: "settings",
    },
    {
      id: "architecture-sources-intro",
      locate: (page) => region(page, "Architecture sources").locator(":scope > p"),
      owner: "settings",
    },
    {
      id: "architecture-sources",
      locate: (page) =>
        region(page, "Architecture sources").locator(':scope > [data-control="table-shell"]'),
      owner: "settings",
    },
    {
      id: "architecture-sources-new",
      locate: (page) => region(page, "Architecture sources").locator(":scope > form"),
      owner: "settings",
    },
    {
      id: "delivery-timeline",
      locate: (page) => region(page, "Delivery timeline"),
      owner: "delivery",
    },
    {
      id: "preview",
      locate: (page) => region(page, "Preview"),
      owner: "issue-page",
    },
    {
      id: "legion-heading",
      locate: (page) => region(page, "Legion").locator(":scope > h2"),
      owner: "settings",
    },
    {
      id: "legion-intro",
      locate: (page) => region(page, "Legion").locator(":scope > p"),
      owner: "settings",
    },
    {
      id: "legion",
      locate: (page) => region(page, "Legion").locator(':scope > [data-control="table-shell"]'),
      owner: "settings",
    },
    {
      id: "legion-new",
      locate: (page) => region(page, "Legion").locator(":scope > form"),
      owner: "settings",
    },
  ],
  inbox: [
    {
      id: "page",
      // Route-owned root `<section>` of InboxPage (app.tsx:315), not `<main>` itself.
      locate: (page) =>
        page
          .getByRole("main")
          .locator(":scope > section")
          .filter({ has: page.getByRole("heading", { level: 1, name: "Inbox" }) }),
      owner: "inbox",
      projects: ["visual"],
      whole:
        "The heading row, controls, list and reading pane share the viewport height left under " +
        "the controls (web/src/app.tsx:309-315; web/src/features/inbox/Inbox.tsx:3198-3227, " +
        "3458-3468), so no part of them has a box of its own size.",
    },
    {
      id: "phone-bar",
      locate: (page) => page.locator("[data-inbox-phone-bar]"),
      owner: "inbox",
      projects: ["visual-phone"],
    },
    {
      id: "list",
      locate: (page) => testId(page, "inbox-list"),
      owner: "inbox",
      projects: ["visual-phone"],
    },
  ],
  answers: [
    {
      id: "header",
      locate: (page) => region(page, "Answered by you").locator(":scope > header"),
      owner: "answers",
    },
    {
      id: "list",
      locate: (page) => region(page, "Answered by you").locator(":scope > ul"),
      owner: "answers",
    },
  ],
  agents: [
    {
      id: "header",
      locate: (page) => region(page, "Agents").locator(":scope > header"),
      owner: "agents",
    },
    {
      id: "filters",
      locate: (page) => region(page, "Agents").locator(':scope > [data-control="control-row"]'),
      owner: "agents",
    },
    {
      id: "selection",
      // SelectionHeader renders an unnamed div directly wrapping the select-all checkbox (AgentsPage.tsx:1219).
      locate: (page) =>
        parent(page.getByRole("checkbox", { exact: true, name: "Select all matching agents" })),
      owner: "agents",
    },
    {
      id: "list",
      locate: (page) => page.locator("[data-agents-list]"),
      owner: "agents",
      whole:
        "WindowedList (web/src/features/agents/AgentsPage.tsx:1679-1704) draws one <article> " +
        "per agent session inside [data-agents-list]; each article is a record drawn by the " +
        "list and no record changes apart from it.",
    },
  ],
  broadcasts: [
    {
      id: "header",
      locate: (page) => region(page, "Broadcasts").locator(":scope > header"),
      owner: "agents",
    },
    {
      id: "list",
      locate: (page) => region(page, "Broadcasts").locator(":scope > ul"),
      owner: "agents",
    },
  ],
  broadcast: [
    {
      id: "header",
      locate: (page) => region(page, "Broadcast").locator(":scope > header"),
      owner: "agents",
    },
    {
      id: "recipients",
      // The direct child div of BroadcastPage holding the recipient `<article>` rows (BroadcastPage.tsx:255).
      locate: (page) =>
        region(page, "Broadcast")
          .locator(":scope > div")
          .filter({ has: page.getByRole("article") }),
      owner: "agents",
      whole:
        "BroadcastPage (web/src/features/agents/BroadcastPage.tsx:253-262) draws one <article> " +
        "(BroadcastRecipientRow) per recipient inside this container; each article is a record " +
        "drawn by the recipient list and no record changes apart from it.",
    },
  ],
  "issue-dashboard": [
    issueHeaderSection(),
    issueTabsSection(),
    {
      id: "waiting",
      locate: (page) => region(page, "Waiting on you"),
      owner: "dashboard",
    },
    {
      id: "progress",
      locate: (page) => region(page, "Progress"),
      owner: "dashboard",
    },
    ...desktopMarginSections(),
  ],
  "issue-spec": [
    issueHeaderSection(),
    issueTabsSection(),
    {
      id: "decisions",
      locate: (page) =>
        region(page, "Document editor").getByRole("navigation", {
          exact: true,
          name: "Open decisions",
        }),
      owner: "doc",
    },
    {
      id: "document",
      locate: (page) =>
        region(page, "Document editor").getByRole("article", { exact: true, name: "Document" }),
      owner: "doc",
      whole:
        'The document editor (ProofDocument) draws inline ask typed blocks (<section data-proof-block-type="ask">) ' +
        "with their embedded AskCard footer (answer <form> and Recipients <section>) inside its " +
        "ProseMirror body; those parts are drawn only by the document editor as the document's " +
        "own content.",
    },
    {
      id: "requirements",
      locate: (page) => region(page, "Requirements empty state"),
      owner: "issue",
    },
    ...desktopMarginSections({ hasDecisions: true, projects: ["visual"] }),
    {
      id: "review-panel",
      locate: (page) => page.getByRole("complementary", { exact: true, name: "Review panel" }),
      owner: "margin",
      projects: ["visual-phone"],
    },
  ],
  "issue-children": [
    issueHeaderSection(),
    issueTabsSection(),
    {
      id: "map",
      locate: (page) =>
        page.getByRole("tabpanel", { exact: true, name: "Children" }).getByRole("region", {
          exact: true,
          name: "Map",
        }),
      owner: "issue-map",
    },
    {
      id: "children",
      locate: (page) =>
        page.getByRole("tabpanel", { exact: true, name: "Children" }).locator(":scope > ul"),
      owner: "issue",
    },
    ...desktopMarginSections(),
  ],
  "issue-artifacts": [
    issueHeaderSection(),
    issueTabsSection(),
    {
      id: "controls",
      // Scoped by panel id because the Artifacts tab label carries its count ("Artifacts N", issue-tab-list.ts:21).
      locate: (page) => page.locator('#issue-artifacts-panel [data-control="control-row"]'),
      owner: "artifacts",
    },
    {
      id: "list",
      // Filtered to artifact rows so any collapsible References list inside the same panel is excluded (ArtifactsTab.tsx:591).
      locate: (page) =>
        page
          .locator("#issue-artifacts-panel ul")
          .filter({ has: page.locator('[data-testid^="artifact-"]') }),
      owner: "artifacts",
    },
    ...desktopMarginSections(),
  ],
  "issue-activity": [
    issueHeaderSection(),
    issueTabsSection(),
    {
      id: "activity",
      locate: (page) => page.getByRole("list", { exact: true, name: "Issue activity" }),
      owner: "activity",
    },
    ...desktopMarginSections(),
  ],
  "issue-plan": [
    issueHeaderSection(),
    issueTabsSection(),
    {
      id: "approval",
      locate: (page) => testId(page, "plan-approval"),
      owner: "plan",
    },
    {
      id: "document",
      locate: (page) => region(page, "Document editor"),
      owner: "doc",
      whole:
        'The document editor (ProofDocument) draws the document\'s typed plan_task <section data-proof-block-type="plan_task"> ' +
        "blocks inside its ProseMirror body; each block is content drawn only by the document " +
        "editor and none changes apart from it.",
    },
    {
      id: "tasks",
      locate: (page) => page.getByRole("list", { exact: true, name: "Plan tasks" }),
      owner: "plan",
    },
    ...desktopMarginSections(),
  ],
  "issue-verification": [
    issueHeaderSection(),
    issueTabsSection(),
    {
      id: "document",
      locate: (page) => region(page, "Document editor"),
      owner: "doc",
      whole:
        'The document editor (ProofDocument) draws the document\'s typed check <section data-proof-block-type="check"> ' +
        "blocks inside its ProseMirror body; each block is content drawn only by the document " +
        "editor and none changes apart from it.",
    },
    {
      id: "checks",
      locate: (page) => page.getByRole("list", { exact: true, name: "Checks" }),
      owner: "verification",
    },
    ...desktopMarginSections(),
  ],
  "issue-artifact": [
    issueHeaderSection(),
    issueTabsSection(),
    {
      id: "artifact-header",
      locate: (page) => testId(page, "artifact-header"),
      owner: "artifacts",
    },
    {
      id: "document",
      locate: (page) => region(page, "Document editor"),
      owner: "doc",
      whole:
        'The document editor (ProofDocument) draws the document\'s typed requirement <section data-proof-block-type="requirement"> ' +
        "blocks inside its ProseMirror body; each block is content drawn only by the document " +
        "editor and none changes apart from it.",
    },
    {
      id: "versions",
      locate: (page) => page.getByRole("region", { name: /^Versions for / }),
      owner: "artifacts",
    },
    {
      id: "referenced-by",
      locate: (page) => region(page, "Referenced by"),
      owner: "refs",
    },
    ...desktopMarginSections(),
  ],
  priorities: prioritiesPageSection(),
  "priorities-in-flight": prioritiesPageSection(),
  "priorities-backlog": prioritiesPageSection(),
  priority: [
    {
      id: "main",
      // The left column (`div.min-w-0.flex-1`, PriorityPage.tsx:187) holding the back link, header, description and work table.
      locate: (page) => parent(testId(page, "priority-header")),
      owner: "priorities",
      projects: ["visual"],
      whole:
        "The back link, header, description and work region share the column whose work table " +
        "takes the room left under them (web/src/components/table-layout.ts:400-432, boxHeightNow).",
    },
    {
      id: "back-link",
      locate: (page) => page.getByRole("link", { exact: true, name: "‹ Priorities" }),
      owner: "priorities",
      projects: ["visual-phone"],
    },
    {
      id: "header",
      locate: (page) => testId(page, "priority-header"),
      owner: "priorities",
      projects: ["visual-phone"],
    },
    {
      id: "description",
      locate: (page) => region(page, "Description"),
      owner: "priorities",
      projects: ["visual-phone"],
    },
    {
      id: "open-in",
      locate: (page) => region(page, "Work advancing this priority").locator(":scope > p"),
      owner: "priorities",
      projects: ["visual-phone"],
    },
    {
      id: "work-summary",
      locate: (page) =>
        parent(
          region(page, "Priority issues").getByRole("group", {
            exact: true,
            name: "Issues by status",
          })
        ),
      owner: "project",
      projects: ["visual-phone"],
      whole:
        'IssuesTable\'s status summary card draws the segmented status bar (<fieldset aria-label="Issues by status">) ' +
        "together with its matching legend (<ul>) when statusLegend is set " +
        "(web/src/features/priorities/PriorityPage.tsx:60); the legend is drawn only for that bar " +
        "and neither changes apart from the summary card.",
    },
    {
      id: "work-filters",
      locate: (page) => region(page, "Priority issues").locator('[data-control="control-row"]'),
      owner: "project",
      projects: ["visual-phone"],
    },
    {
      id: "work-table",
      locate: (page) => testId(page, "issues-table-scroll"),
      owner: "project",
      projects: ["visual-phone"],
    },
    {
      id: "work-pager",
      locate: (page) => testId(page, "issues-table-pager"),
      owner: "project",
      projects: ["visual-phone"],
    },
    {
      id: "margin",
      // The `<ol>` inside fixed-width `aside[aria-label="Margin"]` (`lg:w-70 shrink-0`, PriorityMargin.tsx:121-127),
      // so the aside is frame and the list's height never stretches to `main` on desktop.
      locate: (page) =>
        page.getByRole("complementary", { exact: true, name: "Margin" }).locator(":scope > ol"),
      owner: "priorities",
    },
  ],
  "project-documents": [
    {
      id: "header",
      locate: (page) =>
        page
          .getByRole("main")
          .locator("header")
          .filter({ has: page.getByRole("tablist", { exact: true, name: "Project" }) }),
      owner: "project",
    },
    {
      id: "create",
      // The direct child div rendered by CreateDocument/TitleForm (TitleForm.tsx:77-80).
      locate: (page) => region(page, "Project documents").locator(":scope > div"),
      owner: "artifacts",
    },
    {
      id: "upload",
      locate: (page) => region(page, "Project documents").locator(":scope > section"),
      owner: "project",
    },
    {
      id: "list",
      locate: (page) => region(page, "Project documents").locator(":scope > ul"),
      owner: "project",
    },
  ],
  "project-document": [
    {
      id: "artifact-header",
      locate: (page) => testId(page, "artifact-header"),
      owner: "artifacts",
    },
    {
      id: "document",
      locate: (page) => region(page, "Document editor"),
      owner: "doc",
    },
    {
      id: "referenced-by",
      locate: (page) => region(page, "Referenced by"),
      owner: "refs",
    },
    ...desktopMarginSections(),
  ],
  delivery: [
    {
      id: "header",
      locate: (page) => header(page, "Delivery timeline"),
      owner: "delivery",
    },
    {
      id: "freshness",
      locate: (page) => region(page, "Source freshness"),
      owner: "delivery",
    },
    {
      id: "kpis",
      locate: (page) => page.getByRole("group", { exact: true, name: "KPI targets" }),
      owner: "delivery",
    },
    {
      id: "strip",
      // Headline figures inside the `py-2` row (MeasuresPanel.tsx:370), 8 px clear of `kpis`'s bottom border.
      locate: (page) => testId(page, "measures-strip"),
      owner: "delivery",
    },
    {
      id: "definitions",
      // Wrapper (`ml-auto shrink-0`, MeasuresPanel.tsx:379) around the "Definitions & alternatives" toggle;
      // the outer flex row (`MeasuresPanel.tsx:369`, no border or background) is frame.
      locate: (page) =>
        parent(page.getByRole("button", { exact: true, name: "Definitions & alternatives" })),
      owner: "delivery",
    },
    {
      id: "view",
      // Row of DeliveryPage.tsx:891 holding the View mode toggle, color picker, swimlanes switch and count.
      locate: (page) => parent(page.getByRole("group", { exact: true, name: "View" })),
      owner: "delivery",
    },
    {
      id: "filters",
      locate: (page) => page.getByRole("main").locator('[data-control="control-row"]'),
      owner: "delivery",
    },
    {
      id: "timeline",
      // Grandparent of `delivery-chart` (Timeline.tsx:519) holding the lane headers and chart canvas.
      locate: (page) => testId(page, "delivery-chart").locator("xpath=../.."),
      owner: "delivery",
    },
  ],
  pipeline: [
    {
      id: "header",
      locate: (page) => header(page, "Pipeline"),
      owner: "delivery",
    },
    {
      id: "freshness",
      locate: (page) => region(page, "Source freshness"),
      owner: "delivery",
    },
    {
      id: "note",
      locate: (page) => page.getByText(/^Last 7 days, /),
      owner: "delivery",
    },
    {
      id: "stages",
      locate: (page) => page.locator('[data-section="stage-cards"]'),
      owner: "delivery",
    },
    {
      id: "slowest-jobs",
      locate: (page) => region(page, "PR CI slowest jobs"),
      owner: "delivery",
    },
    {
      id: "failing-jobs",
      locate: (page) => region(page, "PR CI failing jobs"),
      owner: "delivery",
    },
  ],
  person: [
    {
      id: "header",
      locate: (page) => region(page, "Person").locator(":scope > header"),
      owner: "people",
    },
    {
      id: "nodes",
      locate: (page) => page.getByRole("list", { exact: true, name: "Person nodes" }),
      owner: "people",
    },
  ],
  "not-found": [],
};

/** Parts that the review seed does not draw: C1 asserts each locator matches 0 elements, so a seed
 *  change that starts drawing one fails the row by name instead of slipping into another section. */
export const unshotParts: Readonly<Record<string, readonly UnshotPart[]>> = {
  inbox: [
    {
      id: "credential-requests",
      // Matches both the populated region and the failed-read paragraph (CredentialRequestsSection.tsx:197-205).
      locate: (page) =>
        region(page, "Credential requests").or(
          page.getByText("Couldn't load credential requests.")
        ),
      owner: "credentials",
      reason: "not drawn by the review seed",
    },
  ],
  "issue-dashboard": [
    {
      id: "phase",
      locate: (page) => region(page, "Phase"),
      owner: "dashboard",
      reason: "not drawn by the review seed",
    },
    {
      id: "agents-at-work",
      locate: (page) => region(page, "Agents at work"),
      owner: "dashboard",
      reason: "not drawn by the review seed",
    },
  ],
  "project-document": [
    {
      id: "subscribed-agents",
      // Matches both the populated region and the unreachable-listener error (DocumentPage.tsx:67-82).
      locate: (page) =>
        region(page, "Subscribed agents").or(
          page.getByText("Subscribed agents unavailable — Envoy listener unreachable.")
        ),
      owner: "issue",
      reason: "not drawn by the review seed",
    },
  ],
  "issue-artifact": [
    {
      id: "compare-versions",
      locate: (page) => page.getByRole("region", { name: /^Compare versions for / }),
      owner: "artifacts",
      reason: "not drawn by the review seed",
    },
  ],
};

/** The two kept full-page layouts, each belonging to `shell` alone. No other baseline is a full page. */
export const fullPageLayouts: readonly FullPageLayout[] = [
  {
    project: "visual",
    route: "not-found",
    shows: "The desktop shell (navigation rail beside the main column) with the not-found message.",
  },
  {
    project: "visual-phone",
    route: "not-found",
    shows: "The phone shell (compact top bar above the main column) with the not-found message.",
  },
];

/** The shell chrome elements excluded from page-section coverage (C1): the desktop navigation rail,
 *  the phone compact top bar, and the three status-corner floats (`web/src/app.tsx:1057-1083`). */
export function shellParts(page: Page): readonly Locator[] {
  return [
    page.getByRole("complementary", { exact: true, name: "Navigation" }),
    page.getByRole("banner"),
    // The three floats rendered inside the status corner (app.tsx:1057-1083); the corner wrapper
    // itself paints nothing of its own.
    testId(page, "pending-writes"),
    testId(page, "drafts-not-kept"),
    testId(page, "connection-pill"),
  ];
}
/** Layout-frame elements excluded from page-section coverage (C1) and shot by nothing: elements
 *  whose box is the room neighbouring columns leave, so no section can hold them without C2
 *  coupling.
 *
 *  - `separator "Resize margin"` (`web/src/features/margin/Margin.tsx:157-164`): a painted 1 px
 *    vertical rule (`h-full w-2 border-l`) spanning the full height of `desktop-margin-shell`
 *    beside the main column, so its height follows every main section's height. Its drag and
 *    keyboard resize behaviour is held by `e2e/issue-page-d.e2e.ts:246-270`,
 *    `e2e/decision-card-first-line.e2e.ts:467-491`, `web/src/features/margin/Margin.test.tsx:2321-2342`,
 *    and `web/src/app.test.tsx:936-971`. */
export function frameParts(page: Page): readonly Locator[] {
  return [page.getByRole("separator", { exact: true, name: "Resize margin" })];
}

/** The not-found message section (`web/src/features/shell/NotFoundPage.tsx:26`), covered beside
 *  `shellParts` on `not-found` so any unlisted sibling inside `<main>` still fails C1. */
export function notFoundMessage(page: Page): Locator {
  return page
    .getByRole("main")
    .locator("section")
    .filter({ has: page.getByRole("heading", { level: 1, name: "Page not found" }) });
}

/** Whether `project` shoots `section`: a section that names no projects is shot in every project
 *  that shoots its route. */
export function shotOn(section: Pick<ShotSection, "projects">, project: VisualProject): boolean {
  return section.projects === undefined || section.projects.includes(project);
}

/** The sections of `sections` that a visual row covers and shoots in `project` and `scheme`. */
export function coveredIn(
  sections: readonly ShotSection[],
  project: VisualProject,
  scheme: VisualScheme
): readonly ShotSection[] {
  return sections.filter(
    (section) =>
      shotOn(section, project) &&
      (section.schemes === undefined || section.schemes.includes(scheme))
  );
}

/** Snapshot path segments for a section baseline, relative to `web/src/features/`. */
export function sectionShotPath(
  owner: string,
  project: VisualProject,
  route: string,
  id: string,
  scheme: VisualScheme
): readonly string[] {
  return [owner, "__screenshots__", project, `${route}-${id}-${scheme}.png`];
}

/** Snapshot path segments for a shell layout baseline, relative to `web/src/features/`. */
export function layoutShotPath(
  project: VisualProject,
  route: string,
  scheme: VisualScheme
): readonly string[] {
  return [LAYOUT_OWNER, "__screenshots__", project, `${LAYOUT_ID}-${route}-${scheme}.png`];
}

/** Every baseline comparison that `sections` and `layouts` require, with its resolved feature path. */
export function expectedShotsOf(
  sections: Readonly<Record<string, readonly ShotSection[]>>,
  layouts: readonly FullPageLayout[]
): readonly ExpectedShot[] {
  const shots: ExpectedShot[] = [];
  for (const [route, routeSections] of Object.entries(sections)) {
    const routeProjects: readonly VisualProject[] = phoneShotRouteNames.has(route)
      ? VISUAL_PROJECTS
      : ["visual"];
    for (const section of routeSections) {
      const projects = section.projects ?? routeProjects;
      const schemes = section.schemes ?? ALL_SCHEMES;
      for (const project of projects) {
        for (const scheme of schemes) {
          shots.push({
            id: section.id,
            kind: "section",
            owner: section.owner,
            path: sectionShotPath(section.owner, project, route, section.id, scheme),
            project,
            route,
            scheme,
          });
        }
      }
    }
  }
  for (const layout of layouts) {
    for (const scheme of ALL_SCHEMES) {
      shots.push({
        id: LAYOUT_ID,
        kind: "layout",
        owner: LAYOUT_OWNER,
        path: layoutShotPath(layout.project, layout.route, scheme),
        project: layout.project,
        route: layout.route,
        scheme,
      });
    }
  }
  return shots;
}

/** Every baseline comparison the real inventory requires, as `"<project> <route> <id> <scheme>"`
 *  lines matching the `jq` read over `visual-shots.json` artifacts. */
export function expectedShots(): readonly string[] {
  return expectedShotsOf(shotSections, fullPageLayouts).map(
    (shot) => `${shot.project} ${shot.route} ${shot.id} ${shot.scheme}`
  );
}

/** Records the shots and coverage checks a visual row ran into `testInfo.outputPath("visual-shots.json")`. */
export function recordShots(
  testInfo: Pick<TestInfo, "outputPath">,
  record: VisualShotsRecord
): void {
  const outputFile = testInfo.outputPath("visual-shots.json");
  mkdirSync(dirname(outputFile), { recursive: true });
  writeFileSync(outputFile, `${JSON.stringify(record, null, 2)}\n`, "utf8");
}
