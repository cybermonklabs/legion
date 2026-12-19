/** The Inbox's one list as the **View** menu and the **Filter** bar describe it (INFRA-450):
 *  the eleven rows the fields are read over, what each value is called, the order each field
 *  puts them in, how a band folds, how the reading pane is sized, and the controls a row opens.
 *  Shared by `inbox-view.e2e.ts`, by the rows of that family that run against typed answers from
 *  the builders (`inbox-view.stub.e2e.ts`), and by `inbox-threads.stub.e2e.ts`, which reads the
 *  same bar. The rows' words and fields are in `inbox-view-texts.ts`, which the stubbed rows'
 *  state makes the same rows from.
 *
 *  Everything here is made up: this repository is public, so nothing names a real person, host
 *  or project.
 */
import { expect, type Locator, type Page } from "@playwright/test";
import type { InboxRow } from "../web/src/api/types";
import { newestTimeFirst } from "../web/src/lib/timestamps";

import { setLiveSessions } from "./agents";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  getInbox,
  listMyReplies,
  markThreadRead,
  patchIssue,
  requestApproval,
} from "./api";
import { chooseDisplay } from "./filters";
import { openFilterFields, showPhoneOptions } from "./inbox-filter";
import { inboxList } from "./inbox-pane";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  seedMessageThread,
  THREAD_SESSION,
} from "./inbox-threads";
import {
  type AskOnIssue,
  EVERY_FIELD_AGENT,
  EVERY_FIELD_APPROVAL,
  EVERY_FIELD_COMMENT,
  EVERY_FIELD_CORE,
  EVERY_FIELD_DECISION,
  EVERY_FIELD_DECISION_BLOCK,
  EVERY_FIELD_HANDED,
  EVERY_FIELD_HANDED_REPLY,
  EVERY_FIELD_MESSAGE,
  EVERY_FIELD_MIRROR,
  EVERY_FIELD_MIRROR_OWNER,
  EVERY_FIELD_QUESTIONS,
  EVERY_FIELD_READ,
  type EveryFieldIds,
  everyFieldQuestionText,
} from "./inbox-view-texts";
import { setExpanded } from "./settled";

/** The list this file reads: every row, whoever holds it, so the fields have something to say. */
export const INBOX = "/?assignee=everyone";

/** One seeded row, as the five fields describe it. The expectations are computed from this
 *  table, so a count, a band and an order all mean the same thing by the same row. */
export interface ViewRow {
  readonly assignee: string;
  readonly id: string;
  readonly issueKey: string | undefined;
  readonly priority: string;
  readonly project: string;
  readonly type: string;
  readonly urgency: string;
}

/** The Inbox row `match` names, once the server has indexed the block that carries it. */
async function indexedRow(match: (row: InboxRow) => boolean): Promise<InboxRow> {
  await expect.poll(async () => (await getInbox()).some(match)).toBe(true);
  const row = (await getInbox()).find(match);
  if (row === undefined) throw new Error("the seeded question left the Inbox before it was read");
  return row;
}

/** The eleven rows one run of the seed made, as the five fields describe them, in the order the
 *  seed makes them: the five questions, the decision block, the approval request, the comment
 *  thread, the MIRROR message thread, the Agent row and the thread already read. */
