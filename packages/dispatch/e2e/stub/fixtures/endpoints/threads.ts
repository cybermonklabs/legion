import type { Actor } from "../../../../web/src/api/types";
import { type Ask, answers, type Endpoint, UnmodelledQuery } from "../endpoint";
import {
  type AgentThread,
  type AskThread,
  type Issue,
  openAsks,
  type PostThread,
  type ThreadReply,
  type World,
} from "../world";

export function tree(text: string) {
  return { content: [{ content: [{ text, type: "text" }], type: "paragraph" }], type: "doc" };
}

export function actor(who: Actor) {
  return who.kind === "user" ? { ...who, proven: true } : who;
}

/** The approval state of an issue's document: awaiting while an approval of it is open, else a
 *  draft. */
export function documentApproval(world: World, issueKey: string) {
  const open = openAsks(world).find(
    (thread) => thread.approval !== null && thread.issue.key === issueKey
  );
  if (open === undefined) return { carries_version: null, latest_version: 1, state: "draft" };
  return {
    ask_id: open.id,
    carries_version: null,
    latest_version: 1,
    requested_by: actor(open.author),
    state: "awaiting",
    waiting_on: "human",
  };
}

function approvalGate(world: World, issue: Issue) {
  return issue.document === null
    ? []
    : [{ approval: documentApproval(world, issue.key), artifact_id: issue.document.id }];
}

function answeredAt(thread: AskThread): string {
  return new Date(Date.parse(thread.at) + 500).toISOString();
}

function readThrough(thread: AskThread): string {
  return thread.readThrough ?? (thread.answer === null ? thread.at : answeredAt(thread));
}

function unreadAfter(replies: readonly ThreadReply[], through: string): readonly ThreadReply[] {
  const at = Date.parse(through);
  return replies.filter((reply) => Date.parse(reply.at) > at);
}

function replyLine(last: ThreadReply | undefined) {
  if (last === undefined) return null;
  return {
    author: actor(last.author),
    created_at: last.at,
    first_line: last.body,
    first_line_tree: tree(last.body),
    id: last.id,
    kind: "reply",
  };
}

interface Listed {
  readonly at: string;
  readonly kind: "reply" | "agent";
  readonly issue: string | null;
  readonly row: Record<string, unknown>;
}

function askRow(thread: AskThread): Listed {
  const unread = unreadAfter(thread.replies, readThrough(thread));
  return {
    at: thread.replies.at(-1)?.at ?? thread.at,
    issue: thread.issue.key,
    kind: "reply",
    row: {
      ask_type: "question",
      issue: { key: thread.issue.key, title: thread.issue.title },
      kind: "ask",
      priority_from: null,
      project: thread.issue.project,
      read_through: readThrough(thread),
      ref: `/issues/${thread.issue.key}/asks/${thread.id}`,
      reply: replyLine(thread.replies.at(-1)),
      resolved_priority: null,
      root_author: actor(thread.author),
      subject: thread.question,
      subject_tree: tree(thread.question),
      thread_id: thread.id,
      unread: unread.length > 0,
      unread_count: unread.length,
      version: thread.replies.length,
    },
  };
}

function postRow(thread: PostThread): Listed {
  const unread = unreadAfter(thread.replies, thread.readThrough);
  const root =
    thread.deleted === null
      ? { subject: thread.body, subject_tree: tree(thread.body) }
      : { deleted_at: thread.deleted.at, deleted_by: actor(thread.deleted.by), subject: "" };
  return {
    at: thread.replies.at(-1)?.at ?? thread.at,
    issue: thread.issue.key,
    kind: "reply",
    row: {
      ...root,
      issue: { key: thread.issue.key, title: thread.issue.title },
      kind: thread.kind,
      priority_from: null,
      project: thread.issue.project,
      read_through: thread.readThrough,
      ref: `/issues/${thread.issue.key}/${thread.kind}s/${thread.id}`,
      reply: replyLine(thread.replies.at(-1)),
      resolved_priority: null,
      root_author: actor(thread.author),
      thread_id: thread.id,
      unread: unread.length > 0,
      unread_count: unread.length,
      version: 1,
    },
  };
}

