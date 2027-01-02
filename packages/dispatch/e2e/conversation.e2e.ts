/** @stack real names resolve from the live registry; an edit after load arrives live; the prefilled
 *  mention is sent and checked */
import {
  type FakeSession,
  getSentMessages,
  setInterests,
  setLiveSessions,
  setSessionSendStatus,
} from "./agents";
import {
  answerAsk,
  claimIssue,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  dashboardOrigin,
  editAsk,
  editComment,
  getAsk,
  getComment,
  getCommentBlocks,
  getIssue,
  patchIssue,
  putIssueState,
  rejectSuggestion,
  replyToCommentBlock,
  replyToCommentDelivery,
  resolveAsk,
  resolveComment,
} from "./api";
import { setDefaultFont } from "./default-font";
import { conversationFilter, holdFirstRequest, openedTurnThread, threadCard } from "./editor";
import { openWithFloats, routeFloats, seedRefusedMove } from "./foot-floats";
import { resizeTo } from "./frames";
import { untilRoutesSeeRequests } from "./held-press";
import { openIssueDetails } from "./issue-details";
import { boxesApart } from "./layout";
import { isLiveSocketUrl } from "./live-socket-watch";
import { expectNoneOf } from "./none-of";
import {
  BESIDE_THE_PAGE,
  COLUMN_WIDTHS,
  type ColumnAsk,
  columnProblems,
  PHONE_SIZE,
} from "./page-column";
import { navigateInApp } from "./sends";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const agent = {
  actor: { id: "e2e-conv-agent", kind: "session" as const },
  as: "agent" as const,
};
const bob = {
  actor: { id: "e2e-conv-bob", kind: "session" as const },
  as: "agent" as const,
};

function turn(page: Page, text: string) {
  return page
    .getByRole("list", { name: "Conversation turns" })
    .locator(":scope > li")
    .filter({ has: page.getByText(text, { exact: true }) });
}

function threadReply(page: Page, root: Locator, text: string) {
  return root
    .getByRole("list", { name: "Replies" })
    .locator("li")
    .filter({ has: page.getByText(text, { exact: true }) });
}

const planner: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/w/legion",
  last_seen: 1_700_000_000_000,
  machine_id: "e2e",
  roles: [],
  session_id: "s1",
  title: "planner",
};

