/**
 * Answers of the ask routes: each a builder of its route's answer from overrides of a default
 * value, which `fake-server.test.ts` holds to the route's contract.
 */

import { answerBuilder } from "../fake-server";
import { emptyPage } from "../network";

/** `GET /api/v2/asks`: the Inbox's page of the open asks the viewer can see, none by default,
 *  with its counts of what they wait on and the instant it was read at; a test lists its asks in
 *  `items` and counts them in `total`, `count` and the two waiting counts. */
export const asksPage = answerBuilder("get", "/api/v2/asks", {
  ...emptyPage,
  as_of: "2026-09-01T00:00:00Z",
  count: 0,
  waiting_on_agent: 0,
  waiting_on_human: 0,
});