function agentRow(thread: AgentThread): Listed {
  const unread = unreadAfter(thread.replies, thread.readThrough);
  return {
    at: thread.replies.at(-1)?.at ?? thread.at,
    issue: null,
    kind: "agent",
    row: {
      kind: "agent",
      priority_from: null,
      ref: `/agents/${thread.session}/live`,
      reply: replyLine(thread.replies.at(-1)),
      resolved_priority: null,
      session: { id: thread.session, name: thread.session },
      subject: thread.body,
      subject_tree: tree(thread.body),
      thread_id: thread.id,
      unread: unread.length > 0,
      unread_count: unread.length,
      unread_reply_ids: unread.map(({ id }) => id),
    },
  };
}

const LISTED_KINDS: readonly Listed["kind"][] = ["reply", "agent"];

function kindsAsked(ask: Ask): ReadonlySet<string> {
  const given = ask.query.get("kind");
  if (given === null) return new Set(LISTED_KINDS);
  const kinds = given.split(",");
  const unknown = kinds.filter((kind) => !LISTED_KINDS.some((listed) => listed === kind));
  if (unknown.length > 0) {
    throw new UnmodelledQuery(
      `GET /api/v1/me/replies models kind=${LISTED_KINDS.join(",")}, not kind=${unknown.join(",")}`
    );
  }
  return new Set(kinds);
}

/** The reader's reply threads, newest reply first, as the Inbox and an issue's reading pane list
 *  them: each ask with a reply, each comment and message thread, and each thread with a session. */
export const myReplies: Endpoint = {
  answer: (world, ask) => {
    const kinds = kindsAsked(ask);
    const state = ask.query.get("state");
    if (state !== null && state !== "inbox") {
      throw new UnmodelledQuery(
        `GET /api/v1/me/replies models state=inbox only, not state=${state}`
      );
    }
    const issue = ask.query.get("issue");
    const rows = [
      ...world.threads.filter((thread) => thread.replies.length > 0).map(askRow),
      ...world.posts.map(postRow),
      ...world.agentThreads.map(agentRow),
    ]
      .filter((listed) => kinds.has(listed.kind) && (issue === null || listed.issue === issue))
      .sort((left, right) => Date.parse(right.at) - Date.parse(left.at))
      .map((listed) => listed.row);
    const limit = Number(ask.query.get("limit") ?? 0);
    return answers({
      as_of: world.at,
      limit,
      offset: 0,
      rows: limit > 0 ? rows.slice(0, limit) : rows,
      total: rows.length,
    });
  },
  method: "GET",
  path: "/api/v1/me/replies",
  queries: ["issue", "kind", "limit", "state"],
};

function answerOf(thread: AskThread, world: World) {
  if (thread.answer === null) return null;
  return {
    at: answeredAt(thread),
    selected: thread.answer.selected,
    selected_trees: thread.answer.selected.map(tree),
    text: null,
    user: thread.answer.by || world.signedInAs.login,
  };
}

