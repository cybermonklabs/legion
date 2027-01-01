import { expect, type Locator, type Page } from "@playwright/test";

import { setInterests, setLiveSessions } from "./agents";
import {
  claimIssue,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getIssue,
  handAskOn,
  mintAgentToken,
  patchIssue,
  requestApproval,
  reviewArtifact,
  setGatedSteps,
} from "./api";
import { marginShell } from "./issue-page";
import { markIssuesRead } from "./stub/read-issues";

export const GROUP_ORDER = [
  "People",
  "Labels",
  "Where it sits",
  "Review",
  "Code",
  "About",
] as const;

export const GROUP_IDS = ["people", "labels", "where", "review", "code", "about"] as const;

export type GroupId = (typeof GROUP_IDS)[number];

export const DOCKED_FROM = 1280;

export const PHONE_UP_TO = 767;

export const DEFAULT_DRAWER_WIDTH = 384;

export const WIDTH_STEP = 24;

export const READER = "alice";

export const DRAWER_KEY = `dispatch.issue.drawer:${READER}`;

export const WIDTH_KEY = `dispatch.shell.margin-width:${READER}`;

export const FOLDS_KEY = `dispatch.issue.property-groups:${READER}`;

export const ROWS = {
  addressOpens:
    "an address that asks for the drawer opens it over a stored shut choice and leaves that choice as it was",
  foldTarget:
    "a target in a folded group unfolds the group first and then does what it does in an open group",
  keptWidth:
    "a resized drawer keeps its width across a close, a reopen and a reload, and a double click resets it",
  reserved: "the docked drawer's room is kept before the drawer's code has loaded",
  audits:
    "at 1024 px the drawer opened by its control scrolls nothing sideways, and by touch each control has a 44 px press area",
  blockers:
    "Blocked by and Blocks draw each issue as a link named by its key, after its status as an image named by the status word, with its whole title, and Blocked by keeps one editor control",
  blockersWrite:
    "through Blocked by's one editor a third blocker is added and one removed, and a key with no issue is refused with the typed keys kept",
  census: "every control, value and link of both pages' old Details reads in its place",
  claim:
    "the claim reads as one thing: no repeated label, no line that starts with a dot and no break inside the agent's key",
  conversation:
    "an open comment thread, its reply box and an unsent draft survive every open, close and resize of the drawer and every width change",
  escape:
    "Escape closes the head's Status and Priority lists and the drawer's Assignee list, gives the focus back to each opener and leaves the drawer open",
  gated: "the Review group names each gated document",
  gets: "the first load with the drawer open by default from 1280 px reads each route the counted number of times",
  groups:
    "the drawer holds the six groups in order, docked beside the body from 1280 px, an overlay below and a sheet at 767 px and below",
  moves:
    "the Review group's state, Approve and Request changes do not move after a load or a reload",
  noTitles:
    "no element of the drawer's groups carries a title, Release is named by the issue it releases, and Opened by names the agent",
  openedBy: "About gives Opened by with its time",
  openClose:
    "by its button and by Shift+M the drawer opens, closes, resizes and folds its groups, and the page keeps the focus where it was",
  progress: "Children and All issues under it each draw a bar and N of M done",
  refusals: "a refused write opens the shut drawer at its row",
  review:
    "the Review group keeps Approve and Request changes in each approval state, and its chip names the state",
  route:
    "Messages go to says that the claim holder gets its own copy, and with no route and no claim says who gets a person's comment",
  scroll: "after a scroll the drawer's last control stands above the page's floats",
  shiftM:
    "Shift+M is named once in the key list and toggles the drawer, with the focus on Close after a press opens it and back on the opener after Escape",
  stored:
    "from 1280 px the drawer is open on arrival, the reader's close holds across a reload and across issues, and 1279 px arrives shut without writing the choice",
  tidy: "the drawer draws The row you are on once and no heading twice",
  writes: "each drawer control writes and the server holds what it wrote",
  bodyEdges: "at 1280 px beside a 560 px drawer both edges of the body keep 24 px",
  contentsRoom:
    "beside the docked drawer the Contents pane stands only while the body beside it keeps 600 px",
  heldWrite:
    "a Close pressed in the head while the drawer's write is out reads Closing…, and the head sends it once, after that write lands",
  retries:
    "a failed read and a failed unsubscribe each draw their own line with their own Retry, and each Retry does its act again",
} as const;

