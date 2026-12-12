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

/** `GET /api/v1/people/{login}/nodes`: what a person wrote or is named on, newest first; none
 *  by default. */
export const personNodes = defineBuilder(
  {
    name: "personNodes",
    route: "/api/v1/people/{login}/nodes",
    method: "GET",
    status: 200,
  },
  {
    person: "alice",
    rows: [],
    total: 0,
    limit: 50,
    offset: 0,
  }
);

/** `GET /api/v1/signins`: the reader's other signed-in browsers, none by default. */
export const signins = defineBuilder(
  {
    name: "signins",
    route: "/api/v1/signins",
    method: "GET",
    status: 200,
  },
  {
    signins: [],
  }
);
