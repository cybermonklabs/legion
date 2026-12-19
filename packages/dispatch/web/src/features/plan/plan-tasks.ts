import { parseBlockPointerValue } from "@legion/contracts/dispatch-block-ref";

import type { Artifact, ArtifactBlock } from "../../api/types";
import { withBlock } from "../refs/block-reference";
import { useReferenceLabel, useReferenceTarget } from "../refs/reference-target";
import { buildDispatchReference, documentRoute, parseNodeReference } from "../refs/routes";

/*
 * The Plan tab's list of tasks as it is read: which tasks it lists and the words each link in it
 * shows. The tab draws the list from these (`PlanTab.tsx`), and what reads the tab's links ahead
 * of its code (`PlanTabReads.tsx`) reads them by the same rules, so the two make the same reads.
 */

/** One `plan_task` of the plan as the list draws it: its reference and its two pointer sets. */
export interface PlanTask {
  readonly id: string;
  readonly reference: string;
  readonly serves: readonly string[];
  readonly needs: readonly string[];
}

/** The `block[]` attribute `name` of `block` as the pointers it holds; empty for a block that
 *  carries none and for a value the server would refuse, which no stored block holds. */
function pointers(block: ArtifactBlock, name: string): readonly string[] {
  const value = block.attributes?.find((attribute) => attribute.name === name)?.value;
  // A pointer value is text; only a `minutes` attribute's value is a number.
  return typeof value === "string" ? (parseBlockPointerValue(value) ?? []) : [];
}

/** The `plan_task` blocks of `artifact`'s `blocks`, in their order, each with its reference and
 *  the pointers it holds. */
export function planTasks(artifact: Artifact, blocks: readonly ArtifactBlock[]): PlanTask[] {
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
              serves: pointers(block, "serves"),
              needs: pointers(block, "needs"),
            },
          ];
    });
}

/** The words a link to the block `reference` shows: the label every link to a reference shows
 *  (`useReferenceLabel`), from the block's own words once the graph answers them, and undefined
 *  until then. Every block the list links to is a document's - the task's own, and what its
 *  pointers name, which is never a block of a comment or a message (`parseBlockPointerValue`) -
 *  so no link here prints a post. */
export function useBlockLinkLabel(reference: string): string | undefined {
  const route = parseNodeReference(reference);
  return useReferenceLabel(route, useReferenceTarget(route, { text: false }), true).text;
}
