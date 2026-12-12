import { ROUTES } from "../../scripts/expert-path/expert-path-inputs";

// The route and path a request log of the release before holds for its live view's read,
// GET /api/v1/agents/{session_id}/messages, with the colon of a host's session id percent-encoded
// as the dashboard sends it. The expert-path reading still classifies that read and keeps its
// timing id. The fields are data and call nothing, so the acceptance driver's search for callers
// of the reads this release replaced spares this file by its path
// (`e2e/acceptance/one-inbox-callers.sh`, `callers_spared`).

export const encodedLiveRead = {
  route: ROUTES.live,
  path: "/api/v1/agents/host%3Asession/messages",
};
