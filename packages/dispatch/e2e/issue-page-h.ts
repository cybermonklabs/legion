import type { Actor } from "@legion/contracts";
import { expect, type Locator, type Page } from "@playwright/test";
import {
  GROUP_LIST_PAGE,
  PHONE_GROUP_LIST_PAGE,
} from "../web/src/features/issue-page/group-list-page";
import {
  PROPERTY_GROUP_NAMES,
  type PropertyGroupName,
} from "../web/src/features/issue-page/page-structure";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import {
  PAGE_SIZE,
  SHOW_MORE,
  showMoreName,
} from "../web/src/features/issue-page/show-more-fixture";
import { setLiveSessions } from "./agents";
import {
  claimIssue,
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createPriority,
  createProject,
  getIssueEvents,
  getMyState,
  handAskOn,
  patchIssue,
  putArchitectureSource,
  putIssueState,
  putProjectDefaultAssignee,
  putStep,
  requestApproval,
  reviewArtifact,
  syncArchitectureSource,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { actionsControl, actionsMenu, issueHeader } from "./issue-page-p";
import { onBody } from "./keyboard-issue";
import { type LegionStateSeed, seedLegionState } from "./legion-state-seed";
import { isLiveSocketUrl } from "./live-socket-watch";

export async function openWholeList(
  list: Locator,
  entries: Locator,
  total: number,
  what: string
): Promise<void> {
  const phone = (list.page().viewportSize()?.width ?? 0) < 768;
  const step = phone ? PHONE_GROUP_LIST_PAGE : GROUP_LIST_PAGE;
  const more = list.getByRole("button", { name: SHOW_MORE });
  let drawn = Math.min(step, total);
  await expect(
    entries,
    `${what} did not draw ${drawn} of its ${total} entries at first`
  ).toHaveCount(drawn);
  while (drawn < total) {
    await expect(more, `${what}'s Show more does not say ${total - drawn} are left`).toHaveText(
      showMoreName(total - drawn)
    );
    await more.click();
    drawn = Math.min(drawn + step, total);
    await expect(entries, `${what}'s Show more did not draw the next entries`).toHaveCount(drawn);
  }
  await expect(more, `${what} draws Show more with every entry drawn`).toHaveCount(0);
}

export function marginSlot(page: Page): Locator {
  return page.getByTestId("issue-margin");
}

export function marginSection(page: Page, section: string): Locator {
  return marginSlot(page).locator(`[data-margin-section="${section}"]`);
}

export function marginSectionDisclosure(page: Page, section: string): Locator {
  return marginSection(page, section).getByRole("button").first();
}

export function propertyGroups(page: Page): Locator {
  return marginSlot(page).getByTestId("issue-property-groups");
}

export function propertyGroup(page: Page, group: PropertyGroupName): Locator {
  return propertyGroups(page).locator(`section#issue-property-group-${group}`);
}

export function propertyGroupHeading(page: Page, group: PropertyGroupName): Locator {
  return propertyGroup(page, group)
    .getByRole("heading", { level: 2 })
    .getByRole("button", { exact: true, name: PROPERTY_GROUP_NAMES[group] });
}

function wholeText(words: string): RegExp {
  return new RegExp(`^\\s*${words.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}\\s*$`);
}

export function detailsRow(page: Page, label: string): Locator {
  return propertyGroups(page)
    .locator("section > dl > div")
    .filter({ has: page.locator("dt", { hasText: wholeText(label) }) });
}

export function rowValue(row: Locator): Locator {
  return row.locator(":scope > dd");
}

export function showAllName(hidden: number, total: number, label: string): string {
  return `+${hidden}, show all ${total} ${label}`;
}

export function countControl(page: Page, label: "collaborators"): Locator {
  const words = PROPERTY_LABELS[label];
  return detailsRow(page, words).getByRole("button", {
    name: new RegExp(`^${words} (${CONTROL_LABELS.count_them}|\\d+)$`),
  });
}

export async function openAgentsFollowing(page: Page): Promise<Locator> {
  await actionsControl(page).click();
  await actionsMenu(page)
    .getByRole("menuitem")
    .filter({ hasText: CONTROL_LABELS.agents_following })
    .click();
  return issueHeader(page)
    .getByTestId("issue-following")
    .getByRole("region", { exact: true, name: "Subscribed agents" });
}

export async function liveUpdateTakesTheParentLink(
  page: Page,
  key: string,
  parent: string
): Promise<void> {
  const parentLink = detailsRow(page, PROPERTY_LABELS.parent).getByRole("link", {
    exact: true,
    name: parent,
  });
  await parentLink.evaluate((link) => (link as HTMLElement).focus({ preventScroll: true }));
  await expect(parentLink, "the parent's link in Details took no focus").toBeFocused();
  await patchIssue(key, { parent: null });
  await expect(parentLink, "a cleared parent still draws the parent's link").toHaveCount(0);
  await expect
    .poll(() => onBody(page), "the parent's link went and the focus did not fall to the body")
    .toBe(true);
}

export async function expectOneLineBetweenBlocks(page: Page, where: string): Promise<void> {
  const list = page.locator("aside[data-details] [data-testid='issue-property-groups']");
  const read = await list.evaluate((details) => {
    const across = details.getBoundingClientRect().width;
    const lines = new Map<number, string>();
    const nameOf = (element: HTMLElement) =>
      `${element.tagName.toLowerCase()}${element.dataset.testid === undefined ? "" : `[${element.dataset.testid}]`}`;
    const fields = "input, textarea, select, button, a, [role='combobox']";
    for (const element of details.querySelectorAll<HTMLElement>("*")) {
      if (!element.checkVisibility({ visibilityProperty: true })) continue;
      if (element.matches(fields)) continue;
      const box = element.getBoundingClientRect();
      if (box.width < across / 2) continue;
      const style = getComputedStyle(element);
      if (style.borderTopStyle !== "none" && Number.parseFloat(style.borderTopWidth) > 0) {
        lines.set(Math.round(box.top), `top of ${nameOf(element)}`);
      }
      if (style.borderBottomStyle !== "none" && Number.parseFloat(style.borderBottomWidth) > 0) {
        lines.set(Math.round(box.bottom), `bottom of ${nameOf(element)}`);
      }
    }
    const words: DOMRect[] = [];
    const range = document.createRange();
    const texts = document.createTreeWalker(details, NodeFilter.SHOW_TEXT);
    for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
      const parent = text.parentElement;
      if ((text.textContent ?? "").trim() === "" || parent === null) continue;
      if (!parent.checkVisibility({ visibilityProperty: true })) continue;
      range.selectNodeContents(text);
      words.push(...[...range.getClientRects()].filter((line) => line.height > 0));
    }
    for (const field of details.querySelectorAll<HTMLElement>("input, textarea, select")) {
      if (field.checkVisibility({ visibilityProperty: true })) {
        words.push(field.getBoundingClientRect());
      }
    }
    const sorted = [...lines.keys()].sort((a, b) => a - b);
    const empty: string[] = [];
    for (let at = 1; at < sorted.length; at += 1) {
      const top = sorted[at - 1] ?? 0;
      const bottom = sorted[at] ?? 0;
      const between = words.some((line) => {
        const middle = (line.top + line.bottom) / 2;
        return middle > top && middle < bottom;
      });
      if (!between) {
        empty.push(
          `${bottom - top} px with no words between the ${lines.get(top)} at ${top} and the ${lines.get(bottom)} at ${bottom}`
        );
      }
    }
    return { empty, lines: sorted.length };
  });
  expect(read.lines, `Details' list draws fewer than two lines across it ${where}`).toBeGreaterThan(
    1
  );
  expect(read.empty, `Details draws two lines with nothing between them ${where}`).toEqual([]);
}

