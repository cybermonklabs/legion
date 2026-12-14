/** @stack real the rows read pages the server draws from what it stores and reads: a question an
 *  agent asked, which waits on the reader; a component model it imports from the fake GitHub and a
 *  component a second import retires; a pull request it attributes to the issue and reads from the
 *  fake GitHub; a typed block in a live project document; a priority the issue advances; an
 *  agent's unread reply; an issue's long conversation; and a live session's replay through the
 *  relay */

/*
 * The pill page check (`c-f7677-pill-page`), the browser check of the pill migration requirement:
 * every pill of `web/src/` draws one shape that `components/Pill.tsx` or `components/Chip.tsx`
 * defines, so a pill's padding, its type size and its line height are the same wherever a reader
 * meets it.
 *
 * The rows measure computed styles, not class strings. The guard `components/pill-shapes.test.ts`
 * reads the class strings, and the census's unit rows read each control's utilities. What a
 * reader sees is the box the browser computes, and a host's own utility, a breakpoint variant or
 * a CSS rule outside any class string (the typed block's kind badge, `styles.css`) moves that box
 * while a class string still names the shape. So each row reads `getComputedStyle` of the drawn
 * element, at 1440 px and at 390 px.
 *
 * - **The pages.** One seed (`seedPillPages`) for every row: an issue of CORE whose default issue
 *   page draws its status, two labels, a component and a retired one, a pull request link and a
 *   waiting mark, a project document holding a typed block with a kind, a priority the issue
 *   advances, and an agent's unread reply, which the phone bar counts. The default issue page is
 *   the new issue page (`withIssuePage`) at the view it opens on, Dashboard, whose properties row
 *   holds the Status `<select>` and `Waiting on you (1)`; it is read once as it loads and once
 *   more with Details open, which draws the component and the pull request. Today's issue page,
 *   which a context without `withIssuePage` draws, is read with its header's Details open, which
 *   draws Subscribers, Referenced by, the message route and the parent. The other pages are the
 *   Inbox, the search palette with a query that finds the issue, the Architecture page, the
 *   document page, the project's document list, and the priority's page, whose header draws its
 *   Owner chip and whose work table draws the issue's row.
 * - **The page rows**, one per page: each element whose computed `border-radius` is at least half
 *   its height and whose left and right padding are above 0 is a pill. Each is printed as one
 *   `PILL` line; a page with none fails. (a) A pill that is no button, link or form control has
 *   the padding, font size and line height of one shape `components/Pill.tsx` defines
 *   (`PILL_SHAPES`). (b) axe, at the tags `e2e/accessibility.e2e.ts` reads, finds no violation on
 *   the pills. At 390 px each pill that is a button or a link prints its name and height
 *   (`PILL-TARGET`), so two runs can be compared for the 44 px rule.
 * - **`each converted control draws its shared shape`**: the census's controls
 *   (`CENSUS_CONTROLS`; row 55, the document list's issue link, is gone, since that list holds
 *   only documents of no issue and never drew it), each by its role and its name, held to the
 *   shape the census assigns it on every visited page that draws it. It reads no other control,
 *   so the composer's kind chip (`pageComposer.chip`, which the spec keeps) is not held to the
 *   table.
 * - **The Status select** of the properties row stays 24 px tall at 390 px.
 * - **Control row 6**, the agent thread's Jump to latest, which no visited page draws: it is
 *   reached with Tab from the element before it, and takes the floating shape.
 * - **The census controls 44 px tall at the base that no visited page draws** (`TALL_CONTROLS`:
 *   rows 7, 19 and 25): each is brought onto its own page at 390 px, printed with its name and
 *   height (`CONTROL-TARGET`), and held at 44 px or more, the height the census gives it at the
 *   base. The shape of these three, and the other census controls no page draws, which are under
 *   44 px at the base, rest on their unit rows.
 */

import AxeBuilder from "@axe-core/playwright";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import {
  CONTROL_LABELS,
  PLAN_WORDS,
  PULL_REQUEST_STATE_WORDS,
  VERIFICATION_WORDS,
} from "../web/src/features/issue-page/page-words";
import { THREADS_WORDS } from "../web/src/features/issue-page/page-words-threads";
import { priorityTriggerName } from "../web/src/features/priorities/IssuePriorityLine";
import { listedSession, seedUnreadReply, setLiveSessions } from "./agents";
import {
  createAsk,
  createIssue,
  createMessage,
  createPriority,
  createProject,
  createProjectDocument,
  getArchitecture,
  patchIssue,
  publishAgentStreamFrame,
  putArchitectureSource,
  syncArchitectureSource,
} from "./api";
import { connectedDot, documentEditor } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { openFilterFields } from "./inbox-filter";
import { inboxPane, inboxRow } from "./inbox-pane";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, marginShell } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import {
  expectHeaderDrawn,
  headerLabels,
  labelsLeft,
  propertiesLine,
  viewportAt,
} from "./issue-page-p";
import { frontLiveView, longReplay, scrollThreadTo } from "./live-views";
import { writePullRequestHead } from "./pull-request-heads";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/** The two widths every page is read at: the desktop, and the iPhone 13 the suite's phone is. */
const WIDTHS = [1440, 390] as const;

/** How far a computed value may stand from a shape's own: a browser rounds a length to a
 *  fraction of a pixel, and no two shapes differ by less than a pixel. */
const TOLERANCE_PX = 0.5;

/** WCAG 2.0 and 2.1, levels A and AA, as `e2e/accessibility.e2e.ts` reads every page. */
const AXE_TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];

