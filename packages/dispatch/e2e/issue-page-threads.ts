import { randomUUID } from "node:crypto";
import type {
  AskThreadPage,
  CommentThreadPage,
  DispatchEvent,
  IssueCollaborators,
  MessageThreadPage,
} from "@legion/contracts";
import { expect, type Locator, type Page } from "@playwright/test";

import { routeUrl } from "../web/src/api/paths";
import type {
  Actor,
  Agent,
  CommentWithTrees,
  MessageWithTrees,
  MyReplyRow,
} from "../web/src/api/types";
import { agentRoleWord } from "../web/src/features/issue-page/agent-role";
import { isViewer } from "../web/src/features/refs/actor";
import { partyOfAddress } from "../web/src/features/refs/party-mention";
import { mentionOptions, stoppedRoleOptions } from "../web/src/features/refs/party-options";
import { compareTimestamps } from "../web/src/lib/timestamps";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  baseUrl,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  deleteComment,
  getIssue,
  getIssueEvents,
  getMyState,
  listAgents,
  listMyReplies,
  putIssueRoleHolders,
  putIssueState,
  replyToCommentBlock,
  replyToMessageBlock,
  resolveAsk,
  userHeaders,
} from "./api";
import { issuePage, presetChooser, presetMenu, presetRow } from "./issue-page";

export const THREADS = "Threads";

export const THREADS_TOKEN = "threads";

export const NEW_REPLIES = "with new replies to you";

export const CHOICES = {
  agents: "Agents",
  all: "All",
  mine: "Mine",
  waiting: "Waiting on me",
} as const;

export const CHOICE_ORDER = ["mine", "waiting", "all", "agents"] as const;

export type Choice = (typeof CHOICE_ORDER)[number];

export const NEW_THREAD = "New thread";

export const SHOW_NEXT = "Show the next 20";

export const LEFT = "left";

export const SHOW_NEXT_NAME = /^Show the next 20 · (\d+) left$/;

export const DAEMON_WORDS = "Legion daemon";

export function daemonName(project: string): string {
  return `${DAEMON_WORDS} · ${project}`;
}

export const KIND_WORDS = {
  ask: "Question",
  comment: "Comment",
  message: "Message",
  messageTo: "Message to",
  text: "Comment on text",
} as const;

export const GONE_NODE = "On text deleted in Graph";

export const OPEN_IN_CONVERSATION = "Open in Conversation";

export const MAIN_LINE = "Open a thread from the list, or start one with New thread.";

export const BACK_TO_LIST = "Back to the list";

export const NOT_FOUND_LINE = "This issue holds no thread at this address.";

export const CHOOSER = "Agent";

export const CHOOSER_FILTER = "Filter agents";

export const NEW_THREAD_BOX = "Message";

export const REPLY_BOX = "Reply";

export const SEND = "Send";

export const REPLY = "Reply";

export const EDIT = "Edit";

export const SELECTORS = {
  choices: "[data-thread-choices]",
  list: "[data-thread-list]",
  row: "[data-thread-row]",
  kind: "[data-thread-kind]",
  firstLine: "[data-thread-first-line]",
  person: "[data-thread-person]",
  activity: "[data-thread-activity] time[datetime]",
  mark: "[data-thread-mark]",
  gone: "[data-thread-gone]",
  main: "[data-thread-main]",
  record: "[data-thread-record]",
  quote: "[data-thread-quote]",
  entry: "[data-thread-entry]",
  box: "[data-thread-box]",
  newThread: "[data-new-thread]",
  nodeLink: "[data-thread-node-link]",
} as const;

export function threadsPath(key: string, id?: string): string {
  return id === undefined ? `/issues/${key}/threads` : `/issues/${key}/threads/${id}`;
}

export function threadsToggle(page: Page): Locator {
  return presetRow(page).getByRole("button", { exact: true, name: THREADS });
}

export function threadsMenuItem(page: Page): Locator {
  return presetMenu(page).getByRole("radio", { name: new RegExp(`^${THREADS}( |$)`) });
}

export function threadsCount(page: Page): Locator {
  return presetRow(page).locator(`[data-preset-count="${THREADS_TOKEN}"]`);
}

export function threadsView(page: Page): Locator {
  return issuePage(page).getByRole("region", { exact: true, name: THREADS });
}

export function threadsList(page: Page): Locator {
  return threadsView(page).locator(SELECTORS.list);
}

export function threadsMain(page: Page): Locator {
  return threadsView(page).locator(SELECTORS.main);
}

export function choiceButton(page: Page, choice: Choice): Locator {
  return threadsView(page)
    .locator(SELECTORS.choices)
    .getByRole("button", { exact: true, name: CHOICES[choice] });
}

export function threadRows(page: Page): Locator {
  return threadsList(page).locator(SELECTORS.row);
}

export function threadRow(page: Page, id: string): Locator {
  return threadsList(page).locator(`${SELECTORS.row}[data-thread-row="${id}"]`);
}

export function showNextControl(page: Page): Locator {
  return threadsList(page).getByRole("button", { name: SHOW_NEXT_NAME });
}

export function openedRecord(page: Page): Locator {
  return threadsView(page).locator(SELECTORS.record);
}

export function recordEntry(page: Page, id: string): Locator {
  return openedRecord(page).locator(`${SELECTORS.entry}[data-thread-entry="${id}"]`);
}

