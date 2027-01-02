import type { MyReplyRow } from "@legion/contracts";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import type { MeInbox } from "@legion/contracts/dispatch-api-v2";
import { answers, type Endpoint, getEndpoint } from "../endpoint";
import { agentConversation, type DirectPostInput, directPost } from "../endpoints/agent-messages";
import { agentEndpoints, agentStates } from "../endpoints/agents";
import { shellEndpoints } from "../endpoints/shell";
import { tree } from "../endpoints/threads";
import { replacing } from "../hidden";
import { agentSession, person, world } from "../world";
import type { Scenario } from "./scenario";

const PLANNER = agentSession({
  dir: "/work/src/app",
  host: "pod-planner",
  session_id: "01a2c0de-0000-7000-8000-000000000011",
  title: "Planner",
});
const BUILDER = "01a2c0de-0000-7000-8000-000000000012";
const TAKEN = {
  accepted_as: "user_turn",
  accepted_at: "2027-01-01T12:00:00Z",
  write_receipt_at: "2027-01-01T12:00:05Z",
} as const;

const SENDS: readonly (readonly [string, DirectPostInput["attempts"]])[] = [
  [
    "Accepted here, answered by another session",
    [{ accepted_as: "user_turn" }, { reply_id: "r-other", session_id: BUILDER }],
  ],
  ["Accepted and answered here", [{ accepted_as: "user_turn", reply_id: "r-own" }]],
  [
    "Failed before the accept",
    [
      {
        envelope_id: "9348a15081c04ace71e737fd5d46e0f1",
        error: "the session did not answer",
        state: "failed",
      },
    ],
  ],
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
  const thread = {
    kind: "agent",
    priority_from: null,
    read_through: at(1),
    ref: `/agents/${PLANNER.session_id}/live`,
    reply: {
      author: planner,
      created_at: answer.created_at,
      first_line: answer.body,
      first_line_tree: tree(answer.body),
      id: answer.id,
      kind: "reply",
    },
    resolved_priority: null,
    session: { id: PLANNER.session_id, name: PLANNER.title },
    subject: sent[0]?.body ?? "",
    subject_tree: tree(sent[0]?.body ?? ""),
    thread_id: "m0",
    unread: true,
    unread_count: 1,
    unread_reply_ids: [answer.id],
    version: 1,
  } satisfies MyReplyRow;
  const inbox: Endpoint = {
    answer: () => {
      const body: MeInbox = {
        counts: { asks_waiting: 0, by_type: { thread: 1 }, needs_you: 1, threads_unread: 1 },
        items: [
          { at: thread.reply.created_at, kind: "thread", labels: [], thread, type: "thread" },
        ],
        total: 1,
      };
      return { ...answers(body), headers: { [DISPATCH_AS_OF_HEADER]: at(0) } };
    },
    method: "GET",
    path: "/api/v2/me/inbox",
    queries: ["shape"],
  };
  const replies = getEndpoint(
    "/api/v1/me/replies",
    () => ({ as_of: at(0), limit: 0, offset: 0, rows: [thread], total: 1 }),
    ["issue", "kind", "limit", "state"]
  );
  const [first, ...later] = sent;
  const rows = first === undefined ? [] : [{ ...first, replies: [...later, answer], unread: true }];
  return {
    description: "a conversation with an agent in the Inbox, whose Sends met four fates",
    endpoints: [
      agentConversation(() => rows),
      ...replacing(shellEndpoints, inbox, replies),
      ...agentEndpoints,
      agentStates,
    ],
    start: "/",
    world: world({ agentSessions: [PLANNER], at: at(0), signedInAs: person("alice") }),
  };
}