/** The attribute that names each pill a pass found, for axe's `include`. The pass sets it in the
 *  page and takes it off again once axe has read the pills. */
const PROBE = "data-pill-probe";

/** `styles.css` eases colours on every button and link, and axe's contrast rule reads computed
 *  colours, so a pill read during an ease reads a colour no reader settles on. This sheet stops
 *  the ease, as `e2e/accessibility.e2e.ts` stops it before it scans. */
const NO_TRANSITIONS = "*, *::before, *::after { transition: none !important; }";

/** A shape as the browser computes it: padding top, right, bottom and left, font size and line
 *  height, each in px. */
interface Shape {
  readonly name: string;
  readonly padding: readonly [number, number, number, number];
  readonly font: number;
  readonly line: number;
}

/** The shapes the census assigns its controls, as the browser computes them. `Chip`'s sizes are
 *  `components/control-names.ts`'s `controlPadding` (`comfortable` `px-3 py-2`, `compact`
 *  `px-2 py-1`) and its own `narrow-or-short` (`px-2 py-1`), each on `text-xs`. */
const CONTROL_SHAPES = {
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
const PILL_SHAPES: readonly Shape[] = [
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
const phoneBar = (within: Locator) =>
  within.locator("header:has(> div button[aria-label^='Peek at the inbox'])");

/** Today's issue page's header: the new page's header carries the same test id, inside the new
 *  page's root. */
const todaysIssueHeader = (within: Locator) =>
  within.locator(`[data-testid="issue-header"]:not([data-issue-page] *)`);

/** The new issue page's properties row. */
const newPagePropertiesRow = (within: Locator) =>
  within.locator('[data-issue-page] [data-testid="issue-state-actions"]');

const CENSUS_CONTROLS: readonly CensusControl[] = [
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

/** The project every page of the seed is in. */
const PROJECT = "CORE";

/** The fake GitHub's two repositories, which no other spec reads: the server remembers which
 *  installation covers a repository it has read, and keeps a GitHub answer for 15 s whatever the
 *  reset does (`e2e/github-checks.e2e.ts`). */
const ARCHITECTURE_REPOSITORY = "acme/pill-shapes-architecture";
const PULL_REPOSITORY = "acme/pill-shapes";
const PULL_NUMBER = 7;
const PULL_URL = `https://github.com/${PULL_REPOSITORY}/pull/${PULL_NUMBER}`;
const PULL_HEAD = "7".repeat(40);

/** The component model: the panel the issue is attached to, an external component, which the
 *  Architecture page marks, and the legacy component the second import retires. */
const MODEL = {
  "github.md": "---\ntitle: GitHub\nexternal: true\n---\nThe forge.\n",
  "panel.md": "---\ntitle: Panel\n---\nThe panel of properties.\n",
};
const LEGACY = { "legacy.md": "---\ntitle: Legacy\n---\nThe panel before this one.\n" };

/** The issue's title, whose first word the search palette is asked for. */
const TITLE = "Brigantine pills on every page";
const SEARCH_TERM = "brigantine";

/** The priority alice owns, which the issue advances: its page's header draws the Owner chip and
 *  its work table the issue's row. */
const PRIORITY_TITLE = "Pills hold one shape";

/** The question an agent asks on the issue, which waits on alice, the issue's assignee. */
const QUESTION = "Which shape does the waiting mark take?";
const asAgent = {
  actor: { id: "pill-shapes-agent", kind: "session" as const },
  as: "agent" as const,
};

/** The typed block of the project document, as `e2e/typed-blocks.e2e.ts` writes one. */
const CALLOUT = ':::callout{#callout-1 kind="warning" title="Read this"}\nBody text.\n:::\n';

/** The live sessions: the one whose reply alice has not read, and the one whose thread row 6
 *  scrolls. Their ids are UUIDs, which Dispatch's agent routes take. */
const REPLYING_SESSION = "01a0e0c1-0000-7000-8000-000000007677";
const READ_SESSION = "01a0e0c1-0000-7000-8000-000000007678";

/** What `seedPillPages` wrote. */
interface PillSeed {
  readonly askId: string;
  readonly documentName: string;
  readonly documentSlug: string;
  readonly key: string;
  readonly priorityId: string;
}

/** The fake GitHub's two repositories, the model holding `files`. `seedFakeGithub` replaces
 *  every repository it serves, so the second import's seed writes both again. */
async function seedRepositories(files: Record<string, string>): Promise<void> {
  await seedFakeGithub({
    [ARCHITECTURE_REPOSITORY]: { contents: "read", files, installation_id: 7677 },
    [PULL_REPOSITORY]: {
      check_runs: {
        [PULL_HEAD]: [
          {
            check_suite_id: 76,
            conclusion: "success",
            id: 7677,
            name: "lint",
            status: "completed",
          },
        ],
      },
      contents: "read",
      installation_id: 7678,
      pull_requests: "read",
      pulls: { [PULL_NUMBER]: { head_sha: PULL_HEAD, state: "open", title: "The pills' shapes" } },
      workflow_runs: {
        [PULL_HEAD]: [{ check_suite_id: 76, event: "pull_request", id: 7676, name: "CI" }],
      },
    },
  });
}

/**
 * The one seed of every row, written through `e2e/api.ts`: CORE with its component model
 * imported from the fake GitHub; a priority alice owns; an issue of CORE in progress, assigned to
 * alice, advancing that priority, with two labels, the panel and the legacy component, and a link
 * to an open pull request the fake GitHub serves, which `pull_request_heads` attributes to the
 * issue too, so the header links it; a second import that retires the legacy component; a
 * question an agent asks on the issue, which waits on alice; a project document holding a typed
 * block with a kind; and a live session's reply alice has not read.
 */
async function seedPillPages(): Promise<PillSeed> {
  await createProject({ key: PROJECT, name: "Core" });
  await seedRepositories({ ...MODEL, ...LEGACY });
  await putArchitectureSource(PROJECT, { branch: "main", repo: ARCHITECTURE_REPOSITORY });
  const imported = await syncArchitectureSource(PROJECT, ARCHITECTURE_REPOSITORY);
  expect(imported.last_error, "the component model did not import").toBeNull();

  const priority = await createPriority({ owner: "alice", title: PRIORITY_TITLE });
  const issue = await createIssue({ project: PROJECT, title: TITLE });
  await patchIssue(issue.key, {
    advances: [priority.id],
    assignee: "alice",
    components: { ids: ["panel", "legacy"], mode: "explicit" },
    external_links: [{ kind: "github_pr", url: PULL_URL }],
    labels: ["pills", "shapes"],
    status: "in_progress",
  });
  await writePullRequestHead({
    event: "2026-11-10T10:00:00Z",
    issue: issue.key,
    number: PULL_NUMBER,
    state: "open",
    url: PULL_URL,
  });

  // The second import drops the legacy component, so the issue points at a retired one: the
  // Architecture page draws its toggle (row 8) and Details the retired component.
  await seedRepositories(MODEL);
  const reimported = await syncArchitectureSource(PROJECT, ARCHITECTURE_REPOSITORY);
  expect(reimported.last_error, "the second import of the model failed").toBeNull();
  expect(
    (await getArchitecture(PROJECT)).totals.retired_links,
    "the second import retired no component the issue points at"
  ).toBe(1);

  const ask = await createAsk(issue.key, { question: QUESTION }, asAgent);
  const document = await createProjectDocument(PROJECT, { content: CALLOUT, name: "Typed blocks" });
  await setLiveSessions([listedSession(REPLYING_SESSION, "Planner")]);
  await seedUnreadReply(REPLYING_SESSION);
  return {
    askId: ask.id,
    documentName: document.artifact.name,
    documentSlug: document.artifact.slug,
    key: issue.key,
    priorityId: priority.id,
  };
}

/** One state of a page a row reads: `reach` brings the page there and waits until it has drawn
 *  what the seed gives it, and `root`, where set, is the part of the page the state is (the
 *  palette's dialog), else the whole page. A view's first pass loads the page; a later pass acts
 *  on the page the pass before it left. */
interface Pass {
  readonly name: string;
  readonly reach: (page: Page, seed: PillSeed, width: number) => Promise<void>;
  readonly root?: (page: Page) => Locator;
}

interface View {
  /** How a row title names the page. */
  readonly title: string;
  /** Whether the view's context has the new issue page on (`withIssuePage`): with it off, an
   *  issue's address draws today's issue page. */
  readonly newIssuePage: boolean;
  readonly passes: readonly Pass[];
}

/** The sidebar's Inbox link once it draws its count, which arrives after the page. */
function sidebarInboxCounted(page: Page): Locator {
  return page
    .getByRole("navigation", { name: "Navigation" })
    .getByRole("link", { name: /^Inbox\s*\d+$/ });
}

/** Waits for the shell's counts, which arrive after the page: from 1280 px the sidebar's Inbox
 *  count and its unread reply, and below it the phone bar's Peek, Inbox count and unread reply on
 *  a page that draws that bar. */
async function shellCounted(page: Page, width: number, phoneBarDrawn: boolean): Promise<void> {
  if (width >= 1280) {
    await expect(sidebarInboxCounted(page)).toBeVisible();
    await expect(
      page.getByRole("navigation", { name: "Navigation" }).getByRole("link", {
        name: /New reply 1$/,
      })
    ).toBeVisible();
  } else if (phoneBarDrawn) {
    const bar = phoneBar(page.locator("body"));
    await expect(bar.getByRole("button", { name: /^Peek at the inbox/ })).toBeVisible();
    await expect(bar.getByRole("link", { name: /^Inbox \d+$/ })).toBeVisible();
    await expect(bar.getByRole("link", { exact: true, name: "New reply 1" })).toBeVisible();
  }
}

/** Opens the Inbox and waits for its own count and the seed's question. From 1280 px the Inbox
 *  opens its first row in the reading column by itself, and where that row is the agent's reply
 *  the reading marks it read, so the shell's unread reply is gone from then on, in this view and
 *  every view after it. The seed does not fix which row the Inbox lists first, so this waits for
 *  no unread reply (`shellCounted`'s), and the views that open the Inbox are the walk's last
 *  (`VIEWS`). */
async function openInbox(page: Page, seed: PillSeed, width: number): Promise<void> {
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1, name: /^Inbox( \d+)?$/ })).toBeVisible();
  await expect(inboxRow(page, seed.askId)).toBeVisible();
  if (width >= 1280) {
    await expect(inboxPane(page)).toBeVisible();
    await expect(sidebarInboxCounted(page)).toBeVisible();
  }
}

