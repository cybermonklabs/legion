/** @stack real sends a BTW message and asserts the exchange; Clear is a write re-read after a
 *  reload; needs a session reply delivered live */

import type { Message } from "@legion/contracts";
import type { CreateBroadcastV2Input } from "@legion/contracts/dispatch-api-v2";
import { COMPOSER_WORDS } from "../web/src/features/conversation/composer-words";
import {
  agentFilter,
  agentGroupToggle,
  agentRow,
  BROADCAST_REFUSED,
  broadcastSends,
  type FakeSession,
  getSentMessages,
  isBroadcastInput,
  openAgentFilter,
  openAgentFilters,
  pickAgentFilter,
  postedBroadcasts,
  QUEUED,
  refuseBroadcasts,
  setLiveSessions,
  setSessionLive,
  setSessionRecord,
  shownAgentRows,
  toggleAgentGroup,
} from "./agents";
import {
  createAgentMessage,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  disconnectLiveSockets,
  getAgentStates,
  listAgentMessages,
  putAgentState,
  queuedEnvelopesOf,
  replyToMessageDelivery,
} from "./api";
import { recordClipboard } from "./clipboard";
import { setDefaultFont } from "./default-font";
import { coveredPresses, pressFaults } from "./design-audits";
import { holdFirstRequest } from "./editor";
import { listTrigger, pickFromList } from "./filters";
import { blankPlaces, withFontlessPage } from "./fontless";
import { agentFilterRow } from "./inbox-filter";
import { inboxList } from "./inbox-pane";
import { compactInboxLink } from "./inbox-threads";
import { distinctKeys, type KeyedWrite, keyedWrite } from "./keyed-writes";
import { besideTouchTest } from "./mouse-beside-touch";
import { expectClearPresses } from "./press-areas";
import { setCreatedAt } from "./seed";
import { sessionIds } from "./session-ids";
import { closeControlPanel } from "./table-controls";
import { expect, type Locator, type Page, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

function nextPaint(page: Page): Promise<void> {
  return page.evaluate(() => {
    const painted = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => painted.resolve()));
    return painted.promise;
  });
}

const planner: FakeSession = {
  capabilities: ["aside", "btw"],
  dir: "/workspaces/planner",
  last_seen: Date.now() - 30_000,
  machine_id: "planner-host",
  roles: ["planner"],
  session_id: sessionIds.planner,
  title: "Planner",
};
const reviewer: FakeSession = {
  capabilities: ["aside"],
  dir: "/workspaces/reviewer",
  last_seen: Date.now() - 5 * 60_000,
  machine_id: "reviewer-host",
  roles: ["reviewer"],
  session_id: sessionIds.reviewer,
  title: "Reviewer",
};
const silent: FakeSession = {
  capabilities: ["aside", "btw"],
  dir: "/workspaces/silent",
  last_seen: Date.now() - 10_000,
  machine_id: "silent-host",
  roles: [],
  session_id: sessionIds.silent,
  title: "Silent",
};
const archivist: FakeSession = {
  capabilities: ["aside", "btw"],
  dir: "/workspaces/archivist",
  last_seen: Date.now() - 45 * 60_000,
  machine_id: "archivist-host",
  roles: [],
  session_id: sessionIds.archivist,
  title: "Archivist",
};

