import { expect, type Locator, type Page, type Request } from "@playwright/test";
import {
  agentRow,
  getUnsubscribeCalls,
  listedSession,
  setInterests,
  setListsState,
  setLiveSessions,
  setSessionLastSeen,
  setSessionState,
} from "./agents";
import {
  answerAsk,
  claimIssue,
  createAgentMessage,
  createAsk,
  createBroadcast,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createNamedVersion,
  createPriority,
  createProject,
  createProjectDocument,
  editArtifact,
  getArtifact,
  getAsk,
  getIssue,
  getIssueEvents,
  getMyState,
  patchIssue,
  putAgentState,
  putArchitectureSource,
  putProjectDefaultRepository,
  putStep,
  putStepCommits,
  requestApproval,
  reviewArtifact,
  syncArchitectureSource,
  uploadAgentPicture,
  uploadIssueFile,
  withOpenedAsk,
} from "./api";
import { seedProject } from "./ask-card";
import { recordClipboard } from "./clipboard";
import { seedFakeGithub } from "./fake-github-helpers";
import { tabTo, type TooltipCaseSeed, type TooltipCaseSurface } from "./foundation-tooltip-driver";
import { drawer, peekTrigger } from "./inbox-drawer";
import { inboxPane } from "./inbox-pane";
import { issueDetailsButton, issueDetailsRow } from "./issue-details";
import { gotoIssue } from "./issue-page";
import { expectOpeningLanded } from "./issue-page-g";
import {
  handoffFieldsOf,
  handoffFoldControl,
  handoffLineOf,
  historyHeading,
  historyPanel,
} from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { railAgentRow, railAgentsFold } from "./rail";
import { insertExternalLink } from "./seed";

const project = "TISS";
const worker = "c203cd9d-7f5d-4c68-9ab4-07bcf7d2a111";
const workerName = "Tooltip issue worker";
const fallbackName = "session:c203cd9d…";
const agent = { actor: { id: worker, kind: "session" as const }, as: "agent" as const };
const initialText = "The ledger keeps its original checkpoint.";
const revisedText = "The ledger keeps its revised checkpoint.";
const unsafeUrl = "javascript:alert(1)";
const plainUrl = "https://example.test/ledger-notes";
const repository = "acme/tooltip-ledger";
const pullUrl = `https://github.com/${repository}/pull/7`;
const pullTitle = "Ship the ledger checkpoint";
const unheldRoute = "role:unheld-tooltip-route";
const broadTopic = "notifications.dispatch.>";
const unknownWords =
  "The Envoy listener did not answer, so Dispatch cannot tell whether anyone receives this route.";
const refillingWords =
  "The Envoy listener is refilling its agent list, so Dispatch cannot tell yet whether anyone receives this route.";
const unreachableWords = `No running session holds ${unheldRoute} right now, so this issue's messages reach nobody at the moment. A session that is restarting or moving between boxes drops out of the listener for minutes and comes back under the same id, so this is a vacancy only when it is still true on a read ten minutes later; then staff the role, re-route it to a live holder, or clear the route and assign it.`;

function surface(
  page: Page,
  trigger: Locator,
  words: string | RegExp,
  focusTarget = trigger
): TooltipCaseSurface {
  return {
    trigger,
    focusTarget,
    words,
    reachByKeyboard: () => tabTo(page, focusTarget, `Issue tooltip ${String(words)}`),
  };
}

async function projectIssue(options: Parameters<typeof createIssue>[0] = { project, title: "Tooltip issue" }) {
  await createProject({ key: project, name: "Issue tooltip cases", default_assignee: "alice" });
  return createIssue({
    force: true,
    spec: `:::requirement{#tooltip-issue}\n${initialText}\n:::\n`,
    ...options,
  });
}

async function seedWorker(title = workerName): Promise<void> {
  await setLiveSessions([{
    ...listedSession(worker, title), roles: [], machine_id: "tooltip-issue-host", host: "tooltip-issue-host",
  }]);
}

async function openDetails(page: Page): Promise<Locator> {
  const button = issueDetailsButton(page);
  await tabTo(page, button, "Issue Details disclosure");
  if ((await button.getAttribute("aria-expanded")) !== "true") await page.keyboard.press("Enter");
  const panel = page.getByTestId("issue-header").getByTestId("issue-details");
  await expect(panel).toBeVisible();
  return panel;
}

async function outlineDevelopment(page: Page, issueKey: string): Promise<Locator> {
  await withIssuePage(page.context(), "alice");
  await gotoIssue(page, `/issues/${issueKey}/conversation`);
  await expectOpeningLanded(page);
  const details = page.getByTestId("desktop-margin-shell");
  if (!(await details.isVisible())) await page.keyboard.press("Shift+M");
  await expect(details).toBeVisible();
  const section = details.locator('[data-margin-section="development"]');
  const toggle = section.locator("h2 button");
  await tabTo(page, toggle, "Outline Development disclosure");
  if ((await toggle.getAttribute("aria-expanded")) !== "true") await page.keyboard.press("Enter");
  return section;
}

async function openInboxDrawer(page: Page, path: string): Promise<Locator> {
  await page.goto(path);
  await tabTo(page, peekTrigger(page), "Shell Inbox peek");
  await page.keyboard.press("Enter");
  await expect(drawer(page)).toBeVisible();
  return drawer(page);
}

const shellRoutes = [
  "inbox", "answers", "agents", "broadcasts", "broadcast", "agent-live", "agent-artifact",
  "machines", "machine", "issue", "priorities", "priority", "project", "project-document",
  "machine-login", "settings", "delivery", "pipeline", "person", "not-found",
] as const;
type ShellRoute = (typeof shellRoutes)[number];

async function shellPin(page: Page, route: ShellRoute): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await seedWorker();
  await putAgentState(worker, { pinned: true });
  const paths: Partial<Record<ShellRoute, string>> = {
    inbox: "/", answers: "/answers", agents: "/agents", broadcasts: "/agents/broadcasts",
    "agent-live": `/agents/${worker}/live`, machines: "/machines", machine: "/machines/tooltip-issue-host",
    priorities: "/priorities", project: `/projects/${project}/issues`, "machine-login": "/credentials/machine",
    settings: "/settings", delivery: "/delivery", pipeline: "/pipeline", person: "/people/alice",
    "not-found": "/tooltip-issue-not-found",
  };
  if (route === "broadcast") {
    const sent = await createBroadcast({ body: "A pinned-agent shell host.", delivery: "btw", session_ids: [worker] });
    paths.broadcast = `/agents/broadcasts/${sent.id}`;
  } else if (route === "agent-artifact") {
    const slug = await uploadAgentPicture(worker, "tooltip-shell.png");
    paths[route] = `/agents/${worker}/artifacts/${slug}`;
  } else if (route === "priority") {
    const priority = await createPriority({ title: "Pinned-agent shell priority" });
    paths.priority = `/priorities/${priority.id}`;
  } else if (route === "project-document") {
    const document = await createProjectDocument(project, { name: "tooltip-shell.md", content: initialText });
    paths[route] = `/projects/${project}/documents/${document.artifact.slug}`;
  }
  if (route === "issue") {
    await withIssuePage(page.context(), "alice");
    await gotoIssue(page, `/issues/${issue.key}/conversation`);
    await expectOpeningLanded(page);
    const navigation = page.getByRole("button", { name: "Open navigation", exact: true });
    await tabTo(page, navigation, "Outline shell navigation", "Shift+Tab");
    await page.keyboard.press("Enter");
    await expect(page.getByRole("dialog", { name: "Navigation", exact: true })).toBeVisible();
  } else {
    const path = paths[route];
    if (path === undefined) throw new Error(`No real shell page for ${route}`);
    await page.goto(path);
  }
  const fold = railAgentsFold(page);
  await expect(fold).toBeVisible();
  if ((await fold.getAttribute("aria-expanded")) !== "true") {
    await tabTo(page, fold, "Pinned agents disclosure");
    await page.keyboard.press("Enter");
  }
  const words = `Unpin ${workerName} from the sidebar`;
  return surface(page, railAgentRow(page, worker).getByRole("button", { name: words, exact: true }), words);
}

async function pinCase(page: Page, host: "header" | "activity" | "live"): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  if (host === "live") {
    await seedWorker();
    await page.goto(`/agents/${worker}/live`);
    return surface(page, page.getByTestId("agent-view-header").getByRole("button", { name: `Pin ${workerName}`, exact: true }), "Pin agent");
  }
  if (host === "header") {
    await page.goto(`/issues/${issue.key}/conversation`);
    return surface(page, page.getByTestId("issue-header").getByRole("button", { name: "Pin issue", exact: true }), "Pin issue");
  }
  const body = "Pin this particular activity event.";
  await createComment(issue.key, { body });
  await page.goto(`/issues/${issue.key}/activity`);
  const row = page.locator("#issue-activity-panel li[data-event-seq]").filter({ hasText: body });
  return surface(page, row.getByRole("button", { name: "Pin", exact: true }), "Pin");
}

