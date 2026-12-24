import { expect, type Locator, type Page } from "@playwright/test";
import type { InboxRow, IssuePriority } from "../web/src/api/types";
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
import { displayChoice, openDisplayMenu } from "./filters";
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
import { setExpanded } from "./settled";

export const INBOX = "/?assignee=everyone";

export interface ViewRow {
  readonly assignee: string;
  readonly id: string;
  readonly issueKey: string | undefined;
  readonly priority: string;
  readonly project: string;
  readonly type: string;
  readonly urgency: string;
}

const DECISION_BLOCK = "rollout-order";
const decisionSpec = [
  "# Rollout order",
  "",
  "The ledger and the mirror each keep a clock of their own.",
  "",
  `:::ask{#${DECISION_BLOCK} urgency="med" multiple="false" state="open"}`,
  "Which service moves first?",
  "",
  "- Ledger first",
  "- Mirror first",
  ":::",
  "",
].join("\n");

async function indexedRow(match: (row: InboxRow) => boolean): Promise<InboxRow> {
  await expect.poll(async () => (await getInbox()).some(match)).toBe(true);
  const row = (await getInbox()).find(match);
  if (row === undefined) throw new Error("the seeded question left the Inbox before it was read");
  return row;
}

export async function seedEveryField(): Promise<{
  read: string;
  rows: readonly ViewRow[];
}> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "MIRROR", name: "Mirror" }, { login: "carol" });
  const rows: ViewRow[] = [];

  const question = async (
    title: string,
    priority: IssuePriority | null,
    urgency: "blocking" | "high" | "low" | "med" | undefined,
    assignee: string
  ): Promise<string> => {
    const issue = await createIssue({ project: "CORE", title });
    if (priority !== null) await patchIssue(issue.key, { priority });
    if (assignee !== "alice") await patchIssue(issue.key, { assignee });
    const ask = await createAsk(
      issue.key,
      { question: `${title}: what is the rule?`, ...(urgency === undefined ? {} : { urgency }) },
      asSession()
    );
    rows.push({
      assignee,
      id: ask.id,
      issueKey: issue.key,
      priority: priority === null ? "none" : `P${priority}`,
      project: "CORE",
      type: "question",
      urgency: urgency ?? "med",
    });
    return issue.key;
  };

  await question("Ledger rollout", 0, "blocking", "alice");
  await question("Mirror retries", 1, "high", "alice");
  const handed = await question("Lease handover", 2, "low", "bob");
  const handedAsk = rows[rows.length - 1];
  await createComment(
    handed,
    { ask_id: handedAsk?.id, body: "Checking the lease now.", turn: "agent" },
    asSession()
  );
  await question("Clock drift", 3, "med", "alice");
  await question("Replay budget", null, undefined, "carol");

  const decisionIssue = await createIssue({
    project: "CORE",
    spec: decisionSpec,
    title: "Rollout order",
  });
  await patchIssue(decisionIssue.key, { priority: 1 });
  const decision = await indexedRow((row) => row.block_id === DECISION_BLOCK);
  rows.push({
    assignee: "alice",
    id: decision.id,
    issueKey: decisionIssue.key,
    priority: "P1",
    project: "CORE",
    type: "decision",
    urgency: "med",
  });

  const approvalIssue = await createIssue({
    project: "CORE",
    spec: "# Window size\n\nThe mirror replays the last hour.\n",
    title: "Window size",
  });
  await patchIssue(approvalIssue.key, { priority: 2 });
  const approval = await requestApproval(
    approvalIssue.primary_artifact_id,
    { summary: "The window draft." },
    asSession()
  );
  if (approval.ask === null) throw new Error("the approval request recorded no ask");
  rows.push({
    assignee: "alice",
    id: approval.ask.id,
    issueKey: approvalIssue.key,
    priority: "P2",
    project: "CORE",
    type: "approval",
    urgency: "high",
  });

  const commentIssue = await createIssue({ project: "CORE", title: "Audit clock" });
  await patchIssue(commentIssue.key, { priority: 3 });
  const comment = await seedCommentThread(
    commentIssue.key,
    "Please fix the flaky clock test.",
    "Done: the clock test is green."
  );
  rows.push({
    assignee: "alice",
    id: replyRowId(comment),
    issueKey: commentIssue.key,
    priority: "P3",
    project: "CORE",
    type: "comment",
    urgency: "none",
  });

  const mirrorIssue = await createIssue({ project: "MIRROR", title: "Mirror runbook" });
  const message = await seedMessageThread(
    mirrorIssue.key,
    "Where is the nightly build?",
    "On the mirror, replaying."
  );
  rows.push({
    assignee: "alice",
    id: replyRowId(message),
    issueKey: mirrorIssue.key,
    priority: "none",
    project: "MIRROR",
    type: "message",
    urgency: "none",
  });

  const agent = await seedAgentThread({ body: "What is the rollout status?", replies: ["Green."] });
  rows.push({
    assignee: "alice",
    id: agentRowId(agent),
    issueKey: undefined,
    priority: "none",
    project: "none",
    type: "agent",
    urgency: "none",
  });

  const readIssue = await createIssue({ project: "CORE", title: "Retired note" });
  const read = await seedCommentThread(
    readIssue.key,
    "Is the nightly mirror job still at 02:00?",
    "It moved to 03:00 last week."
  );
  const listed = await listMyReplies({ state: "unread" });
  const readRow = (listed.rows ?? []).find((row) => row.thread_id === read);
  if (readRow === undefined) throw new Error("the thread to mark read was never listed");
  await markThreadRead(read, readRow.reply.created_at);
  rows.push({
    assignee: "alice",
    id: replyRowId(read),
    issueKey: readIssue.key,
    priority: "none",
    project: "CORE",
    type: "comment",
    urgency: "none",
  });

  return { read: replyRowId(read), rows };
}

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