export function recordBox(page: Page, which: string): Locator {
  return openedRecord(page).locator(`${SELECTORS.box}[data-thread-box="${which}"]`);
}

export function newThreadPanel(page: Page): Locator {
  return threadsView(page).locator(SELECTORS.newThread);
}

export function backToList(page: Page): Locator {
  return threadsView(page).getByRole("button", { exact: true, name: BACK_TO_LIST });
}

export const READER = "alice";

export const OTHER = "bob";

export const PLANNER: Actor = {
  id: "threads-planner",
  kind: "session",
  origin: { session_title: "Planner (threads)" },
};

export const REVIEWER: Actor = {
  id: "threads-reviewer",
  kind: "session",
  origin: { session_title: "Reviewer (threads)" },
};

export const TESTER: Actor = {
  id: "threads-tester",
  kind: "session",
  origin: { session_title: "Tester (threads)" },
};

function as(actor: Actor) {
  return { actor, as: "agent" as const };
}

const QUOTES = {
  agentText: "counts what is new",
  filler: [
    "reads three routes",
    "names who is in the thread",
    "opens the whole thread",
    "keeps the pages it drew",
  ],
  text: "merges them by last activity",
} as const;

const SPEC_TEXT = [
  ":::requirement{#r1}",
  "The list reads three routes and merges them by last activity.",
  ":::",
  "",
  ":::requirement{#r2}",
  "Each row names who is in the thread and counts what is new.",
  ":::",
  "",
  ":::requirement{#r3}",
  "A press opens the whole thread, and the list keeps the pages it drew.",
  ":::",
  "",
].join("\n");

export const LONG_FIRST_LINE =
  "This first line runs well past the width of any row the list can draw, because a row shows " +
  "the first line of its root and cuts it at a word with an ellipsis where the line is longer " +
  "than the row, so a reader sees where the words stop and that more of them follow in the thread.";

type Filler = "ask" | "comment" | "message" | "text";

const FILLERS = {
  after: ["message", "comment", "ask", "comment", "text", "message", "comment", "ask", "comment"],
  before: [
    "comment",
    "ask",
    "message",
    "comment",
    "ask",
    "message",
    "comment",
    "ask",
    "message",
    "comment",
    "text",
    "message",
    "comment",
    "ask",
    "comment",
    "text",
    "message",
    "ask",
    "comment",
    "message",
  ],
  between: ["comment", "ask", "message", "text", "comment", "ask", "message", "comment", "ask"],
} as const satisfies Record<string, readonly Filler[]>;

export interface ThreadsSeed {
  readonly key: string;
  readonly project: string;
  readonly second: { readonly key: string; readonly note: string } | null;
  readonly messages: {
    readonly first: string;
    readonly firstAgentReply: string;
    readonly firstPersonReply: string;
    readonly firstLate: readonly [string, string];
    readonly second: string;
    readonly third: string;
    readonly fourth: string;
    readonly note: string;
    readonly agents: string;
    readonly agentsReply: string;
    readonly daemon: string;
    readonly quoting: string;
    readonly quotingReply: string;
  };
  readonly comments: {
    readonly remark: string;
    readonly text: string;
    readonly textReply: string;
    readonly textQuote: string;
    readonly agentText: string;
    readonly agentsTalk: string;
    readonly status: string;
    readonly post: string;
    readonly postReply: string;
    readonly postQuote: string;
    readonly postAnswer: string;
    readonly deleted: string;
    readonly oldestFiller: string;
  };
  readonly asks: {
    readonly open: string;
    readonly openReply: string;
    readonly resolved: string | null;
    readonly settled: string;
  };
  readonly names: readonly string[];
}

async function writeFiller(key: string, kind: Filler, index: number): Promise<string> {
  const n = index + 1;
  switch (kind) {
    case "comment":
      return (await createComment(key, { body: `Filler comment ${n} on the list.` })).id;
    case "text":
      return (
        await createComment(
          key,
          {
            anchor: { artifact: "spec", quote: QUOTES.filler[index % QUOTES.filler.length] ?? "" },
            body: `Filler note ${n} on the spec's words.`,
          },
          as(PLANNER)
        )
      ).id;
    case "ask": {
      const ask = await createAsk(key, { question: `Filler question ${n}?` }, as(PLANNER));
      await answerAsk(ask.id, {
        expected_edited_at: null,
        selected: [],
        text: `Filler answer ${n}.`,
      });
      return ask.id;
    }
    case "message":
      return (
        await createMessage(key, {
          body: `Filler message ${n} to the planner.`,
          delivery: "aside",
          target: "role:planner",
        })
      ).id;
  }
}

async function writeFillers(
  key: string,
  kinds: readonly Filler[],
  from: number
): Promise<string[]> {
  const ids: string[] = [];
  for (const [at, kind] of kinds.entries()) ids.push(await writeFiller(key, kind, from + at));
  return ids;
}

const PAST_TWO_HUNDRED = 205;