export function everyFieldRows(ids: EveryFieldIds): ViewRow[] {
  const rows: ViewRow[] = ids.questions.map((made, index) => {
    const question = EVERY_FIELD_QUESTIONS[index];
    if (question === undefined) throw new Error(`the seed made no question ${index}`);
    return {
      assignee: question.assignee,
      id: made.ask,
      issueKey: made.issue,
      priority: question.priority === null ? "none" : `P${question.priority}`,
      project: EVERY_FIELD_CORE.key,
      type: "question",
      // An ask whose author names no urgency is asked at `med` (the server's asks.go), so
      // only a thread row ever has none at all.
      urgency: question.urgency ?? "med",
    };
  });
  rows.push({
    assignee: "alice",
    id: ids.decision.ask,
    issueKey: ids.decision.issue,
    priority: `P${EVERY_FIELD_DECISION.priority}`,
    project: EVERY_FIELD_CORE.key,
    type: "decision",
    urgency: "med",
  });
  rows.push({
    assignee: "alice",
    id: ids.approval.ask,
    issueKey: ids.approval.issue,
    // A review request is asked at `high` (the server's reviews.go), which no caller sets.
    priority: `P${EVERY_FIELD_APPROVAL.priority}`,
    project: EVERY_FIELD_CORE.key,
    type: "approval",
    urgency: "high",
  });
  rows.push({
    assignee: "alice",
    id: replyRowId(ids.comment.thread),
    issueKey: ids.comment.issue,
    priority: `P${EVERY_FIELD_COMMENT.priority}`,
    project: EVERY_FIELD_CORE.key,
    type: "comment",
    urgency: "none",
  });
  rows.push({
    assignee: "alice",
    id: replyRowId(ids.message.thread),
    issueKey: ids.message.issue,
    priority: "none",
    project: EVERY_FIELD_MIRROR.key,
    type: "message",
    urgency: "none",
  });
  rows.push({
    assignee: "alice",
    id: agentRowId(ids.agent),
    issueKey: undefined,
    priority: "none",
    project: "none",
    type: "agent",
    urgency: "none",
  });
  rows.push({
    assignee: "alice",
    id: replyRowId(ids.read.thread),
    issueKey: ids.read.issue,
    priority: "none",
    project: EVERY_FIELD_CORE.key,
    type: "comment",
    urgency: "none",
  });
  return rows;
}

/**
 * Eleven rows covering every kind, every priority and none, every urgency and none, two
 * projects and none, and three holders - the last of them a thread the reader has already read,
 * which the Inbox lists like any other, drawn as read, since a thread stays until it is
 * dismissed. Every row is held by somebody: whom a question reaches is three steps resolved
 * (`coalesce(a.asked_of, i.assignee, p.default_assignee)`) and every project names a default
 * assignee, so no row of a list this server answers is nobody's. What each row is made with is
 * in `inbox-view-texts.ts`.
 */
