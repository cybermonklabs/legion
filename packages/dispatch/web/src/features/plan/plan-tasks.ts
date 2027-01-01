import { isRequirementNodeAddress } from "@legion/contracts/dispatch-block-ref";
import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { roleDocument } from "../../api/issue-cache";
import { artifactBlocksQuery, referenceTargetsQuery } from "../../api/queries";
import type { Artifact, ArtifactBlock, IssueDetails } from "../../api/types";
import { blockPointers } from "../doc/block-pointers";
import { addAskedReference } from "../refs/asked-references";
import { withBlock } from "../refs/block-reference";
import { EVENT_FRESH } from "../refs/reference-target";
import { buildDispatchReference, documentRoute } from "../refs/routes";

export interface PlanTask {
  readonly id: string;
  readonly reference: string;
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

export function holdsWords(words: string, wanted: string): boolean {
  return wanted === "" || words.toLowerCase().includes(wanted);
}

export function usePlanTaskCount(issue: IssueDetails, filter: string): number | undefined {
  const plan = roleDocument(issue, "plan");
  const blocks = useQuery({
    ...artifactBlocksQuery(plan?.id ?? ""),
    enabled: plan !== undefined,
  }).data;
  const tasks = useMemo(() => planTasks(plan, blocks), [plan, blocks]);
  const wanted = filter.trim().toLowerCase();
  const query = useMemo(() => planTaskNamesQuery(tasks), [tasks]);
  const named = useQuery({
    ...query,
    ...EVENT_FRESH,
    enabled: wanted !== "" && tasks.length > 0,
  }).data;
  if (plan === undefined) return 0;
  if (blocks === undefined) return undefined;
  if (wanted === "" || tasks.length === 0) return tasks.length;
  if (named === undefined) return undefined;
  const targets = new Map((named.targets ?? []).map((target) => [target.ref, target]));
  return tasks.filter((task) => {
    const target = targets.get(task.reference);
    return holdsWords((target?.gone ? "" : target?.name) || task.id, wanted);
  }).length;
}
