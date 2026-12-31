/** @stack real the server decides what the one Inbox read answers for each waiting_on and what
 *  its counts are; the rows' requests are counted off the browser's own network */

import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  getInbox,
  markThreadRead,
  patchIssue,
  requestApproval,
} from "./api";
import { resizeTo } from "./frames";
import { inboxPane, readingView, selectRow } from "./inbox-pane";
import { decisionBlock } from "./inbox-reading-pane";
import {
  agentRowId,
  asSession,
  holdReadMarks,
  replyRowId,
  seedAgentThread,
  seedAskThread,
  seedCommentThread,
  sidebarInbox,
  THREAD_SESSION,
} from "./inbox-threads";
import { openInboxDrawer } from "./pick-writes";
import { sql } from "./psql";
import { expect, type Locator, type Page, test } from "./test";
import { expectLoadSettled, watchTraffic } from "./traffic";
import { asUser } from "./users";

const REPLACED = [
  /\/api\/v1\/inbox(\?|$)/,
  /\/api\/v1\/me\/replies\?(.*&)?state=inbox(&|$)/,
  /\/api\/v1\/me\/replies\?(.*&)?limit=1(&|$)/,
  /\/me\/asks\/waiting-count/,
];
const ONE_READ = /\/api\/v2\/me\/inbox(\?|$)/;

const SHELL_POLLS = [/^\/api\/v1\/agents\/states(\?|$)/, /^\/api\/v1\/credential-requests(\?|$)/];

interface Seeded {
  readonly question: string;
  readonly questionIssue: string;
  readonly questionReply: string;
  readonly decision: string;
  readonly approval: string;
  readonly bobs: string;
  readonly carols: string;
  readonly answeredThread: string;
  readonly closedThread: string;
  readonly mention: string;
  readonly agent: string;
  readonly otherIssue: string;
}

async function seed(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const hers = await createIssue({ project: "CORE", title: "Alice's rollout" }, { login: "alice" });
  const question = await createAsk(hers.key, { question: "Which rollout flag?" }, asSession());
  const questionReply = "The flag the canary used last week.";
  await createComment(hers.key, { ask_id: question.id, body: questionReply }, asSession());
  const blocked = await createIssue(
    {
      project: "CORE",
      spec: [
        "# Order",
        "",
        ...decisionBlock("order-one", "Which service moves first?", ["Ledger", "Mirror"]),
      ].join("\n"),
      title: "Rollout order",
    },
    { login: "alice" }
  );
  const runbook = await createIssue(
    { project: "CORE", spec: "# Runbook\n\nThe draft.\n", title: "Runbook" },
    { login: "alice" }
  );
  const approval = await requestApproval(
    runbook.primary_artifact_id,
    { summary: "The draft." },
    asSession()
  );
  const his = await createIssue({ project: "CORE", title: "Bob's migration" }, { login: "bob" });
  const bobs = await createAsk(his.key, { question: "Drop the legacy column?" }, asSession());
  const theirs = await createIssue({ project: "CORE", title: "Carol's audit" }, { login: "carol" });
  const carols = await createAsk(theirs.key, { question: "Keep the audit log?" }, asSession());
  const answeredThread = await seedAskThread(hers.key, "Ship on Friday?", "Shipped.");
  const closing = await createIssue({ project: "CORE", title: "Clock fix" }, { login: "alice" });
  const closedThread = await seedCommentThread(closing.key, "Fix the clock test.", "On it.");
  await patchIssue(closing.key, { status: "done" });
  await createComment(closing.key, { body: "Green now.", reply_to: closedThread }, asSession());
  const mentioned = await createIssue(
    { project: "CORE", title: "Bob's question" },
    { login: "bob" }
  );
  const mention = await createComment(
    mentioned.key,
    { body: "[@Alice](dispatch://person/alice), can you check this?" },
    { login: "bob" }
  );
  await sql(`
    insert into user_threads
      (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id)
    select 'alice', c.id, 'comment', 'CORE', c.issue_key,
           c.created_at - interval '1 microsecond', c.created_at, c.id
    from comments c where c.id = '${mention.id}'
    on conflict (login, thread_id) do nothing
  `);
  const agent = await seedAgentThread({ body: "Status of the rollout?", replies: ["Green."] });
  const other = await createIssue({ project: "CORE", title: "A quiet page" }, { login: "carol" });
  await expect
    .poll(async () => {
      const asks = await getInbox();
      return {
        approval: asks.some((ask) => ask.kind === "approval"),
        decision: asks.some((ask) => ask.block_id != null),
      };
    })
    .toEqual({ approval: true, decision: true });
  const asks = await getInbox();
  const decision = asks.find((ask) => ask.block_id != null && ask.issue_key === blocked.key);
  if (decision === undefined) throw new Error("the decision block's ask was not indexed");
  return {
    agent,
    answeredThread,
    approval: approval.approval.ask_id ?? "",
    bobs: bobs.id,
    carols: carols.id,
    closedThread,
    decision: decision.id,
    mention: mention.id,
    otherIssue: other.key,
    question: question.id,
    questionIssue: hers.key,
    questionReply,
  };
}

