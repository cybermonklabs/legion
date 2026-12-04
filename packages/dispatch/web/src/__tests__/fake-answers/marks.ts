/**
 * Answers of the mark routes: each a builder of its route's answer from overrides of a default
 * value, which `fake-server.test.ts` holds to the route's contract.
 */

import { answerBuilder } from "../fake-server";

/** `PATCH /api/v2/me/marks/{kind}/{id}`: the read mark of a thread, as a write that moved it
 *  answers; a test names the thread in `id` and the reply it was read through in `read_through`. */
export const threadMark = answerBuilder("patch", "/api/v2/me/marks/{kind}/{id}", {
  id: "thread-1",
  kind: "thread",
  read_through: "2026-10-01T00:00:00Z",
});