/** The pages the rows read, in the order the control row walks them. The Inbox and the search
 *  palette, which opens over the Inbox, come last: the Inbox may read the agent's reply as it
 *  opens (`openInbox`), and every view before them waits for that reply in the shell. */
const VIEWS: readonly View[] = [
  {
    title: "the default issue page",
    newIssuePage: true,
    passes: [
      {
        name: "issue",
        reach: async (page, seed) => {
          await gotoIssue(page, `/issues/${seed.key}`);
          await expectHeaderDrawn(page);
          const line = propertiesLine(page);
          await expect(
            line.getByRole("combobox", { exact: true, name: PROPERTY_LABELS.status })
          ).toBeVisible();
          await expect(
            line.getByRole("button", { name: `${PROPERTY_LABELS.waiting_on_you} (1)` })
          ).toBeVisible();
          await expect(line.getByTestId("issue-pull-request")).toHaveText(
            `#${PULL_NUMBER} ${PULL_REQUEST_STATE_WORDS.open}`
          );
          // The line draws the chips that fit whole and counts the rest: at 390 px it may hold
          // the count of both labels and no chip.
          await expect(headerLabels(page).or(labelsLeft(page)).first()).toBeVisible();
        },
      },
      {
        name: "issue+details",
        reach: async (page, seed) => {
          await page.keyboard.press("Shift+M");
          const details = marginShell(page);
          await expect(details, "Shift+M did not open Details").toBeVisible();
          await expect(details.getByText("Panel", { exact: true }).first()).toBeVisible();
          await expect(
            details.getByRole("link", { name: new RegExp(`${PULL_REPOSITORY}#${PULL_NUMBER}`) })
          ).toContainText("success");
          await expect(
            details.getByRole("button", {
              exact: true,
              name: priorityTriggerName(seed.key, false),
            })
          ).toBeVisible();
        },
      },
    ],
  },
  {
    title: "today's issue page",
    newIssuePage: false,
    passes: [
      {
        name: "today",
        reach: async (page, seed, width) => {
          await page.goto(`/issues/${seed.key}`);
          const header = todaysIssueHeader(page.locator("body"));
          await expect(
            header.getByTestId("issue-state").getByRole("button", { name: /^Status / })
          ).toBeVisible();
          await expect(header.getByTestId("issue-whose-turn")).toHaveText("Waiting on you (1)");
          // Details is closed until the reader opens it, and then stays open for them in this
          // context, so the second width finds it open.
          const details = await openIssueDetails(page);
          await expect(
            details.getByRole("button", { exact: true, name: "Subscribers: 0" })
          ).toBeVisible();
          // The reach waits for the button by its words alone: this change names it
          // `Referenced by: N`, where the base named it `Referenced by (N)`, and the run at the
          // base reads the same page (`c-pill-page`). The control table holds its new name.
          await expect(details.getByRole("button", { name: /^Referenced by\b/ })).toBeVisible();
          await expect(
            details.getByRole("button", { exact: true, name: "Messages default to no route" })
          ).toBeVisible();
          await expect(
            details.getByRole("button", { exact: true, name: "None, set parent issue" })
          ).toBeVisible();
          // Today's components line names each component by its id, the retired one after it.
          await expect(details.getByTestId("issue-components")).toContainText("retired: legacy");
          await expect(
            details.getByRole("link", { name: new RegExp(`^#${PULL_NUMBER} .* checks: success$`) })
          ).toBeVisible();
          await shellCounted(page, width, false);
        },
      },
    ],
  },
  {
    title: "the Architecture page",
    newIssuePage: true,
    passes: [
      {
        name: "architecture",
        reach: async (page, _seed, width) => {
          await page.goto(`/projects/${PROJECT}/architecture`);
          await expect(page.getByTestId("architecture-source")).toContainText("checked");
          await expect(page.getByRole("link", { name: /^Blocked on you · 1$/ })).toBeVisible();
          await expect(
            page.getByRole("button", { name: /^1 issue points at retired components$/ })
          ).toBeVisible();
          await expect(page.getByRole("article", { name: /^GitHub,/ })).toContainText("external");
          await shellCounted(page, width, true);
        },
      },
    ],
  },
  {
    title: "the document page",
    newIssuePage: true,
    passes: [
      {
        name: "document",
        reach: async (page, seed, width) => {
          await page.goto(`/projects/${PROJECT}/documents/${seed.documentSlug}`);
          await expect(connectedDot(page)).toBeVisible();
          await expect(documentEditor(page).locator("[data-proof-block-badge]")).toHaveText(
            "warning"
          );
          await shellCounted(page, width, true);
        },
      },
    ],
  },
  {
    title: "the project's document list",
    newIssuePage: true,
    passes: [
      {
        name: "documents",
        reach: async (page, seed, width) => {
          await page.goto(`/projects/${PROJECT}/documents`);
          await expect(
            page
              .locator("#project-documents-panel")
              .getByRole("listitem", { exact: true, name: seed.documentName })
          ).toBeVisible();
          await expect(page.getByRole("link", { name: /^Blocked on you · 1$/ })).toBeVisible();
          await shellCounted(page, width, true);
        },
      },
    ],
  },
  {
    title: "the priority's page",
    newIssuePage: true,
    passes: [
      {
        name: "priority",
        reach: async (page, seed, width) => {
          await page.goto(`/priorities/${seed.priorityId}`);
          await expect(
            page.getByTestId("priority-header").getByRole("button", { name: /^Owner/ })
          ).toBeVisible();
          await expect(
            page
              .getByRole("region", { exact: true, name: "Work advancing this priority" })
              .getByRole("row", { exact: true, name: `${seed.key} ${TITLE}` })
          ).toBeVisible();
          await shellCounted(page, width, true);
        },
      },
    ],
  },
  {
    title: "the Inbox",
    newIssuePage: true,
    passes: [{ name: "inbox", reach: openInbox }],
  },
  {
    title: "the search palette",
    newIssuePage: true,
    passes: [
      {
        name: "search",
        reach: async (page, seed, width) => {
          await openInbox(page, seed, width);
          await page.locator("body").focus();
          await page.keyboard.press("Control+k");
          const dialog = page.getByRole("dialog", { name: "Search" });
          await expect(dialog).toBeVisible();
          await page.getByRole("combobox", { name: "Search" }).fill(SEARCH_TERM);
          await expect(
            dialog.locator(`[role="presentation"][aria-label="${seed.key}: ${TITLE}"]`)
          ).toBeVisible();
          await expect(dialog.getByRole("option").first()).toBeVisible();
        },
        root: (page) => page.getByRole("dialog", { name: "Search" }),
      },
    ],
  },
];

