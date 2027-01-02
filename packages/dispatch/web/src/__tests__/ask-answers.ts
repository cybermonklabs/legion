import type { AskV2 } from "@legion/contracts/dispatch-api-v2";

import type { AskRead } from "../api/types";

export function askAnswer({ ask, ...thread }: AskRead): AskV2 {
  return {
    ...ask,
    document: null,
    issue: null,
    last_reply: null,
    priority: null,
    ref: `dispatch://${ask.issue_key}/ask/${ask.id}`,
    scope_artifact_id: "artifact-1",
    thread,
  } as AskV2;
}