async function openTooltipHistory(page: Page, issueKey: string, phone: boolean): Promise<void> {
  if (phone) await page.setViewportSize({ width: 390, height: 844 });
  await withIssuePage(page.context(), "alice");
  await gotoIssue(page, `/issues/${issueKey}/conversation`);
  await expectOpeningLanded(page);
  await page.keyboard.press("t");
  await page.keyboard.press("v");
  await expect(page).toHaveURL(new RegExp(`/issues/${issueKey}/activity$`, "u"));
  await expect(historyPanel(page)).toBeVisible();
  await expect(historyPanel(page), "t v focuses the existing History section").toBeFocused();
  await expect(historyHeading(page), "t v brings the History heading into view").toBeInViewport();
}

async function historyPinSurface(
  page: Page,
  {
    issueKey,
    eventId,
    root,
    at,
    timeRoot = root,
    pinFactSuffix = "-pin",
    reachByKeyboard,
  }: {
    issueKey: string;
    eventId: number;
    root: Locator;
    at: string;
    timeRoot?: Locator;
    pinFactSuffix?: string;
    reachByKeyboard: (trigger: Locator) => Promise<void>;
  }
): Promise<TooltipCaseSurface> {
  const trigger = root.getByRole("button", { name: /^(?:Pin|Unpin)$/u });
  const marker = `pinned_items:event:${eventId}`;
  const dismissed = (await getMyState())[issueKey]?.dismissed ?? [];
  expect(dismissed).not.toContain(marker);
  await expect(root).not.toHaveAttribute("tabindex");
  await expect(trigger).toHaveCount(1);
  expect(await trigger.evaluate((element) => element.tagName)).toBe("BUTTON");
  await expect(trigger).toBeEnabled();
  await expect(trigger).not.toHaveAttribute("title");
  await expect(trigger).not.toHaveAttribute("aria-activedescendant");
  await expect(root.getByRole("group", { name: /^(?:Pin|Unpin)$/u })).toHaveCount(0);
  const nativeId = await trigger.getAttribute("id");
  const nativeTabIndex = await trigger.getAttribute("tabindex");
  const timeFact = timeRoot.locator(`[data-timestamp-fact=${JSON.stringify(at)}]`);
  await expect(timeFact).toHaveCount(1);
  const timeFactId = await timeFact.getAttribute("id");
  if (timeFactId === null) throw new Error(`History event ${eventId}: the full instant has no identity`);
  const timestamp = timeRoot.locator(`time[datetime=${JSON.stringify(at)}][aria-describedby=${JSON.stringify(timeFactId)}]`);
  await expect(timestamp).toHaveCount(1);
  await expect(timestamp).not.toHaveAttribute("tabindex");
  const fullTime = await page.evaluate((instant) => new Date(instant).toLocaleString(), at);
  const fact = await ordinaryFact(root, "Pin");
  const factId = `${timeFactId}${pinFactSuffix}`;
  await expect(fact).toHaveAttribute("id", factId);
  await expect(fact).toHaveAttribute("data-pin-fact", factId);
  await expect(trigger).toHaveAttribute("aria-describedby", factId);
  const fullTimeFacts = async () => {
    await expect(timeFact.locator("dt")).toHaveText("Time");
    await ordinaryFact(timeFact.locator("dd"), fullTime);
    await expect(timeFact.locator("dd time")).toHaveAttribute("datetime", at);
    await expect(timeFact.locator("[tabindex]")).toHaveCount(0);
    await expect(timestamp).toHaveAttribute("aria-describedby", timeFactId);
    await expect(timestamp).not.toHaveAttribute("tabindex");
  };
  await fullTimeFacts();
  return {
    ...surface(page, trigger, "Pin"),
    reachByKeyboard: () => reachByKeyboard(trigger),
    revealFacts: async () => {
      const original = await trigger.elementHandle();
      if (original === null) throw new Error(`History event ${eventId}: the native Pin is absent`);
      const assertPin = async (pinned: boolean) => {
        await expect(trigger).toHaveAccessibleName(pinned ? "Unpin" : "Pin");
        await expect(trigger).toHaveAttribute("aria-pressed", String(pinned));
        await expect(trigger).toHaveAttribute("aria-describedby", factId);
        await expect(fact).toHaveText(pinned ? "Unpin" : "Pin");
        await expect(fact).toHaveAttribute("id", factId);
        await expect(fact).toHaveAttribute("data-pin-fact", factId);
        await expect(fact).not.toHaveAttribute("tabindex");
        await expect(trigger).toBeFocused();
        expect(await trigger.evaluate((element, node) => element === node, original)).toBe(true);
        expect(await trigger.getAttribute("id")).toBe(nativeId);
        expect(await trigger.getAttribute("tabindex")).toBe(nativeTabIndex);
        await fullTimeFacts();
        await expect(page.getByRole("tooltip")).toHaveCount(0);
      };
      const path = `/api/v1/me/issues/${issueKey}/state`;
      const keyWrite = async (key: "Enter" | "Space", pinned: boolean) => {
        const expected = pinned ? [...dismissed, marker] : dismissed;
        const answer = page.waitForResponse((response) =>
          response.request().method() === "PUT" && response.url().endsWith(path) &&
          Array.isArray(response.request().postDataJSON()?.dismissed)
        );
        await page.keyboard.press(key);
        const response = await answer;
        expect(response.status()).toBe(200);
        expect(response.request().postDataJSON()).toMatchObject({ dismissed: expected });
        await expect.poll(async () => (await getMyState())[issueKey]?.dismissed ?? []).toEqual(expected);
        await assertPin(pinned);
      };
      try {
        await assertPin(false);
        await keyWrite("Enter", true);
        await keyWrite("Space", false);
        const before = await trigger.boundingBox();
        const { promise: held, resolve: release } = Promise.withResolvers<void>();
        const handler = async (route: Parameters<Parameters<Page["route"]>[1]>[0]) => {
          if (route.request().method() !== "PUT" ||
              !Array.isArray(route.request().postDataJSON()?.dismissed)) return route.continue();
          await held;
          await route.fulfill({ status: 400, contentType: "application/json", body: JSON.stringify({ error: "Pin refused" }) });
        };
        const pattern = `**${path}`;
        await page.route(pattern, handler);
        try {
          const request = page.waitForRequest((sent) =>
            sent.method() === "PUT" && sent.url().endsWith(path) &&
            Array.isArray(sent.postDataJSON()?.dismissed)
          );
          await page.keyboard.press("Enter");
          expect((await request).postDataJSON()).toMatchObject({ dismissed: [...dismissed, marker] });
          const pinned = root.getByRole("button", { name: "Unpin", exact: true });
          await expect(pinned).toHaveAttribute("aria-pressed", "true");
          await expect(fact).toHaveText("Unpin");
          await expect(pinned).toHaveAttribute("aria-describedby", factId);
          expect(await pinned.boundingBox()).toEqual(before);
          await assertPin(true);
          await expect.poll(async () => (await getMyState())[issueKey]?.dismissed ?? []).toEqual(dismissed);
          release();
          await expect(trigger).toHaveAttribute("aria-pressed", "false");
          await expect(fact).toHaveText("Pin");
          await expect(trigger).toHaveAttribute("aria-describedby", factId);
          await assertPin(false);
          await expect.poll(async () => (await getMyState())[issueKey]?.dismissed ?? []).toEqual(dismissed);
        } finally {
          release();
          await page.unroute(pattern, handler);
        }
        return fact;
      } finally {
        await original.dispose();
      }
    },
  };
}

async function outlinePin(page: Page, phone = false): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await patchIssue(issue.key, { status: "in_progress" });
  await patchIssue(issue.key, { priority: 1 });
  const updates = (await getIssueEvents(issue.key, { limit: 100, order: "desc" }))
    .filter((event) => event.type === "issue.updated");
  const [event, older] = updates;
  if (event === undefined || older === undefined) throw new Error("The two real history updates are absent");
  await openTooltipHistory(page, issue.key, phone);
  const history = historyPanel(page);
  const row = history.locator(`li[data-history-entry="event:${event.id}"][data-event-seq="${event.seq}"]`);
  await expect(row).toContainText("updated the issue");
  const olderPin = history.locator(`li[data-history-entry="event:${older.id}"]`)
    .getByRole("button", { name: "Pin", exact: true });
  return historyPinSurface(page, {
    issueKey: issue.key, eventId: event.id, root: row, at: event.created_at,
    reachByKeyboard: async (trigger) => {
      await page.keyboard.press("t");
      await page.keyboard.press("v");
      await expect(historyPanel(page), "t v returns to the existing History section").toBeFocused();
      await expect(historyHeading(page)).toBeInViewport();
      await page.keyboard.press("Tab");
      await expect(trigger).toBeFocused();
      await page.keyboard.press("Tab");
      await expect(olderPin).toBeFocused();
      await page.keyboard.press("Shift+Tab");
      await expect(trigger).toBeFocused();
    },
  });
}

