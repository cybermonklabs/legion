/** @stack real replies, resolve and reopen, edits, retractions and suggestion accepts, all server
 *  writes */
import { MIN_REFETCH_INTERVAL_MS } from "../web/src/api/query-refresh";
import { plannerMention, plannerSession, setLiveSessions } from "./agents";
import {
  acceptSuggestion,
  createAsk,
  createComment,
  createIssue,
  createProject,
  deleteComment,
  getIssueEvents,
  listComments,
  resolveAsk,
  resolveComment,
} from "./api";
import { askBack } from "./ask-card";
import { conversationFilter, marginCard, openMarginCard, openSpec, threadCard } from "./editor";
import { inboxRow } from "./inbox-pane";
import { openView } from "./issue-views";
import { holdPosts, refusePosts, WRITE_REFUSED_TEXT } from "./sends";
import { expandedState } from "./settled";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const bobSession = {
  actor: { kind: "session" as const, id: "e2e-session-bob", origin: { tmux: "dispatch:1.3" } },
  as: "agent" as const,
};

const TOUCH_1440 = { hasTouch: true, viewport: { height: 900, width: 1440 } };
const WCAG_TEXT_SPACING =
  "* { letter-spacing: 0.12em !important; word-spacing: 0.16em !important; }";

async function expandedThread(page: Page, rootId: string): Promise<Locator> {
  const card = threadCard(page, rootId);
  const timelineThread = page.locator(`[data-turn="comment:${rootId}"]`);
  if ((await expandedState("the thread card", card)) === "shut") {
    await timelineThread.getByRole("button", { name: "Expand thread" }).click();
  }
  await expect(card).toHaveAttribute("aria-expanded", "true");
  return card;
}

async function tapped(page: Page, x: number, y: number): Promise<string> {
  const heard = await page.evaluateHandle(() => {
    const press = Promise.withResolvers<string>();
    document.addEventListener(
      "click",
      (event) => {
        event.preventDefault();
        event.stopPropagation();
        const control =
          event.target instanceof Element ? event.target.closest("a, button, textarea") : null;
        press.resolve(control?.textContent ?? "no control");
      },
      { capture: true, once: true }
    );
    return { pressed: press.promise };
  });
  await page.touchscreen.tap(x, y);
  return await heard.evaluate(({ pressed }) => pressed);
}

async function boxOf(each: Locator) {
  const box = await each.boundingBox();
  if (box === null) throw new Error("a control of the card is not drawn");
  return box;
}

async function tappedBeside(page: Page, name: Locator, link: Locator): Promise<string> {
  const [own, other] = [await boxOf(name), await boxOf(link)];
  const left = Math.max(own.x, other.x);
  const right = Math.min(own.x + own.width, other.x + other.width);
  expect(right, "the name and the link stand over one another").toBeGreaterThan(left);
  const below = other.y >= own.y + own.height;
  expect(below || other.y + other.height <= own.y, "each is on a line of its own").toBe(true);
  return await tapped(page, (left + right) / 2, below ? own.y + own.height - 2 : own.y + 2);
}

test("an ask is a thread: replies before and after answering, then a live agent reply", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Ship the change to production",
    title: "Threaded decision",
  });
  const ask = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "production" },
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: "Ship the **change**?",
    },
    bobSession
  );
  await expect
    .poll(
      async () => (await getIssueEvents(issue.key)).some((event) => event.type === "ask.opened"),
      { intervals: [50, 50, 100, 200, 500] }
    )
    .toBe(true);

  const alice = await asUser(browser, "alice");
  const alicePage = await alice.newPage();
  await alicePage.clock.install();
  await alicePage.goto(`/issues/${issue.key}`);
  await openView(alicePage, "Spec");

  const margin = alicePage.getByTestId("margin-sheet");
  const card = margin.getByTestId(`ask-${ask.id}`);
  await expect(card).toContainText("Ship the change?");
  await expect(card.locator("strong")).toHaveText("change");
  const thread = margin.getByTestId(`thread-${ask.id}`);

  await askBack(card, "Any blockers first?");
  await expect(thread.getByText("Any blockers first?")).toBeVisible();

  await card.getByRole("radio", { name: "Ship" }).check();
  await card.getByRole("button", { exact: true, name: "Answer" }).click();
  await expect(margin.getByText(/Answered by/)).toBeVisible();

  const threadAfterAnswer = margin.getByTestId(`thread-${ask.id}`);
  await expect(threadAfterAnswer.getByLabel("Reply")).toBeVisible();
  await threadAfterAnswer.getByLabel("Reply").fill("Shipping now.");
  await expect(threadAfterAnswer.getByRole("button", { name: "Reply" })).toBeEnabled();
  await threadAfterAnswer.getByRole("button", { name: "Reply" }).click();
  await expect(threadAfterAnswer.getByText("Shipping now.")).toBeVisible();

  const replies = threadAfterAnswer.locator("li");
  await expect(replies).toHaveCount(2);
  await expect(replies.nth(0)).toContainText("Any blockers first?");
  await expect(replies.nth(1)).toContainText("Shipping now.");
  await expect(margin.getByText(/Answered by/)).toBeVisible();

  await createComment(issue.key, { ask_id: ask.id, body: "Thanks, merging." }, bobSession);
  await alicePage.clock.fastForward(MIN_REFETCH_INTERVAL_MS);
  await expect(threadAfterAnswer.getByText("Thanks, merging.")).toBeVisible();
  await expect(replies).toHaveCount(2);
  await expect(replies.nth(0)).toContainText("Shipping now.");
  await expect(replies.nth(1)).toContainText("Thanks, merging.");
  await threadAfterAnswer.getByRole("button", { name: "Show 1 earlier reply" }).click();
  await expect(replies).toHaveCount(3);
  await expect(replies.nth(0)).toContainText("Any blockers first?");

  await alice.close();
});