export async function seedEveryField(): Promise<{
  read: string;
  rows: readonly ViewRow[];
}> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject(EVERY_FIELD_CORE);
  await createProject(EVERY_FIELD_MIRROR, { login: EVERY_FIELD_MIRROR_OWNER });

  const questions: AskOnIssue[] = [];
  for (const [index, { assignee, priority, title, urgency }] of EVERY_FIELD_QUESTIONS.entries()) {
    const issue = await createIssue({ project: EVERY_FIELD_CORE.key, title });
    if (priority !== null) await patchIssue(issue.key, { priority });
    if (assignee !== "alice") await patchIssue(issue.key, { assignee });
    const ask = await createAsk(
      issue.key,
      { question: everyFieldQuestionText(title), ...(urgency === undefined ? {} : { urgency }) },
      asSession()
    );
    questions.push({ ask: ask.id, issue: issue.key });
    if (index === EVERY_FIELD_HANDED) {
      await createComment(
        issue.key,
        { ask_id: ask.id, body: EVERY_FIELD_HANDED_REPLY, turn: "agent" },
        asSession()
      );
    }
  }

  const decisionIssue = await createIssue({
    project: EVERY_FIELD_CORE.key,
    spec: EVERY_FIELD_DECISION.spec,
    title: EVERY_FIELD_DECISION.title,
  });
  await patchIssue(decisionIssue.key, { priority: EVERY_FIELD_DECISION.priority });
  const decision = await indexedRow((row) => row.block_id === EVERY_FIELD_DECISION_BLOCK);

  const approvalIssue = await createIssue({
    project: EVERY_FIELD_CORE.key,
    spec: EVERY_FIELD_APPROVAL.spec,
    title: EVERY_FIELD_APPROVAL.title,
  });
  await patchIssue(approvalIssue.key, { priority: EVERY_FIELD_APPROVAL.priority });
  const approval = await requestApproval(
    approvalIssue.primary_artifact_id,
    { summary: EVERY_FIELD_APPROVAL.summary },
    asSession()
  );
  if (approval.ask === null) throw new Error("the approval request recorded no ask");

  const commentIssue = await createIssue({
    project: EVERY_FIELD_CORE.key,
    title: EVERY_FIELD_COMMENT.title,
  });
  await patchIssue(commentIssue.key, { priority: EVERY_FIELD_COMMENT.priority });
  const comment = await seedCommentThread(
    commentIssue.key,
    EVERY_FIELD_COMMENT.root,
    EVERY_FIELD_COMMENT.reply
  );

  const mirrorIssue = await createIssue({
    project: EVERY_FIELD_MIRROR.key,
    title: EVERY_FIELD_MESSAGE.title,
  });
  const message = await seedMessageThread(
    mirrorIssue.key,
    EVERY_FIELD_MESSAGE.root,
    EVERY_FIELD_MESSAGE.reply
  );

  const agent = await seedAgentThread({
    body: EVERY_FIELD_AGENT.body,
    replies: EVERY_FIELD_AGENT.replies,
  });

  // One thread the reader has already read: a row of the list like any other, drawn as read.
  const readIssue = await createIssue({
    project: EVERY_FIELD_CORE.key,
    title: EVERY_FIELD_READ.title,
  });
  const read = await seedCommentThread(
    readIssue.key,
    EVERY_FIELD_READ.root,
    EVERY_FIELD_READ.reply
  );
  const listed = await listMyReplies({ state: "unread" });
  const readRow = (listed.rows ?? []).find((row) => row.thread_id === read);
  if (readRow === undefined) throw new Error("the thread to mark read was never listed");
  await markThreadRead(read, readRow.reply.created_at);

  const ids: EveryFieldIds = {
    agent,
    approval: { ask: approval.ask.id, issue: approvalIssue.key },
    comment: { issue: commentIssue.key, thread: comment },
    decision: { ask: decision.id, issue: decisionIssue.key },
    message: { issue: mirrorIssue.key, thread: message },
    questions,
    read: { issue: readIssue.key, thread: read },
  };
  return { read: replyRowId(read), rows: everyFieldRows(ids) };
}

/** When each row was last written in, as the two reads answer it: what `newest` orders by. */
export async function lastActivity(): Promise<ReadonlyMap<string, string>> {
  const at = new Map<string, string>();
  for (const ask of await getInbox()) {
    at.set(ask.id, ask.last_reply?.created_at ?? ask.created_at);
  }
  for (const thread of (await listMyReplies({ kind: ["reply", "agent"], state: "inbox" })).rows ??
    []) {
    at.set(
      `${thread.kind === "agent" ? "agent" : "reply"}:${thread.thread_id}`,
      thread.reply.created_at
    );
  }
  return at;
}

/** Where a value sits among its own field's, as `valueRank` orders them. */
const VALUE_ORDER: Record<string, readonly string[]> = {
  assignee: [],
  priority: ["P0", "P1", "P2", "P3"],
  project: [],
  type: ["question", "decision", "approval", "comment", "message", "agent"],
  urgency: ["blocking", "high", "med", "low"],
};

/** What each value is called where the reader reads it: a Filter row and a filter token. */
const VALUE_LABELS: Record<string, string> = {
  agent: "Agent message",
  approval: "Approval",
  blocking: "Blocking",
  comment: "Comment",
  decision: "Decision",
  high: "High",
  low: "Low",
  med: "Medium",
  message: "Message",
  question: "Question",
};

