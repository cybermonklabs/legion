import { ROUTES } from "../../scripts/expert-path/expert-path-inputs";

// The route and path a request log holds for a Send on the v1 path,
// POST /api/v1/agents/{session_id}/messages, which the expert-path reading times beside the v2
// Send. The method stays that of the Send the fields override, so no line here names the POST, and
// the path is also that of the GET the release before's live view reads. The fields are data and
// call nothing, so the acceptance driver's search for callers of the reads this release replaced
// spares this file by its path (`e2e/acceptance/one-inbox-callers.sh`, `callers_spared`).

/** The Send to session-n, the session of `deliveryLogs(n)`. */
export function v1Send(n: number) {
  return { route: ROUTES.live, path: `/api/v1/agents/session-${n}/messages` };
}