test("an answered ask's thread keeps a reply typed before the card leaves Open asks", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Ship the change to production",
    title: "Reply across the move",
  });
  const ask = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "production" },
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: "Ship the change?",
    },
    bobSession
  );
  await expect
    .poll(async () =>
      (await getIssueEvents(issue.key)).some((event) => event.type === "ask.opened")
    )
    .toBe(true);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await openView(page, "Spec");
    const margin = page.getByTestId("margin-sheet");
    const card = margin.getByTestId(`ask-${ask.id}`);
    await expect(card).toContainText("Ship the change?");
    await expect(margin.getByRole("heading", { name: "Open asks" })).toBeVisible();

    const { promise: typed, resolve: releaseAsks } = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${issue.key}/asks`,
      async (route) => {
        await typed;
        await route.fallback();
      }
    );
    await card.getByRole("radio", { name: "Ship" }).check();
    await card.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect(margin.getByText(/Answered by/)).toBeVisible();
    await expect(margin.getByRole("heading", { name: "Open asks" })).toBeVisible();

    const thread = margin.getByTestId(`thread-${ask.id}`);
    await thread.getByLabel("Reply").fill("Shipping now.");
    releaseAsks();
    await expect(margin.getByRole("heading", { name: "Open asks" })).toHaveCount(0);
    await expect(thread.getByLabel("Reply")).toHaveValue("Shipping now.");
    await thread.getByRole("button", { name: "Reply" }).click();
    await expect(thread.getByText("Shipping now.")).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("a Conversation reply after an agent-authored reply targets the root without copying its anchor", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Keep this root visible.",
    title: "Root-only comment replies",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "Keep" },
    body: "Root comment.",
  });
  await createComment(issue.key, { body: "Agent reply.", reply_to: root.id }, bobSession);
  const alice = await asUser(browser, "alice");
  const submittedReplies: Record<string, unknown>[] = [];

  try {
    const page = await alice.newPage();
    page.on("request", (request) => {
      if (
        request.method() === "POST" &&
        request.url().endsWith(`/api/v1/issues/${issue.key}/comments`)
      ) {
        submittedReplies.push(request.postDataJSON() as Record<string, unknown>);
      }
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    const thread = await expandedThread(page, root.id);
    const composer = thread.getByRole("form", { name: "Comment composer" });
    await composer.getByRole("textbox", { name: "Reply" }).fill("Human thread reply.");
    await composer.getByRole("button", { name: "Send" }).click();
    await expect.poll(() => submittedReplies).toHaveLength(1);
    expect(submittedReplies[0]).toMatchObject({
      body: "Human thread reply.",
      reply_to: root.id,
    });
    expect(submittedReplies[0]).not.toHaveProperty("anchor");
    await expect
      .poll(() => listComments(issue.key))
      .toContainEqual(expect.objectContaining({ body: "Human thread reply.", reply_to: root.id }));
  } finally {
    await alice.close();
  }
});
// SLOW(>=2s): two browser contexts on one Conversation, and the resolve, reopen and edit the
test("resolve, reopen, then edit leaves one comment turn in its final state", async ({
  browser,
}) => {
  await createProject({ key: "THREAD", name: "Thread controls" });
  const issue = await createIssue({
    project: "THREAD",
    spec: "The quick brown fox",
    title: "Resolve and reopen",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Should this change?",
  });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/conversation`),
      bobPage.goto(`/issues/${issue.key}/conversation`),
    ]);
    const aliceThread = await expandedThread(alicePage, root.id);
    await aliceThread.getByRole("button", { name: "Resolve" }).click();
    await expect(alicePage.getByRole("dialog", { name: "Thread" })).toHaveCount(0);
    await expect(threadCard(alicePage, root.id)).toBeVisible();
    await expect(threadCard(bobPage, root.id)).toBeVisible();
    await conversationFilter(bobPage, "Open").click();
    await expect(threadCard(bobPage, root.id)).toHaveCount(0);
    await conversationFilter(bobPage, "Closed").click();

    const resolvedThread = await expandedThread(bobPage, root.id);
    await expect(resolvedThread).toContainText(/Resolved by alice/);
    await resolvedThread.getByRole("button", { name: "Reopen" }).click();
    await conversationFilter(bobPage, "All").click();
    await expect(alicePage.getByRole("dialog", { name: "Thread" })).toHaveCount(0);
    await expect(threadCard(alicePage, root.id)).toBeVisible();

    const reopenedThread = await expandedThread(alicePage, root.id);
    await reopenedThread.getByRole("button", { exact: true, name: "Edit" }).click();
    await reopenedThread.getByLabel("Edit comment").fill("Final comment state");
    await reopenedThread.getByRole("button", { name: "Save" }).click();
    await expect(reopenedThread).toContainText("Final comment state");
    await expect(
      alicePage
        .getByRole("list", { name: "Conversation turns" })
        .locator(':scope > li[data-turn^="comment:"]')
    ).toHaveCount(1);
    await expect(alicePage.getByText("resolved a comment on spec")).toHaveCount(0);
    await expect(alicePage.getByText("reopened a comment on spec")).toHaveCount(0);
    await expect(alicePage.getByText("edited a comment on spec")).toHaveCount(0);
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("only comment authors edit root and reply text in Conversation", async ({ browser }) => {
  await createProject({ key: "EDIT", name: "Comment edits" });
  const issue = await createIssue({
    project: "EDIT",
    spec: "The quick brown fox",
    title: "Edit a comment",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Original comment",
  });
  const reply = await createComment(issue.key, { body: "Original reply", reply_to: root.id });
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");

  try {
    const alicePage = await alice.newPage();
    const bobPage = await bob.newPage();
    await Promise.all([
      alicePage.goto(`/issues/${issue.key}/conversation`),
      bobPage.goto(`/issues/${issue.key}/conversation`),
    ]);
    const bobThread = await expandedThread(bobPage, root.id);
    await expect(bobThread.getByRole("button", { exact: true, name: "Edit" })).toHaveCount(0);

    const aliceThread = await expandedThread(alicePage, root.id);
    const editButtons = aliceThread.getByRole("button", { exact: true, name: "Edit" });
    await expect(editButtons).toHaveCount(2);
    await editButtons.first().click();
    await aliceThread.getByLabel("Edit comment").fill("Edited root");
    await aliceThread.getByRole("button", { name: "Save" }).click();
    await expect(aliceThread.getByLabel("Edit comment")).toHaveCount(0);
    await expect(editButtons).toHaveCount(2);
    await expect(aliceThread).toContainText("Edited root");
    await editButtons.last().click();
    await aliceThread.getByLabel("Edit comment").fill("Edited reply");
    await aliceThread.getByRole("button", { name: "Save" }).click();
    await expect(aliceThread.getByLabel("Edit comment")).toHaveCount(0);
    await expect(aliceThread).toContainText("Edited reply");

    await expect(bobThread).toContainText("Edited root");
    await expect(bobThread).toContainText("Edited reply");
    await expect(bobThread).toContainText("edited");
    await expect
      .poll(() => listComments(issue.key))
      .toContainEqual(expect.objectContaining({ id: reply.id, body: "Edited reply" }));
  } finally {
    await bob.close();
    await alice.close();
  }
});

