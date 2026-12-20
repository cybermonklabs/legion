/** The shapes the pill page check (`e2e/pill-shapes.e2e.ts`) holds the drawn pills to, as the
 *  browser computes them, and the census's controls, each by its role, its name and the shape the
 *  census assigns it. */
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import {
  CONTROL_LABELS,
  PLAN_WORDS,
  VERIFICATION_WORDS,
} from "../web/src/features/issue-page/page-words";
import { THREADS_WORDS } from "../web/src/features/issue-page/page-words-threads";
import type { Locator } from "./test";

/** A shape as the browser computes it: padding top, right, bottom and left, font size and line
 *  height, each in px. */
export interface Shape {
  readonly name: string;
  readonly padding: readonly [number, number, number, number];
  readonly font: number;
  readonly line: number;
}

/** The shapes the census assigns its controls, as the browser computes them. `Chip`'s sizes are
 *  `components/control-names.ts`'s `controlPadding` (`comfortable` `px-3 py-2`, `compact`
 *  `px-2 py-1`) and its own `narrow-or-short` (`px-2 py-1`), each on `text-xs`. */
export const CONTROL_SHAPES = {
  chipComfortable: { name: "Chip comfortable", padding: [8, 12, 8, 12], font: 12, line: 16 },
  chipCompact: {
    name: "Chip compact or narrow-or-short",
    padding: [4, 8, 4, 8],
    font: 12,
    line: 16,
  },
  floating: { name: "floatingPillClassName", padding: [8, 16, 8, 16], font: 14, line: 20 },
  pagePill: {
    name: "pagePillShapeClassName (Chip's page pill)",
    padding: [2, 12, 2, 12],
    font: 14,
    line: 20,
  },
  pageStatus: { name: "pageStatusPillClassName", padding: [0, 8, 0, 8], font: 12, line: 18 },
  pill: {
    name: "pillShapeClassName / pillClassName",
    padding: [4, 8, 4, 8],
    font: 12,
    line: 16,
  },
} as const satisfies Record<string, Shape>;

/** The shapes `components/Pill.tsx` defines, which a pill that is no control must draw one of. */
export const PILL_SHAPES: readonly Shape[] = [
  {
    name: "pillShapeClassName / pillWrapShapeClassName",
    padding: [4, 8, 4, 8],
    font: 12,
    line: 16,
  },
  { name: "pillCompactShapeClassName", padding: [0, 4, 0, 4], font: 12, line: 16 },
  { name: "glyphBadgeShapeClassName", padding: [0, 4, 0, 4], font: 10, line: 16 },
  CONTROL_SHAPES.pageStatus,
  CONTROL_SHAPES.floating,
];

/** One control of the census (the plan's "The control rows"): its census row, what it
 *  is, its role and its name as a pattern of the name the seed gives it, where on a page it is
 *  drawn (`scope`, the whole page where unset) and, where another control carries its role and
 *  name, the part of the page it is never inside (`outside`), and the shape the census assigns
 *  it. `label` is the status `<select>` of row 31, whose shape is on the `<label>` around it. */
interface CensusControl {
  readonly row: number;
  readonly control: string;
  readonly role: "button" | "combobox" | "link";
  readonly name: RegExp;
  readonly shape: Shape;
  readonly scope?: (within: Locator) => Locator;
  readonly outside?: string;
  readonly label?: true;
}

/** The phone bar `app.tsx` draws below 1280 px on a page that is neither the Inbox nor an
 *  issue's: the bar that holds Peek. */
export const phoneBar = (within: Locator) =>
  within.locator("header:has(> div button[aria-label^='Peek at the inbox'])");

/** Today's issue page's header: the new page's header carries the same test id, inside the new
 *  page's root. */
export const todaysIssueHeader = (within: Locator) =>
  within.locator(`[data-testid="issue-header"]:not([data-issue-page] *)`);

/** The new issue page's properties row. */
const newPagePropertiesRow = (within: Locator) =>
  within.locator('[data-issue-page] [data-testid="issue-state-actions"]');