async function railNumber(page: Page): Promise<number | undefined> {
  const name = (await sidebarInbox(page).textContent()) ?? "";
  const digits = name.replace(/\D/g, "");
  return digits === "" ? undefined : Number(digits);
}

function rowOf(page: Page, id: string) {
  return page.locator(`[data-inbox-row="${id}"]`);
}

function answerBoxes(card: Locator): Promise<Record<string, readonly number[]>> {
  return card.evaluate((root) => {
    const controls = root.querySelector("[data-ask-box-controls]");
    if (controls === null) throw new Error("the card drew no answer controls");
    const drawn: Record<string, number[]> = {};
    for (const part of [
      ...root.querySelectorAll<HTMLElement>('textarea, [role="textbox"]'),
      ...controls.querySelectorAll<HTMLElement>("button"),
    ]) {
      const box = part.getBoundingClientRect();
      if (part.closest("[data-ask-reaches]") !== null || box.width === 0) continue;
      const name = part.getAttribute("aria-label") ?? part.textContent?.trim() ?? part.tagName;
      let key = name;
      for (let seen = 2; key in drawn; seen++) key = `${name} ${seen}`;
      drawn[key] = [box.left, box.top, box.width, box.height].map(
        (side) => Math.round(side * 10) / 10
      );
    }
    return drawn;
  });
}

test("a cold load of the Inbox sends the one read alone, and the rail draws its number", async ({
  browser,
}) => {
  test.skip(test.info().project.name === "iphone", "the rail is the desktop's");
  const seeded = await seed();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 950, width: 1440 });
    await holdReadMarks(page);
    const traffic = watchTraffic(page);
    const sent = traffic.gets;
    const answered = page.waitForResponse((response) => ONE_READ.test(response.url()));
    await page.goto("/");
    const answer = (await (await answered).json()) as { counts: { needs_you: number } };
    await expect(rowOf(page, seeded.question)).toBeVisible();
    await expect.poll(() => railNumber(page)).toBe(answer.counts.needs_you);
    await expectLoadSettled(traffic);
    expect(sent.filter((path) => ONE_READ.test(path))).toEqual([
      expect.not.stringMatching(/shape=counts/),
    ]);
    expect(sent.filter((path) => REPLACED.some((replaced) => replaced.test(path)))).toEqual([]);

    traffic.reset();
    await page
      .getByRole("navigation", { name: "Navigation" })
      .getByRole("link", { name: /^Agents/ })
      .click();
    await expect(page).toHaveURL(/\/agents$/);
    await expectLoadSettled(traffic);
    expect(sent.filter((path) => ONE_READ.test(path))).toEqual([]);
    expect(await railNumber(page)).toBe(answer.counts.needs_you);
  } finally {
    await context.close();
  }
});