test("Conversation owns the route, lists one card per message newest first, and resolves live agent names", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Conversation route" });
  await createComment(issue.key, { body: "First **bold** line" }, agent);
  await createComment(issue.key, { body: "```ts\nconst x = 1;\n```" }, agent);
  await createComment(issue.key, { body: "From bob" }, bob);
  await createComment(issue.key, { body: "Another from bob" }, bob);
  await createComment(
    issue.key,
    { body: "From a disconnected agent" },
    { actor: { id: "ghost-session-0000", kind: "session" }, as: "agent" }
  );

  await Promise.all([
    setLiveSessions([{ session_id: "e2e-conv-agent", title: "Planner (e2e)" }]),
    setInterests([
      {
        session_id: "e2e-conv-agent",
        topics: [
          `notifications.dispatch.issue.${issue.key}`,
          `notifications.dispatch.issue.${issue.key}.>`,
        ],
      },
    ]),
  ]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await openIssueDetails(page);
    await page.getByRole("button", { name: "Subscribers: 1" }).click();
    const subscribedAgents = page.getByRole("region", { name: "Subscribed agents" });
    await expect(subscribedAgents.getByText("Planner (e2e)", { exact: true })).toBeVisible();
    await expect(subscribedAgents.getByText("ghost-session-0000", { exact: true })).toHaveCount(0);

    await expect(page.getByRole("tab", { name: "Conversation" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    const tabs = page.getByRole("tablist", { name: "Issue detail" });
    await expect(tabs.getByRole("tab", { exact: true, name: "Artifacts 1" })).toBeVisible();
    await expect(tabs.getByRole("tab", { exact: true, name: "Steps" })).toHaveCount(0);
    await tabs.getByRole("tab", { name: "Conversation" }).focus();
    await page.keyboard.press("ArrowLeft");
    await page.keyboard.press("Enter");
    await expect(tabs.getByRole("tab", { name: "Dashboard", selected: true })).toBeFocused();
    await expect(page.getByRole("tabpanel", { name: "Dashboard" })).toBeVisible();

    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByRole("tab", { name: "Conversation" })).toHaveAttribute(
      "aria-selected",
      "true"
    );

    const cards = page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li[data-turn]");
    await expect(cards).toHaveCount(5);
    await expect(cards.first()).toContainText("From a disconnected agent");
    await expect(cards.last()).toContainText("First bold line");
    await expect(turn(page, "First bold line").locator("strong")).toHaveText("bold");
    const codeThread = await openedTurnThread(page, cards.filter({ hasText: "const x = 1;" }));
    const code = codeThread.locator("pre code");
    await expect(code).toContainText("const x = 1;");
    await expect(code).toHaveCSS("font-size", "12px");
    await expect(code.locator("..")).toHaveCSS("line-height", "20px");
    const boldThread = await openedTurnThread(page, turn(page, "First bold line"));
    await expect(boldThread).toContainText("Planner (e2e)");
    const ghostThread = await openedTurnThread(page, turn(page, "From a disconnected agent"));
    await expect(ghostThread).toContainText("session:ghost-se…");

    const firstTurn = turn(page, "First bold line");
    const pin = firstTurn.getByRole("button", { exact: true, name: "Pin" });
    await expect(pin).toBeVisible();
    await expect(pin).toHaveText("");
    const [turnBox, threadBox, toggleBox, pinBox] = await Promise.all([
      firstTurn.boundingBox(),
      firstTurn.locator("[data-margin-item]").first().boundingBox(),
      firstTurn.getByRole("button", { exact: true, name: "Collapse thread" }).boundingBox(),
      pin.boundingBox(),
    ]);
    if (turnBox === null || threadBox === null || toggleBox === null || pinBox === null) {
      throw new Error(
        "the turn, its thread card, its Collapse thread or its pin has no layout box"
      );
    }
    expect(pinBox.x + pinBox.width).toBeGreaterThan(turnBox.x + turnBox.width - 16);
    expect(pinBox.y).toBeGreaterThanOrEqual(threadBox.y + threadBox.height - 1);
    expect(pinBox.x).toBeGreaterThanOrEqual(toggleBox.x + toggleBox.width);
    expect(
      Math.abs(pinBox.y + pinBox.height / 2 - (toggleBox.y + toggleBox.height / 2))
    ).toBeLessThanOrEqual(4);
    await pin.click();
    await expect(firstTurn.getByRole("button", { name: "Unpin" })).toBeVisible();

    const margin = page.getByTestId("margin-sheet");
    await margin.getByRole("tab", { name: "Pinned" }).click();
    const pinnedCard = margin.getByRole("article").filter({ hasText: "First bold line" });
    await expect(pinnedCard).toHaveCount(1);
    await pinnedCard.getByRole("button", { name: "Unpin" }).click();
    await expect(margin.getByText("No pinned items.")).toBeVisible();
    await expect(pin).toBeVisible();

    const screenshot = testInfo.outputPath("conversation-pinned-turn-1280.png");
    await page.screenshot({ path: screenshot, fullPage: true });
    await testInfo.attach("conversation desktop", { contentType: "image/png", path: screenshot });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the edit has to land on a Conversation that is already open, so the row waits out
test("Conversation updates an open ask in place after an agent edit and preserves its prior question", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Edited decision" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "REST" }, { label: "gRPC" }], question: "Which implementation?" },
    agent
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const conversation = page.getByRole("region", { name: "Conversation" });
    const card = conversation.getByTestId(`ask-${ask.id}`);
    await expect(card).toContainText("Which implementation?");

    await editAsk(
      ask.id,
      {
        options: [{ label: "HTTP" }, { label: "MCP" }],
        question: "Which transport should we implement?",
      },
      agent
    );

    await expect(card).toContainText("Which transport should we implement?");
    await expect(card).toContainText(/Edited /);
    await expect(page.locator(`[data-turn="ask:${ask.id}"]`)).toHaveCount(1);
    await expect(
      conversation.getByText('edited the question "Which transport', { exact: false })
    ).toHaveCount(0);
    await card.getByText("Show 1 previous version").click();
    await expect(card.getByText("Which implementation?")).toBeVisible();
    await expect(card.getByText(/Reworded by /)).toBeVisible();
    await expect(card.getByRole("list", { name: "Options" })).toContainText("REST");
    await expect(card.getByRole("list", { name: "Options" })).toContainText("gRPC");

    await page.getByRole("tab", { name: "Activity" }).click();
    await expect(
      page
        .getByRole("list", { name: "Issue activity" })
        .getByRole("listitem")
        .filter({ hasText: 'edited the question "Which transport' })
    ).toHaveCount(1);
    await page.getByRole("tab", { name: "Conversation" }).click();

    await navigateInApp(page, "/");
    const inboxCard = page.getByTestId(`ask-${ask.id}`);
    await expect(page.locator("[data-testid^=ask-]")).toHaveCount(1);
    await expect(inboxCard).toContainText("Which transport should we implement?");
    await expect(inboxCard).toContainText(/Edited /);
    await page.screenshot({ path: testInfo.outputPath("ask-edited-in-place.png"), fullPage: true });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an issue with a spec and a suggestion seeded, and another reader's rejection
// written through the API before the press.
test("Accept of a suggestion another reader decided says so, reads the thread again and offers no Retry", async ({
  browser,
}) => {
  await createProject({ key: "SUGG", name: "Suggestion cards" });
  const issue = await createIssue({
    project: "SUGG",
    spec: "The quick brown fox",
    title: "Decided by someone else",
  });
  const suggestion = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "quick" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "swift" },
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.routeWebSocket(isLiveSocketUrl, (route) =>
      route.close({ code: 1011, reason: "this row reads no live event" })
    );
    await page.goto(`/issues/${issue.key}/conversation`);
    const card = threadCard(page, suggestion.id);
    const accept = card.getByRole("button", { name: "Accept suggestion" });
    await expect(accept).toBeVisible();
    await rejectSuggestion(suggestion.id, { login: "bob" });

    await accept.click();
    await expect(card).toContainText("This suggestion was already decided.");
    await expect(accept).toHaveCount(0);
    await expect(card.getByRole("button", { name: "Reject suggestion" })).toHaveCount(0);
    await expect(card.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(0);
    await page
      .locator(`[data-turn="comment:${suggestion.id}"]`)
      .getByRole("button", { name: "Expand thread" })
      .click();
    await expect(
      card.getByText(/^Rejected by bob/),
      "the card draws the decision the thread's new read holds"
    ).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the read after the refusal fails through every attempt the page makes at it.
test("a decided suggestion whose thread could not be read again says so once, and its keyboard Retry keeps the focus in the Conversation", async ({
  browser,
}) => {
  await createProject({ key: "SUGG", name: "Suggestion cards" });
  const issue = await createIssue({
    project: "SUGG",
    spec: "The quick brown fox",
    title: "Decided, then unreadable",
  });
  const suggestion = await createComment(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "quick" },
      body: "Suggested replacement.",
      suggestion: { replace_with: "swift" },
    },
    { login: "carol" }
  );
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.routeWebSocket(isLiveSocketUrl, (route) =>
      route.close({ code: 1011, reason: "this row reads no live event" })
    );
    let reads: "answered" | "refused" | "held" = "answered";
    const gate = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${issue.key}/comments`,
      async (route) => {
        if (route.request().method() !== "GET" || reads === "answered") return route.fallback();
        if (reads === "refused") {
          return route.fulfill({ json: { code: "UNAVAILABLE", error: "down" }, status: 503 });
        }
        await gate.promise;
        return route.fallback();
      }
    );
    await page.goto(`/issues/${issue.key}/conversation`);
    const conversation = page.getByRole("region", { name: "Conversation" });
    const card = threadCard(page, suggestion.id);
    const accept = card.getByRole("button", { name: "Accept suggestion" });
    await expect(accept).toBeVisible();
    await page
      .locator(`[data-turn="comment:${suggestion.id}"]`)
      .getByRole("button", { name: "Expand thread" })
      .click();
    await rejectSuggestion(suggestion.id, { login: "bob" });
    reads = "refused";
    await accept.press("Enter");
    const failed = page.getByText("Could not refresh the comments. Showing what was last loaded.");
    await expect(failed).toBeVisible({ timeout: 30_000 });
    await expect(failed, "one failed read is said once").toHaveCount(1);
    await expect(accept, "a decided suggestion offers no Accept, read or not").toHaveCount(0);
    await expect(card.getByRole("button", { exact: true, name: "Resolve" })).toHaveCount(0);
    await expect(card.getByRole("button", { name: "Cancel reply" })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(card.getByRole("button", { name: "Cancel reply" })).toHaveCount(0);
    expect(
      (await getComment(suggestion.id)).comment.resolved_by?.id,
      "a second Enter leaves the decision with the person who made it"
    ).toBe("bob");

    reads = "held";
    const retry = conversation.getByRole("button", {
      name: /^Retry(ing…)? loading the comments$/u,
    });
    await retry.press("Enter");
    await expect(retry).toHaveAttribute("aria-disabled", "true");
    await expect(retry).toBeFocused();
    gate.resolve();
    await expect(failed).toHaveCount(0);
    await expect(
      conversation.locator(":focus"),
      "the focus stays in the Conversation once Retry goes"
    ).toHaveCount(1);
    await page
      .locator(`[data-turn="comment:${suggestion.id}"]`)
      .getByRole("button", { name: "Expand thread" })
      .click();
    await expect(card.getByText(/^Rejected by bob/)).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the refresh fails through every attempt the page makes at it.
test("a refresh of the comments that failed says so beside the old rows, and its keyboard Retry brings the new one", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Comments that could not be read" });
  await createComment(issue.key, { body: "Read before the fault" }, agent);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    let reads: "answered" | "refused" | "held" = "answered";
    const gate = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${issue.key}/comments`,
      async (route) => {
        if (route.request().method() !== "GET" || reads === "answered") return route.fallback();
        if (reads === "refused") {
          return route.fulfill({ json: { code: "UNAVAILABLE", error: "down" }, status: 503 });
        }
        await gate.promise;
        return route.fallback();
      }
    );
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(turn(page, "Read before the fault")).toBeVisible();
    reads = "refused";
    await createComment(issue.key, { body: "Sent during the fault" }, agent);
    const conversation = page.getByRole("region", { name: "Conversation" });
    const failed = conversation.getByText(
      "Could not refresh the comments. Showing what was last loaded."
    );
    await expect(failed).toBeVisible({ timeout: 30_000 });
    await expect(turn(page, "Read before the fault")).toBeVisible();
    await expect(turn(page, "Sent during the fault")).toHaveCount(0);

    reads = "held";
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
    const retry = conversation.getByRole("button", {
      name: /^Retry(ing…)? loading the messages$/u,
    });
=======
    const retry = conversation.getByRole("button", { name: "Retry loading the comments" });
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
    await retry.press("Enter");
    await expect(retry).toHaveAttribute("aria-disabled", "true");
    await expect(retry).toBeFocused();
    gate.resolve();
    await expect(turn(page, "Sent during the fault")).toBeVisible();
    await expect(failed).toHaveCount(0);
    await expect(
      conversation.locator(":focus"),
      "the focus stays in the Conversation once Retry goes"
    ).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

test("a deep link to an old unanchored comment scrolls its Conversation turn into view", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Old comment target" });
  const comment = await createComment(issue.key, { body: "Deep linked comment" }, agent);
  for (let index = 0; index < 40; index += 1) {
    await createComment(issue.key, { body: `Newer message ${index}` }, agent);
  }

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/comments/${comment.id}`);

    const target = page
      .getByRole("list", { name: "Conversation turns" })
      .locator('li[aria-current="true"]');
    await expect(target).toContainText("Deep linked comment");
    await expect(target).toBeInViewport();
  } finally {
    await alice.close();
  }
});

test("no card of the Conversation's turn list may shrink, the open thread with its reply box among them", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Cards that keep their height" });
  const root = await createComment(issue.key, { body: "Root of the open thread" }, agent);
  await createComment(issue.key, { body: "A reply in the open thread", reply_to: root.id }, bob);
  await createComment(issue.key, { body: "A comment of its own" }, agent);
  await createComment(issue.key, { body: "A message of its own" }, agent);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/comments/${root.id}`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    const open = turns.locator('li[aria-current="true"]');
    await expect(open).toContainText("A reply in the open thread");
    await expect(open.getByRole("textbox", { name: "Reply" })).toBeVisible();
    const read = await turns.evaluate((list) => ({
      cards: [...list.children].map((card) => ({
        open: card.getAttribute("aria-current") === "true",
        shrink: getComputedStyle(card).flexShrink,
        turn: card.getAttribute("data-turn") ?? card.tagName,
      })),
      layout: [getComputedStyle(list).display, getComputedStyle(list).flexDirection],
    }));
    expect(read.layout).toEqual(["flex", "column"]);
    expect(read.cards.filter((card) => card.open)).toHaveLength(1);
    expectNoneOf(read.cards, {
      amongAtLeast: 3,
      are: (card) => card.shrink !== "0",
      matched: "cards the list may shrink",
      measured: "cards of the turn list, by their computed flex-shrink",
    });
  } finally {
    await alice.close();
  }
});

test("the open thread's reply box is fitted again when its width changes, with no error on the window", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Reply box widths" });
  const root = await createComment(issue.key, { body: "Root of the open thread" }, agent);
  await createComment(issue.key, { body: "A reply in the open thread", reply_to: root.id }, bob);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(`/issues/${issue.key}/comments/${root.id}`);
    const turns = page.getByRole("list", { name: "Conversation turns" });
    const box = turns.locator('li[aria-current="true"]').getByRole("textbox", { name: "Reply" });
    await expect(box).toBeVisible();
    await box.fill("word ".repeat(80));
    const frames = (count: number) =>
      page.evaluate((n) => {
        const { promise, resolve } = Promise.withResolvers<void>();
        let left = n;
        const step = () => {
          left -= 1;
          if (left <= 0) resolve();
          else requestAnimationFrame(step);
        };
        requestAnimationFrame(step);
        return promise;
      }, count);
    await frames(5);
    await page.evaluate(() => {
      const errors: string[] = [];
      (window as unknown as { widthErrors: string[] }).widthErrors = errors;
      window.addEventListener("error", (event) => errors.push(event.message));
    });
    const read = async (step: string) => ({
      step,
      ...(await box.evaluate((node) => {
        const field = node as HTMLTextAreaElement;
        const mirror = field.cloneNode(false) as HTMLTextAreaElement;
        mirror.removeAttribute("id");
        mirror.value = field.value;
        Object.assign(mirror.style, {
          height: "0",
          minHeight: "0",
          overflowY: "hidden",
          position: "absolute",
          visibility: "hidden",
          width: `${field.offsetWidth}px`,
        });
        field.after(mirror);
        const style = getComputedStyle(field);
        const borders =
          Number.parseFloat(style.borderTopWidth) + Number.parseFloat(style.borderBottomWidth);
        const text = Math.max(
          Number.parseFloat(style.minHeight) || 0,
          mirror.scrollHeight + borders
        );
        mirror.remove();
        return {
          height: field.offsetHeight,
          overflow: field.scrollHeight - field.clientHeight,
          text,
          width: field.offsetWidth,
        };
      })),
    });
    const reads = [await read("at 1440")];
    await page.setViewportSize({ height: 900, width: 1100 });
    await frames(10);
    reads.push(await read("window at 1100"));
    await page.setViewportSize({ height: 900, width: 1440 });
    await frames(10);
    reads.push(await read("window back at 1440"));
    await turns.evaluate((list) => {
      (list as HTMLElement).style.width = "60%";
    });
    await frames(10);
    reads.push(await read("turn list at 60%"));

    expect(new Set(reads.map((each) => each.width)).size, JSON.stringify(reads)).toBeGreaterThan(1);
    expect(new Set(reads.map((each) => each.height)).size, JSON.stringify(reads)).toBeGreaterThan(
      1
    );
    expectNoneOf(reads, {
      amongAtLeast: 4,
      are: (each) => each.height !== each.text || each.overflow !== 0,
      matched: "widths at which the box is taller or shorter than its text",
      measured: "widths of the reply box",
    });
    expect(
      await page.evaluate(() => (window as unknown as { widthErrors: string[] }).widthErrors)
    ).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("a message reply is listed in its parent's thread, and deep links scroll to the parent turn", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Message reply thread" });
  const root = await createComment(issue.key, { body: "Ship the build tonight" }, agent);
  await createComment(issue.key, { body: "Sounds good, thanks!", reply_to: root.id }, bob);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);

    const rootTurn = await openedTurnThread(page, turn(page, "Ship the build tonight"));
    await expect(threadReply(page, rootTurn, "Sounds good, thanks!")).toBeVisible();
    await expect(
      page
        .getByRole("list", { name: "Conversation turns" })
        .locator(':scope > li[data-turn^="comment:"]')
    ).toHaveCount(1);

    await page.goto(`/issues/${issue.key}/messages/${root.id}`);
    const target = page
      .getByRole("list", { name: "Conversation turns" })
      .locator('li[aria-current="true"]');
    await expect(target).toContainText("Ship the build tonight");
    await expect(target).toBeInViewport();
  } finally {
    await alice.close();
  }
});

test("a reply in a session-authored comment thread pre-fills a deletable agent mention", async ({
  browser,
}) => {
  await setLiveSessions([planner]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Threaded comment follow-up" });
  const parent = await createComment(
    issue.key,
    { body: "Can this ship?" },
    { actor: { id: "s1", kind: "session" }, as: "agent" }
  );
  await createComment(
    issue.key,
    { body: "Build is green." },
    {
      actor: { id: "s1", kind: "session" },
      as: "agent",
    }
  );
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const status = turn(page, "Build is green.");
    await expect(await openedTurnThread(page, status)).toContainText("planner");
    await status.getByRole("button", { exact: true, name: "Collapse thread" }).click();
    const card = turn(page, "Can this ship?");
    await card.getByRole("button", { name: "Reply" }).click();
    const composer = page.getByRole("form", { name: "Comment composer" });
    await expect(composer.getByText(/^Replying to planner — Can this ship\?$/)).toBeVisible();
    await expect(composer.getByRole("link", { exact: true, name: "planner" })).toBeVisible();
    await expect(composer.getByRole("link", { name: "— Can this ship?" })).toBeVisible();
    const field = composer.getByLabel("Comment");
    await expect(field).toHaveValue("[@planner](dispatch://agent/s1) ");
    await field.press("End");
    await field.pressSequentially("It is green now - ship it.");
    const response = page.waitForResponse(
      (candidate) =>
        candidate.request().method() === "POST" &&
        candidate.url().endsWith(`/api/v1/issues/${issue.key}/comments`)
    );
    await composer.getByRole("button", { name: "Send" }).click();
    expect((await response).request().postDataJSON()).toEqual({
      body: "[@planner](dispatch://agent/s1) It is green now - ship it.",
      delivery: "steer",
      reply_to: parent.id,
    });
    await expect(threadReply(page, card, "@planner It is green now - ship it.")).toBeVisible();
    await expect.poll(() => getSentMessages()).toMatchObject([{ target_session: "s1" }]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): the listener refuses every send while the row reads the attempt pending, and the
test("a delivery the listener cannot take waits pending, lands once when it can, and the agent's answer on it is shown", async ({
  browser,
}) => {
  await Promise.all([setLiveSessions([planner]), createProject({ key: "CORE", name: "Core" })]);
  await setSessionSendStatus("s1", 503);
  const issue = await createIssue({ project: "CORE", title: "A listener that cannot take it" });
  const question = "Did you get this?";
  const message = await createComment(issue.key, {
    body: question,
    delivery: "btw",
    mentions: [{ target: "session:s1" }],
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const card = turn(page, question);
    const deliveries = card.getByRole("list", { name: "Mention deliveries" });
    await expect(deliveries).toContainText("pending");
    await expect(card).not.toContainText("Failed:");
    await expect(card.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(0);

    await setSessionSendStatus("s1", 200);
    await expect
      .poll(
        async () =>
          ((await getComment(message.id)).comment.deliveries ?? []).map(
            ({ attempt, duplicate, state }) => ({ attempt, duplicate, state })
          ),
        {
          message: "the relay did not land the attempt after the listener took sends again",
          timeout: 0,
        }
      )
      .toEqual([{ attempt: 1, duplicate: false, state: "sent" }]);
    await expect(deliveries).toContainText("sent");
    await expect(card.getByRole("button", { exact: true, name: "Retry" })).toHaveCount(0);

    const answer = await replyToCommentDelivery(
      message.id,
      { attempt: 1, body: "Loud and clear." },
      { id: "s1", kind: "session" }
    );
    if (!("id" in answer)) throw new Error(`the answer stored no reply: ${JSON.stringify(answer)}`);
    expect(answer.reply_to).toBe(message.id);
    const opened = await openedTurnThread(page, card);
    await expect(threadReply(page, opened, "Loud and clear.")).toBeVisible();
    await expect(card.getByRole("button", { name: /instead$|^Send again/ })).toHaveCount(0);
    const { comment: stored } = await getComment(message.id);
    expect(stored.deliveries).toMatchObject([
      { attempt: 1, error: null, reply_id: answer.id, state: "sent" },
    ]);
  } finally {
    await alice.close();
  }
});

test("a compact answered ask's Write a reply opens its composer as the next keyboard stop", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Reply order" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }], question: "Ship it?" },
    agent
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] }, { login: "bob" });
  await createComment(issue.key, { ask_id: ask.id, body: "Thanks" }, agent);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const askTurn = page
      .getByRole("region", { name: "Conversation" })
      .locator(`[data-turn="ask:${ask.id}"]`);
    const replies = askTurn.getByRole("region", { name: "Replies" }).locator("li");
    await expect(replies).toHaveCount(1);
    await expect(replies.first()).toContainText("Thanks");

    const closedToggle = askTurn.getByRole("button", {
      exact: true,
      expanded: false,
      name: "Write a reply",
    });
    await closedToggle.focus();
    await page.keyboard.press("Enter");
    const openToggle = askTurn.getByRole("button", {
      exact: true,
      expanded: true,
      name: "Write a reply",
    });
    await expect(openToggle).toBeFocused();
    await page.keyboard.press("Tab");
    const field = askTurn.getByRole("textbox", { name: "Reply" });
    await expect(field).toBeFocused();
    const controls = await openToggle.getAttribute("aria-controls");
    expect(controls).not.toBeNull();
    await expect(
      page.locator(`[id="${controls}"]`).getByRole("textbox", { name: "Reply" })
    ).toBeFocused();

    await page.keyboard.type("Following up");
    await page.keyboard.press("Control+Enter");
    await expect(replies.first()).toContainText("Thanks");
    await expect(replies.nth(1)).toContainText("Following up");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a refused read of the thread, which a follower's write makes the page ask for again.
test("on a 360 px screen with a 32 px font, the links that open a reply stay inside their thread", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Large letters" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }], question: "Ship it?" },
    agent
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] }, { login: "bob" });
  await createComment(issue.key, { ask_id: ask.id, body: "Thanks" }, agent);

  const alice = await asUser(browser, "alice", { viewport: { height: 780, width: 360 } });
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await setDefaultFont(page, 32);
    const turn = page.locator(`[data-turn="ask:${ask.id}"]`);
    const pastTheThread = (link: Locator) =>
      link.evaluate((element) => {
        const thread = element.closest("[data-turn]");
        if (thread === null) throw new Error("the link stands in no turn");
        return Math.max(
          0,
          element.getBoundingClientRect().right - thread.getBoundingClientRect().right
        );
      });
    const write = turn.getByRole("button", { exact: true, name: "Write a reply" });
    await expect(write).toBeVisible();
    expect(await pastTheThread(write)).toBe(0);

    await page.route(
      (url) => url.pathname === `/api/v1/asks/${ask.id}`,
      (route) =>
        route.request().method() === "GET"
          ? route.fulfill({ json: { code: "FORBIDDEN", error: "Not yours" }, status: 403 })
          : route.fallback()
    );
    await untilRoutesSeeRequests(page);
    const followed = await page.request.put(`/api/v1/asks/${ask.id}/followers/e2e-large-letters`, {
      data: {},
      headers: { Origin: dashboardOrigin },
    });
    expect(followed.status()).toBe(204);
    const retry = turn.getByRole("button", { exact: true, name: "Replies unavailable — retry" });
    await expect(retry).toBeVisible({ timeout: 20_000 });
    expect(await pastTheThread(retry)).toBe(0);
  } finally {
    await alice.close();
  }
});