async function outlineUploadPin(page: Page, phone: boolean): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  const image = {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
  };
  const older = await uploadIssueFile(issue.key, { ...image, name: "tooltip-history-older.png" });
  const uploaded = await uploadIssueFile(issue.key, { ...image, name: "tooltip-history-upload.png" });
  const event = (await getIssueEvents(issue.key, { limit: 100 })).find((each) =>
    each.type === "artifact.created" && each.payload.artifact.id === uploaded.artifact.id
  );
  if (event === undefined) throw new Error("The real uploaded file has no history event");
  await openTooltipHistory(page, issue.key, phone);
  const run = historyPanel(page).locator('[data-history-uploads="2"]');
  const file = run.locator(`[data-history-entry="file:${event.id}"]`);
  const link = file.getByRole("link", { name: "tooltip-history-upload.png", exact: true });
  const olderLink = run.getByRole("link", { name: "tooltip-history-older.png", exact: true });
  await expect(link).toHaveAttribute("href", `/issues/${issue.key}/artifacts/${uploaded.artifact.slug}`);
  await expect(olderLink).toHaveAttribute("href", `/issues/${issue.key}/artifacts/${older.artifact.slug}`);
  await expect(run).toHaveAttribute("data-event-seq", String(event.seq));
  return historyPinSurface(page, {
    issueKey: issue.key, eventId: event.id, root: file, at: event.created_at,
    timeRoot: run, pinFactSuffix: `-pin-${event.id}`,
    reachByKeyboard: async (trigger) => {
      await tabTo(page, link, "History upload's existing file link");
      await page.keyboard.press("Tab");
      await expect(trigger).toBeFocused();
      await page.keyboard.press("Tab");
      await expect(olderLink).toBeFocused();
      await page.keyboard.press("Shift+Tab");
      await expect(trigger).toBeFocused();
    },
  });
}

async function outlineHandoffPin(page: Page, reported: boolean, phone: boolean): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await seedWorker();
  const summary = "The recorded handoff keeps its full facts.";
  const handoff = await createHandoff(issue.key, "implementer", { summary }, agent.actor);
  expect(handoff).toMatchObject({ issue_key: issue.key, phase: "implementer", version: 1, author: agent.actor });
  const event = (await getIssueEvents(issue.key, { limit: 100 })).find((each) =>
    each.type === "handoff.recorded" && each.payload.handoff_id === handoff.id
  );
  if (event === undefined) throw new Error("The real handoff has no recorded event to pin");
  const run = reported ? crypto.randomUUID() : undefined;
  if (run !== undefined) {
    await putStep(issue.key, run, {
      agent: `legion-tiss-${issue.key.toLowerCase()}-implementer`, generation: 1, kind: "step",
      role: "implementer", step: 2, task: "default", type: "implementation",
      started_at: started, ended_at: ended, result: "passed", report: handoff.id,
    });
  }
  await openTooltipHistory(page, issue.key, phone);
  const line = handoffLineOf(page, handoff.id);
  const entry = line.locator("xpath=ancestor::li[1]");
  await expect(line).toContainText("recorded the implementer handoff, version 1");
  await expect(entry).toHaveAttribute("data-history-entry", run === undefined ? `handoff:${handoff.id}` : `run:${run}`);
  await expect(entry).toHaveAttribute("data-event-seq", String(run === undefined ? event.seq : 0));
  if (run === undefined) {
    await expect(entry).not.toHaveAttribute("data-step-run");
  } else {
    await expect(entry).toHaveAttribute("data-step-run", run);
    await expect(historyPanel(page).locator(`[data-history-entry="handoff:${handoff.id}"]`)).toHaveCount(0);
  }
  const author = line.getByRole("link", { name: workerName, exact: true });
  await expect(author).toHaveAttribute("href", `/agents/${worker}/live`);
  const fold = handoffFoldControl(page, handoff.id);
  const fields = handoffFieldsOf(page, handoff.id).filter({ has: page.locator("dt", { hasText: /^Summary$/u }) });
  await expect(fields).toContainText(summary);
  return historyPinSurface(page, {
    issueKey: issue.key, eventId: event.id, root: line, at: handoff.created_at,
    reachByKeyboard: async (trigger) => {
      await tabTo(page, author, "Handoff's existing author link");
      await page.keyboard.press("Tab");
      await expect(trigger).toBeFocused();
      await page.keyboard.press("Tab");
      await expect(fold).toBeFocused();
      await expect(fold).toHaveAccessibleName("Hide fields");
      await page.keyboard.press("Space");
      await expect(fold).toHaveAttribute("aria-expanded", "false");
      await expect(fold).toHaveAccessibleName("Show fields");
      await expect(fields).toHaveCount(0);
      await expect(fold).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(fold).toHaveAttribute("aria-expanded", "true");
      await expect(fold).toHaveAccessibleName("Hide fields");
      await expect(fields).toContainText(summary);
      await expect(fold).toBeFocused();
      await page.keyboard.press("Shift+Tab");
      await expect(trigger).toBeFocused();
    },
  });
}

type AuthorKind = "person" | "session" | "untitled";

async function preserveFallback(
  page: Page,
  target: Locator,
  fallbackLink: Locator
): Promise<void> {
  await tabTo(page, fallbackLink, "Untitled session full-id link");
  await expect(fallbackLink).toBeFocused();
  const popup = page.locator('[role="tooltip"][data-open]');
  await expect(popup).toHaveText(worker);
  const popupId = await popup.getAttribute("id");
  expect(popupId).toBeTruthy();
  await expect.poll(async () => (await fallbackLink.getAttribute("aria-describedby"))?.split(/\s+/u) ?? []).toContain(popupId);
  await page.keyboard.press("Escape");
  await tabTo(page, target, "Untitled author outer tooltip");
}

async function activityAuthor(page: Page, kind: AuthorKind): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await seedWorker(kind === "untitled" ? "" : workerName);
  const body = `Activity author ${kind} is independent from its state and time.`;
  await createComment(issue.key, { body }, kind === "person" ? {} : agent);
  await page.goto(`/issues/${issue.key}/activity`);
  const row = page.locator("#issue-activity-panel li[data-event-seq]").filter({ hasText: body });
  const trigger = row.locator("span.truncate.font-medium");
  const link = trigger.locator(`[data-agent-name="${worker}"] a[href]`);
  const words = kind === "person" ? "alice" : kind === "untitled" ? fallbackName : workerName;
  const result = surface(page, trigger, words, kind === "session" ? link : trigger);
  return kind !== "untitled" ? result : {
    ...result,
    reachByKeyboard: () => preserveFallback(page, trigger, link),
  };
}

async function staleDocument(document: boolean) {
  const issue = await projectIssue();
  const created = document
    ? await createProjectDocument(project, { name: "tooltip-approval.md", content: initialText })
    : undefined;
  const id = created?.artifact.id ?? issue.primary_artifact_id;
  await reviewArtifact(id, { state: "approved" });
  await editArtifact(id, { ops: [{ op: "replace", find: initialText, with: revisedText }] }, agent);
  await expect.poll(async () => (await getArtifact(id)).approval?.state).toBe("stale");
  const approval = (await getArtifact(id)).approval;
  if (approval === undefined || approval.state !== "stale") throw new Error("The real approval is not stale");
  return { issue, id, approval, slug: created?.artifact.slug };
}

async function earlierApproval(
  page: Page,
  host: "conversation" | "agents-shell" | "inbox" | "document" | "outline"
): Promise<TooltipCaseSurface> {
  await seedWorker();
  const seeded = await staleDocument(host === "document");
  const requested = withOpenedAsk(await requestApproval(seeded.id, {}, agent));
  const approved = requested.ask.approval?.approved;
  if (approved === undefined) throw new Error("The second approval request has no previous approval");
  let card: Locator;
  if (host === "agents-shell") {
    card = (await openInboxDrawer(page, "/agents")).locator(`[data-ask-card="${requested.ask.id}"]`);
  } else if (host === "inbox") {
    await reviewArtifact(seeded.id, { state: "approved" });
    await createComment(seeded.issue.key, { ask_id: requested.ask.id, body: "Read this approval again." });
    await createComment(seeded.issue.key, { ask_id: requested.ask.id, body: "The approved record remains available." }, agent);
    await page.goto(`/?item=reply:${requested.ask.id}`);
    card = inboxPane(page).locator("header").first();
  } else if (host === "document") {
    await page.goto(`/projects/${project}/documents/${seeded.slug}`);
    card = page.locator(`[data-margin-item="${requested.ask.id}"] [data-ask-card="${requested.ask.id}"]`);
  } else if (host === "outline") {
    await withIssuePage(page.context(), "alice");
    await gotoIssue(page, `/issues/${seeded.issue.key}/threads/${requested.ask.id}`);
    card = page.locator(`[data-thread-record="${requested.ask.id}"] [data-thread-entry="${requested.ask.id}"] [data-ask-body]`);
  } else {
    await page.goto(`/issues/${seeded.issue.key}/conversation`);
    card = page.locator(`[data-turn="ask:${requested.ask.id}"] [data-ask-card="${requested.ask.id}"]`);
  }
  const trigger = card.locator("p").filter({ hasText: /^Approved at version /u })
    .locator(`time[datetime=${JSON.stringify(approved.at)}]`);
  await expect(trigger).toHaveCount(1);
  const owner = host === "outline" ? card.getByRole("button", { name: "Show diff", exact: true }) : trigger;
  if (host !== "outline") return surface(page, trigger, approved.at);
  await expect(trigger).not.toHaveAttribute("tabindex");
  return { ...surface(page, trigger, approved.at, owner), revealFacts: async () => trigger };
}