// SLOW(>=2s): two threads, seeded with delivered mentions and a resolver, read in the Conversation
test("on a touch screen 1440 px wide, a tap on an agent's name over Resolve or Edit, or under Edit or Send again, takes the agent, not the link", async ({
  browser,
}) => {
  await setLiveSessions([plannerSession]);
  await createProject({ key: "TAP", name: "Taps on a card" });
  const issue = await createIssue({
    project: "TAP",
    spec: "The quick brown fox",
    title: "Tap an agent's name",
  });
  const asked = {
    body: `${plannerMention} read this.`,
    delivery: "btw" as const,
    mentions: [{ target: `session:${plannerSession.session_id}` }],
  };
  const root = await createComment(issue.key, {
    ...asked,
    anchor: { artifact: "spec", quote: "brown" },
  });
  await createComment(issue.key, { ...asked, reply_to: root.id });
  const settled = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "quick" },
    body: "Settled by an agent.",
  });
  await resolveComment(settled.id, {
    actor: {
      id: plannerSession.session_id,
      kind: "session",
      origin: { session_title: plannerSession.title },
    },
    as: "agent",
  });
  const alice = await asUser(browser, "alice", TOUCH_1440);

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const card = await expandedThread(page, root.id);
    const deliveries = card.getByRole("list", { name: "Mention deliveries" }).getByRole("listitem");
    const edits = card.getByRole("button", { exact: true, name: "Edit" });
    await expect(deliveries).toHaveCount(2);
    await expect(edits).toHaveCount(2);
    const resolve = card.getByRole("button", { exact: true, name: "Resolve" });
    for (const [delivery, link] of [
      [deliveries.first(), resolve],
      [deliveries.last(), edits.last()],
    ] as const) {
      const names = delivery.getByRole("link", { name: plannerSession.title });
      await expect(names, "the recipient, and who takes no Send").toHaveCount(2);
      const again = delivery.getByRole("button", { exact: true, name: "Send again as Send" });
      expect(await tappedBeside(page, names.first(), link)).toContain(plannerSession.title);
      expect(await tappedBeside(page, names.last(), again)).toContain(plannerSession.title);
    }

    const resolved = await expandedThread(page, settled.id);
    const resolver = resolved
      .getByText(/^Resolved by/)
      .getByRole("link", { name: plannerSession.title });
    expect(
      await tappedBeside(
        page,
        resolver,
        resolved.getByRole("button", { exact: true, name: "Edit" })
      )
    ).toContain(plannerSession.title);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): one folded thread in the Conversation, another in the document's margin