export function pinsList(page: Page): Locator {
  return page.getByTestId("issue-pins");
}

export function filesControl(page: Page): Locator {
  return detailsRow(page, PROPERTY_LABELS.files).getByRole("button", {
    name: new RegExp(`^${PROPERTY_LABELS.files} \\d+$`),
  });
}

export function filesList(page: Page): Locator {
  return marginSlot(page).getByTestId("issue-files");
}

export async function openFilesList(page: Page): Promise<Locator> {
  const control = filesControl(page);
  await expect(control, "Details draws no count of the files and documents").toBeVisible();
  if ((await control.getAttribute("aria-expanded")) !== "true") await control.click();
  await expect(filesList(page), "the count of the files opened no list").toBeVisible();
  return filesList(page);
}

export const PROJECT = "DET";
export const REPOSITORY = "acme/details-of-rows";
const ARCHITECTURE_REPO = "acme/details-architecture";
export const PULL_NUMBER = 11;
export const OTHER_LINK = `https://github.com/${REPOSITORY}/issues/7`;
export const COMPONENT_TITLE = "Details panel";
export const PLANNER = "details-planner";
export const PLANNER_TITLE = "Planner (details)";
const planner: Actor = { id: PLANNER, kind: "session", origin: { session_title: PLANNER_TITLE } };
export const asPlanner = { actor: planner, as: "agent" as const };
export const PRIORITY_TITLE = "Details hold every property";
export const TWENTY_LABELS = Array.from(
  { length: 20 },
  (_, index) => `label-${String(index + 1).padStart(2, "0")}`
);
export const UNPINNED_COMMENT = "An unpinned comment of ONE, which Details never draws.";
export const QUESTION = "Which width does Details open at?";
export const PINNED_FIRST_LINE = "The pinned comment's first line.";
export const CHANGES_REASON = "Name the limits";
export const ONE_PAST_PAGE = PAGE_SIZE + 1;

