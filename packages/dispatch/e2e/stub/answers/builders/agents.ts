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