async function reply(page: Page, host: "issue" | "agents"): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  if (host === "issue") {
    const post = await createComment(issue.key, { body: "A conversation turn that can be replied to." });
    await page.goto(`/issues/${issue.key}/conversation`);
    return surface(page, page.locator(`[data-turn="comment:${post.id}"]`).getByRole("button", { name: "Reply", exact: true }), "Reply");
  }
  await seedWorker();
  const message = await createAgentMessage(worker, { body: "A targeted message that can be replied to.", delivery: "btw" });
  await page.goto("/agents");
  const row = agentRow(page, worker);
  const toggle = row.locator("button[data-agent-toggle]");
  await tabTo(page, toggle, "Agent conversation disclosure");
  if ((await toggle.getAttribute("aria-expanded")) !== "true") await page.keyboard.press("Enter");
  const turn = row.locator(`[data-turn="message:${message.id}"]`);
  return surface(page, turn.getByRole("button", { name: "Reply", exact: true }), "Reply");
}

async function approvalReviewsByKeyboard(
  page: Page,
  trigger: Locator,
  version: number,
  at: string | undefined
): Promise<void> {
  for (const key of ["Enter", "Space"] as const) {
    await expect(trigger).toBeFocused();
    await page.keyboard.press(key);
    const reviews = page.getByRole("dialog", { name: "Reviews", exact: true });
    await expect(reviews).toBeVisible();
    await expect(page.getByRole("tooltip"), "Reviews closes its background approval popup").toHaveCount(0);
    await expect(reviews).toContainText("alice");
    await expect(reviews).toContainText(`approved v${version}`);
    if (at !== undefined) {
      await expect(reviews.locator(`time[datetime=${JSON.stringify(at)}]`)).toBeVisible();
    }
    if (key === "Enter") {
      const close = reviews.getByRole("button", { name: "Close", exact: true });
      await tabTo(page, close, "Reviews Close");
      await page.keyboard.press("Enter");
    } else {
      await page.keyboard.press("Escape");
    }
    await expect(reviews).toHaveCount(0);
    await expect(trigger, "Reviews returns focus to its original approval button").toBeFocused();
  }
}

async function approvalChip(
  page: Page,
  host: "issue" | "outline" | "inbox" | "inbox-phone" | "plan" | "dashboard" | "outline-dashboard"
): Promise<TooltipCaseSurface> {
  const seeded = await staleDocument(false);
  let approval = seeded.approval;
  let scope: Locator;
  const suppressed = host === "outline" || host === "dashboard" || host === "outline-dashboard";
  if (host === "inbox" || host === "inbox-phone") {
    await seedWorker();
    const request = withOpenedAsk(await requestApproval(seeded.id, {}, agent));
    await reviewArtifact(seeded.id, { state: "approved" });
    await createComment(seeded.issue.key, { ask_id: request.ask.id, body: "Keep the reviewed request readable." });
    await createComment(seeded.issue.key, { ask_id: request.ask.id, body: "The latest checkpoint has changed." }, agent);
    await editArtifact(seeded.id, {
      ops: [{ op: "replace", find: revisedText, with: "The ledger keeps its third checkpoint." }],
    }, agent);
    await expect.poll(async () => (await getArtifact(seeded.id)).approval?.state).toBe("stale");
    const current = (await getArtifact(seeded.id)).approval;
    if (current === undefined || current.state !== "stale") throw new Error("The reviewed Inbox document did not become stale");
    approval = current;
    if (host === "inbox-phone") await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`/?item=reply:${request.ask.id}`);
    scope = host === "inbox-phone"
      ? inboxPane(page).getByTestId("inbox-pane-scroller")
      : inboxPane(page).locator("header").first();
  } else if (host === "plan") {
    const made = await createIssueArtifact(seeded.issue.key, { name: "plan.md", content: initialText });
    await reviewArtifact(made.artifact.id, { state: "approved" });
    await editArtifact(made.artifact.id, {
      ops: [{ op: "replace", find: initialText, with: revisedText }],
    }, agent);
    const current = (await getArtifact(made.artifact.id)).approval;
    if (current === undefined || current.state !== "stale") throw new Error("The plan approval is not stale");
    approval = current;
    await page.goto(`/issues/${seeded.issue.key}/plan`);
    scope = page.getByTestId("plan-approval");
  } else if (host === "dashboard" || host === "outline-dashboard") {
    if (host === "outline-dashboard") await withIssuePage(page.context(), "alice");
    await gotoIssue(page, `/issues/${seeded.issue.key}/dashboard`);
    scope = page.getByTestId(`dashboard-item-stale-${seeded.id}`);
  } else if (host === "outline") {
    await withIssuePage(page.context(), "alice");
    await gotoIssue(page, `/issues/${seeded.issue.key}/conversation`);
    await expectOpeningLanded(page);
    scope = page.getByTestId("issue-state-actions");
  } else {
    await page.goto(`/issues/${seeded.issue.key}/conversation`);
    scope = page.getByTestId("issue-header");
  }
  if (host === "outline") {
    const button = scope.locator(`button[data-approval-artifact=${JSON.stringify(seeded.id)}]`);
    const facts = scope.locator(`[data-approval-facts=${JSON.stringify(seeded.id)}]`);
    await expect(button).toHaveText("Approved v1 · latest v2");
    await expect(facts).toHaveText("Approved at version 1; the latest version is 2");
    const factId = await facts.getAttribute("id");
    if (factId === null) throw new Error("The outline approval facts have no identity");
    await expect(button).toHaveAttribute("aria-describedby", factId);
    const original = await button.elementHandle();
    if (original === null) throw new Error("The outline approval button is absent");
    await tabTo(page, button, "Outline initial approval");
    await reviewArtifact(seeded.id, { state: "approved" });
    await expect(button).toHaveText("Approved v2");
    await expect(button).toBeFocused();
    await expect(facts).toHaveCount(0);
    await expect(button).not.toHaveAttribute("aria-describedby");
    await createNamedVersion(seeded.id, "Outline checkpoint after approval");
    await expect(button).toHaveText("Approved v2 · latest v3");
    await expect(button).toBeFocused();
    expect(await button.evaluate((element, node) => element === node, original)).toBe(true);
    await expect(facts).toHaveText("Approved at version 2; the latest version is 3");
    await expect(facts).toHaveAttribute("id", factId);
    await expect(button).toHaveAttribute("aria-describedby", factId);
    await expect(page.getByRole("tooltip")).toHaveCount(0);
    const current = (await getArtifact(seeded.id)).approval;
    if (current === undefined || current.state !== "stale") throw new Error("The outline approval did not become stale");
    expect(current).toMatchObject({ version: 2, latest_version: 3 });
    approval = current;
    await page.keyboard.press("Tab");
    await original.dispose();
  }
  const words = `Approved at version ${approval.version}; the latest version is ${approval.latest_version}`;
  const trigger = scope.getByRole("button", { name: suppressed
    ? `Approved v${approval.version} · latest v${approval.latest_version}`
    : `Approved v${approval.version} · changed since`, exact: true });
  return {
    ...surface(page, trigger, words),
    reachByKeyboard: async () => {
      await tabTo(page, trigger, `${host} ApprovalChip`);
      await approvalReviewsByKeyboard(page, trigger, approval.version ?? approval.latest_version, approval.at);
      if (!suppressed) await approvalPopup(page, trigger, words);
    },
    ...(suppressed ? {
      revealFacts: async () => {
        const facts = await ordinaryFact(scope, words);
        await expect(facts).toHaveAttribute("data-approval-facts", seeded.id);
        const id = await facts.getAttribute("id");
        if (id === null) throw new Error(`${host}: the complete approval facts have no identity`);
        expect((await trigger.getAttribute("aria-describedby"))?.split(/\s+/u)).toContain(id);
        return facts;
      },
    } : {}),
  };
}

async function approvalPopup(page: Page, trigger: Locator, words: string): Promise<void> {
  const popup = page.getByRole("tooltip");
  await expect(popup, words).toHaveCount(1);
  await expect(popup).toBeVisible();
  await expect(popup).toHaveText(words);
  const id = await popup.getAttribute("id");
  if (id === null) throw new Error("The approval popup has no description identity");
  expect((await trigger.getAttribute("aria-describedby"))?.split(/\s+/u)).toContain(id);
}

type ApprovalCaller = "header" | "artifacts" | "documents";
type ApprovalDocumentOwner = "issue" | "project" | "primary";

