/** Aggregator of every state declared under `e2e/stub/answers/states/` (plan D5).
 *
 *  Starts empty; later workers register each family's states here as families move off recordings. */
import { agentNameLongState, agentNameState } from "./states/agent-name";
import {
  blockReferencesCommentState,
  blockReferencesState,
  blockReferencesTwiceState,
} from "./states/block-references";
import { emphasisBesideATildeState } from "./states/emphasis-beside-a-tilde";
import { externalLinksState } from "./states/external-links";
import { hoverPreviewState } from "./states/hover-preview";
import { inboxDrawerShortcutState, inboxDrawerState } from "./states/inbox-drawer";
import { inboxGroupingState } from "./states/inbox-grouping";
import { inboxReadingPaneState } from "./states/inbox-reading-pane";
import { inboxSearchState, inboxSearchSteppedState } from "./states/inbox-search";
import {
  inboxThreadsDeletedRootState,
  inboxThreadsRepliesState,
  inboxThreadsTwelveState,
} from "./states/inbox-threads";
import { inboxViewState } from "./states/inbox-view";
import { indentedCodeWhitespaceLinesState } from "./states/indented-code-whitespace-lines";
import { keyboardAsksState, keyboardBoardState, keyboardChordState } from "./states/keyboard";
import {
  keyboardInboxAgentFilterState,
  keyboardInboxAnsweringState,
  keyboardInboxAssigneeState,
  keyboardInboxEmptyState,
  keyboardInboxPaneState,
  keyboardInboxState,
  keyboardInboxTwinsState,
  keyboardInboxUnknownAsksState,
} from "./states/keyboard-inbox";
import {
  keyboardIssueBandsState,
  keyboardIssueBoardState,
  keyboardIssueClosedState,
  keyboardIssueCollapsedState,
  keyboardIssueListState,
} from "./states/keyboard-issue";
import {
  keyboardPaletteArchitectureState,
  keyboardPaletteBoardState,
  keyboardPaletteInboxState,
  keyboardPaletteListState,
  keyboardPaletteNestedArchitectureState,
  keyboardPaletteSearchFaultState,
  keyboardPaletteState,
} from "./states/keyboard-palette";
import { layoutState } from "./states/layout";
import { layoutMeasureState } from "./states/layout-measure";
import { layoutRuleBroadcastReadState } from "./states/layout-rule";
import { layoutStressState } from "./states/layout-stress";
import { leafMarksState } from "./states/leaf-marks";
import { machinesOneState, machinesState } from "./states/machines";
import { navBadgeState, navState } from "./states/nav";
import { planTabState } from "./states/plan-tab";
import { polishState } from "./states/polish";
import {
  projectBandsState,
  projectFilterState,
  projectLongTitleState,
  projectPhoneState,
  projectReferencesState,
} from "./states/project";
import {
  buildPollState,
  proofAgentStateState,
  proofCommentCitingState,
  proofDocumentReadState,
  proofIssueStateState,
  proofThreadReadState,
} from "./states/proof";
import { readbackState } from "./states/readback";
import { searchGroupState, searchPhoneState, searchState } from "./states/search";
import { shellState, shellWhoamiFaultState } from "./states/shell";
import { smokeState } from "./states/smoke";
import { specPrimaryState } from "./states/spec-primary";
import { strikethroughState } from "./states/strikethrough";
import {
  tableControlsPhoneListState,
  tableControlsPhoneOptionsState,
  tableControlsState,
} from "./states/table-controls";
import { textTypedBlocksState } from "./states/text-typed-blocks";
import { themeState } from "./states/theme";
import { threadsOrderReadState, threadsOrderUnreadState } from "./states/threads-order";
import { unknownDirectiveState } from "./states/unknown-directive";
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
  unknownDirectiveState,
  textTypedBlocksState,
  externalLinksState,
  specPrimaryState,
  planTabState,
  blockReferencesState,
  blockReferencesTwiceState,
  blockReferencesCommentState,
  threadsOrderReadState,
  threadsOrderUnreadState,
  hoverPreviewState,
  agentNameState,
  agentNameLongState,
  searchState,
  searchPhoneState,
  searchGroupState,
  projectPhoneState,
  projectFilterState,
  projectReferencesState,
  projectBandsState,
  projectLongTitleState,
  machinesState,
  machinesOneState,
  inboxDrawerState,
  inboxDrawerShortcutState,
  inboxGroupingState,
  inboxReadingPaneState,
  inboxThreadsRepliesState,
  inboxThreadsTwelveState,
  inboxThreadsDeletedRootState,
  inboxViewState,
  inboxSearchState,
  inboxSearchSteppedState,
  keyboardChordState,
  keyboardAsksState,
  keyboardBoardState,
  keyboardIssueListState,
  keyboardIssueBandsState,
  keyboardIssueClosedState,
  keyboardIssueCollapsedState,
  keyboardIssueBoardState,
  keyboardPaletteState,
  keyboardPaletteSearchFaultState,
  keyboardPaletteInboxState,
  keyboardPaletteBoardState,
  keyboardPaletteListState,
  keyboardPaletteArchitectureState,
  keyboardPaletteNestedArchitectureState,
  keyboardInboxState,
  keyboardInboxUnknownAsksState,
  keyboardInboxTwinsState,
  keyboardInboxAssigneeState,
  keyboardInboxAgentFilterState,
  keyboardInboxAnsweringState,
  keyboardInboxPaneState,
  keyboardInboxEmptyState,
  tableControlsState,
  tableControlsPhoneListState,
  tableControlsPhoneOptionsState,
  layoutMeasureState,
  layoutStressState,
  layoutRuleBroadcastReadState,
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
