/** @stack real writes a reply and re-reads the thread; live event feed; lands in the document's
 *  live room */
import { BATCH_WINDOW_MS } from "../web/src/api/event-feed";
import { RECONNECT_SPREAD_MS } from "../web/src/api/live-socket";
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { agentRow, setInterests, setLiveSessions } from "./agents";
import {
  createArtifactAsk,
  createAsk,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  disconnectLiveSockets,
  getAsk,
  getInbox,
  getIssue,
  getIssueEvents,
  patchIssue,
  putIssueState,
  putProjectDefaultAssignee,
  replyToCommentDelivery,
} from "./api";
import { askBack, openCardRecipients, pressMenuItem } from "./ask-card";
import { recordClipboard } from "./clipboard";
import { needsYouCards } from "./editor";
import { setPendingCredentialRequests } from "./fake-broker-helpers";
import { barAction, listTrigger, pickFromList } from "./filters";
import { frameAndTask } from "./focus";
import { peekTrigger } from "./inbox-drawer";
import {
  assigneeFilter,
  assigneeOptions,
  clearAssigneeFilter,
  closeAssigneeFilter,
  openAssigneeFilter,
  openFilterFields,
  pickAssignee,
} from "./inbox-filter";
import {
  askCard,
  askControls,
  backToList,
  headMenu,
  inboxList,
  inboxPane,
  inboxRow,
  readingView,
} from "./inbox-pane";
import { expectInboxCount } from "./inbox-threads";
import { pressChord } from "./keyboard";
import { isLiveSocketUrl } from "./live-socket-watch";
import { inboxRead } from "./pick-writes";
import { spendPageClock } from "./round-trips";
import { setCreatedAt } from "./seed";
import { navigateInApp } from "./sends";
import { type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { watchTraffic } from "./traffic";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

const session = {
  actor: {
    kind: "session" as const,
    id: "e2e-session",
    origin: { session_title: "e2e-session-title", tmux: "dispatch:1.2" },
  },
  as: "agent" as const,
};

async function inboxSnapshot(reader: BrowserContext, waitingOn?: "anyone") {
  const query = waitingOn === undefined ? "" : `?waiting_on=${waitingOn}`;
  const response = await reader.request.get(`/api/v2/me/inbox${query}`);
  expect(response.status(), "the signed-in Inbox snapshot").toBe(200);
  expect(response.headers()["dispatch-as-of"], "the Inbox snapshot's server time").toBeTruthy();
  return response;
}

test("ask cards show urgency accents and copy their session ID, title, and tmux target", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Urgency accents" });
  const tmuxSession = {
    ...session,
    actor: { ...session.actor, origin: { session_title: "e2e-session-title", tmux: "dev:4.7" } },
  };
  const blocking = await createAsk(
    issue.key,
    { question: "Blocking decision", urgency: "blocking" },
    tmuxSession
  );
  const high = await createAsk(
    issue.key,
    { question: "High decision", urgency: "high" },
    tmuxSession
  );
  const medium = await createAsk(
    issue.key,
    { question: "Medium decision", urgency: "med" },
    tmuxSession
  );

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const copied = await recordClipboard(page);
  try {
    await page.goto("/");

    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);
    const blockingAccent = await askCard(page, blocking.id);
    await expect(blockingAccent).toHaveAccessibleName("Urgency: Blocking");
    await expect(blockingAccent).not.toContainText("BLOCKING");
    await expectHeadUrgency(blockingAccent, "blocking", "Blocking");
    const highAccent = await askCard(page, high.id);
    await expect(highAccent).toHaveAccessibleName("Urgency: High");
    await expect(highAccent).not.toContainText("HIGH");
    await expectHeadUrgency(highAccent, "high", "High");
    const mediumAccent = await askCard(page, medium.id);
    await expect(mediumAccent).toHaveAccessibleName("Urgency: Medium");
    await expectHeadUrgency(mediumAccent, "med", "Medium");
    await expect(inboxRow(page, medium.id).getByText("Medium", { exact: true })).toHaveCount(1);

    const blockingCard = await askCard(page, blocking.id);
    const reference = `dispatch://${issue.key}/ask/${blocking.id}`;
    await expect(blockingCard.getByRole("button", { name: /^Copy / })).toHaveCount(0);
    await blockingCard.locator("[data-ask-card-head] [data-ask-more]").click();
    const handles = headMenu(page);
    const copyButtons = handles.getByRole("menuitem", { name: /^Copy / });
    await expect(copyButtons).toHaveCount(4);
    expect(
      await copyButtons.evaluateAll((buttons) => buttons.map((button) => button.ariaLabel))
    ).toEqual([
      `Copy reference ${reference}`,
      "Copy session ID e2e-session",
      "Copy session title e2e-session-title",
      "Copy tmux target dev:4.7",
    ]);
    await handles.getByRole("menuitem", { name: "Copy session ID e2e-session" }).click();
    await expect(handles.getByText("Copied", { exact: true })).toBeVisible();
    await handles.getByRole("menuitem", { name: "Copy session title e2e-session-title" }).click();
    await handles.getByRole("menuitem", { name: "Copy tmux target dev:4.7" }).click();
    await handles.getByRole("menuitem", { name: `Copy reference ${reference}` }).click();
    await page.keyboard.press("Escape");
    await expect(handles).toBeHidden();
    await expect(copyButtons).toHaveCount(0);
    await expect.poll(copied).toEqual(["e2e-session", "e2e-session-title", "dev:4.7", reference]);
    await page.screenshot({ fullPage: true, path: testInfo.outputPath("askcard-1280.png") });
  } finally {
    await alice.close();
  }
});

async function expectHeadUrgency(card: Locator, urgency: string, word: string): Promise<void> {
  const mark = card.locator("[data-ask-card-head] [data-ask-head-urgency]");
  await expect(mark).toHaveAttribute("data-ask-urgency", urgency);
  await expect(mark).toHaveText(word);
  await expect(mark).toHaveAccessibleName(`Urgency: ${word}`);
  await expect(card.getByText(word, { exact: true })).toHaveCount(1);
}

test("an ask thread shows its newest two replies, expands the earlier ones, and puts a fresh reply last", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Newest replies" });
  const ask = await createAsk(issue.key, { question: "Which reply should lead?" }, session);
  const replies = await Promise.all(
    ["Oldest reply", "Older reply", "Middle reply", "Newer reply", "Newest reply"].map((body) =>
      createComment(issue.key, { ask_id: ask.id, body }, session)
    )
  );
  await Promise.all(
    replies.map((reply, index) =>
      setCreatedAt("comments", reply.id, `2026-10-03T00:00:0${index + 1}Z`)
    )
  );
  expect(((await getAsk(ask.id)).replies ?? []).map((reply) => reply.body)).toEqual([
    "Oldest reply",
    "Older reply",
    "Middle reply",
    "Newer reply",
    "Newest reply",
  ]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    const thread = card.getByRole("region", { name: "Replies" });
    const replyBodies = () => thread.locator("li > div > .dispatch-markdown").allTextContents();

    await expect.poll(replyBodies).toEqual(["Newer reply", "Newest reply"]);
    await expect(card.getByText("Middle reply", { exact: true })).toHaveCount(0);
    const showMore = card.getByRole("button", { name: "Show 3 earlier replies" });
    await expect(showMore).toHaveAttribute("aria-expanded", "false");
    const before = testInfo.outputPath(`ask-thread-before-${testInfo.project.name}.png`);
    await page.screenshot({ path: before, fullPage: true });
    await testInfo.attach(`ask thread before (${testInfo.project.name})`, {
      contentType: "image/png",
      path: before,
    });

    await showMore.click();
    await expect
      .poll(replyBodies)
      .toEqual(["Oldest reply", "Older reply", "Middle reply", "Newer reply", "Newest reply"]);
    const showFewer = card.getByRole("button", { name: "Show fewer replies" });
    await expect(showFewer).toHaveAttribute("aria-expanded", "true");
    await showFewer.click();
    await expect.poll(replyBodies).toEqual(["Newer reply", "Newest reply"]);

    await askBack(card, "Fresh reply");
    await expect.poll(replyBodies).toEqual(["Newer reply", "Newest reply", "Fresh reply"]);
    await expect(showMore).toHaveAttribute("aria-expanded", "false");
    const after = testInfo.outputPath(`ask-thread-after-${testInfo.project.name}.png`);
    await page.screenshot({ path: after, fullPage: true });
    await testInfo.attach(`ask thread after (${testInfo.project.name})`, {
      contentType: "image/png",
      path: after,
    });
  } finally {
    await alice.close();
  }
});

function liveEventNames(payload: string | Buffer, id: string): boolean {
  const text = String(payload);
  const frame: unknown = JSON.parse(text);
  return (
    typeof frame === "object" &&
    frame !== null &&
    "type" in frame &&
    frame.type === "event" &&
    text.includes(id)
  );
}