const VALUE_ORDER: Record<string, readonly string[]> = {
  assignee: [],
  priority: ["P0", "P1", "P2", "P3"],
  project: [],
  type: ["question", "decision", "approval", "reply"],
  urgency: ["blocking", "high", "med", "low"],
};

const VALUE_LABELS: Record<string, string> = {
  approval: "Approval",
  blocking: "Blocking",
  decision: "Decision",
  high: "High",
  low: "Low",
  med: "Medium",
  question: "Question",
  reply: "Threads",
};

const TYPE_BANDS: Record<string, string> = {
  approval: "Approvals",
  decision: "Decisions",
  question: "Questions",
  reply: "Threads",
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

export function filterValueOf(row: ViewRow, field: keyof ViewRow): string {
  if (field === "type" && ["comment", "message", "agent"].includes(row.type)) return "reply";
  return String(row[field]);
}

export function valuesOf(rows: readonly ViewRow[], field: keyof ViewRow): string[] {
  const fixed = VALUE_ORDER[field] ?? [];
  const seen = [...new Set(rows.map((row) => filterValueOf(row, field)))];
  const ranked = (value: string) =>
    value === "none" ? Number.MAX_SAFE_INTEGER : fixed.length === 0 ? 0 : fixed.indexOf(value);
  return seen.sort((left, right) => ranked(left) - ranked(right) || left.localeCompare(right));
}

export function countsOf(rows: readonly ViewRow[], field: keyof ViewRow): Map<string, number> {
  const counts = new Map<string, number>();
  for (const row of rows) {
    const value = filterValueOf(row, field);
    counts.set(value, (counts.get(value) ?? 0) + 1);
  }
  return counts;
}

export function sortedIds(
  rows: readonly ViewRow[],
  field: keyof ViewRow | "newest",
  at: ReadonlyMap<string, string>
): string[] {
  const order = field === "newest" ? [] : valuesOf(rows, field);
  return [...rows]
    .sort((left, right) => {
      if (field !== "newest") {
        const byField =
          order.indexOf(filterValueOf(left, field)) - order.indexOf(filterValueOf(right, field));
        if (byField !== 0) return byField;
      }
      const byTime = newestTimeFirst(at.get(left.id) ?? "", at.get(right.id) ?? "");
      if (byTime !== 0) return byTime;
      return left.id.localeCompare(right.id);
    })
    .map((row) => row.id);
}

export async function drawnIds(within: Page | Locator): Promise<string[]> {
  return within
    .locator("[data-inbox-row]")
    .evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-inbox-row") ?? ""));
}

export async function bandHeadings(within: Page | Locator): Promise<string[]> {
  return inboxList(within)
    .locator("h2 button")
    .evaluateAll((nodes) => nodes.map((node) => (node.textContent ?? "").trim()));
}

export async function openField(page: Page, field: string): Promise<Locator> {
  const fields = await openFilterFields(page);
  const trigger = fields.getByRole("button", { name: `Filter by ${field}` });
  await setExpanded(`the ${field} filter`, trigger, "open");
  const label = field === "assignee" ? "Assignee" : field[0]?.toUpperCase() + field.slice(1);
  const options = page.getByRole("listbox", { name: `${label} options` });
  await expect(options).toHaveCount(1);
  return options;
}

export async function chooseView(
  page: Page,
  section: string,
  value: string,
  drawer?: Locator
): Promise<void> {
  if (drawer === undefined) await showPhoneOptions(page);
  const menu = await openDisplayMenu(page, "View", drawer ?? page);
  const field = menu.getByRole("button", { exact: true, name: section });
  await field.click();
  const choice = displayChoice(menu, section, value);
  await expect(choice).toBeVisible();
  const name = await choice.getAttribute("aria-label");
  if (!name) throw new Error(`Inbox View: ${section} option ${value} has no name`);
  await choice.click();
  await expect(choice).toBeHidden();
  await expect(field).toHaveAttribute("aria-description", name);
  await expect(menu).toBeVisible();
}
