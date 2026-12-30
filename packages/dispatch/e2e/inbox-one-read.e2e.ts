/** @stack real the server decides what the one Inbox read answers for each waiting_on and what
 *  its counts are; the rows' requests are counted off the browser's own network */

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
import { resizeTo } from "./frames";
import { readingView } from "./inbox-pane";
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
    questionReply,
  };
}

async function railNumber(page: Page, includeHidden = false): Promise<number | undefined> {
  const name = (await sidebarInbox(page, includeHidden).textContent()) ?? "";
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
    expect(await railNumber(page, true)).toBe(answer.counts.needs_you);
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
      }
      expect(page.url()).toContain(`item=${seeded.question}`);
    }
    const card = page.getByTestId(`ask-${seeded.question}`);
    await expect(card.getByText("Which rollout flag?", { exact: true })).toBeVisible();
    await expect(card.getByText(seeded.questionReply)).toBeVisible();
    await expectLoadSettled(traffic);
    expect(traffic.gets.filter((path) => !SHELL_POLLS.some((poll) => poll.test(path)))).toEqual([]);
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
        traffic.gets.filter((path) => ONE_READ.test(path)),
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