test("the drawer opened on an issue page reads the list once and draws its number from it", async ({
  browser,
}) => {
  test.skip(test.info().project.name === "iphone", "the drawer opens from the desktop's rail");
  const seeded = await seed();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 950, width: 1440 });
    await holdReadMarks(page);
    await page.goto(`/issues/${seeded.otherIssue}`);
    await expect.poll(() => railNumber(page)).not.toBeUndefined();
    const traffic = watchTraffic(page);
    const sent = traffic.gets;
    const answered = page.waitForResponse((response) => ONE_READ.test(response.url()));
    await openInboxDrawer(page);
    const answer = (await (await answered).json()) as { counts: { needs_you: number } };
    await expect(
      page.getByTestId(`ask-${seeded.question}`).or(rowOf(page, seeded.question)).first()
    ).toBeVisible();
    await expectLoadSettled(traffic);
    expect(sent.filter((path) => ONE_READ.test(path))).toEqual([
      expect.not.stringMatching(/shape=counts/),
    ]);
    expect(sent.filter((path) => REPLACED.some((replaced) => replaced.test(path)))).toEqual([]);
    expect(await railNumber(page)).toBe(answer.counts.needs_you);
  } finally {
    await context.close();
  }
});

test("the rows and the six Type views are the page's own, the mention and the closed issue's thread among the threads", async ({
  browser,
}) => {
  const seeded = await seed();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto("/");
    for (const id of [seeded.question, seeded.decision, seeded.approval]) {
      await expect(rowOf(page, id)).toHaveCount(1);
    }
    for (const id of [seeded.answeredThread, seeded.closedThread, seeded.mention]) {
      await expect(rowOf(page, replyRowId(id))).toHaveCount(1);
    }
    await expect(rowOf(page, agentRowId(seeded.agent))).toHaveCount(1);
    await expect(rowOf(page, seeded.bobs)).toHaveCount(0);
    await expect(rowOf(page, seeded.carols)).toHaveCount(0);

    const threads = [
      replyRowId(seeded.closedThread),
      replyRowId(seeded.mention),
      agentRowId(seeded.agent),
    ];
    const notThreads = [seeded.question, replyRowId(seeded.answeredThread)];
    const views: readonly [string, readonly string[], readonly string[]][] = [
      ["question", [seeded.question, replyRowId(seeded.answeredThread)], [seeded.decision]],
      ["decision", [seeded.decision], [seeded.question]],
      ["approval", [seeded.approval], [seeded.question]],
      ["comment", threads, notThreads],
      ["message", threads, notThreads],
      ["agent", threads, notThreads],
    ];
    for (const [type, listed, unlisted] of views) {
      await page.goto(`/?type=${type}`);
      for (const id of listed) await expect(rowOf(page, id), `${type} lists ${id}`).toHaveCount(1);
      for (const id of unlisted)
        await expect(rowOf(page, id), `${type} leaves out ${id}`).toHaveCount(0);
    }
  } finally {
    await context.close();
  }
});

