/** @stack real a thread row's type is the server's ask_type, and Mark all read by type is a server write */
import { meInboxAsks } from "@legion/contracts/dispatch-api-constants";

import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  dismissInbox,
  getMeInbox,
  meInboxThreads,
  requestApproval,
  reviewArtifact,
  withOpenedAsk,
} from "./api";
import { controlRow } from "./filters";
import { typeFilterCount } from "./inbox-filter";
import { decisionBlock } from "./inbox-reading-pane";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAgentThread,
  seedAskThread,
  seedCommentThread,
  seedMessageThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { bandHeadings } from "./inbox-view";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * A thread row of the Inbox has the type of the item its thread starts from: the thread of an
 * answered question, of an approval request and of a decision block are a Question, an Approval
 * and a Decision; comment threads, issue messages and direct conversations with agents are all
 * Threads. The Type filter, its counts and the Type bands
 * follow the same type, in the Inbox and in the Dismissed view, and Mark all read under a Type
 * filter marks only the threads of the types it shows.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

const PROBE = { intervals: [50, 100, 200, 500] };

/** alice's thread of each starting item, by row id, each holding the session's unread reply. */
interface Seeded {
  readonly agent: string;
  readonly approval: string;
  readonly comment: string;
  readonly decision: string;
  readonly message: string;
  readonly question: string;
}

/** A question the session asked and alice answered, with the session's reply in its thread. */
async function seedQuestionThread(): Promise<string> {
  const issue = await createIssue({ project: "CORE", title: "Mirror window" });
  return replyRowId(
    await seedAskThread(issue.key, "Which window does the mirror replay?", "Noted.")
  );
}

/** An approval request the session made and alice approved, with the session's reply in its
 *  thread. */
async function seedApprovalThread(): Promise<string> {
  const issue = await createIssue({ project: "CORE", title: "Window spec" });
  const { ask } = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary: "The window draft." }, asSession())
  );
  await reviewArtifact(issue.primary_artifact_id, { state: "approved" }, { login: "alice" });
  await createComment(issue.key, { ask_id: ask.id, body: "Shipping the window." }, asSession());
  return replyRowId(ask.id);
}

/** A document's decision block alice answered, with the session's reply in its thread. */
async function seedDecisionThread(): Promise<string> {
  const issue = await createIssue({ project: "CORE", title: "Mirror order" });
  await createIssueArtifact(issue.key, {
    content: decisionBlock("mirror-order", "Which mirror ships first?", ["East", "West"]).join(
      "\n"
    ),
    name: "order.md",
  });
  let askId: string | undefined;
  await expect
    .poll(async () => {
      askId = meInboxAsks(await getMeInbox({ state: "inbox" })).find(
        (row) => row.block_id === "mirror-order"
      )?.id;
      return askId !== undefined;
    }, PROBE)
    .toBe(true);
  if (askId === undefined) throw new Error("the decision block opened no ask");
  await answerAsk(askId, { expected_edited_at: null, selected: ["East"] }, { login: "alice" });
  await createComment(issue.key, { ask_id: askId, body: "East first, then." }, asSession());
  return replyRowId(askId);
}

async function seedEveryThreadType(): Promise<Seeded> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const question = await seedQuestionThread();
  const approval = await seedApprovalThread();
  const decision = await seedDecisionThread();
  const commentIssue = await createIssue({ project: "CORE", title: "Audit clock" });
  const comment = replyRowId(
    await seedCommentThread(commentIssue.key, "Please fix the flaky clock test.", "Done.")
  );
  const messageIssue = await createIssue({ project: "CORE", title: "Build status" });
  const message = replyRowId(
    await seedMessageThread(messageIssue.key, "Where is the nightly build?", "On the mirror.")
  );
  const agent = agentRowId(
    await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] })
  );
  await expect.poll(async () => (await unreadThreads()).length, PROBE).toBe(6);
  return { agent, approval, comment, decision, message, question };
}

/** The row ids of alice's unread threads, sorted. */
async function unreadThreads(): Promise<string[]> {
  const page = await meInboxThreads({ state: "unread" });
  return (page.rows ?? [])
    .map((row) => (row.kind === "agent" ? agentRowId(row.thread_id) : replyRowId(row.thread_id)))
    .sort();
}

/** Each thread row's type as its icon names it and the Type filter's counts, and, where the list
 *  draws bands, the Type bands: the Dismissed view draws one list, newest dismissal first, under
 *  any grouping (`Inbox.tsx`, its `dismissed` layout). */
