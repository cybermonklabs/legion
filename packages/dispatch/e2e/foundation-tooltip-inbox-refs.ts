import { expect, type Locator, type Page } from "@playwright/test";
import {
  agentRow,
  listedSession,
  liveTester,
  pollAgentListEvery,
  publishRoleHolderHistory,
  setInterests,
  setLiveSessions,
  setSessionLastSeen,
  setSessionState,
} from "./agents";
import {
  claimIssue,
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
  dashboardOrigin,
  deleteComment,
  followAsk,
  getArtifactText,
  getAsk,
  getInbox,
  getIssue,
  patchIssue,
  putArchitectureSource,
  releaseClaim,
  requestApproval,
  reviewArtifact,
  syncArchitectureSource,
  uploadAgentPicture,
  withOpenedAsk,
} from "./api";
import { setBrokerDeviceGrant, setMachineLogins, setSignIns } from "./fake-broker-helpers";
import { seedFakeGithub } from "./fake-github-helpers";
import {
  type TooltipCaseContributor,
  type TooltipCaseSeed,
  type TooltipCaseSurface,
  tabTo,
} from "./foundation-tooltip-driver";
import { usesFakeBroker } from "./harness-broker";
import { drawer, peekTrigger } from "./inbox-drawer";
import { inboxPane, inboxRow, paneScroller, readingView } from "./inbox-pane";
import {
  agentRowId,
  replyRowId,
  seedAgentThread,
  seedAskThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { gotoIssue } from "./issue-page";
import { expectOpeningLanded } from "./issue-page-g";
import { watchLiveSockets } from "./live-socket-watch";
import { commentField, refPicker } from "./ref-picker";
import { searchable } from "./search";

const worker = "c203cd9d-7f5d-4c68-9ab4-07bcf7d2d441";
const claimant = "c203cd9d-7f5d-4c68-9ab4-07bcf7d2d442";
const subscriber = "c203cd9d-7f5d-4c68-9ab4-07bcf7d2d443";
const secondSubscriber = "c203cd9d-7f5d-4c68-9ab4-07bcf7d2d444";
function workerSession(title = "Tooltip worker") {
  return { ...listedSession(worker, title), roles: [] };
}
const author = { actor: { id: worker, kind: "session" as const }, as: "agent" as const };
const question = "Should the ledger wait for the mirror?";
const previewBody = "The ledger keeps every mirrored entry.";

function surface(
  page: Page,
  trigger: Locator,
  words: string | RegExp,
  owner = trigger
): TooltipCaseSurface {
  return {
    trigger,
    focusTarget: owner,
    words,
    reachByKeyboard: () => tabTo(page, owner, `Tooltip ${String(words)}`),
  };
}

async function projectIssue() {
  await createProject({ key: "TREF", name: "Tooltip references" });
  return createIssue({
    project: "TREF",
    title: "A ledger and its mirror",
    spec: ":::requirement{#tooltip-anchor}\nKeep the ledger and its mirror consistent.\n:::\n",
    force: true,
  });
}

async function openPhoneItem(page: Page, id: string): Promise<void> {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/?assignee=everyone");
  const row = inboxRow(page, id);
  await expect(row).toBeVisible();
  await tabTo(page, row.getByRole("checkbox"), "Inbox row checkbox");
  await page.keyboard.press("j");
  await expect(row).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", id);
  await expect(paneScroller(page)).toBeFocused();
}

async function openDrawer(page: Page, path: string): Promise<Locator> {
  await page.goto(path);
  await tabTo(page, peekTrigger(page), "Shell Inbox peek");
  await page.keyboard.press("Enter");
  await expect(drawer(page)).toBeVisible();
  return drawer(page);
}

async function requestAwaits(page: Page, onlyVerification: boolean): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await createIssueArtifact(issue.key, {
    name: "verification.md",
    content: "One verification check.",
  });
  if (onlyVerification) await reviewArtifact(issue.primary_artifact_id, { state: "approved" });
  const opened = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { include_verification: true }, author)
  );
  await openPhoneItem(page, opened.ask.id);
  const trigger = inboxPane(page).locator("[data-request-awaits]");
  const words = onlyVerification ? "Verification v1 awaits you" : "2 await you";
  return surface(page, trigger, words);
}

async function ownerLink(page: Page, document: boolean): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  let id: string;
  let words: string;
  if (document) {
    const created = await createProjectDocument("TREF", {
      name: "mirror-runbook.md",
      content:
        ':::ask{#mirror-order urgency="med" multiple="false"}\nWhich mirror goes first?\n\n- Ledger\n- Mirror\n:::\n',
    });
    let found: string | undefined;
    await expect
      .poll(async () => {
        found = (await getInbox()).find((row) => row.artifact_id === created.artifact.id)?.id;
        return found;
      })
      .toBeTruthy();
    if (found === undefined) throw new Error("Project document ask was not indexed");
    id = found;
    words = "TREF · mirror-runbook.md";
  } else {
    id = (await createAsk(issue.key, { question }, author)).id;
    words = `${issue.key} ${issue.title}`;
  }
  await openPhoneItem(page, id);
  return surface(page, readingView(page).locator("[data-inbox-reading-title] a[href]"), words);
}

type ThreadHost = "short" | "phone" | "pane" | "agents-shell" | "issue-shell";

async function threadOwner(page: Page, host: ThreadHost): Promise<TooltipCaseSurface> {
  await setLiveSessions([THREAD_SESSION]);
  const issue = await projectIssue();
  const id = agentRowId(
    await seedAgentThread({ body: "A release question", replies: ["The release is ready."] })
  );
  let scope: Locator;
  if (host === "phone") {
    await openPhoneItem(page, id);
    scope = readingView(page).locator("[data-inbox-reading-title]");
  } else if (host === "agents-shell" || host === "issue-shell") {
    scope = (
      await openDrawer(
        page,
        host === "agents-shell" ? "/agents" : `/issues/${issue.key}/conversation?issue_page=new`
      )
    ).locator(`[data-inbox-row="${id}"]`);
  } else {
    await page.setViewportSize({ width: host === "short" ? 1000 : 1440, height: 900 });
    await page.goto(host === "short" ? "/?assignee=everyone" : `/?item=${id}`);
    scope =
      host === "short"
        ? inboxRow(page, id).locator("[data-inbox-row-context]")
        : inboxPane(page).locator("header").first();
  }
  const trigger = scope.locator("span[tabindex='0']").filter({ hasText: THREAD_SESSION.title });
  return surface(page, trigger, THREAD_SESSION.title);
}

async function priorityTag(page: Page, thread: boolean): Promise<TooltipCaseSurface> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "TREF", name: "Tooltip priority" });
  const parent = await createIssue({
    project: "TREF",
    title: "Priority source",
    priority: 1,
    force: true,
  });
  const child = await createIssue({
    project: "TREF",
    title: "Inherited priority",
    parent: parent.key,
    force: true,
  });
  const id = thread
    ? replyRowId(
        await seedCommentThread(child.key, "Inherited thread priority", "The mirror agrees.")
      )
    : (await createAsk(child.key, { question }, author)).id;
  await page.setViewportSize({ width: 1000, height: 900 });
  await page.goto("/?assignee=everyone");
  const row = inboxRow(page, id);
  const trigger = row.locator('[data-inbox-priority="P1"]');
  return {
    ...surface(page, trigger, `P1, from ${parent.key}`),
    reachByKeyboard: async () => {
      await tabTo(page, row.getByRole("checkbox"), "Inherited-priority row checkbox");
      await page.keyboard.press("j");
      await expect(row).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(paneScroller(page)).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(row).toBeFocused();
      await tabTo(page, trigger, "Inherited priority tooltip");
    },
  };
}