test("a retracted ask takes a reply in its thread, drawn under the ask", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Reply after a retraction" });
  const ask = await createAsk(issue.key, { question: "Ship the retracted ask?" }, agent);
  await resolveAsk(
    ask.id,
    { kind: "retracted", reason: "A newer question supersedes this one." },
    agent
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const askTurn = page
      .getByRole("region", { name: "Conversation" })
      .locator(`[data-turn="ask:${ask.id}"]`);
    await expect(askTurn.getByTestId("ask-resolution-badge")).toHaveText("Retracted");

    const writeReply = askTurn.getByRole("button", { exact: true, name: "Write a reply" });
    await expect(writeReply).toBeVisible();
    await writeReply.click();
    await askTurn
      .getByRole("textbox", { name: "Reply" })
      .pressSequentially("Noted. What replaced it?");
    await askTurn.getByRole("button", { exact: true, name: "Reply" }).click();

    const replies = askTurn.getByRole("region", { name: "Replies" }).locator("li");
    await expect(replies).toHaveCount(1);
    await expect(replies.first()).toContainText("Noted. What replaced it?");
    await expect
      .poll(() => getAsk(ask.id))
      .toMatchObject({
        ask: { resolution: { kind: "retracted" }, state: "resolved" },
        replies: [expect.objectContaining({ body: "Noted. What replaced it?" })],
      });
    await expect(askTurn.getByTestId("ask-resolution-badge")).toHaveText("Retracted");
  } finally {
    await alice.close();
  }
});