test("a reply on the live event feed refreshes a thread hydrated by the Inbox response", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Live Inbox thread" });
  const ask = await createAsk(issue.key, { question: "Which thread should refresh?" }, session);
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  let askReads = 0;
  page.on("request", (request) => {
    if (
      request.method() === "GET" &&
      new URL(request.url()).pathname === `/api/v1/asks/${ask.id}`
    ) {
      askReads += 1;
    }
  });

  try {
    await page.clock.install();
    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    await expect(card).toBeVisible();
    await spendPageClock(page, 300, () => askReads, 0, "the card read its thread again");

    await createComment(issue.key, { ask_id: ask.id, body: "The live reply." }, session);

    await expect(card.getByText("The live reply.")).toBeVisible();
    await expect.poll(() => askReads).toBe(1);
  } finally {
    await alice.close();
  }
});

test("an event before a delayed Inbox response refreshes that ask's thread", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Delayed Inbox thread" });
  const ask = await createAsk(
    issue.key,
    { question: "Which delayed thread should refresh?" },
    session
  );
  const alice = await asUser(browser, "alice");
  const snapshot = await inboxSnapshot(alice);
  const page = await alice.newPage();
  const traffic = watchTraffic(page);
  const listRequested = Promise.withResolvers<void>();
  const releaseList = Promise.withResolvers<void>();
  const streamResponse = page.waitForEvent(
    "websocket",
    (socket) => new URL(socket.url()).pathname === "/ws/live"
  );
  let heldFirstInbox = false;
  await page.route(inboxRead, async (route) => {
    if (heldFirstInbox) {
      await route.continue();
      return;
    }
    heldFirstInbox = true;
    listRequested.resolve();
    await releaseList.promise;
    await route.fulfill({ response: snapshot });
  });

  try {
    await page.clock.install();
    const navigation = page.goto("/");
    const [, socket] = await Promise.all([listRequested.promise, streamResponse]);
    const replied = socket.waitForEvent("framereceived", {
      predicate: ({ payload }) => liveEventNames(payload, ask.id),
    });
    await createComment(issue.key, { ask_id: ask.id, body: "Reply after the snapshot." }, session);
    await replied;
    await page.evaluate(() => undefined);
    await page.clock.runFor(BATCH_WINDOW_MS);
    releaseList.resolve();
    await navigation;

    const card = page.getByTestId(`ask-${ask.id}`);
    await expect(card.getByText("Reply after the snapshot.")).toBeVisible();
    await spendPageClock(
      page,
      300,
      () => traffic.quietFor(0),
      true,
      "a request the page sent after the snapshot is still unanswered"
    );
    await frameAndTask(page);
    await expect(card.getByText("Reply after the snapshot.")).toBeVisible();
  } finally {
    releaseList.resolve();
    await alice.close();
  }
});

test("a later Inbox response clears a hidden ask's pending refresh", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const visibleIssue = await createIssue({ project: "CORE", title: "Visible Inbox ask" });
  const hiddenIssue = await createIssue({ project: "CORE", title: "Hidden Inbox ask" });
  await patchIssue(hiddenIssue.key, { assignee: "bob" });
  const visibleAsk = await createAsk(visibleIssue.key, { question: "Visible question" }, session);
  const hiddenAsk = await createAsk(hiddenIssue.key, { question: "Hidden question" }, session);
  const listed = "/?assignee=alice&assignee=carol";
  const alice = await asUser(browser, "alice");
  const snapshot = await inboxSnapshot(alice, "anyone");
  const page = await alice.newPage();
  let inboxReads = 0;
  let hiddenAskReads = 0;
  let holdInbox = true;
  const listRequested = Promise.withResolvers<void>();
  const releaseList = Promise.withResolvers<void>();
  page.on("request", (request) => {
    if (request.method() !== "GET") return;
    const url = new URL(request.url());
    if (inboxRead(url)) inboxReads += 1;
    if (url.pathname === `/api/v1/asks/${hiddenAsk.id}`) hiddenAskReads += 1;
  });
  await page.goto(listed);
  await expect(page.getByTestId(`ask-${visibleAsk.id}`)).toBeVisible();
  inboxReads = 0;
  await page.route(inboxRead, async (route) => {
    if (!holdInbox) {
      await route.fallback();
      return;
    }
    holdInbox = false;
    listRequested.resolve();
    await releaseList.promise;
    await route.fulfill({ response: snapshot });
  });

  try {
    let hiddenFrames = 0;
    page.on("websocket", (socket) => {
      if (new URL(socket.url()).pathname !== "/ws/live") return;
      socket.on("framereceived", ({ payload }) => {
        const frame = JSON.parse(String(payload)) as {
          readonly type?: string;
          readonly event?: { readonly issue_key?: string };
        };
        if (frame.type === "event" && frame.event?.issue_key === hiddenIssue.key) hiddenFrames += 1;
      });
    });
    const pinnedRead = (request: { method(): string; url(): string }) =>
      request.method() === "GET" &&
      new URL(request.url()).pathname === "/api/v1/issues" &&
      new URL(request.url()).searchParams.get("pinned") === "true";
    const firstPinnedRead = page.waitForRequest(pinnedRead);
    const reloaded = page.reload();
    await listRequested.promise;
    await firstPinnedRead;
    await createComment(
      hiddenIssue.key,
      { ask_id: hiddenAsk.id, body: "Fresh hidden reply." },
      session
    );
    const pinnedReadAgain = page.waitForRequest(pinnedRead);
    await putIssueState(visibleIssue.key, { pinned: true });
    await pinnedReadAgain;
    expect(hiddenFrames).toBeGreaterThan(0);
    releaseList.resolve();
    await reloaded;

    await createComment(
      visibleIssue.key,
      { ask_id: visibleAsk.id, body: "Refresh Inbox." },
      session
    );
    await expect.poll(() => inboxReads).toBeGreaterThanOrEqual(2);
    await clearAssigneeFilter(page);
    await closeAssigneeFilter(page);
    const hiddenCard = await askCard(page, hiddenAsk.id);
    await expect(hiddenCard.getByText("Fresh hidden reply.")).toBeVisible();
    await page.evaluate(() => fetch("/api/v1/auth/whoami").then(({ status }) => status));
    await expect(hiddenCard.getByText("Fresh hidden reply.")).toBeVisible();
    expect(hiddenAskReads).toBe(0);
  } finally {
    releaseList.resolve();
    await alice.close();
  }
});

test("a quote-anchored inbox ask names and opens its document", async ({ browser }, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "A quoted passage.",
    title: "Anchored decision",
  });
  const ask = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "quoted passage" }, question: "What does this mean?" },
    session
  );
  if (ask.anchor === null || ask.anchor.block_id === null) {
    throw new Error("anchored ask is missing its document block");
  }
  const documentHref = `/issues/${issue.key}/spec#b-${encodeURIComponent(ask.anchor.block_id)}`;

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  try {
    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    const document = card.getByRole("link", { name: "spec.md" });
    await expect(document).toHaveAttribute("href", documentHref);
    await expect(card).toContainText("quoted passage");
    const screenshot = testInfo.outputPath("inbox-quote-anchor-1280.png");
    await page.screenshot({ path: screenshot, fullPage: true });
    await testInfo.attach("quote-anchored Inbox card (1280px)", {
      contentType: "image/png",
      path: screenshot,
    });
    await document.click();
    await expect(page).toHaveURL(documentHref);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three seeded asks and a live session's interests waited for on the issue's event
test("inbox shows current asks and answers issue asks in the margin", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const firstIssue = await createIssue({ project: "CORE", title: "First decision" });
  const secondIssue = await createIssue({ project: "CORE", title: "Second decision" });
  await createAsk(
    firstIssue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "First ask" },
    session
  );
  await createAsk(
    secondIssue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Second ask" },
    session
  );
  const newestAsk = await createAsk(
    firstIssue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Newest ask" },
    session
  );
  await Promise.all([
    setLiveSessions([{ session_id: "e2e-session", title: "e2e-session-title" }]),
    setInterests([
      {
        session_id: "e2e-session",
        topics: [
          `notifications.dispatch.issue.${firstIssue.key}`,
          `notifications.dispatch.issue.${firstIssue.key}.>`,
        ],
      },
    ]),
  ]);
  await expect
    .poll(
      async () =>
        (await getIssueEvents(firstIssue.key)).some((event) => event.actor.id === "e2e-session"),
      { intervals: [50, 50, 100, 200, 500] }
    )
    .toBe(true);

  const alice = await asUser(browser, "alice");
  const alicePage = await alice.newPage();
  await alicePage.goto("/");

  const inboxRows = alicePage.locator("[data-inbox-row]");
  await expect(inboxRows).toHaveCount(3);
  await expect(inboxRows.nth(0)).toContainText("Newest ask");
  await expect(inboxRow(alicePage, newestAsk.id).locator("time").first()).toHaveAttribute(
    "dateTime",
    newestAsk.created_at
  );
  await alicePage.screenshot({ path: testInfo.outputPath("inbox-three-asks.png"), fullPage: true });

  await navigateInApp(alicePage, `/issues/${firstIssue.key}`);
  const needsYou = needsYouCards(alicePage);
  const newestAskCard = needsYou.getByTestId(`ask-${newestAsk.id}`);
  const shipOption = newestAskCard.getByRole("radio", { name: "Ship" });
  await shipOption.check();
  await newestAskCard.getByRole("button", { exact: true, name: "Answer" }).click();
  await expect(newestAskCard).toHaveCount(0);
  await expect
    .poll(() => getAsk(newestAsk.id), { intervals: [50, 50, 100, 200, 500] })
    .toMatchObject({
      ask: { answer: { selected: ["Ship"], user: "alice" }, state: "answered" },
    });
  await navigateInApp(alicePage, "/");
  await expect(inboxRows).toHaveCount(2);
  const navigation = alicePage.getByRole("navigation", { name: "Navigation" });
  await expect(navigation.getByRole("link", { name: "Inbox" })).toContainText("2");
  await expect(navigation.locator('a[href="/projects/CORE"]')).toContainText("2");

  const textOnlyAsk = await createAsk(
    secondIssue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Text-only ask" },
    session
  );
  await navigateInApp(alicePage, "/");
  const textOnlyCard = await askCard(alicePage, textOnlyAsk.id);
  await textOnlyCard.getByRole("radio", { name: "Other" }).check();
  await textOnlyCard
    .getByLabel("Your answer")
    .fill("Neither option fits; going with a third path.");
  await textOnlyCard.getByRole("button", { exact: true, name: "Answer" }).click();
  await expect(textOnlyCard).toHaveCount(0);
  await expect
    .poll(() => getAsk(textOnlyAsk.id), { intervals: [50, 50, 100, 200, 500] })
    .toMatchObject({
      ask: {
        answer: {
          selected: [],
          text: "Neither option fits; going with a third path.",
          user: "alice",
        },
        state: "answered",
      },
    });

  const document = await createProjectDocument("CORE", {
    content: "# Design notes\n",
    name: "Design notes",
  });
  const documentAsk = await createArtifactAsk(
    document.artifact.id,
    { question: "Does this design need review?" },
    session
  );
  await alicePage.goto("/");
  const documentCard = await askCard(alicePage, documentAsk.id);
  await expect(documentCard).toContainText("Does this design need review?");
  await expect(
    inboxRow(alicePage, documentAsk.id).getByText("CORE · Design notes", { exact: true })
  ).toBeVisible();
  await navigateInApp(alicePage, "/?assignee=unassigned");
  await expect(inboxRow(alicePage, documentAsk.id)).toHaveCount(0);
  await expect(alicePage.locator("[data-inbox-row]")).toHaveCount(0);

  await alice.close();
});