test("Assignee maps onto waiting_on: one person, two people and Everyone, and the number stays", async ({
  browser,
}) => {
  test.skip(test.info().project.name === "iphone", "the rail is the desktop's");
  const seeded = await seed();
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 950, width: 1440 });
    await holdReadMarks(page);
    const traffic = watchTraffic(page);
    const sent = traffic.gets;
    await page.goto("/");
    await expect(rowOf(page, seeded.question)).toHaveCount(1);
    await expect.poll(() => railNumber(page)).not.toBeUndefined();
    const number = await railNumber(page);
    const ownThreads = [replyRowId(seeded.closedThread), agentRowId(seeded.agent)];

    traffic.reset();
    await page.goto("/?assignee=bob");
    await expect(rowOf(page, seeded.bobs)).toHaveCount(1);
    for (const id of [seeded.question, seeded.carols, ...ownThreads]) {
      await expect(rowOf(page, id)).toHaveCount(0);
    }
    await expectLoadSettled(traffic);
    expect(sent.filter((path) => ONE_READ.test(path))).toEqual([
      expect.stringContaining("waiting_on=bob"),
    ]);
    expect(await railNumber(page)).toBe(number);

    traffic.reset();
    await page.goto("/?assignee=bob&assignee=carol");
    await expect(rowOf(page, seeded.bobs)).toHaveCount(1);
    await expect(rowOf(page, seeded.carols)).toHaveCount(1);
    for (const id of [seeded.question, seeded.decision, seeded.approval, ...ownThreads]) {
      await expect(rowOf(page, id)).toHaveCount(0);
    }
    await expectLoadSettled(traffic);
    expect(sent.filter((path) => ONE_READ.test(path))).toEqual([
      expect.stringContaining("waiting_on=anyone"),
    ]);
    expect(await railNumber(page)).toBe(number);

    await page.goto("/?assignee=everyone");
    for (const id of [
      seeded.question,
      seeded.decision,
      seeded.approval,
      seeded.bobs,
      seeded.carols,
      ...ownThreads,
    ]) {
      await expect(rowOf(page, id)).toHaveCount(1);
    }
    expect(await railNumber(page)).toBe(number);
  } finally {
    await context.close();
  }
});

async function expectOpenedCardCounted(page: Page): Promise<void> {
  const item = new URL(page.url()).searchParams.get("item") ?? "";
  const id = item.slice(item.indexOf(":") + 1);
  const card = inboxPane(page)
    .locator(`[data-ask-card="${id}"], [data-inbox-thread-card="${id}"]`)
    .first();
  await expect(card, `the card of ${item}`).toBeVisible();
  await page.evaluate(() => {
    const ran = Promise.withResolvers<void>();
    requestAnimationFrame(() =>
      requestAnimationFrame(() => {
        const { port1, port2 } = new MessageChannel();
        port1.onmessage = () => {
          port1.close();
          ran.resolve();
        };
        port2.postMessage(null);
      })
    );
    return ran.promise;
  });
  const reaches = card.locator("[data-ask-reaches]");
  if ((await reaches.count()) > 0) {
    await expect(reaches.first(), `the Reaches of ${item}`).toHaveText(/^Reaches \d+$/);
  }
}