async function seedSecondIssue(
  project: string
): Promise<{ readonly key: string; readonly note: string }> {
  const issue = await createIssue({ project, title: "Threads past the newest 200 events" });
  const note = await createMessage(
    issue.key,
    { body: "The second issue's note to its people." },
    as(PLANNER)
  );
  await putIssueState(issue.key, { last_read_seq: (await getIssue(issue.key)).last_seq });
  const root = await createComment(
    issue.key,
    { body: "The event log of this issue." },
    as(REVIEWER)
  );
  for (let at = 1; at < PAST_TWO_HUNDRED; at += 10) {
    await Promise.all(
      Array.from({ length: Math.min(10, PAST_TWO_HUNDRED - at) }, (_unused, step) =>
        createComment(
          issue.key,
          { body: `Event ${at + step} of the log.`, reply_to: root.id },
          as(REVIEWER)
        )
      )
    );
  }
  await createMessage(
    issue.key,
    { body: "A reply after the newest 200 events began.", in_reply_to: note.id },
    as(REVIEWER)
  );
  return { key: issue.key, note: note.id };
}

async function writeResolvedQuestion(key: string): Promise<string> {
  const question = await createAsk(
    key,
    { question: "Does a resolved question keep its place in Waiting on me?" },
    as(PLANNER)
  );
  await createComment(key, { ask_id: question.id, body: "By its reply or by its resolution?" });
  await createComment(
    key,
    { ask_id: question.id, body: "By its newest reply, as the route orders it." },
    as(PLANNER)
  );
  return question.id;
}

export async function seedThreads(
  options: { readonly resolved?: boolean; readonly second?: boolean } = {}
): Promise<ThreadsSeed> {
  const project = `P${randomUUID().replaceAll("-", "").slice(0, 8).toUpperCase()}`;
  const daemon: Actor = { id: `legion-daemon:${project}`, kind: "session" };
  await createProject({ key: project, name: "Threads" });
  const issue = await createIssue({ project, spec: SPEC_TEXT, title: "Threads of one issue" });
  const key = issue.key;

  const post = await createComment(key, {
    body: "The list reads three routes.\n\nEach route answers twenty threads at a time.",
  });
  const postReply = await createComment(
    key,
    { body: "Twenty is the size the server holds to.", reply_to: post.id },
    { login: OTHER }
  );
  const postQuote = await replyToCommentBlock(
    key,
    post.id,
    "b2",
    { body: "Why twenty and not fifty?", occurrence: 0, quote: "twenty threads" },
    as(PLANNER)
  );
  const postAnswer = await createComment(
    key,
    { body: "Fifty would not fit the first screen.", reply_to: postQuote.id },
    as(REVIEWER)
  );

  const oldestFiller = await writeFiller(key, FILLERS.before[0], 0);
  const deleted = await createComment(key, {
    body: "A reply the reader takes back.",
    reply_to: oldestFiller,
  });
  await deleteComment(deleted.id);
  let written = 1;
  written += (await writeFillers(key, FILLERS.before.slice(1), written)).length;

  const note = await createMessage(
    key,
    { body: "The planner reads the spec before it writes the plan." },
    as(PLANNER)
  );
  const agentsTalk = await createComment(
    key,
    { body: "The plan needs one more task." },
    as(REVIEWER)
  );
  await createComment(key, { body: "Added it.", reply_to: agentsTalk.id }, as(PLANNER));
  const status = await createComment(key, { body: "Status: the plan is written." }, as(PLANNER));
  const agents = await createMessage(
    key,
    { body: "Which reads does the list send?", delivery: "aside", target: `session:${PLANNER.id}` },
    as(REVIEWER)
  );
  const agentsReply = await createMessage(
    key,
    { body: "Three pages and the events.", in_reply_to: agents.id },
    as(PLANNER)
  );
  const agentText = await createComment(
    key,
    {
      anchor: { artifact: "spec", quote: QUOTES.agentText },
      body: "This count needs the events read.",
    },
    as(REVIEWER)
  );

  const settled = await createAsk(
    key,
    { question: "Does the list keep its pages on a refresh?" },
    as(PLANNER)
  );
  await answerAsk(settled.id, {
    expected_edited_at: null,
    selected: [],
    text: "Yes, every page stays.",
  });
  await createComment(key, { ask_id: settled.id, body: "Noted." }, as(PLANNER));
  await createComment(key, { ask_id: settled.id, body: "Thank you." });

  const fourth = await createMessage(
    key,
    { body: "Does Agents list the agents' notes?", delivery: "aside", target: "role:planner" },
    { login: OTHER }
  );
  const fourthReply = await createMessage(
    key,
    { body: "No, only the threads between agents.", in_reply_to: fourth.id },
    as(PLANNER)
  );
  await createMessage(key, {
    body: "Good, that keeps it short.",
    in_reply_to: fourthReply.id,
  });

  const text = await createComment(key, {
    anchor: { artifact: "spec", quote: QUOTES.text },
    body: "Is a tie broken by the id?",
  });
  const textReply = await createComment(
    key,
    { body: "Yes, the larger id comes first.", reply_to: text.id },
    as(PLANNER)
  );
  const textQuote = await replyToCommentBlock(
    key,
    textReply.id,
    "b1",
    { body: "Which id, the root's?", occurrence: 0, quote: "larger id" },
    as(REVIEWER)
  );

  const first = await createMessage(key, {
    body: "Can the list show who is in each thread?",
    delivery: "aside",
    target: "role:planner",
  });
  const firstAgentReply = await createMessage(
    key,
    { body: "Yes, each author once.", in_reply_to: first.id },
    as(PLANNER)
  );
  const firstPersonReply = await createMessage(key, {
    body: "In the order they first wrote?",
    in_reply_to: firstAgentReply.id,
  });

  const open = await createAsk(
    key,
    { question: "Should Waiting on me leave out the daemon's threads?" },
    as(PLANNER)
  );
  const openReply = await createComment(key, {
    ask_id: open.id,
    body: "Which threads does it begin?",
  });

  const third = await createMessage(
    key,
    { body: "How many rows does a page draw?", delivery: "aside", target: "role:reviewer" },
    { login: OTHER }
  );

  const between = await writeFillers(key, FILLERS.between, written);
  written += between.length;

  await putIssueState(key, { last_read_seq: (await getIssue(key)).last_seq });

  await createMessage(key, { body: "Twenty rows.", in_reply_to: third.id }, as(REVIEWER));
  await createComment(key, { ask_id: open.id, body: "The ones its session begins." }, as(PLANNER));
  const firstLate = [
    (
      await createMessage(
        key,
        { body: "Yes, in that order.", in_reply_to: firstPersonReply.id },
        as(PLANNER)
      )
    ).id,
    (
      await createMessage(
        key,
        { body: "And each name once.", in_reply_to: firstPersonReply.id },
        as(PLANNER)
      )
    ).id,
  ] as const;

  const daemonRoot = await createMessage(key, { body: "Planning started." }, as(daemon));
  await createMessage(key, { body: "Thank you.", in_reply_to: daemonRoot.id });
  await createMessage(
    key,
    { body: "The plan is on its way.", in_reply_to: daemonRoot.id },
    as(PLANNER)
  );

  const resolved = options.resolved === true ? await writeResolvedQuestion(key) : null;

  const remark = await createComment(key, {
    body: "The list should name the daemon by its project.",
  });
  await createComment(
    key,
    { body: "It names it by its words and the key.", reply_to: remark.id },
    as(PLANNER)
  );
  await createComment(key, { body: "Noted.", reply_to: remark.id }, as(daemon));

  if (resolved !== null) {
    await resolveAsk(resolved, { kind: "resolved", reason: "Settled in the remark." }, as(PLANNER));
  }

  const second = await createMessage(key, {
    body: `${LONG_FIRST_LINE}\n\nThe rest of the message.`,
    delivery: "aside",
    target: "role:reviewer",
  });
  const secondReply = await createMessage(
    key,
    { body: "Agreed.", in_reply_to: second.id },
    as(REVIEWER)
  );
  await createMessage(key, { body: "Then I will write it so.", in_reply_to: secondReply.id });

  const quoting = await createMessage(key, {
    body: "The row draws its first line.\n\nThe line is cut at a word with an ellipsis.",
    delivery: "aside",
    target: "role:tester",
  });
  const quotingReply = await replyToMessageBlock(
    key,
    quoting.id,
    "b2",
    { body: "Cut where, at the row's edge?", occurrence: 0, quote: "cut at a word" },
    as(TESTER)
  );

  await writeFillers(key, FILLERS.after, written);

  const secondIssue = options.second === true ? await seedSecondIssue(project) : null;
  const titles = [PLANNER, REVIEWER, TESTER].map((agent) => agent.origin?.session_title ?? "");
  return {
    asks: { open: open.id, openReply: openReply.id, resolved, settled: settled.id },
    comments: {
      agentText: agentText.id,
      agentsTalk: agentsTalk.id,
      deleted: deleted.id,
      oldestFiller,
      post: post.id,
      postAnswer: postAnswer.id,
      postQuote: postQuote.id,
      postReply: postReply.id,
      remark: remark.id,
      status: status.id,
      text: text.id,
      textQuote: textQuote.id,
      textReply: textReply.id,
    },
    key,
    messages: {
      agents: agents.id,
      agentsReply: agentsReply.id,
      daemon: daemonRoot.id,
      first: first.id,
      firstAgentReply: firstAgentReply.id,
      firstLate,
      firstPersonReply: firstPersonReply.id,
      fourth: fourth.id,
      note: note.id,
      quoting: quoting.id,
      quotingReply: quotingReply.id,
      second: second.id,
      third: third.id,
    },
    names: [
      READER,
      OTHER,
      ...titles,
      ...titles.map(agentRoleWord),
      "planner",
      "reviewer",
      "tester",
      project,
      key,
      ...(secondIssue === null ? [] : [secondIssue.key]),
      DAEMON_WORDS,
    ],
    project,
    second: secondIssue,
  };
}

