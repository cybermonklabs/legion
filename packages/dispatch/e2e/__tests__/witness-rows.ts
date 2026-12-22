import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { ordersOf, type WitnessCase, witnessCases } from "../witness/cases";
import type { RowPlace } from "../witness/expectations";
import { judge, netChange } from "../witness/judge";
import { placementOf } from "../witness/placement";
import type { RowExpectation } from "../witness/row-expectation";
import { topologiesOf, topologyOf } from "../witness/run-plan";

export function named(id: string): WitnessCase {
  const entry = witnessCases.find((candidate) => candidate.id === id);
  if (entry === undefined) throw new Error(`no case ${id}`);
  return entry;
}

export function misplaced(tree: DocumentJSON, wanted: RowExpectation) {
  if (wanted.placement === undefined) throw new Error("no placement to test");
  return placementOf(tree, wanted.placement);
}

export function judged(witnessCase: WitnessCase, tree: DocumentJSON) {
  return judge({
    ...netChange([
      ...(witnessCase.before ?? []),
      ...witnessCase.steps,
      ...(witnessCase.after ?? []),
    ]),
    fixture: witnessCase.fixture,
    surfaces: ["stored", "reloaded:A", "live:b"].map((name) => ({ name, tree })),
  });
}

/** Each row of `witnessCase` the witness files run, but for whether it runs at the merge base:
 *  every order on one process and on two, in every topology it runs in there, of one build or,
 *  with `crossBuild`, where b serves the previous release. */
export function rowsOf(
  witnessCase: WitnessCase,
  crossBuild = false
): Omit<RowPlace, "mergeBase">[] {
  return ([1, 2] as const).flatMap((processes) =>
    ordersOf(witnessCase, processes).flatMap((order) =>
      topologiesOf(witnessCase, processes, crossBuild).map((name) => ({
        case: witnessCase,
        order,
        topology: topologyOf(witnessCase, processes, name),
      }))
    )
  );
}
