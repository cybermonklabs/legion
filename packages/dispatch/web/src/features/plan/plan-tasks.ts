import { isRequirementNodeAddress } from "@legion/contracts/dispatch-block-ref";

import { referenceTargetsQuery } from "../../api/queries";
import type { Artifact, ArtifactBlock } from "../../api/types";
import { blockPointers } from "../doc/block-pointers";
import { timelineTaskId } from "../issue-page/timeline/timeline-arithmetic";
import { addAskedReference } from "../refs/asked-references";
import { withBlock } from "../refs/block-reference";
import { buildDispatchReference, documentRoute } from "../refs/routes";
import { type PlanEntry, planOrder } from "./plan-order";
import { estimateMinutes } from "./task-size";

export interface PlanTask {
  readonly id: string;
  readonly reference: string;
  readonly serves: readonly string[];
  readonly needs: readonly string[];
  readonly child?: string;
  readonly size?: number;
  readonly words?: string;
}

export function planTaskKey(task: Pick<PlanTask, "child" | "id">): string {
  return timelineTaskId({ issue_key: task.child, key: task.id });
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
      return route === undefined
        ? []
        : [
            {
              id: block.id,
              reference: buildDispatchReference(route),
              serves: blockPointers(block, "serves"),
              needs: blockPointers(block, "needs"),
              ...sizeOf(block),
            },
          ];
    });
}

function sizeOf(block: ArtifactBlock): { readonly size?: number } {
  const size = estimateMinutes(
    block.attributes?.find((attribute) => attribute.name === "size")?.value
  );
  return size === undefined ? {} : { size };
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