export function drawer(page: Page): Locator {
  return marginShell(page);
}

export function group(page: Page, id: GroupId): Locator {
  return drawer(page).locator(`#issue-property-group-${id}`);
}

export function groupFold(page: Page, id: GroupId): Locator {
  return group(page, id).locator("h2 button");
}

export function property(page: Page, label: string): Locator {
  return drawer(page).locator(`[data-details-property="${label}"]`);
}

export function drawerGroups(page: Page): Locator {
  return drawer(page).locator('section[id^="issue-property-group-"]');
}

export function phoneSheet(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: "Details" });
}

export async function storedChoice(page: Page): Promise<string | null> {
  return page.evaluate((key) => window.localStorage.getItem(key), DRAWER_KEY);
}

export async function clearStoredChoice(page: Page): Promise<void> {
  await page.evaluate(
    (keys) => {
      for (const key of keys) window.localStorage.removeItem(key);
    },
    [DRAWER_KEY, WIDTH_KEY, FOLDS_KEY]
  );
}

export interface DrawerPlace {
  readonly bodyLeft: number;
  readonly bodyRight: number;
  readonly dialog: boolean;
  readonly docked: boolean;
  readonly inDock: boolean;
  readonly left: number;
  readonly modal: boolean;
  readonly open: boolean;
  readonly position: string;
  readonly right: number;
  readonly top: number;
  readonly width: number;
  readonly window: number;
}

export function drawerPlace(page: Page): Promise<DrawerPlace> {
  return page.evaluate(() => {
    const aside = document.querySelector<HTMLElement>("aside[data-details]");
    const body = document.querySelector<HTMLElement>('[data-testid="issue-column"]');
    const box = aside?.getBoundingClientRect();
    const column = body?.getBoundingClientRect();
    return {
      bodyLeft: Math.round(column?.left ?? -1),
      bodyRight: Math.round(column?.right ?? -1),
      dialog: aside?.getAttribute("role") === "dialog",
      docked: aside?.hasAttribute("data-docked") === true,
      inDock: aside?.closest("[data-details-dock]") !== null && aside !== null,
      left: Math.round(box?.left ?? -1),
      modal: aside?.getAttribute("aria-modal") === "true",
      open: aside !== null && aside !== undefined && !aside.hidden && (box?.width ?? 0) > 0,
      position: aside === null || aside === undefined ? "" : getComputedStyle(aside).position,
      right: Math.round(box?.right ?? -1),
      top: Math.round(box?.top ?? -1),
      width: Math.round(box?.width ?? -1),
      window: window.innerWidth,
    };
  });
}

export function groupTitles(page: Page): Promise<string[]> {
  return drawerGroups(page).evaluateAll((sections) =>
    sections
      .filter((section) => section.getClientRects().length > 0)
      .map((section) => (section.querySelector("h2")?.textContent ?? "").trim())
  );
}

export async function expectFocusOutside(page: Page, what: string): Promise<void> {
  const inside = await drawer(page).evaluate((aside) => aside.contains(document.activeElement));
  expect(inside, `${what}: the focus went into the drawer`).toBe(false);
}

export function focusedName(page: Page): Promise<string> {
  return page.evaluate(() => {
    const active = document.activeElement;
    if (active === null || active === document.body) return "the page's body";
    return (
      active.getAttribute("aria-label") ??
      active.getAttribute("data-testid") ??
      (active.textContent ?? "").trim().slice(0, 60)
    );
  });
}

export async function reachableAt(control: Locator): Promise<{ hit: string; inside: boolean }> {
  return control.evaluate((element) => {
    const box = element.getBoundingClientRect();
    const x = box.left + box.width / 2;
    const y = box.top + box.height / 2;
    const hit = document.elementFromPoint(x, y);
    const name =
      hit === null
        ? `nothing at ${Math.round(x)},${Math.round(y)}`
        : `${hit.tagName.toLowerCase()}${hit.id === "" ? "" : `#${hit.id}`} "${(hit.textContent ?? "").trim().slice(0, 40)}" at ${Math.round(x)},${Math.round(y)}`;
    return { hit: name, inside: hit !== null && (element === hit || element.contains(hit)) };
  });
}