/**
 * Walks `views` at each width, each view in a context of its own signed in as alice, with the
 * new issue page on where the view says so (`withIssuePage` adds a script to its context that
 * nothing takes off): each view loads at that width, and each of its passes is reached in turn
 * and handed to `read`. A view's context closes whatever `read` throws.
 */
async function walk(
  browser: Browser,
  seed: PillSeed,
  views: readonly View[],
  read: (page: Page, pass: Pass, width: number) => Promise<void>
): Promise<void> {
  for (const view of views) {
    const context = await asUser(browser, "alice");
    try {
      if (view.newIssuePage) await withIssuePage(context, "alice");
      const page = await context.newPage();
      for (const width of WIDTHS) {
        await page.setViewportSize(viewportAt(width));
        for (const pass of view.passes) {
          await pass.reach(page, seed, width);
          await page.addStyleTag({ content: NO_TRANSITIONS });
          await read(page, pass, width);
        }
      }
    } finally {
      await context.close();
    }
  }
}

/** One pill a pass found, as the browser computes it. */
interface PillReading {
  readonly probe: string;
  readonly tag: string;
  readonly role: string;
  readonly name: string;
  readonly className: string;
  readonly padding: readonly [number, number, number, number];
  readonly fontSize: string;
  readonly lineHeight: string;
  readonly color: string;
  readonly background: string;
  readonly height: number;
  /** A button, a link or a form control, which (a) does not hold to a display shape. */
  readonly control: boolean;
  /** The names of its `data-*` attributes, which name a pill no class string draws (the typed
   *  block's `data-proof-block-badge`). */
  readonly hooks: string;
}