export const CENSUS_CONTROLS: readonly CensusControl[] = [
  {
    row: 1,
    control: "app.tsx phone bar Inbox link",
    role: "link",
    name: /^Inbox( \d+)?$/,
    shape: CONTROL_SHAPES.pill,
    scope: phoneBar,
  },
  {
    row: 4,
    control: "app.tsx phone bar Peek",
    role: "button",
    name: /^Peek at the inbox without leaving this page$/,
    shape: CONTROL_SHAPES.pill,
    scope: phoneBar,
  },
  {
    row: 5,
    control: "app.tsx phone bar unread replies link",
    role: "link",
    name: /^New repl(y|ies) \d+$/,
    shape: CONTROL_SHAPES.pill,
    scope: phoneBar,
  },
  {
    row: 6,
    control: "AgentThread.tsx Jump to latest",
    role: "button",
    name: /^Jump to latest/,
    shape: CONTROL_SHAPES.floating,
    scope: (within) => within.locator('[data-testid="agent-live-view"]'),
  },
  {
    row: 7,
    control: "AgentsPage.tsx broadcast recipient",
    role: "button",
    name: /^Planner ✕$/,
    shape: CONTROL_SHAPES.chipCompact,
  },
  {
    row: 8,
    control: "ArchitecturePage.tsx retired components toggle",
    role: "button",
    name: /^\d+ issues? points? at retired components$/,
    shape: CONTROL_SHAPES.chipCompact,
  },
  {
    row: 19,
    control: "ConversationTab.tsx Jump to latest",
    role: "button",
    name: /^Jump to latest/,
    shape: CONTROL_SHAPES.floating,
    // The agent thread's Jump to latest (row 6) carries the same name and test id.
    outside: '[data-testid="agent-live-view"]',
  },
  {
    row: 21,
    control: "draft-pills.tsx reference",
    role: "link",
    name: /^CORE-\d+/,
    shape: CONTROL_SHAPES.pill,
    scope: (within) => within.getByRole("region", { exact: true, name: "References" }),
  },
  {
    row: 24,
    control: "BlockedOnYouLink.tsx",
    role: "link",
    name: /^Blocked on you · \d+$/,
    shape: CONTROL_SHAPES.pill,
  },
  {
    row: 25,
    control: "Inbox filter token (filterChips' Chip removable)",
    role: "button",
    name: /^Remove .+ filter$/,
    shape: CONTROL_SHAPES.chipComfortable,
  },
  {
    row: 29,
    control: "IssueContents.tsx Focus branch",
    role: "button",
    name: new RegExp(`^${CONTROL_LABELS.focus_branch}$`),
    shape: CONTROL_SHAPES.pill,
  },
  {
    row: 31,
    control: "IssuePropertiesRow.tsx status (its <label>)",
    role: "combobox",
    name: new RegExp(`^${PROPERTY_LABELS.status}$`),
    shape: CONTROL_SHAPES.pageStatus,
    scope: newPagePropertiesRow,
    label: true,
  },
  {
    row: 32,
    control: "IssuePropertiesRow.tsx Waiting on you",
    role: "button",
    name: new RegExp(`^${PROPERTY_LABELS.waiting_on_you} \\(\\d+\\)$`),
    shape: CONTROL_SHAPES.pill,
    scope: newPagePropertiesRow,
  },
  {
    row: 33,
    control: "PlanFilterBody.tsx view choice",
    role: "button",
    name: new RegExp(`^(${PLAN_WORDS.chart}|${PLAN_WORDS.steps})$`),
    shape: CONTROL_SHAPES.pagePill,
    scope: (within) => within.locator("[data-plan-switch]"),
  },
  {
    row: 34,
    control: "ThreadChoices.tsx thread choice",
    role: "button",
    name: new RegExp(`^(${Object.values(THREADS_WORDS.choices).join("|")})$`),
    shape: CONTROL_SHAPES.pagePill,
    scope: (within) => within.locator("[data-thread-choices]"),
  },
  {
    row: 36,
    control: "VerificationFilterBody.tsx chip",
    role: "button",
    name: new RegExp(
      `^(${[VERIFICATION_WORDS.all, ...Object.values(VERIFICATION_WORDS.states)].join("|")}) \\d+$`
    ),
    shape: CONTROL_SHAPES.pagePill,
    scope: (within) => within.locator("[data-verification-chips]"),
  },
  {
    row: 41,
    control: "IssueHeader.tsx Subscribers",
    role: "button",
    name: /^Subscribers(: \d+)?$/,
    shape: CONTROL_SHAPES.pill,
    scope: todaysIssueHeader,
  },
  {
    row: 42,
    control: "IssueHeader.tsx Referenced by",
    role: "button",
    name: /^Referenced by: \d+$/,
    shape: CONTROL_SHAPES.pill,
    scope: todaysIssueHeader,
  },
  {
    row: 43,
    control: "IssueHeader.tsx status trigger",
    role: "button",
    name: /^Status /,
    shape: CONTROL_SHAPES.pill,
    scope: (within) => within.locator('[data-testid="issue-state"]:not([data-issue-page] *)'),
  },
  {
    row: 45,
    control: "IssueHeaderForms.tsx route",
    role: "button",
    name: /^Messages default to /,
    shape: CONTROL_SHAPES.pill,
    scope: todaysIssueHeader,
  },
  {
    row: 46,
    control: "IssueHeaderForms.tsx parent",
    role: "button",
    name: /^(None, set parent issue|Edit parent issue)$/,
    shape: CONTROL_SHAPES.pill,
    scope: todaysIssueHeader,
  },
  {
    row: 53,
    control: "InPlaceField.tsx chip",
    role: "button",
    name: /^Owner /,
    shape: CONTROL_SHAPES.pill,
    scope: (within) => within.locator('[data-testid="priority-header"]'),
  },
  {
    row: 54,
    control: "IssuePriorityLine.tsx trigger inside NoTooltips",
    role: "button",
    name: /^(Add a priority to CORE-\d+|Edit priorities)$/,
    shape: CONTROL_SHAPES.pill,
    scope: (within) => within.locator("aside[data-details]"),
  },
  {
    row: 56,
    control: "ProjectPage.tsx project key link",
    role: "link",
    name: /^CORE$/,
    shape: CONTROL_SHAPES.pill,
    scope: (within) => within.locator("section > header > div:has(> h1)"),
  },
];