async function deletedTitle(
  page: Page,
  host: "short" | "agents-shell" | "issue-shell"
): Promise<TooltipCaseSurface> {
  await setLiveSessions([THREAD_SESSION]);
  const issue = await projectIssue();
  const root = await seedCommentThread(
    issue.key,
    "The withdrawn ledger question",
    "The thread stays readable."
  );
  await deleteComment(root);
  const id = replyRowId(root);
  let scope: Locator;
  if (host === "short") {
    await page.setViewportSize({ width: 1000, height: 900 });
    await page.goto("/?assignee=everyone");
    scope = inboxRow(page, id);
  } else {
    scope = (
      await openDrawer(
        page,
        host === "agents-shell" ? "/agents" : `/issues/${issue.key}/conversation?issue_page=new`
      )
    ).locator(`[data-inbox-row="${id}"]`);
  }
  const trigger =
    host === "short"
      ? scope.locator("a[data-inbox-owner]").filter({ has: page.locator("[data-post-deleted]") })
      : scope
          .locator("[data-inbox-thread-card] span[tabindex='0']")
          .filter({ has: page.locator("[data-post-deleted]") });
  return surface(page, trigger, "Deleted by alice");
}

type RecipientSite = "follower" | "reached" | "bare-route" | "subscriber" | "broad-subscription";

async function recipient(page: Page, site: RecipientSite): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  const sessions = [
    workerSession(),
    listedSession(claimant, "Claim worker"),
    listedSession(subscriber, "Subscription worker"),
    listedSession(secondSubscriber, "Second subscription worker"),
  ];
  await setLiveSessions(sessions);
  const ask = await createAsk(issue.key, { question }, author);
  await followAsk(ask.id, worker, author.actor);
  await claimIssue(issue.key, { actor: { id: claimant, kind: "session" }, as: "agent" });
  if (site === "bare-route") await patchIssue(issue.key, { route: "role:unheld-tooltip" });
  const topic =
    site === "broad-subscription"
      ? "notifications.dispatch.>"
      : `notifications.dispatch.issue.${issue.key}.>`;
  await setInterests([
    { session_id: subscriber, topics: [topic] },
    { session_id: secondSubscriber, topics: [`notifications.dispatch.issue.${issue.key}.>`] },
  ]);
  await page.goto(`/?item=${ask.id}`);
  const card = inboxPane(page).locator(`[data-ask-card="${ask.id}"]`);
  const disclosure = card.locator("button").filter({ has: page.locator("[data-ask-asker-name]") });
  await tabTo(page, disclosure, "Ask author recipients disclosure");
  await page.keyboard.press("Enter");
  const recipients = page.getByRole("region", { name: "Recipients", exact: true });
  const group = recipients.getByRole("list", {
    name:
      site === "follower"
        ? "Followers"
        : site === "reached" || site === "bare-route"
          ? "Via claim or route"
          : "Via issue subscription",
    exact: true,
  });
  let trigger: Locator;
  let owner: Locator;
  let words: string;
  if (site === "bare-route") {
    trigger = group.getByText("role:unheld-tooltip", { exact: true });
    owner = trigger;
    words = "role:unheld-tooltip";
  } else if (site === "broad-subscription") {
    trigger = group.getByText(`via ${topic}`, { exact: true });
    owner = trigger;
    words = `Subscribed only via ${topic}, which also covers other issues and documents — cannot unsubscribe just this one`;
  } else {
    const id = site === "follower" ? worker : site === "reached" ? claimant : subscriber;
    trigger = group.locator(`[data-agent-name="${id}"]`).locator("..");
    owner = trigger.locator("a[href]");
    words = id;
  }
  return surface(page, trigger, words, owner);
}

async function unresponsive(page: Page, host: "agents" | "live"): Promise<TooltipCaseSurface> {
  const seen = Date.now() - 10 * 60_000;
  await setLiveSessions([workerSession()]);
  await setSessionState(worker, "unresponsive");
  await setSessionLastSeen(worker, seen);
  await page.goto(host === "agents" ? "/agents" : `/agents/${worker}/live`);
  const scope = host === "agents" ? agentRow(page, worker) : page.getByTestId("agent-view-header");
  const trigger = scope.getByTestId("agent-unresponsive");
  const instant = await page.evaluate((at) => new Date(at).toLocaleString(), seen);
  return surface(
    page,
    trigger,
    `This session has missed its heartbeats since ${instant}. It has not ended: it keeps its roles and claims, and messages sent to it are stored until it answers.`
  );
}

async function agentNameCase(
  page: Page,
  site: "state" | "fallback" | "live-link"
): Promise<TooltipCaseSurface> {
  await setLiveSessions([workerSession(site === "fallback" ? "" : "Tooltip worker")]);
  await page.goto("/agents");
  const row = agentRow(page, worker);
  await expect(row).toBeVisible();
  const name = row.locator(`[data-agent-name="${worker}"]`);
  if (site === "state") {
    return surface(
      page,
      name.getByRole("img", { name: "Running", exact: true }),
      /^Running · seen (?:just now|\d+ seconds? ago)$/u
    );
  }
  if (site === "live-link") {
    const words = "Open live conversation with Tooltip worker";
    return surface(page, name.getByRole("link", { name: words, exact: true }), words);
  }
  return {
    ...surface(page, name, worker, row),
    reachByKeyboard: async () => {
      await tabTo(
        page,
        row.getByRole("checkbox", { name: /Select .* for broadcast/u }),
        "Untitled agent selection"
      );
      await page.keyboard.press("j");
      await expect(row).toBeFocused();
    },
  };
}

async function markdown(
  page: Page,
  host: "inbox" | "thread" | "broadcasts" | "person" | "agents-shell" | "issue-shell"
): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await setLiveSessions([THREAD_SESSION]);
  let trigger: Locator;
  let owner: Locator;
  if (host === "broadcasts") {
    const broadcast = await createBroadcast({
      body: "The **ledger** keeps every mirrored entry.",
      delivery: "btw",
      session_ids: [THREAD_SESSION.session_id],
    });
    await page.goto("/agents/broadcasts");
    owner = page.locator(`a[href="/agents/broadcasts/${broadcast.id}"]`);
    trigger = owner.locator("[data-markdown-preview]");
  } else if (host === "person") {
    await createComment(issue.key, { body: "The **ledger** keeps every mirrored entry." });
    await page.goto("/people/alice");
    trigger = page
      .getByRole("region", { name: "Person", exact: true })
      .getByRole("listitem")
      .filter({ hasText: previewBody })
      .locator("[data-markdown-preview]");
    owner = trigger;
  } else if (host === "inbox") {
    const ask = await createAsk(
      issue.key,
      { question: "The **ledger** keeps every mirrored entry." },
      author
    );
    await page.setViewportSize({ width: 1000, height: 900 });
    await page.goto("/?assignee=everyone");
    trigger = inboxRow(page, ask.id).locator("[data-markdown-preview]");
    owner = trigger;
  } else {
    const id = replyRowId(
      await seedCommentThread(
        issue.key,
        "The **ledger** keeps every mirrored entry.",
        "The mirror is ready."
      )
    );
    if (host === "thread") {
      await page.setViewportSize({ width: 1000, height: 900 });
      await page.goto("/?assignee=everyone");
      owner = inboxRow(page, id).locator("a[data-inbox-owner]").first();
      trigger = owner.locator("[data-markdown-preview]");
    } else {
      const scope = await openDrawer(
        page,
        host === "agents-shell" ? "/agents" : `/issues/${issue.key}/conversation?issue_page=new`
      );
      trigger = scope
        .locator(`[data-inbox-row="${id}"] [data-inbox-thread-card] [data-markdown-preview]`)
        .first();
      owner = trigger;
    }
  }
  return surface(page, trigger, previewBody, owner);
}

async function mapTime(page: Page): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  const child = await createIssue({
    project: "TREF",
    title: "Map child without a session claim",
    parent: issue.key,
    force: true,
  });
  await page.goto(`/issues/${issue.key}/children`);
  const owner = page.locator(`[data-map-card="${child.key}"]`);
  const trigger = owner.locator("time[datetime]");
  await expect(trigger).toBeVisible();
  const at = await trigger.getAttribute("datetime");
  if (at === null) throw new Error("Map timestamp has no datetime");
  return surface(
    page,
    trigger,
    await page.evaluate((instant) => new Date(instant).toLocaleString(), at),
    owner
  );
}

