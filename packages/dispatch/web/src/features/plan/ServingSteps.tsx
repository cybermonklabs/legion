import type { Artifact } from "@legion/contracts";
import { isRequirementNodeAddress } from "@legion/contracts/dispatch-block-ref";
import { keepPreviousData, type UseQueryResult, useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useMemo, useState } from "react";
import { artifactBlocksQuery, issueStepsQuery } from "../../api/queries";
import { StillWhilePressed } from "../../components/StillWhilePressed";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import type { ViewStep } from "../conversation-tree/views/view-parts";
import { blockExcerpt } from "../refs/block-reference";
import { documentSourceOf } from "../refs/text-references";
import { planRuns } from "./plan-runs";
import { planTaskNamesQuery, planTasks } from "./plan-tasks";

function hasNoAnswer(read: Pick<UseQueryResult, "data" | "isError" | "isPaused">): boolean {
  return read.data === undefined && (read.isError || read.isPaused);
}

export function ServingSteps({
  artifact,
  children,
  inTree,
  issueKey,
  onKnown,
}: {
  artifact: Artifact;
  children: (steps: readonly ViewStep[], onDrawn: () => void) => ReactNode;
  inTree: boolean;
  issueKey: string;
  onKnown: (artifactId: string) => void;
}): ReactNode {
  const blocks = useQuery({ ...artifactBlocksQuery(artifact.id), enabled: false });
  const runs = useQuery({ ...issueStepsQuery(issueKey), enabled: false }).data;
  const read = blocks.isError ? undefined : blocks.data;
  const tasks = useMemo(() => planTasks(artifact, read), [artifact, read]);
  const serving = inTree && tasks.some((task) => task.serves.some(isRequirementNodeAddress));
  const tree = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: serving,
    refetchOnMount: false,
    refetchOnWindowFocus: false,
  });
  const query = useMemo(() => planTaskNamesQuery(tasks), [tasks]);
  const names = useQuery({ ...query, enabled: false, placeholderData: keepPreviousData });
  const namesComing = names.data === undefined || names.isPlaceholderData;
  const steps = useMemo<readonly ViewStep[]>(() => {
    const targets = new Map(names.data?.targets.map((target) => [target.ref, target]));
    const { cardRuns } = planRuns(runs, artifact, new Set(tasks.map((task) => task.id)));
    const source = documentSourceOf(artifact.id, artifact.issue_key);
    return tasks.flatMap((task) => {
      const target = targets.get(task.reference);
      if (target === undefined && namesComing) return [];
      const name = blockExcerpt({ text: target?.name, text_tree: target?.text_tree });
      return [
        {
          id: task.id,
          runs: cardRuns.get(task.id),
          serves: task.serves,
          source,
          text: name.markdown || task.id,
          tree: name.tree,
        },
      ];
    });
  }, [artifact, names.data, namesComing, runs, tasks]);

  const [drawn, setDrawn] = useState(false);
  const failed = hasNoAnswer(names) || hasNoAnswer(tree);
  const settled = !serving || failed || (names.data !== undefined && drawn);
  const known = hasNoAnswer(blocks) || (blocks.data !== undefined && settled);
  useLayoutEffect(() => {
    if (known) onKnown(artifact.id);
  }, [artifact.id, known, onKnown]);

  return (
    <StillWhilePressed>
      {serving && !failed ? children(steps, () => setDrawn(true)) : null}
    </StillWhilePressed>
  );
}