test("on a touch screen 1440 px wide, a tap on the line under a folded thread takes the agent or Reply, and a tap on the thread's text opens the thread", async ({
  browser,
}) => {
  await setLiveSessions([plannerSession]);
  await createProject({ key: "TAP", name: "Taps on a card" });
  const issue = await createIssue({
    project: "TAP",
    spec: "The quick brown fox",
    title: "Tap under a folded thread",
  });
  const planner = {
    actor: {
      id: plannerSession.session_id,
      kind: "session" as const,
      origin: { session_title: plannerSession.title },
    },
    as: "agent" as const,
  };
  const line = await createComment(
    issue.key,
    {
      body: `${plannerMention} take a look`,
      delivery: "btw",
      mentions: [{ target: `session:${plannerSession.session_id}` }],
    },
    planner
  );
  const quoted = await createComment(
    issue.key,
    { anchor: { artifact: "spec", quote: "brown" }, body: "Which brown is it?" },
    planner
  );
  const alice = await asUser(browser, "alice", TOUCH_1440);
  const keepReply = async (card: Locator) => {
    await card.getByRole("textbox", { name: "Reply" }).fill("On it.");
    await card.getByRole("button", { name: "Cancel reply" }).click();
    const kept = card.getByRole("status").filter({ hasText: " is kept. Press " });
    await expect(kept).toBeVisible();
    return kept.getByRole("link", { name: plannerSession.title });
  };

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const oneLine = threadCard(page, line.id);
    const text = oneLine.getByRole("button", { name: /take a look/ });
    const names = oneLine
      .getByRole("list", { name: "Mention deliveries" })
      .getByRole("link", { name: plannerSession.title });
    await expect(names, "the recipient, and who takes no Send").toHaveCount(2);
    const recipient = names.first();
    await expect(recipient).toBeVisible();
    const taken: Record<string, string> = {};
    taken.recipient = await tappedBeside(page, recipient, text);
    const author = await keepReply(await expandedThread(page, line.id));
    taken.author = await tappedBeside(page, author, text);

    await openSpec(page, issue.key, "The quick brown fox");
    const card = await openMarginCard(page, quoted.id);
    await keepReply(card);
    const reply = card.getByRole("button", { exact: true, name: "Reply" });
    const question = card.getByRole("button", { name: /Which brown is it/ });
    taken.reply = await tappedBeside(page, reply, question);
    taken.question = await tappedBeside(page, question, reply);
    expect(taken).toEqual({
      author: plannerSession.title,
      question: expect.stringContaining("Which brown is it?"),
      recipient: plannerSession.title,
      reply: "Reply",
    });
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an edit left open while its comment is deleted, on the document's own page
test("on a touch screen 1440 px wide, a tap 20 px from the middle of Copy my edit, Discard my edit or Resolve takes that link where wide-set text stacks them", async ({
  browser,
}) => {
  await createProject({ key: "TAP", name: "Taps on a card" });
  const issue = await createIssue({
    project: "TAP",
    spec: "The quick brown fox",
    title: "Tap a kept edit",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "On brown",
  });
  const alice = await asUser(browser, "alice", TOUCH_1440);

  try {
    const page = await alice.newPage();
    await page.addInitScript(() => {
      localStorage.setItem("dispatch.shell.margin-width:alice", "280");
    });
    await openSpec(page, issue.key, "The quick brown fox");
    await page.addStyleTag({ content: WCAG_TEXT_SPACING });
    const card = marginCard(page, root.id);
    await card.getByRole("button", { expanded: false }).click();
    await card.getByRole("button", { exact: true, name: "Edit" }).click();
    await card.getByLabel("Edit comment").fill("An edit nobody saved");
    await deleteComment(root.id);
    const stacked = ["Copy my edit", "Discard my edit", "Resolve"];
    let above = Number.NEGATIVE_INFINITY;
    for (const name of stacked) {
      const link = card.getByRole("button", { exact: true, name });
      await expect(link).toBeVisible();
      const box = await boxOf(link);
      expect(box.y, `${name} is on a line of its own`).toBeGreaterThan(above);
      above = box.y + box.height;
      for (const from of [-20, 20]) {
        expect(
          await tapped(page, box.x + 10, box.y + box.height / 2 + from),
          `a tap ${from} px from the middle of ${name}`
        ).toBe(name);
      }
    }
  } finally {
    await alice.close();
  }
});

test("an agent comment reply appears in the root Conversation thread", async ({ browser }) => {
  await createProject({ key: "AGENT", name: "Agent reply" });
  const issue = await createIssue({
    project: "AGENT",
    spec: "The quick brown fox",
    title: "Agent reply thread",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Human root comment",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await createComment(issue.key, { body: "Agent response", reply_to: root.id }, bobSession);

    const thread = await expandedThread(page, root.id);
    await expect(thread).toContainText("Agent response");
    await expect(thread.getByText("Agent response").locator("..")).toHaveCSS("margin-left", "0px");
  } finally {
    await alice.close();
  }
});

test("the phone Conversation opens a full-height thread view with its composer pinned at the bottom @phone @phone-only", async ({
  browser,
}) => {
  await createProject({ key: "PHONE", name: "Phone threads" });
  const issue = await createIssue({
    project: "PHONE",
    spec: "The quick brown fox",
    title: "Phone thread view",
  });
  const root = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Thread summary",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await page
      .locator(`[data-turn="comment:${root.id}"]`)
      .getByRole("button", { name: "Expand thread" })
      .click();
    const thread = page.getByRole("dialog", { name: "Thread" });
    await expect(thread).toBeVisible();
    const viewport = page.viewportSize();
    const composer = thread.getByRole("form", { name: "Comment composer" });
    await expect(composer).toBeVisible();
    const threadBox = await thread.boundingBox();
    const composerBox = await composer.boundingBox();
    if (viewport === null || threadBox === null || composerBox === null) {
      throw new Error("The phone thread view did not expose a measurable layout.");
    }
    expect(threadBox.height).toBeGreaterThanOrEqual(viewport.height * 0.8);
    expect(Math.abs(viewport.height - (composerBox.y + composerBox.height))).toBeLessThanOrEqual(8);
    await page.keyboard.press("Escape");
    await expect(thread).toHaveCount(0);
    await expect(page.locator(`[data-turn="comment:${root.id}"]`)).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(
      viewport.width
    );
  } finally {
    await alice.close();
  }
});
// SLOW(>=2s): two pages of one reader - the Inbox and the issue - an anchored ask seeded and
test("a session retraction leaves its reason on the card and removes the human's live inbox item", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Ship the change to production",
    title: "Retracted decision",
  });
  const ask = await createAsk(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "production" },
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: "Ship the change?",
    },
    bobSession
  );

  const alice = await asUser(browser, "alice");
  const inboxPage = await alice.newPage();
  await inboxPage.goto("/");
  await expect(inboxRow(inboxPage, ask.id)).toBeVisible();
  await expect(
    inboxPage.getByRole("button", { name: /^Asks waiting on you: 1 item/ })
  ).toBeVisible();

  const issuePage = await alice.newPage();
  await issuePage.goto(`/issues/${issue.key}`);
  await openView(issuePage, "Spec");
  const navigation = issuePage.getByRole("navigation", { name: "Navigation" });
  await expect(navigation.getByRole("link", { name: "Inbox" })).toContainText("1");
  await expect(navigation.locator('a[href="/projects/CORE"]')).toContainText("1");
  const margin = issuePage.getByTestId("margin-sheet");
  await expect(margin.getByTestId(`ask-${ask.id}`)).toBeVisible();

  await resolveAsk(
    ask.id,
    { kind: "retracted", reason: "A newer question supersedes this one." },
    bobSession
  );

  const blockedOnYou = inboxPage.getByRole("button", { exact: true, name: "Asks waiting on you" });
  await expect(blockedOnYou).toBeVisible();
  await expect(blockedOnYou).toHaveText("Asks waiting on you");
  await expect(inboxRow(inboxPage, ask.id)).toHaveCount(0);
  await expect(inboxPage.getByText("Nothing is waiting on you")).toBeVisible();
  await expect(margin.getByTestId(`ask-${ask.id}`)).toHaveCount(0);
  await margin.getByRole("button", { name: /^Resolved \(\d+\)$/ }).click();
  await expect(margin.getByTestId(`ask-${ask.id}`)).toContainText(
    "Retracted by session:e2e-sess… - A newer question supersedes this one."
  );
  await expect(
    margin.locator(`[data-margin-item="${ask.id}"]`).getByRole("textbox", { name: "Reply" })
  ).toBeVisible();
  await issuePage.screenshot({
    fullPage: true,
    path: testInfo.outputPath("ask-retraction-thread.png"),
  });
  await expect(issuePage.getByRole("heading", { exact: true, name: "Open asks" })).toHaveCount(0);

  await issuePage.getByRole("tab", { name: "Conversation" }).click();
  const conversation = issuePage.getByRole("region", { name: "Conversation" });
  const resolvedCard = conversation.getByTestId(`ask-${ask.id}`);
  await expect(resolvedCard).toHaveCount(1);
  await conversationFilter(issuePage, "Open").click();
  await expect(conversation.getByTestId(`ask-${ask.id}`)).toHaveCount(0);
  await conversationFilter(issuePage, "Closed").click();
  await expect(resolvedCard.getByTestId("ask-resolution-badge")).toHaveText("Retracted");
  await expect(resolvedCard).toContainText(
    "Retracted by session:e2e-sess… - A newer question supersedes this one."
  );

  await alice.close();
});

