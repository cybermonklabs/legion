import type { AskV2 } from "@legion/contracts/dispatch-api-v2";

import type { AskRead } from "./types";

export function askRead({
  document: _document,
  issue: _issue,
  last_reply: _lastReply,
  mark: _mark,
  people: _people,
  priority: _priority,
  question_block_id: _questionBlock,
  ref: _ref,
  scope_artifact_id: _scope,
  thread,
  ...ask
}: AskV2): AskRead {
  if (thread === undefined) {
    throw new Error(`Dispatch answered question ${ask.id} without its thread`);
  }
  return { ask: ask as AskRead["ask"], ...thread };
}
