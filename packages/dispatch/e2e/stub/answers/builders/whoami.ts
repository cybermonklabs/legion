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

/** `GET /api/v1/whoami`: the signed-in reader and the scopes the session holds; alice, as a
 *  person, by default. */
export const apiWhoami = defineBuilder(
  {
    name: "apiWhoami",
    route: "/api/v1/whoami",
    method: "GET",
    status: 200,
  },
  {
    kind: "user",
    login: "alice",
    scopes: ["person"],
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
