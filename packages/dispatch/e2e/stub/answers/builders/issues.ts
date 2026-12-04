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