// SLOW(>=2s): one page tour over four sessions - order, groups, pills, pin, clipboard and an
// If this test fails because it is brittle, delete it.
test("Agents puts who needs you first, groups the rest by what each is doing, shows one whose-turn pill per side, pins a card, copies identifiers, and holds an issue-less BTW conversation", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([planner, reviewer, silent, archivist]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Agent page activity" });
  const asPlanner = {
    actor: { id: planner.session_id, kind: "session" as const },
    as: "agent" as const,
  };
  await createAsk(issue.key, { question: "First" }, asPlanner);
  const answered = await createAsk(issue.key, { question: "Second" }, asPlanner);
  await createComment(issue.key, { ask_id: answered.id, body: "Which release?" });
  const theirs = await createIssue(
    { project: "CORE", title: "Bob's agent work" },
    { login: "bob" }
  );
  await createAsk(theirs.key, { question: "Third" }, asPlanner);
  const theirsAnswered = await createAsk(theirs.key, { question: "Fourth" }, asPlanner);
  await createComment(
    theirs.key,
    { ask_id: theirsAnswered.id, body: "Bob replied." },
    { login: "bob" }
  );
  await createComment(
    issue.key,
    { body: "Reviewing the diff." },
    { actor: { id: reviewer.session_id, kind: "session" }, as: "agent" }
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const copied = await recordClipboard(page);
    await page.goto("/agents");
    const width = "1280";

    const agents = page.getByRole("region", { name: "Agents" });
    await expect(page.getByRole("link", { name: "Agents", exact: true })).toBeVisible();
    const plannerCard = agentRow(page, planner.session_id);
    const reviewerCard = agentRow(page, reviewer.session_id);
    await expect(plannerCard).toBeVisible();
    await expect(reviewerCard).toBeVisible();

    const silentCard = agentRow(page, silent.session_id);
    const archivistCard = agentRow(page, archivist.session_id);
    const idleToggle = agentGroupToggle(page, "idle");
    const quietToggle = agentGroupToggle(page, "quiet");
    await expect(agentGroupToggle(page, "needs-you")).toHaveAccessibleName("Waiting on you (1)");
    await expect(agentGroupToggle(page, "active")).toHaveAccessibleName("Active (1)");
    await expect(idleToggle).toHaveAccessibleName("Idle (1)");
    await expect(quietToggle).toHaveAccessibleName("Quiet (1)");
    const shownTitles = shownAgentRows(page).locator("h2");
    await expect(shownTitles).toHaveText(["Planner", "Reviewer", "Silent", "Archivist"]);
    await expect(idleToggle).toBeVisible();
    await expect(quietToggle).toBeVisible();
    const idleBox = await idleToggle.boundingBox();
    const quietBox = await quietToggle.boundingBox();
    if (idleBox === null || quietBox === null) throw new Error("group headings not laid out");
    expect(quietBox.y).toBeGreaterThanOrEqual(idleBox.y + idleBox.height);
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`agents-groups-${width}.png`),
    });

    await toggleAgentGroup(page, "idle");
    await expect(shownTitles).toHaveText(["Planner", "Reviewer", "Archivist"]);
    await expect(silentCard).toHaveCount(0);
    await toggleAgentGroup(page, "idle");
    await expect(shownTitles).toHaveText(["Planner", "Reviewer", "Silent", "Archivist"]);
    await expect(silentCard.getByText("No Dispatch activity", { exact: true })).toBeVisible();
    await expect(silentCard.getByRole("img", { exact: true, name: "Running" })).toBeVisible();

    const archivistState = archivistCard.getByRole("img", { exact: true, name: "Running" });
    await expect(archivistState).toBeVisible();
    await expect(archivistState).toHaveAttribute("title", /^Running · seen \d+ minutes ago$/);
    await archivistCard.getByRole("button", { exact: true, name: "Archivist" }).click();
    await expect(archivistCard.getByRole("textbox", { name: "Comment" })).toBeVisible();
    await toggleAgentGroup(page, "quiet");
    await expect(archivistCard).toHaveCount(1);
    await expect(archivistCard).toBeHidden();
    await expect(plannerCard.getByRole("img", { exact: true, name: "Running" })).toBeVisible();
    await expect(
      plannerCard.getByRole("link", { name: "Open live conversation with Planner" })
    ).toHaveAttribute("href", `/agents/${planner.session_id}/live`);

    const composers = agents.getByRole("textbox", { includeHidden: true, name: "Comment" });
    await expect(composers).toHaveCount(1);
    const archivistComposer = archivistCard.getByRole("textbox", {
      includeHidden: true,
      name: "Comment",
    });
    await expect(archivistComposer).toHaveCount(1);
    await expect(archivistComposer).toBeHidden();
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`agents-collapsed-${width}.png`),
    });
    const reviewerToggle = reviewerCard.getByRole("button", { exact: true, name: "Reviewer" });
    await expect(reviewerToggle).toHaveAttribute("aria-expanded", "false");
    await reviewerToggle.click();
    await expect(reviewerToggle).toHaveAttribute("aria-expanded", "true");
    await expect(reviewerCard.getByRole("form", { name: "Comment composer" })).toBeVisible();
    await expect(
      plannerCard.getByRole("textbox", { includeHidden: true, name: "Comment" })
    ).toHaveCount(0);
    await reviewerToggle.click();
    const reviewerComposer = reviewerCard.getByRole("textbox", {
      includeHidden: true,
      name: "Comment",
    });
    await expect(reviewerComposer).toHaveCount(1);
    await expect(reviewerComposer).toBeHidden();

    await plannerCard
      .getByRole("button", { name: `Copy session ID ${planner.session_id}` })
      .click();
    await expect(plannerCard.getByText("Copied", { exact: true })).toBeVisible();
    await plannerCard.getByRole("button", { name: "Copy agent title Planner" }).click();
    await expect.poll(copied).toEqual([planner.session_id, "Planner"]);

    const needsYou = plannerCard.getByRole("link", { name: "Asks waiting on you 1" });
    await expect(needsYou).toHaveAttribute("href", `/?agent=${planner.session_id}`);
    const waitingOnAgent = plannerCard.getByRole("link", { name: "Waiting on agent 2" });
    await expect(waitingOnAgent).toHaveAttribute(
      "href",
      `/?agent=${planner.session_id}&assignee=everyone`
    );
    await expect(plannerCard.getByText(/^Open asks/)).toHaveCount(0);
    await expect(
      reviewerCard.getByRole("link", { name: /Asks waiting on you|Waiting on agent/ })
    ).toHaveCount(0);
    await expect(
      reviewerCard.getByText(/^(Asks waiting on you|Waiting on agent|Open asks)/)
    ).toHaveCount(0);

    await reviewerCard.getByRole("button", { name: "Pin Reviewer" }).click();
    await expect(reviewerCard.getByRole("button", { name: "Unpin Reviewer" })).toBeVisible();
    await expect(shownTitles).toHaveText(["Planner", "Reviewer", "Silent"]);

    const plannerToggle = plannerCard.getByRole("button", { exact: true, name: "Planner" });
    await plannerToggle.click();
    await page.mouse.move(0, 0);
    await expect(plannerCard.getByRole("form", { name: "Comment composer" })).toBeVisible();
    await expect(plannerCard).toContainText(COMPOSER_WORDS.refusals.empty);
    const body = "Please inspect the current implementation.";
    const sentBody = `${body}\n`;
    const sent = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().endsWith(`/api/v1/agents/${planner.session_id}/messages`) &&
        response.status() === 201
    );
    const composer = plannerCard.getByRole("textbox", { name: "Comment" });
    await composer.fill(`/btw ${body}`);
    await composer.press("Enter");
    await expect(composer).toHaveValue(`/btw ${sentBody}`);
    await composer.press("Control+Enter");
    const request = await sent;
    expect(keyedWrite(request.request())).toEqual({
      input: { body: sentBody, delivery: "btw" },
      key: expect.any(String),
    });
    const message = (await request.json()) as { id: string };
    await expect.poll(getSentMessages).toMatchObject([{ target_session: planner.session_id }]);

    await replyToMessageDelivery(
      message.id,
      { attempt: 1, body: "The implementation is ready." },
      { id: planner.session_id, kind: "session" }
    );
    const conversation = plannerCard.getByRole("list", { name: "Conversation with Planner" });
    await expect(conversation).toContainText(body);
    await expect(conversation).toContainText("The implementation is ready.");

    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`agents-expanded-${width}.png`),
    });

    const selected = "(?:item=[^&]+&)?";
    const list = inboxList(page);
    await needsYou.click();
    await expect(page).toHaveURL(
      new RegExp(`\\?agent=${planner.session_id}(?:&item=[^&]+)?$`, "u")
    );
    await expect(page.locator("[data-inbox-row]")).toHaveCount(2);
    await expect(list.getByText("First", { exact: true })).toBeVisible();
    await expect(list.getByText("Second", { exact: true })).toBeVisible();
    await expect(page.getByRole("group", { name: "Inbox section" })).toHaveCount(0);
    await page.goBack();
    await expect(plannerCard.getByRole("link", { name: "Asks waiting on you 1" })).toBeVisible();

    await waitingOnAgent.click();
    await expect(page).toHaveURL(
      new RegExp(`\\?agent=${planner.session_id}&${selected}assignee=everyone$`, "u")
    );
    const inbox = page.locator("main");
    const chip = await agentFilterRow(page, "Planner");
    await expect(chip).toHaveText("AgentPlanner×");
    await expect(inbox.locator('[data-inbox-section="agent"]')).toHaveCount(2);
    await expect(list.getByText("Second", { exact: true })).toBeVisible();
    await expect(list.getByText("Fourth", { exact: true })).toBeVisible();
    await expect(list.getByText("First", { exact: true })).toBeVisible();
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`inbox-agent-filter-${width}.png`),
    });
    await chip.click();
    await expect(page).toHaveURL(new RegExp(`/\\?${selected}assignee=everyone$`, "u"));
    await expect(chip).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a message to an agent no store knows any more is queued for it, and its card says so", async ({
  browser,
}) => {
  await setLiveSessions([{ ...planner, capabilities: ["aside", "btw", "steer"] }]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    const card = agentRow(page, planner.session_id);
    await card.getByRole("button", { exact: true, name: "Planner" }).click();
    await page.mouse.move(0, 0);
    const composer = card.getByRole("textbox", { name: "Comment" });
    await expect(composer).toBeVisible();
    await setSessionRecord(planner.session_id, "absent");

    const body = "Pick up the release notes when you are back.";
    const sent = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().endsWith(`/api/v1/agents/${planner.session_id}/messages`)
    );
    await composer.fill(body);
    await composer.press("Control+Enter");
    const response = await sent;
    expect(response.status()).toBe(201);
    expect(keyedWrite(response.request())).toEqual({
      input: { body, delivery: "steer" },
      key: expect.any(String),
    });
    const message = (await response.json()) as {
      deliveries: { delivery: string; state: string }[];
      id: string;
    };
    expect(message.deliveries).toEqual([
      expect.objectContaining({ delivery: "steer", state: "pending" }),
    ]);

    const conversation = card.getByRole("list", { name: "Conversation with Planner" });
    await expect(conversation).toContainText(body);
    await expect(conversation.getByText(QUEUED("Planner"), { exact: true })).toBeVisible();
    await expect(conversation).not.toContainText("Failed");
    await expect
      .poll(
        async () =>
          (await listAgentMessages(planner.session_id)).find(
            (stored) => stored.message.id === message.id
          )?.message.deliveries
      )
      .toEqual([expect.objectContaining({ delivery: "steer", state: "queued" })]);
    expect(
      (await getSentMessages()).filter((send) => send.target_session === planner.session_id)
    ).toEqual([]);

    const queued = await queuedEnvelopesOf(message.id);
    expect(queued).toEqual([
      expect.objectContaining({
        dedupe_key: `agent.${planner.session_id}.${message.id}:steer`,
        source: "dispatch",
        subject: `notifications.agent.${planner.session_id}`,
      }),
    ]);
    expect(JSON.parse(queued[0]?.payload ?? "null")).toMatchObject({
      delivery: { mode: "steer" },
      event: { payload: { id: message.id }, type: "message.created" },
    });
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("Agents shows the newest exchange, folds the older ones, and lets the viewer clear the conversation", async ({
  browser,
}, testInfo) => {
  await setLiveSessions([planner]);
  const plannerActor = { id: planner.session_id, kind: "session" as const };
  const first = await createAgentMessage(planner.session_id, {
    body: "First question",
    delivery: "btw",
  });
  const firstAnswer = (await replyToMessageDelivery(
    first.id,
    { attempt: 1, body: "First answer" },
    plannerActor
  )) as Message;
  await createAgentMessage(planner.session_id, { body: "Second question", delivery: "btw" });
  await putAgentState(planner.session_id, { read_through: firstAnswer.created_at });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    const width = "1280";
    const plannerCard = agentRow(page, planner.session_id);
    const conversation = plannerCard.getByRole("list", { name: "Conversation with Planner" });
    const expand = async () => {
      await plannerCard.getByRole("button", { exact: true, name: "Planner" }).click();
    };
    await expand();

    await expect(conversation).toContainText("Second question");
    await expect(conversation).not.toContainText("First question");
    const older = plannerCard.getByRole("button", { name: "Show 1 older" });
    await expect(older).toHaveAttribute("aria-expanded", "false");
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`agents-fold-${width}.png`),
    });
    await older.click();
    await expect(older).toHaveAttribute("aria-expanded", "true");
    await expect(conversation).toContainText("First question");
    await expect(conversation).toContainText("First answer");
    await older.click();
    await expect(conversation).not.toContainText("First question");

    const clearButton = plannerCard.getByRole("button", { name: "Clear conversation" });
    const saved = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        response.url().endsWith(`/api/v1/me/agents/${planner.session_id}/state`) &&
        response.ok()
    );
    await clearButton.click();
    const state = (await (await saved).json()) as { cleared_before: string };
    expect(Date.parse(state.cleared_before)).toBeLessThanOrEqual(Date.now());
    await expect(conversation).toHaveCount(0);
    await expect(clearButton).toHaveCount(0);
    await expect(plannerCard.getByText(/^Cleared/)).toContainText("just now");
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`agents-cleared-${width}.png`),
    });

    const showAnyway = plannerCard.getByRole("button", { name: "Show anyway" });
    await showAnyway.click();
    await expect(conversation).toContainText("Second question");
    await expect(plannerCard.getByRole("button", { name: "Show 1 older" })).toBeVisible();
    await plannerCard.getByRole("button", { name: "Hide again" }).click();
    await expect(conversation).toHaveCount(0);

    const composer = plannerCard.getByRole("textbox", { name: "Comment" });
    await composer.fill("Third question");
    await composer.press("Control+Enter");
    await expect(conversation).toContainText("Third question");
    await expect(conversation).not.toContainText("Second question");
    await expect(plannerCard.getByRole("button", { name: /older$/ })).toHaveCount(0);
    await expect(showAnyway).toBeVisible();
    await expect(clearButton).toBeVisible();

    await page.reload();
    await expand();
    await expect(conversation).toContainText("Third question");
    await expect(conversation).not.toContainText("Second question");
    await expect(showAnyway).toBeVisible();
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`agents-after-clear-${width}.png`),
    });
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a session's untargeted reply lands in the open conversation", async ({ browser }) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Untargeted reply" });
  await createComment(
    issue.key,
    { body: "Looking at it." },
    { actor: { id: planner.session_id, kind: "session" }, as: "agent" }
  );
  const root = await createMessage(issue.key, {
    body: "Can this ship?",
    delivery: "btw",
    target: `session:${planner.session_id}`,
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    const plannerCard = agentRow(page, planner.session_id);
    await plannerCard.getByRole("button", { exact: true, name: "Planner" }).click();
    const conversation = plannerCard.getByRole("list", { name: "Conversation with Planner" });
    await expect(conversation).toContainText("Can this ship?");

    await createMessage(
      issue.key,
      { body: "Once the build is green.", in_reply_to: root.id },
      { actor: { id: planner.session_id, kind: "session" }, as: "agent" }
    );
    await expect(conversation).toContainText("Once the build is green.");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a seed, one page load and the live delivery the row observes; the disconnect hook
// If this test fails because it is brittle, delete it.
test("a reconnect picks up a Clear made from another device", async ({ browser }) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Cleared elsewhere" });
  await createComment(
    issue.key,
    { body: "Looking at it." },
    { actor: { id: planner.session_id, kind: "session" }, as: "agent" }
  );
  await createMessage(issue.key, {
    body: "Can this ship?",
    delivery: "btw",
    target: `session:${planner.session_id}`,
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    const plannerCard = agentRow(page, planner.session_id);
    await plannerCard.getByRole("button", { exact: true, name: "Planner" }).click();
    const conversation = plannerCard.getByRole("list", { name: "Conversation with Planner" });
    await expect(conversation).toContainText("Can this ship?");

    await putAgentState(planner.session_id, { cleared_before: new Date().toISOString() });
    await disconnectLiveSockets();
    await expect(plannerCard.getByRole("button", { name: "Show anyway" })).toBeVisible();
    await expect(conversation).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("opening a row marks read the newer of two replies written in one millisecond", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  const plannerActor = { id: planner.session_id, kind: "session" as const };
  const askA = await createAgentMessage(planner.session_id, {
    body: "Question A",
    delivery: "aside",
  });
  const followUp = await createAgentMessage(planner.session_id, {
    body: "Follow-up on A",
    delivery: "aside",
    in_reply_to: askA.id,
  });
  const answerA = (await replyToMessageDelivery(
    askA.id,
    { attempt: 1, body: "Answer A" },
    plannerActor
  )) as Message;
  const askB = await createAgentMessage(planner.session_id, {
    body: "Question B",
    delivery: "aside",
  });
  const answerB = (await replyToMessageDelivery(
    askB.id,
    { attempt: 1, body: "Answer B" },
    plannerActor
  )) as Message;
  const second = Math.floor((Date.now() - 120_000) / 1000) * 1000;
  const at = (offsetSeconds: number, fraction = "") =>
    `${new Date(second + offsetSeconds * 1000).toISOString().slice(0, 19)}${fraction}Z`;
  const replyA = at(0, ".123456");
  const replyB = at(0, ".1235");
  await setCreatedAt("messages", askA.id, at(-60));
  await setCreatedAt("messages", askB.id, at(-30));
  await setCreatedAt("messages", answerA.id, replyA);
  await setCreatedAt("messages", answerB.id, replyB);
  await setCreatedAt("messages", followUp.id, at(30));
  expect(
    (await listAgentMessages(planner.session_id)).map((read) => [
      read.message.body,
      (read.replies ?? [])
        .filter((reply) => reply.author.id === planner.session_id)
        .map((reply) => reply.created_at),
      read.unread,
    ])
  ).toEqual([
    ["Question A", [replyA], true],
    ["Question B", [replyB], true],
  ]);
  expect((await getAgentStates())[planner.session_id]?.unread_replies).toBe(2);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    await expect(page.getByText("New replies 2").first()).toBeVisible();
    const plannerCard = page
      .locator("article")
      .filter({ has: page.getByRole("heading", { level: 2, name: "Planner" }) });
    const marked = page.waitForRequest(
      (request) =>
        request.method() === "PUT" &&
        request.url().endsWith(`/api/v1/me/agents/${planner.session_id}/state`)
    );
    await plannerCard.getByRole("button", { name: "New replies 2 from Planner" }).click();
    expect((await marked).postDataJSON()).toEqual({ read_through: replyB });
    await expect(
      plannerCard.getByRole("list", { name: "Conversation with Planner" })
    ).toContainText("Answer B");
    await expect(page.getByText(/^New repl/)).toHaveCount(0);
    await expect
      .poll(async () => (await getAgentStates())[planner.session_id]?.unread_replies)
      .toBe(0);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("on a phone the top bar keeps Peek, the Inbox count, which holds the new replies, and Menu on one line @phone @phone-only", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  const plannerActor = { id: planner.session_id, kind: "session" as const };
  for (const body of ["Question A", "Question B"]) {
    const ask = await createAgentMessage(planner.session_id, { body, delivery: "aside" });
    await replyToMessageDelivery(ask.id, { attempt: 1, body: `Answer to ${body}` }, plannerActor);
  }
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/settings");
    const bar = page.locator("header").first();
    const inbox = compactInboxLink(page);
    await expect(inbox).toHaveText("Inbox 2");
    await expect(bar.getByText(/^New repl/)).toHaveCount(0);
    const counts = [
      bar.getByRole("button", { name: "Peek at the inbox without leaving this page" }),
      inbox,
      bar.getByRole("button", { name: "Open navigation" }),
    ];
    const middles: number[] = [];
    for (const count of counts) {
      const box = await count.boundingBox();
      if (box === null) throw new Error("a control of the top bar has no box");
      middles.push(Math.round(box.y + box.height / 2));
    }
    expect(new Set(middles).size, `the controls' middles: ${middles.join(", ")}`).toBe(1);
    await assertPageFits(page);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a role with no break in it ends in an ellipsis inside its pill and stays inside its row at 360 px", async ({
  browser,
}) => {
  const role = `legion-${"infrastructure".repeat(6)}`;
  await setLiveSessions([{ ...planner, roles: [role] }]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ width: 360, height: 800 });
    await page.goto("/agents");
    const row = page.locator(`[data-agent-row="${planner.session_id}"]`);
    const words = row.getByText(role, { exact: true });
    await expect(words).toBeVisible();
    const read = await words.evaluate((element) => {
      const box = element.getBoundingClientRect();
      const card = element.closest("[data-agent-row]")?.getBoundingClientRect();
      return {
        cut: element.scrollWidth > element.clientWidth,
        inside: card !== undefined && box.right <= card.right + 0.5,
        sideways: document.documentElement.scrollWidth > document.documentElement.clientWidth,
      };
    });
    expect(read).toEqual({ cut: true, inside: true, sideways: false });
    await expect(words).toHaveAttribute("title", role);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("the header checkbox selects and clears only the rows the filters match, by pointer and by Space", async ({
  browser,
}) => {
  const session = (id: string, title: string, role: string): FakeSession => ({
    capabilities: ["aside", "btw"],
    dir: `/workspaces/${id}`,
    machine_id: "build-host",
    roles: [role],
    session_id: `${id}-session`,
    title,
  });
  await setLiveSessions([
    session("planner-a", "Planner A", "planner"),
    session("planner-b", "Planner B", "planner"),
    session("reviewer", "Reviewer", "reviewer"),
    session("tester", "Tester", "tester"),
  ]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    const header = agents.getByRole("checkbox", { name: "Select all matching agents" });
    const row = (title: string) =>
      agents.getByRole("checkbox", { name: `Select ${title} for broadcast` });
    const composer = page.getByRole("region", { name: "Broadcast" });
    const chips = composer.getByRole("list", { name: "Selected agents" }).getByRole("button");
    const count = (text: string) => expect(header).toHaveAccessibleDescription(text);

    await count("4 matching");
    await expect(agents.getByRole("button", { name: /^Select all/ })).toHaveCount(0);
    await header.click();
    await count("4 of 4 matching selected");
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName("Idle (4, 4 selected)");
    await agents.getByRole("button", { name: "Clear selection" }).click();
    await count("4 matching");

    await row("Reviewer").check();
    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName("Idle (4, 1 selected)");
    await pickAgentFilter(page, "role", "planner");
    await expect(row("Reviewer")).toBeHidden();
    await count("2 matching · 1 selected outside the filter");
    await expect(header).not.toBeChecked();

    await header.click();
    await expect(composer.getByRole("button", { name: "Send to 3" })).toBeVisible();
    await expect(row("Planner A")).toBeChecked();
    await expect(row("Planner B")).toBeChecked();
    await expect(header).toBeChecked();
    await count("2 of 2 matching selected · 1 more selected outside the filter");
    await expect(chips).toHaveText(["Reviewer", "Planner A", "Planner B"]);

    await row("Planner B").uncheck();
    await page.mouse.move(0, 0);
    await expect(header).toBeChecked({ indeterminate: true });
    await count("1 of 2 matching selected · 1 more selected outside the filter");

    await header.focus();
    await page.keyboard.press("Space");
    await expect(header).toBeChecked();
    await expect(row("Planner B")).toBeChecked();
    await count("2 of 2 matching selected · 1 more selected outside the filter");

    await page.keyboard.press("Space");
    await expect(header).not.toBeChecked();
    await expect(row("Planner A")).not.toBeChecked();
    await expect(row("Planner B")).not.toBeChecked();
    await count("2 matching · 1 selected outside the filter");
    await expect(chips).toHaveText(["Reviewer"]);

    await agents.getByRole("button", { name: "Clear selection" }).click();
    await expect(composer).toHaveCount(0);

    await pickAgentFilter(page, "role", "planner");
    await row("Reviewer").check();
    await pickAgentFilter(page, "role", "planner");
    await header.click();
    await expect(chips).toHaveText(["Reviewer", "Planner A", "Planner B"]);
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill("Report status.");
    await composer.getByRole("button", { name: "Send to 3" }).click();
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
    const view = page.getByRole("region", { name: "Broadcast" });
    await expect(view.getByRole("heading", { name: "Broadcast to 3 agents" })).toBeVisible();
    for (const title of ["Reviewer", "Planner A", "Planner B"]) {
      await expect(view.getByRole("article", { name: title })).toBeVisible();
    }
    await expect(view.getByRole("article", { name: "Tester" })).toHaveCount(0);
    await expect
      .poll(async () => (await getSentMessages()).map((entry) => entry.target_session).sort())
      .toEqual(["planner-a-session", "planner-b-session", "reviewer-session"]);
  } finally {
    await alice.close();
  }
});

for (const width of [360, 767, 1280]) {
  // SLOW(>=2s): two sessions seeded, one page load, then six taps beside three boxes and two on names.
  test(`by touch at ${width} px a tap beside an agent's box ticks it, and the names and the next row keep their own taps`, async ({
    browser,
  }) => {
    const session = (title: string): FakeSession => ({
      capabilities: ["aside", "btw"],
      dir: `/workspaces/${title}`,
      machine_id: "build-host",
      roles: ["planner"],
      session_id: `${title.toLowerCase()}-session`,
      title,
    });
    const long = "Bea keeps the notes of every long release";
    await setLiveSessions([session("Ada"), { ...session("Bea"), title: long }]);
    const alice = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width },
    });
    try {
      const page = await alice.newPage();
      await page.goto("/agents");
      const agents = page.getByRole("region", { name: "Agents" });
      const every = agents.getByRole("checkbox", { name: "Select all matching agents" });
      const ada = agents.getByRole("checkbox", { name: "Select Ada for broadcast" });
      const bea = agents.getByRole("checkbox", { name: `Select ${long} for broadcast` });
      const tapBeside = (box: Locator, side: -1 | 1) =>
        box.tap({ position: { x: 7 + side * 16, y: 7 + side * 16 } });
      await expect(ada).toBeVisible();
      for (const box of [ada, bea, every]) {
        expect(await box.boundingBox()).toMatchObject({ height: 16, width: 16 });
        await tapBeside(box, -1);
        await expect(box).toBeChecked();
        for (const other of [ada, bea]) {
          if (box !== every && other !== box) await expect(other).not.toBeChecked();
        }
        await tapBeside(box, 1);
        await expect(box).not.toBeChecked();
        expect.soft(await pressFaults(box, "main :is(a, button, input)")).toEqual([]);
      }

      for (const [id, box] of [
        ["bea-session", bea],
        ["ada-session", ada],
      ] as const) {
        const name = agentRow(page, id).locator("[data-agent-toggle]");
        await expect(name).toHaveAttribute("aria-expanded", "false");
        await name.tap({ position: { x: 8, y: 4 } });
        await expect(name).toHaveAttribute("aria-expanded", "true");
        await expect(box).not.toBeChecked();
      }

      await setDefaultFont(page, 32);
      for (const box of [ada, bea, every]) {
        expect.soft(await pressFaults(box, "main :is(a, button, input)"), "font 32 px").toEqual([]);
      }
      expect(await ada.locator("..").boundingBox(), "the line of a box").toMatchObject({
        height: 44,
      });
    } finally {
      await alice.close();
    }
  });
}

besideTouchTest(
  "with a mouse beside a touch screen each box of the Agents page keeps its whole 44 px square clear of the search field and the rows",
  async ({ besideTouch }) => {
    await setLiveSessions([
      {
        capabilities: ["aside", "btw"],
        dir: "/workspaces/Ada",
        machine_id: "build-host",
        roles: ["planner"],
        session_id: "ada-session",
        title: "Ada",
      },
    ]);
    const alice = await asUser(besideTouch, "alice", { viewport: { height: 900, width: 1280 } });
    try {
      const page = await alice.newPage();
      await page.goto("/agents");
      const agents = page.getByRole("region", { name: "Agents" });
      await expect(agents.getByText("1 matching")).toBeVisible();
      const search = agents.getByRole("searchbox", { name: "Search agents" });
      expect(
        await search.locator("..").boundingBox(),
        "UNKNOWN: not a mouse beside a touch screen"
      ).toMatchObject({ height: 28 });
      for (const name of ["Select all matching agents", "Select Ada for broadcast"]) {
        const box = agents.getByRole("checkbox", { name });
        expect.soft(await pressFaults(box, "main :is(a, button, input)"), name).toEqual([]);
      }
    } finally {
      await alice.close();
    }
  }
);

// If this test fails because it is brittle, delete it.
test("select-all ticks the rows in the order the page shows them, not the order the registry lists them", async ({
  browser,
}) => {
  const session = (id: string, title: string): FakeSession => ({
    capabilities: ["aside", "btw"],
    dir: `/workspaces/${id}`,
    machine_id: "build-host",
    roles: ["planner"],
    session_id: `${id}-session`,
    title,
  });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ordering" });
  for (const id of ["zeta", "mid", "alpha"]) {
    await createComment(
      issue.key,
      { body: `${id} reporting.` },
      { actor: { id: `${id}-session`, kind: "session" }, as: "agent" }
    );
  }
  await setLiveSessions([
    session("zeta", "Zeta"),
    session("mid", "Mid"),
    session("alpha", "Alpha"),
  ]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    await expect(shownAgentRows(page).locator("h2")).toHaveText(["Alpha", "Mid", "Zeta"]);

    await agents.getByRole("button", { name: "Pin Zeta" }).click();
    await expect(shownAgentRows(page).locator("h2")).toHaveText(["Zeta", "Alpha", "Mid"]);

    await agents.getByRole("checkbox", { name: "Select all matching agents" }).check();
    const chips = page
      .getByRole("region", { name: "Broadcast" })
      .getByRole("list", { name: "Selected agents" })
      .getByRole("button");
    await expect(chips).toHaveText(["Zeta", "Alpha", "Mid"]);

    await expect(
      page.getByRole("region", { name: "Broadcast" }).getByRole("button", { name: "Send to 3" })
    ).toBeVisible();
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("the header checkbox stays under the pointer on a phone when its click opens the composer", async ({
  browser,
}) => {
  await setLiveSessions(
    ["a", "b", "c"].map((id) => ({
      capabilities: ["aside", "btw"],
      dir: `/workspaces/${id}`,
      machine_id: "build-host",
      roles: ["planner"],
      session_id: `${id}-session`,
      title: `Planner ${id.toUpperCase()}`,
    }))
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 664, width: 390 });
    await page.goto("/agents");
    const header = page
      .getByRole("region", { name: "Agents" })
      .getByRole("checkbox", { name: "Select all matching agents" });
    const composer = page.getByRole("region", { name: "Broadcast" });
    await expect(header).toBeVisible();
    const before = await header.boundingBox();
    expect(before).not.toBeNull();

    for (const opened of [true, false, true]) {
      await header.click();
      await expect(composer).toHaveCount(opened ? 1 : 0);
      expect(await header.boundingBox()).toEqual(before);
    }
    await expect(header).toBeInViewport();
  } finally {
    await alice.close();
  }
});

function planners(count: number, capable: number): FakeSession[] {
  return Array.from({ length: count }, (_, index) => {
    const number = String(index + 1).padStart(String(count).length, "0");
    return {
      capabilities: index < capable ? ["aside", "btw"] : ["aside"],
      dir: `/workspaces/planner-${number}`,
      machine_id: "build-host",
      roles: ["planner"],
      session_id: `planner-${number}-session`,
      title: `Planner ${number}`,
    };
  });
}

async function fillUntilStable(textarea: Locator): Promise<void> {
  const height = async (lines: number) => {
    await textarea.fill(Array.from({ length: lines }, (_, line) => `Line ${line + 1}`).join("\n"));
    const box = await textarea.boundingBox();
    if (box === null) throw new Error("the message box is not on screen to measure");
    return box.height;
  };
  const capped = await height(40);
  if ((await height(41)) !== capped) throw new Error("the message box never stopped growing");
}

function wholeAbove(box: { y: number; height: number } | null, composerTop: number): boolean {
  return box !== null && box.y >= 0 && box.y + box.height <= composerTop;
}

async function wholeCardsAbove(agents: Locator, composer: Locator): Promise<number> {
  const composerTop = (await composer.boundingBox())?.y ?? 0;
  const boxes = await shownAgentRows(agents.page()).evaluateAll((cards) =>
    cards.map((card) => {
      if (card.getClientRects().length === 0) return null;
      const { height, y } = card.getBoundingClientRect();
      return { height, y };
    })
  );
  return boxes.filter((box) => wholeAbove(box, composerTop)).length;
}

// SLOW(>=2s): 40 recipient chips rendered for real and the composer measured empty and filled
// If this test fails because it is brittle, delete it.
test("on a phone the open composer keeps its height budget at forty recipients, empty or filled, keeps its message box steady, and keeps every chip reachable", async ({
  browser,
}) => {
  await setLiveSessions(planners(40, 40));

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const viewport = { height: 664, width: 390 };
    await page.setViewportSize(viewport);
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    const composer = page.getByRole("region", { name: "Broadcast" });
    const message = composer.getByRole("textbox", { name: "Broadcast message" });
    const row = (index: number) =>
      agents.getByRole("checkbox", {
        name: `Select Planner ${String(index + 1).padStart(2, "0")} for broadcast`,
      });
    const composerHeight = async () => (await composer.boundingBox())?.height ?? Infinity;
    const composerTop = async () => (await composer.boundingBox())?.y ?? 0;
    const checkboxAbove = async (index: number) =>
      wholeAbove(await row(index).boundingBox(), await composerTop());
    const scrollFirstCardToTop = () =>
      row(0).evaluate((element) => element.closest("article")?.scrollIntoView({ block: "start" }));

    await expect(agentGroupToggle(page, "idle")).toHaveAccessibleName("Idle (40)");
    await row(0).check();
    await row(1).check();
    await expect(
      composer.getByRole("heading", { name: "Broadcast to 2 of 2 selected" })
    ).toBeVisible();
    const heightAtTwo = await composerHeight();
    expect(heightAtTwo).toBeLessThanOrEqual(viewport.height * 0.4);

    await agents.getByRole("checkbox", { name: "Select all matching agents" }).click();
    await expect(
      composer.getByRole("heading", { name: "Broadcast to 40 of 40 selected" })
    ).toBeVisible();
    expect(await composerHeight()).toBe(heightAtTwo);

    const emptyMessage = (await message.boundingBox())?.height;
    await message.fill("S");
    expect((await message.boundingBox())?.height).toBe(emptyMessage);
    await message.fill("");

    await page.evaluate(() => window.scrollTo(0, 0));
    for (const control of [
      agents.getByRole("checkbox", { name: "Select all matching agents" }),
      agents.getByRole("button", { name: "Clear selection" }),
    ]) {
      const box = await control.boundingBox();
      expect((box?.y ?? Infinity) + (box?.height ?? 0)).toBeLessThanOrEqual(await composerTop());
    }

    const drawn = shownAgentRows(page);
    await expect.poll(() => drawn.count()).toBeGreaterThan(2);
    expect(await drawn.count()).toBeLessThanOrEqual(40);

    await scrollFirstCardToTop();
    expect(await wholeCardsAbove(agents, composer)).toBeGreaterThanOrEqual(2);
    expect(await checkboxAbove(2)).toBe(true);

    await fillUntilStable(message);
    expect(await composerHeight()).toBeLessThanOrEqual(viewport.height * 0.45);
    expect(await wholeCardsAbove(agents, composer)).toBeGreaterThanOrEqual(1);
    expect(await checkboxAbove(2)).toBe(true);

    await scrollFirstCardToTop();
    expect(await wholeCardsAbove(agents, composer)).toBeGreaterThanOrEqual(2);

    const chips = composer.getByRole("list", { name: "Selected agents" });
    const sideways = () => chips.evaluate((element) => element.scrollWidth > element.clientWidth);
    expect(await sideways()).toBe(false);
    const more = chips.getByRole("button", { name: "+39, show all 40 agents" });
    const middleOf = async (control: Locator) => {
      const box = await control.boundingBox();
      return box === null ? Number.NaN : box.y + box.height / 2;
    };
    const first = chips.getByRole("button", { name: /^Planner 01/ });
    expect(Math.abs((await middleOf(more)) - (await middleOf(first)))).toBeLessThan(1);
    await more.click();
    const last = chips.getByRole("button", { name: /^Planner 40/ });
    await last.scrollIntoViewIfNeeded();
    await expect(last).toBeInViewport();
    expect(await sideways()).toBe(false);
    const [lastBox, lineBox] = [await last.boundingBox(), await chips.boundingBox()];
    expect((lastBox?.x ?? Infinity) + (lastBox?.width ?? 0)).toBeLessThanOrEqual(
      (lineBox?.x ?? 0) + (lineBox?.width ?? 0) + 0.5
    );
  } finally {
    await alice.close();
  }
});

for (const hasTouch of [false, true]) {
  test(`on a phone the conversation link of a long first recipient stands clear of +39 ${hasTouch ? "by touch" : "with a mouse"}`, async ({
    browser,
  }) => {
    const [first, ...others] = planners(40, 40);
    if (first === undefined) throw new Error("no sessions to list");
    const title = "Planner 01 of the nightly release pipeline on the shared build cluster";
    await setLiveSessions([{ ...first, title }, ...others]);
    const alice = await asUser(browser, "alice", {
      hasTouch,
      viewport: { height: 664, width: 390 },
    });
    try {
      const page = await alice.newPage();
      await page.goto("/agents");
      await page.getByRole("checkbox", { name: "Select all matching agents" }).click();
      const chosen = page
        .getByRole("region", { name: "Broadcast" })
        .getByRole("list", { name: "Selected agents" });
      const more = chosen.getByRole("button", { name: "+39, show all 40 agents" });
      const link = chosen.getByRole("link", { name: `Open live conversation with ${title}` });
      const chip = chosen.getByRole("button", { exact: true, name: title });
      const [chipBox, linkBox, moreBox] = await Promise.all([
        chip.boundingBox(),
        link.boundingBox(),
        more.boundingBox(),
      ]);
      if (chipBox === null || linkBox === null || moreBox === null) {
        throw new Error("the recipient, its link or +39 is not drawn");
      }
      expect.soft(chipBox.width, "the recipient's chip").toBeLessThanOrEqual(160);
      expect.soft(chipBox.x + chipBox.width).toBeLessThanOrEqual(linkBox.x);
      expect.soft(linkBox.x + linkBox.width).toBeLessThanOrEqual(moreBox.x);
      const pressed = await link.evaluate((anchor) => {
        const { height, left, top, width } = anchor.getBoundingClientRect();
        const hits = [1, width / 2, width - 1].map((x) =>
          document.elementFromPoint(left + x, top + height / 2)
        );
        return hits.map((hit) => anchor.contains(hit));
      });
      expect(pressed, "presses on the link's left end, middle and right end").toEqual([
        true,
        true,
        true,
      ]);
    } finally {
      await alice.close();
    }
  });
}

const NOTICE = /^(At most \d+ recipients|Excluded:)/;
const NOTICE_SIZES = [
  { height: 664, width: 390 },
  { height: 390, width: 844 },
  { height: 375, width: 667 },
];

async function expectNoticeWithinBudget(
  page: Page,
  composer: Locator,
  check: (at: string) => Promise<void>
): Promise<void> {
  const message = composer.getByRole("textbox", { name: "Broadcast message" });
  for (const size of NOTICE_SIZES) {
    const at = `${size.width}x${size.height}`;
    await page.setViewportSize(size);
    await fillUntilStable(message);
    expect
      .soft((await composer.boundingBox())?.height ?? Infinity, at)
      .toBeLessThanOrEqual(size.height * 0.45);
    const shape = await composer.evaluate(
      (section, notice) => ({
        display: getComputedStyle(section).display,
        notices: [...section.querySelectorAll("p")].filter((line) =>
          notice.test(line.textContent ?? "")
        ).length,
        rows: getComputedStyle(section).gridTemplateRows.split(" ").filter(Boolean).length,
      }),
      NOTICE
    );
    expect.soft(shape.notices, at).toBe(1);
    expect.soft(shape.display, at).toBe("grid");
    expect.soft(shape.rows, at).toBeLessThanOrEqual(size.height <= 500 ? 3 : 4);
    await check(at);
  }
}

async function openNoticeFixture(page: Page, sessions: FakeSession[]) {
  const agents = page.getByRole("region", { name: "Agents" });
  const composer = page.getByRole("region", { name: "Broadcast" });
  await setLiveSessions(sessions);
  await page.setViewportSize({ height: 664, width: 390 });
  await page.goto("/agents");
  await agents.getByRole("checkbox", { name: "Select all matching agents" }).click();
  await expect(composer).toBeVisible();
  await pickFromList(listTrigger(composer, "Delivery mode"), "BTW");
  return {
    agents,
    composer,
    excludedChip: (title: string) =>
      composer.getByRole("button", { name: new RegExp(`^${title} · does not advertise BTW`) }),
    excludedLine: composer.getByText(/^Excluded:/),
    limit: composer.getByText(/^At most 100 recipients per broadcast/),
    notice: composer.getByText(NOTICE),
  };
}

// If this test fails because it is brittle, delete it.
test("with half the recipients unable to take the mode, the compact composer keeps its budget, and the last exclusion and its reason can be read on a phone, in the notice and on its own chip", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await alice.newPage();
    const fixture = await openNoticeFixture(page, planners(40, 20));
    await expect(
      fixture.composer.getByRole("heading", { name: "Broadcast to 20 of 40 selected" })
    ).toBeVisible();
    await expectNoticeWithinBudget(page, fixture.composer, async (at) => {
      for (let index = 21; index <= 40; index += 1) {
        await expect
          .soft(fixture.excludedLine, at)
          .toContainText(`Planner ${index} (does not advertise BTW)`);
      }
      const last = await fixture.excludedLine.evaluate((element) => {
        const style = getComputedStyle(element);
        const link = [...element.querySelectorAll("[data-agent-name] a")].find(
          (node) => node.textContent === "Planner 40"
        );
        if (link === undefined) {
          return { boxes: "no link", clamped: true, scrollable: false, visible: false };
        }
        const words = document.createRange();
        words.selectNodeContents(link);
        element.scrollTop +=
          words.getBoundingClientRect().top - element.getBoundingClientRect().top;
        const [name, line] = [words.getBoundingClientRect(), element.getBoundingClientRect()];
        return {
          boxes: `the name at ${name.top}-${name.bottom} in the notice at ${line.top}-${line.bottom}`,
          clamped: style.webkitLineClamp !== "none" || style.textOverflow === "ellipsis",
          scrollable: style.overflowY === "auto" || style.overflowY === "visible",
          visible:
            name.top >= line.top - 0.5 &&
            name.bottom <= line.bottom + 0.5 &&
            element.scrollWidth <= element.clientWidth + 1,
        };
      });
      const { boxes, ...read } = last;
      expect.soft(read, `${at}: ${boxes}`).toEqual({
        clamped: false,
        scrollable: true,
        visible: true,
      });
    });
    await page.setViewportSize({ height: 664, width: 390 });
    await fixture.composer.getByRole("button", { name: "+39, show all 40 agents" }).click();
    for (let index = 21; index <= 40; index += 1) {
      await expect(fixture.excludedChip(`Planner ${index}`)).toHaveCount(1);
    }
    const lastChip = fixture.excludedChip("Planner 40");
    await lastChip.scrollIntoViewIfNeeded();
    await expect(lastChip).toBeInViewport({ ratio: 1 });
    const drawn = await lastChip.evaluate((chip) => {
      const parts = [chip, ...chip.querySelectorAll("*")] as HTMLElement[];
      return {
        cut: parts.some(
          (part) =>
            part.scrollWidth > part.clientWidth + 1 ||
            getComputedStyle(part).textOverflow === "ellipsis"
        ),
        text: (chip as HTMLElement).innerText.replace(/\s+/g, " ").trim(),
      };
    });
    expect(drawn).toEqual({ cut: false, text: "Planner 40 · does not advertise BTW" });
  } finally {
    await alice.close();
  }
});

