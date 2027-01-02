import type { Artifact } from "@legion/contracts";
import { documentOfNode } from "../issue-artifacts";
import type { NodeChip, TreeNode } from "../issue-tree";

/**
 * The Gantt chart's one order, over rows of its own type.
 *
 * The order keeps the Plan view's walk: begin with each row nothing depends on, in the order
 * handed over, place its dependencies in that same order, then place the row. A chain stays
 * together. Rows that depend on each other form one cycle, drawn as one line with no bar.
 *
 * The chart's layout is the timeline's (`gantt-rows.ts`' `GanttLayout`). The order is pure: no
 * React, reads or clock.
 */

/** A chart row. Estimates are whole minutes. */
export interface GanttRow {
  readonly key: string;
  readonly label: string;
  readonly estimate?: number;
  /** The keys of the rows this row is blocked by. */
  readonly dependsOn: readonly string[];
}

export interface GanttCycle {
  readonly kind: "cycle";
  readonly rows: readonly GanttRow[];
}

export type GanttEntry = GanttCycle | { readonly kind: "row"; readonly row: GanttRow };

export function neededIds(task: TreeNode): readonly string[] {
  if (task.type !== "plan_task") return [];
  let ids: Set<string> | undefined;
  for (const { localNeedId } of task.chips) {
    if (localNeedId === undefined) continue;
    ids ??= new Set();
    ids.add(localNeedId);
  }
  return ids === undefined ? [] : [...ids];
}

export function taskDocumentIds(
  tasks: readonly TreeNode[],
  artifacts: ReadonlyMap<string, Artifact>
): readonly string[] {
  return [
    ...new Set(
      tasks.flatMap((task) => {
        const held = documentOfNode(task.id, artifacts);
        return held === undefined ? [] : [held.artifact.id];
      })
    ),
  ];
}

export function writtenOrder(
  tasks: readonly TreeNode[],
  artifacts: ReadonlyMap<string, Artifact>,
  written: ReadonlyMap<string, readonly string[]>
): readonly TreeNode[] {
  const places = new Map<string, number>();
  let place = 0;
  for (const [id, blocks] of written) {
    for (const block of blocks) {
      places.set(`${id} ${block}`, place);
      place += 1;
    }
  }
  const placeOf = (task: TreeNode): number => {
    const held = documentOfNode(task.id, artifacts);
    const at = held === undefined ? undefined : places.get(`${held.artifact.id} ${held.blockId}`);
    return at ?? Number.POSITIVE_INFINITY;
  };
  return tasks
    .map((task, index) => ({ index, place: placeOf(task), task }))
    .sort((one, other) =>
      one.place === other.place ? one.index - other.index : one.place - other.place
    )
    .map((held) => held.task);
}

export function needsChip(task: TreeNode, needed: TreeNode): NodeChip | undefined {
  if (task.type !== "plan_task") return undefined;
  return task.chips.find((chip) => chip.localNeedId === needed.id);
}