async function disclosureError(page: Page): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await setLiveSessions([THREAD_SESSION]);
  const askId = await seedAskThread(issue.key, question, "The cached reply.");
  expect((await getAsk(askId)).ask.state).toBe("answered");
  const path = `/api/v1/asks/${askId}`;
  let fail = false;
  await page.route(
    (url) => url.pathname === path,
    async (route) => {
      if (!fail || route.request().method() !== "GET") {
        await route.fallback();
        return;
      }
      await route.fulfill({
        status: 503,
        contentType: "application/json",
        json: { code: "THREAD_UNAVAILABLE", error: "Temporary target thread read failure" },
      });
    }
  );
  const sockets = watchLiveSockets(page);
  await page.goto(`/issues/${issue.key}/conversation`);
  const turn = page.locator(`[data-turn="ask:${askId}"]`);
  await expect(turn.locator("[data-ask-thread]")).toContainText("The cached reply.");
  await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
  fail = true;
  const followed = await page.request.put(`${path}/followers/${worker}`, {
    data: {},
    headers: { Origin: dashboardOrigin },
  });
  expect(followed.status()).toBe(204);
  const trigger = turn.getByRole("button", { name: "Replies unavailable — retry", exact: true });
  await expect(trigger).toBeVisible({ timeout: 20_000 });
  return surface(page, trigger, "Temporary target thread read failure");
}

type PickerHost = "conversation" | "live" | "document" | "outline";
type PickerSite =
  | "session-id"
  | "detail"
  | "agent-detail"
  | "state"
  | "unresponsive-state"
  | "fallback"
  | "timestamp";

const pickerCaller = {
  id: "features/refs/RefPickerList.tsx::RefPickerList",
  liveId: "features/agent-view/ReferenceTriggers.tsx::RefRow",
  state: "features/refs/SessionName.tsx::AgentStateMark",
  fallback: "features/refs/SessionName.tsx::SessionSpan",
  detail: "features/refs/RefPickerList.tsx::RefRowDetail",
  time: "features/refs/Timestamp.tsx::Timestamp",
} as const;

async function pickerCase(
  page: Page,
  host: PickerHost,
  site: PickerSite
): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  const target = await createIssue({
    project: "TREF",
    title: "Tooltip mirror context",
    force: true,
  });
  const now = Date.now();
  const unresponsive = site === "unresponsive-state";
  const lastSeen = now - (unresponsive ? 5 * 60_000 : 5_000);
  const seen = new Date(lastSeen).toISOString();
  const age = unresponsive ? "5 minutes ago" : "just now";
  await page.clock.setFixedTime(now);
  await setLiveSessions([
    {
      ...workerSession(site === "fallback" ? "" : "Tooltip worker"),
      dir: "/workspaces/tooltip worker",
      last_seen: lastSeen,
    },
  ]);
  if (unresponsive) {
    await setSessionState(worker, "unresponsive");
    await setSessionLastSeen(worker, lastSeen);
  }
  if (site === "state") await pollAgentListEvery(page.context(), 100);
  let field: Locator;
  let documentId: string | undefined;
  if (host === "live") {
    await page.goto(`/agents/${worker}/live`);
    field = page.locator("textarea[data-agent-message]");
  } else if (host === "document") {
    const document = await createProjectDocument("TREF", {
      name: "tooltip-notes.md",
      content: "# Tooltip notes\n\nWrite a reference here.\n",
    });
    documentId = document.artifact.id;
    await page.goto(`/projects/TREF/documents/${document.artifact.slug}`);
    field = page.locator('.ProseMirror[contenteditable="true"]').first();
  } else {
    await page.goto(
      `/issues/${issue.key}/conversation${host === "outline" ? "?issue_page=new" : ""}`
    );
    field = commentField(page);
  }
  const text =
    site === "detail"
      ? "[[Tooltip mirror context"
      : site === "fallback"
        ? "@session:c203cd9d"
        : "@Tooltip worker";
  if (site === "detail" || (host === "outline" && site === "timestamp")) {
    await searchable("Tooltip mirror context", "issue", target.key);
  }
  await expect(field).toBeVisible();
  const unchangedFocusDescription = await field.getAttribute("aria-describedby");
  await tabTo(page, field, `${host} reference field`);
  await page.keyboard.press("ControlOrMeta+End");
  await page.keyboard.type(host === "document" ? ` ${text}` : text);
  const list = host === "outline" ? page.getByRole("listbox") : refPicker(page);
  const option = list.getByRole("option", { selected: true });
  await expect(option).toHaveCount(1);
  await expect(option).toHaveAttribute("data-ref-kind", site === "detail" ? "issue" : "agent");
  const activeId = await option.getAttribute("id");
  if (activeId === null) throw new Error("Current reference option has no id");
  await expect(field).toHaveAttribute("aria-activedescendant", activeId);
  const detail = option.locator(":scope > span.flex > span").nth(1);
  const name = option.locator(`[data-agent-name="${worker}"]`);
  const marker = name.locator(':scope > span[role="img"]');
  const time = detail.locator("time[datetime]");
  const instant = await page.evaluate((at) => new Date(at).toLocaleString(), seen);
  const stateWords =
    host === "outline"
      ? `${unresponsive ? "unresponsive" : "running"}, seen ${age}${unresponsive ? ", but not ended: it keeps its roles and claims, and messages to it are stored" : ""}`
      : `${unresponsive ? "Unresponsive" : "Running"} · seen ${age}${unresponsive ? " · it has missed its heartbeats without ending: it keeps its roles and claims, and messages are stored for it" : ""}`;
  const contributors: TooltipCaseContributor[] =
    site === "detail"
      ? [{ id: pickerCaller.detail, trigger: detail, words: target.key }]
      : [
          {
            id: host === "live" ? pickerCaller.liveId : pickerCaller.id,
            trigger: option,
            words: worker,
          },
          { id: pickerCaller.state, trigger: marker, words: stateWords },
          ...(site !== "fallback"
            ? []
            : [{ id: pickerCaller.fallback, trigger: name, words: worker }]),
          {
            id: pickerCaller.detail,
            trigger: detail,
            words: `/workspaces/tooltip worker · ${age}`,
          },
          { id: pickerCaller.time, trigger: time, words: instant },
        ];
  if (site !== "detail") await expect(time).toHaveAttribute("datetime", seen);
  const id =
    site === "session-id"
      ? host === "live"
        ? pickerCaller.liveId
        : pickerCaller.id
      : site === "state" || site === "unresponsive-state"
        ? pickerCaller.state
        : site === "fallback"
          ? pickerCaller.fallback
          : site === "timestamp"
            ? pickerCaller.time
            : pickerCaller.detail;
  const own = contributors.find((entry) => entry.id === id);
  if (own === undefined)
    throw new Error(`${host} ${site}: actual tooltip contributor was not seeded`);
  const reopen = async () => {
    await page.keyboard.press("ControlOrMeta+A");
    await page.keyboard.press("Backspace");
    await page.keyboard.type(text);
    await expect(option).toHaveAttribute("id", activeId);
    await expect(field).toHaveAttribute("aria-activedescendant", activeId);
  };
  return {
    trigger: own.trigger,
    focusTarget: field,
    descriptionOwner: option,
    unchangedFocusDescription,
    words: own.words,
    ...(host === "outline" ? {} : { keyboardContributors: contributors }),
    leaveHover: async () => {
      await page.keyboard.press("Escape");
      await expect(list).toHaveCount(0);
      await expect(field).toBeFocused();
      await expect
        .poll(() => field.getAttribute("aria-describedby"))
        .toBe(unchangedFocusDescription);
    },
    reachByKeyboard: async () => {
      await expect(field).toBeFocused();
      await reopen();
      await page.keyboard.press("ArrowDown");
      await expect(field).toBeFocused();
      await expect(field).toHaveAttribute("aria-activedescendant", activeId);
      await page.keyboard.press("ArrowUp");
      await expect(field).toHaveAttribute("aria-activedescendant", activeId);
      await page.keyboard.press("Escape");
      await expect(list).toHaveCount(0);
      await expect(field).toBeFocused();
      for (const pick of ["Enter", "Tab"]) {
        await reopen();
        await page.keyboard.press(pick);
        await expect(list).toHaveCount(0);
        await expect(field).toBeFocused();
        const reference =
          site === "detail" ? `dispatch://${target.key}` : `dispatch://agent/${worker}`;
        const artifactId = documentId;
        if (artifactId === undefined) {
          await expect(field).toHaveValue(new RegExp(reference, "u"));
        } else {
          await expect
            .poll(async () => (await getArtifactText(artifactId)).markdown)
            .toContain(reference);
        }
      }
      await reopen();
      if (site === "state") {
        const facts = host === "outline" ? option : page.getByRole("tooltip");
        await setSessionState(worker, "unresponsive");
        await setSessionLastSeen(worker, lastSeen);
        await expect(
          facts.locator(`[data-tooltip-contributor="${pickerCaller.state}"]`)
        ).toHaveText(
          host === "outline"
            ? "unresponsive, seen just now, but not ended: it keeps its roles and claims, and messages to it are stored"
            : "Unresponsive · seen just now · it has missed its heartbeats without ending: it keeps its roles and claims, and messages are stored for it"
        );
        await expect(time).toHaveAttribute("datetime", seen);
        if (host === "outline") {
          await expect(option).not.toHaveAccessibleName(/keeps its roles|but not ended/u);
        }
        await setSessionState(worker, "live");
        await setSessionLastSeen(worker, lastSeen);
        await expect(
          facts.locator(`[data-tooltip-contributor="${pickerCaller.state}"]`)
        ).toHaveText(stateWords);
      }
      if (host === "outline" && site === "timestamp") {
        await page.keyboard.press("Escape");
        await expect(list).toHaveCount(0);
        await page.keyboard.press("ControlOrMeta+A");
        await page.keyboard.press("Backspace");
        await page.keyboard.type("[[Tooltip mirror context");
        await expect(option).toHaveAttribute("data-ref-kind", "issue");
        await expect(
          option.locator(`[data-tooltip-contributor="${pickerCaller.time}"]`)
        ).toHaveCount(0);
        await expect(
          option.locator(`[data-tooltip-contributor="${pickerCaller.state}"]`)
        ).toHaveCount(0);
        await expect(option.locator(`[data-tooltip-contributor="${pickerCaller.id}"]`)).toHaveCount(
          0
        );
        await expect(
          option.locator(`[data-tooltip-contributor="${pickerCaller.detail}"]`)
        ).toHaveText(target.key);
        await page.keyboard.press("Escape");
        await expect(list).toHaveCount(0);
        await reopen();
        await expect(time).toHaveAttribute("datetime", seen);
      }
      if (host === "outline" && site !== "detail") {
        await expect(option).not.toHaveAccessibleName(
          new RegExp(String(new Date(lastSeen).getFullYear()), "u")
        );
      }
      await expect
        .poll(() => field.getAttribute("aria-describedby"))
        .toBe(unchangedFocusDescription);
    },
    ...(host !== "outline"
      ? {}
      : {
          revealFacts: async () => option.locator(`[data-tooltip-contributor="${own.id}"]`),
        }),
  };
}