test("Conversation answers an ask in place, draws no event row, and keeps its cards mounted across the filter", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Review this specification.",
    title: "Activity",
  });
  await createComment(issue.key, { body: "First turn" }, agent);
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship it?" },
    agent
  );
  await patchIssue(issue.key, { title: "Renamed" });
  await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "Review" }, body: "Review comment" },
    agent
  );
  const child = await createIssue({ parent: issue.key, project: "CORE", title: "Child activity" });
  await patchIssue(child.key, { status: "in_progress" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);

    const firstTurn = turn(page, "First turn");
    await expect(firstTurn).toBeVisible();
    const handle = await firstTurn.elementHandle();
    if (handle === null) {
      throw new Error("the first conversation turn did not produce an element handle");
    }

    const conversation = page.getByRole("region", { name: "Conversation" });
    const card = conversation.getByTestId(`ask-${ask.id}`);
    await expect(card.getByRole("radio", { name: "Ship" })).toBeVisible();
    await expect(card.getByRole("radio", { name: "Hold" })).toBeVisible();
    await card.getByRole("radio", { name: "Ship" }).check();
    await expect(card.getByRole("button", { exact: true, name: "Answer" })).toBeVisible();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect(
      card.getByRole("list", { name: "Options" }).locator('li[data-selected="true"]')
    ).toContainText("Ship");
    await expect(card).toContainText(/Asked .*\s·\sAnswered by alice/);
    await expect(card.locator("time")).toHaveCount(2);
    await expect(page.locator(`[data-turn="ask:${ask.id}"]`)).toHaveCount(1);

    await createComment(issue.key, { ask_id: ask.id, body: "Thanks" }, agent);
    await expect
      .poll(() => getAsk(ask.id))
      .toMatchObject({
        replies: [expect.objectContaining({ body: "Thanks" })],
      });

    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(turns.getByText("Review comment")).toBeVisible();
    await expect(turns.getByText("updated the issue")).toHaveCount(0);
    await expect(turns.getByText(`moved ${child.key} from`)).toHaveCount(0);
    await expect(conversation.locator('[data-kind="activity"]')).toHaveCount(0);

    await conversationFilter(page, "Open").click();
    await expect(page.locator(`[data-turn="ask:${ask.id}"]`)).toHaveCount(0);
    await conversationFilter(page, "All").click();
    await expect(page.locator(`[data-turn="ask:${ask.id}"]`)).toHaveCount(1);
    expect(await handle.evaluate((element) => element.isConnected)).toBe(true);

    await page.getByRole("tab", { name: "Activity" }).click();
    const activity = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
    await expect(activity.filter({ hasText: "updated the issue" })).not.toHaveCount(0);
    await expect(activity.filter({ hasText: `moved ${child.key} from` })).toHaveCount(1);

    await page.goto(`/issues/${issue.key}/conversation`);
    const refreshedTurn = page
      .getByRole("region", { name: "Conversation" })
      .locator(`[data-turn="ask:${ask.id}"]`);
    await expect(refreshedTurn).toContainText("Thanks");

    const screenshot = testInfo.outputPath("conversation-ask-and-activity.png");
    await page.screenshot({ path: screenshot, fullPage: true });
    await testInfo.attach("conversation ask and activity", {
      contentType: "image/png",
      path: screenshot,
    });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 34 seeded turns, real keystrokes through the composer and two live tail messages.
test("Conversation marks unread conversations, sends with Ctrl+Enter, and jumps to newer ones", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Unread and follow" });
  await createComment(issue.key, { body: "First message" }, agent);
  await createComment(issue.key, { body: "Second message" }, agent);
  await createComment(issue.key, { body: "Third message" }, agent);
  await createComment(issue.key, { body: "Fourth message" }, agent);
  for (let index = 0; index < 30; index += 1) {
    await createComment(issue.key, { body: `Overflow turn ${index}` }, agent);
  }
  await putIssueState(issue.key, { last_read_seq: (await getIssue(issue.key)).last_seq });
  await setLiveSessions([
    { session_id: "e2e-conv-agent", title: "Planner (e2e)" },
    { session_id: "e2e-conv-reviewer", title: "Reviewer (e2e)" },
  ]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);

    const turns = page.getByRole("list", { name: "Conversation turns" });
    await expect(turn(page, "Overflow turn 29")).toBeVisible();
    await expect(turns.locator("li[aria-label]")).toHaveCount(0);
    await expect(turns.getByText("New", { exact: true })).toHaveCount(0);

    const composer = page.getByRole("form", { name: "Comment composer" });
    await expect(
      composer.getByRole("button", { name: /Choose recipient|BTW|Aside|Steer/ })
    ).toHaveCount(0);
    const message = composer.getByRole("textbox", { name: "Comment" });
    let sentRequests = 0;
    page.on("request", (request) => {
      if (
        request.method() === "POST" &&
        request.url().endsWith(`/api/v1/issues/${issue.key}/comments`)
      ) {
        sentRequests += 1;
      }
    });
    await message.fill("Hello from alice");
    await message.press("Enter");
    await expect(message).toHaveValue("Hello from alice\n");
    expect(sentRequests).toBe(0);
    const request = page.waitForRequest(
      (candidate) =>
        candidate.method() === "POST" &&
        candidate.url().endsWith(`/api/v1/issues/${issue.key}/comments`)
    );
    await message.press("Control+Enter");
    await request;
    const sentTurn = turn(page, "Hello from alice");
    await expect(sentTurn).toBeVisible();
    const sentBox = await sentTurn.boundingBox();
    expect(sentBox).not.toBeNull();
    expect((sentBox?.y ?? 0) + (sentBox?.height ?? 0)).toBeLessThanOrEqual(
      await page.evaluate(() => window.innerHeight)
    );

    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    const firstTurn = turn(page, "First message");
    const before = (await firstTurn.boundingBox())?.y;
    await putIssueState(issue.key, { last_read_seq: (await getIssue(issue.key)).last_seq });
    await createComment(issue.key, { body: "Tail arrives" }, bob);
    const jump = page.getByTestId("jump-to-latest");
    await expect(jump).toHaveText("Jump to latest · 1 new");
    await createComment(issue.key, { body: "Another tail arrives" }, bob);
    await expect(jump).toHaveText("Jump to latest · 2 new");
    await expect(turn(page, "Tail arrives").getByText("New", { exact: true })).toHaveCount(1);
    await expect.poll(async () => (await firstTurn.boundingBox())?.y).toBe(before);
    await jump.click();
    const tail = turn(page, "Tail arrives");
    await expect(tail).toBeVisible();
    const tailBox = await tail.boundingBox();
    expect(tailBox).not.toBeNull();
    expect((tailBox?.y ?? 0) + (tailBox?.height ?? 0)).toBeLessThanOrEqual(
      await page.evaluate(() => window.innerHeight)
    );
    await expect(jump).toHaveCount(0);

    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await jump.press("Enter");
    await expect(jump).toHaveCount(0);
    await expect(page.locator("[data-turn]").first()).toBeFocused();
    await expect(tail).toBeInViewport();

    const screenshot = testInfo.outputPath("conversation-follow-latest.png");
    await page.screenshot({ path: screenshot });
    await testInfo.attach("conversation follow latest", {
      contentType: "image/png",
      path: screenshot,
    });
  } finally {
    await alice.close();
  }
});

