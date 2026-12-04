/**
 * Answers of the `/api/v1` issue routes, which a write a build older than `/api/v2` kept still
 * goes to (`features/writes/write-store.ts`), which `fake-server.test.ts` holds to the `/api/v1`
 * document.
 */

import { namedV1Answer } from "../fake-server";

/** `PATCH /api/v1/issues/{key}` once a deployment has ended `/api/v1`: `410 API_V1_ENDED`, which
 *  the v1 document reads as its operation's `default`. */
export const apiV1Ended = namedV1Answer("patch", "/api/v1/issues/{key}", 410, {
  code: "API_V1_ENDED",
  error: "/api/v1 ended at 2026-11-20T00:00:00Z; GET /api/v2 lists every route",
});