async function staticFallback(page: Page): Promise<TooltipCaseSurface> {
  await setLiveSessions([workerSession("")]);
  await page.goto(`/agents/${worker}/live`);
  const trigger = page.getByTestId("agent-view-header").locator(`[data-agent-name="${worker}"]`);
  return surface(page, trigger, worker);
}

async function timestampSurface(
  page: Page,
  trigger: Locator,
  owner = trigger
): Promise<TooltipCaseSurface> {
  await expect(trigger).toHaveCount(1);
  await expect(trigger).toBeVisible();
  const at = await trigger.getAttribute("datetime");
  if (at === null) throw new Error("Timestamp caller has no datetime");
  const words = await page.evaluate((instant) => new Date(instant).toLocaleString(), at);
  return surface(page, trigger, words, owner);
}

const shellTimestampRoutes = [
  "inbox",
  "answers",
  "agents",
  "broadcasts",
  "broadcast",
  "agent-live",
  "agent-artifact",
  "machines",
  "machine",
  "issue",
  "priorities",
  "priority",
  "project",
  "project-document",
  "machine-login",
  "settings",
  "delivery",
  "pipeline",
  "person",
  "not-found",
] as const;
type ShellTimestampRoute = (typeof shellTimestampRoutes)[number];

async function shellTimestamp(page: Page, route: ShellTimestampRoute): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await setLiveSessions([{ ...THREAD_SESSION, machine_id: "tooltip-host", host: "tooltip-host" }]);
  const askId = await seedAskThread(issue.key, question, "A shell timestamp reply.");
  const paths: Partial<Record<ShellTimestampRoute, string>> = {
    inbox: "/",
    answers: "/answers",
    agents: "/agents",
    broadcasts: "/agents/broadcasts",
    "agent-live": `/agents/${THREAD_SESSION.session_id}/live`,
    machines: "/machines",
    machine: "/machines/tooltip-host",
    issue: `/issues/${issue.key}/conversation?issue_page=new`,
    priorities: "/priorities",
    project: "/projects/TREF/issues",
    "machine-login": "/credentials/machine",
    settings: "/settings",
    delivery: "/delivery",
    pipeline: "/pipeline",
    person: "/people/alice",
    "not-found": "/tooltip-caller-not-found",
  };
  if (route === "broadcast") {
    const sent = await createBroadcast({
      body: "The shell broadcast timestamp host.",
      delivery: "btw",
      session_ids: [THREAD_SESSION.session_id],
    });
    paths.broadcast = `/agents/broadcasts/${sent.id}`;
  } else if (route === "agent-artifact") {
    const slug = await uploadAgentPicture(THREAD_SESSION.session_id, "shell-time.png");
    paths["agent-artifact"] = `/agents/${THREAD_SESSION.session_id}/artifacts/${slug}`;
  } else if (route === "priority") {
    const priority = await createPriority({ title: "Shell timestamp priority" });
    paths.priority = `/priorities/${priority.id}`;
  } else if (route === "project-document") {
    const document = await createProjectDocument("TREF", {
      name: "shell-time.md",
      content: "# Shell timestamp\n",
    });
    paths["project-document"] = `/projects/TREF/documents/${document.artifact.slug}`;
  }
  const path = paths[route];
  if (path === undefined) throw new Error(`No real shell page seeded for ${route}`);
  const shell = await openDrawer(page, path);
  const row = shell.locator(`[data-inbox-row="${replyRowId(askId)}"]`);
  const trigger = row
    .locator(`[data-ask-answer-result="${askId}"]`)
    .locator("..")
    .locator("time[datetime]");
  return timestampSurface(page, trigger);
}

type PageTimestampHost =
  | "inbox-thread"
  | "agents-activity"
  | "broadcasts-sent"
  | "broadcast-sent"
  | "person-node"
  | "project-documents"
  | "project-created"
  | "project-sync"
  | "project-document-version"
  | "agent-artifact-upload"
  | "priorities-event"
  | "priority-history"
  | "settings-project"
  | "agent-live-seen"
  | "issue-activity";