test.describe("the composer's notices share one slot, highest first, within budget on compact screens", () => {
  // If this test fails because it is brittle, delete it.
  test("the limit alone: 120 recipients", async ({ browser }) => {
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const fixture = await openNoticeFixture(page, planners(120, 120));
      await expectNoticeWithinBudget(page, fixture.composer, async (at) => {
        await expect.soft(fixture.limit, at).toHaveCount(1);
        await expect.soft(fixture.notice, at).toHaveCount(1);
      });
    } finally {
      await alice.close();
    }
  });

  // If this test fails because it is brittle, delete it.
  test("the limit over exclusions: 120 selected, 110 recipients, each excluded chip still names its reason", async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const fixture = await openNoticeFixture(page, planners(120, 110));
      await expectNoticeWithinBudget(page, fixture.composer, async (at) => {
        await expect.soft(fixture.limit, at).toHaveCount(1);
        await expect.soft(fixture.excludedLine, at).toHaveCount(0);
      });
      await fixture.composer.getByRole("button", { name: "+119, show all 120 agents" }).click();
      await expect(fixture.excludedChip("Planner 111")).toHaveCount(1);
    } finally {
      await alice.close();
    }
  });

  // SLOW(>=2s): 111 recipient chips rendered for real at each of three compact sizes, twice over
  // If this test fails because it is brittle, delete it.
  test("the boundary with exclusions: 101 recipients show the limit, exactly 100 the Excluded line", async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const fixture = await openNoticeFixture(page, planners(111, 101));
      await expectNoticeWithinBudget(page, fixture.composer, async (at) => {
        await expect.soft(fixture.limit, at).toHaveCount(1);
        await expect.soft(fixture.excludedLine, at).toHaveCount(0);
      });
      await page.setViewportSize({ height: 664, width: 390 });
      await fixture.composer.getByRole("button", { name: "+110, show all 111 agents" }).click();
      await fixture.composer.getByTitle("Remove Planner 101 from this broadcast").click();
      await expect(
        fixture.composer.getByRole("heading", { name: "Broadcast to 100 of 110 selected" })
      ).toBeVisible();
      await fixture.composer.getByRole("button", { name: "Show fewer agents" }).click();
      await expectNoticeWithinBudget(page, fixture.composer, async (at) => {
        await expect.soft(fixture.limit, at).toHaveCount(0);
        await expect.soft(fixture.excludedLine, at).toHaveCount(1);
      });
    } finally {
      await alice.close();
    }
  });
});