/**
 * The pills under `root` that no earlier pass of this document found, each marked with
 * `attribute`: every element drawn with a box whose computed corner radius is at least half its
 * height and whose left and right padding are above 0. It runs in the page, so it closes over
 * nothing.
 */
function findPills(
  root: Element,
  { attribute, pass }: { attribute: string; pass: string }
): PillReading[] {
  const store = window as unknown as { __pillShapesSeen?: WeakSet<Element> };
  store.__pillShapesSeen ??= new WeakSet<Element>();
  const seen = store.__pillShapesSeen;
  const px = (value: string) => Number.parseFloat(value);
  // A corner's radius is one length or two (horizontal, then vertical), each a length or a
  // percentage of the box's width or height; the corner is as round as its smaller one.
  const corner = (value: string, width: number, height: number) => {
    const [horizontal = "0px", vertical = horizontal] = value.split(" ");
    const resolve = (part: string, against: number) =>
      part.endsWith("%") ? (px(part) / 100) * against : px(part);
    return Math.min(resolve(horizontal, width), resolve(vertical, height));
  };
  const controls: Record<string, true> = {
    a: true,
    button: true,
    input: true,
    select: true,
    textarea: true,
  };
  const implicitRoles: Record<string, string> = {
    a: "link",
    button: "button",
    select: "combobox",
    textarea: "textbox",
  };
  const words = (text: string) => text.replace(/\s+/g, " ").trim().slice(0, 80);
  // An element's name: its `aria-label`, else the words of the elements its `aria-labelledby`
  // names, else its own words. A label around a select reads as every option of the select, so
  // it is named by the select's own name and the option it shows.
  const nameOf = (element: Element) => {
    if (element instanceof HTMLLabelElement && element.control instanceof HTMLSelectElement) {
      const select = element.control;
      return words(
        `${select.getAttribute("aria-label") ?? ""} ${select.selectedOptions[0]?.text ?? ""}`
      );
    }
    const labelledBy = (element.getAttribute("aria-labelledby") ?? "")
      .split(" ")
      .map((id) => document.getElementById(id)?.textContent ?? "")
      .join(" ");
    const text = element instanceof HTMLElement ? element.innerText : (element.textContent ?? "");
    const named = labelledBy.trim() || text;
    return words(element.getAttribute("aria-label") ?? named);
  };
  const found: PillReading[] = [];
  for (const element of [root, ...root.querySelectorAll("*")]) {
    if (seen.has(element) || !element.checkVisibility({ visibilityProperty: true })) continue;
    const box = element.getBoundingClientRect();
    if (box.height <= 0 || box.width <= 0) continue;
    const style = getComputedStyle(element);
    const padding = [
      style.paddingTop,
      style.paddingRight,
      style.paddingBottom,
      style.paddingLeft,
    ].map(px) as [number, number, number, number];
    if (!(padding[1] > 0 && padding[3] > 0)) continue;
    const radius = Math.min(
      ...[
        style.borderTopLeftRadius,
        style.borderTopRightRadius,
        style.borderBottomRightRadius,
        style.borderBottomLeftRadius,
      ].map((value) => corner(value, box.width, box.height))
    );
    if (!(radius >= box.height / 2)) continue;
    seen.add(element);
    const probe = `${pass}-${found.length}`;
    const hooks = [...element.attributes]
      .map(({ name }) => name)
      .filter((name) => name.startsWith("data-"))
      .join(",");
    element.setAttribute(attribute, probe);
    const tag = element.tagName.toLowerCase();
    const role = element.getAttribute("role") ?? implicitRoles[tag] ?? "-";
    found.push({
      background: style.backgroundColor,
      className: element.getAttribute("class") ?? "",
      color: style.color,
      control: controls[tag] === true || role === "button" || role === "link",
      fontSize: style.fontSize,
      height: box.height,
      hooks,
      lineHeight: style.lineHeight,
      name: nameOf(element),
      padding,
      probe,
      role,
      tag,
    });
  }
  return found;
}