test("a clarification moves an ask under Waiting on agents until the asker hands the turn back", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "spec", title: "Turns" });
  const untouched = await createAsk(issue.key, { question: "Untouched ask" }, session);
  const clarifying = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Clarifying ask" },
    session
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const rows = page.locator("[data-inbox-row]");
    await page.goto("/?group=waiting-on");
    await expect(rows).toHaveCount(2);
    await expect(page.getByRole("heading", { name: "Waiting on you" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "Needs you" })).toHaveCount(0);

    const card = await askCard(page, clarifying.id);
    const thread = card.getByTestId(`thread-${clarifying.id}`);
    await askBack(card, "Ship what, exactly?");
    await expect(thread.getByText("Ship what, exactly?")).toBeVisible();
    await expect(card).toBeVisible();

    await page.reload();
    await expect(page.getByRole("heading", { name: "Waiting on you" })).toBeVisible();
    await expect(page.getByRole("heading", { name: "Waiting on agents" })).toBeVisible();
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", untouched.id);
    await expect(rows.nth(1)).toHaveAttribute("data-inbox-row", clarifying.id);
    await expect(
      (await askCard(page, clarifying.id)).getByText("Waiting on e2e-session-title")
    ).toBeVisible();

    await createComment(
      issue.key,
      { ask_id: clarifying.id, body: "Checking the release branch, back shortly.", turn: "agent" },
      session
    );
    await expect
      .poll(() => getAsk(clarifying.id), { intervals: [50, 50, 100, 200, 500] })
      .toMatchObject({ ask: { waiting_on: "agent" }, replies: [{}, { turn: "agent" }] });
    await page.reload();
    const waitingOnAgents = page.locator('[data-inbox-section="agent"]');
    await expect(page.getByRole("heading", { name: "Waiting on agents" })).toBeVisible();
    await expect(waitingOnAgents).toHaveAttribute("data-inbox-row", clarifying.id);
    const noted = await askCard(page, clarifying.id);
    await expect(noted.getByText("Checking the release branch, back shortly.")).toBeVisible();
    await expect(noted.getByText("Waiting on e2e-session-title")).toBeVisible();
    await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", untouched.id);

    await createComment(
      issue.key,
      { ask_id: clarifying.id, body: "The release candidate." },
      session
    );
    await expect
      .poll(() => getAsk(clarifying.id), { intervals: [50, 50, 100, 200, 500] })
      .toMatchObject({ ask: { waiting_on: "human" } });
    await page.reload();
    await expect(page.getByRole("heading", { name: "Waiting on agents" })).toHaveCount(0);
    await expect(rows.nth(0)).toHaveAttribute("data-inbox-row", clarifying.id);
    await expect(rows.nth(1)).toHaveAttribute("data-inbox-row", untouched.id);
    const handedBack = await askCard(page, clarifying.id);
    await expect(handedBack.getByText("The release candidate.")).toBeVisible();
    await expect(page.getByTestId(`turn-${clarifying.id}`)).toHaveCount(0);

    const questionShaped = await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Question-shaped response" },
      session
    );
    const questionCard = await askCard(page, questionShaped.id);
    await questionCard
      .getByLabel("Ask a question back")
      .fill("How does this fit our release plan?");
    await expect(questionCard.getByRole("button", { exact: true, name: "Answer" })).toHaveCount(0);
    await questionCard.getByRole("button", { exact: true, name: "Ask back" }).click();
    await expect(questionCard.getByTestId(`thread-${questionShaped.id}`)).toContainText(
      "How does this fit our release plan?"
    );
    await expect
      .poll(() => getAsk(questionShaped.id), { intervals: [50, 50, 100, 200, 500] })
      .toMatchObject({
        ask: { answer: null, state: "open" },
        replies: [{ body: "How does this fit our release plan?" }],
      });
  } finally {
    await alice.close();
  }
});

test("under Waiting on, Sort by priority puts a P0 ask ahead of a P2 ask clarified after it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const p2Issue = await createIssue({ project: "CORE", title: "Earlier P2 issue" });
  await patchIssue(p2Issue.key, { priority: 2 });
  const p2Ask = await createAsk(p2Issue.key, { question: "Earlier P2 ask" }, session);
  const p0Issue = await createIssue({ project: "CORE", title: "Later P0 issue" });
  const p0Ask = await createAsk(p0Issue.key, { question: "Later P0 ask" }, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${p0Issue.key}`);
    const priority = listTrigger(page, `Priority of ${p0Issue.key}`);
    await pickFromList(priority, "P0");
    await expect(priority).toHaveAccessibleName(`Priority of ${p0Issue.key} P0`);
    await expect.poll(() => getIssue(p0Issue.key)).toMatchObject({ priority: 0 });
    await createComment(p0Issue.key, { ask_id: p0Ask.id, body: `Clarify ${p0Ask.id}` });
    await createComment(p2Issue.key, { ask_id: p2Ask.id, body: `Clarify ${p2Ask.id}` });

    await page.goto("/?group=waiting-on&sort=priority");
    const waitingOnAgents = page.locator('[data-inbox-section="agent"]');
    await expect(waitingOnAgents).toHaveCount(2);
    await expect(page.getByRole("heading", { name: "Waiting on agents" })).toBeVisible();
    expect(
      await waitingOnAgents.evaluateAll((rows) =>
        rows.map((row) => row.getAttribute("data-inbox-row"))
      )
    ).toEqual([p0Ask.id, p2Ask.id]);
  } finally {
    await alice.close();
  }
});

test("the Inbox sets its question's issue priority in place", async ({ browser }, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Needs a priority" });
  await patchIssue(issue.key, { priority: 2 });
  const ask = await createAsk(issue.key, { question: "How urgent is this?" }, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const controls = await askControls(page, ask.id);
    const control = listTrigger(controls, `Priority of ${issue.key}`);
    await expect(control).toHaveAccessibleName(`Priority of ${issue.key} P2`);
    const patch = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${issue.key}`
    );
    await pickFromList(control, "P0");
    expect((await patch).postDataJSON()).toEqual({ priority: 0 });
    await expect(control).toHaveAccessibleName(`Priority of ${issue.key} P0`);
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: 0 });
    expect(new URL(page.url()).pathname).toBe("/");

    const shot = testInfo.outputPath(`inbox-priority-${testInfo.project.name}.png`);
    await page.screenshot({ path: shot });
    await testInfo.attach(`inbox priority (${testInfo.project.name})`, {
      contentType: "image/png",
      path: shot,
    });

    await page.reload();
    await expect(control).toHaveAccessibleName(`Priority of ${issue.key} P0`);
  } finally {
    await alice.close();
  }
});

