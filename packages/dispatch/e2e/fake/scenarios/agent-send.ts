import type { MyReplyRow } from "@legion/contracts";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import type { MeInbox } from "@legion/contracts/dispatch-api-v2";
import { answers, type Endpoint, getEndpoint } from "../endpoint";
import {
  agentConversation,
  type DirectPost,
  type DirectPostInput,
  directPost,
} from "../endpoints/agent-messages";
import { agentEndpoints, agentStates } from "../endpoints/agents";
import { shellEndpoints } from "../endpoints/shell";
import { tree } from "../endpoints/threads";
import { replacing } from "../hidden";
import { agentSession, person, world } from "../world";
import type { Scenario } from "./scenario";

const PLANNER = agentSession({
  capabilities: ["aside", "btw", "steer"],
  dir: "/work/src/app",
  host: "pod-planner",
  session_id: "01a2c0de-0000-7000-8000-000000000011",
  title: "Planner",
});
const WATCHER = agentSession({
  capabilities: [],
  dir: "/work/src/app",
  host: "pod-watcher",
  session_id: "01a2c0de-0000-7000-8000-000000000013",
  title: "Watcher",
});
const BUILDER = "01a2c0de-0000-7000-8000-000000000012";
const TAKEN = {
  accepted_as: "user_turn",
  accepted_at: "2027-01-01T12:00:00Z",
  write_receipt_at: "2027-01-01T12:00:05Z",
} as const;
const FAILED: DirectPostInput["attempts"] = [
  {
    envelope_id: "9348a15081c04ace71e737fd5d46e0f1",
    error: "the session did not answer",
    state: "failed",
  },
];

const SENDS: readonly (readonly [string, DirectPostInput["attempts"]])[] = [
  [
    "Accepted here, answered by another session",
    [{ accepted_as: "user_turn" }, { reply_id: "r-other", session_id: BUILDER }],
  ],
  ["Accepted and answered here", [{ accepted_as: "user_turn", reply_id: "r-own" }]],
  ["Failed before the accept", FAILED],
  [
    "Withdrawn here, then kept for the role",
    [{ withdrawn_at: "2027-01-01T12:00:00Z" }, { session_id: null, state: "queued" }],
  ],
  ["Taken, receipt written", [{ ...TAKEN, write_receipt: "written" }]],
  ["Taken, receipt not written", [{ ...TAKEN, write_receipt: "not_written" }]],
];

export function agentSendScenario(): Scenario {
  const now = Date.now();
  const at = (minutes: number) => new Date(now - minutes * 60_000).toISOString();
  const alice = { id: "alice", kind: "user", proven: true } as const;
  const planner = { id: PLANNER.session_id, kind: "session" } as const;
  const sent = SENDS.map(([body, attempts], index) =>
    directPost({
      at: at(40 - index),
      attempts,
      author: alice,
      body,
      id: `m${index}`,
      session: PLANNER.session_id,
      ...(index === 0 ? {} : { replyTo: "m0" }),
    })
  );
  const answer = directPost({
    answers: "m1",
    at: at(2),
    attempts: [],
    author: planner,
    body: "On it.",
    id: "r1",
    replyTo: "m0",
    session: PLANNER.session_id,
  });
  const watcherAsked = directPost({
    at: at(50),
    attempts: [{ accepted_as: "user_turn", reply_id: "w-answer" }],
    author: alice,
    body: "Is the build green?",
    id: "w0",
    session: WATCHER.session_id,
  });
  const watcherAnswer = directPost({
    answers: "w0",
    at: at(48),
    attempts: [],
    author: { id: WATCHER.session_id, kind: "session" },
    body: "It is green.",
    id: "w-answer",
    replyTo: "w0",
    session: WATCHER.session_id,
  });
  const watcherFailed = directPost({
    at: at(38),
    attempts: FAILED,
    author: alice,
    body: "Failed before the accept",
    id: "w1",
    replyTo: "w0",
    session: WATCHER.session_id,
  });
  const threadOf = (
    session: Pick<typeof PLANNER, "session_id" | "title">,
    root: Pick<DirectPost, "body" | "id">,
    reply: DirectPost
  ) =>
    ({
      kind: "agent",
      priority_from: null,
      read_through: at(1),
      ref: `/agents/${session.session_id}/live`,
      reply: {
        author: reply.author,
        created_at: reply.created_at,
        first_line: reply.body,
        first_line_tree: tree(reply.body),
        id: reply.id,
        kind: "reply",
      },
      resolved_priority: null,
      session: { id: session.session_id, name: session.title },
      subject: root.body,
      subject_tree: tree(root.body),
      thread_id: root.id,
      unread: true,
      unread_count: 1,
      unread_reply_ids: [reply.id],
      version: 1,
    }) satisfies MyReplyRow;
  const threads = [
    threadOf(PLANNER, { body: sent[0]?.body ?? "", id: "m0" }, answer),
    threadOf(WATCHER, watcherAsked, watcherAnswer),
  ];
  const inbox: Endpoint = {
    answer: () => {
      const count = threads.length;
      const body: MeInbox = {
        counts: {
          asks_waiting: 0,
          by_type: { thread: count },
          needs_you: count,
          threads_unread: count,
        },
        items: threads.map((thread) => ({
          at: thread.reply.created_at,
          kind: "thread" as const,
          labels: [],
          thread,
          type: "thread" as const,
        })),
        total: count,
      };
      return { ...answers(body), headers: { [DISPATCH_AS_OF_HEADER]: at(0) } };
    },
    method: "GET",
    path: "/api/v2/me/inbox",
    queries: ["shape"],
  };
  const replies = getEndpoint(
    "/api/v1/me/replies",
    () => ({ as_of: at(0), limit: 0, offset: 0, rows: threads, total: threads.length }),
    ["issue", "kind", "limit", "state"]
  );
  const [first, ...later] = sent;
  const rows = first === undefined ? [] : [{ ...first, replies: [...later, answer], unread: true }];
  const watcherRows = [{ ...watcherAsked, replies: [watcherAnswer, watcherFailed], unread: true }];
  return {
    description:
      "two agent conversations in the Inbox: the Planner's Sends met six fates, and Watcher, " +
      "which advertises no delivery mode, has the same failed Send",
    endpoints: [
      agentConversation((_world, session) => (session === WATCHER.session_id ? watcherRows : rows)),
      ...replacing(shellEndpoints, inbox, replies),
      ...agentEndpoints,
      agentStates,
    ],
    start: "/",
    world: world({ agentSessions: [PLANNER, WATCHER], at: at(0), signedInAs: person("alice") }),
  };
}