/** Whether `reading`'s padding, font size and line height are `shape`'s, within the tolerance. */
function draws(
  reading: Pick<PillReading, "fontSize" | "lineHeight" | "padding">,
  shape: Shape
): boolean {
  const near = (value: number, expected: number) => Math.abs(value - expected) <= TOLERANCE_PX;
  return (
    shape.padding.every((expected, side) => near(reading.padding[side] ?? Number.NaN, expected)) &&
    near(Number.parseFloat(reading.fontSize), shape.font) &&
    near(Number.parseFloat(reading.lineHeight), shape.line)
  );
}

/** A reading's padding, font size and line height, as the lines and the failures print them. */
function drawn(reading: Pick<PillReading, "fontSize" | "lineHeight" | "padding">): string {
  return `padding=${reading.padding.join("/")} font=${reading.fontSize} line=${reading.lineHeight}`;
}

/** A shape, as a failure names what a control should have drawn. */
function shapeWords(shape: Shape): string {
  return `${shape.name} (padding=${shape.padding.join("/")} font=${shape.font}px line=${shape.line}px)`;
}

/** What one page row read, kept for its assertions at the end of the row. */
interface PageFindings {
  readonly empty: string[];
  readonly mismatches: string[];
  readonly violations: string[];
}

/**
 * Reads the pills of one pass of a page at one width: prints a `PILLS` count line and a `PILL`
 * line per pill, and at 390 px a `PILL-TARGET` line per pill that is a button or a link; records
 * a pass that finds none, each pill that is no control and draws no shape of `PILL_SHAPES` (a),
 * and each violation axe finds on the pills (b).
 */
async function readPills(
  page: Page,
  pass: Pass,
  width: number,
  findings: PageFindings
): Promise<void> {
  const root = pass.root?.(page) ?? page.locator("body");
  const where = `page=${pass.name} width=${width}`;
  // The pass has waited for what its page draws, so this one reading is the measurement itself.
  const pills = await root.evaluate(findPills, { attribute: PROBE, pass: pass.name });
  const lines = [`PILLS ${where} count=${pills.length}`];
  for (const pill of pills) {
    lines.push(
      `PILL ${where} tag=${pill.tag} role=${pill.role} name=${JSON.stringify(pill.name)} ` +
        `class=${JSON.stringify(pill.className)} data=${pill.hooks || "-"} ${drawn(pill)} ` +
        `color=${pill.color} ` +
        `background=${pill.background} height=${pill.height.toFixed(1)}`
    );
    if (width === 390 && pill.control) {
      lines.push(
        `PILL-TARGET ${where} tag=${pill.tag} name=${JSON.stringify(pill.name)} ` +
          `height=${pill.height.toFixed(1)}`
      );
    }
    if (!pill.control && !PILL_SHAPES.some((shape) => draws(pill, shape))) {
      findings.mismatches.push(
        `${where} ${pill.tag} ${JSON.stringify(pill.name)} class=${JSON.stringify(pill.className)} ` +
          `data=${pill.hooks || "-"}: ${drawn(pill)}`
      );
    }
  }
  if (pills.length === 0) {
    findings.empty.push(where);
  } else {
    const axe = new AxeBuilder({ page }).withTags(AXE_TAGS);
    for (const pill of pills) axe.include(`[${PROBE}="${pill.probe}"]`);
    const results = await axe.analyze();
    for (const violation of results.violations) {
      for (const node of violation.nodes) {
        const target = node.target
          .map((part) => (Array.isArray(part) ? part.join(" ") : String(part)))
          .join(" ");
        findings.violations.push(
          `${where} ${violation.id} (${node.impact ?? violation.impact ?? "minor"}) at ${target}: ${violation.help}`
        );
      }
    }
    lines.push(`PILL-AXE ${where} violations=${results.violations.length}`);
  }
  console.log(lines.join("\n"));
  await page.evaluate((attribute) => {
    for (const marked of document.querySelectorAll(`[${attribute}]`)) {
      marked.removeAttribute(attribute);
    }
  }, PROBE);
}

// SLOW(>=2s): each row seeds the whole corpus (an imported and a re-imported component model, a
// pull request, a question, a document and a reply), then loads its page at two widths and runs
// axe over the pills of each load.
test.describe("the pills of each visited page", () => {
  for (const view of VIEWS) {
    test(`${view.title} draws each pill in a shape of components/Pill.tsx, and axe finds nothing on its pills`, async ({
      browser,
    }) => {
      const seed = await seedPillPages();
      const findings: PageFindings = { empty: [], mismatches: [], violations: [] };
      await walk(browser, seed, [view], (page, pass, width) =>
        readPills(page, pass, width, findings)
      );
      expect.soft(findings.empty, "a page and width where no pill was found").toEqual([]);
      expect
        .soft(
          findings.mismatches,
          "(a) pills, neither a button nor a link nor a form control, whose padding, font size " +
            "and line height are no shape components/Pill.tsx defines"
        )
        .toEqual([]);
      expect.soft(findings.violations, "(b) axe violations on the pills").toEqual([]);
    });
  }
});

