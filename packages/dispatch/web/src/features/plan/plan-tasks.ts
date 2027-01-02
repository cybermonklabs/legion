import type { Artifact, ArtifactBlock } from "@legion/contracts";
import { isRequirementNodeAddress } from "@legion/contracts/dispatch-block-ref";
import { referenceTargetsQuery } from "../../api/queries";
import { blockPointers } from "../doc/block-pointers";
import { addAskedReference } from "../refs/asked-references";
import { withBlock } from "../refs/block-reference";
import { buildDispatchReference, documentRoute, type ItemReference } from "../refs/routes";

export interface PlanTask {
  readonly id: string;
  readonly reference: ItemReference;
  readonly serves: readonly string[];
  readonly needs: readonly string[];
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