export const LIVE_PLANNER: FakeSession = {
  capabilities: ["steer", "aside", "btw"],
  dir: "/workspaces/planner",
  roles: ["planner"],
  session_id: PLANNER.id,
  title: PLANNER.origin?.session_title ?? PLANNER.id,
};

export async function seedParties(seed: ThreadsSeed): Promise<void> {
  await setLiveSessions([{ ...LIVE_PLANNER, last_seen: Date.now() - 5_000 }]);
  await putIssueRoleHolders(seed.key, [{ role: "reviewer", session: REVIEWER.id }]);
}

export async function readAs<T>(path: string, login: string = READER): Promise<T> {
  const response = await fetch(new URL(path, baseUrl), { headers: await userHeaders(login) });
  if (!response.ok) {
    throw new Error(`GET ${path} failed: ${response.status} ${await response.text()}`);
  }
  return (await response.json()) as T;
}

export type Route = "asks" | "comments" | "messages";

export interface Entry {
  readonly id: string;
  readonly author: Actor;
  readonly at: string;
  readonly answers: string | null;
  readonly body: string;
  readonly quote: string | null;
  readonly target: string | null;
  readonly joins: boolean;
}

export interface ThreadRecord {
  readonly id: string;
  readonly threadId: string;
  readonly route: Route;
  readonly kind: "ask" | "comment" | "message";
  readonly onText: boolean;
  readonly quote: string | null;
  readonly root: Entry;
  readonly entries: readonly Entry[];
  readonly ids: ReadonlySet<string>;
  readonly lastActivity: string;
}

