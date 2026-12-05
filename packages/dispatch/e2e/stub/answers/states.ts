/** Aggregator of every state declared under `e2e/stub/answers/states/` (plan D5).
 *
 *  Starts empty; later workers register each family's states here as families move off recordings. */
import { emphasisBesideATildeState } from "./states/emphasis-beside-a-tilde";
import { indentedCodeWhitespaceLinesState } from "./states/indented-code-whitespace-lines";
import { layoutState } from "./states/layout";
import { leafMarksState } from "./states/leaf-marks";
import { navBadgeState, navState } from "./states/nav";
import { polishState } from "./states/polish";
import {
  buildPollState,
  proofAgentStateState,
  proofCommentCitingState,
  proofDocumentReadState,
  proofIssueStateState,
  proofThreadReadState,
} from "./states/proof";
import { readbackState } from "./states/readback";
import { shellState, shellWhoamiFaultState } from "./states/shell";
import { smokeState } from "./states/smoke";
import { strikethroughState } from "./states/strikethrough";
import { themeState } from "./states/theme";
import type { IdMap, StateDefinition } from "./types";

/** Any state stored in the registry (heterogeneous over each state's own `Ids` and `Scene`). */
export type RegisteredState = StateDefinition<IdMap, unknown>;

export const states: readonly RegisteredState[] = [
  smokeState,
  themeState,
  polishState,
  navState,
  navBadgeState,
  layoutState,
  shellState,
  shellWhoamiFaultState,
  buildPollState,
  proofCommentCitingState,
  proofAgentStateState,
  proofThreadReadState,
  proofDocumentReadState,
  proofIssueStateState,
  readbackState,
  strikethroughState,
  emphasisBesideATildeState,
  leafMarksState,
  indentedCodeWhitespaceLinesState,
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