test("a snoozed row stays in Snoozed and leaves the Blocked on you control and the Inbox count alone until un-snoozed", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Deal with it later" });
  const ask = await createAsk(issue.key, { question: "Which approach?" }, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const row = inboxRow(page, ask.id);
    const blockedOnYou = page.getByRole("button", { name: /Blocked on you: 1 item/ });
    await expect(row).toHaveAttribute("data-inbox-section", "human");
    await expect(blockedOnYou).toBeVisible();
    await expectInboxCount(page, 1);

    const snoozing = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v2/me/marks/ask/${ask.id}`
    );
    await pickFromList(
      listTrigger(await askControls(page, ask.id), new RegExp(`^Snooze ${issue.key}\\b`)),
      "Tomorrow"
    );
    expect(Date.parse((await snoozing).postDataJSON().snoozed_until)).toBeGreaterThan(Date.now());

    const later = page.getByRole("button", { name: /^Snoozed \(1\)/ });
    await expect(later).toBeVisible();
    await expect(row).toBeHidden();
    await expect(blockedOnYou).toBeHidden();
    await expectInboxCount(page, 0);
    await expect
      .poll(async () => (await getInbox({ login: "alice" })).at(0)?.snoozed_until)
      .not.toBeNull();

    await createComment(issue.key, { ask_id: ask.id, body: "Here is what I found." }, session);
    await page.reload();
    await expect(page.getByRole("button", { name: /^Snoozed \(1\)/ })).toBeVisible();
    await expect(row).toBeHidden();
    await expect(blockedOnYou).toBeHidden();
    await expectInboxCount(page, 0);

    await later.click();
    await expect(row).toBeVisible();
    await expect(row).toHaveAttribute("data-inbox-section", "later");

    const shot = testInfo.outputPath(`inbox-snooze-${testInfo.project.name}.png`);
    await page.screenshot({ path: shot });
    await testInfo.attach(`inbox snooze (${testInfo.project.name})`, {
      contentType: "image/png",
      path: shot,
    });

    const remove = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v2/me/marks/ask/${ask.id}`
    );
    await (await askControls(page, ask.id))
      .getByRole("button", { name: `Un-snooze ${issue.key}` })
      .click();
    expect((await remove).postDataJSON()).toEqual({ snoozed_until: null });
    await expect(row).toHaveAttribute("data-inbox-section", "human");
    await expect(page.getByRole("button", { name: /Blocked on you: 1 item/ })).toBeVisible();
    expect(new URL(page.url()).pathname).toBe("/");
    await expect
      .poll(async () => (await getInbox({ login: "alice" })).at(0)?.snoozed_until)
      .toBeNull();

    await page.reload();
    await expect(row).toHaveAttribute("data-inbox-section", "human");
  } finally {
    await alice.close();
  }
});

test("a pending credential request alone is listed, counted, and keeps the empty state away", async ({
  browser,
}, testInfo) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const empty = page.getByText("Nothing needs you");
    await page.goto("/");
    await expect(empty).toBeVisible();
    await expectInboxCount(page, 0);

    const approveUrl = "https://secrets.internal.example/approve/record-alice";
    await setPendingCredentialRequests([
      {
        approve_url: approveUrl,
        approver: "alice",
        dispatch_scopes: null,
        identifiers: ["DEMO_API_KEY"],
        kind: "agent_secret",
        reason: "",
        record_id: "record-alice",
        requested_at: new Date().toISOString(),
        session: { enrollment: null, request: null },
      },
      {
        approve_url: "https://secrets.internal.example/approve/record-bob",
        approver: "bob",
        dispatch_scopes: null,
        identifiers: ["BOB_API_KEY"],
        kind: "agent_secret",
        reason: "",
        record_id: "record-bob",
        requested_at: new Date().toISOString(),
        session: { enrollment: null, request: null },
      },
    ]);
    await page.reload();
    const requests = page.getByRole("region", { name: "Credential requests" });
    await expect(requests.getByRole("link")).toHaveCount(1);
    await expect(requests.getByRole("link")).toContainText("Secret request");
    await expect(requests.getByRole("link")).toContainText("DEMO_API_KEY");
    await expect(requests.getByRole("link")).toHaveAttribute("href", approveUrl);
    await expect(empty).toHaveCount(0);
    await expectInboxCount(page, 1);
    await expect(
      page.getByRole("button", { name: /^Blocked on you: 1 item, oldest/ })
    ).toBeVisible();

    const shot = testInfo.outputPath(`inbox-credential-request-${testInfo.project.name}.png`);
    await page.screenshot({ path: shot });
    await testInfo.attach(`inbox credential request (${testInfo.project.name})`, {
      contentType: "image/png",
      path: shot,
    });
  } finally {
    await alice.close();
  }
});

test("a pending credential request naming a running session links to it in the Inbox", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await setLiveSessions([
      {
        dir: "/home/alice/legion",
        machine_id: "devbox-alice",
        session_id: "sess-session-587",
        title: "Reviewing LEGION-587",
      },
    ]);
    await setPendingCredentialRequests([
      {
        approve_url: "https://secrets.internal.example/approve/record-session-587",
        approver: "alice",
        dispatch_scopes: null,
        identifiers: ["SESSION_API_KEY"],
        kind: "agent_secret",
        reason: "",
        record_id: "record-session-587",
        requested_at: new Date().toISOString(),
        session: { enrollment: "sess-session-587", request: "sess-session-587" },
      },
    ]);

    await page.goto("/");
    const requests = page.getByRole("region", { name: "Credential requests" });
    const inboxSessionLink = requests.getByRole("link", { name: "Reviewing LEGION-587" });
    await expect(inboxSessionLink).toBeVisible();
    await expect(inboxSessionLink).toHaveAttribute("href", "/agents/sess-session-587/live");
  } finally {
    await alice.close();
  }
});

test("a pending credential request naming only the request's session id shows it with no preamble in the Inbox", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await setLiveSessions([
      {
        dir: "/home/alice/legion",
        machine_id: "devbox-alice",
        session_id: "sess-request-only-587",
        title: "Reviewing LEGION-587 request-only",
      },
    ]);
    await setPendingCredentialRequests([
      {
        approve_url: "https://secrets.internal.example/approve/record-request-only-587",
        approver: "alice",
        dispatch_scopes: null,
        identifiers: ["SESSION_REQUEST_ONLY_KEY"],
        kind: "agent_secret",
        reason: "",
        record_id: "record-request-only-587",
        requested_at: new Date().toISOString(),
        session: { enrollment: null, request: "sess-request-only-587" },
      },
    ]);

    await page.goto("/");
    const requests = page.getByRole("region", { name: "Credential requests" });
    await expect(requests.getByText(/says it came from/)).toHaveCount(0);
    const inboxSessionLink = requests.getByRole("link", {
      name: "Reviewing LEGION-587 request-only",
    });
    await expect(inboxSessionLink).toHaveAttribute("href", "/agents/sess-request-only-587/live");
  } finally {
    await alice.close();
  }
});

test.describe("credential record path", () => {
  test("a pending secret request with no approve_url is listed, counted, and renders an unlinked row", async ({
    browser,
  }) => {
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await setPendingCredentialRequests([
        {
          approver: "alice",
          dispatch_scopes: null,
          identifiers: ["OLD_BROKER_KEY"],
          kind: "agent_secret",
          reason: "",
          record_id: "record-old-broker",
          requested_at: new Date().toISOString(),
          session: { enrollment: null, request: null },
        },
      ]);

      await page.goto("/");
      const requests = page.getByRole("region", { name: "Credential requests" });
      const row = requests.getByRole("listitem").filter({ hasText: "OLD_BROKER_KEY" });
      await expect(row).toContainText("Secret request");
      await expect(requests.getByRole("link")).toHaveCount(0);
      await expect(requests.locator("a")).toHaveCount(0);
      await expectInboxCount(page, 1);
    } finally {
      await alice.close();
    }
  });

  test("opens the Inbox", async ({ browser }) => {
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();

      await page.goto("/credentials/record-old-broker");
      await expect(
        page.getByRole("heading", { exact: true, level: 1, name: "Inbox" })
      ).toBeVisible();
      await expect(page.getByRole("heading", { name: "Page not found" })).toHaveCount(0);
    } finally {
      await alice.close();
    }
  });
});

test("a credential request seeded after the Inbox loads appears, and counts, without a reload; clearing it leaves the same way", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    const empty = page.getByText("Nothing needs you");
    await page.goto("/");
    await expect(empty).toBeVisible();
    await expectInboxCount(page, 0);

    await setPendingCredentialRequests([
      {
        approve_url: "https://secrets.internal.example/approve/record-alice",
        approver: "alice",
        dispatch_scopes: null,
        identifiers: ["DEMO_API_KEY"],
        kind: "agent_secret",
        reason: "",
        record_id: "record-alice",
        requested_at: new Date().toISOString(),
        session: { enrollment: null, request: null },
      },
    ]);
    await page.clock.fastForward(15_500);
    const requests = page.getByRole("region", { name: "Credential requests" });
    await expect(requests.getByRole("link")).toHaveCount(1);
    await expect(requests.getByRole("link")).toContainText("DEMO_API_KEY");
    await expect(empty).toHaveCount(0);
    await expectInboxCount(page, 1);

    await setPendingCredentialRequests([]);
    await page.clock.fastForward(15_500);
    await expect(requests).toHaveCount(0);
    await expect(empty).toBeVisible();
    await expectInboxCount(page, 0);
  } finally {
    await alice.close();
  }
});