function reply(thread: AskThread, given: ThreadReply) {
  return {
    anchor: null,
    answers: null,
    artifact_id: null,
    ask_id: thread.id,
    author: actor(given.author),
    body: given.body,
    body_tree: tree(given.body),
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

const APPROVAL_OPTIONS = [
  ["Approve", "Approve this version of the document."],
  ["Request changes", "Say what must change before it can be approved."],
] as const;

function optionsOf(thread: AskThread) {
  if (thread.approval !== null) {
    return APPROVAL_OPTIONS.map(([label, description], at) => ({
      description,
      description_tree: tree(description),
      id: `b${at + 2}`,
      label,
      label_tree: tree(label),
    }));
  }
  return thread.options.map((label, at) => ({ id: `b${at + 2}`, label, label_tree: tree(label) }));
}

/** What an approval says of the document it asks the reader to approve. */
function documentOf(thread: AskThread) {
  if (thread.approval === null || thread.issue.document === null) return {};
  const { id } = thread.issue.document;
  const version = { name: "spec.md", requested_version: 1, version: 1 };
  return {
    approval: { artifact_id: id, documents: [{ artifact_id: id, ...version }], ...version },
    approval_artifact: {
      name: "spec.md",
      primary: true,
      project: thread.issue.project,
      slug: "spec",
    },
  };
}

function detail(thread: AskThread, world: World) {
  const answer = answerOf(thread, world);
  return {
    answers: answer === null ? [] : [answer],
    ask: {
      ...documentOf(thread),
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
      kind: thread.approval === null ? "question" : "approval",
      multiple: false,
      opened_event_id: 1,
      options: optionsOf(thread),
      question: thread.question,
      question_tree: tree(thread.question),
      referenced_by_count: 0,
      revision: answer === null ? 1 : 2,
      state: answer === null ? "open" : "answered",
      urgency: thread.approval === null ? "med" : "high",
      waiting_on_person: world.signedInAs.login,
    },
    claimant: null,
    edits: [],
    followers:
      thread.author.kind === "session" ? [{ session_id: thread.author.id, since: thread.at }] : [],
    replies: thread.replies.map((given) => reply(thread, given)),
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

function inboxItem(thread: AskThread, world: World) {
  const { ask, ...rest } = detail(thread, world);
  const last = thread.replies.at(-1);
  return {
    ...ask,
    approval_gate: approvalGate(world, thread.issue),
    issue: { assignee: thread.issue.assignee, key: thread.issue.key, title: thread.issue.title },
    last_reply: last === undefined ? null : { author: actor(last.author), created_at: last.at },
    priority: null,
    priority_from: null,
    resolved_priority: null,
    snoozed_until: null,
    thread: rest,
    waiting_on: "human",
  };
}

/** The reader's Inbox of asks: each open ask of the world, newest first. */
export const myInbox: Endpoint = {
  answer: (world) =>
    answers(
      [...openAsks(world)]
        .sort((left, right) => Date.parse(right.at) - Date.parse(left.at))
        .map((thread) => inboxItem(thread, world))
    ),
  method: "GET",
  path: "/api/v1/inbox",
};

/** The reader's unread replies from each session, as the Agents link counts them. */
export const myAgentState: Endpoint = {
  answer: (world) => {
    const unread: Record<string, { unread_replies: number }> = {};
    for (const thread of world.agentThreads) {
      const count = unreadAfter(thread.replies, thread.readThrough).length;
      if (count === 0) continue;
      unread[thread.session] = {
        unread_replies: (unread[thread.session]?.unread_replies ?? 0) + count,
      };
    }
    return answers(unread);
  },
  method: "GET",
  path: "/api/v1/me/agents/state",
};

function sessionMessage(given: ThreadReply, target: string | null, inReplyTo: string | null) {
  return {
    author: actor(given.author),
    body: given.body,
    body_tree: tree(given.body),
    broadcast_id: null,
    created_at: given.at,
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    edited_at: null,
    id: given.id,
    in_reply_to: inReplyTo,
    issue_key: null,
    reply_block: null,
    target,
  };
}

/** What a thread's reading pane reads beyond the reader's own threads: the ask with its replies,
 *  and the state of each session that wrote in it; and what a session's page reads, each thread
 *  the reader holds with that session, newest first. */
export const threadEndpoints: readonly Endpoint[] = [
  {
    answer: (world, ask) => {
      const session = ask.path.split("/").at(-2) ?? "";
      return answers(
        world.agentThreads
          .filter((thread) => thread.session === session)
          .sort((left, right) => Date.parse(right.at) - Date.parse(left.at))
          .map((thread) => {
            const author: Actor = { id: world.signedInAs.login, kind: "user" };
            const sent = { at: thread.at, author, body: thread.body, id: thread.id };
            return {
              message: sessionMessage(sent, `session:${session}`, null),
              replies: thread.replies.map((reply) => sessionMessage(reply, null, thread.id)),
            };
          })
      );
    },
    method: "GET",
    path: "/api/v1/agents/{session_id}/messages",
  },
  {
    answer: (world, ask) => {
      const id = ask.path.split("/").at(-1);
      const thread = world.threads.find((held) => held.id === id);
      return thread === undefined
        ? answers({ error: "ask not found" }, 404)
        : answers(detail(thread, world));
    },
    method: "GET",
    path: "/api/v1/asks/{id}",
  },
  {
    answer: (world, ask) => {
      const wanted = new Set(ask.query.getAll("id").flatMap((ids) => ids.split(",")));
      const items = world.agentSessions.filter(
        (session) =>
          typeof session === "object" &&
          session !== null &&
          "session_id" in session &&
          typeof session.session_id === "string" &&
          wanted.has(session.session_id)
      );
      return answers({ items, limit: 100, offset: 0, total: items.length });
    },
    method: "GET",
    path: "/api/v1/agents/states",
    queries: ["id"],
  },
];
