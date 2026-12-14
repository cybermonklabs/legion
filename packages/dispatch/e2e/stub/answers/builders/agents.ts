/** Builders for agent conversation state answers. */
import { defineBuilder, defineTextBuilder } from "../answer";

export const meAgentsState = defineBuilder(
  {
    name: "meAgentsState",
    route: "/api/v1/me/agents/state",
    method: "GET",
    status: 200,
  },
  {}
);

export const putMeAgentState = defineBuilder(
  {
    name: "putMeAgentState",
    route: "/api/v1/me/agents/{session_id}/state",
    method: "PUT",
    status: 200,
  },
  {
    unread_replies: 0,
  }
);

/** `GET /api/v1/agents`: the sessions the deployment knows, none by default. */
export const agents = defineBuilder(
  {
    name: "agents",
    route: "/api/v1/agents",
    method: "GET",
    status: 200,
  },
  []
);

/** `GET /api/v1/agents/states`: the state of each session the page names, one `id=` per session,
 *  ordered by session id, as a page of at most 100; none by default, which is the answer for a
 *  session the deployment does not list. */
export const agentStates = defineBuilder(
  {
    name: "agentStates",
    route: "/api/v1/agents/states",
    method: "GET",
    status: 200,
  },
  { items: [], total: 0, limit: 100, offset: 0 }
);

/** `GET /api/v1/agents/{session_id}/messages`: a session's exchanges with the reader, none by
 *  default. */
export const agentMessages = defineTextBuilder(
  {
    name: "agentMessages",
    route: "/api/v1/agents/{session_id}/messages",
    method: "GET",
    status: 200,
  },
  []
);

/** A history request the session did not answer with a valid page. */
export const agentStreamHistoryNoAnswer = defineBuilder(
  {
    name: "agentStreamHistoryNoAnswer",
    route: "/api/v1/agents/{session_id}/stream/history",
    method: "GET",
    status: 409,
  },
  {
    code: "AGENT_HISTORY_NO_ANSWER",
    error: "the session did not answer with a valid history page",
  }
);

/** The reader's broadcasts, none by default. */
export const broadcasts = defineTextBuilder(
  {
    name: "broadcasts",
    route: "/api/v1/broadcasts",
    method: "GET",
    status: 200,
  },
  []
);

/** One broadcast and its recipients' message threads. */
export const broadcast = defineTextBuilder(
  {
    name: "broadcast",
    route: "/api/v1/broadcasts/{id}",
    method: "GET",
    status: 200,
  },
  {
    id: "00000000-0000-4000-8000-000000000601",
    author: { kind: "user", id: "alice", proven: true },
    body: "",
    delivery: "steer",
    created_at: "2026-01-01T00:00:00Z",
    recipients: [],
  }
);