async function pageTimestamp(page: Page, host: PageTimestampHost): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await setLiveSessions([workerSession()]);
  let trigger: Locator;
  if (host === "inbox-thread") {
    const root = await seedCommentThread(
      issue.key,
      "A timed Inbox thread",
      "The clock is recorded.",
      {
        ...THREAD_SESSION,
        session_id: worker,
      }
    );
    await page.setViewportSize({ width: 1000, height: 900 });
    await page.goto("/?assignee=everyone");
    trigger = inboxRow(page, replyRowId(root)).locator("time[tabindex='0']");
  } else if (host === "agents-activity") {
    await createComment(issue.key, { body: "A timed worker activity." }, author);
    await page.goto("/agents");
    trigger = agentRow(page, worker).locator("time[datetime]");
  } else if (host === "broadcasts-sent" || host === "broadcast-sent") {
    const sent = await createBroadcast({
      body: "A timed broadcast.",
      delivery: "btw",
      session_ids: [worker],
    });
    await page.goto(
      host === "broadcasts-sent" ? "/agents/broadcasts" : `/agents/broadcasts/${sent.id}`
    );
    trigger =
      host === "broadcasts-sent"
        ? page.locator(`[id="broadcast-${sent.id}-time"] time[datetime]`)
        : page.getByRole("region", { name: "Broadcast", exact: true }).locator("time[datetime]");
  } else if (host === "person-node") {
    await createComment(issue.key, { body: "A timed note by alice." });
    await page.goto("/people/alice");
    trigger = page
      .getByRole("region", { name: "Person", exact: true })
      .getByRole("listitem")
      .filter({ hasText: "A timed note by alice." })
      .locator("time[datetime]");
  } else if (host === "project-documents") {
    await createProjectDocument("TREF", {
      name: "timed-document.md",
      content: "# Timed document\n",
    });
    await page.goto("/projects/TREF/documents");
    trigger = page
      .getByRole("listitem", { name: "timed-document.md", exact: true })
      .locator("time[datetime]");
  } else if (host === "project-created") {
    await patchIssue(issue.key, { status: "todo" });
    await page.goto("/projects/TREF/issues");
    await tabTo(page, page.getByRole("button", { name: "Columns", exact: true }), "Issue columns");
    await page.keyboard.press("Enter");
    await page.getByRole("checkbox", { name: "Created", exact: true }).check();
    await page.keyboard.press("Escape");
    const index = await page
      .locator("thead th")
      .evaluateAll((headers) =>
        headers.findIndex((header) => header.getAttribute("data-column") === "created")
      );
    expect(index).toBeGreaterThanOrEqual(0);
    trigger = page
      .locator(`[data-issue-row="${issue.key}"] > td`)
      .nth(index)
      .locator("time[datetime]");
  } else if (host === "project-sync") {
    await seedFakeGithub({
      "legion/tooltip-architecture": {
        contents: "read",
        files: { "ledger.md": "---\ntitle: Ledger\n---\nThe ledger.\n" },
        installation_id: 101,
      },
    });
    await putArchitectureSource("TREF", { branch: "main", repo: "legion/tooltip-architecture" });
    expect(
      (await syncArchitectureSource("TREF", "legion/tooltip-architecture")).last_error
    ).toBeNull();
    await page.goto("/projects/TREF/architecture");
    trigger = page.getByTestId("architecture-source").locator("time[datetime]");
  } else if (host === "project-document-version") {
    const document = await createProjectDocument("TREF", {
      name: "timed-version.md",
      content: "# Version timestamp\n",
    });
    await createNamedVersion(document.artifact.id, "Tooltip timestamp version");
    await page.goto(`/projects/TREF/documents/${document.artifact.slug}?version=1`);
    trigger = page
      .getByTestId("version-view")
      .getByRole("heading", { name: /^Version 1/u })
      .locator("time[datetime]");
  } else if (host === "agent-artifact-upload") {
    const slug = await uploadAgentPicture(worker, "time-picture.png");
    await page.goto(`/agents/${worker}/artifacts/${slug}`);
    trigger = page
      .locator("p")
      .filter({ hasText: /^Uploaded /u })
      .locator("time[datetime]");
  } else if (host === "priorities-event" || host === "priority-history") {
    const priority = await createPriority({ title: "Tooltip timestamp priority" });
    await patchIssue(issue.key, { advances: [priority.id], status: "todo" });
    await page.goto(host === "priorities-event" ? "/priorities" : `/priorities/${priority.id}`);
    trigger =
      host === "priorities-event"
        ? page.locator(`[data-priority-row="${priority.id}"] time[datetime]`)
        : page
            .getByTestId("priority-margin")
            .getByRole("listitem")
            .filter({ hasText: issue.key })
            .locator("time[datetime]");
  } else if (host === "settings-project") {
    await page.goto("/settings");
    trigger = page.locator("tbody tr").filter({ hasText: "TREF" }).locator("time[datetime]");
  } else if (host === "agent-live-seen") {
    await setSessionState(worker, "unresponsive");
    await setSessionLastSeen(worker, Date.now() - 10 * 60_000);
    await page.goto(`/agents/${worker}/live`);
    trigger = page
      .getByTestId("agent-view-header")
      .getByTestId("agent-unresponsive")
      .locator("time[datetime]");
  } else {
    await createComment(issue.key, { body: "Tooltip activity event." });
    await page.goto(`/issues/${issue.key}/activity`);
    trigger = page
      .locator("#issue-activity-panel li")
      .filter({ hasText: "Tooltip activity event." })
      .locator("time[datetime]");
  }
  return timestampSurface(page, trigger);
}

async function machineLoginTimestamp(
  page: Page,
  field: "Requested" | "Expires"
): Promise<TooltipCaseSurface> {
  if (!usesFakeBroker)
    throw new Error("Machine-login Timestamp requires the harness's fake broker");
  await setBrokerDeviceGrant(true);
  const signin = {
    approve: false,
    created_at: "2026-10-28T09:00:00Z",
    last_used_at: "2026-11-01T18:30:00Z",
    machine: "workstations@example-project.iam.gserviceaccount.com",
    person: "alice",
    signin_id: "11111111-1111-4111-8111-111111111111",
    thumbprint: "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs",
  };
  await setSignIns([signin]);
  await setMachineLogins([
    {
      code: "ABCD-1234",
      signInId: signin.signin_id,
      record: {
        approver: "alice",
        decided: null,
        dispatch_scopes: null,
        enrollment: null,
        expires_at: new Date(Date.now() + 60 * 60_000).toISOString(),
        identifiers: [],
        kind: "person_signin_approve",
        lifetime_seconds: null,
        machine_account: signin.machine,
        reason: "",
        record_id: "record-tooltip-time",
        requested_at: "2026-09-27T00:00:00Z",
        rules_version: "",
        session: { enrollment: null, request: null },
        service: null,
        state: "pending",
        thumbprint: signin.thumbprint,
      },
    },
  ]);
  await page.goto("/credentials/machine");
  const code = page.getByRole("textbox", { name: "Code shown on the machine", exact: true });
  await tabTo(page, code, "Machine login code");
  await page.keyboard.type("abcd1234");
  await tabTo(page, page.getByRole("button", { name: "Look up", exact: true }), "Look up login");
  await page.keyboard.press("Enter");
  const trigger = page
    .locator("dt")
    .filter({ hasText: new RegExp(`^${field}$`, "u") })
    .locator("xpath=following-sibling::dd[1]")
    .locator("time[datetime]");
  return timestampSurface(page, trigger);
}

type ClaimHost = "issue" | "board" | "list";
type ClaimKind = "named" | "untitled" | "human";

async function claimCase(
  page: Page,
  host: ClaimHost,
  kind: ClaimKind,
  time = false
): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await setLiveSessions([workerSession(kind === "untitled" ? "" : "Tooltip worker")]);
  await patchIssue(issue.key, { status: "todo" });
  await claimIssue(issue.key, kind === "human" ? {} : author);
  const saved = (await getIssue(issue.key)).claim;
  if (saved === null || saved === undefined)
    throw new Error("The real issue did not retain its claim");
  await page.goto(host === "issue" ? `/issues/${issue.key}` : "/projects/TREF/issues");
  let scope: Locator | Page = page;
  if (host === "board") {
    await tabTo(page, page.getByRole("button", { name: "Board", exact: true }), "Claim board view");
    await page.keyboard.press("Enter");
    scope = page.locator(`[data-board-card="${issue.key}"]`);
  } else if (host === "list") {
    await tabTo(
      page,
      page.getByRole("button", { name: "Columns", exact: true }),
      "Claim table columns"
    );
    await page.keyboard.press("Enter");
    await page.getByRole("checkbox", { name: "Claimed by", exact: true }).check();
    await page.keyboard.press("Escape");
    scope = page.locator(`[data-issue-row="${issue.key}"]`);
  }
  const chip = scope.getByTestId("issue-claim");
  await expect(chip).toHaveCount(1);
  if (time) return timestampSurface(page, chip.locator(`time[datetime="${saved.at}"]`));
  const instant = await page.evaluate((at) => new Date(at).toLocaleString(), saved.at);
  const name =
    kind === "human" ? "alice" : kind === "untitled" ? "session:c203cd9d…" : "Tooltip worker";
  const owner = kind === "named" ? chip.locator(`[data-agent-name="${worker}"] a[href]`) : chip;
  const result = surface(
    page,
    chip,
    `Claimed by ${name} · since ${instant}. A claim marks who is implementing this issue, so two agents never take the same work.`,
    owner
  );
  if (kind === "named") return result;
  return {
    ...result,
    reachByKeyboard: async () => {
      await tabTo(page, owner, `${host} ${kind} claim facts`);
      const path = page.url();
      await page.keyboard.press("Enter");
      await expect(page).toHaveURL(path);
      expect((await getIssue(issue.key)).claim).toEqual(saved);
    },
  };
}

