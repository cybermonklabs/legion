import type { Artifact } from "../../../api/types";
import type { PlanEntry } from "../../plan/plan-order";
import { documentOfNode } from "../issue-artifacts";
import type { TreeNode } from "../issue-tree";

export interface GanttRow {
  readonly key: string;
  readonly label: string;
  readonly estimate?: number;
  /** The keys of the rows this row is blocked by. */
  readonly dependsOn: readonly string[];
}

export type GanttEntry = PlanEntry<GanttRow>;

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