export interface ServerThread {
  readonly id: string;
  readonly route: Route;
  readonly lastActivity: string;
  readonly records: readonly ThreadRecord[];
  readonly entries: readonly Entry[];
  readonly waitsOnReader: boolean;
}

export interface RoutePage {
  readonly threads: readonly ServerThread[];
  readonly before: string | null;
  readonly remaining: number;
}

function quoteOf(block: { readonly quote?: string } | null): string | null {
  const quote = block?.quote ?? "";
  return quote === "" ? null : quote;
}

function recordsOf(
  thread: Omit<ServerThread, "records" | "entries" | "waitsOnReader">,
  kind: ThreadRecord["kind"],
  root: Entry,
  replies: readonly Entry[],
  rootQuote: string | null
): { records: ThreadRecord[]; entries: Entry[] } {
  const entries = [root, ...[...replies].sort((one, two) => compareTimestamps(one.at, two.at))];
  const built = new Map<string, { entries: Entry[]; onText: boolean; quote: string | null }>();
  const recordOf = new Map<string, string>();
  built.set(root.id, { entries: [root], onText: rootQuote !== null, quote: rootQuote });
  recordOf.set(root.id, root.id);
  for (const entry of entries.slice(1)) {
    const parent = recordOf.get(entry.answers ?? root.id) ?? root.id;
    const parentRecord = built.get(parent);
    if (entry.quote !== null && parentRecord?.onText !== true) {
      built.set(entry.id, { entries: [entry], onText: true, quote: entry.quote });
      recordOf.set(entry.id, entry.id);
    } else {
      parentRecord?.entries.push(entry);
      recordOf.set(entry.id, parent);
    }
  }
  const whole = built.size === 1;
  const records = [...built].map(([id, record]): ThreadRecord => {
    const newest = record.entries.reduce(
      (latest, entry) => (compareTimestamps(entry.at, latest) > 0 ? entry.at : latest),
      record.entries[0]?.at ?? thread.lastActivity
    );
    return {
      entries: record.entries,
      id,
      ids: new Set(record.entries.map((entry) => entry.id)),
      kind,
      lastActivity: whole ? thread.lastActivity : newest,
      onText: record.onText,
      quote: record.quote,
      root: record.entries[0] ?? root,
      route: thread.route,
      threadId: thread.id,
    };
  });
  records.sort(
    (one, two) =>
      compareTimestamps(two.lastActivity, one.lastActivity) || (two.id > one.id ? 1 : -1)
  );
  return { entries, records };
}

function commentEntry(comment: CommentWithTrees, root: string | null): Entry {
  return {
    answers: root === null ? null : (comment.answers ?? root),
    at: comment.created_at,
    author: comment.author,
    body: comment.body,
    id: comment.id,
    joins: true,
    quote: quoteOf(comment.reply_block),
    target: null,
  };
}

function messageEntry(message: MessageWithTrees): Entry {
  return {
    answers: message.in_reply_to,
    at: message.created_at,
    author: message.author,
    body: message.body,
    id: message.id,
    joins: true,
    quote: quoteOf(message.reply_block),
    target: message.target,
  };
}

interface PageQuery {
  readonly author?: string;
  readonly before?: string;
  readonly person?: "in" | "none";
}

export async function readRoutePage(
  key: string,
  route: Route,
  query: PageQuery,
  reader: string = READER
): Promise<RoutePage> {
  const shared = { author: query.author, before: query.before, limit: 20, order: "activity" };
  if (route === "comments") {
    const page = await readAs<CommentThreadPage>(
      routeUrl("/api/v1/issues/{key}/comments", { key }, { ...shared, person: query.person }),
      reader
    );
    return {
      before: page.before,
      remaining: page.remaining,
      threads: (page.threads ?? []).map((row) => {
        const thread = { id: row.comment.id, lastActivity: row.last_activity_at, route };
        const built = recordsOf(
          thread,
          "comment",
          commentEntry(row.comment, null),
          (row.replies ?? []).map((reply) => commentEntry(reply, row.comment.id)),
          row.comment.anchor?.quote ?? null
        );
        return { ...thread, ...built, waitsOnReader: false };
      }),
    };
  }
  if (route === "messages") {
    const page = await readAs<MessageThreadPage>(
      routeUrl("/api/v1/issues/{key}/messages", { key }, { ...shared, person: query.person }),
      reader
    );
    return {
      before: page.before,
      remaining: page.remaining,
      threads: (page.threads ?? []).map((row) => {
        const thread = { id: row.message.id, lastActivity: row.last_activity_at, route };
        const built = recordsOf(
          thread,
          "message",
          messageEntry(row.message),
          (row.replies ?? []).map(messageEntry),
          null
        );
        return { ...thread, ...built, waitsOnReader: false };
      }),
    };
  }
  const page = await readAs<AskThreadPage>(
    routeUrl("/api/v1/issues/{key}/asks", { key }, { ...shared, thread: "1" }),
    reader
  );
  return {
    before: page.before,
    remaining: page.remaining,
    threads: (page.threads ?? []).map((row) => {
      const thread = { id: row.id, lastActivity: row.last_activity_at, route };
      const root: Entry = {
        answers: null,
        at: row.created_at,
        author: row.author,
        body: row.question,
        id: row.id,
        joins: true,
        quote: null,
        target: null,
      };
      const replies: Entry[] = (row.thread?.replies ?? []).map((reply) =>
        commentEntry(reply, row.id)
      );
      if (row.answer !== null) {
        replies.push({
          answers: row.id,
          at: row.answer.at,
          author: { id: row.answer.user, kind: "user" },
          body: row.answer.text ?? "",
          id: `${row.id}#answer`,
          joins: true,
          quote: null,
          target: null,
        });
      }
      if (row.resolution !== undefined) {
        replies.push({
          answers: row.id,
          at: row.resolution.at,
          author: row.resolution.actor,
          body: row.resolution.reason,
          id: `${row.id}#resolution`,
          joins: false,
          quote: null,
          target: null,
        });
      }
      const built = recordsOf(thread, "ask", root, replies, row.anchor?.quote ?? null);
      return {
        ...thread,
        ...built,
        waitsOnReader: row.state === "open" && row.waiting_on_person === reader,
      };
    }),
  };
}