test("two suggestions on one block are each accepted from their collapsed card @phone", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "SUGG", name: "Suggestion cards" });
  const issue = await createIssue({
    project: "SUGG",
    spec: "The quick brown fox",
    title: "Accept from the card",
  });
  const first = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "quick" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "swift" },
  });
  const second = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Closer to the photo.",
    suggestion: { replace_with: "red" },
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const firstCard = threadCard(page, first.id);
    const secondCard = threadCard(page, second.id);
    await expect(firstCard).toHaveAttribute("aria-expanded", "false");
    await expect(secondCard).toHaveAttribute("aria-expanded", "false");
    await expect(firstCard.locator("del")).toHaveText("quick");
    await expect(firstCard.locator("ins")).toHaveText("swift");
    await expect(secondCard.locator("ins")).toHaveText("red");
    await expect(secondCard).toContainText("Closer to the photo.");
    for (const card of [firstCard, secondCard]) {
      for (const name of ["Accept suggestion", "Reject suggestion"]) {
        const button = card.getByRole("button", { name });
        await expect(button).toBeVisible();
        const bounds = await button.boundingBox();
        if (bounds === null) {
          throw new Error(`${name} has no bounds on a collapsed card.`);
        }
        expect(bounds.height).toBeGreaterThanOrEqual(testInfo.project.name === "iphone" ? 44 : 28);
      }
    }
    const [del, ins, note] = await Promise.all([
      secondCard.locator("del").boundingBox(),
      secondCard.locator("ins").boundingBox(),
      secondCard.getByText("Closer to the photo.").boundingBox(),
    ]);
    if (del === null || ins === null || note === null) {
      throw new Error("The collapsed suggestion preview has no measurable rows.");
    }
    expect(ins.y).toBeGreaterThanOrEqual(del.y + del.height);
    expect(note.y).toBeGreaterThanOrEqual(ins.y + ins.height);

    await firstCard.getByRole("button", { name: "Accept suggestion" }).click();
    await expect(firstCard.getByRole("button", { name: "Accept suggestion" })).toHaveCount(0);
    await expect(firstCard).toHaveCount(1);
    await expect(page.getByRole("dialog", { name: "Thread" })).toHaveCount(0);
    await expect(secondCard).toHaveAttribute("aria-expanded", "false");
    await secondCard.getByRole("button", { name: "Accept suggestion" }).click();
    await expect(secondCard.getByRole("button", { name: "Accept suggestion" })).toHaveCount(0);
    await expect(secondCard).toHaveCount(1);
    await conversationFilter(page, "Open").click();
    await expect(firstCard).toHaveCount(0);
    await expect(secondCard).toHaveCount(0);
    await conversationFilter(page, "Closed").click();
    await expect(firstCard).toHaveCount(1);
    await expect(secondCard).toHaveCount(1);
    await expect
      .poll(() =>
        listComments(issue.key, issue.primary_artifact_id).then((items) =>
          items.map((item) => item.suggestion?.accepted)
        )
      )
      .toEqual([true, true]);
  } finally {
    await alice.close();
  }
});