/** The plural each Type band is headed by. */
const TYPE_BANDS: Record<string, string> = {
  agent: "Agent messages",
  approval: "Approvals",
  comment: "Comments",
  decision: "Decisions",
  message: "Messages",
  question: "Questions",
};

export function valueLabel(field: string, value: string): string {
  if (value === "none") {
    if (field === "priority") return "No priority";
    if (field === "urgency") return "No urgency";
    return "No project";
  }
  return VALUE_LABELS[value] ?? value;
}

export function bandLabel(field: string, value: string): string {
  if (field === "type") return TYPE_BANDS[value] ?? value;
  return valueLabel(field, value);
}

/** The values of `field` the seed holds, in the order the control and the bands list them. */
export function valuesOf(rows: readonly ViewRow[], field: keyof ViewRow): string[] {
  const fixed = VALUE_ORDER[field] ?? [];
  const seen = [...new Set(rows.map((row) => String(row[field])))];
  const ranked = (value: string) =>
    value === "none" ? Number.MAX_SAFE_INTEGER : fixed.length === 0 ? 0 : fixed.indexOf(value);
  return seen.sort((left, right) => ranked(left) - ranked(right) || left.localeCompare(right));
}

export function countsOf(rows: readonly ViewRow[], field: keyof ViewRow): Map<string, number> {
  const counts = new Map<string, number>();
  for (const row of rows) {
    const value = String(row[field]);
    counts.set(value, (counts.get(value) ?? 0) + 1);
  }
  return counts;
}

/** The row ids in the order `sort` puts them under **Group by None**: the field's own order,
 *  `none` last, ties newest first by the instant each time names (`newestTimeFirst`, never as
 *  text), a row with no time last, and the row id breaking a tie that reaches it. */
export function sortedIds(
  rows: readonly ViewRow[],
  field: keyof ViewRow | "newest",
  at: ReadonlyMap<string, string>
): string[] {
  const order = field === "newest" ? [] : valuesOf(rows, field);
  return [...rows]
    .sort((left, right) => {
      if (field !== "newest") {
        const byField = order.indexOf(String(left[field])) - order.indexOf(String(right[field]));
        if (byField !== 0) return byField;
      }
      const byTime = newestTimeFirst(at.get(left.id) ?? "", at.get(right.id) ?? "");
      if (byTime !== 0) return byTime;
      return left.id.localeCompare(right.id);
    })
    .map((row) => row.id);
}

/** The ids the list inside `within` is drawing, top to bottom: the page's, or a drawer's own,
 *  never the page's under it. */
export async function drawnIds(within: Page | Locator): Promise<string[]> {
  return within
    .locator("[data-inbox-row]")
    .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-inbox-row") ?? ""));
}

/** Every band heading the list inside `within` - the page, or a drawer - is drawing, top to
 *  bottom, with its count. */
export async function bandHeadings(within: Page | Locator): Promise<string[]> {
  return inboxList(within)
    .locator("h2 button")
    .evaluateAll((nodes) => nodes.map((node) => (node.textContent ?? "").trim()));
}

/** Opens one field's popover and hands back its listbox, shutting whichever was open. */
export async function openField(page: Page, field: string): Promise<Locator> {
  const fields = await openFilterFields(page);
  const trigger = fields.getByRole("button", { name: `Filter by ${field}` });
  await setExpanded(`the ${field} filter`, trigger, "open");
  const label = field === "assignee" ? "Assignee" : field[0]?.toUpperCase() + field.slice(1);
  const options = page.getByRole("listbox", { name: `${label} options` });
  await expect(options).toHaveCount(1);
  return options;
}

/** Picks one choice of one **View** section (`chooseDisplay`). On a phone the menu is under the
 *  bar's Inbox options, which this opens first. */
export async function chooseView(page: Page, section: string, value: string): Promise<void> {
  await showPhoneOptions(page);
  await chooseDisplay(page, section, value);
}