export interface DetailsSeed {
  readonly keys: {
    readonly blocks: readonly string[];
    readonly one: string;
    readonly parent: string;
    readonly three: string;
    readonly two: string;
  };
  readonly pinnedCommentId: string;
  readonly priorityId: string;
  readonly titles: { readonly blocks: readonly string[]; readonly three: string };
}

export async function seedDetailsIssue(): Promise<DetailsSeed> {
  await createProject({ key: PROJECT, name: "Details" });
  await putProjectDefaultAssignee(PROJECT, { assignee: "alice" }, { as: "user", login: "alice" });
  await seedFakeGithub({
    [ARCHITECTURE_REPO]: {
      contents: "read",
      files: { "panel.md": `---\ntitle: ${COMPONENT_TITLE}\n---\nThe panel of properties.\n` },
      installation_id: 411,
    },
    [REPOSITORY]: {
      contents: "read",
      installation_id: 412,
      pull_requests: "read",
      pulls: { [PULL_NUMBER]: { head_sha: "a".repeat(40), state: "open", title: "ONE's work" } },
    },
  });
  await putArchitectureSource(PROJECT, { branch: "main", repo: ARCHITECTURE_REPO });
  const source = await syncArchitectureSource(PROJECT, ARCHITECTURE_REPO);
  if (source.last_error !== null) {
    throw new Error(`the component model did not import: ${source.last_error}`);
  }
  await setLiveSessions([{ session_id: PLANNER, title: PLANNER_TITLE }]);

  const parent = await createIssue({ force: true, project: PROJECT, title: "ONE sits under it" });
  const three = await createIssue({
    force: true,
    project: PROJECT,
    spec: "THREE's spec, which bob sends back.",
    title: "THREE is what ONE waits on",
  });
  await reviewArtifact(
    three.primary_artifact_id ?? "",
    { reason: CHANGES_REASON, state: "changes_requested" },
    { login: "bob" }
  );
  const priority = await createPriority({ owner: "alice", title: PRIORITY_TITLE });

  const one = await createIssue({
    force: true,
    parent: parent.key,
    project: PROJECT,
    spec: "ONE's spec, which waits on bob's approval.\n\n- [x] Read it.\n- [ ] Approve it.\n",
    title: "ONE holds every property Details draws",
  });
  await patchIssue(one.key, {
    advances: [priority.id],
    assignee: "alice",
    blocked_by: [three.key],
    components: { ids: ["panel"], mode: "explicit" },
    external_links: [
      { kind: "github_pr", url: `https://github.com/${REPOSITORY}/pull/${PULL_NUMBER}` },
      { kind: "github_issue", url: OTHER_LINK },
    ],
    labels: [...TWENTY_LABELS],
    repo: REPOSITORY,
    route: "role:architect",
  });
  await claimIssue(one.key, asPlanner);
  for (let index = 1; index < ONE_PAST_PAGE; index += 1) {
    await createIssueArtifact(one.key, {
      content: `Notes ${index} of ONE.\n`,
      name: `notes-${String(index).padStart(2, "0")}.md`,
    });
  }
  const blocks: string[] = [];
  const blockTitles: string[] = [];
  for (let index = 1; index <= ONE_PAST_PAGE; index += 1) {
    const waiter = await createIssue({
      blocked_by: [one.key],
      force: true,
      project: PROJECT,
      title: `Waits on ONE (${index})`,
    });
    blocks.push(waiter.key);
    blockTitles.push(waiter.title);
  }
  const requested = await requestApproval(
    one.primary_artifact_id ?? "",
    { summary: "Read it back." },
    asPlanner
  );
  if (requested.ask === null) throw new Error("ONE's approval request opened no ask");
  await handAskOn(requested.ask.id, "bob");
  await createComment(one.key, { body: UNPINNED_COMMENT });
  await createAsk(one.key, { question: QUESTION }, asPlanner);
  const pinned = await createComment(one.key, {
    body: "**The pinned** comment's first line.\nIts second line, which Pinned does not draw.",
  });
  const events = await getIssueEvents(one.key);
  const event = events[0];
  if (event === undefined) throw new Error(`${one.key} has no event to pin`);
  const state = (await getMyState("alice"))[one.key];
  await putIssueState(
    one.key,
    {
      dismissed: [`pinned_items:comment:${pinned.id}`, `pinned_items:event:${event.id}`],
      seq: (state?.seq ?? 0) + 1,
    },
    { login: "alice" }
  );

  const two = await createIssue({
    force: true,
    project: PROJECT,
    spec: "TWO's spec, which waits on alice's approval.",
    title: "TWO holds nothing yet",
    unassigned: true,
  });
  await requestApproval(two.primary_artifact_id ?? "", { summary: "Read it." }, asPlanner);

  return {
    keys: { blocks, one: one.key, parent: parent.key, three: three.key, two: two.key },
    pinnedCommentId: pinned.id,
    priorityId: priority.id,
    titles: { blocks: blockTitles, three: three.title },
  };
}