test("accepting a later suggestion over an earlier one's text leaves the earlier Conversation turn orphaned", async ({
  browser,
}) => {
  await createProject({ key: "SUGG", name: "Suggestion cards" });
  const issue = await createIssue({
    project: "SUGG",
    spec: "The quick brown fox",
    title: "Competing suggestions",
  });
  const earlier = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "fox" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "cat" },
  });
  const later = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown fox" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "brown dog" },
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    const laterCard = page
      .locator(`[data-turn="comment:${later.id}"]`)
      .getByTestId(`margin-comment-${later.id}`);
    await laterCard.getByRole("button", { name: "Accept suggestion" }).click();
    await expect(laterCard.getByRole("button", { name: "Accept suggestion" })).toHaveCount(0);
    await expect(laterCard).toHaveCount(1);
    await conversationFilter(page, "Open").click();
    await expect(laterCard).toHaveCount(0);
    await conversationFilter(page, "Closed").click();
    await expect(laterCard).toHaveCount(1);
    await conversationFilter(page, "All").click();
    await expect
      .poll(() =>
        listComments(issue.key, issue.primary_artifact_id).then(
          (items) => items.find((item) => item.id === earlier.id)?.anchor?.orphaned
        )
      )
      .toBe(true);
    const earlierTurn = page.locator(`[data-turn="comment:${earlier.id}"]`);
    await expect(earlierTurn).toContainText("Text changed.");
    await expect(earlierTurn.getByRole("button", { name: "Accept suggestion" })).toHaveCount(0);
    await expect(earlierTurn.getByRole("button", { name: "Reject suggestion" })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("an orphaned suggestion stays non-actionable through resolve and reopen", async ({
  browser,
}) => {
  await createProject({ key: "SUGG", name: "Suggestion cards" });
  const issue = await createIssue({
    project: "SUGG",
    spec: "The quick brown fox",
    title: "Competing suggestions",
  });
  const earlier = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "fox" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "cat" },
  });
  const later = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown fox" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "brown dog" },
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/conversation`);
    await page
      .locator(`[data-turn="comment:${later.id}"]`)
      .getByTestId(`margin-comment-${later.id}`)
      .getByRole("button", { name: "Accept suggestion" })
      .click();
    await expect
      .poll(() =>
        listComments(issue.key, issue.primary_artifact_id).then(
          (items) => items.find((item) => item.id === earlier.id)?.anchor?.orphaned
        )
      )
      .toBe(true);

    const expanded = await expandedThread(page, earlier.id);
    await expect(expanded.getByRole("button", { name: "Accept suggestion" })).toHaveCount(0);
    await expanded.getByRole("button", { name: "Resolve" }).click();
    await expect(page.getByRole("dialog", { name: "Thread" })).toHaveCount(0);
    await expect(threadCard(page, earlier.id)).toBeVisible();
    await conversationFilter(page, "Open").click();
    await expect(threadCard(page, earlier.id)).toHaveCount(0);
    await conversationFilter(page, "Closed").click();
    const resolved = await expandedThread(page, earlier.id);
    await expect(resolved).toContainText(/Resolved by alice/);
    await expect(resolved.getByRole("button", { name: "Accept suggestion" })).toHaveCount(0);
    await resolved.getByRole("button", { name: "Reopen" }).click();
    await conversationFilter(page, "All").click();
    await expect(
      page
        .locator(`[data-turn="comment:${earlier.id}"]`)
        .getByTestId(`margin-comment-${earlier.id}`)
    ).toContainText("Text changed.");
  } finally {
    await alice.close();
  }
});

test("a failed queued Conversation comment action keeps its thread and reply, clears later clicks and retries explicitly", async ({
  browser,
}) => {
  await createProject({ key: "QUEUE", name: "Queued comment actions" });
  const issue = await createIssue({
    project: "QUEUE",
    spec: "The quick brown fox",
    title: "Queued actions",
  });
  const first = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "quick" },
    body: "First action.",
  });
  const second = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "brown" },
    body: "Second action.",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    let resolveFirst: (() => void) | undefined;
    const firstResponse = new Promise<void>((resolve) => {
      resolveFirst = resolve;
    });
    let requests = 0;
    await page.route("**/api/v1/comments/*/resolve", async (route) => {
      requests += 1;
      if (requests === 1) {
        await firstResponse;
        await route.fulfill({ status: 400 });
        return;
      }
      await route.continue();
    });
    await page.goto(`/issues/${issue.key}/conversation`);
    const firstThread = await expandedThread(page, first.id);
    const secondThread = await expandedThread(page, second.id);
    const firstReply = firstThread.getByRole("textbox", { name: "Reply" });
    await firstReply.fill("Half a reply");
    await firstThread.getByRole("button", { name: "Resolve" }).click();
    await secondThread.getByRole("button", { name: "Resolve" }).click();
    resolveFirst?.();
    await expect(firstThread.getByText("Dispatch request failed (400)")).toBeVisible();
    await expect.poll(() => requests).toBe(1);
    await expect(firstReply).toHaveValue("Half a reply");
    await firstThread.getByRole("button", { name: "Retry" }).click();
    await expect.poll(() => requests).toBe(2);
    await expect(threadCard(page, first.id)).toHaveAttribute("aria-expanded", "false");
    await expect(threadCard(page, first.id)).toHaveCount(1);
    await expect(threadCard(page, second.id)).toBeVisible();
    await conversationFilter(page, "Open").click();
    await expect(threadCard(page, first.id)).toHaveCount(0);
    await expect(threadCard(page, second.id)).toBeVisible();
    await conversationFilter(page, "Closed").click();
    await expect(threadCard(page, first.id)).toBeVisible();
  } finally {
    await alice.close();
  }
});

async function seedSuggestion(
  title: string
): Promise<{ comments: string; issueKey: string; suggestionId: string }> {
  await createProject({ key: "SUGG", name: "Suggestion cards" });
  const issue = await createIssue({ project: "SUGG", spec: "The quick brown fox", title });
  const suggestion = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "fox" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "cat" },
  });
  return {
    comments: `**/api/v1/issues/${issue.key}/comments`,
    issueKey: issue.key,
    suggestionId: suggestion.id,
  };
}

test("a suggestion accepted while its thread's own reply is out keeps the reply's draft and refusal", async ({
  browser,
}) => {
  const { comments, issueKey, suggestionId } = await seedSuggestion("Accepted under a reply");
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/conversation`);
    const thread = await expandedThread(page, suggestionId);
    const form = thread.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const refuse = await refusePosts(page, comments);
    await field.fill("Reply under an accept");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await acceptSuggestion(suggestionId, { login: "bob" });
    await expect(thread.getByText(/^Accepted by bob/)).toBeVisible();
    await expect(thread.getByRole("button", { name: "Accept suggestion" })).toHaveCount(0);
    await expect(field).toHaveValue("Reply under an accept");

    refuse();
    await expect(form.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
    await expect(field).toHaveValue("Reply under an accept");
    await expect(field).toBeEnabled();

    await page.unroute(comments);
    await form.getByRole("button", { name: "Retry" }).click();
    await expect(thread.getByRole("list", { name: "Replies" })).toContainText(
      "Reply under an accept"
    );
    await expect(form).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("a reply out when its suggestion is accepted lands and leaves no composer behind", async ({
  browser,
}) => {
  const { comments, issueKey, suggestionId } = await seedSuggestion(
    "Accepted before a reply lands"
  );
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issueKey}/conversation`);
    const thread = await expandedThread(page, suggestionId);
    const form = thread.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Reply" });
    const send = await holdPosts(page, comments);
    await field.fill("Reply that lands after");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect(field).toBeDisabled();

    await acceptSuggestion(suggestionId, { login: "bob" });
    await expect(thread.getByText(/^Accepted by bob/)).toBeVisible();
    await expect(field).toHaveValue("Reply that lands after");

    send.release();
    await expect(thread.getByRole("list", { name: "Replies" })).toContainText(
      "Reply that lands after"
    );
    await expect(form).toHaveCount(0);
    expect(send.posts()).toBe(1);
  } finally {
    await alice.close();
  }
});