test("Nothing needs you stays on screen through a focus and a return to the Inbox", async ({
  browser,
}) => {
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const held = Promise.withResolvers<void>();
  try {
    const failures: string[] = [];
    page.on("response", (response) => {
      if (response.status() >= 400) {
        failures.push(`${response.status()} ${new URL(response.url()).pathname}`);
      }
    });
    let credentialCalls = 0;
    await page.route("**/api/v1/credential-requests?approver=me", async (route) => {
      credentialCalls += 1;
      if (credentialCalls > 1) await held.promise;
      await route.continue();
    });
    let forceGap = false;
    let opens = 0;
    await page.routeWebSocket(isLiveSocketUrl, (route) => {
      opens += 1;
      const rewrite = forceGap && opens > 1;
      const server = route.connectToServer();
      route.onMessage((message) => {
        const frame = JSON.parse(String(message)) as {
          readonly type?: string;
          readonly view?: { readonly kind?: string };
          readonly resume?: { readonly since?: string };
        };
        if (
          rewrite &&
          frame.type === "subscribe" &&
          frame.view?.kind === "events" &&
          frame.resume?.since !== undefined
        ) {
          server.send(JSON.stringify({ ...frame, resume: { since: "999999999999" } }));
          return;
        }
        server.send(message);
      });
    });
    const starts: boolean[] = [];
    page.on("websocket", (socket) => {
      if (new URL(socket.url()).pathname !== "/ws/live") return;
      socket.on("framereceived", ({ payload }) => {
        const frame = JSON.parse(String(payload)) as {
          readonly type?: string;
          readonly replay_complete?: boolean;
        };
        if (frame.type === "events_start") starts.push(frame.replay_complete === true);
      });
    });
    const empty = page.getByText("Nothing needs you");
    await page.clock.install();
    await page.goto("/");
    await expect(empty).toBeVisible();
    await expect.poll(() => starts).toEqual([true]);
    expect(credentialCalls).toBe(1);
    await page.evaluate(() => {
      const record = window as Window & { emptyStateGone?: number };
      record.emptyStateGone = 0;
      new MutationObserver(() => {
        if (!document.body.textContent?.includes("Nothing needs you")) {
          record.emptyStateGone = (record.emptyStateGone ?? 0) + 1;
        }
      }).observe(document.body, { characterData: true, childList: true, subtree: true });
    });

    await page.evaluate(() =>
      document.dispatchEvent(new Event("visibilitychange", { bubbles: true }))
    );
    const refreshed = page.waitForResponse((response) => inboxRead(new URL(response.url())));
    forceGap = true;
    await disconnectLiveSockets();
    await expect
      .poll(
        async () => {
          await page.clock.fastForward(RECONNECT_SPREAD_MS);
          return starts.length;
        },
        { intervals: [50, 50, 100, 200, 500] }
      )
      .toBe(2);
    await expect.poll(() => starts).toEqual([true, false]);
    await refreshed;
    await expect.poll(() => credentialCalls).toBeGreaterThanOrEqual(2);
    await page.evaluate(() => {
      const frames = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
      return frames.promise;
    });
    expect(
      await page.evaluate(() => (window as Window & { emptyStateGone?: number }).emptyStateGone)
    ).toBe(0);

    await pressChord(page, "g", "s");
    await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
    await pressChord(page, "g", "i");
    await expect(empty).toBeVisible();
    expect(failures).toEqual([]);
  } finally {
    await page.unrouteAll({ behavior: "ignoreErrors" });
    held.resolve();
    await alice.close();
  }
});

test("an unanchored issue-level comment reaches Conversation, not document review", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Untouched issue" });
  await createComment(issue.key, { body: "No selection needed to comment." }, session);

  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();

  try {
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(
      page
        .getByRole("list", { name: "Conversation turns" })
        .getByText("No selection needed to comment.")
    ).toBeVisible();
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)
    ).toBe(true);
    await page.screenshot({
      path: testInfo.outputPath("issue-level-comment.png"),
      fullPage: true,
    });

    await expect(page.getByLabel("Margin review items")).not.toContainText(
      "No selection needed to comment."
    );
  } finally {
    await alice.close();
  }
});

test("the Inbox opens on the reader's own questions, every visit, and ?assignee= names whose it lists", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const theirs = await createIssue({ project: "CORE", title: "Bob's issue" }, { login: "bob" });
  expect(theirs.assignee).toBe("bob");
  const theirsAsk = await createAsk(theirs.key, { question: "Bob's decision" }, session);
  const carols = await createIssue({ project: "CORE", title: "Carol's issue" }, session);
  expect(carols.assignee).toBe("carol");
  const carolsAsk = await createAsk(carols.key, { question: "Anyone's decision" }, session);
  const document = await createProjectDocument("CORE", {
    content: "# Design notes\n",
    name: "Design notes",
  });
  const documentAsk = await createArtifactAsk(
    document.artifact.id,
    { question: "Does this design need review?" },
    session
  );

  const alice = await asUser(browser, "Alice");
  const bob = await asUser(browser, "bob");
  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();

    await alicePage.goto("/");
    await expect(alicePage.getByText("Nothing needs you")).toBeVisible();
    await expect(alicePage.locator("[data-inbox-row]")).toHaveCount(0);
    await openFilterFields(alicePage);
    await expect(assigneeFilter(alicePage)).toHaveText("AssigneeYou");
    const shot = testInfo.outputPath(`inbox-own-work-${testInfo.project.name}.png`);
    await alicePage.screenshot({ path: shot, fullPage: true });
    await testInfo.attach(`the Inbox on the reader's own work (${testInfo.project.name})`, {
      contentType: "image/png",
      path: shot,
    });

    await bobPage.goto("/");
    await expect(bobPage.getByTestId(`ask-${theirsAsk.id}`)).toBeVisible();
    await expect(bobPage.locator("[data-inbox-row]")).toHaveCount(1);
    await expect(bobPage.getByTestId(`ask-${carolsAsk.id}`)).toHaveCount(0);
    await expect(bobPage.getByTestId(`ask-${documentAsk.id}`)).toHaveCount(0);
    await bobPage.reload();
    await expect(bobPage.getByTestId(`ask-${theirsAsk.id}`)).toBeVisible();
    await expect(bobPage.locator("[data-inbox-row]")).toHaveCount(1);

    await alicePage.goto("/?assignee=bob");
    await expect(alicePage.getByTestId(`ask-${theirsAsk.id}`)).toBeVisible();
    await expect(alicePage.locator("[data-inbox-row]")).toHaveCount(1);
    await openFilterFields(alicePage);
    await expect(assigneeFilter(alicePage)).toHaveText("Assigneebob");

    await alicePage.goto("/");
    await expect(alicePage.getByText("Nothing needs you")).toBeVisible();
    await expect(alicePage.locator("[data-inbox-row]")).toHaveCount(0);
  } finally {
    await alice.close();
    await bob.close();
  }
});

test("an agent's issue reaches the Inbox of the person its own project names, and no other", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" }, { login: "bob" });
  await putProjectDefaultAssignee("CORE", { assignee: "alice" }, { as: "user", login: "alice" });
  await putProjectDefaultAssignee("OPS", { assignee: "bob" }, { as: "user", login: "bob" });

  const hers = await createIssue({ project: "CORE", title: "Core issue" }, session);
  expect(hers.assignee).toBe("alice");
  const hersAsk = await createAsk(hers.key, { question: "Core decision" }, session);
  const his = await createIssue({ project: "OPS", title: "Ops issue" }, session);
  expect(his.assignee).toBe("bob");
  const hisAsk = await createAsk(his.key, { question: "Ops decision" }, session);

  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const alicePage = await alice.newPage();
    await alicePage.goto("/");
    await expect(alicePage.getByTestId(`ask-${hersAsk.id}`)).toBeVisible();
    await expect(alicePage.getByTestId(`ask-${hisAsk.id}`)).toHaveCount(0);
    await alicePage.screenshot({
      path: testInfo.outputPath(`inbox-project-default-assignee-${testInfo.project.name}.png`),
      fullPage: true,
    });

    const bobPage = await bob.newPage();
    await bobPage.goto("/");
    await expect(bobPage.getByTestId(`ask-${hisAsk.id}`)).toBeVisible();
    await expect(bobPage.getByTestId(`ask-${hersAsk.id}`)).toHaveCount(0);
  } finally {
    await alice.close();
    await bob.close();
  }
});

