import { expect, type Locator, type Page } from "@playwright/test";

import type { Actor, InboxRow, Message } from "../web/src/api/types";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  acceptAgentDelivery,
  answerAsk,
  createAgentMessage,
  createAsk,
  createBroadcast,
  createComment,
  createIssue,
  createMessage,
  createProject,
  getInbox,
  patchIssue,
  replyToMessageDelivery,
  requestApproval,
} from "./api";
import { inboxPane, selectRow } from "./inbox-pane";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { sessionIds } from "./session-ids";

export const THREAD_SESSION: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  roles: [],
  session_id: sessionIds.planner,
  title: "Release bot",
};

export const OTHER_SESSION: FakeSession = {
  capabilities: ["aside", "btw", "steer"],
  roles: [],
  session_id: sessionIds.reviewer,
  title: "Review bot",
};

export function sessionActor(session: FakeSession = THREAD_SESSION): Actor {
  return { id: session.session_id, kind: "session" };
}

export function asSession(session: FakeSession = THREAD_SESSION) {
  return { actor: sessionActor(session), as: "agent" as const };
}

export async function seedCommentThread(
  issueKey: string,
  root: string,
  reply: string,
  session: FakeSession = THREAD_SESSION
): Promise<string> {
  const head = await createComment(issueKey, { body: root });
  await createComment(issueKey, { body: reply, reply_to: head.id }, asSession(session));
  return head.id;
}

export async function seedMessageThread(
  issueKey: string,
  root: string,
  reply: string,
  session: FakeSession = THREAD_SESSION
): Promise<string> {
  const head = await createMessage(issueKey, { body: root });
  await createMessage(issueKey, { body: reply, in_reply_to: head.id }, asSession(session));
  return head.id;
}

export async function seedAskThread(
  issueKey: string,
  question: string,
  reply: string,
  session: FakeSession = THREAD_SESSION
): Promise<string> {
  const ask = await createAsk(
    issueKey,
    { options: [{ label: "Ship" }, { label: "Hold" }], question },
    asSession(session)
  );
  await answerAsk(ask.id, { expected_edited_at: null, selected: ["Ship"] });
  await createComment(issueKey, { ask_id: ask.id, body: reply }, asSession(session));
  return ask.id;
}

async function sessionReply(
  messageId: string,
  body: string,
  session: FakeSession,
  followUp: boolean
): Promise<void> {
  await replyToMessageDelivery(
    messageId,
    { attempt: 1, body },
    sessionActor(session),
    followUp ? { followUp: true } : {}
  );
}

export async function seedAgentThread({
  body,
  delivery = "btw",
  replies,
  session = THREAD_SESSION,
}: {
  body: string;
  delivery?: "aside" | "btw" | "steer";
  replies: readonly string[];
  session?: FakeSession;
}): Promise<string> {
  const sent = await createAgentMessage(session.session_id, { body, delivery });
  for (const [index, reply] of replies.entries()) {
    await sessionReply(sent.id, reply, session, index > 0);
  }
  return sent.id;
}

export async function seedBroadcastThread({
  body,
  reply,
  session = THREAD_SESSION,
}: {
  body: string;
  reply: string;
  session?: FakeSession;
}): Promise<string> {
  const broadcast = await createBroadcast({
    body,
    delivery: "btw",
    session_ids: [session.session_id],
  });
  const copy = (broadcast.recipients ?? []).find(
    (recipient) => recipient.session_id === session.session_id
  );
  if (copy === undefined) {
    throw new Error("the broadcast reached no copy for the seeded session");
  }
  await sessionReply(copy.message.id, reply, session, false);
  return copy.message.id;
}

export async function seedAcceptedSend({
  body,
  reply,
  session = THREAD_SESSION,
}: {
  body: string;
  reply: string;
  session?: FakeSession;
}): Promise<string> {
  const sent = await createAgentMessage(session.session_id, { body, delivery: "steer" });
  await acceptAgentDelivery(sent.id, 1, sessionActor(session));
  await sessionReply(sent.id, reply, session, false);
  return sent.id;
}

export async function unreadThreadRows(login = "alice"): Promise<number> {
  const counted = await sql(
    `select count(*) from user_threads where login = '${login}' and unread`
  );
  return Number(counted);
}

export function authorLiteral(author: Actor): string {
  return `jsonb_build_object('kind', ${sqlLiteral(author.kind)}, 'id', ${sqlLiteral(author.id)})`;
}