async function suppressedClaim(page: Page, time: boolean): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await setLiveSessions([
    workerSession(),
    { ...listedSession(claimant, "Changed tooltip worker"), roles: [] },
  ]);
  await claimIssue(issue.key, author);
  const initial = (await getIssue(issue.key)).claim;
  if (initial === null || initial === undefined) throw new Error("Initial claim was not stored");
  const expected = async (at: string, name: string) => {
    const instant = await page.evaluate((value) => new Date(value).toLocaleString(), at);
    return `Claimed by ${name} · since ${instant}. A claim marks who is implementing this issue, so two agents never take the same work.`;
  };
  const sockets = watchLiveSockets(page);
  await gotoIssue(page, `/issues/${issue.key}/conversation?issue_page=new`);
  await expectOpeningLanded(page);
  await page.keyboard.press("j");
  await page.keyboard.press("Home");
  await page.keyboard.press("Shift+M");
  const details = page.getByTestId("desktop-margin-shell");
  await expect(details).toBeVisible();
  const facts = details.locator("[data-claim-facts]");
  const chip = details.getByTestId("issue-claim");
  await expect(facts).toHaveText(await expected(initial.at, "Tooltip worker"));
  await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
  await releaseClaim(issue.key, author);
  await expect(facts).toHaveCount(0);
  const changedAuthor = { actor: { id: claimant, kind: "session" as const }, as: "agent" as const };
  await claimIssue(issue.key, changedAuthor);
  const changed = (await getIssue(issue.key)).claim;
  if (changed === null || changed === undefined) throw new Error("Changed claim was not stored");
  expect(changed.at).not.toBe(initial.at);
  await expect(facts).toHaveText(await expected(changed.at, "Changed tooltip worker"));
  await expect(facts.locator("time")).toHaveAttribute("datetime", changed.at);
  await expect(facts).not.toContainText("Claimed by Tooltip worker ·");
  await releaseClaim(issue.key, changedAuthor);
  await expect(facts).toHaveCount(0);
  await expect(chip).toHaveCount(0);
  await claimIssue(issue.key, author);
  const restored = (await getIssue(issue.key)).claim;
  if (restored === null || restored === undefined) throw new Error("Restored claim was not stored");
  const words = time
    ? await page.evaluate((value) => new Date(value).toLocaleString(), restored.at)
    : await expected(restored.at, "Tooltip worker");
  await expect(facts).toHaveText(await expected(restored.at, "Tooltip worker"));
  const trigger = time ? chip.locator(`time[datetime="${restored.at}"]`) : chip;
  const owner = chip.locator(`[data-agent-name="${worker}"] a[href]`);
  await expect(trigger).not.toHaveAttribute("tabindex");
  return {
    ...surface(page, trigger, words, owner),
    revealFacts: async () => (time ? facts.locator(`time[datetime="${restored.at}"]`) : facts),
  };
}

async function oversizedOutlinePicker(page: Page): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  const now = Date.now();
  const lastSeen = now - 5 * 60_000;
  const seen = new Date(lastSeen).toISOString();
  const longDir =
    "/workspaces/ledger-mirror-checkpoint-verification-pipeline/packages/dispatch/web/src/features/issue-page/threads/long-directory-segment";
  await page.clock.setFixedTime(now);
  await setLiveSessions([{ ...workerSession(""), dir: longDir, last_seen: lastSeen }]);
  await setSessionState(worker, "unresponsive");
  await setSessionLastSeen(worker, lastSeen);
  await gotoIssue(page, `/issues/${issue.key}/conversation?issue_page=new`);
  await expectOpeningLanded(page);
  const field = commentField(page);
  await expect(field).toBeVisible();
  const unchangedFocusDescription = await field.getAttribute("aria-describedby");
  await tabTo(page, field, "Outline oversized picker field");
  await page.keyboard.type("@session:c203cd9d");
  const list = page.getByRole("listbox");
  const option = list.getByRole("option", { selected: true });
  await expect(option).toHaveCount(1);
  const activeId = await option.getAttribute("id");
  if (activeId === null) throw new Error("Oversized outline option has no id");
  await expect(field).toHaveAttribute("aria-activedescendant", activeId);
  const instant = await page.evaluate((at) => new Date(at).toLocaleString(), seen);
  const expectedFacts: readonly [string, string][] = [
    [pickerCaller.id, worker],
    [
      pickerCaller.state,
      "unresponsive, seen 5 minutes ago, but not ended: it keeps its roles and claims, and messages to it are stored",
    ],
    [pickerCaller.fallback, worker],
    [pickerCaller.detail, `${longDir} · 5 minutes ago`],
    [pickerCaller.time, instant],
  ];
  return {
    trigger: option,
    focusTarget: field,
    descriptionOwner: option,
    unchangedFocusDescription,
    words: worker,
    reachByKeyboard: async () => {
      await expect(field).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await expect(field).toHaveAttribute("aria-activedescendant", activeId);
      await page.keyboard.press("ArrowUp");
      await expect(field).toHaveAttribute("aria-activedescendant", activeId);
      await expect
        .poll(() => field.getAttribute("aria-describedby"))
        .toBe(unchangedFocusDescription);
    },
    revealFacts: async () => {
      const listRect = await list.boundingBox();
      expect(listRect, "Oversized NoTooltips listbox has a drawn viewport").not.toBeNull();
      for (const [contributorId, text] of expectedFacts) {
        const fact = option.locator(`[data-tooltip-contributor="${contributorId}"]`);
        await expect(fact, `Oversized option draws ${contributorId}`).toHaveText(text);
        const factRect = await fact.boundingBox();
        expect(factRect, `Oversized option ${contributorId} has a drawn box`).not.toBeNull();
        if (listRect !== null && factRect !== null) {
          expect(
            factRect.y + factRect.height,
            `Oversized NoTooltips option clipped ${contributorId} (${JSON.stringify(factRect)}) below listbox viewport (${JSON.stringify(listRect)})`
          ).toBeLessThanOrEqual(listRect.y + listRect.height + 1);
        }
      }
      return option.locator(`[data-tooltip-contributor="${pickerCaller.id}"]`);
    },
  };
}

type OutlineTimestampHost =
  | "collaborator-legion"
  | "collaborator-person"
  | "history-event"
  | "history-handoff"
  | "history-turn"
  | "record-entry"
  | "record-entry-deleted"
  | "thread-row";

