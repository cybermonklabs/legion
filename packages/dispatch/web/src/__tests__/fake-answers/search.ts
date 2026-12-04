/**
 * Answers of the search routes: each a builder of its route's answer from overrides of a default
 * value, which `fake-server.test.ts` holds to the route's contract.
 */

import { answerBuilder } from "../fake-server";
import { emptyPage } from "../network";

/** `GET /api/v2/search-results`: a search's page, empty by default. */
export const searchResults = answerBuilder("get", "/api/v2/search-results", {
  ...emptyPage,
  filters: { project: null },
  query: { broadened: false, operators: null },
  reachable: 0,
  took_ms: 1,
});
