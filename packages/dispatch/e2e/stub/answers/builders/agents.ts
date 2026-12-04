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