// SLOW(>=2s): the shared seed and an ask with no reply, then the ask opened, its issue's subscribers held, left and opened again, then the ask with no reply opened.
test("opening an ask draws its whole thread from the list's answer and reads its issue's subscribers and, as someone else replied after the reader, that thread's mark, each once though it opens again; an ask with no reply from someone else reads its issue's subscribers alone; and nothing moves when Reaches comes @phone", async ({
  browser,
}) => {
  const seeded = await seed();
  const quietIssue = await createIssue(
    { project: "CORE", title: "Alice's canary" },
    { login: "alice" }
  );
  const quiet = await createAsk(quietIssue.key, { question: "Which canary window?" }, asSession());
  const phone = test.info().project.name === "iphone";
  const context = await asUser(
    browser,
    "alice",
    phone ? {} : { viewport: { height: 950, width: 1440 } }
  );
  try {
    const page = await context.newPage();
    await holdReadMarks(page);
    const subscribers = `/api/v1/issues/${seeded.questionIssue}/subscribers`;
    const subscribersHeld = Promise.withResolvers<void>();
    const subscriberReads: (string | null)[] = [];
    await page.route(
      (url) => url.pathname === subscribers,
      async (route) => {
        const item = new URL(page.url()).searchParams.get("item");
        subscriberReads.push(item);
        if (phone && item === seeded.question) await subscribersHeld.promise;
        await route.fallback();
      }
    );
    const traffic = watchTraffic(page);
    await page.goto("/");
    const row = rowOf(page, seeded.question);
    await expect(row).toHaveCount(1);
    await expectLoadSettled(traffic);
    if (phone) {
      traffic.reset();
      await row.tap();
    } else {
      await page.locator("body").click({ position: { x: 1, y: 1 } });
      for (let step = 0; step < 20 && !page.url().includes(`item=${seeded.question}`); step++) {
        await expectLoadSettled(traffic);
        traffic.reset();
        const before = page.url();
        await page.keyboard.press("j");
        await expect.poll(() => page.url()).not.toBe(before);
        await expectOpenedCardCounted(page);
      }
      expect(page.url()).toContain(`item=${seeded.question}`);
    }
    const card = page.getByTestId(`ask-${seeded.question}`);
    await expect(card.getByText("Which rollout flag?", { exact: true })).toBeVisible();
    await expect(card.getByText(seeded.questionReply)).toBeVisible();
    const reaches = card.locator("[data-ask-reaches]");
    const counted = /^Reaches \d+$/;
    if (phone) {
      await expect
        .poll(() => subscriberReads, {
          message: "the reads of the subscribers, each by the item open when it went out",
        })
        .toEqual([seeded.question]);
      await expect(reaches, "Reaches while the subscribers are unread").not.toHaveText(/Reaches/);
      const drawnHeld = await answerBoxes(card);
      subscribersHeld.resolve();
      await expect(reaches, "Reaches once the subscribers are read").toHaveText(counted);
      await page.evaluate(() => {
        const frames = Promise.withResolvers<void>();
        requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
        return frames.promise;
      });
      const drawnCounted = await answerBoxes(card);
      console.log(
        "answer boxes before and after Reaches",
        JSON.stringify({ counted: drawnCounted, held: drawnHeld })
      );
      expect(Object.keys(drawnCounted), "what the answer's line draws").toEqual(
        Object.keys(drawnHeld)
      );
      expect(
        Object.keys(drawnHeld).filter((part) =>
          drawnHeld[part]?.some((at, side) => Math.abs(at - (drawnCounted[part]?.[side] ?? at)) > 1)
        ),
        `what moves more than 1 px when Reaches comes: ${JSON.stringify({ drawnCounted, drawnHeld })}`
      ).toEqual([]);
    } else {
      expect(
        subscriberReads,
        "the reads of the subscribers, each by the item open when it went out: one, by the answered thread of the same issue that `j` may open first, or by the question"
      ).toEqual([
        expect.stringMatching(
          new RegExp(`^(${replyRowId(seeded.answeredThread)}|${seeded.question})$`)
        ),
      ]);
      await expect(reaches, "Reaches from the subscribers read for that thread").toHaveText(
        counted
      );
    }
    await expectLoadSettled(traffic);
    const reads = traffic.gets.filter((path) => !SHELL_POLLS.some((poll) => poll.test(path)));
    const mark = `/api/v2/me/marks/thread/${seeded.question}`;
    expect(
      reads.filter((path) => path !== subscribers && path !== mark),
      "the opening's reads but its issue's subscribers and its thread's mark"
    ).toEqual([]);
    expect(
      reads.filter((path) => path === subscribers).length,
      "the opening's reads of its issue's subscribers"
    ).toBeLessThanOrEqual(1);
    expect(
      reads.filter((path) => path === mark),
      "the opening's reads of its thread's mark, as someone else replied after the reader"
    ).toEqual([mark]);

    traffic.reset();
    if (phone) {
      await page.getByRole("button", { name: "Back to the Inbox list" }).click();
      await expect(row).toBeVisible();
    } else {
      await rowOf(page, seeded.decision).locator("time").first().click();
      await expect
        .poll(() => new URL(page.url()).searchParams.get("item"), { message: "the ask left" })
        .toBe(seeded.decision);
    }
    await expectLoadSettled(traffic);
    traffic.reset();
    const age = row.locator("time").first();
    await (phone ? age.tap() : age.click());
    await expect
      .poll(() => new URL(page.url()).searchParams.get("item"), { message: "the ask opened again" })
      .toBe(seeded.question);
    await expect(card.getByText("Which rollout flag?", { exact: true })).toBeVisible();
    await expect(reaches, "Reaches on opening the ask again").toHaveText(counted);
    await expectLoadSettled(traffic);
    expect(
      traffic.gets.filter((path) => !SHELL_POLLS.some((poll) => poll.test(path))),
      "the reads of opening the ask again"
    ).toEqual([]);
    expect(subscriberReads, "the reads of the subscribers in all").toHaveLength(1);

    traffic.reset();
    if (phone) {
      await page.getByRole("button", { name: "Back to the Inbox list" }).click();
      await rowOf(page, quiet.id).tap();
    } else {
      await rowOf(page, quiet.id).locator("time").first().click();
    }
    await expect
      .poll(() => new URL(page.url()).searchParams.get("item"), {
        message: "the ask with no reply opened",
      })
      .toBe(quiet.id);
    await expect(
      page.getByTestId(`ask-${quiet.id}`).getByText("Which canary window?", { exact: true })
    ).toBeVisible();
    await expectLoadSettled(traffic);
    expect(
      traffic.gets
        .filter((path) => !SHELL_POLLS.some((poll) => poll.test(path)))
        .filter((path) => path !== `/api/v1/issues/${quietIssue.key}/subscribers`),
      "the reads of opening an ask with no reply from someone else: its issue's subscribers alone"
    ).toEqual([]);
  } finally {
    await context.close();
  }
});

