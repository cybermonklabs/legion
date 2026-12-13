import { ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS } from "@legion/contracts";
import type { Route } from "@playwright/test";
import type { IssueClaim } from "../web/src/api/types";
import { RELATED_DEBOUNCE_MS } from "../web/src/features/issue/related-timing";
import { shortDay } from "../web/src/features/issue-page/node-time";
import {
  CONTROL_LABELS,
  DECISIONS_WORDS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { statusText } from "../web/src/features/project/board-model";
import { relativeTimeLabel } from "../web/src/features/refs/relative-time";
import { getUnsubscribeCalls, setInterests, setLiveSessions, setSessionLastSeen, setSessionState } from "./agents";
import {
  claimIssue,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getIssue,
  getIssueDecisions,
  getIssueEvents,
  getMyState,
  patchIssue,
  putIssueRoleHolders,
  putProjectDefaultRepository,
  putStep,
  recordCheckResult,
  releaseClaim,
  retractCheckResult,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { domainObject, holdNativeFrame, nativeFrame } from "./foundation-board-transition";
import { DECISION_TRANSITIONS } from "./foundation-transition-data";
import { seedOutlineStanding } from "./outline-row-seed";
import { compareTimestamps } from "../web/src/lib/timestamps";
import {
  type HeaderScenario,
  type HeaderReading,
  type HeaderSurface,
  type HeaderWrite,
  type OriginalValueField,
  type OriginalValueScenario,
  readHeaderSurface,
  readOriginalValueSurface,
} from "./foundation-state-driver";
import { tabTo } from "./foundation-tooltip-driver";
import { asSession, OTHER_SESSION, sessionActor, THREAD_SESSION } from "./inbox-threads";
import { issueDetailsRow, openIssueDetails } from "./issue-details";
import { gotoIssue, openDetails } from "./issue-page";
import { openPreset } from "./issue-page-i";
import { composerTarget } from "./issue-page-l";
import { historyItem, historyPanel } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { decisionsPart } from "./issue-page-q";
import { pendingWrites } from "./keyed-writes";
import { expect, type Locator, type Page } from "./test";

const PROJECT = "HIRC";
const REFUSED = "foundation header write refused";
const PIN_NAME = /^(?:Pin|Unpin)$/u;
const SESSION = "Release bot";
const HANDOFF_LINE = "recorded the implementer handoff, version 1";
const TURN_WORDS = "The history turn keeps its byline in place.";
const RELATED_TITLE = "Astrolabe drift spoils the mooring calibration";
const CHECK_PASSED = "The header check keeps its standing in place.";
const CHECK_RETRACTED = "A retracted header result keeps its byline in place.";
const RETRACTION = "The run was against the wrong branch.";
const REPOSITORY = "legion/header-records";
const HEAD_SHA = "2".repeat(40);

async function recordIssue(title: string, spec?: string) {
  await createProject({ key: PROJECT, name: "Header issue records" });
  return createIssue({ project: PROJECT, title, ...(spec === undefined ? {} : { spec }) });
}

async function freshClock(page: Page): Promise<void> {
  await page.clock.setFixedTime(new Date());
}

async function issueEvent(key: string, type: string) {
  const event = (await getIssueEvents(key, { limit: 100 })).find((each) => each.type === type);
  if (event === undefined) throw new Error(`${key} recorded no ${type}`);
  return event;
}

/** Each run seeds its own rows, so a recorded instant is replaced by one token at base and head. */
async function timeAliases(
  entries: readonly (readonly [Locator, string])[]
): Promise<Record<string, string>> {
  const aliases: Record<string, string> = {};
  for (const [time, token] of entries) {
    const at = await time.getAttribute("datetime");
    if (at === null) throw new Error(`${token}: the drawn time carries no datetime`);
    aliases[at] = token;
  }
  return aliases;
}

/** The whole instant a tooltip-free surface draws after its relative time, in the page's locale. */
async function fullTimeFact(page: Page, time: Locator): Promise<string> {
  const at = await time.getAttribute("datetime");
  if (at === null) throw new Error("The history time carries no datetime");
  const full = await page.evaluate((value) => new Date(value).toLocaleString(), at);
  return `Time ${full}`;
}

function rowHeader(root: Locator): Locator {
  return root.locator(".design-row").first();
}

function attribution(header: Locator): Locator {
  return header.locator(':scope > [data-row-part="attribution"]');
}

function pinWrite(page: Page, pin: Locator, key: string, item: string): HeaderWrite {
  const changes = pendingWrites(page);
  const marker = `pinned_items:${item}`;
  return {
    completion: "mounted",
    pattern: `**/api/v1/me/issues/${key}/state`,
    method: "PUT",
    start: () => pin.click(),
    pending: async () => {
      await expect(pin).toHaveAttribute("aria-pressed", "true");
      await expect(changes).toContainText("Saving 1 change…");
    },
    failed: async () => {
      await expect(changes).toContainText(REFUSED);
      await expect(changes.getByRole("button", { name: "Retry", exact: true })).toBeVisible();
      expect((await getMyState())[key]?.dismissed ?? []).not.toContain(marker);
    },
    retry: () => changes.getByRole("button", { name: "Retry", exact: true }).click(),
    done: async () => {
      await expect(changes).toHaveCount(0);
      await expect(pin).toHaveAttribute("aria-pressed", "true");
      await expect.poll(async () => (await getMyState())[key]?.dismissed ?? []).toContain(marker);
    },
  };
}

/** On the tooltip-free issue page the Pin's name is drawn as its own fact and describes it. */
async function expectPinFact(root: Locator, pin: Locator): Promise<void> {
  const fact = root.locator("[data-pin-fact]");
  await expect(fact).toHaveCount(1);
  const id = await fact.getAttribute("id");
  if (id === null) throw new Error("The Pin's fact has no id");
  await expect(pin).toHaveAttribute("aria-describedby", id);
  await expect(fact).toHaveText((await pin.getAttribute("aria-label")) ?? "");
}

async function openHistory(page: Page, key: string): Promise<void> {
  await withIssuePage(page.context(), "alice");
  await freshClock(page);
  await gotoIssue(page, `/issues/${key}/activity`);
  await openDetails(page);
  await expect(historyPanel(page)).toBeVisible();
}

async function collaboratorSeed(): Promise<string> {
  const issue = await recordIssue("Collaborator header row");
  await patchIssue(issue.key, { assignee: "alice" });
  await createComment(issue.key, { body: "Bob worked this issue." }, { login: "bob" });
  return issue.key;
}

async function childSeed() {
  await setLiveSessions([THREAD_SESSION]);
  const parent = await recordIssue("Parent of the header child");
  const child = await createIssue({
    project: PROJECT,
    parent: parent.key,
    title: "Header child keeps its places",
  });
  await claimIssue(child.key, asSession());
  const summary = (await getIssue(parent.key)).children?.find((each) => each.key === child.key);
  if (summary === undefined) throw new Error(`${parent.key} lists no child ${child.key}`);
  return { parent, child, summary };
}

async function verificationSeed() {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: PROJECT, name: "Header issue records" });
  await putProjectDefaultRepository(PROJECT, REPOSITORY);
  const issue = await createIssue({
    project: PROJECT,
    spec: ":::requirement{#r1}\nEvery header check holds its place.\n:::\n",
    title: "Verification header rows",
  });
  await putIssueRoleHolders(issue.key, [{ role: "tester", session: THREAD_SESSION.session_id }]);
  await seedFakeGithub({
    [REPOSITORY]: {
      commit_pulls: { [HEAD_SHA]: [7] },
      contents: "read",
      installation_id: 257,
      pull_requests: "read",
      pulls: { "7": { head_sha: HEAD_SHA, state: "open", title: `${issue.key} the header rows` } },
    },
  });
  const serves = `dispatch://${issue.key}/spec#b-r1`;
  await createIssueArtifact(issue.key, {
    content: [
      `How ${issue.key} is proved.`,
      "",
      `:::check{#c-passed serves="${serves}" surface="cli" run="bun test web/src" negative_control="Record no pass and none stands."}`,
      CHECK_PASSED,
      ":::",
      "",
      `:::check{#c-retracted serves="${serves}" surface="cli" run="bun test web/src" negative_control="Leave the pass alone and it stands."}`,
      CHECK_RETRACTED,
      ":::",
      "",
    ].join("\n"),
    name: "verification.md",
  });
  const tester = asSession();
  await recordCheckResult(
    issue.key,
    {
      check: "c-passed",
      commit: HEAD_SHA,
      negative_control: "Recorded nothing and no pass stood.",
      observed: "1 passed",
      role: "tester",
      verdict: "pass",
    },
    tester
  );
  const retracted = await recordCheckResult(
    issue.key,
    {
      check: "c-retracted",
      commit: HEAD_SHA,
      negative_control: "Left the pass unretracted and it stood.",
      observed: "1 passed",
      role: "tester",
      verdict: "pass",
    },
    tester
  );
  await retractCheckResult(retracted.result.id, { reason: RETRACTION }, tester);
  return issue;
}