test("the assignee filter takes several people and Unassigned, narrows its rows, and lives in the address", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const hers = await createIssue({ project: "CORE", title: "Alice's issue" });
  const hersAsk = await createAsk(hers.key, { question: "Alice's decision" }, session);
  const theirs = await createIssue({ project: "CORE", title: "Bob's issue" }, { login: "bob" });
  const theirsAsk = await createAsk(theirs.key, { question: "Bob's decision" }, session);
  const carols = await createIssue({ project: "CORE", title: "Carol's issue" }, session);
  const carolsAsk = await createAsk(carols.key, { question: "Anyone's decision" }, session);
  const document = await createProjectDocument("CORE", {
    content: "# Design notes\n",
    name: "Design notes",
  });
  const documentAsk = await createArtifactAsk(
    document.artifact.id,
    { question: "Does this design need review?" },
    session
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(page.getByTestId(`ask-${hersAsk.id}`)).toBeVisible();
    await expect(page.locator("[data-inbox-row]")).toHaveCount(1);

    await openAssigneeFilter(page);
    const search = page.getByRole("combobox", { name: "Search people" });
    await expect(search).toBeFocused();
    await search.fill("bo");
    await expect(assigneeOptions(page).getByRole("option")).toHaveCount(1);
    await expect(assigneeOptions(page).getByRole("option").first()).toContainText("bob");

    await search.fill("zzz");
    await expect(assigneeOptions(page).getByRole("option")).toHaveCount(0);
    await expect(page.getByText("No matching person.")).toBeVisible();
    await expect(page.locator("[data-inbox-row]")).toHaveCount(1);
    await expect(page.getByTestId(`ask-${hersAsk.id}`)).toBeVisible();

    await search.fill("");
    await pickAssignee(page, "bob");
    await expect(page).toHaveURL(`/?item=${hersAsk.id}&assignee=alice&assignee=bob`);
    await pickAssignee(page, "carol");
    await expect(page).toHaveURL(`/?item=${hersAsk.id}&assignee=alice&assignee=bob&assignee=carol`);
    await expect(assigneeFilter(page)).toHaveText("AssigneeYou +2");
    await closeAssigneeFilter(page);
    for (const ask of [hersAsk, theirsAsk, carolsAsk, documentAsk]) {
      await expect(inboxRow(page, ask.id)).toBeVisible();
    }
    await expect(page.locator("[data-inbox-row]")).toHaveCount(4);

    await openAssigneeFilter(page);
    await pickAssignee(page, "Unassigned");
    await expect(assigneeFilter(page)).toHaveText("AssigneeYou +3");
    await closeAssigneeFilter(page);
    await expect(page.locator("[data-inbox-row]")).toHaveCount(4);

    const second = await asUser(browser, "alice");
    try {
      const linked = await second.newPage();
      await linked.goto("/?assignee=alice&assignee=bob&assignee=carol&assignee=unassigned");
      await expect(linked.locator("[data-inbox-row]")).toHaveCount(4);
      await expect(inboxRow(linked, documentAsk.id)).toBeVisible();
    } finally {
      await second.close();
    }

    await navigateInApp(page, "/?assignee=nobody@example.invalid");
    await expect(page.getByText("Nothing matches these filters")).toBeVisible();
    await expect(page.locator("[data-inbox-row]")).toHaveCount(0);
    await openFilterFields(page);
    await expect(assigneeFilter(page)).toHaveText("Assigneenobody@example.invalid");
  } finally {
    await alice.close();
  }
});

const manyPeople = () =>
  Array.from({ length: 1290 }, (_, at) => `person-${String(at).padStart(4, "0")}`);

async function answerPeople(page: Page, people: readonly string[]): Promise<void> {
  await page.route("**/api/v2/users?*", async (route) => {
    const response = await route.fetch();
    const body: { readonly items: readonly object[] } = await response.json();
    const asked = new URL(route.request().url()).searchParams;
    const from = Number(asked.get("offset") ?? 0);
    const logins = people.slice(from, from + Number(asked.get("limit") ?? people.length));
    const items = logins.map((login) => ({ ...body.items[0], login }));
    await route.fulfill({ json: { ...body, items, total: people.length }, response });
  });
}

async function markedChoice(search: Locator): Promise<readonly { at: number; seen: boolean }[]> {
  const id = await search.getAttribute("aria-activedescendant");
  return search
    .page()
    .locator(`[id="${id}"]`)
    .evaluateAll((rows) =>
      rows.map((row) => {
        const { bottom, left, top, width } = row.getBoundingClientRect();
        const seen = [top + 4, bottom - 4].every((y) =>
          row.contains(document.elementFromPoint(left + width / 2, y))
        );
        return { at: Number(row.getAttribute("aria-posinset")), seen };
      })
    );
}

// SLOW(>=2s): it opens a menu of 1,290 people, and goes to both ends and the middle of it.
test("a menu of 1,290 people draws only the choices in sight, and the arrows, a scroll, the search and Enter reach each of them @phone @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Alice's issue" });
  const ask = await createAsk(issue.key, { question: "Alice's decision" }, session);
  const people = manyPeople().map((login, at) => (at === 0 ? "alice" : login));
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await answerPeople(page, people);
    await page.goto("/");
    await expect(inboxRow(page, ask.id)).toBeVisible();
    await openAssigneeFilter(page);
    const search = page.getByRole("combobox", { name: "Search people" });
    const options = assigneeOptions(page).getByRole("option");
    await expect(options.first(), "how many choices the list says").toHaveAttribute(
      "aria-setsize",
      /^129\d$/
    );
    const all = Number(await options.first().getAttribute("aria-setsize"));
    const expectFewDrawn = async (when: string) =>
      expect(await options.count(), `the choices drawn ${when}`).toBeLessThan(80);
    await expectFewDrawn("at first");

    const expectMarked = async (at: number, when: string) => {
      await expect
        .poll(() => markedChoice(search), `the marked choice ${when}`)
        .toEqual([{ at, seen: true }]);
      await expectFewDrawn(when);
    };
    const opensOn = (await markedChoice(search))[0]?.at ?? 0;
    expect(opensOn, "the place the list opens on").toBeLessThanOrEqual(3);
    for (let press = 0; press < opensOn; press += 1) await search.press("ArrowUp");
    await expectMarked(all, "after Up from the first");
    await search.press("ArrowDown");
    await expectMarked(1, "after Down from the last");
    for (let press = 0; press < 30; press += 1) await search.press("ArrowDown");
    await expectMarked(31, "after 30 times Down");

    const scrolledThrough = (shares: readonly number[]) =>
      assigneeOptions(page).evaluate(async (list, places) => {
        let box = list.parentElement;
        while (box !== null && !/auto|scroll/.test(getComputedStyle(box).overflowY)) {
          box = box.parentElement;
        }
        if (box === null) return ["UNKNOWN: nothing scrolls"];
        const { left, top, width } = box.getBoundingClientRect();
        const found: string[] = [];
        for (const share of places) {
          box.scrollTop = box.scrollHeight * share;
          await new Promise((drawn) => requestAnimationFrame(() => requestAnimationFrame(drawn)));
          for (let y = top + 80; y < top + box.clientHeight - 60; y += 20) {
            const option = document
              .elementsFromPoint(left + width / 2, y)
              .find((element) => element.closest('[role="option"]') !== null);
            found.push(`${option === undefined ? "a hole" : "a choice"} at ${share}`);
          }
        }
        return found.length < 3 * places.length
          ? ["UNKNOWN: too little was read"]
          : [...new Set(found)];
      }, shares);
    const shares = [0.2, 0.8, 0.35, 0.5];
    expect(
      await scrolledThrough(shares),
      "what the list shows two frames after each far scroll"
    ).toEqual(shares.map((share) => `a choice at ${share}`));
    await expectFewDrawn("in the middle");
    const middle = await options.evaluateAll((rows) =>
      rows.map((row) => Number(row.getAttribute("aria-posinset")))
    );
    expect(Math.max(...middle), "the places of the choices in the middle").toBeGreaterThan(all / 2);

    await search.fill("person-0777");
    await expect(options).toHaveCount(1);
    await search.press("Enter");
    await expect(page).toHaveURL(/[?&]assignee=person-0777(?:&|$)/);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an issue's page opens, and its menu of 1,290 people.
test("a menu of 1,290 people opens with a picked person from its middle in sight, where a row is 36 px high", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ assignee: "alice", project: "CORE", title: "Alice's issue" });
  const people = manyPeople().map((login, at) => (at === 776 ? "alice" : login));
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    isMobile: true,
    viewport: { height: 900, width: 1440 },
  });
  try {
    const page = await alice.newPage();
    await answerPeople(page, people);
    await page.goto(`/issues/${issue.key}`);
    await listTrigger(page, `Assignee of ${issue.key}`).click();
    const options = page.getByRole("listbox", { name: `Assignee of ${issue.key} options` });
    const picked = options.getByRole("option", { exact: true, name: "alice" });
    await expect(picked).toHaveAttribute("aria-posinset", "778");
    await expect
      .poll(
        () =>
          picked.evaluate((row) => {
            const { height, left, top, width } = row.getBoundingClientRect();
            const over = document.elementFromPoint(left + width / 2, top + height / 2);
            return { height, seen: row.contains(over) };
          }),
        "the picked person"
      )
      .toEqual({ height: 36, seen: true });
  } finally {
    await alice.close();
  }
});

