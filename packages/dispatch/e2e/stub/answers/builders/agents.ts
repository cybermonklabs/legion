/** Builders for agent conversation state answers. */
import { defineBuilder } from "../answer";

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