async function expectEachType(
  page: Page,
  seeded: Seeded,
  where: string,
  bands: boolean
): Promise<void> {
  const labels: readonly (readonly [keyof Seeded, string, string])[] = [
    ["question", "Question", "?"],
    ["decision", "Decision", "◆"],
    ["approval", "Approval", "✓"],
    ["comment", "Threads", "❝"],
    ["message", "Threads", "✉\uFE0E"],
    ["agent", "Threads", "✦"],
  ];
  for (const [name, label, glyph] of labels) {
    const icon = page.locator(`[data-inbox-row="${seeded[name]}"] [data-inbox-kind]`).first();
    await expect(icon, `${where}: the ${name} thread's row`).toHaveAttribute("aria-label", label);
    await expect(icon).toHaveAttribute("data-inbox-kind", name);
    await expect(icon).toHaveText(glyph);
  }
  if (bands) {
    expect(await bandHeadings(page), `${where}: the Type bands`).toEqual([
      "Questions (1)",
      "Decisions (1)",
      "Approvals (1)",
      "Threads (3)",
    ]);
  }
  for (const [label, count] of [
    ["Question", 1],
    ["Decision", 1],
    ["Approval", 1],
    ["Threads", 3],
  ] as const) {
    expect(await typeFilterCount(page, label), `${where}: the Type filter's ${label}`).toBe(count);
  }
}

test("ask threads keep their types while comment and message threads share Threads in the Inbox, the Dismissed view and /replies", async ({
  browser,
}) => {
  const seeded = await seedEveryThreadType();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/?group=type");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(6);
    await expectEachType(page, seeded, "the Inbox", true);

    await page.goto("/replies");
    await expect(page).toHaveURL(
      (url) => url.pathname === "/" && url.searchParams.get("type") === "reply"
    );
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(3);
    await expect(page.locator(`[data-inbox-row="${seeded.comment}"]`)).toBeVisible();
    await expect(page.locator(`[data-inbox-row="${seeded.message}"]`)).toBeVisible();
    await expect(page.locator(`[data-inbox-row="${seeded.agent}"]`)).toBeVisible();

    // Every thread dismissed: the Dismissed view types them the same way.
    const dismissed = await dismissInbox({
      dismiss_through: new Date().toISOString(),
      kind: ["reply", "agent"],
    });
    expect(dismissed.dismissed).toBe(6);
    await page.goto("/?show=dismissed&group=type");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(6);
    await expectEachType(page, seeded, "the Dismissed view", false);
  } finally {
    await alice.close();
  }
});

/** Presses **Mark all read** from the bar's **More**, as a reader does. */
async function pressMarkAll(page: Page): Promise<void> {
  await controlRow(page).getByRole("button", { exact: true, name: "More" }).click();
  await page
    .getByRole("menu", { name: "More" })
    .getByRole("menuitem", { exact: true, name: "Mark all read" })
    .click();
}

test("Mark all read under Question marks the answered question's thread alone, and under Threads marks comment, message and Agent threads and no ask's", async ({
  browser,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const question = await seedQuestionThread();
  const commentIssue = await createIssue({ project: "CORE", title: "Audit clock" });
  const comment = replyRowId(
    await seedCommentThread(commentIssue.key, "Please fix the flaky clock test.", "Done.")
  );
  const messageIssue = await createIssue({ project: "CORE", title: "Build status" });
  const message = replyRowId(
    await seedMessageThread(messageIssue.key, "Where is the nightly build?", "On the mirror.")
  );
  const agent = agentRowId(
    await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] })
  );
  await expect.poll(unreadThreads, PROBE).toEqual([agent, comment, message, question].sort());
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });

    await page.goto("/?type=question");
    await expect(page.locator(`[data-inbox-row="${question}"]`)).toBeVisible();
    await pressMarkAll(page);
    await expect.poll(unreadThreads, PROBE).toEqual([agent, comment, message].sort());

    await page.goto("/?type=reply");
    await expect(page.locator("[data-inbox-row]")).toHaveCount(3);
    const marked = page.waitForRequest(
      (request) =>
        request.method() === "POST" &&
        new URL(request.url()).pathname === "/api/v1/me/inbox/read-by-type"
    );
    await pressMarkAll(page);
    expect((await marked).postDataJSON()).toMatchObject({ type: ["comment", "message", "agent"] });
    await expect.poll(unreadThreads, PROBE).toEqual([]);
  } finally {
    await alice.close();
  }
});