export interface ChoicePage {
  readonly rows: readonly ThreadRecord[];
  readonly left: number;
}

type RouteReader = (before: string | undefined) => Promise<RoutePage>;

function allOrder(
  one: { readonly record: ThreadRecord; readonly thread: ServerThread },
  two: { readonly record: ThreadRecord; readonly thread: ServerThread }
): number {
  return (
    compareTimestamps(two.thread.lastActivity, one.thread.lastActivity) ||
    (two.thread.id === one.thread.id
      ? compareTimestamps(two.record.lastActivity, one.record.lastActivity) ||
        (two.record.id > one.record.id ? 1 : -1)
      : two.thread.id > one.thread.id
        ? 1
        : -1)
  );
}

async function mergedPages(
  routes: readonly RouteReader[],
  keep: (record: ThreadRecord, thread: ServerThread) => boolean
): Promise<ChoicePage[]> {
  type Row = { readonly record: ThreadRecord; readonly thread: ServerThread };
  const state = await Promise.all(
    routes.map(async (read) => ({ page: await read(undefined), read, rows: [] as Row[] }))
  );
  const take = (route: (typeof state)[number]) => {
    for (const thread of route.page.threads) {
      for (const record of thread.records) {
        if (keep(record, thread)) route.rows.push({ record, thread });
      }
    }
  };
  for (const route of state) take(route);
  const drawn = new Set<string>();
  const pages: ChoicePage[] = [];
  for (;;) {
    const undrawn = state
      .flatMap((route) => route.rows)
      .filter((row) => !drawn.has(row.record.id))
      .sort(allOrder);
    const rows = undrawn.slice(0, 20).map((row) => row.record);
    for (const record of rows) drawn.add(record.id);
    const left =
      undrawn.length - rows.length + state.reduce((sum, route) => sum + route.page.remaining, 0);
    pages.push({ left, rows });
    if (left === 0 || rows.length === 0) return pages;
    for (const route of state) {
      const waiting = route.rows.filter((row) => !drawn.has(row.record.id)).length;
      if (waiting < 20 && route.page.before !== null) {
        route.page = await route.read(route.page.before);
        take(route);
      }
    }
  }
}

function threeRoutes(key: string, author?: string): RouteReader[] {
  return [
    (before) => readRoutePage(key, "comments", { author, before, person: "in" }),
    (before) => readRoutePage(key, "messages", { author, before, person: "in" }),
    (before) => readRoutePage(key, "asks", { author, before }),
  ];
}

export function allPages(key: string): Promise<ChoicePage[]> {
  return mergedPages(threeRoutes(key), () => true);
}

export function minePages(key: string, reader: string = READER): Promise<ChoicePage[]> {
  return mergedPages(threeRoutes(key, reader), (record) =>
    record.entries.some((entry) => isViewer(entry.author, reader))
  );
}

export function agentsPages(key: string): Promise<ChoicePage[]> {
  return mergedPages(
    [(before) => readRoutePage(key, "messages", { before, person: "none" })],
    () => true
  );
}

export async function allThreads(key: string): Promise<ReadonlyMap<string, ServerThread>> {
  const threads = new Map<string, ServerThread>();
  for (const route of threeRoutes(key)) {
    for (let page = await route(undefined); ; page = await route(page.before ?? undefined)) {
      for (const thread of page.threads) threads.set(thread.id, thread);
      if (page.before === null) break;
    }
  }
  return threads;
}

export async function allFirstPages(key: string): Promise<ReadonlySet<string>> {
  const pages = await Promise.all(threeRoutes(key).map((route) => route(undefined)));
  return new Set(pages.flatMap((page) => page.threads.map((thread) => thread.id)));
}

export function isDaemon(author: Actor | undefined, project: string): boolean {
  return author?.kind === "session" && author.id === `legion-daemon:${project}`;
}

export async function waitingPages(
  key: string,
  project: string
): Promise<{ readonly rows: readonly MyReplyRow[]; readonly pages: readonly ChoicePage[] }> {
  const threads = await allThreads(key);
  const rows = ((await listMyReplies({ issue: key, state: "unread" })).rows ?? []).filter(
    (row) => !isDaemon(row.root_author, project)
  );
  const pages: ChoicePage[] = [];
  for (let at = 0; at === 0 || at < rows.length; at += 20) {
    const page = rows.slice(at, at + 20);
    pages.push({
      left: rows.length - at - page.length,
      rows: page.flatMap((row) => threads.get(row.thread_id)?.records ?? []),
    });
  }
  return { pages, rows };
}