// If this test fails because it is brittle, delete it.
test("a typed broadcast survives clearing the selection and picking again, and a refused send gives it back", async ({
  browser,
}) => {
  const pair = planners(40, 40).slice(0, 2);
  await setLiveSessions(pair);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    const header = agents.getByRole("checkbox", { name: "Select all matching agents" });
    const composer = page.getByRole("region", { name: "Broadcast" });
    const message = composer.getByRole("textbox", { name: "Broadcast message" });
    const mode = listTrigger(composer, "Delivery mode");
    const sends = page.getByRole("region", { name: "Sends" });

    await header.click();
    await message.fill("Keep this draft.");
    await pickFromList(mode, "Aside");
    await header.click();
    await expect(composer).toHaveCount(0);
    await header.click();
    await expect(message).toHaveValue("Keep this draft.");
    await expect(mode).toHaveAccessibleName("Delivery mode Aside");

    const refusal = await refuseBroadcasts(page);
    await composer.getByRole("button", { name: "Send to 2" }).click();
    await expect(composer).toHaveCount(0);
    const failed = sends.getByRole("listitem").filter({ hasText: "Keep this draft." });
    await expect(failed.getByRole("status")).toHaveText(
      `Could not send to 2 agents: ${BROADCAST_REFUSED}`
    );
    const restore = failed.getByRole("button", { name: "Restore draft" });
    const why =
      "Restore draft would replace the broadcast you have started. Send it, or clear its message and selection, first.";
    await header.click();
    await message.fill("Started since.");
    await expect(restore).toBeDisabled();
    await expect(restore).toHaveAccessibleDescription(why);
    await expect(failed.getByText(why, { exact: true })).toBeVisible();
    await restore.click({ force: true });
    await expect(message).toHaveValue("Started since.");
    await message.fill("");
    await expect(restore).toBeDisabled();
    await restore.click({ force: true });
    await expect(
      composer.getByRole("heading", { name: "Broadcast to 2 of 2 selected" })
    ).toBeVisible();
    await expect(message).toHaveValue("");
    await header.click();
    await expect(composer).toHaveCount(0);
    await expect(restore).toBeEnabled();
    await restore.click();
    await expect(message).toHaveValue("Keep this draft.");
    await expect(mode).toHaveAccessibleName("Delivery mode Aside");
    await expect(
      composer.getByRole("heading", { name: "Broadcast to 2 of 2 selected" })
    ).toBeVisible();
    await expect(sends).toHaveCount(0);

    refusal.allow();
    await composer.getByRole("button", { name: "Send to 2" }).click();
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
    await page.goBack();
    await header.click();
    await expect(message).toHaveValue("");
  } finally {
    await alice.close();
  }
});