async function approvalCaller(
  page: Page,
  caller: ApprovalCaller,
  owner: ApprovalDocumentOwner,
  view: "current" | "version" | "diff" = "current"
): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  const name = "tooltip-approval.md";
  const created = owner === "primary" ? undefined : owner === "project"
    ? await createProjectDocument(project, { name, content: initialText })
    : await createIssueArtifact(issue.key, { name, content: initialText });
  const id = created?.artifact.id ?? issue.primary_artifact_id;
  const reviewed = await reviewArtifact(id, { state: "approved" });
  expect(reviewed.version, "The independent first-version seed").toBe(1);
  await editArtifact(id, {
    ops: [{ op: "replace", find: initialText, with: revisedText }],
    summary: "Revised checkpoint",
  }, agent);
  const artifact = await getArtifact(id);
  expect(artifact.approval).toMatchObject({ state: "stale", version: 1, latest_version: 2, at: reviewed.created_at });
  const documentPath = owner === "project"
    ? `/projects/${project}/documents/${artifact.slug}`
    : `/issues/${issue.key}/artifacts/${artifact.slug}`;
  const copied = await recordClipboard(page);
  await page.goto(caller === "header" ? `${documentPath}${view === "current" ? "" : "?v=1"}`
    : caller === "artifacts" ? `/issues/${issue.key}/artifacts` : `/projects/${project}/documents`);
  const root = caller === "header" ? page.getByTestId("artifact-header")
    : caller === "artifacts" ? page.getByTestId(`artifact-${artifact.slug}`)
    : page.getByRole("listitem", { name: artifact.name, exact: true });
  const trigger = root.locator('[data-row-fragment="approval"] button[aria-haspopup="dialog"]');
  const copy = root.getByRole("button", { name: /^Copy reference/u });
  await expect(root).toBeVisible();
  await expect(trigger).toHaveText("Approved v1 · changed since");
  await expect(trigger).not.toHaveAttribute("title");
  const original = await trigger.elementHandle();
  if (original === null) throw new Error(`${caller}: the native approval button is absent`);
  const description = await trigger.getAttribute("aria-describedby");
  await tabTo(page, copy, `${caller} Copy reference`);
  await page.keyboard.press("Enter");
  const reference = owner === "primary"
    ? `dispatch://${issue.key}/spec`
    : `dispatch://${owner === "project" ? project : issue.key}/artifact/${artifact.slug}`;
  expect(await copied()).toEqual([`${reference}${caller === "header" && view !== "current" ? "@v1" : ""}`]);
  if (view === "diff") {
    const diff = root.getByRole("button", { name: "Diff vs current", exact: true });
    await tabTo(page, diff, `${owner} document Diff`);
    await page.keyboard.press("Enter");
    await expect(root.getByRole("button", { name: "Show version", exact: true })).toBeVisible();
  }
  await trigger.hover();
  await approvalPopup(page, trigger, "Approved at version 1; the latest version is 2");
  await page.mouse.move(0, 0);
  await tabTo(page, trigger, `${caller} initial approval`);
  await approvalPopup(page, trigger, "Approved at version 1; the latest version is 2");
  await approvalReviewsByKeyboard(page, trigger, 1, reviewed.created_at);
  if (caller === "header") {
    let writes = 0;
    const countReview = (request: Request) => {
      if (request.method() === "POST" && request.url().endsWith(`/api/v1/artifacts/${id}/reviews`)) writes++;
    };
    page.on("request", countReview);
    try {
      const requestChanges = root.getByRole("button", { name: "Request changes", exact: true });
      await tabTo(page, requestChanges, "Document Request changes");
      await page.keyboard.press("Space");
      const dialog = page.getByRole("dialog", { name: "Request changes", exact: true });
      const reason = dialog.getByRole("textbox", { name: "Reason", exact: true });
      await expect(reason).toBeFocused();
      await page.keyboard.type("   ");
      await page.keyboard.press("Control+Enter");
      const submit = dialog.getByRole("button", { name: "Request changes", exact: true });
      await tabTo(page, submit, "Empty change request submit");
      await page.keyboard.press("Enter");
      await expect(dialog.getByText("Say what needs to change.", { exact: true })).toBeVisible();
      expect(writes, "Whitespace cannot send a review").toBe(0);
      expect((await getArtifact(id)).approval).toMatchObject({ state: "stale", version: 1, latest_version: 2 });
      await expect(dialog).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      await expect(requestChanges).toBeFocused();
    } finally {
      page.off("request", countReview);
    }
    const approve = root.getByRole("button", { name: "Approve v2", exact: true });
    await tabTo(page, approve, "Approve the actual latest document version");
    await page.keyboard.press("Enter");
  } else {
    await reviewArtifact(id, { state: "approved" });
  }
  await expect.poll(async () => (await getArtifact(id)).approval?.state).toBe("approved");
  await expect(trigger).toHaveText("Approved v2");
  await expect(trigger, "A current approval remains an enabled Reviews button").toBeEnabled();
  expect(await trigger.evaluate((element, node) => element === node, original)).toBe(true);
  await expect(page.getByRole("tooltip")).toHaveCount(0);
  await expect.poll(() => trigger.getAttribute("aria-describedby")).toBe(description);
  await trigger.hover();
  await page.waitForTimeout(400);
  await expect(page.getByRole("tooltip"), "A current approval has no stale pointer facts").toHaveCount(0);
  await page.mouse.move(0, 0);
  if (caller === "header") {
    const changes = root.getByRole("button", { name: "Request changes", exact: true });
    await tabTo(page, changes, "Header current approval's existing successor");
    await page.keyboard.press("Shift+Tab");
    await expect(trigger, "Request changes follows the same current approval button").toBeFocused();
  } else {
    await tabTo(page, trigger, `${caller} current approval`);
  }
  await page.waitForTimeout(400);
  await expect(page.getByRole("tooltip"), "A current approval has no stale keyboard facts").toHaveCount(0);
  await createNamedVersion(id, "Checkpoint after the second approval");
  await expect(trigger).toHaveText("Approved v2 · changed since");
  expect(await trigger.evaluate((element, node) => element === node, original)).toBe(true);
  const current = await getArtifact(id);
  expect(current.approval).toMatchObject({ state: "stale", version: 2, latest_version: 3 });
  const approval = current.approval;
  if (approval === undefined) throw new Error("The latest approval disappeared");
  await page.keyboard.press("Tab");
  await expect(page.getByRole("tooltip")).toHaveCount(0);
  await original.dispose();
  return {
    ...surface(page, trigger, "Approved at version 2; the latest version is 3"),
    reachByKeyboard: async () => {
      const title = root.getByRole("link", { name: artifact.name, exact: true });
      if (caller === "header") {
        await tabTo(page, copy, "Header Copy before Approval");
      } else {
        await tabTo(page, title, `${caller} document title`);
        await page.keyboard.press("Tab");
        await expect(caller === "artifacts" ? root.locator("time") : copy).toBeFocused();
      }
      await page.keyboard.press("Tab");
      await expect(trigger, `${caller}: native previous control leads to Approval`).toBeFocused();
      await page.keyboard.press("Tab");
      if (caller === "header") {
        const approve = root.getByRole("button", { name: "Approve v3", exact: true });
        const changes = root.getByRole("button", { name: "Request changes", exact: true });
        const version = root.getByRole("button", { name: /^Version /u });
        await expect(approve).toBeFocused();
        await page.keyboard.press("Tab");
        await expect(changes).toBeFocused();
        await page.keyboard.press("Tab");
        await expect(version).toBeFocused();
        await page.keyboard.press("Enter");
        const search = page.getByRole("combobox", { name: "Search versions", exact: true });
        await expect(search).toBeFocused();
        await page.keyboard.type("no checkpoint version matches");
        await expect(page.getByText("No version matches that.", { exact: true })).toBeVisible();
        await page.keyboard.press("Escape");
        await expect(version).toBeFocused();
        await page.keyboard.press("Shift+Tab");
        await expect(changes).toBeFocused();
        await page.keyboard.press("Shift+Tab");
        await expect(approve).toBeFocused();
      } else {
        const next = caller === "artifacts" ? copy : owner === "issue"
          ? root.getByRole("link", { name: issue.key, exact: true }) : root.locator("time");
        await expect(next).toBeFocused();
      }
      await page.keyboard.press("Shift+Tab");
      await expect(trigger).toBeFocused();
      await approvalReviewsByKeyboard(page, trigger, 2, approval.at);
      await approvalPopup(page, trigger, "Approved at version 2; the latest version is 3");
    },
  };
}

async function connection(page: Page, document: boolean): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  if (document) {
    const created = await createProjectDocument(project, { name: "tooltip-connection.md", content: initialText });
    await page.goto(`/projects/${project}/documents/${created.artifact.slug}`);
  } else {
    await page.goto(`/issues/${issue.key}/spec`);
  }
  const scope = document ? page.getByTestId("artifact-header") : page.getByTestId("issue-tabs");
  const trigger = scope.getByRole("status", { name: "connected", exact: true });
  await expect(trigger).toBeVisible();
  return surface(page, trigger, "connected");
}

async function openDecision(page: Page, document: boolean): Promise<TooltipCaseSurface> {
  const words = "Which checkpoint should the ledger keep?";
  const content = `# Checkpoint\n\n:::ask{#checkpoint urgency="high" multiple="false"}\n${words}\n\n- The first checkpoint\n- The second checkpoint\n:::\n`;
  if (document) {
    await createProject({ key: project, name: "Open decision document" });
    const created = await createProjectDocument(project, {
      name: "tooltip-decisions.md", content,
    }, agent);
    await page.goto(`/projects/${project}/documents/${created.artifact.slug}`);
  } else {
    await seedProject();
    const issue = await createIssue({
      project: "DEMO", title: "A checkpoint decision", spec: content, force: true,
    }, agent);
    await page.goto(`/issues/${issue.key}/spec`);
  }
  const nav = page.getByRole("navigation", { name: "Open decisions", exact: true });
  const trigger = nav.locator('a[href^="#b-"]');
  await expect(trigger).toHaveCount(1);
  await expect(trigger).toHaveText(words);
  return surface(page, trigger, words);
}

async function architectureSource(files: Record<string, string>): Promise<void> {
  await seedFakeGithub({ [repository]: { contents: "read", installation_id: 101, files } });
  await putArchitectureSource(project, { branch: "main", repo: repository });
  expect((await syncArchitectureSource(project, repository)).last_error).toBeNull();
}