type BulkReplyThreads = {
  count: number;
  issueKey: string;
  login?: string;
  olderThan?: number;
  prefix: string;
  session?: FakeSession;
};

function bulkReplyThreadsInsert({
  count,
  issueKey,
  login = "alice",
  olderThan = 0,
  prefix,
  session = THREAD_SESSION,
}: BulkReplyThreads): string {
  return `
    with roots as (
      insert into comments (issue_key, author, body, created_at)
      select '${issueKey}', ${authorLiteral({ id: login, kind: "user" })},
             '${prefix} root ' || g,
             now() - ((${olderThan} + 2 * g + 1) || ' minutes')::interval
      from generate_series(1, ${count}) g
      returning id, body, created_at
    )
    insert into comments (issue_key, author, body, reply_to, created_at)
    select '${issueKey}', ${authorLiteral(sessionActor(session))},
           replace(roots.body, ' root ', ' reply '), roots.id,
           roots.created_at + interval '1 minute'
    from roots
  `;
}

export async function seedBulkReplyThreads(seed: BulkReplyThreads): Promise<void> {
  await sql(bulkReplyThreadsInsert(seed));
}

const COMMENT_QUEUE_TRIGGERS = [
  "comments_item_blocks_owed",
  "comments_refs_forms_owed_insert",
  "comments_refs_grammar_owed_insert",
  "comments_search_items_queue",
  "comments_search_term_queue",
];

export async function quietBulkReplyThreads(seed: BulkReplyThreads): Promise<void> {
  const each = (verb: string) =>
    COMMENT_QUEUE_TRIGGERS.map((name) => `alter table comments ${verb} trigger ${name}`);
  await sql(
    "begin",
    ...each("disable"),
    bulkReplyThreadsInsert(seed),
    "set constraints all immediate",
    ...each("enable"),
    "commit"
  );
}

export async function seedBulkAgentThreads({
  count,
  login = "alice",
  prefix,
  session = THREAD_SESSION,
}: {
  count: number;
  login?: string;
  prefix: string;
  session?: FakeSession;
}): Promise<void> {
  await sql(`
    with roots as (
      insert into messages (issue_key, author, body, target, created_at)
      select null, ${authorLiteral({ id: login, kind: "user" })},
             '${prefix} ask ' || g, 'session:${session.session_id}',
             now() - ((2 * g + 1) || ' minutes')::interval
      from generate_series(1, ${count}) g
      returning id, body, created_at
    )
    insert into messages (issue_key, author, body, in_reply_to, target, created_at)
    select null, ${authorLiteral(sessionActor(session))},
           replace(roots.body, ' ask ', ' answer '), roots.id,
           'session:${session.session_id}', roots.created_at + interval '1 minute'
    from roots
  `);
}

const THREAD_ROW_PREFIX = { agent: "agent:", reply: "reply:" } as const;

export function replyRowId(threadId: string): string {
  return `${THREAD_ROW_PREFIX.reply}${threadId}`;
}

export function agentRowId(messageId: string): string {
  return `${THREAD_ROW_PREFIX.agent}${messageId}`;
}

export function isThreadRow(rowId: string): boolean {
  return Object.values(THREAD_ROW_PREFIX).some((prefix) => rowId.startsWith(prefix));
}

export async function holdReadMarks(page: Page): Promise<void> {
  for (const pattern of ["**/api/v1/me/threads/*/read", "**/api/v1/me/agents/*/state"]) {
    await page.route(pattern, (route) =>
      route.request().method() === "GET"
        ? route.fallback()
        : route.fulfill({
            body: '{"code":"TEST_REFUSED","error":"test refusal"}',
            contentType: "application/json",
            status: 503,
          })
    );
  }
}

export async function openThread(page: Page, threadId: string): Promise<Locator> {
  await holdReadMarks(page);
  await page.goto("/");
  await selectRow(page, replyRowId(threadId));
  return inboxPane(page);
}

export function sidebarInbox(page: Page): Locator {
  return page.getByRole("navigation", { name: "Navigation" }).getByRole("link", { name: /^Inbox/ });
}

export async function expectSidebarInboxCount(page: Page, count: number): Promise<void> {
  await expect(sidebarInbox(page)).toHaveText(
    count === 0 ? "Inbox" : new RegExp(`^Inbox\\s*${count}$`)
  );
}