test("a second broadcast pressed while the first is on the wire waits its turn, and each send keeps its own row", async ({
  browser,
}) => {
  const pair = planners(40, 40).slice(0, 2);
  await setLiveSessions(pair);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const held = [Promise.withResolvers<void>(), Promise.withResolvers<void>()];
    const posted: KeyedWrite<CreateBroadcastV2Input>[] = [];
    await page.route("**/api/v2/broadcasts", async (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      const send = keyedWrite(route.request(), isBroadcastInput);
      if (posted.some(({ key }) => key === send.key)) {
        return route.fallback();
      }
      const index = posted.push(send) - 1;
      await held[index]?.promise;
      return route.fallback();
    });
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    const header = agents.getByRole("checkbox", { name: "Select all matching agents" });
    const composer = page.getByRole("region", { name: "Broadcast" });
    const message = composer.getByRole("textbox", { name: "Broadcast message" });
    const sends = page.getByRole("region", { name: "Sends" });
    const row = (body: string) => sends.getByRole("listitem").filter({ hasText: body });

    await header.click();
    await message.fill("First.");
    await composer.getByRole("button", { name: "Send to 2" }).evaluate((button: HTMLElement) => {
      button.click();
      button.click();
    });
    await expect(composer).toHaveCount(0);
    await expect(row("First.").getByRole("status")).toHaveText("Sending to 2 agents…");
    await expect(sends.getByRole("listitem")).toHaveCount(1);

    await header.click();
    await expect(message).toHaveValue("");
    await message.fill("Second.");
    await composer.getByRole("button", { name: "Send to 2" }).click();
    await expect(row("Second.").getByRole("status")).toHaveText("Queued: to 2 agents");
    expect(posted).toMatchObject([{ input: { body: "First." } }]);
    const setVisibility = (state: "hidden" | "visible") =>
      page.evaluate((value) => {
        Object.defineProperty(document, "visibilityState", { configurable: true, value });
        document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
      }, state);
    await setVisibility("hidden");
    held[0]?.resolve();
    await expect(row("First.").getByRole("link", { name: "Sent to 2 agents" })).toBeVisible();
    await expect(row("Second.").getByRole("status")).toHaveText("Sending to 2 agents…");
    await expect
      .poll(() => posted)
      .toMatchObject([{ input: { body: "First." } }, { input: { body: "Second." } }]);
    await expect(page).toHaveURL(/\/agents$/);
    await setVisibility("visible");

    held[1]?.resolve();
    await expect(row("Second.").getByRole("link", { name: "Sent to 2 agents" })).toBeVisible();
    await expect(page).toHaveURL(/\/agents$/);
    await row("First.").getByRole("link", { name: "Sent to 2 agents" }).click();
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
    const view = page.getByRole("region", { name: "Broadcast" });
    await expect(view.getByRole("heading", { name: "Broadcast to 2 agents" })).toBeVisible();
    await expect(view.locator("header")).toContainText("First.");
  } finally {
    await alice.close();
  }
});

