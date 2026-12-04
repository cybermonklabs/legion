/** The section inventory for the visual review (`e2e/visual.e2e.ts`): every shot route's sections
 *  in top-to-bottom order with the feature that owns each baseline, the parts the review seed does
 *  not draw (`unshotParts`), the two kept full-page shell layouts (`fullPageLayouts`), the shell's
 *  own chrome (`shellParts`), and the path and reporting helpers shared by the browser rows and
 *  `e2e/__tests__/visual-sections.test.ts`.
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

export type VisualProject = "visual" | "visual-phone";
export type VisualScheme = "light" | "dark";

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

const ALL_SCHEMES: readonly VisualScheme[] = ["light", "dark"];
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

function desktopMarginSection(projects?: readonly VisualProject[]): ShotSection {
  return {
    id: "margin",
    // Wrapper holds both the 2 px "Resize margin" <hr> and the "Review margin" aside at 1280 px (Margin.tsx:152-156).
    locate: (page) => testId(page, "desktop-margin-shell"),
    owner: "margin",
    ...(projects === undefined ? {} : { projects }),
  };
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
      id: "projects",
      locate: (page) => region(page, "Projects"),
      owner: "settings",
    },
    {
      id: "agent-tokens",
      locate: (page) => region(page, "Agent tokens"),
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
      id: "architecture-sources",
      locate: (page) => region(page, "Architecture sources"),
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
      id: "legion",
      locate: (page) => region(page, "Legion"),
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
        "the controls (web/src/app.tsx:309-315; web/src/features/inbox/Inbox.tsx:2107-2137, " +
        "2319-2323), so no part of them has a box of its own size.",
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
      // SelectionHeader renders an unnamed div directly wrapping the select-all checkbox (AgentsPage.tsx:1218).
      locate: (page) =>
        parent(page.getByRole("checkbox", { exact: true, name: "Select all matching agents" })),
      owner: "agents",
    },
    {
      id: "list",
      locate: (page) => page.locator("[data-agents-list]"),
      owner: "agents",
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
    desktopMarginSection(),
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
    },
    {
      id: "requirements",
      // SpecRequirements renders `spec-no-requirements` when the spec has no requirement blocks, as on the review seed (SpecRequirements.tsx:71-88).
      locate: (page) => testId(page, "spec-requirements").or(testId(page, "spec-no-requirements")),
      owner: "issue",
    },
    desktopMarginSection(["visual"]),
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
      id: "children",
      locate: (page) => page.getByRole("tabpanel", { exact: true, name: "Children" }),
      owner: "issue",
    },
    desktopMarginSection(),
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
    desktopMarginSection(),
  ],
  "issue-activity": [
    issueHeaderSection(),
    issueTabsSection(),
    {
      id: "activity",
      locate: (page) => page.getByRole("list", { exact: true, name: "Issue activity" }),
      owner: "activity",
    },
    desktopMarginSection(),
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
    },
    {
      id: "tasks",
      locate: (page) => page.getByRole("list", { exact: true, name: "Plan tasks" }),
      owner: "plan",
    },
    desktopMarginSection(),
  ],
  "issue-verification": [
    issueHeaderSection(),
    issueTabsSection(),
    {
      id: "document",
      locate: (page) => region(page, "Document editor"),
      owner: "doc",
    },
    {
      id: "checks",
      locate: (page) => page.getByRole("list", { exact: true, name: "Checks" }),
      owner: "verification",
    },
    desktopMarginSection(),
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
    desktopMarginSection(),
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
      whole:
        "The back link, header, description and work region share the column whose work table " +
        "takes the room left under them (web/src/components/table-layout.ts:400-432, boxHeightNow).",
    },
    {
      id: "margin",
      locate: (page) => page.getByRole("complementary", { exact: true, name: "Margin" }),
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
    desktopMarginSection(),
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
      // Outer flex row holding `measures-strip` and the Definitions & alternatives toggle (MeasuresPanel.tsx:369-388).
      locate: (page) => parent(testId(page, "measures-strip")),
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

/** The not-found message section (`web/src/features/shell/NotFoundPage.tsx:26`), covered beside
 *  `shellParts` on `not-found` so any unlisted sibling inside `<main>` still fails C1. */
export function notFoundMessage(page: Page): Locator {
  return page
    .getByRole("main")
    .locator("section")
    .filter({ has: page.getByRole("heading", { level: 1, name: "Page not found" }) });
}

/** The sections of `sections` that a visual row covers and shoots in `project` and `scheme`. */
export function coveredIn(
  sections: readonly ShotSection[],
  project: VisualProject,
  scheme: VisualScheme
): readonly ShotSection[] {
  return sections.filter(
    (section) =>
      (section.projects === undefined || section.projects.includes(project)) &&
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
  return ["shell", "__screenshots__", project, `layout-${route}-${scheme}.png`];
}

/** Every baseline comparison that `sections` and `layouts` require, with its resolved feature path. */
export function expectedShotsOf(
  sections: Readonly<Record<string, readonly ShotSection[]>>,
  layouts: readonly FullPageLayout[]
): readonly ExpectedShot[] {
  const shots: ExpectedShot[] = [];
  for (const [route, routeSections] of Object.entries(sections)) {
    const routeProjects: readonly VisualProject[] = phoneShotRouteNames.has(route)
      ? ["visual", "visual-phone"]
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
        id: "layout",
        kind: "layout",
        owner: "shell",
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