export const LEGION_PROJECT = "LGN";
export const NO_DAEMON_PROJECT = "QUIET";

export const RUN_AGENT = "legion-lgn-one-implementer";

export const IMPLEMENTING: LegionStateSeed = {
  claims: { architect: "working", implementer: "working", planner: "queued", tester: "idle" },
  phase: "implementing",
  slot: 0,
};

export interface LegionBlockSeed {
  readonly askId: string;
  readonly document: { readonly id: string; readonly slug: string };
  readonly keys: {
    readonly one: string;
    readonly two: string;
    readonly quiet: string;
  };
}

export async function seedLegionBlock(): Promise<LegionBlockSeed> {
  await createProject({ key: LEGION_PROJECT, name: "Legion block" });
  await createProject({ key: NO_DAEMON_PROJECT, name: "No daemon" });
  const one = await createIssue({
    force: true,
    project: LEGION_PROJECT,
    title: "ONE is where Legion stands",
  });
  const two = await createIssue({
    force: true,
    project: LEGION_PROJECT,
    title: "TWO is not in Legion yet",
  });
  const quiet = await createIssue({
    force: true,
    project: NO_DAEMON_PROJECT,
    title: "QUIET's project names no daemon",
  });
  const ask = await createAsk(one.key, { question: "Which gate opens first?" });
  const document = await createIssueArtifact(one.key, {
    content: "The design ONE's gate waits on.\n",
    name: "design.md",
  });
  await putStep(one.key, crypto.randomUUID(), {
    agent: RUN_AGENT,
    generation: 1,
    kind: "step",
    model: "anthropic/claude-opus-5",
    role: "implementer",
    started_at: new Date(Date.now() - 60_000).toISOString(),
    step: 2,
    task: "default",
    type: "implementation",
  });
  await createHandoff(one.key, "implement", { head: "ONE's implement handoff" });
  await seedLegionState(one.key, { claims: { planner: "working" }, phase: "planning" });
  await seedLegionState(one.key, IMPLEMENTING);
  return {
    askId: ask.id,
    document: { id: document.artifact.id, slug: document.artifact.slug },
    keys: { one: one.key, quiet: quiet.key, two: two.key },
  };
}

export function legionBlock(page: Page): Locator {
  return marginSlot(page).getByRole("region", {
    exact: true,
    name: CONTROL_LABELS.legion.heading,
  });
}

export function legionLine(page: Page, line: "phase" | "place" | "read"): Locator {
  return legionBlock(page).locator(`[data-legion-line="${line}"]`);
}

export interface LiveLegion {
  readonly subscribed: string[];
  readonly unsubscribed: string[];
  readonly answered: string[];
  refuse: boolean;
}

export async function routeLiveLegion(page: Page): Promise<LiveLegion> {
  const live: LiveLegion = { answered: [], refuse: false, subscribed: [], unsubscribed: [] };
  const read = (message: string | Buffer) =>
    JSON.parse(String(message)) as {
      readonly sub?: string;
      readonly type?: string;
      readonly view?: { readonly issue?: string; readonly kind?: string };
    };
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    const server = route.connectToServer();
    const issues = new Map<string, string>();
    route.onMessage((message) => {
      const frame = read(message);
      if (frame.type === "subscribe" && frame.view?.kind === "legion_issue" && frame.sub) {
        const issue = frame.view.issue ?? "";
        live.subscribed.push(issue);
        issues.set(frame.sub, issue);
        if (live.refuse) {
          route.send(
            JSON.stringify({
              code: "INTERNAL",
              message: "the Legion state could not be read",
              sub: frame.sub,
              type: "error",
            })
          );
          return;
        }
      }
      const unsubscribed = frame.type === "unsubscribe" ? issues.get(frame.sub ?? "") : undefined;
      if (unsubscribed !== undefined) live.unsubscribed.push(unsubscribed);
      server.send(message);
    });
    server.onMessage((message) => {
      const frame = read(message);
      const answered = frame.type === "snapshot" ? issues.get(frame.sub ?? "") : undefined;
      if (answered !== undefined) live.answered.push(answered);
      route.send(message);
    });
  });
  return live;
}