test("a send the server refuses keeps its row after a later send succeeds, and Retry sends it again as it was", async ({
  browser,
}) => {
  const pair = planners(40, 40).slice(0, 2);
  await setLiveSessions(pair);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posted = broadcastSends(page);
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    const header = agents.getByRole("checkbox", { name: "Select all matching agents" });
    const composer = page.getByRole("region", { name: "Broadcast" });
    const message = composer.getByRole("textbox", { name: "Broadcast message" });
    const sends = page.getByRole("region", { name: "Sends" });
    const row = (body: string) => sends.getByRole("listitem").filter({ hasText: body });

    await header.click();
    await message.fill("Refused first.");
    await pickFromList(listTrigger(composer, "Delivery mode"), "Aside");
    const refusal = await refuseBroadcasts(page);
    await composer.getByRole("button", { name: "Send to 2" }).click();
    const failed = row("Refused first.");
    await expect(failed.getByRole("status")).toHaveText(
      `Could not send to 2 agents: ${BROADCAST_REFUSED}`
    );

    refusal.allow();
    await header.click();
    await message.fill("Second.");
    await composer.getByRole("button", { name: "Send to 2" }).click();
    await expect(row("Second.").getByRole("link", { name: "Sent to 2 agents" })).toBeVisible();
    await expect(page).toHaveURL(/\/agents$/);
    await expect(failed.getByRole("status")).toHaveText(/^Could not send to 2 agents: /);
    await expect(failed.getByRole("button", { name: "Restore draft" })).toBeVisible();

    await failed.getByRole("button", { name: "Retry" }).click();
    await expect(
      row("Refused first.").getByRole("link", { name: "Sent to 2 agents" })
    ).toBeVisible();
    await expect(sends.getByText(/^Could not send/)).toHaveCount(0);
    const keys = distinctKeys(posted);
    expect(keys).toHaveLength(3);
    const refused = posted[0];
    expect(refused).toEqual({
      input: {
        body: "Refused first.",
        delivery: "aside",
        session_ids: pair.map((session) => session.session_id),
      },
      key: expect.any(String),
    });
    expect(posted.find((write) => write.key === keys[2])).toEqual({
      input: refused?.input,
      key: expect.any(String),
    });
  } finally {
    await alice.close();
  }
});

test("a second click on one Retry while the first is sending never retries the refused row beside it", async ({
  browser,
}) => {
  const pair = planners(40, 40).slice(0, 2);
  await setLiveSessions(pair);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posted = broadcastSends(page);
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    const header = agents.getByRole("checkbox", { name: "Select all matching agents" });
    const composer = page.getByRole("region", { name: "Broadcast" });
    const message = composer.getByRole("textbox", { name: "Broadcast message" });
    const sends = page.getByRole("region", { name: "Sends" });
    const row = (body: string) => sends.getByRole("listitem").filter({ hasText: body });

    const refusal = await refuseBroadcasts(page);
    for (const body of ["Retried once.", "Never retried."]) {
      await header.click();
      await message.fill(body);
      await composer.getByRole("button", { name: "Send to 2" }).click();
      await expect(row(body).getByRole("status")).toHaveText(/^Could not send to 2 agents: /);
    }
    refusal.allow();

    const held = await holdFirstRequest(page, /\/api\/v2\/broadcasts$/, { method: "POST" });
    await expect(sends.getByRole("listitem").first()).toContainText("Never retried.");
    const retry = row("Retried once.").getByRole("button", { name: "Retry" });
    await expect(retry).toBeVisible();
    const box = await retry.boundingBox();
    if (box === null) throw new Error("Retry has no box to click");
    const point = { x: box.x + box.width / 2, y: box.y + box.height / 2 };
    await page.mouse.click(point.x, point.y);
    const request = await held.held;
    await expect(row("Retried once.").getByRole("status")).toHaveText("Sending to 2 agents…");
    await page.mouse.click(point.x, point.y);
    await nextPaint(page);
    await request.continue();
    await expect(
      row("Retried once.").getByRole("link", { name: "Sent to 2 agents" })
    ).toBeVisible();
    await expect(sends.getByRole("listitem")).toHaveCount(2);
    await expect(sends.getByRole("listitem").last()).toContainText("Retried once.");
    await expect(row("Never retried.").getByRole("status")).toHaveText(
      /^Could not send to 2 agents: /
    );
    expect(posted.map((request) => request.input.body)).toEqual([
      "Retried once.",
      "Never retried.",
      "Retried once.",
    ]);
  } finally {
    await alice.close();
  }
});

