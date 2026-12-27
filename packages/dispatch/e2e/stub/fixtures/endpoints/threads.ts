import type { Actor } from "../../../../web/src/api/types";
import { type Ask, answers, type Endpoint, UnmodelledQuery } from "../endpoint";
import type { AskThread, ThreadReply, World } from "../world";

function tree(text: string) {
  return { content: [{ content: [{ text, type: "text" }], type: "paragraph" }], type: "doc" };
}

function actor(who: Actor) {
  return who.kind === "user" ? { ...who, proven: true } : who;
}

function answeredAt(thread: AskThread): string {
  return new Date(Date.parse(thread.at) + 500).toISOString();
}

function readThrough(thread: AskThread): string {
  return thread.readThrough ?? (thread.answer === null ? thread.at : answeredAt(thread));
}

function unread(thread: AskThread): readonly ThreadReply[] {
  const through = Date.parse(readThrough(thread));
  return thread.replies.filter((reply) => Date.parse(reply.at) > through);
}

function lastAt(thread: AskThread): string {
  return thread.replies.at(-1)?.at ?? thread.at;
}

function row(thread: AskThread) {
  const last = thread.replies.at(-1);
  return {
    ask_type: "question",
    issue: { key: thread.issue.key, title: thread.issue.title },
    kind: "ask",
    priority_from: null,
    project: thread.issue.project,
    read_through: readThrough(thread),
    ref: `/issues/${thread.issue.key}/asks/${thread.id}`,
    reply:
      last === undefined
        ? null
        : {
            author: actor(last.author),
            created_at: last.at,
            first_line: last.body,
            first_line_tree: tree(last.body),
            id: last.id,
            kind: "reply",
          },
    resolved_priority: null,
    root_author: actor(thread.author),
    subject: thread.question,
    subject_tree: tree(thread.question),
    thread_id: thread.id,
    unread: unread(thread).length > 0,
    unread_count: unread(thread).length,
    version: thread.replies.length,
  };
}

function listed(ask: Ask): void {
  const kinds = ask.query.get("kind");
  if (kinds !== null && !kinds.split(",").includes("reply")) {
    throw new UnmodelledQuery(`GET /api/v1/me/replies models kind=reply,… only, not kind=${kinds}`);
  }
  const state = ask.query.get("state");
  if (state !== null && state !== "inbox") {
    throw new UnmodelledQuery(`GET /api/v1/me/replies models state=inbox only, not state=${state}`);
  }
}

/** The reader's reply threads, newest reply first, as the Inbox and an issue's reading pane list
 *  them. Each ask thread of the world is one row. */
export const myReplies: Endpoint = {
  answer: (world, ask) => {
    listed(ask);
    const issue = ask.query.get("issue");
    const rows = [...world.threads]
      .filter((thread) => issue === null || thread.issue.key === issue)
      .sort((left, right) => Date.parse(lastAt(right)) - Date.parse(lastAt(left)))
      .map(row);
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

function detail(thread: AskThread, world: World) {
  const answer = answerOf(thread, world);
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
      options: thread.options.map((label, at) => ({
        id: `b${at + 2}`,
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
    replies: thread.replies.map((given) => reply(thread, given)),
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

/** What an ask's reading pane reads beyond the reader's own threads: the ask with its replies, and
 *  the state of each session that wrote in it. */
export const threadEndpoints: readonly Endpoint[] = [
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
