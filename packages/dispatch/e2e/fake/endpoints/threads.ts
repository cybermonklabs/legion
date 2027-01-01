import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import type { MeInbox, MeInboxEntry } from "@legion/contracts/dispatch-api-v2";

import type { Result } from "../../../web/src/api/paths";
import type { Actor, AskRead, CommentWithTrees, MyReplyRow } from "../../../web/src/api/types";
import { compareTimestamps, isTimestamp } from "../../../web/src/lib/timestamps";
import {
  answers,
  type Endpoint,
  getEndpoint,
  jsonBody,
  named,
  singleQuery,
  UnmodelledQuery,
  UnmodelledRequest,
} from "../endpoint";
import { type AskThread, canonicalLogin, type ThreadReply, type World } from "../world";
import { agentStates } from "./agents";

function tree(text: string) {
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

const posted = new WeakMap<World, Map<string, ThreadReply[]>>();
const postedReplies = new WeakSet<ThreadReply>();

function repliesOf(world: World, thread: AskThread): readonly ThreadReply[] {
  const added = posted.get(world)?.get(thread.id);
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
    created_at: given.at,
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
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
      revision: answer === null ? 1 : 2,
      state: answer === null ? "open" : "answered",
      urgency: "med",
      waiting_on_person: world.signedInAs.login,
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
    if (!UUID.test(id)) {
      if (ID_PREFIX.test(id)) throw new UnmodelledRequest("comment id prefixes are not modelled");
      const error = "comment id must be a whole uuid or a unique prefix of 8 characters or more";
      return answers({ code: "COMMENT_ID_INPUT", error }, 400);
    }
    const canonical = id.toLowerCase();
    for (const thread of world.threads) {
      const given = repliesOf(world, thread).find((held) => held.id === canonical);
      if (given === undefined) continue;
      const read: Result<"/api/v1/comments/{id}", "get"> = {
        comment: reply(thread, given),
        replies: [],
      };
      return answers(read);
    }
    return answers({ code: "NOT_FOUND", error: "not found" }, 404);
  },
  method: "GET",
  path: "/api/v1/comments/{id}",
};

const issueSubscribers: Endpoint = getEndpoint("/api/v1/issues/{key}/subscribers", (world, ask) => {
  const { key } = named(issueSubscribers, ask);
  if (!world.threads.some((thread) => thread.issue.key === key)) {
    throw new UnmodelledRequest("issue absent from the fixture");
  }
  return [];
});

const THREAD_PAGE_KEYS = ["order", "limit", "before", "author", "person"];

const THREAD_PAGE_VALUES: Record<string, string> = {
  author: "one non-empty login or session ID",
  before:
    "one position: a UTC timestamp with six fractional digits and Z, a comma, and a lower-case UUID",
  limit: "one integer from 1 to 100",
  order: "activity",
  person: "one value: in",
};

const POSITION =
  /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z,[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u;

function threadPageProblem(query: URLSearchParams): string | undefined {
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
  if (before !== null && !POSITION.test(before)) return invalid("before");
  if (query.get("author") === "") return invalid("author");
  const person = query.get("person");
  if (person !== null && person !== "in") return invalid("person");
  return undefined;
}

type IssueComments = Result<"/api/v1/issues/{key}/comments", "get">;

const issueComments: Endpoint = {
  answer: (world, ask) => {
    const { key } = named(issueComments, ask);
    const threads = world.threads.filter((held) => held.issue.key === key);
    if (threads.length === 0) throw new UnmodelledRequest("issue absent from the fixture");
    const problem = threadPageProblem(ask.query);
    if (problem !== undefined) return answers({ code: "INVALID_QUERY", error: problem }, 400);
    if (ask.query.has("order")) {
      const page: IssueComments = { before: null, remaining: 0, threads: [] };
      return answers(page);
    }
    if ((singleQuery(ask, "artifact") ?? "").trim() !== "") return answers([]);
    const listed: IssueComments = threads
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
  queries: ["artifact", "author", "before", "limit", "order", "person"],
};

const issueDetail: Endpoint = getEndpoint(
  "/api/v1/issues/{key}",
  (world, ask) => {
    if (
      singleQuery(ask, "artifacts") !== "documents" ||
      singleQuery(ask, "versions") !== "latest" ||
      singleQuery(ask, "referenced_by_count") !== "none"
    ) {
      throw new UnmodelledQuery(
        "expected artifacts=documents, versions=latest and referenced_by_count=none"
      );
    }
    const { key } = named(issueDetail, ask);
    const threads = world.threads.filter((held) => held.issue.key === key);
    const thread = threads[0];
    if (thread === undefined) throw new UnmodelledRequest("issue absent from the fixture");
    const { issue } = thread;
    return {
      advances: [],
      advances_revision: 0,
      approval_gate: [],
      artifact_count: 0,
      artifacts: [],
      assignee: world.signedInAs.login,
      blocked_by: [],
      blocks: [],
      children: [],
      claim: null,
      closed_at: null,
      comment_count: threads.reduce((count, held) => count + repliesOf(world, held).length, 0),
      components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
      conversation_nodes: false,
      created_at: thread.at,
      created_by: { id: world.signedInAs.login, kind: "user", proven: true },
      decisions_artifact_id: "",
      design_gates: [],
      due_date: null,
      external_links: [],
      holder_state: null,
      key: issue.key,
      labels: [],
      last_seen: null,
      last_seq: 0,
      needs: [],
      number: Number(issue.key.slice(issue.key.lastIndexOf("-") + 1)),
      open_asks: [],
      parent: null,
      plan_artifact_id: "",
      plan_needed_by: [],
      plan_needs: [],
      primary_artifact_id: "",
      priority: null,
      priority_from: null,
      progress: { children: null, tasks: null },
      project: issue.project,
      rank: "W",
      rank_revision: 0,
      referenced_by_count: null,
      repo: null,
      resolved_priority: null,
      resolved_repo: null,
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
      status: "triage",
      takeable_at: null,
      title: issue.title,
      updated_at: world.at,
      verification_artifact_id: "",
    };
  },
  ["artifacts", "referenced_by_count", "versions"]
);

export const threadEndpoints: readonly Endpoint[] = [
  askDetail,
  agentStates,
  commentDetail,
  issueComments,
  issueDetail,
  issueSubscribers,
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
    const given: ThreadReply = {
      at: new Date().toISOString(),
      author: { id: world.signedInAs.login, kind: "user" },
      body: body.replace(/\r\n?/gu, "\n"),
      id: crypto.randomUUID(),
    };
    postedReplies.add(given);
    const replies = posted.get(world) ?? new Map<string, ThreadReply[]>();
    posted.set(world, replies);
    replies.set(thread.id, [...(replies.get(thread.id) ?? []), given]);
    const answer: Result<"/api/v1/issues/{key}/comments", "post"> = reply(thread, given);
    return answers(answer, 201);
  },
  method: "POST",
  path: "/api/v1/issues/{key}/comments",
};
