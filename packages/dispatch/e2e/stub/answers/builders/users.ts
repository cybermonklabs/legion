/** Builders for the people who have signed in. */
import { defineBuilder } from "../answer";

/** `GET /api/v1/users`: everyone who has signed in, which the assignee picker offers; the reader
 *  alone by default. */
export const users = defineBuilder(
  {
    name: "users",
    route: "/api/v1/users",
    method: "GET",
    status: 200,
  },
  {
    users: [{ login: "alice" }],
  }
);
