import type {
  Actor,
  AskRead,
  AskThreadPage,
  AskThreadRow,
  IssueAskRow,
  MyReplyRow,
} from "@legion/contracts";
import { MAX_THREAD_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import type { CommentWithTrees, MeInbox, MeInboxEntry } from "@legion/contracts/dispatch-api-v2";
import { hasContainerDirective } from "@legion/proof-editor/markdown-directives";
import { INBOX_WAITING_ON_ANYONE, INBOX_WAITING_ON_ME } from "../../../web/src/api/inbox-one-read";
import type { Result } from "../../../web/src/api/paths";
import { compareTimestamps, isTimestamp } from "../../../web/src/lib/timestamps";
import {
  type Ask,
  answers,
  type Endpoint,
  getEndpoint,
  jsonBody,
  named,
  refusal,
  singleQuery,
  UnmodelledQuery,
  UnmodelledRequest,
} from "../endpoint";
import { closeWithdrawal, heldIssue } from "../issue-state";
import {
  type AgentConversation,
  type AskThread,
  canonicalLogin,
  conversationSession,
  type DirectPost,
  replyStore,
  type ThreadReply,
  type World,
} from "../world";
import { agentStates } from "./agents";

export function tree(text: string) {
  return { content: [{ content: [{ text, type: "text" }], type: "paragraph" }], type: "doc" };
}

function actor(who: Actor): Actor {
  return who.kind === "user" ? { ...who, proven: true } : who;
}

function answeredAt(thread: AskThread): string {
  return new Date(Date.parse(thread.at) + 500).toISOString();
}

function threadLogin(value: string): string {
  const trimmed = value.replace(/^[ \t\n\v\f\r]+|[ \t\n\v\f\r]+$/gu, "");
  return Array.from(trimmed, (letter) => (letter === "\u0130" ? "i" : letter.toLowerCase())).join(
    ""
  );
}

function isOwnWrite(author: Actor, login: string): boolean {
  return author.kind === "user" && threadLogin(author.id) === login;
}

function previewLine(body: string): string {
  const mark = body.startsWith("\uFEFF") ? "\uFEFF" : "";
  const rest = body.slice(mark.length);
  const first =
    rest
      .split("\n")
      .map((line) => line.replace(/^[ \t\r]+/u, ""))
      .find((line) => /\P{White_Space}/u.test(line)) ?? "";
  const preview = rest.startsWith(first) ? mark + first : first;
  const characters = [...preview];
  return characters.length > 160 ? `${characters.slice(0, 159).join("")}…` : preview;
}

const readMarks = new WeakMap<World, Map<string, string>>();

const postedReplies = new WeakSet<ThreadReply>();

export function repliesOf(world: World, thread: AskThread): readonly ThreadReply[] {
  const added = replyStore(world).get(thread.id);
  if (added === undefined) return thread.replies;
  return [...thread.replies, ...added].sort((left, right) => compareTimestamps(left.at, right.at));
}

function laterOf(left: string | null, right: string | undefined): string | null {
  if (right === undefined) return left;
  if (left === null) return right;
  return compareTimestamps(right, left) > 0 ? right : left;
}

type ThreadRow = MyReplyRow & NonNullable<MeInboxEntry["thread"]>;

function asksForTrees({ headers }: Ask): boolean {
  return headers.get("Dispatch-Trees") === "1";
}

function row(
  world: World,
  thread: AskThread,
  login: string,
  trees: boolean
): ThreadRow | undefined {
  const marked = readMarks.get(world)?.get(thread.id);
  if (thread.answer === null) return undefined;
  const answer = {
    at: answeredAt(thread),
    author: { id: thread.answer.by, kind: "user" } satisfies Actor,
    body: thread.answer.selected.join(", "),
    id: thread.id,
    kind: "answer",
  };
  const writes = [
    {
      at: thread.at,
      author: thread.author,
      body: thread.question,
      id: thread.id,
      kind: "question",
    },
    answer,
    ...repliesOf(world, thread).map((reply) => ({ ...reply, kind: "reply" })),
  ].sort((left, right) => compareTimestamps(left.at, right.at));
  const joinIndex = writes.findIndex(({ author }) => isOwnWrite(author, login));
  const joined = writes[joinIndex];
  if (joined === undefined) return undefined;

  const later = writes.slice(joinIndex + 1);
  const replies = later.filter(
    ({ author, kind }) => kind !== "question" && !isOwnWrite(author, login)
  );
  const last = replies.at(-1);
  if (last === undefined) return undefined;
  if (canonicalLogin(answer.author.id) === login && compareTimestamps(last.at, answer.at) < 0) {
    return undefined;
  }

  let through = laterOf(thread.readThrough, marked) ?? joined.at;
  for (const { at, author } of [joined, ...later]) {
    if (isOwnWrite(author, login) && compareTimestamps(at, through) > 0) through = at;
  }
  const unread = writes.filter(
    ({ at, author }) => !isOwnWrite(author, login) && compareTimestamps(at, through) > 0
  ).length;
  const firstLine = previewLine(last.body);
  const specId = thread.issue.spec?.id ?? null;
  return {
    ask_type: "question",
    issue: { key: thread.issue.key, title: thread.issue.title },
    kind: "ask",
    priority_from: null,
    project: thread.issue.project,
    question_document: specId,
    read_through: through,
    ref: `/issues/${thread.issue.key}/asks/${thread.id}`,
    reply: {
      author: actor(last.author),
      created_at: last.at,
      first_line: firstLine,
      ...(trees ? { first_line_tree: tree(firstLine) } : {}),
      id: last.id,
      kind: last.kind,
      question_document: specId,
    },
    resolved_priority: null,
    root_author: actor(thread.author),
    subject: thread.question,
    ...(trees ? { subject_tree: tree(thread.question) } : {}),
    thread_id: thread.id,
    unread: unread > 0,
    unread_count: unread,
    version: replies.length,
  } satisfies MyReplyRow;
}

export function unreadReplies(world: World, conversation: AgentConversation): DirectPost[] {
  const login = canonicalLogin(world.signedInAs.login);
  const through = conversation.readThrough;
  return conversation.replies.filter(
    ({ author, created_at: at }) =>
      !isOwnWrite(author, login) && (through === null || compareTimestamps(at, through) > 0)
  );
}

function agentRow(
  world: World,
  conversation: AgentConversation,
  trees: boolean
): ThreadRow | undefined {
  const last = conversation.replies.at(-1);
  if (last === undefined) return undefined;
  const id = conversationSession(conversation);
  const name = world.agentSessions.find((session) => session.session_id === id)?.title ?? id;
  const firstLine = previewLine(last.body);
  const unread = unreadReplies(world, conversation);
  return {
    kind: "agent",
    priority_from: null,
    question_document: null,
    ref: `/agents/${id}/live`,
    reply: {
      author: last.author,
      created_at: last.created_at,
      first_line: firstLine,
      ...(trees ? { first_line_tree: tree(firstLine) } : {}),
      id: last.id,
      kind: "reply",
      question_document: null,
    },
    resolved_priority: null,
    session: { id, name },
    subject: conversation.message.body,
    ...(trees ? { subject_tree: tree(conversation.message.body) } : {}),
    thread_id: conversation.message.id,
    unread: unread.length > 0,
    unread_count: unread.length,
    unread_reply_ids: unread.map((reply) => reply.id),
  } satisfies MyReplyRow;
}

interface InboxThread {
  readonly labels: readonly string[];
  readonly row: ThreadRow;
  readonly type: MeInboxEntry["type"];
}

function inboxThreads(world: World, trees: boolean, issue?: string): InboxThread[] {
  const login = canonicalLogin(world.signedInAs.login);
  const asks = world.threads
    .filter((thread) => issue === undefined || thread.issue.key === issue)
    .flatMap((thread): InboxThread[] => {
      const found = row(world, thread, login, trees);
      return found === undefined
        ? []
        : [{ labels: thread.issue.labels ?? [], row: found, type: "question" }];
    });
  const agents = (issue === undefined ? world.conversations : []).flatMap(
    (conversation): InboxThread[] => {
      const found = agentRow(world, conversation, trees);
      return found === undefined ? [] : [{ labels: [], row: found, type: "thread" }];
    }
  );
  return [...asks, ...agents].sort((left, right) =>
    compareTimestamps(right.row.reply.created_at, left.row.reply.created_at)
  );
}

export const myReplies = getEndpoint(
  "/api/v1/me/replies",
  (world, ask) => {
    const kinds = singleQuery(ask, "kind")?.split(",") ?? ["reply"];
    if (kinds.some((kind) => kind !== "reply" && kind !== "agent")) {
      throw new UnmodelledQuery(`unknown reply kind: ${kinds.join(",")}`);
    }
    const state = singleQuery(ask, "state") ?? "unread";
    if (state !== "unread" && state !== "inbox") {
      throw new UnmodelledQuery(`expected state=unread or state=inbox, got ${state}`);
    }
    const rawLimit = singleQuery(ask, "limit");
    const limit = rawLimit === undefined ? 0 : Number(rawLimit);
    if (rawLimit !== undefined && (!/^\d+$/u.test(rawLimit) || limit < 1 || limit > 200)) {
      throw new UnmodelledQuery(`invalid reply limit: ${rawLimit}`);
    }
    const issue = singleQuery(ask, "issue");
    const rows = inboxThreads(world, asksForTrees(ask), issue)
      .map(({ row }) => row)
      .filter((row) => kinds.includes(row.kind === "agent" ? "agent" : "reply"))
      .filter((row) => state === "inbox" || row.unread);
    return {
      as_of: world.at,
      limit,
      offset: 0,
      rows: limit > 0 ? rows.slice(0, limit) : rows,
      total: rows.length,
    };
  },
  ["issue", "kind", "limit", "state"]
);

export const myInbox: Endpoint = {
  answer: (world, ask) => {
    const shape = singleQuery(ask, "shape") ?? "list";
    if (shape !== "list" && shape !== "counts") {
      throw new UnmodelledQuery(`unknown Inbox shape: ${shape}`);
    }
    const waitingOn = singleQuery(ask, "waiting_on") ?? INBOX_WAITING_ON_ME;
    if (waitingOn !== INBOX_WAITING_ON_ME && waitingOn !== INBOX_WAITING_ON_ANYONE) {
      throw new UnmodelledQuery(`waiting_on=${waitingOn} names one person, whom no world holds`);
    }
    const threads = inboxThreads(world, asksForTrees(ask));
    const unread = threads.filter(({ row }) => row.unread);
    const byType: Record<string, number> = {};
    for (const { type } of unread) byType[type] = (byType[type] ?? 0) + 1;
    const counts = {
      asks_waiting: world.asksWaiting,
      by_type: byType,
      needs_you: world.asksWaiting + unread.length,
      threads_unread: unread.length,
    };
    const items: MeInboxEntry[] =
      shape === "counts"
        ? []
        : threads.map(
            ({ labels, row, type }): MeInboxEntry => ({
              at: row.reply.created_at,
              kind: "thread",
              labels: [...labels],
              thread: row,
              type,
            })
          );
    const body: MeInbox = { counts, items, ...(shape === "list" ? { total: items.length } : {}) };
    return { ...answers(body), headers: { [DISPATCH_AS_OF_HEADER]: world.at } };
  },
  method: "GET",
  path: "/api/v2/me/inbox",
  queries: ["shape", "waiting_on"],
};

function answerOf(thread: AskThread) {
  if (thread.answer === null) return null;
  return {
    at: answeredAt(thread),
    selected: [...thread.answer.selected],
    selected_trees: thread.answer.selected.map(tree),
    text: null,
    user: thread.answer.by,
  };
}

function reply(thread: AskThread, given: ThreadReply): CommentWithTrees {
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    ask_id: thread.id,
    author: actor(given.author),
    body: given.body,
    ...(postedReplies.has(given) ? {} : { body_tree: tree(given.body) }),
    broadcast_id: null,
    created_at: given.at,
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    direct_session_id: null,
    edited_at: null,
    id: given.id,
    issue_key: thread.issue.key,
    mentions: [],
    reply_block: null,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

function detail(thread: AskThread, world: World): AskRead {
  const answer = answerOf(thread);
  const withdrawn = closeWithdrawal(world, thread);
  return {
    answers: answer === null ? [] : [answer],
    ask: {
      anchor: null,
      answer: answer === null ? null : { ...answer, id: `b${thread.options.length + 2}` },
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: actor(thread.author),
      block_id: null,
      created_at: thread.at,
      edited_at: null,
      id: thread.id,
      issue_key: thread.issue.key,
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: thread.options.map((label, index) => ({
        id: `b${index + 2}`,
        label,
        label_tree: tree(label),
      })),
      question: thread.question,
      question_tree: tree(thread.question),
      referenced_by_count: 0,
      revision: answer === null && withdrawn === null ? 1 : 2,
      state: withdrawn !== null ? "resolved" : answer === null ? "open" : "answered",
      urgency: "med",
      ...(withdrawn === null
        ? { waiting_on_person: world.signedInAs.login }
        : { resolution: withdrawn }),
    },
    claimant: null,
    edits: [],
    followers:
      thread.author.kind === "session" ? [{ session_id: thread.author.id, since: thread.at }] : [],
    replies: repliesOf(world, thread).map((given) => reply(thread, given)),
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

export function issueAskRow(thread: AskThread, world: World, includeThread = false): IssueAskRow {
  const {
    ask: { opened_event_id: _event, referenced_by_count: _count, ...ask },
    ...history
  } = detail(thread, world);
  const last = history.replies?.at(-1);
  return {
    ...ask,
    last_reply: last === undefined ? null : { author: last.author, created_at: last.created_at },
    ...(includeThread ? { thread: history } : {}),
  };
}

const askDetail: Endpoint = {
  answer: (world, ask) => {
    const { id } = named(askDetail, ask);
    const thread = world.threads.find((held) => held.id === id);
    if (thread === undefined) throw new UnmodelledRequest("ask absent from the fixture");
    return answers(detail(thread, world));
  },
  method: "GET",
  path: "/api/v1/asks/{id}",
};

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/iu;

const ID_PREFIX = /^[0-9a-f-]{8,}$/iu;

const commentDetail: Endpoint = {
  answer: (world, ask) => {
    const { id } = named(commentDetail, ask);
    if (ID_PREFIX.test(id) && !UUID.test(id)) {
      throw new UnmodelledRequest("comment id prefixes are not modelled");
    }
    const canonical = id.toLowerCase();
    for (const thread of world.threads) {
      const given = repliesOf(world, thread).find((held) => held.id === canonical);
      if (given === undefined) continue;
      const read: Result<"/api/v2/comments/{id}", "get"> = {
        ...reply(thread, given),
        replies: [],
      };
      return answers(read);
    }
    return refusal("COMMENT_NOT_FOUND", `no comment has the id ${id}`, 404);
  },
  method: "GET",
  path: "/api/v2/comments/{id}",
};

const THREAD_PAGE_KEYS = ["order", "limit", "before", "author", "person"];

const THREAD_PAGE_VALUES: Record<string, string> = {
  author: "one non-empty login or session ID",
  before:
    "one position: a UTC timestamp with six fractional digits and Z, a comma, and a lower-case UUID",
  limit: "one integer from 1 to 100",
  order: "activity",
  person: "one value: in or none",
};

const POSITION =
  /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z,[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u;

export function threadPageProblem(query: URLSearchParams): string | undefined {
  const invalid = (key: string) => `${key} must be ${THREAD_PAGE_VALUES[key]}`;
  const repeated = THREAD_PAGE_KEYS.find((key) => query.getAll(key).length > 1);
  if (repeated !== undefined) return invalid(repeated);
  if (!query.has("order")) {
    const early = THREAD_PAGE_KEYS.slice(1).find((key) => query.has(key));
    if (early === undefined) return undefined;
    return `${early} must be absent without order=activity; with it, ${THREAD_PAGE_VALUES[early]}`;
  }
  if (query.get("order") !== "activity") return invalid("order");
  const limit = query.get("limit");
  if (
    limit !== null &&
    !(/^[+-]?\d+$/u.test(limit) && Number(limit) >= 1 && Number(limit) <= 100)
  ) {
    return invalid("limit");
  }
  const before = query.get("before");
  if (before !== null) {
    if (!POSITION.test(before)) return invalid("before");
    const milliseconds = `${before.slice(0, 23)}Z`;
    const at = new Date(milliseconds);
    if (Number.isNaN(at.getTime()) || at.toISOString() !== milliseconds) return invalid("before");
  }
  if (query.get("author") === "") return invalid("author");
  const person = query.get("person");
  if (person !== null && person !== "in" && person !== "none") return invalid("person");
  return undefined;
}

function wroteInAskThread(row: IssueAskRow, author: string): boolean {
  const login = threadLogin(author);
  const matches = (actor: Actor | null | undefined) =>
    actor?.kind === "session" ? actor.id === author : actor != null && isOwnWrite(actor, login);
  const answerer = row.answer?.user;
  return (
    matches(row.author) ||
    (row.thread?.replies ?? []).some((reply) => matches(reply.author)) ||
    (answerer != null && threadLogin(answerer) === login) ||
    matches(row.resolution?.actor)
  );
}

function askActivityAt(row: IssueAskRow): string {
  const at =
    [row.last_reply?.created_at, row.answer?.at, row.resolution?.at].reduce<string | null>(
      laterOf,
      row.created_at
    ) ?? row.created_at;
  const fraction = /\.(\d+)/u.exec(at)?.[1] ?? "";
  return `${new Date(at).toISOString().slice(0, 19)}.${fraction.padEnd(6, "0").slice(0, 6)}Z`;
}

function askPosition(row: AskThreadRow): string {
  return `${row.last_activity_at},${row.id}`;
}

export function askActivityPage(
  rows: readonly IssueAskRow[],
  query: URLSearchParams,
  includeThread: boolean
): AskThreadPage {
  const author = query.get("author");
  const before = query.get("before");
  const limit = Number(query.get("limit") ?? 20);
  const ordered = rows
    .filter((row) => author === null || wroteInAskThread(row, author))
    .map((row) => ({ ...row, last_activity_at: askActivityAt(row) }))
    .filter((row) => before === null || askPosition(row) < before)
    .sort((left, right) => {
      const a = askPosition(left);
      const b = askPosition(right);
      return a < b ? 1 : a > b ? -1 : 0;
    });
  const page = ordered.slice(0, limit);
  const remaining = ordered.length - page.length;
  const last = page.at(-1);
  return {
    before: remaining > 0 && last !== undefined ? askPosition(last) : null,
    remaining,
    threads: includeThread ? page : page.map(({ thread: _thread, ...row }) => row),
  };
}

const issueCommentThreads: Endpoint = {
  answer: (world, ask) => {
    heldIssue(world, named(issueCommentThreads, ask).key);
    const limit = singleQuery(ask, "limit") ?? String(MAX_THREAD_PAGE_LIMIT);
    if (!/^\d+$/u.test(limit) || Number(limit) < 1 || Number(limit) > MAX_THREAD_PAGE_LIMIT) {
      return refusal(
        "INVALID_LIMIT",
        `limit must be one integer from 1 to ${MAX_THREAD_PAGE_LIMIT}`,
        400
      );
    }
    return answers({
      items: [],
      limit: Number(limit),
      offset: 0,
      total: 0,
    } satisfies Result<"/api/v2/issues/{key}/comment-threads", "get">);
  },
  method: "GET",
  path: "/api/v2/issues/{key}/comment-threads",
  queries: ["artifact", "author", "before", "limit", "person"],
};

const issueComments: Endpoint = {
  answer: (world, ask) => {
    const issue = heldIssue(world, named(issueComments, ask).key);
    if ((singleQuery(ask, "artifact") ?? "").trim() !== "") return answers([]);
    const listed: Result<"/api/v1/issues/{key}/comments", "get"> = world.threads
      .filter((held) => held.issue.key === issue.key)
      .flatMap((thread) => repliesOf(world, thread).map((given) => reply(thread, given)))
      .sort(
        (left, right) =>
          compareTimestamps(left.created_at, right.created_at) ||
          (left.id < right.id ? -1 : left.id > right.id ? 1 : 0)
      );
    return answers(listed);
  },
  method: "GET",
  path: "/api/v1/issues/{key}/comments",
  queries: ["artifact"],
};

export const threadEndpoints: readonly Endpoint[] = [
  askDetail,
  agentStates,
  commentDetail,
  issueCommentThreads,
  issueComments,
];

export const threadReadMark: Endpoint = {
  answer: (world, ask) => {
    const { id } = named(threadReadMark, ask);
    const thread = world.threads.find((held) => held.id === id);
    if (thread === undefined) {
      throw new UnmodelledRequest(`no thread ${id ?? ""} in this world`);
    }
    const { read_through: through } = jsonBody(ask);
    if (typeof through !== "string" || !isTimestamp(through)) {
      throw new UnmodelledRequest("expected read_through as an RFC 3339 timestamp");
    }
    const now = Date.now();
    if (Date.parse(through) > now + 60_000) {
      throw new UnmodelledRequest("read_through must not be in the future");
    }
    const login = canonicalLogin(world.signedInAs.login);
    const authors = [thread.author, ...repliesOf(world, thread).map(({ author }) => author)];
    if (thread.answer !== null) authors.push({ id: thread.answer.by, kind: "user" });
    if (!authors.some((author) => isOwnWrite(author, login))) return answers(undefined, 204);

    const clock = new Date(now).toISOString();
    const cutoff = compareTimestamps(through, clock) > 0 ? clock : through;
    const marks = readMarks.get(world) ?? new Map<string, string>();
    readMarks.set(world, marks);
    marks.set(thread.id, laterOf(marks.get(thread.id) ?? null, cutoff) ?? cutoff);
    return answers(undefined, 204);
  },
  method: "PUT",
  path: "/api/v1/me/threads/{id}/read",
};

export const askReply: Endpoint = {
  answer: (world, ask) => {
    const { key } = named(askReply, ask);
    const { ask_id: askId, body, ...rest } = jsonBody(ask);
    const extra = Object.keys(rest).sort();
    if (extra.length > 0)
      throw new UnmodelledRequest(`unmodelled comment field: ${extra.join(", ")}`);
    if (typeof askId !== "string" || askId.trim() === "") {
      throw new UnmodelledRequest("expected ask_id as a nonempty string");
    }
    const thread = world.threads.find((held) => held.id === askId && held.issue.key === key);
    if (thread === undefined) {
      throw new UnmodelledRequest(`no ask ${askId} on ${key ?? ""} in this world`);
    }
    if (typeof body !== "string" || body.trim() === "") {
      throw new UnmodelledRequest("expected a body with text");
    }
    const text = body.replace(/\r\n?/gu, "\n");
    if (text.includes(":::") && hasContainerDirective(text.replace(/^\uFEFF/u, ""), "ask")) {
      return refusal(
        "DECISION_BLOCK_IN_BODY",
        "A reply cannot hold an ask block. Open an ask in the issue’s document or with `dispatch ask`. To show an example, put it in a fenced code block.",
        400
      );
    }
    const given: ThreadReply = {
      at: new Date().toISOString(),
      author: { id: world.signedInAs.login, kind: "user" },
      body: text,
      id: crypto.randomUUID(),
    };
    postedReplies.add(given);
    const replies = replyStore(world);
    replies.set(thread.id, [...(replies.get(thread.id) ?? []), given]);
    const answer: Result<"/api/v1/issues/{key}/comments", "post"> = reply(thread, given);
    return answers(answer, 201);
  },
  method: "POST",
  path: "/api/v1/issues/{key}/comments",
};
