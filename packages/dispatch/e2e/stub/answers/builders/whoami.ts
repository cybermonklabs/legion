/** Builders for `/auth/whoami` answers. */
import { defineBuilder } from "../answer";

export const whoami = defineBuilder(
  {
    name: "whoami",
    route: "/auth/whoami",
    method: "GET",
    status: 200,
  },
  {
    kind: "user",
    login: "alice",
    event_head: "0",
  }
);