/** One census control as a page draws it, read off the element that draws its shape. */
interface ControlReading {
  readonly tag: string;
  readonly name: string;
  readonly className: string;
  readonly padding: readonly [number, number, number, number];
  readonly fontSize: string;
  readonly lineHeight: string;
  readonly height: number;
}

/**
 * The controls `elements` that no earlier pass of this document read for census row `row`, each
 * read off the element that draws its shape: the control, or for row 31 the `<label>` around it.
 * The height is the control's own. It runs in the page, so it closes over nothing.
 */
function readControls(
  elements: Element[],
  { label, row }: { label: boolean; row: number }
): ControlReading[] {
  const store = window as unknown as { __pillShapesControls?: Map<number, WeakSet<Element>> };
  store.__pillShapesControls ??= new Map();
  const seen = store.__pillShapesControls.get(row) ?? new WeakSet<Element>();
  store.__pillShapesControls.set(row, seen);
  const px = (value: string) => Number.parseFloat(value);
  return elements
    .filter((element) => !seen.has(element))
    .map((element) => {
      seen.add(element);
      const host = (label ? element.closest("label") : element) ?? element;
      const style = getComputedStyle(host);
      return {
        className: host.getAttribute("class") ?? "",
        fontSize: style.fontSize,
        height: element.getBoundingClientRect().height,
        lineHeight: style.lineHeight,
        name: (
          element.getAttribute("aria-label") ??
          (element instanceof HTMLElement ? element.innerText : "")
        )
          .replace(/\s+/g, " ")
          .trim(),
        padding: [style.paddingTop, style.paddingRight, style.paddingBottom, style.paddingLeft].map(
          px
        ) as [number, number, number, number],
        tag: element.tagName,
      };
    });
}

// SLOW(>=2s): the whole corpus seeded, then every page loaded at two widths, and each issue
// page's Details opened at each.
test("each converted control draws its shared shape", async ({ browser }) => {
  const seed = await seedPillPages();
  const mismatches: string[] = [];
  await walk(browser, seed, VIEWS, async (page, pass, width) => {
    const within = pass.root?.(page) ?? page.locator("body");
    const where = `page=${pass.name} width=${width}`;
    const lines: string[] = [];
    const absent: number[] = [];
    for (const control of CENSUS_CONTROLS) {
      const named = (control.scope?.(within) ?? within).getByRole(control.role, {
        name: control.name,
      });
      const found =
        control.outside === undefined
          ? named
          : named.and(within.locator(`:not(${control.outside} *)`));
      // The pass has waited for what its page draws, so this one reading is the measurement.
      const readings = await found.evaluateAll(readControls, {
        label: control.label === true,
        row: control.row,
      });
      if (readings.length === 0) absent.push(control.row);
      for (const reading of readings) {
        const holds = draws(reading, control.shape);
        lines.push(
          `CONTROL ${where} row=${control.row} tag=${reading.tag} name=${JSON.stringify(reading.name)} ` +
            `${drawn(reading)} height=${reading.height.toFixed(1)} shape=${JSON.stringify(control.shape.name)} ` +
            (holds ? "ok" : "MISMATCH")
        );
        if (!holds) {
          mismatches.push(
            `${where} row ${control.row} ${control.control} ${JSON.stringify(reading.name)} ` +
              `class=${JSON.stringify(reading.className)}: ${drawn(reading)}, where ` +
              `${shapeWords(control.shape)}`
          );
        }
      }
    }
    lines.push(`CONTROLS-NOT-DRAWN ${where} rows=${absent.join(",")}`);
    console.log(lines.join("\n"));
  });
  expect(
    mismatches,
    "census controls whose padding, font size or line height are not those of the shape the " +
      "census assigns them"
  ).toEqual([]);
});

// The status `<select>` keeps its 24 px inside its pill: `e2e/issue-page-p.ts`'s `shortControls`
// reports only a select under 23.5 px, and the pill around it must not stretch it either.
// SLOW(>=2s): the whole corpus seeded, and the issue page loaded once.
test("the default issue page's Status select stays 24 px tall at 390 px", async ({ browser }) => {
  const seed = await seedPillPages();
  const context = await asUser(browser, "alice");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${seed.key}`);
    await expectHeaderDrawn(page);
    const status = propertiesLine(page).getByRole("combobox", {
      exact: true,
      name: PROPERTY_LABELS.status,
    });
    await expect(status).toBeVisible();
    const box = await status.boundingBox();
    const height = box?.height ?? 0;
    console.log(`STATUS-SELECT width=390 height=${height.toFixed(1)}`);
    expect(
      Math.abs(height - 24),
      `the properties row's Status select is ${height.toFixed(1)} px tall at 390 px`
    ).toBeLessThanOrEqual(TOLERANCE_PX);
  } finally {
    await context.close();
  }
});

