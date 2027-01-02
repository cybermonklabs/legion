import type { Artifact, ArtifactBlock } from "@legion/contracts";
import { isRequirementNodeAddress } from "@legion/contracts/dispatch-block-ref";
import { referenceTargetsQuery } from "../../api/queries";
import { blockPointers } from "../doc/block-pointers";
import { addAskedReference } from "../refs/asked-references";
import { withBlock } from "../refs/block-reference";
import {
  buildDispatchReference,
  documentRoute,
  type ItemReference,
  parseNodeReference,
} from "../refs/routes";

export interface PlanTask {
  readonly id: string;
  readonly reference: ItemReference;
  readonly serves: readonly string[];
  readonly needs: readonly string[];
  readonly child?: { readonly key: string; readonly reference: string };
}

function issueChild(key: string): NonNullable<PlanTask["child"]> {
  return { key, reference: buildDispatchReference({ key, kind: "issue" }) };
}

function boundChild(block: ArtifactBlock): PlanTask["child"] {
  const value = block.attributes?.find((attribute) => attribute.name === "issue")?.value;
  const route = typeof value === "string" ? parseNodeReference(value) : undefined;
  if (route?.kind !== "issue") return undefined;
  return issueChild(route.key);
}

export function cardChild(
  task: PlanTask,
  bindings: ReadonlyMap<string, string | null>
): PlanTask["child"] {
  const bound = bindings.get(task.id);
  if (bound === undefined) return task.child;
  return bound === null ? undefined : issueChild(bound);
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
      const child = boundChild(block);
      return [
        {
          id: block.id,
          reference: buildDispatchReference(route),
          serves: blockPointers(block, "serves"),
          needs: blockPointers(block, "needs"),
          ...(child === undefined ? {} : { child }),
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
    if (task.child !== undefined) addAskedReference(asked, task.child.reference);
  }
  return referenceTargetsQuery([...asked]);
}