test("a selection over the broadcast limit says so and never asks the server", async ({
  browser,
}) => {
  await setLiveSessions(planners(101, 101));

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posts = postedBroadcasts(page);
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    const composer = page.getByRole("region", { name: "Broadcast" });
    await agents.getByRole("checkbox", { name: "Select all matching agents" }).click();
    await expect(
      composer.getByRole("heading", { name: "Broadcast to 101 of 101 selected" })
    ).toBeVisible();
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill("Too many.");
    const send = composer.getByRole("button", { name: "Send to 101" });
    await expect(send).toBeDisabled();
    await send.click({ force: true });
    await nextPaint(page);
    await expect(
      composer.getByText("At most 100 recipients per broadcast; this one would reach 101.")
    ).toBeVisible();
    expect(posts).toEqual([]);
    expect(await getSentMessages()).toEqual([]);

    await composer.getByRole("button", { name: "+91, show all 101 agents" }).click();
    await composer.getByTitle("Remove Planner 101 from this broadcast").click();
    await expect(composer.getByText(/^At most 100 recipients/)).toHaveCount(0);
    await expect(composer.getByRole("button", { name: "Send to 100" })).toBeEnabled();
  } finally {
    await alice.close();
  }
});

function builder(id: string, capabilities: string[]): FakeSession {
  return {
    capabilities,
    dir: `/workspaces/${id}`,
    machine_id: "build-host",
    roles: ["builder"],
    session_id: `${id}-session`,
    title: `Builder ${id.toUpperCase()}`,
  };
}

