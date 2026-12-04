/** Builders for Inbox and thread-reply answers. */
import { defineBuilder } from "../answer";

export const inbox = defineBuilder(
  {
    name: "inbox",
    route: "/api/v1/inbox",
    method: "GET",
    status: 200,
  },
  []
);

export const meReplies = defineBuilder(
  {
    name: "meReplies",
    route: "/api/v1/me/replies",
    method: "GET",
    status: 200,
  },
  {
    rows: [],
    total: 0,
    limit: 0,
    offset: 0,
    as_of: "2026-01-01T00:00:00Z",
  }
);

export const putMeThreadRead = defineBuilder(
  {
    name: "putMeThreadRead",
    route: "/api/v1/me/threads/{id}/read",
    method: "PUT",
    status: 204,
  },
  undefined
);
