/** @stack real the server decides what the one Inbox read answers for each waiting_on and what
 *  its counts are; the rows' requests are counted off the browser's own network */

/**
 * The Inbox page, its drawer and the Inbox number read one read, `GET /api/v2/me/inbox`
 * (dispatch://INFRA-1152, plan task t-b1-page; check c-b1-page). A cold load of the Inbox sends
 * exactly that read and none of the reads it replaces; the drawer reads it once and takes its
 * number from it; leaving the Inbox sends no count read until an event. The rows, the Type
 * views and the Assignee filter are the ones the page drew before, and opening an ask draws its
 * whole thread from the list's answer with no request.
 */

import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  getInbox,
  patchIssue,
  requestApproval,
} from "./api";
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
import { expect, type Page, test } from "./test";
import { expectLoadSettled, watchTraffic } from "./traffic";
import { asUser } from "./users";

/** The reads the one read replaces, none of which the page may send: the asks read, the Inbox's
 *  threads read (`state=inbox`), the unread count's one-row page (`limit=1`) and the ask count.
 *  An owner's unread set (`?issue=…&limit=200`), which a thread card reads, is no such read. */
const REPLACED = [
  /\/api\/v1\/inbox(\?|$)/,
  /\/api\/v1\/me\/replies\?(.*&)?state=inbox(&|$)/,
  /\/api\/v1\/me\/replies\?(.*&)?limit=1(&|$)/,
  /\/me\/asks\/waiting-count/,
];
const ONE_READ = /\/api\/v2\/me\/inbox(\?|$)/;

/** Two reads of the shell that a row can catch while it waits for the page to go quiet, neither a
 *  read of the ask or its thread. The credential requests poll ticks every 15 s on its own clock.
 *  The agent registry's states read (`AgentRegistryPoller`) polls only while a reader of an
 *  agent's state is mounted, and when it comes back on it reads at once if its last read is 15 s
 *  old or more (`staleTime: pollMs`): so opening an ask whose card draws the asking session's
 *  state reads that state again once the page has been open that long. `main` sends the same
 *  read. */
const SHELL_POLLS = [/^\/api\/v1\/agents\/states(\?|$)/, /^\/api\/v1\/credential-requests(\?|$)/];

interface Seeded {
  readonly question: string;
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

/** Every row kind the Inbox lists for alice, and two asks that wait on other people. CORE's
 *  default assignee is carol, so nothing lands on alice by default. */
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
  // A mention of alice by bob, written as the mention's own Inbox row (decision 6 of the plan):
  // the row a write that names a person inserts, unread from the mention.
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
    questionReply,
  };
}

/** The number on the rail's Inbox link, or undefined while it draws none. */
async function railNumber(page: Page): Promise<number | undefined> {
  const name = (await sidebarInbox(page).textContent()) ?? "";
  const digits = name.replace(/\D/g, "");
  return digits === "" ? undefined : Number(digits);
}

function rowOf(page: Page, id: string) {
  return page.locator(`[data-inbox-row="${id}"]`);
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
    // No read mark is written while the row loads, so no event of the reader's own moves the
    // number while the row measures the reads leaving the Inbox sends.
    await holdReadMarks(page);
    const traffic = watchTraffic(page);
    const sent = traffic.gets;
    const answered = page.waitForResponse((response) => ONE_READ.test(response.url()));
    await page.goto("/");
    const answer = (await (await answered).json()) as { counts: { needs_you: number } };
    await expect(rowOf(page, seeded.question)).toBeVisible();
    await expect.poll(() => railNumber(page)).toBe(answer.counts.needs_you);
    // Every read the page made until nothing was in flight for the suite's settled window
    // (`expectLoadSettled`): the one read once, and nothing it replaces.
    await expectLoadSettled(traffic);
    expect(sent.filter((path) => ONE_READ.test(path))).toEqual([
      expect.not.stringMatching(/shape=counts/),
    ]);
    expect(sent.filter((path) => REPLACED.some((replaced) => replaced.test(path)))).toEqual([]);

    // Leaving the Inbox: the number stays, and no count read goes out until an event moves it.
    traffic.reset();
    await page
      .getByRole("navigation", { name: "Navigation" })
      .getByRole("link", { name: /^Agents/ })
      .click();
    await expect(page).toHaveURL(/\/agents$/);
    // The Agents page's load has settled, so every read the way off the Inbox set off has gone.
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
    // The drawer draws each thread whole, and a thread on screen for a second is marked read, an
    // event of the reader's own that reads the list again; the row counts the reads the drawer's
    // opening sends, so no mark is written (`holdReadMarks`), as in the cold load's row.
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
    // Other people's asks are not the reader's own list.
    await expect(rowOf(page, seeded.bobs)).toHaveCount(0);
    await expect(rowOf(page, seeded.carols)).toHaveCount(0);

    const views: readonly [string, readonly string[], readonly string[]][] = [
      ["question", [seeded.question, replyRowId(seeded.answeredThread)], [seeded.decision]],
      ["decision", [seeded.decision], [seeded.question]],
      ["approval", [seeded.approval], [seeded.question]],
      ["comment", [replyRowId(seeded.closedThread), replyRowId(seeded.mention)], [seeded.question]],
      ["message", [], [seeded.question, replyRowId(seeded.closedThread)]],
      ["agent", [agentRowId(seeded.agent)], [seeded.question]],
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
    // No read mark is written while the row counts reads, so no event of the reader's own reads
    // anything meanwhile.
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
    // Every one read the choice sent, counts included, once the page has gone quiet: the list's
    // read for bob alone, and no count read beside it.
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

// The open is measured alone: the reads the step that opens the ask sends, with read marks held so
// no event of the reader's own refreshes anything meanwhile. On the way to the ask, `j` opens the
// rows before it, a thread row reading its thread as on `main`; those reads are not the ask's.
test("opening an ask draws its whole thread from the list's answer and sends no read @phone", async ({
  browser,
}) => {
  const seeded = await seed();
  const phone = test.info().project.name === "iphone";
  const context = await asUser(
    browser,
    "alice",
    phone ? {} : { viewport: { height: 950, width: 1440 } }
  );
  try {
    const page = await context.newPage();
    await holdReadMarks(page);
    const traffic = watchTraffic(page);
    await page.goto("/");
    const row = rowOf(page, seeded.question);
    await expect(row).toHaveCount(1);
    await expectLoadSettled(traffic);
    if (phone) {
      // A tap, with no hover before it.
      traffic.reset();
      await row.tap();
    } else {
      await page.locator("body").click({ position: { x: 1, y: 1 } });
      for (let step = 0; step < 20 && !page.url().includes(`item=${seeded.question}`); step++) {
        // What opening the row before set off has gone out before the count starts again.
        await expectLoadSettled(traffic);
        traffic.reset();
        await page.keyboard.press("j");
      }
      expect(page.url()).toContain(`item=${seeded.question}`);
    }
    const card = page.getByTestId(`ask-${seeded.question}`);
    await expect(card.getByText("Which rollout flag?")).toBeVisible();
    await expect(card.getByText(seeded.questionReply)).toBeVisible();
    // Opening the ask has settled: every read it set off has gone out, and none read the ask or
    // its thread; the registry's read of the asking session's state and a credential poll tick
    // are not the ask's reads (`SHELL_POLLS`).
    await expectLoadSettled(traffic);
    expect(traffic.gets.filter((path) => !SHELL_POLLS.some((poll) => poll.test(path)))).toEqual([]);
  } finally {
    await context.close();
  }
});
