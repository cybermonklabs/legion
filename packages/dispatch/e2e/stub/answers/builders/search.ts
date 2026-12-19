/** Builders for the search palette's reads and writes: a search's answer, on either of the two
 *  routes the web client sends it to, its failure, and the hit a person opened from it. */
import { defineBuilder, defineTextBuilder } from "../answer";

/** `GET /api/v1/search/results`: by default a search that found nothing. */
export const searchResults = defineTextBuilder(
  {
    name: "searchResults",
    route: "/api/v1/search/results",
    method: "GET",
    status: 200,
  },
  {
    results: [],
    total: 0,
    reachable: 0,
    limit: 20,
    offset: 0,
    took_ms: 0,
    query: { operators: [], broadened: false },
    filters: {},
    search_id: "00000000-0000-4000-8000-000000000401",
  }
);

/** `GET /api/v1/search`: the same search from the same handler, which the web client sends a
 *  request to when every member it names is one every build reads (`everyBuildReadsSearch`), as an
 *  unnarrowed search by meaning is; by default a search that found nothing. */
export const searchUnnarrowed = defineTextBuilder(
  {
    name: "searchUnnarrowed",
    route: "/api/v1/search",
    method: "GET",
    status: 200,
  },
  {
    results: [],
    total: 0,
    reachable: 0,
    limit: 20,
    offset: 0,
    took_ms: 0,
    query: { operators: [], broadened: false },
    filters: {},
    search_id: "00000000-0000-4000-8000-000000000401",
  }
);

/** `GET /api/v1/search/results` when its results read fails: the route's own answer to a failure
 *  no refusal names (`api/handler_errors.go#writeHandlerError`), which the server's fault point
 *  `search-results` makes it give. */
export const searchResultsFailed = defineBuilder(
  {
    name: "searchResultsFailed",
    route: "/api/v1/search/results",
    method: "GET",
    status: 500,
  },
  {
    code: "INTERNAL",
    error: "internal server error",
  }
);

/** `POST /api/v1/search-records/{id}/opened-hits`: the stored hit, by default the first result
 *  of a search. */
export const searchOpenedHit = defineBuilder(
  {
    name: "searchOpenedHit",
    route: "/api/v1/search-records/{id}/opened-hits",
    method: "POST",
    status: 201,
  },
  {
    search_id: "00000000-0000-4000-8000-000000000401",
    rank: 1,
    kind: "issue",
    id: "CORE-1",
    opened_at: "2026-01-01T00:00:00Z",
  }
);