export function titledElements(scope: Locator): Promise<string[]> {
  return scope.evaluate((root) =>
    [...root.querySelectorAll("[title]")].map(
      (element) =>
        `${element.tagName.toLowerCase()} title="${element.getAttribute("title")}" "${(element.textContent ?? "").trim().slice(0, 40)}"`
    )
  );
}

export interface DrawnBox {
  readonly at?: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

export interface WatchedBoxes {
  first(): Promise<Record<string, DrawnBox>>;
  now(): Promise<Record<string, DrawnBox>>;
}

export type WatchedPart = string | { readonly css: string; readonly words: string };

export function watchedLocator(page: Page, part: WatchedPart): Locator {
  return typeof part === "string"
    ? page.locator(part)
    : page.locator(part.css).filter({ hasText: new RegExp(part.words, "u") });
}

export async function watchBoxes(
  page: Page,
  selectors: Readonly<Record<string, WatchedPart>>
): Promise<WatchedBoxes> {
  await page.addInitScript((watched) => {
    const find = (part: WatchedPart) =>
      typeof part === "string"
        ? document.querySelector(part)
        : ([...document.querySelectorAll(part.css)].find((element) =>
            new RegExp(part.words, "u").test((element.textContent ?? "").trim())
          ) ?? null);
    const first: Record<string, { x: number; y: number; width: number; at: number }> = {};
    const start = performance.now();
    const read = () => {
      for (const [name, selector] of Object.entries(watched)) {
        if (first[name] !== undefined) continue;
        const element = find(selector);
        if (element === null || element.getClientRects().length === 0) continue;
        if (!element.checkVisibility({ visibilityProperty: true })) continue;
        const box = element.getBoundingClientRect();
        if (box.width === 0) continue;
        first[name] = {
          at: Math.round(performance.now() - start),
          width: box.width,
          x: box.x + window.scrollX,
          y: box.y + window.scrollY,
        };
      }
      if (Object.keys(first).length < Object.keys(watched).length) requestAnimationFrame(read);
    };
    Reflect.set(window, "__drawerFirstBoxes", first);
    requestAnimationFrame(read);
  }, selectors);
  return {
    first: () =>
      page.evaluate(
        () => (Reflect.get(window, "__drawerFirstBoxes") ?? {}) as Record<string, DrawnBox>
      ),
    now: () =>
      page.evaluate((watched) => {
        const find = (part: WatchedPart) =>
          typeof part === "string"
            ? document.querySelector(part)
            : ([...document.querySelectorAll(part.css)].find((element) =>
                new RegExp(part.words, "u").test((element.textContent ?? "").trim())
              ) ?? null);
        const boxes: Record<string, DrawnBox> = {};
        for (const [name, selector] of Object.entries(watched)) {
          const element = find(selector);
          if (element === null) continue;
          const box = element.getBoundingClientRect();
          boxes[name] = { width: box.width, x: box.x + window.scrollX, y: box.y + window.scrollY };
        }
        return boxes;
      }, selectors),
  };
}

export const agent = {
  actor: { id: "e2e-drawer-writer", kind: "session" as const },
  as: "agent" as const,
};

export const CLAIM_SESSION = "e2e-drawer-claimer";

export const CLAIM_TITLE = "Implementer SDB-1 drawer";

export const SUBSCRIBER_SESSION = "e2e-drawer-subscriber";

export const SUBSCRIBER_TITLE = "Subscriber of the drawer";

export const OPENER_SESSION = "e2e-drawer-opener";

export const OPENER_TITLE = "Planner of the drawer";

export function titleOf(words: string, length: number): string {
  let title = words;
  while (title.length < length) title = `${title} ${words}`;
  return title
    .slice(0, length)
    .replace(/\s+\S*$/u, "")
    .padEnd(length, "x");
}

export const SPEC_WORDS = "The ledger moves first, and the mirror follows it.";

export interface DrawerScene {
  readonly blocked: string;
  readonly blockedTitle: string;
  readonly blockerTitles: readonly string[];
  readonly blockers: readonly string[];
  readonly children: readonly string[];
  readonly issue: string;
  readonly other: string;
  readonly parent: string;
  readonly parentTitle: string;
  readonly project: string;
  readonly pullRequest: string;
  readonly referencing: string;
  readonly spec: string;
  readonly title: string;
}

export async function seedDrawerIssue(): Promise<DrawerScene> {
  const project = "SDB";
  await createProject({ key: project, name: "Drawer" });
  await setLiveSessions([
    { session_id: CLAIM_SESSION, title: CLAIM_TITLE },
    { session_id: SUBSCRIBER_SESSION, title: SUBSCRIBER_TITLE },
    { session_id: OPENER_SESSION, title: OPENER_TITLE },
  ]);
  const title = "The issue the drawer reads";
  const issue = await createIssue(
    {
      force: true,
      project,
      spec: `# The drawer\n\n${SPEC_WORDS}\n\n- [x] The ledger is read\n- [ ] The mirror is written\n`,
      title,
    },
    {
      actor: { id: OPENER_SESSION, kind: "session", origin: { session_title: OPENER_TITLE } },
      as: "agent",
    }
  );
  const parentTitle = titleOf("The parent whose title runs on well past the drawer's room", 200);
  const parent = await createIssue({ force: true, project, title: parentTitle });
  const blockerTitles = ["The first issue it waits on", "The second issue it waits on"];
  const blockers = [];
  for (const blockerTitle of blockerTitles) {
    blockers.push(await createIssue({ force: true, project, title: blockerTitle }));
  }
  const blockedTitle = "The issue that waits on it";
  const blocked = await createIssue({ force: true, project, title: blockedTitle });
  const children = [
    await createIssue({ force: true, parent: issue.key, project, title: "The first child" }),
    await createIssue({ force: true, parent: issue.key, project, title: "The second child" }),
  ];
  await patchIssue(children[0]?.key ?? "", { status: "done" });
  const other = await createIssue({ force: true, project, title: "Another issue of the project" });
  const pullRequest = "https://github.com/acme/drawer/pull/41";
  await patchIssue(issue.key, {
    assignee: READER,
    blocked_by: blockers.map((blocker) => blocker.key),
    due_date: "2026-12-31",
    external_links: [
      { kind: "github_pr", url: pullRequest },
      { kind: "url", url: "https://example.com/drawer-notes" },
    ],
    labels: ["api", "frontend"],
    parent: parent.key,
    priority: 1,
  });
  await patchIssue(blocked.key, { blocked_by: [issue.key] });
  await createIssueArtifact(
    issue.key,
    { content: "# Notes\n\nThe mirror waits.\n", name: "notes.md" },
    agent
  );
  const referencing = await createIssue({ force: true, project, title: "An issue that cites it" });
  await createComment(referencing.key, { body: `This follows dispatch://${issue.key}.` });
  const token = await mintAgentToken("drawer-e2e", READER);
  await claimIssue(issue.key, {
    actor: { id: CLAIM_SESSION, kind: "session", origin: { session_title: CLAIM_TITLE } },
    as: "agent",
    token,
  });
  await setInterests([
    {
      session_id: SUBSCRIBER_SESSION,
      topics: [
        `notifications.dispatch.issue.${issue.key}`,
        `notifications.dispatch.issue.${issue.key}.>`,
      ],
    },
  ]);
  await requestApproval(issue.primary_artifact_id, { summary: "The ledger's order." }, agent);
  await markIssuesRead([
    issue.key,
    parent.key,
    ...blockers.map((blocker) => blocker.key),
    blocked.key,
    other.key,
  ]);
  return {
    blocked: blocked.key,
    blockedTitle,
    blockerTitles,
    blockers: blockers.map((blocker) => blocker.key),
    children: children.map((child) => child.key),
    issue: issue.key,
    other: other.key,
    parent: parent.key,
    parentTitle,
    project,
    pullRequest,
    referencing: referencing.key,
    spec: issue.primary_artifact_id,
    title,
  };
}

export const REVIEW_STATES = [
  "asks the reader",
  "asks another person",
  "stale",
  "changes requested",
  "approved",
  "draft, a request open on another document",
  "draft, no request",
] as const;

export type ReviewState = (typeof REVIEW_STATES)[number];

export interface ReviewScene {
  readonly project: string;
  readonly reviews: Readonly<Record<ReviewState, string>>;
}

async function issueWithSpec(project: string, title: string) {
  const issue = await createIssue({
    force: true,
    project,
    spec: `# ${title}\n\n${SPEC_WORDS}\n`,
    title,
  });
  return { key: issue.key, spec: issue.primary_artifact_id };
}

export async function seedReviewStates(): Promise<ReviewScene> {
  const project = "SDR";
  await createProject({ key: project, name: "Drawer reviews" });
  const reviews: Partial<Record<ReviewState, string>> = {};
  for (const state of REVIEW_STATES) {
    const { key, spec } = await issueWithSpec(project, `Review: ${state}`);
    reviews[state] = key;
    switch (state) {
      case "asks the reader":
        await requestApproval(spec, { summary: "The ledger's order." }, agent);
        break;
      case "asks another person": {
        const requested = await requestApproval(spec, { summary: "The ledger's order." }, agent);
        if (requested.ask === null) throw new Error(`${key}'s approval request opened no ask`);
        await handAskOn(requested.ask.id, "bob");
        break;
      }
      case "stale":
        await reviewArtifact(spec, { state: "approved" }, { login: READER });
        await editArtifact(
          spec,
          { ops: [{ after: "end", markdown: "And the mirror second.\n", op: "insert" }] },
          agent
        );
        break;
      case "changes requested":
        await reviewArtifact(
          spec,
          { reason: "Name the rollback path.", state: "changes_requested" },
          { login: READER }
        );
        break;
      case "approved":
        await reviewArtifact(spec, { state: "approved" }, { login: READER });
        break;
      case "draft, a request open on another document": {
        const notes = await createIssueArtifact(
          key,
          { content: "# Notes\n\nThe mirror waits.\n", name: "notes.md" },
          agent
        );
        await requestApproval(notes.artifact.id, { summary: "The notes." }, agent);
        break;
      }
      case "draft, no request":
        break;
    }
  }
  await markIssuesRead(Object.values(reviews) as string[]);
  return { project, reviews: reviews as Record<ReviewState, string> };
}

export interface GatedScene {
  readonly issue: string;
  readonly project: string;
  readonly unclaimed: string;
}

export async function seedGatedIssue(): Promise<GatedScene> {
  const project = "SDG";
  await createProject({ key: project, name: "Drawer gates" });
  await setGatedSteps(project, ["decisions", "criteria", "spec"]);
  const { key, spec } = await issueWithSpec(project, "The gated issue the drawer reads");
  await requestApproval(spec, { summary: "The ledger's order." }, agent);
  const unclaimed = await createIssue({
    force: true,
    project,
    title: "An issue with no route and no claim",
  });
  await markIssuesRead([key, unclaimed.key]);
  return { issue: key, project, unclaimed: unclaimed.key };
}

export interface ConversationScene {
  readonly comment: string;
  readonly issue: string;
  readonly path: string;
  readonly row: string;
}

export const COMMENTED_WORDS = "The quick brown fox jumps over the lazy dog.";

export async function seedConversation(): Promise<ConversationScene> {
  await createProject({ key: "SDC", name: "Drawer conversation" });
  const issue = await createIssue({
    force: true,
    project: "SDC",
    spec: `:::requirement{#r1}\n${COMMENTED_WORDS}\n:::\n`,
    title: "A spec with a margin thread",
  });
  const comment = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Is the fox brown or red?",
  });
  await createComment(issue.key, { body: "Brown.", reply_to: comment.id }, agent);
  const read = await getIssue(issue.key);
  const slug = read.artifacts?.find((artifact) => artifact.id === read.primary_artifact_id)?.slug;
  if (slug === undefined) throw new Error(`${issue.key} has no spec to open`);
  return {
    comment: comment.id,
    issue: issue.key,
    path: `/issues/${issue.key}/artifacts/${encodeURIComponent(slug)}?mark=${comment.id}`,
    row: `${slug}#b-r1`,
  };
}
