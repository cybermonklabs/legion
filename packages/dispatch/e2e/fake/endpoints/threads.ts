import type { Actor, AskRead, IssueAskRow, MyReplyRow } from "@legion/contracts";
import {
  DEFAULT_THREAD_PAGE_LIMIT,
  MAX_THREAD_PAGE_LIMIT,
} from "@legion/contracts/dispatch-api-constants";
import {
  DISPATCH_AS_OF_HEADER,
  MAX_COMMENT_PAGE_LIMIT,
} from "@legion/contracts/dispatch-api-limits";
import type { CommentWithTrees, MeInbox, MeInboxEntry } from "@legion/contracts/dispatch-api-v2";
import { hasContainerDirective } from "@legion/proof-editor/markdown-directives";
import type { Result } from "../../../web/src/api/paths";
import { compareTimestamps, isTimestamp } from "../../../web/src/lib/timestamps";
import {
  type Answer,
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
import { type AskThread, canonicalLogin, replyStore, type ThreadReply, type World } from "../world";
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

function isOwnWrite(author: Actor, login: string): boolean {
  if (author.kind !== "user") return false;
  const writer = author.id.replace(/^[ \t\n\v\f\r]+|[ \t\n\v\f\r]+$/gu, "");
  const stored = Array.from(writer, (letter) => (letter === "\u0130" ? "i" : letter.toLowerCase()));
  return stored.join("") === login;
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

function row(world: World, thread: AskThread, login: string) {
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
  return {
    ask_type: "question",
    issue: { key: thread.issue.key, title: thread.issue.title },
    kind: "ask",
    priority_from: null,
    project: thread.issue.project,
    read_through: through,
    ref: `/issues/${thread.issue.key}/asks/${thread.id}`,
    reply: {
      author: actor(last.author),
      created_at: last.at,
      first_line: firstLine,
      first_line_tree: tree(firstLine),
      id: last.id,
      kind: last.kind,
    },
    resolved_priority: null,
    root_author: actor(thread.author),
    subject: thread.question,
    subject_tree: tree(thread.question),
    thread_id: thread.id,
    unread: unread > 0,
    unread_count: unread,
    version: replies.length,
  } satisfies MyReplyRow;
}

function replyRows(world: World, issue?: string) {
  const login = canonicalLogin(world.signedInAs.login);
  return world.threads
    .filter((thread) => issue === undefined || thread.issue.key === issue)
    .map((thread) => row(world, thread, login))
    .filter((row) => row !== undefined)
    .sort((left, right) => compareTimestamps(right.reply.created_at, left.reply.created_at));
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
    const rows = kinds.includes("reply")
      ? replyRows(world, issue).filter((row) => state === "inbox" || row.unread)
      : [];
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
    const rows = replyRows(world);
    const threadsUnread = rows.filter((thread) => thread.unread).length;
    const byType: Record<string, number> = {};
    if (threadsUnread > 0) byType.question = threadsUnread;
    const counts = {
      asks_waiting: world.asksWaiting,
      by_type: byType,
      needs_you: world.asksWaiting + threadsUnread,
      threads_unread: threadsUnread,
    };
    const items: MeInboxEntry[] =
      shape === "counts"
        ? []
        : rows.map(
            (thread): MeInboxEntry => ({
              at: thread.reply.created_at,
              kind: "thread",
              labels: [],
              thread,
              type: "question",
            })
          );
    const body: MeInbox = { counts, items, ...(shape === "list" ? { total: items.length } : {}) };
    return { ...answers(body), headers: { [DISPATCH_AS_OF_HEADER]: world.at } };
  },
  method: "GET",
  path: "/api/v2/me/inbox",
  queries: ["shape"],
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

export function issueAskRow(thread: AskThread, world: World): IssueAskRow {
  const {
    opened_event_id: _event,
    referenced_by_count: _count,
    ...ask
  } = detail(thread, world).ask;
  const last = repliesOf(world, thread).at(-1);
  return {
    ...ask,
    last_reply: last === undefined ? null : { author: actor(last.author), created_at: last.at },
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

const THREAD_PAGE_VALUES: Readonly<Record<string, RegExp>> = {
  author: /\S/u,
  before:
    /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z,[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u,
  person: /^(in|none)$/u,
};

const WHOLE_NUMBER = /^\+?\d+$/u;

function limitRefusal(limit: string, most: number): Answer | undefined {
  if (WHOLE_NUMBER.test(limit) && Number(limit) >= 1 && Number(limit) <= most) return undefined;
  return refusal("INVALID_LIMIT", `limit must be one integer from 1 to ${most}`, 400);
}

const issueCommentThreads: Endpoint = {
  answer: (world, ask) => {
    heldIssue(world, named(issueCommentThreads, ask).key);
    for (const [name, form] of Object.entries(THREAD_PAGE_VALUES)) {
      const value = singleQuery(ask, name);
      if (value !== undefined && !form.test(value)) {
        throw new UnmodelledRequest(`the server refuses ${name}=${value}`);
      }
    }
    const limit = singleQuery(ask, "limit") ?? String(DEFAULT_THREAD_PAGE_LIMIT);
    const refused = limitRefusal(limit, MAX_THREAD_PAGE_LIMIT);
    if (refused !== undefined) return refused;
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
    const limit = singleQuery(ask, "limit") ?? "50";
    const offset = singleQuery(ask, "offset") ?? "0";
    const refused = limitRefusal(limit, MAX_COMMENT_PAGE_LIMIT);
    if (refused !== undefined) return refused;
    if (!WHOLE_NUMBER.test(offset)) {
      return refusal("INVALID_OFFSET", "offset must be one integer of 0 or more", 400);
    }
    const onDocument = (singleQuery(ask, "artifact") ?? "").trim() !== "";
    const listed = world.threads
      .filter((held) => !onDocument && held.issue.key === issue.key)
      .flatMap((thread) => repliesOf(world, thread).map((given) => reply(thread, given)))
      .sort(
        (left, right) =>
          compareTimestamps(left.created_at, right.created_at) ||
          (left.id < right.id ? -1 : left.id > right.id ? 1 : 0)
      );
    return answers({
      items: listed.slice(Number(offset), Number(offset) + Number(limit)),
      limit: Number(limit),
      offset: Number(offset),
      total: listed.length,
    } satisfies Result<"/api/v2/issues/{key}/comments", "get">);
  },
  method: "GET",
  path: "/api/v2/issues/{key}/comments",
  queries: ["artifact", "limit", "offset"],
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
