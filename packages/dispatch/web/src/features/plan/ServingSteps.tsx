import { isRequirementNodeAddress } from "@legion/contracts/dispatch-block-ref";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { type ReactNode, useMemo } from "react";

import { artifactBlocksQuery, issueStepsQuery } from "../../api/queries";
import type { Artifact } from "../../api/types";
import type { ViewStep } from "../conversation-tree/views/view-parts";
import { documentSourceOf } from "../refs/text-references";
import { planRuns } from "./plan-runs";
import { planTaskNamesQuery, planTasks } from "./plan-tasks";

export function ServingSteps({
  artifact,
  children,
  issueKey,
}: {
  artifact: Artifact;
  children: (steps: readonly ViewStep[]) => ReactNode;
  issueKey: string;
}): ReactNode {
  const blocks = useQuery({ ...artifactBlocksQuery(artifact.id), enabled: false }).data;
  const runs = useQuery({ ...issueStepsQuery(issueKey), enabled: false }).data;
  const tasks = useMemo(() => planTasks(artifact, blocks), [artifact, blocks]);
  const query = useMemo(() => planTaskNamesQuery(tasks), [tasks]);
  const names = useQuery({ ...query, enabled: false, placeholderData: keepPreviousData });
  const steps = useMemo<readonly ViewStep[]>(() => {
    const targets = new Map(names.data?.targets.map((target) => [target.ref, target]));
    const { cardRuns } = planRuns(runs, artifact, new Set(tasks.map((task) => task.id)));
    const source = documentSourceOf(artifact.id, artifact.issue_key);
    return tasks.flatMap((task) => {
      const target = targets.get(task.reference);
      if (target === undefined && names.isPlaceholderData) return [];
      return [
        {
          id: task.id,
          runs: cardRuns.get(task.id),
          serves: task.serves,
          source,
          text: target?.name || task.id,
          tree: target?.text_tree,
        },
      ];
    });
  }, [artifact, names.data, names.isPlaceholderData, runs, tasks]);
  if (names.data === undefined && !names.isError) return null;
  return steps.some((step) => step.serves.some(isRequirementNodeAddress)) ? children(steps) : null;
}
