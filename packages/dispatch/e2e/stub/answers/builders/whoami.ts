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

/** `/auth/whoami`'s refusal when the event log's head cannot be read: the 503 the server's
 *  `event-head` fault point makes it answer (`routes/whoami_fault_test.go`). */
export const whoamiEventHeadReadFailed = defineBuilder(
  {
    name: "whoamiEventHeadReadFailed",
    route: "/auth/whoami",
    method: "GET",
    status: 503,
  },
  {
    code: "EVENT_HEAD_READ_FAILED",
    error: "the event log's head could not be read",
  }
);