async function outlineTimestampCase(
  page: Page,
  host: OutlineTimestampHost
): Promise<TooltipCaseSurface> {
  const issue = await projectIssue();
  await setLiveSessions([workerSession(), listedSession(liveTester, "Live tester")]);
  let targetId = "";
  let replyId = "";
  let rootCreatedAt = "";
  if (host === "collaborator-legion") {
    await publishRoleHolderHistory(issue.key);
  } else if (host === "collaborator-person") {
    await patchIssue(issue.key, { assignee: "alice" });
    await createComment(issue.key, { body: "Bob collaborator timestamp." }, { login: "bob" });
  } else if (host === "history-event") {
    await patchIssue(issue.key, { priority: 1 });
  } else if (host === "history-handoff") {
    await createHandoff(
      issue.key,
      "implementer",
      { summary: "Tooltip handoff proof" },
      author.actor
    );
  } else if (host === "history-turn") {
    const turn = await createComment(
      issue.key,
      { body: "Agents-only history turn proof." },
      author
    );
    targetId = turn.id;
  } else if (host === "thread-row") {
    const root = await createComment(issue.key, {
      body: "First thread root for distinct activity.",
    });
    targetId = root.id;
    rootCreatedAt = root.created_at;
    await page.waitForTimeout(1_100);
    const reply = await createComment(
      issue.key,
      { body: "Later reply advancing thread activity.", reply_to: root.id },
      author
    );
    replyId = reply.id;
  } else {
    const root = await createComment(issue.key, { body: "Opened record entry timestamp." });
    targetId = root.id;
    if (host === "record-entry-deleted") {
      const reply = await createComment(
        issue.key,
        { body: "Reply keeping deleted root thread visible.", reply_to: root.id },
        author
      );
      replyId = reply.id;
      await deleteComment(root.id);
    }
  }
  await gotoIssue(page, `/issues/${issue.key}/conversation?issue_page=new`);
  await expectOpeningLanded(page);

  if (host === "collaborator-legion" || host === "collaborator-person") {
    await page.keyboard.press("Shift+M");
    const details = page.getByTestId("desktop-margin-shell");
    await expect(details).toBeVisible();
    const toggle = details.getByRole("button", { name: "Collaborators", exact: true });
    await tabTo(page, toggle, "Collaborators toggle");
    if ((await toggle.getAttribute("aria-expanded")) !== "true") {
      await page.keyboard.press("Enter");
    }
    const region = details.getByRole("region", { name: "Collaborators", exact: true });
    await expect(region).toBeVisible();
    if (host === "collaborator-legion") {
      const row = region
        .getByRole("region", { name: "Legion agents", exact: true })
        .getByRole("listitem")
        .filter({ has: page.locator(`[data-agent-name="${liveTester}"]`) });
      const trigger = row.locator("div time[datetime]").first();
      await expect(trigger).toBeVisible();
      await expect(trigger).not.toHaveAttribute("tabindex");
      const at = await trigger.getAttribute("datetime");
      if (at === null) throw new Error("Legion collaborator timestamp has no datetime");
      const words = await page.evaluate((value) => new Date(value).toLocaleString(), at);
      const owner = row.locator(`[data-agent-name="${liveTester}"] a[href]`);
      return {
        ...surface(page, trigger, words, owner),
        revealFacts: async () => row.locator(`[data-timestamp-fact="${at}"] dd time`),
      };
    }
    const people = region.getByRole("region", { name: "People", exact: true });
    const bobRow = people.getByRole("listitem").filter({ hasText: "bob" });
    const aliceRow = people.getByRole("listitem").filter({ hasText: "alice" });
    await expect(aliceRow.locator("[data-timestamp-fact]")).toHaveCount(0);
    const trigger = bobRow.locator("div time[datetime]").first();
    await expect(trigger).toBeVisible();
    await expect(trigger).not.toHaveAttribute("tabindex");
    const at = await trigger.getAttribute("datetime");
    if (at === null) throw new Error("Person collaborator timestamp has no datetime");
    const words = await page.evaluate((value) => new Date(value).toLocaleString(), at);
    return {
      ...surface(page, trigger, words, toggle),
      revealFacts: async () => bobRow.locator(`[data-timestamp-fact="${at}"] dd time`),
    };
  }

  if (host === "history-event" || host === "history-handoff" || host === "history-turn") {
    await page.keyboard.press("Shift+M");
    const details = page.getByTestId("desktop-margin-shell");
    await expect(details).toBeVisible();
    const history = details.getByTestId("issue-history");
    await expect(history).toBeVisible();
    if (host === "history-event") {
      const entry = history
        .locator("li[data-event-seq]")
        .filter({ hasText: "updated the issue" })
        .first();
      const trigger = entry.locator("time[datetime]").first();
      await expect(trigger).toBeVisible();
      await expect(trigger).not.toHaveAttribute("tabindex");
      const at = await trigger.getAttribute("datetime");
      if (at === null) throw new Error("History event timestamp has no datetime");
      const words = await page.evaluate((value) => new Date(value).toLocaleString(), at);
      const owner = entry.getByRole("button", { name: /^(Pin|Unpin)$/u }).first();
      return {
        ...surface(page, trigger, words, owner),
        revealFacts: async () => entry.locator(`[data-timestamp-fact="${at}"] dd time`),
      };
    }
    if (host === "history-handoff") {
      const line = history.locator("[data-handoff-line]").first();
      const entry = line.locator("xpath=ancestor::li[1]");
      const trigger = line.locator("> time[datetime]");
      await expect(trigger).toBeVisible();
      await expect(trigger).not.toHaveAttribute("tabindex");
      const at = await trigger.getAttribute("datetime");
      if (at === null) throw new Error("History handoff timestamp has no datetime");
      const words = await page.evaluate((value) => new Date(value).toLocaleString(), at);
      const owner = entry.getByRole("button", { name: /^(Hide fields|Show fields)$/u });
      return {
        ...surface(page, trigger, words, owner),
        revealFacts: async () => entry.locator(`[data-timestamp-fact="${at}"] dd time`),
      };
    }
    const turn = history.locator(`[data-history-item="${targetId}"]`);
    const owner = turn.locator("a[data-history-time]");
    const trigger = owner.locator("time[datetime]");
    await expect(trigger).toBeVisible();
    await expect(trigger).not.toHaveAttribute("tabindex");
    const at = await trigger.getAttribute("datetime");
    if (at === null) throw new Error("History turn timestamp has no datetime");
    const words = await page.evaluate((value) => new Date(value).toLocaleString(), at);
    const escaped = new RegExp(words.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&"), "u");
    await expect(owner).not.toHaveAccessibleName(escaped);
    const factId = await turn.locator(`[data-timestamp-fact="${at}"]`).getAttribute("id");
    expect(factId).toBeTruthy();
    if (factId !== null) {
      await expect
        .poll(async () => (await owner.getAttribute("aria-describedby"))?.split(/\s+/u) ?? [])
        .toContain(factId);
    }
    return {
      ...surface(page, trigger, words, owner),
      revealFacts: async () => turn.locator(`[data-timestamp-fact="${at}"] dd time`),
    };
  }

  await page.keyboard.press("t");
  await page.keyboard.press("t");
  const threads = page.getByRole("region", { name: "Threads", exact: true });
  await expect(threads).toBeVisible();
  const row = threads.locator(`[data-thread-row="${targetId}"]`);
  const link = row.getByRole("link");
  await expect(link).toHaveCount(1);
  if (host === "thread-row") {
    const trigger = row.locator("[data-thread-activity] time[datetime]");
    await expect(trigger).toHaveCount(1);
    await expect(trigger).not.toHaveAttribute("tabindex");
    const at = await trigger.getAttribute("datetime");
    if (at === null) throw new Error("ThreadRow timestamp has no datetime");
    expect(at).not.toBe(rootCreatedAt);
    const words = await page.evaluate((value) => new Date(value).toLocaleString(), at);
    const rootWords = await page.evaluate(
      (value) => new Date(value).toLocaleString(),
      rootCreatedAt
    );
    expect(words).not.toBe(rootWords);
    const escaped = new RegExp(words.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&"), "u");
    await expect(link).toHaveAccessibleName(/First thread root for distinct activity\./u);
    await expect(link).not.toHaveAccessibleName(escaped);
    const factId = await row.locator(`[data-timestamp-fact="${at}"]`).getAttribute("id");
    expect(factId).toBeTruthy();
    if (factId !== null) {
      await expect
        .poll(async () => (await link.getAttribute("aria-describedby"))?.split(/\s+/u) ?? [])
        .toContain(factId);
    }
    return {
      ...surface(page, trigger, words, link),
      revealFacts: async () => row.locator(`[data-timestamp-fact="${at}"] dd time`),
    };
  }

  await tabTo(page, link, "Thread row link");
  await page.keyboard.press("Enter");
  const entry = threads.locator(`[data-thread-entry="${targetId}"]`);
  await expect(entry).toBeVisible();
  const trigger = entry.locator("p time[datetime]").first();
  await expect(trigger).not.toHaveAttribute("tabindex");
  const at = await trigger.getAttribute("datetime");
  if (at === null) throw new Error("RecordEntry timestamp has no datetime");
  const words = await page.evaluate((value) => new Date(value).toLocaleString(), at);
  const owner =
    host === "record-entry-deleted"
      ? threads
          .locator(`[data-thread-entry="${replyId}"]`)
          .getByRole("button", { name: "Reply", exact: true })
      : entry.getByRole("button", { name: "Reply", exact: true });
  return {
    ...surface(page, trigger, words, owner),
    revealFacts: async () => entry.locator(`[data-timestamp-fact="${at}"] dd time`),
  };
}

export const tooltipSeeds: Readonly<Record<string, TooltipCaseSeed>> = {
  "inbox-request-awaits-many": (page) => requestAwaits(page, false),
  "inbox-request-awaits-one": (page) => requestAwaits(page, true),
  "inbox-owner-issue-strip": (page) => ownerLink(page, false),
  "inbox-owner-document-strip": (page) => ownerLink(page, true),
  "inbox-agent-owner-short": (page) => threadOwner(page, "short"),
  "inbox-agent-owner-phone": (page) => threadOwner(page, "phone"),
  "inbox-agent-owner-pane": (page) => threadOwner(page, "pane"),
  "agents-shell-agent-owner": (page) => threadOwner(page, "agents-shell"),
  "issue-shell-agent-owner": (page) => threadOwner(page, "issue-shell"),
  "inbox-recipient-follower": (page) => recipient(page, "follower"),
  "inbox-recipient-reached": (page) => recipient(page, "reached"),
  "inbox-recipient-bare-route": (page) => recipient(page, "bare-route"),
  "inbox-recipient-subscriber": (page) => recipient(page, "subscriber"),
  "inbox-recipient-broad-subscription": (page) => recipient(page, "broad-subscription"),
  "inbox-inherited-priority-ask": (page) => priorityTag(page, false),
  "inbox-inherited-priority-thread": (page) => priorityTag(page, true),
  "inbox-deleted-thread-title": (page) => deletedTitle(page, "short"),
  "agents-shell-deleted-thread-title": (page) => deletedTitle(page, "agents-shell"),
  "issue-shell-deleted-thread-title": (page) => deletedTitle(page, "issue-shell"),
  "agents-unresponsive-note": (page) => unresponsive(page, "agents"),
  "agent-live-unresponsive-note": (page) => unresponsive(page, "live"),
  "agents-running-state-mark": (page) => agentNameCase(page, "state"),
  "agents-fallback-session-id": (page) => agentNameCase(page, "fallback"),
  "agents-open-live-link": (page) => agentNameCase(page, "live-link"),
  "inbox-question-preview": (page) => markdown(page, "inbox"),
  "inbox-thread-preview-link": (page) => markdown(page, "thread"),
  "broadcasts-preview-link": (page) => markdown(page, "broadcasts"),
  "person-node-preview": (page) => markdown(page, "person"),
  "agents-shell-thread-preview": (page) => markdown(page, "agents-shell"),
  "issue-shell-thread-preview": (page) => markdown(page, "issue-shell"),
  "issue-map-timestamp": mapTime,
  "issue-thread-disclosure-read-error": disclosureError,
  "issue-picker-session-id": (page) => pickerCase(page, "conversation", "session-id"),
  "issue-picker-detail": (page) => pickerCase(page, "conversation", "detail"),
  "agent-live-picker-detail": (page) => pickerCase(page, "live", "detail"),
  "project-document-picker-detail": (page) => pickerCase(page, "document", "detail"),
  "issue-outline-picker-session-id": (page) => pickerCase(page, "outline", "session-id"),
  "issue-outline-picker-detail": (page) => pickerCase(page, "outline", "agent-detail"),
  "agent-live-fallback-session-id": staticFallback,
  "project-document-picker-session-id": (page) => pickerCase(page, "document", "session-id"),
  "issue-picker-agent-detail": (page) => pickerCase(page, "conversation", "agent-detail"),
  "agent-live-picker-agent-detail": (page) => pickerCase(page, "live", "agent-detail"),
  "issue-picker-state-mark": (page) => pickerCase(page, "conversation", "state"),
  "issue-outline-picker-state-mark": (page) => pickerCase(page, "outline", "state"),
  "issue-picker-fallback-session-id": (page) => pickerCase(page, "conversation", "fallback"),
  "issue-outline-picker-fallback-session-id": (page) => pickerCase(page, "outline", "fallback"),
  "issue-picker-timestamp": (page) => pickerCase(page, "conversation", "timestamp"),
  "issue-outline-picker-timestamp": (page) => pickerCase(page, "outline", "timestamp"),
  "issue-outline-picker-oversized-option": oversizedOutlinePicker,
  "inbox-thread-timestamp": (page) => pageTimestamp(page, "inbox-thread"),
  "agents-activity-timestamp": (page) => pageTimestamp(page, "agents-activity"),
  "broadcasts-sent-timestamp": (page) => pageTimestamp(page, "broadcasts-sent"),
  "broadcast-sent-timestamp": (page) => pageTimestamp(page, "broadcast-sent"),
  "person-node-timestamp": (page) => pageTimestamp(page, "person-node"),
  "project-document-list-timestamp": (page) => pageTimestamp(page, "project-documents"),
  "project-issue-created-timestamp": (page) => pageTimestamp(page, "project-created"),
  "project-source-sync-timestamp": (page) => pageTimestamp(page, "project-sync"),
  "project-document-version-timestamp": (page) => pageTimestamp(page, "project-document-version"),
  "agent-artifact-upload-timestamp": (page) => pageTimestamp(page, "agent-artifact-upload"),
  "priorities-newest-event-timestamp": (page) => pageTimestamp(page, "priorities-event"),
  "priority-history-timestamp": (page) => pageTimestamp(page, "priority-history"),
  "settings-project-timestamp": (page) => pageTimestamp(page, "settings-project"),
  "agent-live-seen-timestamp": (page) => pageTimestamp(page, "agent-live-seen"),
  "issue-activity-timestamp": (page) => pageTimestamp(page, "issue-activity"),
  "machine-login-requested-timestamp": (page) => machineLoginTimestamp(page, "Requested"),
  "machine-login-expires-timestamp": (page) => machineLoginTimestamp(page, "Expires"),
  ...Object.fromEntries(
    shellTimestampRoutes.map((route) => [
      `${route}-shell-timestamp`,
      (page: Page) => shellTimestamp(page, route),
    ])
  ),
  "issue-named-claim-facts": (page) => claimCase(page, "issue", "named"),
  "issue-untitled-claim-facts": (page) => claimCase(page, "issue", "untitled"),
  "issue-human-claim-facts": (page) => claimCase(page, "issue", "human"),
  "project-board-named-claim-facts": (page) => claimCase(page, "board", "named"),
  "project-board-untitled-claim-facts": (page) => claimCase(page, "board", "untitled"),
  "project-list-named-claim-facts": (page) => claimCase(page, "list", "named"),
  "project-list-untitled-claim-facts": (page) => claimCase(page, "list", "untitled"),
  "issue-claim-timestamp": (page) => claimCase(page, "issue", "named", true),
  "project-board-claim-timestamp": (page) => claimCase(page, "board", "named", true),
  "project-list-claim-timestamp": (page) => claimCase(page, "list", "named", true),
  "issue-outline-claim-facts": (page) => suppressedClaim(page, false),
  "issue-outline-claim-timestamp": (page) => suppressedClaim(page, true),
  "issue-outline-collaborator-legion-timestamp": (page) =>
    outlineTimestampCase(page, "collaborator-legion"),
  "issue-outline-collaborator-person-timestamp": (page) =>
    outlineTimestampCase(page, "collaborator-person"),
  "issue-outline-history-event-timestamp": (page) => outlineTimestampCase(page, "history-event"),
  "issue-outline-history-handoff-timestamp": (page) =>
    outlineTimestampCase(page, "history-handoff"),
  "issue-outline-history-turn-timestamp": (page) => outlineTimestampCase(page, "history-turn"),
  "issue-outline-record-entry-timestamp": (page) => outlineTimestampCase(page, "record-entry"),
  "issue-outline-record-entry-deleted-timestamp": (page) =>
    outlineTimestampCase(page, "record-entry-deleted"),
  "issue-outline-thread-row-timestamp": (page) => outlineTimestampCase(page, "thread-row"),
};