export interface MarkReads {
  readonly reader: string;
  readonly replies: readonly MyReplyRow[];
  readonly lastReadSeq: number;
  readonly events: readonly DispatchEvent[];
}

export async function markReads(key: string, reader: string = READER): Promise<MarkReads> {
  const [replies, state, events] = await Promise.all([
    listMyReplies({ issue: key, state: "unread" }),
    getMyState(reader),
    getIssueEvents(key, { limit: 200, order: "desc" }),
  ]);
  return {
    events,
    lastReadSeq: state[key]?.last_read_seq ?? 0,
    reader,
    replies: replies.rows ?? [],
  };
}

export const WRITE_EVENTS: Readonly<Record<string, true>> = {
  "ask.answered": true,
  "ask.opened": true,
  "ask.resolved": true,
  "comment.answered": true,
  "comment.created": true,
  "message.answered": true,
  "message.created": true,
};

function eventEntry(event: DispatchEvent): string | undefined {
  const payload: unknown = event.payload;
  if (typeof payload !== "object" || payload === null || !("id" in payload)) return undefined;
  return typeof payload.id === "string" ? payload.id : undefined;
}

export function markOf(
  record: ThreadRecord,
  thread: ServerThread,
  reads: MarkReads
): string | null {
  const wroteIn = thread.entries.some(
    (entry) => entry.joins && isViewer(entry.author, reads.reader)
  );
  if (wroteIn && !thread.waitsOnReader) {
    const row = reads.replies.find((one) => one.thread_id === record.threadId);
    if (row?.read_through === undefined) return null;
    const through = row.read_through;
    const count = record.entries.filter(
      (entry) => !isViewer(entry.author, reads.reader) && compareTimestamps(entry.at, through) > 0
    ).length;
    return count === 0 ? null : String(count);
  }
  const count = reads.events.filter((event) => {
    const entry = eventEntry(event);
    return (
      event.seq > reads.lastReadSeq &&
      WRITE_EVENTS[event.type] === true &&
      !isViewer(event.actor, reads.reader) &&
      entry !== undefined &&
      record.ids.has(entry)
    );
  }).length;
  const oldest = reads.events.reduce(
    (low, event) => Math.min(low, event.seq),
    Number.POSITIVE_INFINITY
  );
  const plus = reads.events.length === 200 && oldest > reads.lastReadSeq && oldest > 1;
  return count === 0 ? null : `${count}${plus ? "+" : ""}`;
}

export function authorName(actor: Actor, project: string): string {
  if (isDaemon(actor, project)) return daemonName(project);
  if (actor.kind === "session") return agentRoleWord(actor.origin?.session_title ?? actor.id);
  return actor.id;
}

function targetName(target: string, thread: ServerThread, project: string): string {
  const party = partyOfAddress(target);
  if (party?.kind === "role") return party.role;
  const id = party?.kind === "agent-session" ? party.session : target;
  const author = thread.entries.find(
    (entry) => entry.author.kind === "session" && entry.author.id === id
  )?.author;
  return authorName(author ?? { id, kind: "session" }, project);
}

export interface ExpectedRow {
  readonly id: string;
  readonly href: string;
  readonly kind: string;
  readonly firstLine: string;
  readonly people: readonly string[];
  readonly activity: string;
  readonly mark: string | null;
}

export function expectedRow(
  record: ThreadRecord,
  thread: ServerThread,
  reads: MarkReads,
  key: string,
  project: string
): ExpectedRow {
  const target = record.root.target;
  const kind =
    record.kind === "ask"
      ? KIND_WORDS.ask
      : record.kind === "comment"
        ? record.onText
          ? KIND_WORDS.text
          : KIND_WORDS.comment
        : target === null
          ? KIND_WORDS.message
          : `${KIND_WORDS.messageTo} ${targetName(target, thread, project)}`;
  const people: string[] = [];
  for (const entry of record.entries) {
    const name = authorName(entry.author, project);
    if (!people.includes(name)) people.push(name);
  }
  return {
    activity: record.lastActivity,
    firstLine: (record.root.body.split("\n")[0] ?? "").trim(),
    href: threadsPath(key, record.id),
    id: record.id,
    kind,
    mark: markOf(record, thread, reads),
    people,
  };
}

export async function chooserParties(key: string): Promise<
  readonly {
    readonly target: string;
    readonly title: string;
    readonly capabilities: readonly string[];
  }[]
> {
  const agents: Agent[] = await listAgents();
  const collaborators = await readAs<IssueCollaborators>(
    routeUrl("/api/v1/issues/{key}/collaborators", { key })
  );
  const text = { sessionText: (id: string, title: string | undefined) => title ?? id };
  return [
    ...mentionOptions(agents, text),
    ...stoppedRoleOptions(agents, collaborators.agents ?? [], text),
  ].map((option) => ({
    capabilities: option.capabilities,
    target: option.target,
    title: option.title,
  }));
}

export interface DrawnRow {
  readonly id: string;
  readonly hrefs: readonly string[];
  readonly kind: string;
  readonly firstLine: string;
  readonly people: readonly string[];
  readonly activity: string | null;
  readonly mark: string | null;
}