async function askWithReplies(
  title: string,
  question: string,
  replies: readonly string[],
  readThrough: number
): Promise<{ id: string; replies: readonly string[] }> {
  const issue = await createIssue({ project: "LATE", title }, { login: "alice" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question },
    asSession()
  );
  await createComment(
    issue.key,
    { ask_id: ask.id, body: "Which comes first?" },
    { login: "alice" }
  );
  const written: { created_at: string }[] = [];
  for (const body of replies) {
    written.push(await createComment(issue.key, { ask_id: ask.id, body }, asSession()));
  }
  const through = written[readThrough - 1]?.created_at;
  if (through === undefined) throw new Error("the read mark names no reply");
  await markThreadRead(ask.id, through);
  return { id: ask.id, replies };
}

const UNREAD_MARKS = "[data-reply-unread], [data-inbox-thread-unread], [data-foot-line-unread]";

// SLOW(>=2s): an ask with no reply and two asks with replies seeded, the first one's mark held while it is used and while the second opens.
test("while an ask's thread mark is read, its question and replies are drawn and take an answer; the late mark marks nothing on the ask opened next; the list reads no mark, and each ask's mark is read once", async ({
  browser,
}) => {
  await createProject({ key: "LATE", name: "Late" }, { login: "alice" });
  const quietIssue = await createIssue({ project: "LATE", title: "Rack plan" }, { login: "alice" });
  const quiet = await createAsk(quietIssue.key, { question: "Which rack?" }, asSession());
  const first = await askWithReplies(
    "Ledger hold",
    "Hold the ledger?",
    ["The mirror is behind.", "It caught up at noon."],
    1
  );
  const second = await askWithReplies(
    "Mirror move",
    "Move the mirror?",
    ["The rack is free.", "The cables are in."],
    2
  );
  const context = await asUser(browser, "alice", { viewport: { height: 900, width: 1440 } });
  try {
    const page = await context.newPage();
    await holdReadMarks(page);
    const markOf = (id: string) => `/api/v2/me/marks/thread/${id}`;
    const markReads: string[] = [];
    const firstAsked = Promise.withResolvers<void>();
    const firstHeld = Promise.withResolvers<void>();
    await page.route(
      (url) => url.pathname.startsWith("/api/v2/me/marks/thread/"),
      async (route) => {
        const path = new URL(route.request().url()).pathname;
        if (route.request().method() === "GET") markReads.push(path);
        if (path === markOf(first.id)) {
          firstAsked.resolve();
          await firstHeld.promise;
        }
        await route.fallback();
      }
    );
    const traffic = watchTraffic(page);
    await page.goto(`/?${new URLSearchParams({ item: quiet.id })}`);
    await expect(
      inboxPane(page).locator(`[data-ask-card="${quiet.id}"]`).getByText("Which rack?", {
        exact: true,
      })
    ).toBeVisible();
    await expect(rowOf(page, first.id)).toHaveCount(1);
    await expect(rowOf(page, second.id)).toHaveCount(1);
    await expectLoadSettled(traffic);
    expect(
      markReads,
      "the reads of thread marks by the list and by the open ask with no reply"
    ).toEqual([]);

    const pane = inboxPane(page);
    await selectRow(page, first.id);
    await firstAsked.promise;
    const firstCard = pane.locator(`[data-ask-card="${first.id}"]`);
    await expect(firstCard.getByText("Hold the ledger?", { exact: true })).toBeVisible();
    await expect(firstCard.locator("[data-held-foot]")).toContainText("It caught up at noon.");
    await firstCard.getByRole("radio", { name: "Ship" }).check();
    await expect(firstCard.getByRole("radio", { name: "Ship" })).toBeChecked();
    await expect(
      firstCard.getByRole("button", { exact: true, name: "Answer" }),
      "Answer takes a press while the mark is read"
    ).not.toHaveAttribute("aria-disabled", "true");
    await expect(pane.locator(UNREAD_MARKS), "no unread mark before the mark is read").toHaveCount(
      0
    );

    await selectRow(page, second.id);
    const secondCard = pane.locator(`[data-ask-card="${second.id}"]`);
    await expect(secondCard.getByText("Move the mirror?", { exact: true })).toBeVisible();
    await page.evaluate((marks) => {
      const paneNode = document.querySelector('[data-testid="inbox-pane"]');
      if (paneNode === null) throw new Error("the pane is not drawn");
      const look = () => {
        if (paneNode.querySelector(marks) !== null) document.body.dataset.sawUnread = "";
      };
      new MutationObserver(look).observe(paneNode, {
        attributes: true,
        childList: true,
        subtree: true,
      });
      look();
    }, UNREAD_MARKS);
    const late = page.waitForResponse((response) =>
      new URL(response.url()).pathname.endsWith(markOf(first.id))
    );
    firstHeld.resolve();
    await late;
    await expectLoadSettled(traffic);
    await page.evaluate(() => {
      const frames = Promise.withResolvers<void>();
      requestAnimationFrame(() => requestAnimationFrame(() => frames.resolve()));
      return frames.promise;
    });
    await expect(secondCard).toBeVisible();
    await expect(
      pane.locator(UNREAD_MARKS),
      "the first ask's late mark marks nothing on the second"
    ).toHaveCount(0);
    await expect(
      page.locator("body"),
      "the first ask's late mark marks nothing on the second, not even for a moment"
    ).not.toHaveAttribute("data-saw-unread");

    await selectRow(page, first.id);
    await expect(
      firstCard.locator(UNREAD_MARKS).first(),
      "the first ask's reply after its mark shows as unread"
    ).toBeVisible();
    await expectLoadSettled(traffic);
    expect([...markReads].sort(), "each ask's mark, read once").toEqual(
      [markOf(first.id), markOf(second.id)].sort()
    );
  } finally {
    await context.close();
  }
});

