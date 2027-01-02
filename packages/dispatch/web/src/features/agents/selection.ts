import type { Agent } from "@legion/contracts";

export type MatchingSelectionState = "none" | "some" | "all";

export interface MatchingSelection {
  readonly matchingCount: number;
  readonly selectedMatching: number;
  readonly selectedHidden: number;
  readonly selectedGone: number;
  readonly selectedUnknown: number;
  readonly state: MatchingSelectionState;
}

function countSelected(rows: readonly Agent[], selected: ReadonlySet<string>): number {
  let count = 0;
  for (const agent of rows) if (selected.has(agent.session_id)) count += 1;
  return count;
}

export function matchingSelection(
  listed: readonly Agent[],
  matching: readonly Agent[],
  selected: ReadonlySet<string>,
  current: boolean
): MatchingSelection {
  const selectedMatching = countSelected(matching, selected);
  const selectedListed = countSelected(listed, selected);
  const selectedMissing = selected.size - selectedListed;
  const state =
    selectedMatching === 0 ? "none" : selectedMatching === matching.length ? "all" : "some";
  return {
    matchingCount: matching.length,
    selectedGone: current ? selectedMissing : 0,
    selectedHidden: selectedListed - selectedMatching,
    selectedMatching,
    selectedUnknown: current ? 0 : selectedMissing,
    state,
  };
}

export function selectionSummary(selection: MatchingSelection): string {
  const { matchingCount, selectedGone, selectedHidden, selectedMatching, selectedUnknown } =
    selection;
  const more = selectedMatching === 0 ? "" : "more ";
  const parts = [
    selectedMatching === 0
      ? `${matchingCount} matching`
      : `${selectedMatching} of ${matchingCount} matching selected`,
  ];
  if (selectedHidden > 0) parts.push(`${selectedHidden} ${more}selected outside the filter`);
  if (selectedGone > 0) parts.push(`${selectedGone} ${more}selected, no longer listed`);
  if (selectedUnknown > 0) parts.push(`${selectedUnknown} ${more}selected, state unknown`);
  return parts.join(" · ");
}

export function groupCountLabel(rows: readonly Agent[], selected: ReadonlySet<string>): string {
  const count = countSelected(rows, selected);
  return `(${rows.length}${count === 0 ? "" : `, ${count} selected`})`;
}

export function toggleMatching(
  matching: readonly Agent[],
  selected: ReadonlySet<string>
): Set<string> {
  const next = new Set(selected);
  const selectAll = countSelected(matching, selected) !== matching.length;
  for (const agent of matching) {
    if (selectAll) next.add(agent.session_id);
    else next.delete(agent.session_id);
  }
  return next;
}
