/** Aggregator of every state declared under `e2e/stub/answers/states/` (plan D5).
 *
 *  Starts empty; later workers register each family's states here as families move off recordings. */
import {
  buildPollState,
  proofAgentStateState,
  proofCommentCitingState,
  proofDocumentReadState,
  proofIssueStateState,
  proofThreadReadState,
} from "./states/proof";
import { readbackState } from "./states/readback";
import { smokeState } from "./states/smoke";
import type { IdMap, StateDefinition } from "./types";

/** Any state stored in the registry (heterogeneous over each state's own `Ids` and `Scene`). */
export type RegisteredState = StateDefinition<IdMap, unknown>;

export const states: readonly RegisteredState[] = [
  smokeState,
  buildPollState,
  proofCommentCitingState,
  proofAgentStateState,
  proofThreadReadState,
  proofDocumentReadState,
  proofIssueStateState,
  readbackState,
];

export const statesById: ReadonlyMap<string, RegisteredState> = new Map(
  states.map((state) => [state.id, state])
);

export function stateById(id: string): RegisteredState {
  const found = statesById.get(id);
  if (found === undefined) {
    throw new Error(`Unknown stub answer state: ${id}`);
  }
  return found;
}