export function drawnRows(page: Page): Promise<DrawnRow[]> {
  return threadsList(page).evaluate((list, selectors) => {
    const text = (element: Element | null) =>
      (element?.textContent ?? "").replace(/\s+/g, " ").trim();
    return [...list.querySelectorAll(selectors.row)].map((row) => ({
      activity: row.querySelector(selectors.activity)?.getAttribute("datetime") ?? null,
      firstLine: text(row.querySelector(selectors.firstLine)),
      hrefs: [...row.querySelectorAll("a")].map((link) => link.getAttribute("href") ?? ""),
      id: row.getAttribute("data-thread-row") ?? "",
      kind: text(row.querySelector(selectors.kind)),
      mark:
        row.querySelector(selectors.mark) === null ? null : text(row.querySelector(selectors.mark)),
      people: [...row.querySelectorAll(selectors.person)].map(text),
    }));
  }, SELECTORS);
}

export async function pressThreads(page: Page): Promise<void> {
  await presetRow(page).waitFor();
  // The view row is mounted and chooses toggles or one chooser synchronously from viewport width.
  if ((await presetChooser(page).count()) > 0) {
    await presetChooser(page).click();
    await expect(threadsMenuItem(page), "the view row's menu holds no Threads").toHaveCount(1);
    await threadsMenuItem(page).click();
    return;
  }
  await expect(threadsToggle(page), "the view row draws no control named Threads").toHaveCount(1);
  await threadsToggle(page).click();
}

export async function expectThreadsDrawn(page: Page, where: string): Promise<void> {
  await expect(threadsView(page), `${where} draws no Threads view`).toBeVisible();
}

export async function loadThreads(page: Page, key: string, id?: string): Promise<void> {
  await page.goto(threadsPath(key, id));
  await expect(issuePage(page), `${threadsPath(key, id)} drew no [data-issue-page]`).toHaveCount(1);
  await expectThreadsDrawn(page, threadsPath(key, id));
}

export async function pickChoice(page: Page, choice: Choice): Promise<void> {
  await expect(
    choiceButton(page, choice),
    `Threads draws no choice ${CHOICES[choice]}`
  ).toHaveCount(1);
  await choiceButton(page, choice).click();
  await expect(choiceButton(page, choice)).toHaveAttribute("aria-pressed", "true");
}

export async function expectRowsDrawn(page: Page, where: string): Promise<number> {
  await expect(threadRows(page).first(), `${where} draws no row`).toBeVisible();
  return threadRows(page).count();
}

export async function leftNumber(page: Page): Promise<number> {
  const control = showNextControl(page);
  // Callers settle the current page's rows first, and the paging control renders in the same commit.
  if ((await control.count()) === 0) return 0;
  const name = ((await control.textContent()) ?? "").replace(/\s+/g, " ").trim();
  return Number(SHOW_NEXT_NAME.exec(name)?.[1] ?? Number.NaN);
}

export async function drawEveryPage(
  page: Page,
  where: string
): Promise<{ readonly pages: string[][]; readonly left: number[] }> {
  const pages: string[][] = [];
  const left: number[] = [];
  let seen = 0;
  await expectRowsDrawn(page, where);
  for (;;) {
    const rows = await drawnRows(page);
    pages.push(rows.slice(seen).map((row) => row.id));
    seen = rows.length;
    left.push(await leftNumber(page));
    // The rows of the current page have settled above, and the paging control renders in the same commit.
    if ((await showNextControl(page).count()) === 0) return { left, pages };
    await showNextControl(page).click();
    await expect
      .poll(() => threadRows(page).count(), {
        message: `${where}: the control under the rows drew no next row`,
      })
      .toBeGreaterThan(seen);
  }
}

export async function openRow(page: Page, key: string, id: string): Promise<void> {
  const row = threadRow(page, id);
  await expect(row, `the list draws no row of ${id}`).toHaveCount(1);
  await row.getByRole("link").click();
  await expect(page).toHaveURL(new RegExp(`${threadsPath(key, id)}$`));
  await expect(openedRecord(page), `the row of ${id} opened no record`).toHaveAttribute(
    "data-thread-record",
    id
  );
}

export interface DrawnEntry {
  readonly id: string;
  readonly depth: number;
  readonly left: number;
  readonly text: string;
  readonly time: string | null;
  readonly edit: boolean;
}

export function drawnEntries(page: Page): Promise<DrawnEntry[]> {
  return openedRecord(page).evaluate(
    (record, { edit, entry }) =>
      [...record.querySelectorAll(entry)].map((element) => ({
        depth: Number(element.getAttribute("data-depth")),
        edit: [...element.querySelectorAll("button")].some(
          (button) => (button.textContent ?? "").trim() === edit
        ),
        id: element.getAttribute("data-thread-entry") ?? "",
        left: element.getBoundingClientRect().left,
        text: (element.textContent ?? "").replace(/\s+/g, " ").trim(),
        time: element.querySelector("time")?.getAttribute("datetime") ?? null,
      })),
    { edit: EDIT, entry: SELECTORS.entry }
  );
}

export function cutAtWord(drawn: string, whole: string): boolean {
  if (drawn === whole) return true;
  if (!drawn.endsWith("…")) return false;
  const stem = drawn.slice(0, -1).trimEnd();
  return stem.length > 0 && whole.startsWith(stem) && /\s/.test(whole.charAt(stem.length));
}