test("a mode no selected agent advertises leaves Send dead, and Send says so and names the mode that would reach them", async ({
  browser,
}) => {
  await setLiveSessions([builder("a", ["steer"]), builder("b", ["steer"])]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const posts = postedBroadcasts(page);
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    const composer = page.getByRole("region", { name: "Broadcast" });
    const mode = listTrigger(composer, "Delivery mode");
    const message = composer.getByRole("textbox", { name: "Broadcast message" });
    await agents.getByRole("checkbox", { name: "Select all matching agents" }).click();
    await message.fill("Report status.");
    await expect(mode).toHaveAccessibleName("Delivery mode BTW");

    const dead = composer.getByRole("button", { name: "No recipient" });
    const why =
      "Excluded: Builder A (does not advertise BTW), Builder B (does not advertise BTW). Nothing is sent to them, and no other mode is substituted. Sending as Send would reach 2 of them.";
    await expect(dead).toBeDisabled();
    await expect(dead).toHaveAccessibleDescription(
      "Excluded: Running Builder A (does not advertise BTW), Running Builder B (does not advertise BTW). Nothing is sent to them, and no other mode is substituted. Sending as Send would reach 2 of them."
    );
    await expect(dead).toHaveAttribute("title", why);
    await message.press("Tab");
    await expect(composer.getByRole("link", { exact: true, name: "Builder A" })).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(composer.getByRole("link", { exact: true, name: "Builder B" })).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(dead).toBeFocused();
    await dead.click({ force: true });
    await dead.press("Enter");
    await expect(dead).toBeDisabled();
    await nextPaint(page);
    expect(posts).toEqual([]);
    expect(await getSentMessages()).toEqual([]);

    await pickFromList(mode, "Send");
    const send = composer.getByRole("button", { name: "Send to 2" });
    await expect(send).toBeEnabled();
    await expect(send).not.toHaveAttribute("title");
    await expect(composer.getByText(/^Excluded:/)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a selected agent gone from the registry stays in the send, with no reason on its chip", async ({
  browser,
}) => {
  const [alpha, bravo] = [builder("alpha", ["btw"]), builder("bravo", ["btw"])];
  await setLiveSessions([alpha, bravo]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    const composer = page.getByRole("region", { name: "Broadcast" });
    await agents.getByRole("checkbox", { name: "Select all matching agents" }).click();
    await composer.getByRole("textbox", { name: "Broadcast message" }).fill("Report status.");
    await expect(composer.getByRole("button", { name: "Send to 2" })).toBeEnabled();

    await setSessionLive(bravo.session_id, false);
    await page.clock.fastForward(15_000);
    await page.clock.runFor(1);
    await expect(
      composer.getByRole("button", { exact: true, name: "session:bravo-se…" })
    ).toBeVisible();
    const send = composer.getByRole("button", { name: "Send to 2" });
    await expect(send).toBeEnabled();
    await expect(send).not.toHaveAccessibleDescription(/Excluded/);
    await expect(composer.getByText(/^Excluded:/)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("a session that registers under the filter after select-all is not swept into the send", async ({
  browser,
}) => {
  const planner = (id: string): FakeSession => ({
    capabilities: ["aside", "btw"],
    dir: `/workspaces/${id}`,
    machine_id: "build-host",
    roles: ["planner"],
    session_id: `${id}-session`,
    title: `Planner ${id.toUpperCase()}`,
  });
  await setLiveSessions([planner("a"), planner("b")]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.goto("/agents");
    const agents = page.getByRole("region", { name: "Agents" });
    const header = agents.getByRole("checkbox", { name: "Select all matching agents" });
    const composer = page.getByRole("region", { name: "Broadcast" });
    await pickAgentFilter(page, "role", "planner");
    await header.click();
    await expect(header).toHaveAccessibleDescription("2 of 2 matching selected");

    await setLiveSessions([planner("a"), planner("b"), planner("c")]);
    await page.clock.fastForward(15_000);
    await page.clock.runFor(1);
    await expect(header).toHaveAccessibleDescription("2 of 3 matching selected");
    await expect(header).toBeChecked({ indeterminate: true });
    await expect(
      composer.getByRole("heading", { name: "Broadcast to 2 of 2 selected" })
    ).toBeVisible();

    await composer.getByRole("textbox", { name: "Broadcast message" }).fill("Only the two.");
    await composer.getByRole("button", { name: "Send to 2" }).click();
    await page.waitForURL(/\/agents\/broadcasts\/[0-9a-f-]+$/);
    await expect
      .poll(async () => (await getSentMessages()).map((entry) => entry.target_session).sort())
      .toEqual(["a-session", "b-session"]);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("the Agents page loads through one dropped request for its agents", async ({ browser }) => {
  await setLiveSessions([planner]);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const first = await holdFirstRequest(page, /\/api\/v1\/agents$/u);
    await page.goto("/agents");
    await (await first.held).abort("connectionreset");
    await expect(page.getByRole("heading", { level: 1, name: "Agents" })).toBeVisible({
      timeout: 10_000,
    });
    await expect(agentRow(page, planner.session_id)).toBeVisible();
    await expect(page.getByText(/^Could not (load|refresh) agents/)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// If this test fails because it is brittle, delete it.
test("an agent row is one line at 1440, and at 390 puts the age and the whole path under the name @phone", async ({
  browser,
}, testInfo) => {
  const isPhone = testInfo.project.name === "iphone";
  const tallestRowPx = isPhone ? 198 : 90;
  const name64 = "Legion implementer · INFRA-92 — the whole name shows on this row";
  expect(name64).toHaveLength(64);
  const dir70 = "/workspaces/sjawhar/legion/infra-92/packages/dispatch/web/src/features";
  expect(dir70).toHaveLength(70);
  const unbroken64 = "legion-implementer-infra-92-agents-row-name-wraps-unbroken-names";
  expect(unbroken64).toHaveLength(64);
  expect(unbroken64).not.toContain(" ");

  const longName: FakeSession = {
    capabilities: ["aside", "btw"],
    dir: dir70,
    last_seen: Date.now(),
    machine_id: "build-host",
    roles: ["implementer"],
    session_id: "long-name-session",
    title: name64,
  };
  const unbrokenName: FakeSession = {
    capabilities: ["aside", "btw"],
    dir: "/w/legion",
    last_seen: Date.now(),
    machine_id: "build-host",
    roles: ["implementer"],
    session_id: "unbroken-name-session",
    title: unbroken64,
  };
  const shortName: FakeSession = { ...unbrokenName, session_id: "short-name-session", title: "S" };
  await setLiveSessions([longName, unbrokenName, shortName]);

  await createProject({ key: "ROW", name: "Row" });
  const issue = await createIssue({ project: "ROW", title: "Agent row widths" });
  for (const session of [longName, unbrokenName, shortName]) {
    await createComment(
      issue.key,
      { body: `Working from ${session.dir}.` },
      { actor: { id: session.session_id, kind: "session" }, as: "agent" }
    );
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    if (!isPhone) await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/agents");

    for (const [session, name] of [
      [longName, name64],
      [unbrokenName, unbroken64],
    ] as const) {
      const row = agentRow(page, session.session_id);
      await expect(row).toBeVisible();
      await expect(row.getByRole("heading", { name })).toHaveText(name);
      const toggle = row.getByRole("button", { exact: true, name });
      await toggle.scrollIntoViewIfNeeded();
      const tip = await toggle.evaluate((button) => {
        const box = button.getBoundingClientRect();
        const under = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
        return under?.closest("[title]")?.getAttribute("title");
      });
      expect(tip, "the tip under a pointer on the name").toBe(name);
    }
    await assertPageFits(page);

    const control = await agentRow(page, shortName.session_id).boundingBox();
    expect(control?.height).toBeGreaterThan(0);
    for (const session of [longName, unbrokenName, shortName]) {
      const box = await agentRow(page, session.session_id).boundingBox();
      expect(
        box?.height,
        `the row of ${session.title} is ${box?.height}px tall, against the ${tallestRowPx}px row ` +
          `this page drew before the change at ${isPhone ? 390 : 1440}px`
      ).toBeLessThanOrEqual(tallestRowPx);
    }

    const row = agentRow(page, longName.session_id);
    const directory = row.locator("[data-agent-dir]");
    const name = row.locator("[data-agent-toggle]");
    const age = row.locator("time").first();
    await expect(directory).toHaveAttribute("title", `build-host · ${dir70}`);
    await expect(directory).toBeVisible();
    expect((await directory.boundingBox())?.width ?? 0).toBeGreaterThan(0);

    if (isPhone) {
      const shortest = agentRow(page, shortName.session_id).locator("[data-agent-toggle]");
      await expectClearPresses(shortest, "in the row of a name of one letter");
      await expect(directory).toHaveText(`build-host · ${dir70}`);
      const nameBox = await name.boundingBox();
      const ageBox = await age.boundingBox();
      const directoryBox = await directory.boundingBox();
      expect(ageBox?.y ?? 0, "the age is on a line under the name").toBeGreaterThanOrEqual(
        (nameBox?.y ?? 0) + (nameBox?.height ?? 0)
      );
      expect(
        directoryBox?.y ?? 0,
        "the directory is on a line under the age"
      ).toBeGreaterThanOrEqual((ageBox?.y ?? 0) + (ageBox?.height ?? 0));
      await name.click();
      await expect(page).toHaveURL(/\/agents$/);
      await expect(name).toHaveAttribute("aria-expanded", "true");
    } else {
      for (const session of [longName, unbrokenName]) {
        const box = await agentRow(page, session.session_id).boundingBox();
        expect(
          box?.height,
          `the row of ${session.title} is ${box?.height}px tall against the control's ${control?.height}px`
        ).toBe(control?.height);
      }
      await expect(directory).toHaveText("build-host · features");
      const nameBox = await name.boundingBox();
      const directoryBox = await directory.boundingBox();
      expect(directoryBox?.y ?? 0, "the directory is on the name's line").toBeLessThan(
        (nameBox?.y ?? 0) + (nameBox?.height ?? 0)
      );
      const clipped = await name.getByText(name64, { exact: true }).evaluate((element) => ({
        client: element.clientWidth,
        scroll: element.scrollWidth,
      }));
      expect(clipped.scroll, "the 64-character name is shortened on screen").toBeGreaterThan(
        clipped.client
      );
    }
  } finally {
    await context.close();
    await setLiveSessions([]);
  }
});

// SLOW(>=2s): two questions written, and one load of the Agents page on a wide touch screen.
test("on a wide touch screen the press areas of an agent row's copy buttons cover no control on the line under them", async ({
  browser,
}) => {
  await setLiveSessions([{ ...planner, roles: ["release-coordinator-for-the-nightly-pipeline"] }]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Agent row by touch" });
  const asPlanner = {
    actor: { id: planner.session_id, kind: "session" as const },
    as: "agent" as const,
  };
  await createAsk(issue.key, { question: "First" }, asPlanner);
  const answered = await createAsk(issue.key, { question: "Second" }, asPlanner);
  await createComment(issue.key, { ask_id: answered.id, body: "Which release?" });
  const context = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 900, width: 1280 });
    await page.goto("/agents");
    const row = agentRow(page, planner.session_id);
    const under = row.getByRole("link", { name: "Waiting on agent 1" });
    await expect(under).toBeVisible();
    const [copy, pill] = await Promise.all([
      row.getByRole("button", { name: `Copy session ID ${planner.session_id}` }).boundingBox(),
      under.boundingBox(),
    ]);
    if (copy === null || pill === null) throw new Error("the row draws no copy button or no pill");
    expect(
      pill.y,
      "Waiting on agent is not on a line under the copy button"
    ).toBeGreaterThanOrEqual(copy.y + copy.height);
    expect(
      Math.min(copy.x + copy.width, pill.x + pill.width) - Math.max(copy.x, pill.x),
      "Waiting on agent is not under the copy button"
    ).toBeGreaterThan(0);
    expect(await coveredPresses(page, `[data-agent-row="${planner.session_id}"]`)).toEqual([]);
  } finally {
    await context.close();
    await setLiveSessions([]);
  }
});

// If this test fails because it is brittle, delete it.
test("an agent row's directory is still shown beside the longest name in use, so its path stays one hover away", async ({
  browser,
}) => {
  const name64 = "Legion implementer · INFRA-92 — the whole name shows on this row";
  expect(name64).toHaveLength(64);
  const dir70 = "/workspaces/sjawhar/legion/infra-92/packages/dispatch/web/src/features";
  expect(dir70).toHaveLength(70);

  const longName: FakeSession = {
    capabilities: ["aside", "btw"],
    dir: dir70,
    last_seen: Date.now(),
    machine_id: "build-host",
    roles: ["implementer"],
    session_id: "long-name-row",
    title: name64,
  };
  const shortName: FakeSession = { ...longName, session_id: "short-name-row", title: "Short" };
  await setLiveSessions([longName, shortName]);

  await createProject({ key: "DIR", name: "Directory" });
  const issue = await createIssue({ project: "DIR", title: "Agent row directory" });
  for (const session of [longName, shortName]) {
    await createComment(
      issue.key,
      { body: `Working from ${session.dir}.` },
      { actor: { id: session.session_id, kind: "session" }, as: "agent" }
    );
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/agents");
    await expect(agentRow(page, longName.session_id)).toBeVisible();

    const shortRowDirectory = agentRow(page, shortName.session_id).locator("[data-agent-dir]");
    await expect(shortRowDirectory).toBeVisible();
    const control = await shortRowDirectory.boundingBox();

    const directory = agentRow(page, longName.session_id).locator("[data-agent-dir]");
    const box = await directory.boundingBox();
    expect(
      Math.round(box?.width ?? 0),
      `the directory beside the 64-character name is ${Math.round(box?.width ?? 0)}px wide, ` +
        `against ${Math.round(control?.width ?? 0)}px in the same row with a short name`
    ).toBeGreaterThan(0);
    await expect(directory).toBeVisible();
  } finally {
    await context.close();
    await setLiveSessions([]);
  }
});

// If this test fails because it is brittle, delete it.
test("the Agents filters fit a phone beside a 59-character machine name, and the Machine dropdown holds the whole name @phone", async ({
  browser,
}) => {
  const machine59 = "legion-pod-sjawhar-legion-infra-341-dispatch-web-builder-01";
  expect(machine59).toHaveLength(59);

  const onLongMachine: FakeSession = {
    capabilities: ["aside", "btw"],
    dir: "/workspaces/filters",
    last_seen: Date.now(),
    machine_id: machine59,
    roles: ["implementer"],
    session_id: "long-machine-session",
    title: "Filter bar",
  };
  const onShortMachine: FakeSession = {
    ...onLongMachine,
    machine_id: "build-host",
    session_id: "short-machine-session",
    title: "Other machine",
  };
  await setLiveSessions([onLongMachine, onShortMachine]);

  await createProject({ key: "MACH", name: "Machines" });
  const issue = await createIssue({ project: "MACH", title: "Agent filter widths" });
  for (const session of [onLongMachine, onShortMachine]) {
    await createComment(
      issue.key,
      { body: `Working from ${session.dir}.` },
      { actor: { id: session.session_id, kind: "session" }, as: "agent" }
    );
  }

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/agents");
    await expect(agentRow(page, onLongMachine.session_id)).toBeVisible();
    await expect(shownAgentRows(page)).toHaveCount(2);

    await assertPageFits(page);
    const viewport = page.viewportSize()?.width ?? 0;
    await openAgentFilters(page);
    for (const filter of ["machine", "role"] as const) {
      const trigger = agentFilter(page, filter);
      await expect(trigger).toBeVisible();
      const box = await trigger.boundingBox();
      expect(
        Math.round(box?.width ?? 0),
        `the ${filter} filter is ${Math.round(box?.width ?? 0)}px wide in a ${viewport}px viewport`
      ).toBeLessThanOrEqual(viewport);
    }

    const machine = agentFilter(page, "machine");
    await openAgentFilter(page, "machine");
    const option = page.getByRole("option", { exact: true, name: machine59 });
    await expect(option).toBeVisible();
    await expect(option.locator("[title]")).toHaveAttribute("title", machine59);
    const drawn = await option.boundingBox();
    const right = Math.round((drawn?.x ?? 0) + (drawn?.width ?? 0));
    expect(
      right,
      `the machine option ends at ${right}px in a ${viewport}px viewport`
    ).toBeLessThanOrEqual(viewport);
    await assertPageFits(page);

    await option.click();
    await expect(machine).toHaveText(`Machine${machine59}`);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("listbox")).toHaveCount(0);
    await closeControlPanel(page);
    await expect(shownAgentRows(page)).toHaveCount(1);
    await expect(agentRow(page, onLongMachine.session_id)).toBeVisible();
    await assertPageFits(page);
  } finally {
    await context.close();
    await setLiveSessions([]);
  }
});

// SLOW(>=2s): one live session, in a second Chromium launched with no font.
test("an agent's live link and a chosen agent's chip draw their signs in a browser that has no font installed", async ({
  baseURL,
  browserName,
  channel,
  headless,
  launchOptions,
  playwright,
}, testInfo) => {
  await setLiveSessions([planner]);
  const launch = { baseURL, browserName, channel, headless, launchOptions, playwright };
  await withFontlessPage(launch, testInfo, { height: 900, width: 1440 }, async (page) => {
    await page.goto("/agents");
    await page
      .getByRole("region", { name: "Agents" })
      .getByRole("checkbox", { name: "Select Planner for broadcast" })
      .check();
    expect(
      await blankPlaces([
        [
          "the live link of an agent",
          agentRow(page, planner.session_id).getByRole("link", {
            name: "Open live conversation with Planner",
          }),
        ],
        [
          "the chip of a chosen agent",
          page
            .getByRole("region", { name: "Broadcast" })
            .getByRole("list", { name: "Selected agents" })
            .getByRole("button")
            .first(),
        ],
      ]),
      "the controls whose sign draws nothing without a system font"
    ).toEqual([]);
  });
});