for (const menu of ["the Inbox's filter", "an issue's assignee"] as const) {
  // SLOW(>=2s): it opens a menu of 1,290 people twice, and goes to its end.
  test(`in ${menu}, the picked person a menu opens on and the last one after Up stay in sight under people of several lines @webkit`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ assignee: "alice", project: "CORE", title: "Alice's issue" });
    const people = manyPeople().map((login, at) =>
      [776, 1289].some((end) => at < end && at >= end - 20)
        ? `${login}.of-the-northern-survey-team@field-office.example.com`
        : login
    );
    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const search = page.getByRole("combobox", { name: "Search people" });
      const openOn = async (place: number) => {
        await page.unrouteAll({ behavior: "wait" });
        await answerPeople(
          page,
          people.map((login, at) => (at === place ? "alice" : login))
        );
        if (menu === "the Inbox's filter") {
          await page.goto("/?assignee=alice");
          await openAssigneeFilter(page);
        } else {
          await page.goto(`/issues/${issue.key}`);
          await listTrigger(page, `Assignee of ${issue.key}`).click();
        }
        await expect(page.getByRole("option").first()).toHaveAttribute("aria-setsize", /^129\d$/);
      };
      const expectMarkedAfterItsNeighbour = async (when: string) => {
        const [{ at } = { at: 0 }] = await markedChoice(search);
        const neighbour = page.locator(`[role="option"][aria-posinset="${at - 1}"]`);
        await expect(neighbour, `the person before the marked one, ${when}`).toContainText(
          "northern-survey-team"
        );
        await frameAndTask(page);
        await frameAndTask(page);
        expect(
          (await neighbour.boundingBox())?.height,
          "the height of a person of several lines"
        ).toBeGreaterThan(40);
        expect.soft(await markedChoice(search), `the marked choice ${when}`).toEqual([
          { at, seen: true },
        ]);
      };

      await openOn(776);
      await expect.poll(async () => (await markedChoice(search))[0]?.at).toBeGreaterThan(700);
      await expectMarkedAfterItsNeighbour("where the menu opens");

      await openOn(0);
      await expect.poll(async () => (await markedChoice(search))[0]?.at).toBeLessThan(5);
      const first = (await markedChoice(search))[0]?.at ?? 0;
      for (let press = 0; press < first; press += 1) await search.press("ArrowUp");
      await expect.poll(async () => (await markedChoice(search))[0]?.at).toBeGreaterThan(1_289);
      await expectMarkedAfterItsNeighbour("after Up from the first");
    } finally {
      await alice.close();
    }
  });
}

test("clearing the filter lists every question, and the Unassigned filter lists none of them", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const hers = await createIssue({ project: "CORE", title: "Alice's issue" });
  const hersAsk = await createAsk(hers.key, { question: "Alice's decision" }, session);
  const carols = await createIssue({ project: "CORE", title: "Carol's issue" }, session);
  const carolsAsk = await createAsk(carols.key, { question: "Anyone's decision" }, session);
  const notes = await createProjectDocument("CORE", {
    content: "# Design notes\n",
    name: "Design notes",
  });
  const documentAsk = await createArtifactAsk(
    notes.artifact.id,
    { question: "Does this design need review?" },
    session
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(1);

    await clearAssigneeFilter(page);
    await expect(assigneeFilter(page)).toHaveText("AssigneeEveryone");
    await closeAssigneeFilter(page);
    await expect(page).toHaveURL(`/?item=${hersAsk.id}&assignee=everyone`);
    for (const ask of [hersAsk, carolsAsk, documentAsk]) {
      await expect(inboxRow(page, ask.id)).toBeVisible();
    }
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);

    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);
    await (await barAction(page, "Clear filters")).click();
    await expect(page.locator("[data-inbox-row]")).toHaveCount(1);
    await expect(inboxRow(page, hersAsk.id)).toBeVisible();

    await page.goto("/?assignee=unassigned");
    await expect(page.getByText("Nothing matches these filters")).toBeVisible();
    await expect(page.locator("[data-inbox-row]")).toHaveCount(0);

    await navigateInApp(page, "/?assignee=everyone");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);
    for (const ask of [hersAsk, carolsAsk, documentAsk]) {
      await expect(
        (await askControls(page, ask.id)).getByRole("button", { name: /^Assign / })
      ).toHaveCount(0);
    }
  } finally {
    await alice.close();
  }
});

test("the Inbox count, the Blocked on you control and an Agents card count the reader's own work, whatever the filter lists", async ({
  browser,
}) => {
  await setLiveSessions([{ session_id: session.actor.id, title: "e2e-session-title" }]);
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const first = await createIssue({ project: "CORE", title: "Alice's first" });
  await createAsk(first.key, { question: "First decision" }, session);
  const second = await createIssue({ project: "CORE", title: "Alice's second" });
  await createAsk(second.key, { question: "Second decision" }, session);
  const theirs = await createIssue({ project: "CORE", title: "Bob's issue" }, { login: "bob" });
  await createAsk(theirs.key, { question: "Bob's decision" }, session);
  const carols = await createIssue({ project: "CORE", title: "Carol's issue" }, session);
  await createAsk(carols.key, { question: "Anyone's decision" }, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.clock.install();
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(2);
    await expectInboxCount(page, 2);
    await expect(page.getByRole("button", { name: /^Blocked on you: 2 items/ })).toBeVisible();

    await clearAssigneeFilter(page);
    await closeAssigneeFilter(page);
    await expect(page.locator("[data-inbox-row]")).toHaveCount(4);
    await expectInboxCount(page, 2);
    await expect(page.getByRole("button", { name: /^Blocked on you: 2 items/ })).toBeVisible();

    await navigateInApp(page, "/agents");
    const card = agentRow(page, session.actor.id);
    await expect(card.getByRole("link", { name: "Needs you 2" })).toBeVisible();
    await expectInboxCount(page, 2);

    await patchIssue(theirs.key, { assignee: "alice" });
    await page.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
    await expect(card.getByRole("link", { name: "Needs you 3" })).toBeVisible();
    await expectInboxCount(page, 3);
    await navigateInApp(page, "/");
    await expect(page.getByRole("button", { name: /^Blocked on you: 3 items/ })).toBeVisible();
    await expectInboxCount(page, 3);
  } finally {
    await alice.close();
  }
});