export const scenarios: readonly HeaderScenario[] = [
  {
    key: "features/activity/ActivityTab.tsx::ActivityTab",
    completion: { mode: "mounted", anchor: "features/activity/ActivityTab.tsx::ActivityTab" },
    async mount(page, _width, mode) {
      const issue = await recordIssue("Activity header pin");
      await patchIssue(issue.key, { status: "in_progress" });
      const event = await issueEvent(issue.key, "issue.updated");
      await freshClock(page);
      await page.goto(`/issues/${issue.key}/activity`);
      const root = page
        .getByRole("list", { name: "Issue activity" })
        .locator(`li[data-event-seq="${event.seq}"]`);
      await expect(root).toBeVisible();
      const pin = root.getByRole("button", { name: PIN_NAME });
      const aliases = await timeAliases([[root.locator("time"), "{activity-at}"]]);
      const line = root.locator(":scope > span").nth(1);
      const base: HeaderSurface = {
        root,
        header: root,
        title: line,
        firstControl: pin,
        fields: [
          {
            id: "author",
            place: "who",
            locator: root.locator(":scope > span").first().getByText("alice", { exact: true }),
            expected: "alice",
          },
          { id: "at", place: "time", locator: root.locator("time"), expected: "just now" },
          { id: "line", place: "issue", locator: line, expected: "updated the issue" },
          { id: "pin", place: "actions", locator: pin, expected: "" },
        ],
      };
      if (mode === "base") return { ...base, base, aliases };
      const header = rowHeader(root);
      const author = attribution(header).getByText("alice", { exact: true });
      const words = header.locator(':scope > [data-row-part="words"]');
      return {
        root,
        header,
        title: words,
        firstControl: author,
        fields: [
          { id: "author", place: "who", locator: author, expected: "alice" },
          { id: "at", place: "time", locator: attribution(header).locator("time"), expected: "just now" },
          { id: "line", place: "issue", locator: words, expected: "updated the issue" },
          { id: "pin", place: "actions", locator: pin, expected: "" },
        ],
        base,
        aliases,
        write: pinWrite(page, pin, issue.key, `event:${event.id}`),
      };
    },
  },
  {
    key: "features/issue-map/IssueMap.tsx::MapCard",
    async mount(page, _width, mode) {
      const { parent, child, summary } = await childSeed();
      await freshClock(page);
      await page.goto(`/issues/${parent.key}/children`);
      const root = page.getByTestId("issue-map").locator(`[data-map-card="${child.key}"]`);
      await expect(root).toBeVisible();
      const done = `${summary.subtree_done} of ${summary.subtree_total} done`;
      const aliases = await timeAliases([[root.locator("time"), "{child-active-at}"]]);
      const parts = root.locator(":scope > span");
      const facts = parts.nth(2).locator(":scope > span");
      const base: HeaderSurface = {
        root,
        header: root,
        title: parts.nth(1),
        firstControl: root,
        fields: [
          { id: "key", place: "issue", locator: parts.nth(0).locator(":scope > span").first(), expected: child.key },
          { id: "title", place: "issue", locator: parts.nth(1), expected: child.title },
          { id: "status", place: "status", locator: facts.nth(0), expected: statusText(summary.status) },
          { id: "subtree", place: "status", locator: facts.nth(1), expected: done },
          { id: "claim", place: "who", locator: root.getByText(SESSION, { exact: true }), expected: SESSION },
          { id: "active-at", place: "time", locator: root.locator("time"), expected: "just now" },
        ],
      };
      if (mode === "base") return { ...base, base, aliases };
      const header = rowHeader(root);
      const words = header.locator(':scope > [data-row-part="words"] > span');
      const status = header.locator(':scope > [data-row-part="status"] > span');
      return {
        root,
        header,
        title: words.nth(1),
        firstControl: root,
        fields: [
          { id: "key", place: "issue", locator: words.nth(0), expected: child.key },
          { id: "title", place: "issue", locator: words.nth(1), expected: child.title },
          { id: "status", place: "status", locator: status.nth(0), expected: statusText(summary.status) },
          { id: "subtree", place: "status", locator: status.nth(1), expected: done },
          { id: "claim", place: "who", locator: attribution(header).getByText(SESSION, { exact: true }), expected: SESSION },
          { id: "active-at", place: "time", locator: attribution(header).locator("time"), expected: "just now" },
        ],
        base,
        aliases,
      };
    },
  },
  {
    key: "features/issue-page/IssueCollaboratorList.tsx::Row",
    baseKeys: ["features/issue-page/IssueCollaboratorList.tsx::IssueCollaboratorList"],
    async mount(page, _width, mode) {
      const key = await collaboratorSeed();
      await withIssuePage(page.context(), "alice");
      await freshClock(page);
      await gotoIssue(page, `/issues/${key}/collaborators`);
      const people = page
        .getByRole("region", { name: "Collaborators", exact: true })
        .getByRole("region", { name: CONTROL_LABELS.collaborators_people, exact: true });
      const root = people.getByRole("listitem").filter({ hasText: "bob" });
      await expect(root).toBeVisible();
      const name = root.locator("[data-collaborator]");
      const aliases = await timeAliases([[root.locator("time").first(), "{bob-worked-at}"]]);
      const reasons = CONTROL_LABELS.collaborator_reasons.posted;
      const base: HeaderSurface = {
        root,
        header: root,
        title: name,
        firstControl: null,
        fields: [
          { id: "name", place: "who", locator: name, expected: "bob" },
          { id: "worked-at", place: "time", locator: root.locator("time").first(), expected: "just now" },
          { id: "reasons", place: "status", locator: name.locator("xpath=following-sibling::div[1]/span[1]"), expected: reasons },
        ],
      };
      if (mode === "base") return { ...base, base, aliases };
      const header = rowHeader(root);
      const time = attribution(header).locator("time");
      return {
        root,
        header,
        title: name,
        firstControl: null,
        fields: [
          { id: "name", place: "who", locator: name, expected: "bob" },
          { id: "worked-at", place: "time", locator: time, expected: "just now" },
          { id: "reasons", place: "status", locator: header.locator(':scope > [data-row-part="status"]'), expected: reasons },
          { id: "time-fact", place: "content", locator: root.locator("[data-timestamp-fact]"), expected: await fullTimeFact(page, time) },
        ],
        base,
        aliases,
      };
    },
  },
  {
    key: "features/issue-page/decisions-filter/DecisionsRow.tsx::DecisionsRow",
    completion: { mode: "transition", anchor: "features/issue-page/decisions-filter/DecisionsRow.tsx::DecisionsRow" },
    nativeCases: DECISION_TRANSITIONS.map((entry) => ({
      id: entry.tuple.host, widths: entry.widths,
      completion: { mode: "transition", anchor: "features/issue-page/decisions-filter/DecisionsRow.tsx::DecisionsRow", transition: entry.tuple },
    })),
    baseKeys: [],
    async mount(page, _width, _mode, run) {
      const seeded = await seedOutlineStanding();
      const writer = { as: "agent" as const, actor: { id: "session-architect", kind: "session" as const, origin: { session_title: "Architect" } } };
      await editArtifact(seeded.specId, { ops: [{ op: "replace", find: "The decision second.", with: "The decision second before review." }] }, writer);
      await editArtifact(seeded.specId, { ops: [{ op: "replace", find: "The decision second before review.", with: "The decision second." }] }, writer);
      const entries = (await getIssueDecisions(seeded.key)).entries ?? [];
      const newer = entries.find((entry) => entry.document?.block_id === "second");
      if (newer?.changed_at == null) throw new Error("The rich second decision has no actual node time");
      const selected = DECISION_TRANSITIONS.find((entry) => entry.tuple.host === run?.caseId);
      if (selected === undefined) throw new Error("Keep requires its explicit source-bound Decisions tuple");
      const newerId = blockNodeId(seeded.slug, "second");
      const olderId = blockNodeId(seeded.slug, "first");
      await withIssuePage(page.context(), "alice");
      await freshClock(page);
      await openPreset(page, seeded.key, "decisions");
      const body = page.locator("[data-decisions-body]");
      const review = decisionsPart(page, "review");
      const yours = decisionsPart(page, "yours");
      const root = body.locator(`[data-node-row][data-node-id="${newerId}"]`);
      const survivor = review.locator(`[data-node-row][data-node-id="${olderId}"]`);
      const outside = body.locator(`[data-decisions-part="open_questions"] [data-node-row][data-node-id="${seeded.open}"]`);
      await expect(root).toBeVisible();
      await expect(survivor).toBeVisible();
      await tabTo(page, outside, "Keep geometry witness: native tree entry");
      const rows = body.getByRole("treeitem");
      for (let index = 0; index < await rows.count(); index++) {
        if (await root.evaluate((node) => node === document.activeElement)) break;
        await page.keyboard.press("ArrowDown");
      }
      await expect(root, "Keep geometry witness restores canonical subject focus without a write").toBeFocused();
      const header = root.locator(":scope > .design-row");
      const keep = root.locator('button[data-row-action="keep"]');
      const change = root.locator('button[data-row-action="change"]');
      const title = header.locator('[data-row-part="words"] [data-node-words]');
      await expect(title).toHaveText("The decision second.");
      await expect(root.locator("[data-node-unsure]")).toHaveText(CONTROL_LABELS.unsure);
      await expect(root.locator("[data-decision-statement]")).toHaveCount(3);
      const time = attribution(header).locator("[data-node-byline] time");
      const beforeYours = await yours.locator("[data-node-row]").evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-node-id")));
      expect(await review.locator("[data-node-row]").evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-node-id")))).toEqual([newerId, olderId]);
      expect(beforeYours.length, "Keep retains the original populated Yours prefix").toBeGreaterThanOrEqual(3);
      const openHeading = body.getByRole("heading", { name: /^Open questions\b/u });
      const reviewHeading = body.getByRole("heading", { name: /^Review\b/u });
      const openFrame = await nativeFrame(openHeading);
      const questionFrame = await nativeFrame(outside);
      const reviewFrame = await nativeFrame(reviewHeading);
      const bodyFrame = await nativeFrame(body);
      const main = page.getByRole("main");
      const mainFrame = await nativeFrame(main);
      const g1 = questionFrame.unscrolled.y - openFrame.unscrolled.y - openFrame.unscrolled.height;
      const g2 = reviewFrame.unscrolled.y - questionFrame.unscrolled.y - questionFrame.unscrolled.height;
      expect(Math.abs(openFrame.box.height - reviewFrame.box.height), "Keep headed groups share the source heading layout").toBeLessThanOrEqual(1);
      const fields = (done: boolean) => [
        { id: "words", place: "issue" as const, locator: title, expected: "The decision second." },
        { id: "state", place: "status" as const, locator: header.locator('[data-row-part="status"] [data-node-state]'), expected: done ? /Kept by alice/u : NODE_STATE_WORDS.decision.waiting_review },
        { id: "kind", place: "kind" as const, locator: attribution(header).locator("[data-node-tag]"), expected: NODE_TYPE_NAMES.decision },
        { id: "author", place: "who" as const, locator: attribution(header).locator("[data-node-author]"), expected: "Architect" },
        { id: "changed-at", place: "time" as const, locator: time, expected: shortDay(newer.changed_at) },
        { id: "unsure", place: "status" as const, locator: root.locator("[data-node-unsure]"), expected: CONTROL_LABELS.unsure },
        ...["s1", "s2", "s3"].map((id) => ({
          id: `informs-${id}`, place: "content" as const,
          locator: root.locator(`[data-decision-statement="${blockNodeId(seeded.slug, id)}"]`),
          expected: `The page draws ${id}. It draws nothing else.`,
        })),
        { id: "conversation", place: "content" as const, locator: root.locator("[data-entry-link]"), expected: `${DECISIONS_WORDS.in_conversation} ›` },
      ];
      const baseSurface = { root, header, title, firstControl: root };
      return {
        ...baseSurface, fields: fields(false),
        aliases: await timeAliases([[time, "{decision-at}"]]),
        write: {
          completion: "transition", tuple: selected.tuple,
          subject: {
            id: newer.ref, surface: { id: `Issue ${seeded.key}/whole Decisions tree and foot`, root: body },
            cards: body.getByRole("treeitem").filter({ hasText: /The decision second\./u }),
            identity: { locator: root, attribute: "data-node-id", expected: newerId },
            facts: { subject: newer, originalEntries: entries, beforeYours, openQuestion: seeded.open, review: [newerId, olderId], operation: "Keep", canonicalFocus: newerId, disclosure: "subject-focused-unpinned", allocatedFrame: bodyFrame, pointer: bodyFrame.inputs.pointer },
          },
          request: { path: `/api/v1/artifacts/${seeded.specId}/blocks/second/keep`, route: /\/api\/v1\/artifacts\/[^/]+\/blocks\/[^/]+\/keep(?:\?.*)?$/u, body: { text_sha256: newer.text_sha256 } },
          pattern: "**/artifacts/*/blocks/*/keep", method: "POST",
          surface: (checkpoint) => ({ ...baseSurface, fields: fields(checkpoint === "done") }),
          placement: async (checkpoint, idle) => {
            await holdNativeFrame(main, mainFrame, "Keep independent host chrome", false);
            await holdNativeFrame(body, bodyFrame, "Keep Decisions section origin and horizontal edges", false);
            await holdNativeFrame(openHeading, openFrame, "Keep unchanged Open questions heading");
            const question = await holdNativeFrame(outside, questionFrame, "Keep unchanged q-open reference");
            const heading = await holdNativeFrame(reviewHeading, reviewFrame, "Keep surviving Review heading");
            if (checkpoint === "done")
              throw new Error("Keep destination remains closed: its required next-Review body opening and subject body closure need the reviewed fixed disclosure/flow rule. No F or final host height is fitted.");
            return {
              expectedRoot: { x: question.box.x, y: heading.box.y + heading.box.height + g1, width: idle.absoluteRoot.width, height: idle.absoluteRoot.height },
              inputs: { main: mainFrame, section: bodyFrame, openHeading: openFrame, qOpen: questionFrame, reviewHeading: reviewFrame, g1, g2, h: reviewFrame.box.height, P: g2 + reviewFrame.box.height + g1, finalDisclosureFlow: "unresolved; no calibration or done datum accepted" },
            };
          },
          contents: [
            { id: "keep", place: "entry-actions", node: keep, room: root.locator("[data-entry-actions]"), present: { idle: true, pending: true, failed: true, rollback: true, retry: true, done: false }, persistentBox: true },
            { id: "change", place: "entry-actions", node: change, room: root.locator("[data-entry-actions]"), present: { idle: true, pending: true, failed: true, rollback: true, retry: true, done: false }, persistentBox: true },
            { id: "standing", place: "status", node: header.locator('[data-row-part="status"] [data-node-state]').locator("xpath=.."), room: header.locator('[data-row-part="status"]'), present: { idle: true, pending: true, failed: true, rollback: true, retry: true, done: true } },
            { id: "keep-refusal", place: "write-status", node: root.getByRole("alert"), room: { unresolved: "Keep's real full-line error has no reviewed fixed readable reservation; its conditional flex line cannot enlarge the entry-actions room or move the conversation link." }, present: { idle: false, pending: false, failed: true, rollback: true, retry: false, done: false } },
          ],
          start: () => keep.click(),
          pending: async () => {
            await expect(keep).toHaveText("Keep");
            await expect(keep).toHaveAttribute("aria-disabled", "true");
            await expect(review.locator(`[data-node-id="${newerId}"]`)).toHaveCount(1);
          },
          failed: async () => {
            await expect(root.getByRole("alert")).toContainText(REFUSED);
            expect(((await getIssueDecisions(seeded.key)).entries ?? []).find((entry) => entry.ref === newer.ref)?.kept_by).toBeNull();
          },
          retry: () => keep.click(),
          done: async () => {
            await expect(yours.locator("[data-node-row]").first()).toHaveAttribute("data-node-id", newerId);
            await expect(review.locator("[data-node-row]")).toHaveCount(1);
            await expect(keep).toHaveCount(0);
            await expect(change).toHaveCount(0);
            await expect(root.locator("[data-node-unsure]")).toHaveText(CONTROL_LABELS.unsure);
            await expect(root.locator("[data-decision-statement]")).toHaveCount(3);
            await expect(root.locator("[data-node-body]")).toHaveCount(0);
            await expect(survivor.locator("[data-node-body]")).toBeVisible();
          },
          readback: {
            paths: [`/api/v1/issues/${seeded.key}/decisions`],
            verify: (bodies, writeResponse) => {
              const answer = domainObject(bodies[0], "Fresh whole Decisions read");
              if (!Array.isArray(answer.entries)) throw new Error("Fresh Decisions read has no complete entries");
              const savedEntries = answer.entries.map((entry) => domainObject(entry, "Fresh Decisions entry"));
              const matches = savedEntries.filter((entry) => entry.ref === newer.ref);
              expect(matches, "Fresh Decisions subject is unique over the complete read").toHaveLength(1);
              const saved = matches[0];
              if (saved === undefined) throw new Error("The saved Keep subject is missing");
              for (const field of ["ref", "node", "document", "text", "text_sha256", "changed_at", "changed_version", "decided_by", "shaped", "uncertainty", "uncertainty_reason", "replaced"] as const)
                expect(saved[field], `Keep preserves original ${field}`).toEqual(newer[field]);
              expect(saved.kept_by, "Fresh Keep actual keeper").toBe("alice");
              expect(saved.kept_text_sum, "Fresh Keep exact kept text hash").toBe(newer.text_sha256);
              expect(saved.waiting_review).toBe(false);
              expect(saved.replaced).toBe(false);
              const kept = domainObject(saved.kept, "Fresh saved Keep tuple");
              const replied = domainObject(writeResponse, "Matching real Keep response corroborates, but never replaces, the fresh read");
              for (const [field, expected] of Object.entries({ artifact_id: seeded.specId, block_id: "second", changed_version: newer.changed_version, kept_by: "alice" }))
                expect(kept[field], `Fresh Keep tuple ${field}`).toEqual(expected);
              expect(typeof kept.kept_at, "Fresh server Keep time").toBe("string");
              expect(kept.kept_at, "Fresh Keep time equals the matching real server Keep's time").toBe(replied.kept_at);
              for (const original of entries.filter((entry) => entry.ref !== newer.ref))
                expect(savedEntries.find((entry) => entry.ref === original.ref), "Keep preserves every other whole-view decision/ask fact").toEqual(original);
              expect(savedEntries.map((entry) => entry.ref), "Keep preserves the complete saved entry membership/order").toEqual(entries.map((entry) => entry.ref));
              const rowId = (entry: Record<string, unknown>): string => {
                if (entry.document !== null) {
                  const document = domainObject(entry.document, "Saved decision document");
                  return blockNodeId(seeded.slug, String(document.block_id));
                }
                return String(domainObject(entry.node, "Saved ask node").id);
              };
              const timeOf = (entry: Record<string, unknown>): string => {
                if (entry.kept !== null) return String(domainObject(entry.kept, "Saved kept order").kept_at);
                if (entry.answered_at !== null) return String(entry.answered_at);
                if (entry.resolution !== null) return String(domainObject(entry.resolution, "Saved ask resolution order").at);
                if (typeof entry.changed_at === "string") return entry.changed_at;
                throw new Error("A saved Yours entry has no source-supported order time");
              };
              const yoursEntries = savedEntries.filter((entry) => {
                if (entry.replaced === true) return false;
                if (entry.decided_by !== null && domainObject(entry.decided_by, "Saved decider").kind === "user") return true;
                return entry.kept !== null && Array.isArray(entry.shaped) && entry.shaped.length > 0;
              }).sort((left, right) => compareTimestamps(timeOf(right), timeOf(left)));
              const actual = { ref: saved.ref, keeper: saved.kept_by, hash: saved.kept_text_sum, waiting: saved.waiting_review, review: savedEntries.filter((entry) => entry.waiting_review === true && Array.isArray(entry.shaped) && entry.shaped.length > 0 && entry.replaced === false).map(rowId), yours: yoursEntries.map(rowId) };
              return {
                expected: { ref: newer.ref, keeper: "alice", hash: newer.text_sha256, waiting: false, review: [olderId], yours: [newerId, ...beforeYours] },
                actual, facts: { subject: saved, kept, corroboratingWrite: replied, entries: savedEntries },
              };
            },
          },
          focus: {
            owned: { target: survivor, handoff: "on-success" },
            lost: { target: outside, movedTarget: outside, movePending: () => outside.click({ position: { x: 8, y: 8 } }) },
          },
        },
      };
    },
  },
  {
    key: "features/issue-page/history-entries.tsx::Entry",
    completion: { mode: "mounted", anchor: "features/issue-page/history-entries.tsx::Entry" },
    async mount(page, _width, mode) {
      const issue = await recordIssue("History entry pin");
      await patchIssue(issue.key, { status: "in_progress" });
      const event = await issueEvent(issue.key, "issue.updated");
      await openHistory(page, issue.key);
      const root = historyPanel(page).locator(`li[data-event-seq="${event.seq}"]`);
      await expect(root).toBeVisible();
      const pin = root.getByRole("button", { name: PIN_NAME });
      const aliases = await timeAliases([[root.locator("time").first(), "{entry-at}"]]);
      const words = root.locator("[data-node-words]");
      const base: HeaderSurface = {
        root,
        header: root,
        title: words,
        firstControl: pin,
        fields: [
          { id: "at", place: "time", locator: words.locator("time"), expected: "just now" },
          { id: "author", place: "who", locator: words.getByText("alice", { exact: true }), expected: "alice" },
          { id: "line", place: "issue", locator: words.locator(":scope > span").last(), expected: "updated the issue" },
          { id: "pin", place: "actions", locator: pin, expected: "" },
        ],
      };
      if (mode === "base") return { ...base, base, aliases };
      const header = rowHeader(root);
      const time = attribution(header).locator("time");
      const line = header.locator(':scope > [data-row-part="words"]');
      return {
        root,
        header,
        title: line,
        firstControl: pin,
        fields: [
          { id: "at", place: "time", locator: time, expected: "just now" },
          { id: "author", place: "who", locator: attribution(header).getByText("alice", { exact: true }), expected: "alice" },
          { id: "line", place: "issue", locator: line, expected: "updated the issue" },
          { id: "pin", place: "actions", locator: pin, expected: "" },
          { id: "time-fact", place: "content", locator: header.locator("[data-timestamp-fact]"), expected: await fullTimeFact(page, time) },
        ],
        base,
        aliases,
        assertState: () => expectPinFact(root, pin),
        write: pinWrite(page, pin, issue.key, `event:${event.id}`),
      };
    },
  },
  {
    key: "features/issue-page/history-entries.tsx::HandoffParts",
    completion: { mode: "mounted", anchor: "features/issue-page/history-entries.tsx::HandoffParts" },
    async mount(page, _width, mode) {
      await setLiveSessions([THREAD_SESSION]);
      const issue = await recordIssue("History handoff pin");
      const handoff = await createHandoff(
        issue.key,
        "implementer",
        { summary: "The handoff keeps its byline in place." },
        sessionActor()
      );
      const event = await issueEvent(issue.key, "handoff.recorded");
      await openHistory(page, issue.key);
      const line = historyPanel(page).locator(`[data-handoff-line="${handoff.id}"]`);
      const root = line.locator("xpath=ancestor::li[1]");
      await expect(root).toBeVisible();
      const pin = root.getByRole("button", { name: PIN_NAME });
      const author = line.getByRole("link", { name: SESSION, exact: true });
      const aliases = await timeAliases([[line.locator("time").first(), "{handoff-at}"]]);
      const base: HeaderSurface = {
        root,
        header: line,
        title: line,
        firstControl: author,
        fields: [
          { id: "at", place: "time", locator: line.locator(":scope > time"), expected: "just now" },
          { id: "author", place: "who", locator: author, expected: SESSION },
          { id: "line", place: "issue", locator: line, text: "own", expected: HANDOFF_LINE },
          { id: "pin", place: "actions", locator: pin, expected: "" },
        ],
      };
      if (mode === "base") return { ...base, base, aliases };
      const header = line.locator(":scope > .design-row");
      const time = attribution(header).locator(":scope > time");
      const words = header.locator(':scope > [data-row-part="words"]');
      return {
        root,
        header,
        title: words,
        firstControl: author,
        fields: [
          { id: "at", place: "time", locator: time, expected: "just now" },
          { id: "author", place: "who", locator: author, expected: SESSION },
          { id: "line", place: "issue", locator: words, expected: HANDOFF_LINE },
          { id: "pin", place: "actions", locator: pin, expected: "" },
          { id: "time-fact", place: "content", locator: header.locator("[data-timestamp-fact]"), expected: await fullTimeFact(page, time) },
        ],
        base,
        aliases,
        assertState: () => expectPinFact(line, pin),
        write: pinWrite(page, pin, issue.key, `event:${event.id}`),
      };
    },
  },
  {
    key: "features/issue-page/history-entries.tsx::Turn",
    async mount(page, _width, mode) {
      await setLiveSessions([THREAD_SESSION]);
      const issue = await recordIssue("History turn reply");
      const turn = await createComment(issue.key, { body: TURN_WORDS }, asSession());
      await openHistory(page, issue.key);
      const root = historyItem(page, turn.id);
      await expect(root).toBeVisible();
      const timeLink = root.locator("a[data-history-time]");
      const author = root.getByRole("link", { name: SESSION, exact: true });
      const reply = root.locator(`[data-history-reply="${turn.id}"]`);
      const body = root.locator(":scope > [data-node-words]");
      const aliases = await timeAliases([[timeLink.locator("time"), "{turn-at}"]]);
      const base: HeaderSurface = {
        root,
        header: root.locator(":scope > p").first(),
        title: body,
        firstControl: timeLink,
        fields: [
          { id: "at", place: "time", locator: timeLink.locator("time"), expected: "just now" },
          { id: "author", place: "who", locator: author, expected: SESSION },
          { id: "words", place: "content", locator: body, expected: TURN_WORDS },
          { id: "reply", place: "actions", locator: reply, expected: CONTROL_LABELS.reply },
        ],
      };
      if (mode === "base") return { ...base, base, aliases };
      const header = root.locator(":scope > .design-row-frame > .design-row");
      return {
        root,
        header,
        title: body,
        firstControl: timeLink,
        fields: [
          { id: "at", place: "time", locator: timeLink.locator("time"), expected: "just now" },
          { id: "author", place: "who", locator: author, expected: SESSION },
          { id: "words", place: "content", locator: body, expected: TURN_WORDS },
          { id: "reply", place: "actions", locator: reply, expected: CONTROL_LABELS.reply },
          { id: "time-fact", place: "content", locator: root.locator("[data-timestamp-fact]"), expected: await fullTimeFact(page, timeLink.locator("time")) },
        ],
        base,
        aliases,
        exercise: async () => {
          await tabTo(page, reply, "History turn Reply");
          await page.keyboard.press("Enter");
          await expect(composerTarget(page)).toBeVisible();
        },
      };
    },
  },
  {
    key: "features/issue/ChildrenTab.tsx::ChildrenTab",
    baseKeys: [],
    async mount(page) {
      const { parent, child, summary } = await childSeed();
      await freshClock(page);
      await page.goto(`/issues/${parent.key}/children`);
      const link = page.getByRole("link", { name: `${child.key} · ${child.title}`, exact: true });
      const root = page.getByRole("listitem").filter({ has: link });
      await expect(root).toBeVisible();
      await expect(link).toHaveAttribute("href", `/issues/${child.key}`);
      const header = rowHeader(root);
      const time = attribution(header).locator("time");
      return {
        root,
        header,
        title: link,
        firstControl: link,
        fields: [
          { id: "child", place: "issue", locator: link, expected: `${child.key} · ${child.title}` },
          {
            id: "state",
            place: "status",
            locator: header.locator(':scope > [data-row-part="status"]'),
            expected: `${statusText(summary.status)} ${summary.subtree_done}/${summary.subtree_total} done`,
          },
          { id: "active-at", place: "time", locator: time, expected: "just now" },
        ],
        aliases: await timeAliases([[time, "{child-active-at}"]]),
      };
    },
  },
  {
    key: "features/issue/CollaboratorsTab.tsx::Row",
    baseKeys: ["features/issue/CollaboratorsTab.tsx::CollaboratorsTab"],
    async mount(page, _width, mode) {
      const key = await collaboratorSeed();
      await freshClock(page);
      await page.goto(`/issues/${key}/collaborators`);
      const people = page
        .locator('section[aria-label="People"]')
        .filter({ has: page.locator("[data-collaborator]") });
      const root = people.getByRole("listitem").filter({ hasText: "bob" });
      await expect(root).toBeVisible();
      const name = root.locator("[data-collaborator]");
      const time = root.locator("time");
      const aliases = await timeAliases([[time, "{bob-worked-at}"]]);
      const base: HeaderSurface = {
        root,
        header: root,
        title: name,
        firstControl: null,
        fields: [
          { id: "name", place: "who", locator: name, expected: "bob" },
          { id: "worked-at", place: "time", locator: time, expected: "just now" },
          { id: "reasons", place: "status", locator: name.locator("xpath=following-sibling::div[1]/span[1]"), expected: "posted" },
        ],
      };
      if (mode === "base") return { ...base, base, aliases };
      const header = rowHeader(root);
      return {
        root,
        header,
        title: name,
        firstControl: attribution(header).locator("time"),
        fields: [
          { id: "name", place: "who", locator: name, expected: "bob" },
          { id: "worked-at", place: "time", locator: attribution(header).locator("time"), expected: "just now" },
          { id: "reasons", place: "status", locator: header.locator(':scope > [data-row-part="status"]'), expected: "posted" },
        ],
        base,
        aliases,
      };
    },
  },
  {
    key: "features/issue/RelatedItems.tsx::RelatedItemRow",
    baseKeys: [],
    async mount(page) {
      const similar = await recordIssue(
        RELATED_TITLE,
        "The astrolabe drifts while the mooring mast is calibrated."
      );
      await page.clock.install();
      await page.goto("/");
      await expect(page.getByRole("heading", { name: "Inbox" })).toBeVisible();
      await page.locator("body").focus();
      await page.keyboard.press("c");
      const dialog = page.getByRole("dialog", { name: "Create issue" });
      const title = dialog.getByRole("textbox", { name: "Title" });
      await expect(title).toBeFocused();
      await title.fill(RELATED_TITLE);
      await page.clock.runFor(RELATED_DEBOUNCE_MS);
      const related = dialog.getByRole("region", { name: "Related items" });
      const link = related.getByRole("link", { name: `${similar.key} ${RELATED_TITLE}`, exact: true });
      await expect(link).toBeVisible();
      const root = related.getByRole("listitem").filter({ has: link });
      const header = rowHeader(root);
      return {
        root,
        header,
        title: link,
        firstControl: link,
        fields: [
          { id: "kind", place: "kind", locator: attribution(header), expected: "issue" },
          {
            id: "standing",
            place: "status",
            locator: header.locator(':scope > [data-row-part="status"]'),
            expected: statusText(similar.status),
          },
          { id: "owner", place: "issue", locator: link, expected: `${similar.key} ${RELATED_TITLE}` },
        ],
      };
    },
  },
  {
    key: "features/issue/SubscribedAgents.tsx::SubscribedAgents",
    variantIds: ["wider-subscription"],
    async mount(page, width, mode) {
      const issue = await recordIssue("Subscribed header issue");
      const lastSeen = Date.now() - 5_000;
      const narrowTopic = `notifications.dispatch.issue.${issue.key}.>`;
      await setLiveSessions([{ ...THREAD_SESSION, last_seen: lastSeen }]);
      await setInterests([{
        session_id: THREAD_SESSION.session_id,
        topics: [mode === "head" ? "notifications.dispatch.>" : narrowTopic],
        last_seen: lastSeen,
      }]);
      await freshClock(page);
      await page.goto(`/issues/${issue.key}`);
      await openIssueDetails(page);
      await issueDetailsRow(page, "subscribers").getByRole("button").click();
      const root = page
        .getByRole("region", { name: "Subscribed agents", exact: true })
        .getByRole("listitem")
        .filter({ hasText: SESSION });
      await expect(root).toBeVisible();
      const name = root.getByRole("link", { name: SESSION, exact: true });
      const time = root.locator("time");
      const variants: { id: string; reading: HeaderReading; aliases: Record<string, string> }[] = [];
      if (mode === "head") {
        const header = rowHeader(root);
        const unsubscribe = root.getByRole("button", { name: "Unsubscribe", exact: true });
        await expect(unsubscribe).toBeDisabled();
        await expect(time).toHaveAttribute("datetime", new Date(lastSeen).toISOString());
        const reading = await readHeaderSurface({
          root, header, title: name, firstControl: name,
          fields: [
            { id: "session", place: "who", locator: name, expected: SESSION },
            { id: "seen-at", place: "time", locator: time, expected: "just now" },
            { id: "wider", place: "status", locator: header.locator('[data-row-part="status"]'), expected: "via notifications.dispatch.>" },
            { id: "unsubscribe", place: "content", locator: unsubscribe, expected: "Unsubscribe" },
          ],
        }, `SubscribedAgents wider subscription ${width}px`);
        variants.push({
          id: "wider-subscription", reading,
          aliases: await timeAliases([[time, "{subscriber-seen-at}"]]),
        });
        const calls = await getUnsubscribeCalls();
        const explanation = root.getByRole("group", { name: "Unsubscribe", exact: true });
        await tabTo(page, explanation, "Wider subscription unavailable control");
        await page.keyboard.press("Enter");
        await page.keyboard.press("Space");
        await expect(unsubscribe).toBeDisabled();
        await expect(page.getByRole("dialog", { name: "Unsubscribe", exact: true })).toHaveCount(0);
        expect(await getUnsubscribeCalls()).toEqual(calls);
        await setInterests([{ session_id: THREAD_SESSION.session_id, topics: [narrowTopic], last_seen: lastSeen }]);
        await page.goto(`/issues/${issue.key}`);
        await openIssueDetails(page);
        await issueDetailsRow(page, "subscribers").getByRole("button").click();
        await expect(root).toBeVisible();
        await expect(root.locator(":scope > button")).toBeEnabled();
      }
      const aliases = await timeAliases([[time, "{subscriber-seen-at}"]]);
      const base: HeaderSurface = {
        root,
        header: root,
        title: name,
        firstControl: name,
        fields: [
          { id: "session", place: "who", locator: name, expected: SESSION },
          { id: "seen-at", place: "time", locator: time, expected: "just now" },
        ],
      };
      if (mode === "base") return { ...base, base, aliases };
      const header = rowHeader(root);
      return {
        root,
        header,
        title: name,
        firstControl: name,
        fields: [
          { id: "session", place: "who", locator: name, expected: SESSION },
          { id: "seen-at", place: "time", locator: attribution(header).locator("time"), expected: "just now" },
          {
            id: "unsubscribe",
            place: "content",
            locator: root.locator(":scope > button"),
            expected: "Unsubscribe",
          },
        ],
        base,
        aliases,
        variants,
        exercise: async () => {
          const calls = await getUnsubscribeCalls();
          const unsubscribe = root.locator(":scope > button");
          await tabTo(page, unsubscribe, "Narrow subscription Unsubscribe");
          await page.keyboard.press("Enter");
          const dialog = page.getByRole("dialog", { name: "Unsubscribe", exact: true });
          await expect(dialog).toContainText(`Unsubscribe ${SESSION} from ${issue.key}? They will be told.`);
          expect(await getUnsubscribeCalls()).toEqual(calls);
          await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
          await expect(root).toBeVisible();
          expect(await getUnsubscribeCalls()).toEqual(calls);
          await unsubscribe.click();
          await dialog.getByRole("button", { name: "Confirm", exact: true }).click();
          await expect(root).toHaveCount(0);
          await expect.poll(async () => (await getUnsubscribeCalls()).some((call) =>
            call.session_id === THREAD_SESSION.session_id && call.topics.includes(narrowTopic)
          )).toBe(true);
        },
      };
    },
  },
  {
    key: "features/plan/PlanTab.tsx::Task",
    baseKeys: [],
    async mount(page) {
      const issue = await recordIssue(
        "Plan header task",
        ":::requirement{#r1}\nEvery plan task keeps its place.\n:::\n"
      );
      await createIssueArtifact(issue.key, {
        content: [
          `How ${issue.key} is built.`,
          "",
          `:::plan_task{#t0 serves="dispatch://${issue.key}/spec#b-r1"}`,
          "Add the routes.",
          ":::",
          "",
        ].join("\n"),
        name: "plan.md",
      });
      await page.goto(`/issues/${issue.key}/plan`);
      const root = page.getByTestId("plan-task").first();
      await expect(root).toContainText("Add the routes.");
      const header = rowHeader(root);
      const task = header.getByRole("link");
      const serves = root.getByTestId("plan-task-serves").getByRole("link");
      // Both links name their blocks by the short reference until the graph answers their words.
      await expect(task).toHaveText("Add the routes.");
      await expect(serves).toHaveText("Every plan task keeps its place.");
      return {
        root,
        header,
        title: task,
        firstControl: task,
        fields: [
          { id: "task", place: "issue", locator: task, expected: "Add the routes." },
          {
            id: "serves",
            place: "content",
            locator: serves,
            expected: "Every plan task keeps its place.",
          },
        ],
      };
    },
  },
  {
    key: "features/steps/StepsTab.tsx::TaskSection",
    baseKeys: [],
    async mount(page) {
      const issue = await recordIssue("Steps header task");
      await putStep(issue.key, crypto.randomUUID(), {
        agent: `legion-hirc-${issue.key.toLowerCase()}-implementer`,
        ended_at: "2026-11-16T09:40:00Z",
        generation: 1,
        kind: "step",
        model: "anthropic/claude-opus-5",
        result: "passed",
        role: "implementer",
        started_at: "2026-11-16T09:00:00Z",
        step: 2,
        task: "default",
        type: "implementation",
      });
      await page.goto(`/issues/${issue.key}/steps`);
      const section = page.getByRole("region", { name: "Task default", exact: true });
      await expect(section).toBeVisible();
      const root = section.locator(":scope > .design-row-frame");
      const header = rowHeader(root);
      const heading = header.getByRole("heading", { name: "Task default", exact: true });
      return {
        root,
        header,
        title: heading,
        firstControl: null,
        fields: [{ id: "task", place: "issue", locator: heading, expected: "Task default" }],
      };
    },
  },
  {
    key: "features/verification/VerificationTab.tsx::Result",
    async mount(page, _width, mode) {
      const issue = await verificationSeed();
      await freshClock(page);
      await page.goto(`/issues/${issue.key}/verification`);
      const root = page
        .getByTestId("verification-check")
        .filter({ hasText: CHECK_RETRACTED })
        .getByTestId("verification-result");
      await expect(root).toBeVisible();
      const verdict = root.getByTestId("verification-result-verdict");
      const retracted = root.getByTestId("verification-result-retracted");
      const role = root.getByTestId("verification-result-role");
      const retraction = root.getByTestId("verification-result-retraction");
      const line = root.locator(":scope > div").first();
      const base: HeaderSurface = {
        root,
        header: line,
        title: line,
        firstControl: retraction.getByRole("link", { name: SESSION, exact: true }),
        fields: [
          { id: "verdict", place: "status", locator: verdict, expected: "Pass" },
          { id: "retracted", place: "status", locator: retracted, expected: "Retracted" },
          { id: "role", place: "who", locator: role, expected: "tester" },
          { id: "recorded-at", place: "time", locator: line.locator("time"), expected: "just now" },
          { id: "reason", place: "content", locator: retraction, text: "own", expected: `Retracted: ${RETRACTION}` },
          { id: "retracted-by", place: "who", locator: retraction.getByRole("link", { name: SESSION, exact: true }), expected: SESSION },
          { id: "retracted-at", place: "time", locator: retraction.locator("time"), expected: "just now" },
        ],
      };
      if (mode === "base") {
        return {
          ...base,
          base,
          aliases: await timeAliases([
            [line.locator("time"), "{recorded-at}"],
            [retraction.locator("time"), "{retracted-at}"],
          ]),
        };
      }
      const header = root.locator(":scope > .design-row-frame > .design-row");
      const times = attribution(header).locator("time");
      return {
        root,
        header,
        title: header,
        firstControl: times.first(),
        fields: [
          { id: "verdict", place: "status", locator: verdict, expected: "Pass" },
          { id: "retracted", place: "status", locator: retracted, expected: "Retracted" },
          { id: "role", place: "who", locator: role, expected: "tester" },
          { id: "recorded-at", place: "time", locator: times.nth(0), expected: "just now" },
          { id: "retracted-by", place: "who", locator: attribution(header).getByRole("link", { name: SESSION, exact: true }), expected: SESSION },
          { id: "retracted-at", place: "time", locator: times.nth(1), expected: "just now" },
          { id: "reason", place: "content", locator: retraction, expected: `Retracted: ${RETRACTION}` },
        ],
        base,
        aliases: await timeAliases([
          [times.nth(0), "{recorded-at}"],
          [times.nth(1), "{retracted-at}"],
        ]),
      };
    },
  },
  {
    key: "features/verification/VerificationTab.tsx::Check",
    baseKeys: [],
    async mount(page) {
      const issue = await verificationSeed();
      await page.goto(`/issues/${issue.key}/verification`);
      const check = page.getByTestId("verification-check").filter({ hasText: CHECK_PASSED });
      await expect(check).toHaveAttribute("data-pass-stands", "yes");
      const root = check.locator(":scope > .design-row-frame");
      const header = rowHeader(root);
      const text = header.locator(':scope > [data-row-part="words"]');
      return {
        root,
        header,
        title: text,
        firstControl: null,
        fields: [
          { id: "stands", place: "status", locator: header.getByTestId("verification-check-pass-stands"), expected: "A pass stands" },
          { id: "from", place: "who", locator: header.getByTestId("verification-check-roles"), expected: "from tester" },
          { id: "text", place: "issue", locator: text, expected: CHECK_PASSED },
        ],
      };
    },
  },
];

const CLAIM_KEY = "features/issue/ClaimChip.tsx::ClaimChip";
const CLAIM_CONTEXTS = ["issue-state", "details", "issues-table", "claimed-board"] as const;

export interface OriginalClaimSeed {
  readonly claim: IssueClaim;
  readonly now: number;
  readonly lastSeen: number;
  readonly takeableAt: number;
}

export async function seedOriginalClaim(key: string): Promise<OriginalClaimSeed> {
  const now = Math.floor(Date.now() / 10) * 10;
  const lastSeen = now - Math.min(360_000, ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS / 2);
  await setLiveSessions([
    { ...THREAD_SESSION, last_seen: now },
    { ...OTHER_SESSION, last_seen: now },
  ]);
  await claimIssue(key, {
    ...asSession(),
    actor: { ...sessionActor(), origin: { session_title: THREAD_SESSION.title } },
  });
  await setSessionLastSeen(THREAD_SESSION.session_id, lastSeen);
  await setSessionState(THREAD_SESSION.session_id, "unresponsive");
  const claim = (await getIssue(key)).claim;
  if (claim === null || claim === undefined) throw new Error(`${key}: the claim was not stored`);
  return { claim, now, lastSeen, takeableAt: lastSeen + ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS };
}

export async function originalClaimFields(
  page: Page,
  root: Locator,
  seed: OriginalClaimSeed,
  details: boolean
): Promise<readonly OriginalValueField[]> {
  const format = await page.evaluate(({ at, heard, takeable }) => ({
    atShort: new Date(at).toLocaleString(undefined, { dateStyle: "short", timeStyle: "short" }),
    heardShort: new Date(heard).toLocaleString(undefined, { dateStyle: "short", timeStyle: "short" }),
    takeableShort: new Date(takeable).toLocaleString(undefined, { dateStyle: "short", timeStyle: "short" }),
  }), { at: seed.claim.at, heard: seed.lastSeen, takeable: seed.takeableAt });
  const age = relativeTimeLabel(new Date(seed.claim.at), seed.now);
  const heardAge = relativeTimeLabel(new Date(seed.lastSeen), seed.now);
  const takeableAge = relativeTimeLabel(new Date(seed.takeableAt), seed.now);
  if (age === undefined || heardAge === undefined || takeableAge === undefined) {
    throw new Error("The claim seed contains an unreadable instant");
  }
  const stateName = details
    ? `Unresponsive · seen ${heardAge} · it has missed its heartbeats without ending: it keeps its roles and claims, and messages are stored for it`
    : "Unresponsive";
  const agent = root.locator(`[data-agent-name="${THREAD_SESSION.session_id}"]`);
  await expect(agent).toHaveAttribute("data-agent-state", "unresponsive");
  const fields: OriginalValueField[] = [
    { id: "holder-state", locator: agent.getByRole("img"), expected: "", role: "img", accessibleName: stateName },
    { id: "holder", locator: agent.getByRole("link", { name: SESSION, exact: true }), expected: SESSION, role: "link", accessibleName: SESSION },
    { id: "claimed-at", locator: root.locator("time").first(), dateTime: seed.claim.at, expected: details ? `${age} (${format.atShort})` : age },
    { id: "liveness", locator: root.getByTestId("issue-claim-unresponsive"), text: "own", expected: "unresponsive" },
    { id: "since", locator: root.getByTestId("issue-claim-unresponsive-since"), text: "own", expected: "since" },
    { id: "last-seen", locator: root.getByTestId("issue-claim-unresponsive-since").locator("time"), dateTime: seed.lastSeen, expected: details ? `${heardAge} (${format.heardShort})` : heardAge },
    { id: "takeable", locator: root.getByTestId("issue-claim-takeable"), text: "own", expected: details ? ", free for another agent from" : ", takeable" },
    { id: "takeable-at", locator: root.getByTestId("issue-claim-takeable").locator("time"), dateTime: seed.takeableAt, expected: details ? format.takeableShort : takeableAge },
  ];
  if (!details) {
    fields.unshift({ id: "prefix", locator: root.getByText("Claimed by", { exact: true }), expected: "Claimed by" });
  }
  for (let index = 0; index < 2; index += 1) {
    fields.push({ id: `separator-${index}`, locator: root.locator('span[aria-hidden="true"]').filter({ hasText: /^·$/u }).nth(index), expected: "·" });
  }
  return fields;
}

async function originalClaimAliases(page: Page, root: Locator): Promise<Record<string, string>> {
  const times = root.locator("time");
  const aliases = await timeAliases([
    [times.nth(0), "{claim-at}"],
    [times.nth(1), "{claim-last-seen}"],
    [times.nth(2), "{claim-takeable-at}"],
  ]);
  const dated = await page.evaluate((entries) => entries.flatMap(([at, token]) => [
    [new Date(at).toLocaleString(), `${token}-full`],
    [new Date(at).toLocaleString(undefined, { dateStyle: "short", timeStyle: "short" }), `${token}-short`],
  ]), Object.entries(aliases));
  return { ...aliases, ...Object.fromEntries(dated) };
}

async function exerciseOriginalClaim(
  page: Page,
  key: string,
  context: string,
  root: Locator,
  seed: OriginalClaimSeed
): Promise<void> {
  const original = await root.elementHandle();
  if (original === null) throw new Error("The original native claim span is absent");
  const holder = root.getByRole("link", { name: SESSION, exact: true });
  try {
    if (context === "issue-state" || context === "details") {
      const details = context === "details";
      const scope = details
        ? page.getByTestId("desktop-margin-shell").locator('[data-details-property="Claimed by"]')
        : page.getByTestId("issue-attention");
      const release = scope.getByRole("button", { name: `Release the claim on ${key}`, exact: true });
      const held = Promise.withResolvers<void>();
      const answered = Promise.withResolvers<void>();
      const refuse = Promise.withResolvers<void>();
      let first = true;
      const pattern = `**/api/v1/issues/${key}/claim`;
      const handler = async (route: Route) => {
        if (route.request().method() !== "DELETE" || !first) return route.continue();
        first = false;
        held.resolve();
        await refuse.promise;
        try {
          await route.fulfill({ status: 400, contentType: "application/json", body: JSON.stringify({ error: REFUSED }) });
        } finally {
          answered.resolve();
        }
      };
      await page.route(pattern, handler);
      try {
        await tabTo(page, release, `${context}: release at the actual parent controller`);
        await page.keyboard.press("Enter");
        await held.promise;
        await expect(release).toHaveAttribute("aria-disabled", "true");
        await expect(release).toBeFocused();
        expect(await root.evaluate((element, previous) => element === previous, original)).toBe(true);
        expect((await getIssue(key)).claim).toEqual(seed.claim);
        refuse.resolve();
        await answered.promise;
        const failure = details ? scope : page.getByTestId("issue-header");
        await expect(failure).toContainText(details
          ? `Could not release this claim. ${REFUSED}` : "Could not release this claim.");
        expect((await getIssue(key)).claim).toEqual(seed.claim);
        expect(await root.evaluate((element, previous) => element === previous, original)).toBe(true);
        const retry = failure.getByRole("button", { name: "Retry", exact: true });
        await tabTo(page, retry, `${context}: retry the refused release`);
        const success = page.waitForResponse((response) =>
          new URL(response.url()).pathname === `/api/v1/issues/${key}/claim` &&
          response.request().method() === "DELETE");
        await page.keyboard.press("Enter");
        expect((await success).ok()).toBe(true);
        await expect.poll(() => getIssue(key).then((issue) => issue.claim)).toBeNull();
        await expect(root).toHaveCount(0);
        if (details) {
          await expect(scope.getByText("None", { exact: true })).toBeFocused();
        } else {
          // The error's Retry is outside Attention's focus owner; its removal owes no
          // Attention handoff, and QueryError itself owns no replacement focus target.
          await expect(page.locator("body")).toBeFocused();
        }
      } finally {
        refuse.resolve();
        if (!first) await answered.promise;
        await page.unroute(pattern, handler);
      }
    } else {
      // Table and Board expose the claim's live link, not a release control. The recording
      // session's existing API is the producer that removes or replaces these values.
      await expect(root.getByRole("button")).toHaveCount(0);
      await expect(claimIssue(key, asSession(OTHER_SESSION))).rejects.toThrow(/409/u);
      await tabTo(page, holder, `${context}: holder link before an external release`);
      await releaseClaim(key, asSession());
      await expect.poll(() => getIssue(key).then((issue) => issue.claim)).toBeNull();
      await expect(root).toHaveCount(0);
      await expect(page.locator("body")).toBeFocused();
    }
    expect(await original.evaluate((element) => element.isConnected)).toBe(false);
    await claimIssue(key, asSession(OTHER_SESSION));
    const next = (await getIssue(key)).claim;
    if (next === null || next === undefined) throw new Error("The reclaim was not stored");
    expect(next.actor.id).toBe(OTHER_SESSION.session_id);
    expect(next.at).not.toBe(seed.claim.at);
    await expect(root).toBeVisible();
    await expect(root.getByRole("link", { name: OTHER_SESSION.title, exact: true })).toBeVisible();
    await expect(root.getByRole("link", { name: SESSION, exact: true })).toHaveCount(0);
    await expect(root.locator("time").first()).toHaveAttribute("datetime", next.at);
    await expect(page.locator("body")).toBeFocused();
    if (context === "details") {
      const facts = page.getByTestId("desktop-margin-shell").locator("[data-claim-facts]");
      const full = await page.evaluate((at) => new Date(at).toLocaleString(), next.at);
      await expect(facts).toHaveText(`Claimed by ${OTHER_SESSION.title} · since ${full}. A claim marks who is implementing this issue, so two agents never take the same work.`);
      await expect(facts.locator("time")).toHaveAttribute("datetime", next.at);
    }
  } finally {
    await original.dispose();
  }
}

export const originalValues: readonly OriginalValueScenario[] = [{
  key: CLAIM_KEY,
  contexts: CLAIM_CONTEXTS,
  async mount(page, width, mode, context) {
    if (!CLAIM_CONTEXTS.some((allowed) => allowed === context)) throw new Error(`Unknown claim host ${context}`);
    const issue = await recordIssue(`Original claim value in ${context}`);
    await patchIssue(issue.key, { status: "todo" });
    const seed = await seedOriginalClaim(issue.key);
    await page.clock.setFixedTime(seed.now);
    if (context === "details") {
      await withIssuePage(page.context(), "alice");
      await gotoIssue(page, `/issues/${issue.key}/conversation`);
      await openDetails(page);
    } else {
      await page.goto(context === "issue-state"
        ? `/issues/${issue.key}`
        : `/projects/${PROJECT}/issues`);
    }
    if (context === "claimed-board") {
      await tabTo(page, page.getByRole("button", { name: "Board", exact: true }), "Original claim Board view");
      await page.keyboard.press("Enter");
      await expect(page.getByRole("region", { name: "Project board" })).toBeVisible();
    }
    if (context === "issues-table") {
      await tabTo(page, page.getByRole("button", { name: "Columns", exact: true }), "Original claim column");
      await page.keyboard.press("Enter");
      await page.getByRole("checkbox", { name: "Claimed by", exact: true }).check();
      await page.keyboard.press("Escape");
    }
    const host = context === "details" ? page.getByTestId("desktop-margin-shell")
      : context === "claimed-board" ? page.locator(`[data-board-card="${issue.key}"]`)
        : context === "issues-table" ? page.locator(`[data-issue-row="${issue.key}"]`)
          : page.getByTestId("issue-attention");
    const root = host.getByTestId("issue-claim");
    await expect(root).toBeVisible();
    await root.scrollIntoViewIfNeeded();
    expect(await root.evaluate((element) => element.tagName)).toBe("SPAN");
    await expect(root.locator(".design-row, .design-card-header")).toHaveCount(0);
    const fields = await originalClaimFields(page, root, seed, context === "details");
    await readOriginalValueSurface({ root, fields }, CLAIM_KEY, context, width);
    if (mode === "head" && context === "details") {
      const full = await page.evaluate(({ at, heard, takeable }) => ({
        at: new Date(at).toLocaleString(), heard: new Date(heard).toLocaleString(),
        takeable: new Date(takeable).toLocaleString(),
      }), { at: seed.claim.at, heard: seed.lastSeen, takeable: seed.takeableAt });
      const facts = host.locator("[data-claim-facts]");
      await expect(facts).toHaveText(`Claimed by ${SESSION} · since ${full.at}. A claim marks who is implementing this issue, so two agents never take the same work. That session has missed its heartbeats without ending, last seen ${full.heard}. It keeps this issue until ${full.takeable}, when another agent may take it.`);
      const fact = await facts.elementHandle();
      try {
        expect(await root.evaluate((element, content) => element.contains(content), fact)).toBe(false);
      } finally {
        await fact?.dispose();
      }
      await expect(page.locator('[role="tooltip"][data-open]')).toHaveCount(0);
    }
    return {
      root, fields,
      aliases: await originalClaimAliases(page, root),
      ...(mode === "base" ? {} : {
        exercise: () => exerciseOriginalClaim(page, issue.key, context, root, seed),
      }),
    };
  },
}];