async function seedLongConversation(): Promise<string> {
  const issue = await createIssue({ project: "CORE", title: "A long conversation" });
  for (let index = 1; index <= 40; index += 1) {
    await createComment(issue.key, { body: `Long conversation message ${index}` }, agent);
  }
  return issue.key;
}

async function toConversationEnd(page: Page): Promise<void> {
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await expect(page.getByTestId("jump-to-latest")).toBeVisible();
}

const WIDE = { height: 900, width: 1440 };
const DRAFT = "A draft that nobody has sent";

// SLOW(>=2s): forty messages seeded one at a time, then the button pressed six times at three widths.
test("Jump to latest puts the focus on the newest message, in sight, at every width and by key, click and touch, and the next Enter neither filters nor sends the draft @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const key = await seedLongConversation();
  const alice = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await alice.newPage();
    const sent: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && request.url().includes(`/issues/${key}/`)) {
        sent.push(request.url());
      }
    });
    await page.goto(`/issues/${key}/conversation`);
    const newest = turn(page, "Long conversation message 40");
    await expect(newest).toBeVisible();
    const draft = page
      .getByRole("form", { name: "Comment composer" })
      .getByRole("textbox", { name: "Comment" });
    await draft.fill(DRAFT);
    const jump = page.getByTestId("jump-to-latest");
    const turns = page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li");

    for (const { high, press, size } of [
      { high: "28px", press: "Enter", size: WIDE },
      { high: "28px", press: "Space", size: WIDE },
      { high: "28px", press: "a click", size: WIDE },
      { high: "44px", press: "Enter", size: { height: 900, width: 900 } },
      { high: "44px", press: "Enter", size: PHONE_SIZE },
      { high: "44px", press: "a tap", size: PHONE_SIZE },
    ] as const) {
      const at = `after ${press} at ${size.width} px`;
      await resizeTo(page, size);
      await toConversationEnd(page);
      await expect.soft(jump).toHaveCSS("height", high);
      if (press === "a click") await jump.click();
      else if (press === "a tap") await jump.tap();
      else await jump.press(press);
      await expect(jump).toHaveCount(0);
      await expect(newest, `the focus ${at}`).toBeFocused();
      const seen = await newest.getByText("Long conversation message 40").evaluate((words) => {
        const box = words.getBoundingClientRect();
        return words.contains(
          document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2)
        );
      });
      expect(seen, `the newest message lies in sight and under nothing ${at}`).toBe(true);

      await page.keyboard.press("Enter");
      await expect(newest, `the focus after one more Enter, ${at}`).toBeFocused();
      await expect(turns, `the messages after one more Enter, ${at}`).toHaveCount(40);
      await expect(draft, `the draft after one more Enter, ${at}`).toHaveValue(DRAFT);
      expect(sent, `what was sent by one more Enter, ${at}`).toEqual([]);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): forty messages seeded one at a time, and the tab read at five widths and a phone's
test("Jump to latest stands inside the Conversation's column, clear of the margin and its collapsed rail, at every width", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const key = await seedLongConversation();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1600 });
    await page.goto(`/issues/${key}/conversation`);
    await expect(turn(page, "Long conversation message 40")).toBeVisible();
    const pill: ColumnAsk = {
      beside: BESIDE_THE_PAGE,
      column: "#main-content",
      float: '[data-testid="jump-to-latest"]',
    };
    const problems: string[] = [];
    for (const margin of ["shown", "hidden"] as const) {
      if (margin === "hidden") {
        await resizeTo(page, { height: 900, width: 1600 });
        await page.getByRole("button", { name: "Hide margin" }).click();
        await expect(page.getByTestId("margin-rail")).toBeVisible();
      }
      for (const size of [...COLUMN_WIDTHS.map((width) => ({ height: 900, width })), PHONE_SIZE]) {
        await resizeTo(page, size);
        await toConversationEnd(page);
        const beside = margin === "shown" ? "the margin" : "the margin's rail";
        problems.push(
          ...(await columnProblems(
            page,
            `${size.width}x${size.height}, margin ${margin}`,
            pill,
            size.width >= 1280 ? [beside] : []
          ))
        );
      }
    }
    await resizeTo(page, { height: 900, width: 1024 });
    await toConversationEnd(page);
    await page.locator("aside#review-margin button[aria-expanded]").first().click();
    problems.push(
      ...(await columnProblems(
        page,
        "1024x900, Review sheet open",
        { ...pill, beside: {}, under: { "the Review sheet": "aside#review-margin" } },
        ["the Review sheet"]
      ))
    );
    expect(problems).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): forty messages seeded one at a time, a change refused on the issues table, and the
test("Pending changes stands inside the page, clear of the margin, its collapsed rail and Jump to latest, at every width", async ({
  browser,
}) => {
  const refused = await seedRefusedMove();
  const key = await seedLongConversation();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1600 });
    await routeFloats(page, refused.key);
    await openWithFloats(page, refused.key, `/issues/${key}/conversation`);
    await expect(turn(page, "Long conversation message 40")).toBeVisible();
    const corner: ColumnAsk = {
      beside: {
        ...BESIDE_THE_PAGE,
        "Jump to latest": '[data-testid="jump-to-latest"]',
        "the update banner": '[role="status"][aria-label="A new version is available"]',
      },
      box: "border",
      column: "#main-content",
      float: '[data-testid="pending-writes"]',
    };
    const problems: string[] = [];
    for (const margin of ["shown", "hidden"] as const) {
      if (margin === "hidden") {
        await resizeTo(page, { height: 900, width: 1600 });
        await page.getByRole("button", { name: "Hide margin" }).click();
        await expect(page.getByTestId("margin-rail")).toBeVisible();
      }
      for (const size of [...COLUMN_WIDTHS.map((width) => ({ height: 900, width })), PHONE_SIZE]) {
        await resizeTo(page, size);
        await toConversationEnd(page);
        const beside = margin === "shown" ? "the margin" : "the margin's rail";
        problems.push(
          ...(await columnProblems(page, `${size.width}x${size.height}, margin ${margin}`, corner, [
            "Jump to latest",
            "the update banner",
            ...(size.width >= 1280 ? [beside] : []),
          ]))
        );
      }
    }
    expect(problems).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an issue page read at five widths with the margin shown and hidden.
test("the chord indicator stands inside the page, clear of the margin and its collapsed rail, at every width", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A half-typed chord" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1600 });
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByRole("heading", { name: "A half-typed chord" })).toBeVisible();
    const chord = page.getByTestId("chord-indicator");
    const indicator: ColumnAsk = {
      beside: BESIDE_THE_PAGE,
      box: "border",
      column: "#main-content",
      float: '[data-testid="chord-indicator"]',
    };
    const problems: string[] = [];
    for (const margin of ["shown", "hidden"] as const) {
      if (margin === "hidden") {
        await resizeTo(page, { height: 900, width: 1600 });
        await page.getByRole("button", { name: "Hide margin" }).click();
        await expect(page.getByTestId("margin-rail")).toBeVisible();
      }
      for (const width of COLUMN_WIDTHS) {
        await resizeTo(page, { height: 900, width });
        await page.keyboard.press("g");
        await expect(chord).toBeVisible();
        const beside = margin === "shown" ? "the margin" : "the margin's rail";
        problems.push(
          ...(await columnProblems(
            page,
            `${width}x900, margin ${margin}`,
            indicator,
            width >= 1280 ? [beside] : [],
            { intervals: [50], timeout: 800 }
          ))
        );
        await page.keyboard.press("F2");
        await expect(chord).toHaveCount(0);
      }
    }
    expect(problems).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): forty messages seeded one at a time, and the Conversation read at five widths and a
test("the chord indicator stands above Jump to latest while both show, at every width", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const key = await seedLongConversation();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1600 });
    await page.goto(`/issues/${key}/conversation`);
    await expect(turn(page, "Long conversation message 40")).toBeVisible();
    const chord = page.getByTestId("chord-indicator");
    const indicator: ColumnAsk = {
      beside: { "Jump to latest": '[data-testid="jump-to-latest"]' },
      box: "border",
      column: "#main-content",
      float: '[data-testid="chord-indicator"]',
    };
    const problems: string[] = [];
    for (const size of [...COLUMN_WIDTHS.map((width) => ({ height: 900, width })), PHONE_SIZE]) {
      await resizeTo(page, size);
      await toConversationEnd(page);
      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
      await page.keyboard.press("g");
      await expect(chord).toBeVisible();
      problems.push(
        ...(await columnProblems(
          page,
          `${size.width}x${size.height}`,
          indicator,
          ["Jump to latest"],
          { intervals: [50], timeout: 800 }
        ))
      );
      await page.keyboard.press("F2");
      await expect(chord).toHaveCount(0);
    }
    expect(problems).toEqual([]);
  } finally {
    await alice.close();
  }
});