// Control row 6: no visited page draws the agent thread's Jump to latest, and no unit harness
// scrolls the thread's viewport. A reader scrolled back into a live session's transcript reaches
// it with Tab from the thread, which is the element before it: Chromium makes a scroller that
// holds no control a Tab stop, and the turns here are prose.
test("the agent thread's Jump to latest keeps its name and focus and takes the floating shape", async ({
  browser,
}) => {
  await setLiveSessions([listedSession(READ_SESSION, "Reader")]);
  await publishAgentStreamFrame(READ_SESSION, longReplay(READ_SESSION), "replay");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(390));
    await page.goto(`/agents/${READ_SESSION}/live`);
    const view = frontLiveView(page);
    await expect(view.getByText("Turn 39:")).toBeVisible();
    await scrollThreadTo(page, 1_200);
    const jump = view.getByRole("button", { exact: true, name: "Jump to latest" });
    await expect(jump, "a thread scrolled back offers no Jump to latest").toBeVisible();

    const thread = view.getByTestId("agent-thread");
    await thread.focus();
    await expect(
      thread,
      "the thread, the element before Jump to latest, takes no focus"
    ).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(jump, "Tab from the thread does not reach Jump to latest").toBeFocused();
    expect(await jump.evaluate((element) => element.tagName)).toBe("BUTTON");

    // Tab has focused the drawn button just above, so this one reading is its measurement.
    const [reading] = await jump.evaluateAll(readControls, { label: false, row: 6 });
    if (reading === undefined) throw new Error("readControls read no Jump to latest");
    console.log(
      `CONTROL page=agent-live width=390 row=6 tag=BUTTON name="Jump to latest" ${drawn(reading)} ` +
        `height=${reading.height.toFixed(1)}`
    );
    expect
      .soft(reading.height, "Jump to latest is under 44 px tall at 390 px")
      .toBeGreaterThanOrEqual(44);
    expect
      .soft(drawn(reading), `Jump to latest does not draw ${shapeWords(CONTROL_SHAPES.floating)}`)
      .toBe(
        drawn({
          fontSize: `${CONTROL_SHAPES.floating.font}px`,
          lineHeight: `${CONTROL_SHAPES.floating.line}px`,
          padding: CONTROL_SHAPES.floating.padding,
        })
      );
  } finally {
    await context.close();
  }
});

/** How many messages the conversation of row 19 holds: enough to run today's Conversation past a
 *  390 px window, so the reader can leave its newest turn (`e2e/phone-conversation.e2e.ts` shows
 *  the pill with fifteen). */
const CONVERSATION_TURNS = 30;

/** An issue of CORE whose Conversation holds `CONVERSATION_TURNS` messages, the newest last
 *  written, apart from the seed's issue so no other page's reading changes. Answers its key. */
async function seedConversation(): Promise<string> {
  const issue = await createIssue({ project: PROJECT, title: "A long conversation about pills" });
  // One at a time: the server appends one event at a time per issue, and the tab lists the
  // messages in the order they were written.
  for (let turn = 1; turn <= CONVERSATION_TURNS; turn += 1) {
    await createMessage(issue.key, { body: `Conversation turn ${turn}` }, asAgent);
  }
  return issue.key;
}

/** The census controls that are 44 px tall at 390 px at the base and that no visited page draws
 *  (`VIEWS`), each with how a reader brings it onto a page: the Agents page's broadcast recipient
 *  (row 7), once the seed's Planner is ticked; today's Conversation's Jump to latest (row 19),
 *  which only today's issue page draws, once the reader has left the newest turn, which the tab
 *  lists first; and the Inbox's filter token (row 25), which a phone draws in the Filter panel
 *  under Inbox options. */
const TALL_CONTROLS: readonly {
  readonly row: number;
  readonly reach: (page: Page, seed: PillSeed, conversation: string) => Promise<void>;
}[] = [
  {
    row: 7,
    reach: async (page) => {
      await page.goto("/agents");
      await page.getByRole("checkbox", { name: "Select Planner for broadcast" }).check();
    },
  },
  {
    row: 19,
    reach: async (page, _seed, conversation) => {
      await page.goto(`/issues/${conversation}/conversation`);
      await expect(page.getByRole("list", { name: "Conversation turns" })).toContainText(
        `Conversation turn ${CONVERSATION_TURNS}`
      );
      await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    },
  },
  {
    row: 25,
    reach: async (page, seed) => {
      await page.goto("/?type=question");
      await expect(inboxRow(page, seed.askId)).toBeVisible();
      await openFilterFields(page);
    },
  },
];

// The census's 44 px rule binds a control that is 44 px tall at the base, and unit rows compute
// no layout, so each of `TALL_CONTROLS` is drawn here and its height read where a reader taps it.
// SLOW(>=2s): the whole corpus and a thirty-message conversation seeded, then three pages loaded.
test("the census controls 44 px tall at the base that no visited page draws stay 44 px tall at 390 px", async ({
  browser,
}) => {
  const seed = await seedPillPages();
  const conversation = await seedConversation();
  const short: string[] = [];
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(390));
    for (const { reach, row } of TALL_CONTROLS) {
      const control = CENSUS_CONTROLS.find((one) => one.row === row);
      if (control === undefined) throw new Error(`the census holds no control of row ${row}`);
      await reach(page, seed, conversation);
      const within = page.locator("body");
      const named = within.getByRole(control.role, { name: control.name });
      const found =
        control.outside === undefined
          ? named
          : named.and(within.locator(`:not(${control.outside} *)`));
      await expect(found.first(), `row ${row}, ${control.control}, is not drawn`).toBeVisible();
      // The control is on the screen, so this one reading is its measurement.
      const readings = await found.evaluateAll(readControls, { label: false, row });
      for (const reading of readings) {
        console.log(
          `CONTROL-TARGET width=390 row=${row} tag=${reading.tag} ` +
            `name=${JSON.stringify(reading.name)} height=${reading.height.toFixed(1)}`
        );
        if (reading.height < 44) {
          short.push(
            `row ${row} ${control.control} ${JSON.stringify(reading.name)}: ` +
              `${reading.height.toFixed(1)} px`
          );
        }
      }
    }
  } finally {
    await context.close();
  }
  expect(short, "census controls under 44 px tall at 390 px").toEqual([]);
});
