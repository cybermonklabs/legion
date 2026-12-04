/**
 * Answers of the sign-in routes: each a builder of its route's answer from overrides of a default
 * value, which `fake-server.test.ts` holds to the route's contract.
 */

import { answerBuilder } from "../fake-server";

/** `GET /auth/whoami`: the person these tests sign in as, alice, with no event yet final. */
export const whoami = answerBuilder("get", "/auth/whoami", {
  event_head: "0",
  kind: "user",
  login: "alice",
});