export function compactInboxLink(page: Page): Locator {
  return page
    .locator("header")
    .first()
    .getByRole("link", { name: /^Inbox( \d+)?$/ });
}

export const COMPACT_VIEWPORT_WIDTH = 1280;

export function inboxCountBadge(page: Page): Locator {
  if ((page.viewportSize()?.width ?? 0) >= COMPACT_VIEWPORT_WIDTH) return sidebarInbox(page);
  return page
    .locator("header")
    .first()
    .getByText(/^Inbox( \d+)?$/);
}

export function inboxCountText(count: number): RegExp {
  return count === 0 ? /^Inbox$/ : new RegExp(`^Inbox\\s*${count}$`);
}

export async function expectInboxCount(page: Page, count: number): Promise<void> {
  await expect(inboxCountBadge(page)).toHaveText(inboxCountText(count));
}

export function newestDeliveryOf(items: readonly Pick<Message, "deliveries">[]) {
  return items
    .flatMap((item) => item.deliveries ?? [])
    .reduce<NonNullable<(typeof items)[number]["deliveries"]>[number] | undefined>(
      (last, attempt) =>
        last === undefined || attempt.created_at >= last.created_at ? attempt : last,
      undefined
    );
}

const DECISION_BLOCK = "ledger-order";
const DECISION_QUESTION = "Which service moves first?";
const decisionSpec = [
  "# Rollout order",
  "",
  "The ledger and the mirror each keep a clock of their own.",
  "",
  `:::ask{#${DECISION_BLOCK} urgency="med" multiple="false" state="open"}`,
  DECISION_QUESTION,
  "",
  "- Ledger first",
  "- Mirror first",
  ":::",
  "",
].join("\n");

export interface Thirteen {
  readonly accepted: string;
  readonly agents: readonly string[];
  readonly askThread: string;
  readonly listed: number;
  readonly replies: readonly string[];
}

async function indexedRow(match: (row: InboxRow) => boolean): Promise<InboxRow> {
  await expect.poll(async () => (await getInbox()).some(match)).toBe(true);
  const row = (await getInbox()).find(match);
  if (row === undefined) throw new Error("the seeded question left the Inbox before it was read");
  return row;
}

export async function seedThirteen(): Promise<Thirteen> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });

  for (const title of ["Lease handover", "Retry budget"]) {
    const issue = await createIssue({ project: "CORE", title });
    await createAsk(issue.key, { question: `${title}: what is the rule?` }, asSession());
  }
  await createIssue({ project: "CORE", spec: decisionSpec, title: "Rollout order" });
  await indexedRow((row) => row.block_id === DECISION_BLOCK);

  for (const title of ["Mirror runbook", "Clock drift"]) {
    const issue = await createIssue({
      project: "CORE",
      spec: `# ${title}\n\nThe mirror replays what the ledger wrote.\n`,
      title,
    });
    await requestApproval(
      issue.primary_artifact_id,
      { summary: `The ${title} draft.` },
      asSession()
    );
  }

  const replies: string[] = [];
  for (const [title, root, reply] of [
    ["Audit clock", "Please fix the flaky clock test.", "Done: the clock test is green."],
    ["Lease renewal", "The lease renews twice an hour.", "It renews once an hour now."],
  ] as const) {
    const issue = await createIssue({ project: "CORE", title });
    replies.push(await seedCommentThread(issue.key, root, reply));
  }
  const messageIssue = await createIssue({ project: "CORE", title: "Build status" });
  replies.push(
    await seedMessageThread(messageIssue.key, "Where is the nightly build?", "On the mirror.")
  );
  const askIssue = await createIssue({ project: "CORE", title: "Window size" });
  await patchIssue(askIssue.key, { assignee: "bob" });
  const askThread = await seedAskThread(
    askIssue.key,
    "Which window does the mirror replay?",
    "Replaying the last hour now."
  );
  replies.push(askThread);

  const agents = [
    await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] }),
    await seedBroadcastThread({ body: "Stand by for the rollout.", reply: "Standing by." }),
    await seedAgentThread({
      body: "Steer: hold the mirror.",
      delivery: "steer",
      replies: ["Holding."],
    }),
  ];
  const accepted = await seedAcceptedSend({
    body: "Steer: take this as your own turn.",
    reply: "Took it.",
  });
  return { accepted, agents, askThread, listed: 13, replies };
}
