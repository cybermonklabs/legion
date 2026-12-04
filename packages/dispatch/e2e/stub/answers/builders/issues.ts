/** Builders for issue list and issue detail answers. */
import { defineBuilder } from "../answer";

export const issuesList = defineBuilder(
  {
    name: "issuesList",
    route: "/api/v1/issues",
    method: "GET",
    status: 200,
  },
  []
);

export const putMeIssueState = defineBuilder(
  {
    name: "putMeIssueState",
    route: "/api/v1/me/issues/{key}/state",
    method: "PUT",
    status: 200,
  },
  {
    pinned: false,
    last_read_seq: 1,
    dismissed: [],
    seq: 1,
  }
);