async function githubLink(
  page: Page,
  site: "unsafe" | "plain" | "pull" | "child" | "architecture" | "outline-plain" | "outline-unsafe"
): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  if (site === "pull") {
    await seedFakeGithub({ [repository]: {
      contents: "read", pull_requests: "read", installation_id: 101,
      pulls: { "7": { head_sha: "1111111111111111111111111111111111111111", state: "open", title: pullTitle } },
    } });
  }
  const unsafe = site === "unsafe" || site === "child" || site === "architecture" || site === "outline-unsafe";
  const url = unsafe ? unsafeUrl : site === "pull" ? pullUrl : plainUrl;
  let owner = issue;
  if (site === "child") owner = await createIssue({ project, parent: issue.key, title: "Child with an unsafe historical link", force: true });
  if (unsafe) await insertExternalLink(owner.key, url);
  else await patchIssue(owner.key, { external_links: [{ kind: site === "pull" ? "github_pr" : "url", url }] });
  let scope: Locator;
  if (site === "outline-plain" || site === "outline-unsafe") {
    scope = await outlineDevelopment(page, issue.key);
  } else if (site === "child") {
    await page.goto(`/issues/${issue.key}/children`);
    scope = page.locator("#issue-children-panel li").filter({ has: page.locator(`a[href="/issues/${owner.key}"]`) });
  } else if (site === "architecture") {
    await architectureSource({ "ledger.md": "---\ntitle: Ledger\n---\nThe ledger.\n" });
    await patchIssue(issue.key, { status: "todo", components: { mode: "explicit", ids: ["ledger"] } });
    await page.goto(`/projects/${project}/architecture?component=ledger`);
    scope = page.getByTestId(`work-${issue.key}`);
  } else {
    await page.goto(`/issues/${issue.key}/conversation`);
    await openDetails(page);
    scope = issueDetailsRow(page, site === "pull" ? "pull-requests" : "links");
  }
  const trigger = unsafe ? scope.getByText(unsafeUrl, { exact: true }).locator("..") : scope.locator(`a[href=${JSON.stringify(url)}]`);
  const actualTrigger = unsafe && site !== "outline-unsafe" ? scope.getByText(unsafeUrl, { exact: true }) : trigger;
  const words = site === "outline-unsafe" ? `${unsafeUrl}(unsafe external link)` : unsafe
    ? `Unsafe external link, not opened: ${url}` : site === "pull" ? `${repository}#7: ${pullTitle}` : url;
  if (site === "pull") await expect(actualTrigger).toContainText(pullTitle);
  if (site === "outline-plain" || site === "outline-unsafe") {
    const focusTarget = site === "outline-plain" ? actualTrigger : scope.locator("h2 button");
    await expect(actualTrigger).not.toHaveAttribute("tabindex");
    return { ...surface(page, actualTrigger, words, focusTarget), revealFacts: async () => actualTrigger };
  }
  return surface(page, actualTrigger, words);
}

async function retiredComponent(page: Page, outline: boolean): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  const retained = { "ledger.md": "---\ntitle: Ledger\n---\nThe ledger.\n" };
  await architectureSource({ ...retained, "old-queue.md": "---\ntitle: Old queue\n---\nThe old queue.\n" });
  await patchIssue(issue.key, { components: { mode: "explicit", ids: ["old-queue"] } });
  await seedFakeGithub({ [repository]: { contents: "read", installation_id: 101, files: retained } });
  expect((await syncArchitectureSource(project, repository)).last_error).toBeNull();
  await expect.poll(async () => (await getIssue(issue.key)).components.unknown).toContain("old-queue");
  let scope: Locator;
  if (outline) scope = await outlineDevelopment(page, issue.key);
  else {
    await page.goto(`/issues/${issue.key}/conversation`);
    scope = await openDetails(page);
  }
  const trigger = scope.getByTestId("issue-components").locator("span").filter({ hasText: /^retired: old-queue$/u });
  const words = outline ? "retired: old-queue" : "old-queue is no longer in the project's architecture model";
  if (!outline) return surface(page, trigger, words);
  await expect(trigger).not.toHaveAttribute("tabindex");
  return { ...surface(page, trigger, words, scope.locator("h2 button")), revealFacts: async () => trigger };
}

async function openedBy(page: Page, kind: AuthorKind): Promise<TooltipCaseSurface> {
  await seedWorker(kind === "untitled" ? "" : workerName);
  await createProject({ key: project, name: "Tooltip issue creator" });
  const issue = await createIssue({ project, title: "The creator keeps an independent tooltip", force: true }, kind === "person" ? {} : agent);
  await page.goto(`/issues/${issue.key}/conversation`);
  await openDetails(page);
  const trigger = issueDetailsRow(page, "opened-by").locator("dd > span");
  const link = trigger.locator(`[data-agent-name="${worker}"] a[href]`);
  const words = kind === "person" ? "alice" : kind === "untitled" ? fallbackName : workerName;
  const result = surface(page, trigger, words, kind === "session" ? link : trigger);
  return kind !== "untitled" ? result : { ...result, reachByKeyboard: () => preserveFallback(page, trigger, link) };
}

async function headerAction(page: Page, release: boolean): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  if (release) await claimIssue(issue.key);
  else await patchIssue(issue.key, { status: "done" });
  await page.goto(`/issues/${issue.key}/conversation`);
  const trigger = page.getByTestId("issue-header").getByRole("button", {
    name: release ? `Release the claim on ${issue.key}` : "Reopen issue", exact: true,
  });
  return surface(page, trigger, release ? "Release this claim so another agent can take the issue" : "Reopen into Backlog");
}

async function routeDetails(page: Page): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await patchIssue(issue.key, { route: "role:tooltip-route" });
  await page.goto(`/issues/${issue.key}/conversation`);
  await openDetails(page);
  const trigger = issueDetailsRow(page, "route").getByRole("button", { name: "Messages default to role:tooltip-route", exact: true });
  return surface(page, trigger, "role:tooltip-route");
}

type IssueHost = "header" | "board" | "list" | "priority" | "none" | "backlog";

async function listingHost(page: Page, issueKey: string, host: IssueHost): Promise<Locator> {
  let path = `/projects/${project}/issues`;
  if (host === "header") path = `/issues/${issueKey}/conversation`;
  else if (host === "priority" || host === "backlog") {
    const priority = await createPriority({ title: "Tooltip counted work" });
    await patchIssue(issueKey, { advances: [priority.id], status: host === "backlog" ? "backlog" : "todo" });
    path = host === "priority" ? `/priorities/${priority.id}` : "/priorities?tab=backlog";
  } else if (host === "none") {
    await patchIssue(issueKey, { status: "in_progress" });
    path = "/priorities?tab=none";
  } else await patchIssue(issueKey, { status: "todo" });
  await page.goto(path);
  if (host === "header") return page.getByTestId("issue-header");
  if (host === "board") {
    await tabTo(page, page.getByRole("button", { name: "Board", exact: true }), "Project Board view");
    await page.keyboard.press("Enter");
    const card = page.locator(`[data-board-card="${issueKey}"]`);
    await expect(card).toHaveAttribute("tabindex", "-1");
    return card;
  }
  const row = page.locator(`[data-issue-row="${issueKey}"]`);
  await expect(row).toHaveAttribute("tabindex", "-1");
  return row;
}

async function progress(page: Page, host: IssueHost, noun: "tasks" | "children"): Promise<TooltipCaseSurface> {
  const issue = await projectIssue({ project, title: "Counted tooltip progress", spec: "- [ ] First checkpoint\n- [x] Second checkpoint\n" });
  const first = await createIssue({ project, parent: issue.key, title: "First child checkpoint", force: true });
  await createIssue({ project, parent: issue.key, title: "Second child checkpoint", force: true });
  await patchIssue(first.key, { status: "done" });
  await expect.poll(async () => (await getIssue(issue.key)).progress).toMatchObject({
    tasks: { done: 1, total: 2 }, children: { done: 1, total: 2 },
  });
  const scope = await listingHost(page, issue.key, host);
  const words = noun === "tasks"
    ? "1 of 2 task-list items in the spec (- [ ] and - [x], nested lists included) are checked."
    : "1 of 2 child issues are done.";
  return surface(page, scope.getByTestId(`issue-progress-${noun}`), words);
}

async function repositoryCase(page: Page, inherited: boolean): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  if (inherited) await putProjectDefaultRepository(project, repository);
  else await patchIssue(issue.key, { repo: repository });
  await page.goto(`/issues/${issue.key}/conversation`);
  await openDetails(page);
  const owner = issueDetailsRow(page, "repository").locator(`[data-control-name="Repository of ${issue.key}"]`);
  const trigger = owner.locator("span.font-mono");
  const words = inherited ? `${repository}, inherited or the project's default` : repository;
  await expect(trigger).not.toHaveAttribute("tabindex");
  return surface(page, trigger, words, owner);
}