const FOLDING_PHONE = {
  folded: { height: 844, width: 390 },
  unfolded: { height: 1000, width: 820 },
} as const;
const LATE_LOSS_MS = 1_500;

// SLOW(>=2s): an open item that is lost late shows only after a pause, once for each size it opens at.
test("on a folding phone the Inbox opens with the one read unfolded and folded, and folding or unfolding keeps the opened item with no failed read @phone", async ({
  browser,
}) => {
  const seeded = await seed();
  const phone = test.info().project.name === "iphone";
  const sizes = phone ? (["folded", "unfolded"] as const) : (["unfolded", "folded"] as const);
  for (const [opened, moved] of [sizes, [sizes[1], sizes[0]]] as const) {
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const failed: string[] = [];
      page.on("response", (response) => {
        if (new URL(response.url()).pathname.startsWith("/api/") && response.status() >= 400) {
          failed.push(`${response.status()} ${response.url()}`);
        }
      });
      page.on("requestfailed", (request) => {
        if (new URL(request.url()).pathname.startsWith("/api/")) {
          failed.push(`${request.failure()?.errorText} ${request.url()}`);
        }
      });
      await page.setViewportSize(FOLDING_PHONE[opened]);
      await holdReadMarks(page);
      const traffic = watchTraffic(page);
      await page.goto("/");
      const row = rowOf(page, seeded.question);
      await expect(row, `${opened}: the list`).toBeVisible();
      await expect(page.locator("[data-inbox-phone-bar] h1"), `${opened}: the number`).toHaveText(
        "Inbox 7"
      );
      await expectLoadSettled(traffic);
      expect(
        traffic.gets.filter((path) => ONE_READ.test(path)),
        `${opened}: the cold load's reads of the Inbox`
      ).toEqual([expect.not.stringMatching(/shape=counts/)]);
      expect(
        traffic.gets.filter((path) => REPLACED.some((replaced) => replaced.test(path)))
      ).toEqual([]);

      const age = row.locator("time").first();
      await (phone ? age.tap() : age.click());
      const card = page.getByTestId(`ask-${seeded.question}`);
      await expect(card.getByText("Which rollout flag?", { exact: true })).toBeVisible();
      await expectLoadSettled(traffic);
      traffic.reset();
      let loads = 0;
      page.on("load", () => {
        loads += 1;
      });
      for (const size of [opened, moved, opened]) {
        await resizeTo(page, FOLDING_PHONE[size]);
        await expect(readingView(page), `${size}: the opened item`).toHaveAttribute(
          "data-inbox-reading-row",
          seeded.question
        );
        await expect(
          card.getByText("Which rollout flag?", { exact: true }),
          `${size}: the opened item's question`
        ).toBeVisible();
        await expect(
          card.getByText(seeded.questionReply),
          `${size}: the opened item's reply`
        ).toBeVisible();
        await expect
          .poll(() => new URL(page.url()).searchParams.get("item"), {
            message: `${size}: the address`,
          })
          .toBe(seeded.question);
      }
      const after = `${opened}, then ${moved} and back`;
      await page.waitForTimeout(LATE_LOSS_MS);
      await expect(readingView(page), `${after}, a moment later: the opened item`).toHaveAttribute(
        "data-inbox-reading-row",
        seeded.question
      );
      await expect(
        card.getByText(seeded.questionReply),
        `${after}, a moment later: the opened item's reply`
      ).toBeVisible();
      await expectLoadSettled(traffic);
      expect(failed, `${after}: the failed reads`).toEqual([]);
      expect(loads, `${after}: the page's loads since the item opened`).toBe(0);
      expect(
        traffic.gets.filter(
          (path) => ONE_READ.test(path) || REPLACED.some((replaced) => replaced.test(path))
        ),
        `${after}: the reads of the Inbox since the item opened`
      ).toEqual([]);
      await page.getByRole("button", { name: "Back to the Inbox list" }).click();
      await expect(
        page.locator("[data-inbox-phone-bar] h1"),
        `${after}: the number back on the list`
      ).toHaveText("Inbox 7");
    } finally {
      await context.close();
    }
  }
});