function footState(page: Page): Promise<string> {
  return page.evaluate(() => {
    const main = document.querySelector("#main-content");
    const turns = [...document.querySelectorAll("[data-turn]")]
      .map((element) => element.getBoundingClientRect())
      .filter((box) => box.bottom > 0 && box.top < innerHeight)
      .map((box) => Math.round(box.top));
    return `scroll ${Math.round(document.documentElement.scrollTop)}, room ${
      main === null ? "none" : getComputedStyle(main).paddingBottom
    }, turns at ${turns.join(",")}`;
  });
}

// SLOW(>=2s): forty messages seeded one at a time, and the Conversation read at five widths and a
test("a half-typed chord moves nothing at the Conversation's end and leaves no end room, at every width", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const key = await seedLongConversation();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1600 });
    await page.goto(`/issues/${key}/conversation`);
    await expect(turn(page, "Long conversation message 40")).toBeVisible();
    const chord = page.getByTestId("chord-indicator");
    const problems: string[] = [];
    for (const size of [
      { height: 768, width: 1024 },
      ...COLUMN_WIDTHS.map((width) => ({ height: 900, width })),
      PHONE_SIZE,
    ]) {
      await resizeTo(page, size);
      await toConversationEnd(page);
      const at = `${size.width}x${size.height}`;
      const before = await settledValue(`${at}: before the chord`, () => footState(page));
      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
      await page.keyboard.press("g");
      await expect(chord).toBeVisible();
      const during = await settledValue(`${at}: with the chord up`, () => footState(page), {
        intervals: [50],
        timeout: 800,
      });
      await page.keyboard.press("F2");
      await expect(chord).toHaveCount(0);
      const after = await settledValue(`${at}: after the chord`, () => footState(page));
      if (during !== before) problems.push(`${at}: with the chord up, ${before} became ${during}`);
      if (after !== before) problems.push(`${at}: after the chord, ${before} became ${after}`);
    }
    expect(problems).toEqual([]);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): forty messages seeded one at a time, and two traced drags.
test("a drag of the margin's handle restyles the floats, not the page", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const key = await seedLongConversation();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1600 });
    await page.goto(`/issues/${key}/conversation`);
    await expect(turn(page, "Long conversation message 40")).toBeVisible();
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight / 2));
    await expect(page.getByTestId("jump-to-latest")).toBeVisible();
    const elements = await settledValue("the page's element count", () =>
      page.evaluate(() => document.querySelectorAll("*").length)
    );
    const handle = page.getByRole("separator", { name: "Resize margin" }).first();
    const problems: string[] = [];
    for (const dx of [-200, 200]) {
      const box = await settledValue("the margin handle's box", () => handle.boundingBox());
      if (box === null) throw new Error("no margin handle");
      const x = box.x + box.width / 2;
      const y = Math.max(box.y, 0) + 200;
      const before = await handle.getAttribute("aria-valuenow");
      await browser.startTracing(page, {
        categories: ["devtools.timeline", "disabled-by-default-devtools.timeline"],
      });
      await page.mouse.move(x, y);
      await page.mouse.down();
      await page.mouse.move(x + dx, y, { steps: 40 });
      await page.mouse.up();
      const trace = JSON.parse((await browser.stopTracing()).toString()) as {
        traceEvents: { name: string; args?: Record<string, unknown> }[];
      };
      await expect(handle).not.toHaveAttribute("aria-valuenow", before ?? "");
      let restyled = 0;
      let largest = 0;
      for (const event of trace.traceEvents) {
        if (event.name !== "UpdateLayoutTree") continue;
        const count = event.args?.elementCount;
        if (typeof count !== "number") continue;
        restyled += count;
        largest = Math.max(largest, count);
      }
      const drag = `a drag of ${dx}px on a page of ${elements} elements`;
      if (restyled >= elements) problems.push(`${drag} restyled ${restyled} elements in all`);
      if (largest >= elements / 10) problems.push(`${drag}: one recalculation visited ${largest}`);
    }
    expect(problems).toEqual([]);
  } finally {
    await alice.close();
  }
});

test("the iPhone Conversation fits controls and keeps the composer above the review panel @phone @phone-only", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Phone conversation" });
  for (let index = 0; index < 10; index += 1) {
    await createComment(issue.key, { body: `Phone turn ${index}` }, agent);
  }

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(turn(page, "Phone turn 9")).toBeVisible();
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)
    ).toBe(true);

    const controls = page.locator(
      '[aria-label="Conversation"] button, [aria-label="Conversation"] textarea, [aria-label="Conversation"] input'
    );
    await expect(
      page
        .getByRole("list", { name: "Conversation turns" })
        .locator(":scope > li")
        .filter({ hasText: /Phone turn \d/ })
    ).toHaveCount(10);
    await expect(page.getByRole("form", { name: "Comment composer" })).toBeVisible();
    const measured = await controls.evaluateAll((elements) =>
      elements.map((element, index) => ({
        height: (element.closest("label") ?? element).getBoundingClientRect().height,
        index,
        opacity: Number(getComputedStyle(element).opacity),
      }))
    );
    for (const { height, index, opacity } of measured) {
      if (opacity === 0) {
        continue;
      }
      expect(height, `Conversation control ${index} is a touch target`).toBeGreaterThanOrEqual(44);
    }
    const lastTurn = turn(page, "Phone turn 9");
    await lastTurn.hover();
    const pinBox = await lastTurn.getByRole("button", { name: "Pin" }).boundingBox();
    expect(pinBox).not.toBeNull();
    expect(pinBox?.height ?? 0).toBeGreaterThanOrEqual(44);

    const message = page.getByRole("textbox", { name: "Comment" });
    await message.focus();
    const composer = page.getByRole("form", { name: "Comment composer" });
    const reviewPanelButton = page.getByRole("button", { name: /Open review panel/ });
    const positions = [0, await page.evaluate(() => document.documentElement.scrollHeight)];
    for (const position of positions) {
      await page.evaluate((top) => window.scrollTo(0, top), position);
      const [composerBox, reviewBox, viewportHeight] = await Promise.all([
        composer.boundingBox(),
        reviewPanelButton.boundingBox(),
        page.evaluate(() => window.innerHeight),
      ]);
      expect(composerBox).not.toBeNull();
      expect(composerBox?.y ?? -1).toBeGreaterThanOrEqual(0);
      expect((composerBox?.y ?? 0) + (composerBox?.height ?? 0)).toBeLessThanOrEqual(
        viewportHeight
      );
      expect(reviewBox).not.toBeNull();
      expect((composerBox?.y ?? 0) + (composerBox?.height ?? 0)).toBeLessThanOrEqual(
        reviewBox?.y ?? 0
      );
    }

    const screenshot = testInfo.outputPath("conversation-phone.png");
    await page.screenshot({ path: screenshot, fullPage: true });
    await testInfo.attach("conversation phone", { contentType: "image/png", path: screenshot });
  } finally {
    await alice.close();
  }
});

test("a long session title never widens the Activity list past its column @phone", async ({
  browser,
}, testInfo) => {
  const sessionId = "e2e-long-title-session";
  const longTitle =
    "Reviewing PR #1478 LEGION-67 conversation family visual polish pass at 390px and 1280px";
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Long author labels" });
  await createIssueArtifact(
    issue.key,
    { content: "# Sketch\n", name: "Transcript sketch" },
    { actor: { id: sessionId, kind: "session" }, as: "agent" }
  );
  await setLiveSessions([{ session_id: sessionId, title: longTitle }]);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    const width = testInfo.project.name === "chromium" ? 1280 : 390;
    if (testInfo.project.name === "chromium") {
      await page.setViewportSize({ height: 900, width });
    }
    await page.goto(`/issues/${issue.key}/activity`);
    const lines = page.getByRole("list", { name: "Issue activity" });
    await expect(lines).toBeVisible();
    const activity = lines.getByRole("listitem").filter({ hasText: "Transcript sketch" });
    await expect(activity).toContainText("Reviewing PR #1478");

    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(
      width
    );
    const overflow = await lines.evaluate((node) => ({
      client: (node.parentElement ?? node).clientWidth,
      scroll: node.scrollWidth,
    }));
    expect(overflow.scroll).toBeLessThanOrEqual(overflow.client);

    const authorBox = await activity.locator("span[title]").first().boundingBox();
    const timeBox = await activity.locator("time").first().boundingBox();
    expect(authorBox).not.toBeNull();
    expect(timeBox).not.toBeNull();
    expect(Math.abs((timeBox?.y ?? 0) - (authorBox?.y ?? 0))).toBeLessThanOrEqual(2);
  } finally {
    await context.close();
  }
});