async function routeMarker(page: Page, state: "unknown" | "refilling" | "unresponsive" | "unreachable", host: IssueHost = "header"): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  let route = unheldRoute;
  if (state === "unresponsive") {
    await seedWorker();
    await setSessionLastSeen(worker, Date.now() - 6 * 60_000);
    await setSessionState(worker, "unresponsive");
    route = `session:${worker}`;
  } else await setLiveSessions([]);
  await patchIssue(issue.key, { route });
  if (state === "unknown" || state === "refilling") await setListsState(state === "unknown" ? "down" : "refilling", { retryAfterSeconds: 1 });
  await expect.poll(async () => (await getIssue(issue.key)).route_status).toBe(
    state === "unresponsive" ? "holder_unresponsive" : state === "unreachable" ? "no_holder" : "unknown"
  );
  const scope = await listingHost(page, issue.key, host);
  const trigger = scope.getByTestId(`issue-route-${state}`);
  const words = state === "refilling" ? refillingWords : state === "unknown" ? unknownWords : state === "unreachable" ? unreachableWords
    : `${workerName} has missed its heartbeats without ending, so it still holds this route: what is sent to this issue is stored for it and waits until it answers. Nothing has to be done about it unless it stays this way - a session past the listener's gone horizon leaves the role unheld, and the route then reads as reaching nobody.`;
  return surface(page, trigger, words);
}

async function recipientRoute(page: Page, unknown: boolean, host: "inbox" | "issue" | "answers"): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await seedWorker();
  await patchIssue(issue.key, { route: unheldRoute });
  const ask = await createAsk(issue.key, { question: "Who receives the checkpoint decision?" }, agent);
  if (host === "answers") await answerAsk(ask.id, { expected_edited_at: null, text: "Keep the checkpoint." });
  if (unknown) await setListsState("down");
  await expect.poll(async () => (await getAsk(ask.id)).route_status).toBe(unknown ? "unknown" : "no_holder");
  let card: Locator;
  if (host === "inbox") {
    await page.goto(`/?item=${ask.id}`);
    card = inboxPane(page).locator(`[data-ask-card="${ask.id}"]`);
  } else if (host === "issue") {
    await page.goto(`/issues/${issue.key}/conversation`);
    card = page.locator(`[data-turn="ask:${ask.id}"] [data-ask-card="${ask.id}"]`);
  } else {
    await page.goto("/answers");
    const change = page.locator(`[data-answer-row="${ask.id}"]`).getByRole("button", { name: "Change answer", exact: true });
    await tabTo(page, change, "Answers Change answer");
    await page.keyboard.press("Enter");
    card = page.locator(`[data-answer-card="${ask.id}"] [data-ask-card="${ask.id}"]`);
  }
  const disclosure = card.locator("button").filter({ has: page.locator("[data-ask-asker-name]") });
  await tabTo(page, disclosure, "Ask recipient disclosure");
  await page.keyboard.press("Enter");
  const recipients = page.getByRole("region", { name: "Recipients", exact: true });
  const routes = recipients.getByRole("list", { name: "Via claim or route", exact: true });
  const trigger = unknown ? routes.getByText("Route reach unknown", { exact: true }) : routes.getByTestId("issue-route-unreachable");
  return surface(page, trigger, unknown ? unknownWords : unreachableWords);
}

async function subscriber(page: Page, document: boolean, disabled: boolean): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await seedWorker();
  await setInterests([{ session_id: worker, topics: [broadTopic] }]);
  if (document) {
    const created = await createProjectDocument(project, { name: "tooltip-subscribers.md", content: initialText });
    await page.goto(`/projects/${project}/documents/${created.artifact.slug}`);
  } else {
    await page.goto(`/issues/${issue.key}/conversation`);
    await openDetails(page);
    const toggle = issueDetailsRow(page, "subscribers").getByRole("button");
    await tabTo(page, toggle, "Subscribers disclosure");
    await page.keyboard.press("Enter");
  }
  const region = page.getByRole("region", { name: "Subscribed agents", exact: true });
  const row = region.locator(`[data-details-property="subscriber:${worker}"]`);
  if (!disabled) {
    const name = row.locator(`[data-agent-name="${worker}"]`);
    return surface(page, name.locator(".."), worker, name.locator("a[href]"));
  }
  const trigger = row.getByRole("group", { name: "Unsubscribe", exact: true });
  const button = trigger.getByRole("button", { name: "Unsubscribe", exact: true });
  const words = `Subscribed only via ${broadTopic}, which also covers other issues and documents — cannot unsubscribe just this one`;
  await expect(button).toBeDisabled();
  const calls = await getUnsubscribeCalls();
  return {
    ...surface(page, trigger, words),
    reachByKeyboard: async () => {
      await tabTo(page, trigger, "Disabled Unsubscribe explanation group");
      await page.keyboard.press("Enter");
      await page.keyboard.press("Space");
      await expect(button).toBeDisabled();
      await expect(trigger).toBeFocused();
      await expect(page.getByRole("dialog", { name: "Unsubscribe", exact: true })).toHaveCount(0);
      expect(await getUnsubscribeCalls()).toEqual(calls);
      await page.keyboard.press("Shift+Tab");
      await tabTo(page, trigger, "Disabled Unsubscribe explanation after non-activation");
    },
  };
}

const started = "2026-11-16T09:00:17Z";
const ended = "2026-11-16T09:40:43Z";
const startCommit = "1111111111111111111111111111111111111111";
const endCommit = "2222222222222222222222222222222222222222";

async function steps(page: Page, site: "started" | "ended" | "commits" | "outline"): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  const run = crypto.randomUUID();
  await putStep(issue.key, run, {
    agent: `legion-tiss-${issue.key.toLowerCase()}-implementer`, generation: 1, kind: "step",
    role: "implementer", step: 2, task: "default", type: "implementation",
    started_at: started, ended_at: ended, result: "passed",
  });
  await putStepCommits(issue.key, run, { start_commit: startCommit, end_commit: endCommit });
  if (site === "outline") {
    await withIssuePage(page.context(), "alice");
    await gotoIssue(page, `/issues/${issue.key}/conversation`);
    await expectOpeningLanded(page);
    await page.keyboard.press("t");
    await page.keyboard.press("v");
    const history = page.getByTestId("issue-history");
    const heading = history.getByRole("heading", { name: "History", exact: true });
    await expect(heading).toBeFocused();
    const entry = history.locator(`[data-step-run="${run}"]`);
    const trigger = entry.locator('[data-step-field="started"] > dd time');
    const facts = entry.locator('[data-step-field-fact="started"] > dd');
    await expect(trigger).not.toHaveAttribute("tabindex");
    await expect(entry.locator('[data-step-field-fact="started"] > dt')).toHaveText("Time");
    const words = await page.evaluate((at) => new Date(at).toLocaleString(), started);
    return {
      trigger, focusTarget: heading, words,
      reachByKeyboard: async () => {
        await page.keyboard.press("Escape");
        await page.keyboard.press("t");
        await page.keyboard.press("v");
        await expect(heading).toBeFocused();
      },
      revealFacts: async () => {
        await expect(facts).toBeInViewport();
        return facts;
      },
    };
  }
  await page.goto(`/issues/${issue.key}/steps`);
  const row = page.getByRole("table", { name: "Steps of task default", exact: true }).locator("tbody tr");
  await expect(row).toHaveCount(1);
  await expect(row).toContainText("implementer");
  if (site === "commits") return surface(page, row.getByRole("cell").last().locator(":scope > span"), `${startCommit}..${endCommit}`);
  const trigger = row.locator("time").nth(site === "started" ? 0 : 1);
  const at = await trigger.getAttribute("datetime");
  expect(Date.parse(at ?? "")).toBe(Date.parse(site === "started" ? started : ended));
  const words = await page.evaluate((instant) => new Date(instant).toLocaleString(), site === "started" ? started : ended);
  return surface(page, trigger, words);
}

async function ordinaryFact(scope: Locator, words: string): Promise<Locator> {
  const facts = scope.getByText(words, { exact: true });
  await expect(facts).toHaveCount(1);
  await expect(facts).toBeVisible();
  expect(await facts.evaluate((element) =>
    element.closest('.sr-only, [hidden], [aria-hidden="true"]') === null
  ), "The complete reading is ordinary visible text, not hidden metadata").toBe(true);
  const box = await facts.boundingBox();
  expect(box?.width ?? 0, "The complete reading has a drawn text box").toBeGreaterThan(1);
  expect(box?.height ?? 0, "The complete reading has a drawn text box").toBeGreaterThan(1);
  return facts;
}

async function outlineRoute(
  page: Page,
  state: "unknown" | "unresponsive" | "unreachable"
): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await seedWorker();
  const route = state === "unresponsive" ? `session:${worker}` : unheldRoute;
  if (state === "unresponsive") {
    await setSessionLastSeen(worker, Date.now() - 6 * 60_000);
    await setSessionState(worker, "unresponsive");
  }
  await patchIssue(issue.key, { route });
  if (state === "unknown") await setListsState("down");
  await expect.poll(async () => (await getIssue(issue.key)).route_status).toBe(
    state === "unknown" ? "unknown" : state === "unresponsive" ? "holder_unresponsive" : "no_holder"
  );
  const section = await outlineDevelopment(page, issue.key);
  const trigger = section.getByTestId(
    state === "unreachable" ? "issue-details-route-unreachable" : `issue-route-${state}`
  );
  await expect(trigger).not.toHaveAttribute("tabindex");
  const owner = section.getByRole("button", { name: /^Messages default to /u });
  const words = state === "unknown" ? unknownWords : state === "unreachable" ? unreachableWords
    : `${workerName} has missed its heartbeats without ending, so it still holds this route: what is sent to this issue is stored for it and waits until it answers. Nothing has to be done about it unless it stays this way - a session past the listener's gone horizon leaves the role unheld, and the route then reads as reaching nobody.`;
  return {
    ...surface(page, trigger, words, owner),
    revealFacts: () => ordinaryFact(section, words),
  };
}

