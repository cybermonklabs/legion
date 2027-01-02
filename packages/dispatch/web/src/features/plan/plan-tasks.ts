import { isRequirementNodeAddress } from "@legion/contracts/dispatch-block-ref";

import { referenceTargetsQuery } from "../../api/queries";
import type { Artifact, ArtifactBlock } from "../../api/types";
import { blockPointers } from "../doc/block-pointers";
import { estimateMinutes } from "../issue-page/plan-filter/gantt-rows";
import { type PlanEntry, planOrder } from "../issue-page/plan-filter/plan-order";
import { addAskedReference } from "../refs/asked-references";
import { withBlock } from "../refs/block-reference";
import { buildDispatchReference, documentRoute, type ItemReference } from "../refs/routes";

export interface PlanTask {
  readonly id: string;
  readonly reference: ItemReference;
  readonly serves: readonly string[];
  readonly needs: readonly string[];
  readonly child?: string;
  readonly size?: number;
  readonly words?: string;
}

export function planTaskKey(task: Pick<PlanTask, "child" | "id">): string {
  return task.child === undefined ? task.id : `${task.child}/${task.id}`;
}

function unpinned(reference: string): string {
  return reference.replace(/@[^/#]*(?=#)/, "");
}

export function orderedPlanTasks(tasks: readonly PlanTask[]): readonly PlanEntry<PlanTask>[] {
  const keys = new Map(tasks.map((task) => [unpinned(task.reference), planTaskKey(task)]));
  const rows = tasks.map((task) => ({
    dependsOn: task.needs.flatMap((reference) => keys.get(unpinned(reference)) ?? []),
    key: planTaskKey(task),
    task,
  }));
  return planOrder(rows).map((entry) =>
    entry.kind === "row"
      ? { kind: "row", row: entry.row.task }
      : { kind: "cycle", rows: entry.rows.map((row) => row.task) }
  );
}

export function planTasks(
  artifact: Artifact | undefined,
  blocks: readonly ArtifactBlock[] | undefined
): readonly PlanTask[] {
  if (blocks === undefined || artifact === undefined) return [];
  const document = documentRoute(artifact);
  return blocks
    .filter((block) => block.type === "plan_task")
    .flatMap((block) => {
      const route = withBlock(document, block.id);
      if (route === undefined) return [];
      const size = estimateMinutes(
        block.attributes?.find((attribute) => attribute.name === "size")?.value
      );
      return [
        {
          id: block.id,
          reference: buildDispatchReference(route),
          serves: blockPointers(block, "serves"),
          needs: blockPointers(block, "needs"),
          ...(size === undefined ? {} : { size }),
        },
      ];
    });
}

export function planTaskNamesQuery(tasks: readonly PlanTask[]) {
  const asked = new Set<string>();
  for (const task of tasks) {
    const serves = task.serves.filter((reference) => !isRequirementNodeAddress(reference));
    for (const reference of [task.reference, ...serves, ...task.needs]) {
      addAskedReference(asked, reference);
    }
  }
  return referenceTargetsQuery([...asked]);
}