test("the filter opens on All in a fresh context and ignores the settings an older build stored", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Filter buckets" });
  const answered = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }], question: "Ship the answered ask?" },
    agent
  );
  await answerAsk(answered.id, { expected_edited_at: null, selected: ["Ship"] }, { login: "bob" });
  const retracted = await createAsk(issue.key, { question: "Ship the retracted ask?" }, agent);
  await resolveAsk(
    retracted.id,
    { kind: "retracted", reason: "A newer question supersedes this one." },
    agent
  );
  const resolved = await createComment(issue.key, { body: "A resolved thread." }, agent);
  await resolveComment(resolved.id);
  await createComment(issue.key, { body: "An open thread." }, agent);

  const expectEverythingListed = async (page: Page) => {
    await expect(conversationFilter(page, "All")).toHaveAttribute("aria-pressed", "true");
    await expect(page.locator(`[data-turn="ask:${answered.id}"]`)).toHaveCount(1);
    await expect(page.locator(`[data-turn="ask:${retracted.id}"]`)).toHaveCount(1);
    await expect(page.locator(`[data-turn="comment:${resolved.id}"]`)).toHaveCount(1);
  };

  const fresh = await asUser(browser, "alice");
  try {
    const page = await fresh.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await expectEverythingListed(page);

    await conversationFilter(page, "Open").click();
    await expect(page.locator(`[data-turn="ask:${answered.id}"]`)).toHaveCount(0);
    await expect(page.locator(`[data-turn="ask:${retracted.id}"]`)).toHaveCount(0);
    await expect(page.locator(`[data-turn="comment:${resolved.id}"]`)).toHaveCount(0);
    await conversationFilter(page, "All").click();
    await expectEverythingListed(page);
  } finally {
    await fresh.close();
  }

  const stored = await asUser(browser, "alice");
  try {
    await stored.addInitScript(() => {
      window.localStorage.setItem("dispatch.conversation.showActivity", "false");
      window.localStorage.setItem("dispatch.conversation.showRetracted", "false");
    });
    const page = await stored.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await expectEverythingListed(page);
  } finally {
    await stored.close();
  }
});