async function outlineSubscriber(page: Page, disabled: boolean): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await seedWorker();
  await setInterests([{ session_id: worker, topics: [broadTopic] }]);
  await withIssuePage(page.context(), "alice");
  await gotoIssue(page, `/issues/${issue.key}/conversation`);
  await expectOpeningLanded(page);
  await page.keyboard.press("Shift+M");
  const details = page.getByTestId("desktop-margin-shell");
  await expect(details).toBeVisible();
  const toggle = details.getByRole("button", { name: /^Subscribers(?::|$)/u });
  await tabTo(page, toggle, "Outline Subscribers disclosure");
  if ((await toggle.getAttribute("aria-expanded")) !== "true") await page.keyboard.press("Enter");
  const row = details.locator(`[data-details-property="subscriber:${worker}"]`);
  const name = row.locator(`[data-agent-name="${worker}"]`);
  const button = row.getByRole("button", { name: "Unsubscribe", exact: true });
  await expect(button).toBeDisabled();
  await expect(row.getByRole("group", { name: "Unsubscribe", exact: true })).toHaveCount(0);
  const trigger = disabled ? button : name.locator("..");
  const words = disabled
    ? `Subscribed only via ${broadTopic}, which also covers other issues and documents — cannot unsubscribe just this one`
    : worker;
  return {
    ...surface(page, trigger, words, name.locator("a[href]")),
    revealFacts: () => ordinaryFact(details.locator(`[data-subscriber-facts="${worker}"]`), words),
  };
}

export const tooltipSeeds: Readonly<Record<string, TooltipCaseSeed>> = {
  "issue-header-pin": (page) => pinCase(page, "header"),
  "issue-activity-pin": (page) => pinCase(page, "activity"),
  "issue-outline-history-pin": outlinePin,
  "issue-outline-history-event-phone-pin": (page) => outlinePin(page, true),
  "issue-outline-history-upload-pin": (page) => outlineUploadPin(page, false),
  "issue-outline-history-upload-phone-pin": (page) => outlineUploadPin(page, true),
  "issue-outline-history-handoff-pin": (page) => outlineHandoffPin(page, false, false),
  "issue-outline-history-handoff-phone-pin": (page) => outlineHandoffPin(page, false, true),
  "issue-outline-history-run-handoff-pin": (page) => outlineHandoffPin(page, true, false),
  "issue-outline-history-run-handoff-phone-pin": (page) => outlineHandoffPin(page, true, true),
  "agent-live-pin": (page) => pinCase(page, "live"),
  ...Object.fromEntries(shellRoutes.map((route) => [`${route}-shell-sidebar-unpin`, (page: Page) => shellPin(page, route)])),
  "issue-activity-person-author": (page) => activityAuthor(page, "person"),
  "issue-activity-session-author": (page) => activityAuthor(page, "session"),
  "issue-activity-untitled-author": (page) => activityAuthor(page, "untitled"),
  "issue-conversation-earlier-approval": (page) => earlierApproval(page, "conversation"),
  "agents-shell-earlier-approval": (page) => earlierApproval(page, "agents-shell"),
  "inbox-earlier-approval": (page) => earlierApproval(page, "inbox"),
  "project-document-earlier-approval": (page) => earlierApproval(page, "document"),
  "issue-outline-earlier-approval": (page) => earlierApproval(page, "outline"),
  "issue-conversation-reply": (page) => reply(page, "issue"),
  "agents-targeted-message-reply": (page) => reply(page, "agents"),
  "issue-header-stale-approval": (page) => approvalChip(page, "issue"),
  "inbox-stale-approval": (page) => approvalChip(page, "inbox"),
  "inbox-phone-stale-approval": (page) => approvalChip(page, "inbox-phone"),
  "issue-plan-stale-approval": (page) => approvalChip(page, "plan"),
  "issue-dashboard-stale-approval": (page) => approvalChip(page, "dashboard"),
  "issue-outline-dashboard-stale-approval": (page) => approvalChip(page, "outline-dashboard"),
  "issue-document-stale-approval": (page) => approvalCaller(page, "header", "issue"),
  "issue-document-version-stale-approval": (page) => approvalCaller(page, "header", "issue", "version"),
  "issue-document-diff-stale-approval": (page) => approvalCaller(page, "header", "issue", "diff"),
  "project-document-stale-approval": (page) => approvalCaller(page, "header", "project"),
  "project-document-version-stale-approval": (page) => approvalCaller(page, "header", "project", "version"),
  "project-document-diff-stale-approval": (page) => approvalCaller(page, "header", "project", "diff"),
  "issue-artifacts-stale-approval": (page) => approvalCaller(page, "artifacts", "issue"),
  "issue-artifacts-primary-stale-approval": (page) => approvalCaller(page, "artifacts", "primary"),
  "project-documents-stale-approval": (page) => approvalCaller(page, "documents", "project"),
  "project-documents-issue-stale-approval": (page) => approvalCaller(page, "documents", "issue"),
  "issue-outline-stale-approval": (page) => approvalChip(page, "outline"),
  "issue-spec-connection": (page) => connection(page, false),
  "project-document-connection": (page) => connection(page, true),
  "issue-spec-open-decision": (page) => openDecision(page, false),
  "project-document-open-decision": (page) => openDecision(page, true),
  "issue-details-unsafe-link": (page) => githubLink(page, "unsafe"),
  "issue-details-plain-link": (page) => githubLink(page, "plain"),
  "issue-details-pull-request": (page) => githubLink(page, "pull"),
  "issue-child-unsafe-link": (page) => githubLink(page, "child"),
  "project-architecture-unsafe-link": (page) => githubLink(page, "architecture"),
  "issue-outline-plain-link": (page) => githubLink(page, "outline-plain"),
  "issue-outline-unsafe-link": (page) => githubLink(page, "outline-unsafe"),
  "issue-details-retired-component": (page) => retiredComponent(page, false),
  "issue-outline-retired-component": (page) => retiredComponent(page, true),
  "issue-opened-by-person": (page) => openedBy(page, "person"),
  "issue-opened-by-session": (page) => openedBy(page, "session"),
  "issue-opened-by-untitled": (page) => openedBy(page, "untitled"),
  "issue-reopen": (page) => headerAction(page, false),
  "issue-release-claim": (page) => headerAction(page, true),
  "issue-route-refilling": (page) => routeMarker(page, "refilling"),
  "issue-details-route": routeDetails,
  ...Object.fromEntries(([
    ["issue-header", "header"], ["project-board", "board"], ["project-list", "list"],
    ["priority-work", "priority"], ["priorities-none", "none"], ["priorities-backlog", "backlog"],
  ] as const).flatMap(([prefix, host]) => (["tasks", "children"] as const).map((noun) => [
    `${prefix}-progress-${noun}`, (page: Page) => progress(page, host, noun),
  ]))),
  "issue-details-own-repository": (page) => repositoryCase(page, false),
  "issue-details-inherited-repository": (page) => repositoryCase(page, true),
  "issue-header-route-unknown": (page) => routeMarker(page, "unknown"),
  "issue-header-route-unresponsive": (page) => routeMarker(page, "unresponsive"),
  "issue-outline-route-unknown": (page) => outlineRoute(page, "unknown"),
  "issue-outline-route-unresponsive": (page) => outlineRoute(page, "unresponsive"),
  "issue-outline-route-unreachable": (page) => outlineRoute(page, "unreachable"),
  ...Object.fromEntries(([
    ["issue-header", "header"], ["project-board", "board"], ["project-list", "list"],
    ["priority-work", "priority"], ["priorities-none", "none"], ["priorities-backlog", "backlog"],
  ] as const).map(([prefix, host]) => [`${prefix}-route-unreachable`, (page: Page) => routeMarker(page, "unreachable", host)])),
  ...Object.fromEntries((["inbox", "issue", "answers"] as const).flatMap((host) => [
    [`${host}-recipient-route-unknown`, (page: Page) => recipientRoute(page, true, host)],
    [`${host}-recipient-route-unreachable`, (page: Page) => recipientRoute(page, false, host)],
  ])),
  "issue-details-subscriber-id": (page) => subscriber(page, false, false),
  "issue-details-unsubscribe-disabled": (page) => subscriber(page, false, true),
  "project-document-subscriber-id": (page) => subscriber(page, true, false),
  "project-document-unsubscribe-disabled": (page) => subscriber(page, true, true),
  "issue-outline-subscriber-id": (page) => outlineSubscriber(page, false),
  "issue-outline-unsubscribe-disabled": (page) => outlineSubscriber(page, true),
  "issue-steps-started-time": (page) => steps(page, "started"),
  "issue-steps-ended-time": (page) => steps(page, "ended"),
  "issue-outline-history-run-time": (page) => steps(page, "outline"),
  "issue-steps-commits": (page) => steps(page, "commits"),
};