test("a mentioned session's callback reply reaches the open ask card", async ({ browser }) => {
  await setLiveSessions([{ capabilities: ["btw", "steer"], session_id: "planner", title: "P" }]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Callback ask thread" });
  const ask = await createAsk(issue.key, { question: "Which approach?" }, session);
  const clarification = await createComment(
    issue.key,
    {
      ask_id: ask.id,
      body: "Say more, @session:planner.",
      mentions: [{ target: "session:planner" }],
    },
    { login: "alice" }
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const card = page.getByTestId(`ask-${ask.id}`);
    await expect(card.getByText("Say more, @session:planner.")).toBeVisible();

    await replyToCommentDelivery(
      clarification.id,
      { attempt: 1, body: "The second approach." },
      { id: "planner", kind: "session" }
    );

    await expect(card.getByText("The second approach.")).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the page reads the Inbox again a second after its held read began
test("a stale Inbox body landing inside the debounce seeds a later card's thread", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const visibleIssue = await createIssue({ project: "CORE", title: "Visible Inbox ask" });
  const hiddenIssue = await createIssue({ project: "CORE", title: "Hidden Inbox ask" });
  await patchIssue(hiddenIssue.key, { assignee: "bob" });
  const visibleAsk = await createAsk(visibleIssue.key, { question: "Visible question" }, session);
  const hiddenAsk = await createAsk(hiddenIssue.key, { question: "Hidden question" }, session);
  const alice = await asUser(browser, "alice");
  const snapshot = await inboxSnapshot(alice, "anyone");
  const page = await alice.newPage();
  let askReads = 0;
  page.on("request", (request) => {
    if (
      request.method() === "GET" &&
      new URL(request.url()).pathname === `/api/v1/asks/${hiddenAsk.id}`
    ) {
      askReads += 1;
    }
  });
  const liveSocket = page.waitForEvent(
    "websocket",
    (socket) => new URL(socket.url()).pathname === "/ws/live"
  );
  await page.goto("/?assignee=alice&assignee=carol");
  await expect(page.getByTestId(`ask-${visibleAsk.id}`)).toBeVisible();
  const socket = await liveSocket;

  let inboxLoads = 0;
  const secondRequested = Promise.withResolvers<void>();
  const releaseSecond = Promise.withResolvers<void>();
  const releaseRest = Promise.withResolvers<void>();
  await page.route(inboxRead, async (route) => {
    inboxLoads += 1;
    if (inboxLoads === 1) {
      secondRequested.resolve();
      await releaseSecond.promise;
      await route.fulfill({ response: snapshot });
      return;
    }
    await releaseRest.promise;
    await route.fulfill({ response: snapshot });
  });

  try {
    await createComment(visibleIssue.key, { ask_id: visibleAsk.id, body: "Warm up." }, session);
    await secondRequested.promise;
    const replied = socket.waitForEvent("framereceived", {
      predicate: ({ payload }) => liveEventNames(payload, hiddenAsk.id),
    });
    await createComment(
      hiddenIssue.key,
      { ask_id: hiddenAsk.id, body: "Fresh hidden reply." },
      session
    );
    await replied;
    await page.evaluate(() => undefined);
    releaseSecond.resolve();
    await expect.poll(() => inboxLoads).toBeGreaterThan(1);

    await clearAssigneeFilter(page);
    await closeAssigneeFilter(page);
    const hiddenCard = await askCard(page, hiddenAsk.id);
    await expect(hiddenCard).toBeVisible();
    await expect(hiddenCard.getByText("Fresh hidden reply.")).toBeVisible();
    expect(askReads).toBeGreaterThan(0);
  } finally {
    releaseSecond.resolve();
    releaseRest.resolve();
    await alice.close();
  }
});

for (const refusal of [
  { label: "the handler's own reason", reason: "snoozed_until must be in the future" },
  {
    label: "a long reason",
    reason:
      "snoozed_until must be in the future, and this deployment refuses a moment more than one year ahead of the request it arrived on",
  },
]) {
  test(`a refused snooze wraps beside its own control and never widens the page: ${refusal.label} @phone`, async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Deal with it later" });
    const ask = await createAsk(issue.key, { question: "Which approach?" }, session);

    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      const viewport = page.viewportSize()?.width ?? 0;
      expect(viewport).toBeGreaterThan(0);
      await page.route(`**/api/v2/me/marks/ask/${ask.id}`, (route) =>
        route.fulfill({
          body: JSON.stringify({ code: "INVALID_SNOOZE", error: refusal.reason }),
          contentType: "application/json",
          status: 400,
        })
      );
      await page.goto("/");
      const legs: { box: () => Promise<Locator>; name: string }[] = [
        { box: () => askControls(page, ask.id), name: "the Inbox page's view" },
        {
          box: async () => {
            await page.goto(`/issues/${issue.key}`);
            await peekTrigger(page).click();
            return page
              .getByRole("dialog", { name: "Inbox" })
              .locator(`[data-inbox-row="${ask.id}"]`);
          },
          name: "the drawer's card",
        },
      ];
      for (const leg of legs) {
        const controls = await leg.box();
        await expect(controls, leg.name).toBeVisible();
        await pickFromList(
          listTrigger(controls, new RegExp(`^Snooze ${issue.key}\\b`)),
          "Tomorrow"
        );

        const retry = controls.getByRole("button", { name: "Retry" });
        await expect(retry, leg.name).toBeVisible();
        await expect(retry, leg.name).toBeInViewport();
        await expect(controls.getByRole("alert"), leg.name).toBeInViewport({ ratio: 1 });
        expect(
          await page.evaluate(() => document.documentElement.scrollWidth),
          leg.name
        ).toBeLessThanOrEqual(viewport);
        const key = await controls
          .locator("[data-ask-card-head] [data-issue-unit]")
          .or(readingView(page).locator("[data-inbox-reading-title] a"))
          .first()
          .boundingBox();
        const alert = await controls.getByRole("alert").boundingBox();
        expect(key, leg.name).not.toBeNull();
        expect(alert, leg.name).not.toBeNull();
        const overlaps =
          key !== null &&
          alert !== null &&
          alert.x < key.x + key.width &&
          alert.x + alert.width > key.x &&
          alert.y < key.y + key.height &&
          alert.y + alert.height > key.y;
        expect(overlaps, leg.name).toBe(false);
      }
    } finally {
      await alice.close();
    }
  });
}

test("an ask card's time stays with its author, never opening a line of its own @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Provenance line" });
  const author = {
    actor: {
      id: "e2e-long-author",
      kind: "session" as const,
      origin: {
        session_title: "Reviewing PR #1489 LEGION-67 production-check screen fixes at 390px",
        tmux: "dispatch:1.9",
      },
    },
    as: "agent" as const,
  };
  const ask = await createAsk(issue.key, { question: "Where does the time sit?" }, author);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const card = await askCard(page, ask.id);
    await expect(card).toBeVisible();
    const words = (locator: Locator) =>
      locator.evaluate((element) => {
        const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
        const lines: DOMRect[] = [];
        for (let text = walker.nextNode(); text !== null; text = walker.nextNode()) {
          const range = document.createRange();
          range.selectNodeContents(text);
          lines.push(...range.getClientRects());
        }
        const top = Math.min(...lines.map((line) => line.top));
        const bottom = Math.max(...lines.map((line) => line.bottom));
        return { drawn: lines.length, middle: (top + bottom) / 2 };
      });
    const chip = card.getByRole("link", { name: /Reviewing PR #1489/ });
    const time = card.locator("time").first();
    await expect(chip).toBeVisible();
    await expect(time).toBeVisible();
    const [timeWords, authorWords] = [await words(time), await words(chip)];
    expect(timeWords.drawn, "the time's words are drawn").toBeGreaterThan(0);
    expect(authorWords.drawn, "the author's words are drawn").toBeGreaterThan(0);
    expect(
      Math.abs(timeWords.middle - authorWords.middle),
      "the middle of the time's words stands within 1 px of the middle of the author's words"
    ).toBeLessThanOrEqual(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two questions seeded, then a priority and an answer written through the reading
test("on a phone the reading view a row opens sets its issue's priority, opens who the question reaches and answers it, then Inbox returns to the list @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const first = await createIssue({ project: "CORE", title: "Lease handover" });
  await patchIssue(first.key, { priority: 2 });
  const ask = await createAsk(
    first.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the lease handover?" },
    session
  );
  const second = await createIssue({ project: "CORE", title: "Replay budget" });
  const next = await createAsk(second.key, { question: "How far back does a replay go?" }, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(2);
    await expect(inboxList(page).locator("[data-testid^='ask-']")).toHaveCount(0);
    await assertPageFits(page);

    const controls = await askControls(page, ask.id);
    await assertPageFits(page);
    const patch = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${first.key}`
    );
    await pickFromList(listTrigger(controls, `Priority of ${first.key}`), "P0");
    expect((await patch).postDataJSON()).toEqual({ priority: 0 });
    await expect.poll(() => getIssue(first.key)).toMatchObject({ priority: 0 });

    const more = controls.locator("[data-ask-card-head] [data-ask-more]");
    await expect(more).toHaveAttribute("aria-expanded", "false");
    const card = inboxPane(page).getByTestId(`ask-${ask.id}`);
    const recipients = await openCardRecipients(card);
    await expect(recipients).toContainText("Reaches");
    const reaches = recipients.locator("[data-ask-reaches]");
    await expect(reaches).toHaveAttribute("aria-expanded", "true");
    await expect(recipients.getByRole("listitem").first()).toBeVisible();
    await reaches.click();
    await expect(reaches).toHaveAttribute("aria-expanded", "false");
    await expect(recipients.getByRole("listitem")).toHaveCount(0);

    await card.getByRole("radio", { name: "Ship" }).click();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect.poll(async () => (await getAsk(ask.id)).ask.state).toBe("answered");
    await expect(page.locator(`[data-inbox-reading-row="${next.id}"]`)).toBeVisible();
    await backToList(page);
    await expect(inboxRow(page, next.id)).toBeFocused();
    await expect(inboxRow(page, ask.id)).toHaveCount(0);
    await assertPageFits(page);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three questions seeded, then an Ask back, a snooze and a decline written through the
test("on a phone a question is asked back, another snoozed and a third declined from the reading view each row opens @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const options = [{ label: "Ship" }, { label: "Hold" }];
  const asked = await createIssue({ project: "CORE", title: "Ask back" });
  const askedBack = await createAsk(asked.key, { options, question: "Ship the audit?" }, session);
  const deferred = await createIssue({ project: "CORE", title: "Snooze" });
  const snoozed = await createAsk(deferred.key, { options, question: "Ship the mirror?" }, session);
  const declinedIssue = await createIssue({ project: "CORE", title: "Decline" });
  const declined = await createAsk(
    declinedIssue.key,
    { options, question: "Ship the ledger?" },
    session
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);

    const backCard = await askCard(page, askedBack.id);
    await askBack(backCard, "Ship what, exactly?");
    await expect.poll(() => getAsk(askedBack.id)).toMatchObject({ ask: { waiting_on: "agent" } });
    await assertPageFits(page);

    const snoozing = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v2/me/marks/ask/${snoozed.id}`
    );
    await pickFromList(
      listTrigger(await askControls(page, snoozed.id), new RegExp(`^Snooze ${deferred.key}\\b`)),
      "Tomorrow"
    );
    expect(Date.parse((await snoozing).postDataJSON().snoozed_until)).toBeGreaterThan(Date.now());

    const declineCard = await askCard(page, declined.id);
    await pressMenuItem(declineCard, "decline");
    const dialog = page.getByRole("dialog", { name: "Decline to answer" });
    await dialog.getByRole("button", { exact: true, name: "Decline to answer" }).click();
    await expect(dialog).toHaveCount(0);
    await expect
      .poll(async () => (await getAsk(declined.id)).ask.resolution)
      .toMatchObject({ kind: "declined" });
    await backToList(page);
    await expect(inboxRow(page, declined.id)).toHaveCount(0);
    await expect(inboxRow(page, snoozed.id)).toHaveCount(0);
    await expect(inboxList(page).getByRole("button", { name: "Snoozed (1)" })).toBeVisible();
    await assertPageFits(page);
  } finally {
    await alice.close();
  }
});