test("a closed ask older than 200 events is listed under Closed with no paging", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "No window" });
  const oldest = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }], question: "The oldest conversation?" },
    agent
  );
  await answerAsk(oldest.id, { expected_edited_at: null, selected: ["Ship"] }, { login: "bob" });
  for (let index = 0; index < 205; index += 1) {
    await createComment(issue.key, { body: `Burying message ${index}` }, agent);
  }
  expect((await getIssue(issue.key)).last_seq).toBeGreaterThan(200);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(page.getByRole("button", { name: "Load older" })).toHaveCount(0);
    await conversationFilter(page, "Closed").click();
    const card = page.locator(`[data-turn="ask:${oldest.id}"]`);
    await expect(card).toHaveCount(1);
    await expect(card).toContainText("The oldest conversation?");
    await expect(page.getByRole("button", { name: "Load older" })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("the Conversation draws one card per conversation and no event row", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Review this specification.",
    title: "One card per conversation",
  });
  const answered = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }], question: "Ship it?" },
    agent
  );
  await answerAsk(answered.id, { expected_edited_at: null, selected: ["Ship"] }, { login: "bob" });
  const retracted = await createAsk(issue.key, { question: "Withdrawn question?" }, agent);
  await resolveAsk(retracted.id, { kind: "retracted", reason: "Superseded." }, agent);
  const resolved = await createComment(issue.key, { body: "A resolved thread." }, agent);
  await resolveComment(resolved.id);
  const open = await createComment(issue.key, { body: "An open thread." }, agent);
  const message = await createComment(issue.key, { body: "A message thread." }, agent);
  await patchIssue(issue.key, { status: "in_progress" });
  await claimIssue(issue.key, agent);
  await createIssueArtifact(issue.key, { content: "# Note\n", name: "note.md" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const cards = page
      .getByRole("list", { name: "Conversation turns" })
      .locator(":scope > li[data-turn]");
    await expect(cards).toHaveCount(5);
    expect(
      (await cards.evaluateAll((items) => items.map((item) => item.getAttribute("data-turn"))))
        .slice()
        .sort()
    ).toEqual(
      [
        `ask:${answered.id}`,
        `ask:${retracted.id}`,
        `comment:${resolved.id}`,
        `comment:${open.id}`,
        `comment:${message.id}`,
      ].sort()
    );
    await expect(page.locator('[data-kind="activity"]')).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

async function expandedCommentCard(page: Page, commentID: string): Promise<Locator> {
  const card = page.locator(`[data-turn="comment:${commentID}"]`);
  await card.getByRole("button", { name: "Expand thread" }).click();
  await expect(card.getByRole("list", { name: "Replies" })).toBeVisible();
  return card;
}

async function commentReplyBlock(root: string, replyID: string) {
  const { replies } = await getComment(root);
  return (replies ?? []).find((reply) => reply.id === replyID)?.reply_block;
}

test("a reply quotes the passage it names", async ({ browser }) => {
  await setLiveSessions([{ session_id: agent.actor.id, title: "Planner (e2e)" }]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Quoted passages" });
  const comment = await createComment(issue.key, { body: "Alpha first.\n\nBeta second." });
  const commentReply = await replyToCommentBlock(
    issue.key,
    comment.id,
    "b2",
    { body: "On the comment's second paragraph." },
    agent
  );
  expect(commentReply.reply_block).toMatchObject({
    block_id: "b2",
    node: `comment/${comment.id}#b2`,
    removed: false,
    text: "Beta second.",
  });
  const message = await createComment(issue.key, { body: "Gamma first.\n\nDelta second." }, agent);
  const messageReply = await replyToCommentBlock(
    issue.key,
    message.id,
    "b2",
    { body: "On the message's second paragraph." },
    bob
  );
  const thread = await getComment(message.id);
  expect(
    (thread.replies ?? []).find((reply) => reply.id === messageReply.id)?.reply_block
  ).toMatchObject({
    block_id: "b2",
    node: `comment/${message.id}#b2`,
    removed: false,
    text: "Delta second.",
  });
  const messageBlocks = await getCommentBlocks(message.id);
  expect(messageBlocks.indexed).toBe(true);
  expect((messageBlocks.blocks ?? []).map(({ id, text }) => ({ id, text }))).toEqual([
    { id: "b1", text: "Gamma first." },
    { id: "b2", text: "Delta second." },
  ]);
  const commentBlocks = await getCommentBlocks(comment.id);
  expect(commentBlocks.indexed).toBe(true);
  expect((commentBlocks.blocks ?? []).map(({ id, text }) => ({ id, text }))).toEqual([
    { id: "b1", text: "Alpha first." },
    { id: "b2", text: "Beta second." },
  ]);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);

    const messageCard = page.locator(`[data-turn="comment:${message.id}"]`);
    const messageQuote = threadReply(
      page,
      await openedTurnThread(page, messageCard),
      "On the message's second paragraph."
    );
    await expect(messageQuote).toContainText("Replying to Planner (e2e)'s passage — Delta second.");
    await expect(messageQuote).not.toContainText("Gamma first.");

    const card = await expandedCommentCard(page, comment.id);
    const commentQuote = threadReply(page, card, "On the comment's second paragraph.");
    await expect(commentQuote).toContainText("Replying to alice's passage — Beta second.");
    await expect(commentQuote).not.toContainText("Alpha first.");

    await editComment(comment.id, { body: "Alpha first." });
    expect(await commentReplyBlock(comment.id, commentReply.id)).toMatchObject({
      block_id: "b2",
      removed: true,
      text: "Beta second.",
    });
    await expect(commentQuote).toContainText(
      "Replying to alice's passage · edited — This passage was removed."
    );
    await expect(commentQuote).not.toContainText("Beta second.");
  } finally {
    await alice.close();
  }
});

test("the editor keeps a cited passage's id through move, reword, split, delete and restore", async ({
  browser,
}) => {
  await setLiveSessions([{ session_id: agent.actor.id, title: "Planner (e2e)" }]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Edited passages" });
  const body = "Alpha first.\n\nBeta second.\n\nGamma third.";
  const comment = await createComment(issue.key, { body });
  const reply = await replyToCommentBlock(
    issue.key,
    comment.id,
    "b2",
    { body: "Citing the second paragraph." },
    agent
  );
  expect(reply.reply_block).toMatchObject({ block_id: "b2", text: "Beta second." });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const card = await expandedCommentCard(page, comment.id);
    const quote = threadReply(page, card, "Citing the second paragraph.");
    await expect(quote).toContainText("Replying to alice's passage — Beta second.");
    const field = card.getByLabel("Edit comment");
    const select = (start: number, end: number) =>
      field.evaluate(
        (element: HTMLTextAreaElement, [from, to]) => {
          element.focus();
          element.setSelectionRange(from, to);
        },
        [start, end] as const
      );

    const saveEdit = async (change: () => Promise<void>, edited: string) => {
      const bodyRead = page.waitForResponse(
        (response) =>
          response.request().method() === "GET" &&
          response.url().endsWith(`/api/v2/comments/${comment.id}/body`)
      );
      await card.getByRole("button", { exact: true, name: "Edit" }).click();
      const read = await bodyRead;
      expect(read.ok() || read.status() === 304).toBe(true);
      await change();
      await expect(field).toHaveValue(edited);
      const saved = page.waitForResponse(
        (response) =>
          response.request().method() === "PUT" &&
          response.url().endsWith(`/api/v2/comments/${comment.id}/body`)
      );
      await card.getByRole("button", { name: "Save" }).click();
      const response = await saved;
      expect(response.ok()).toBe(true);
      await expect(field).toHaveCount(0);
      const sent = response.request().postDataJSON() as {
        blocks?: { from: number; id: string }[];
        body: string;
      };
      expect(sent.body).toBe(edited);
      return sent.blocks;
    };
    const expectBlocks = async (
      blocks: readonly { id: string; text: string }[],
      cited: { removed: boolean; text: string }
    ) => {
      const read = await getCommentBlocks(comment.id);
      expect((read.blocks ?? []).map(({ id, text }) => ({ id, text }))).toEqual(blocks);
      expect(await commentReplyBlock(comment.id, reply.id)).toMatchObject({
        block_id: "b2",
        node: `comment/${comment.id}#b2`,
        ...cited,
      });
      await expect(quote).toContainText(
        `Replying to alice's passage · edited — ${cited.removed ? "This passage was removed." : cited.text}`
      );
    };

    const moved = "Alpha first.\n\nGamma third.\n\nBeta second.";
    const movedCarried = await saveEdit(async () => {
      const cut = "\n\nBeta second.";
      await select(body.indexOf(cut), body.indexOf(cut) + cut.length);
      await field.press("Control+X");
      await expect(field).toHaveValue("Alpha first.\n\nGamma third.");
      await select(moved.length - cut.length, moved.length - cut.length);
      await field.press("Control+V");
    }, moved);
    expect(movedCarried).toContainEqual({ from: moved.indexOf("Beta second."), id: "b2" });
    await expectBlocks(
      [
        { id: "b1", text: "Alpha first." },
        { id: "b3", text: "Gamma third." },
        { id: "b2", text: "Beta second." },
      ],
      { removed: false, text: "Beta second." }
    );

    const reworded = `${moved} Then more.`;
    const rewordedCarried = await saveEdit(async () => {
      await select(moved.length, moved.length);
      await field.pressSequentially(" Then more.");
    }, reworded);
    expect(rewordedCarried).toContainEqual({ from: reworded.indexOf("Beta second."), id: "b2" });
    await expectBlocks(
      [
        { id: "b1", text: "Alpha first." },
        { id: "b3", text: "Gamma third." },
        { id: "b2", text: "Beta second. Then more." },
      ],
      { removed: false, text: "Beta second. Then more." }
    );

    const split = "Alpha first.\n\nGamma third.\n\nBeta second.\n\nThen more.";
    const splitCarried = await saveEdit(async () => {
      const space = reworded.indexOf(" Then more.");
      await select(space, space + 1);
      await field.press("Enter");
      await field.press("Enter");
    }, split);
    expect(splitCarried).toContainEqual({ from: split.indexOf("Beta second."), id: "b2" });
    await expectBlocks(
      [
        { id: "b1", text: "Alpha first." },
        { id: "b3", text: "Gamma third." },
        { id: "b2", text: "Beta second." },
        { id: "b4", text: "Then more." },
      ],
      { removed: false, text: "Beta second." }
    );

    const deleted = "Alpha first.\n\nGamma third.\n\nThen more.";
    const deletedCarried = await saveEdit(async () => {
      const start = split.indexOf("Beta second.");
      await select(start, start + "Beta second.\n\n".length);
      await field.press("Backspace");
    }, deleted);
    expect(deletedCarried?.map((block) => block.id)).not.toContain("b2");
    await expectBlocks(
      [
        { id: "b1", text: "Alpha first." },
        { id: "b3", text: "Gamma third." },
        { id: "b4", text: "Then more." },
      ],
      { removed: true, text: "Beta second." }
    );

    await saveEdit(async () => {
      const start = deleted.indexOf("Then more.");
      await select(start, start);
      await field.pressSequentially("Beta second.");
      await field.press("Enter");
      await field.press("Enter");
    }, split);
    await expectBlocks(
      [
        { id: "b1", text: "Alpha first." },
        { id: "b3", text: "Gamma third." },
        { id: "b2", text: "Beta second." },
        { id: "b4", text: "Then more." },
      ],
      { removed: false, text: "Beta second." }
    );
  } finally {
    await alice.close();
  }
});

test("the editor keeps a cited passage's id when its whole text is typed over", async ({
  browser,
}) => {
  await setLiveSessions([{ session_id: agent.actor.id, title: "Planner (e2e)" }]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Retyped passage" });
  const body = "Alpha first.\n\nBeta second.\n\nGamma third.";
  const comment = await createComment(issue.key, { body });
  const reply = await replyToCommentBlock(
    issue.key,
    comment.id,
    "b2",
    { body: "Citing the second paragraph." },
    agent
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const card = await expandedCommentCard(page, comment.id);
    const quote = threadReply(page, card, "Citing the second paragraph.");
    const bodyRead = page.waitForResponse(
      (response) =>
        response.request().method() === "GET" &&
        response.url().endsWith(`/api/v2/comments/${comment.id}/body`)
    );
    await card.getByRole("button", { exact: true, name: "Edit" }).click();
    const opened = await bodyRead;
    expect(opened.ok() || opened.status() === 304).toBe(true);
    const field = card.getByLabel("Edit comment");
    const start = body.indexOf("Beta second.");
    await field.evaluate(
      (element: HTMLTextAreaElement, [from, to]) => {
        element.focus();
        element.setSelectionRange(from, to);
      },
      [start, start + "Beta second.".length] as const
    );
    await field.pressSequentially("Other words entirely.");
    const retyped = "Alpha first.\n\nOther words entirely.\n\nGamma third.";
    await expect(field).toHaveValue(retyped);
    const saved = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        response.url().endsWith(`/api/v2/comments/${comment.id}/body`)
    );
    await card.getByRole("button", { name: "Save" }).click();
    expect((await saved).ok()).toBe(true);

    const read = await getCommentBlocks(comment.id);
    expect((read.blocks ?? []).map(({ id, text }) => ({ id, text }))).toEqual([
      { id: "b1", text: "Alpha first." },
      { id: "b2", text: "Other words entirely." },
      { id: "b3", text: "Gamma third." },
    ]);
    expect(await commentReplyBlock(comment.id, reply.id)).toMatchObject({
      block_id: "b2",
      removed: false,
      text: "Other words entirely.",
    });
    await expect(quote).toContainText(
      "Replying to alice's passage · edited — Other words entirely."
    );
  } finally {
    await alice.close();
  }
});

test("clearing a conversation's New mark moves no card @phone", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The port closes early.",
    title: "New mark layout",
  });
  await createComment(issue.key, { body: "A message card" }, agent);
  await createComment(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "early" },
      body: "A suggestion card",
      suggestion: { replace_with: "at noon" },
    },
    agent
  );
  await createAsk(issue.key, { question: "An ask card" }, agent);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const { held } = await holdFirstRequest(page, /\/api\/v1\/me\/issues\/[^/]+\/state$/);
    await page.goto(`/issues/${issue.key}/conversation`);

    const turns = page.getByRole("list", { name: "Conversation turns" });
    const marks = turns.getByText("New", { exact: true });
    await expect(marks).toHaveCount(3);
    const controls = turns
      .locator(":is(a, button):visible")
      .filter({ hasNot: page.getByText("New", { exact: true }) });
    const drawn = (found: Locator) =>
      found.evaluateAll((elements) =>
        elements.map((element) => {
          const { height, width, x, y } = element.getBoundingClientRect();
          const name = element.getAttribute("aria-label") ?? element.textContent ?? "";
          return { height, name: name.trim(), width, x, y };
        })
      );
    const viewport = page.viewportSize();
    const scrolled = await page.evaluate(() => window.scrollY);
    for (const width of [1440, 390]) {
      await page.setViewportSize({ height: 900, width });
      for (const font of [16, 32]) {
        await setDefaultFont(page, font);
        await expect(turns.getByRole("button", { name: "Reject suggestion" })).toBeVisible();
        const shown = await drawn(marks);
        const pressable = await drawn(controls);
        expectNoneOf(
          shown.flatMap((mark) => pressable.map((control) => ({ control, mark }))),
          {
            amongAtLeast: 3 * 8,
            are: ({ control, mark }) => !boxesApart(mark, control),
            matched: "New marks that lie over a control",
            measured: `New marks, each against each control of the conversation, at ${width} px in a font of ${font} px`,
          }
        );
      }
    }
    await setDefaultFont(page, 16);
    if (viewport !== null) await page.setViewportSize(viewport);
    await page.evaluate((top) => window.scrollTo(0, top), scrolled);
    const boxes = () =>
      turns.evaluate((list) => {
        const origin = list.getBoundingClientRect().top;
        return [...list.querySelectorAll(":scope > li")].map((card) => {
          const box = card.getBoundingClientRect();
          return {
            height: Math.round(box.height),
            top: Math.round(box.top - origin),
            turn: card.getAttribute("data-turn") ?? "",
          };
        });
      });
    const before = await boxes();
    expect(before.map((card) => card.turn.split(":")[0]).sort()).toEqual([
      "ask",
      "comment",
      "comment",
    ]);

    await (await held).continue();
    await expect(marks).toHaveCount(0);
    const after = await boxes();
    expectNoneOf(
      after.map((card, at) => ({ now: card, was: before[at] })),
      {
        amongAtLeast: 3,
        are: ({ now, was }) =>
          was === undefined ||
          now.top !== was.top ||
          now.height !== was.height ||
          now.turn !== was.turn,
        matched: "cards the mark clearing moved, resized or replaced",
        measured: "cards of the conversation, each against where it stood before the mark went",
      }
    );
  } finally {
    await alice.close();
  }
});
