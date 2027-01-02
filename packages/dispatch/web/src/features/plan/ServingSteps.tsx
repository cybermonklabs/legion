import type { Artifact } from "@legion/contracts";
import { isRequirementNodeAddress } from "@legion/contracts/dispatch-block-ref";
import { type UseQueryResult, useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useMemo, useState } from "react";
import { usePageRead } from "../../api/page-error";
import { artifactBlocksQuery, issueStepsQuery } from "../../api/queries";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import type { ViewStep } from "../conversation-tree/views/view-parts";
import { blockExcerpt } from "../refs/block-reference";
import { documentSourceOf } from "../refs/text-references";
import { useReferenceTargets } from "../refs/useReferenceTargets";
import { planRuns } from "./plan-runs";
import { planTaskNamesQuery, planTasks } from "./plan-tasks";

function hasNoAnswer(read: Pick<UseQueryResult, "data" | "isError" | "isPaused">): boolean {
  return read.data === undefined && (read.isError || read.isPaused);
}

export function usePlanSteps(artifact: Artifact | undefined, inTree: boolean) {
  const blocksQuery = artifactBlocksQuery(artifact?.id ?? "");
  const blocks = useQuery({ ...blocksQuery, enabled: false });
  const blocksRead = usePageRead(blocksQuery.queryKey, blocks);
  const read = blocksRead.replaced ? undefined : blocks.data;
  const tasks = useMemo(() => planTasks(artifact, read), [artifact, read]);
  const query = useMemo(() => planTaskNamesQuery(tasks), [tasks]);
  const {
    data: names,
    read: namesRead,
    state: namesState,
  } = useReferenceTargets({
    ...query,
    enabled: false,
  });
  const serving = inTree && tasks.some((task) => task.serves.some(isRequirementNodeAddress));
  const unnamed = names === undefined && hasNoAnswer(namesRead);
  return {
    blocks,
    blocksRead,
    drawsTree: serving && !unnamed,
    names,
    namesComing: namesState.kind === "loading",
    serving,
    tasks,
  };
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
  const { blocks, drawsTree, names, namesComing, serving, tasks } = usePlanSteps(artifact, inTree);
  const runs = useQuery({ ...issueStepsQuery(issueKey), enabled: false }).data;
  const tree = useQuery({
    ...conversationTreeQuery(issueKey),
    enabled: serving,
    refetchOnMount: false,
    refetchOnWindowFocus: false,
  });
  const steps = useMemo<readonly ViewStep[]>(() => {
    const targets = new Map(names?.targets.map((target) => [target.ref, target]));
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
  }, [artifact, names, namesComing, runs, tasks]);

  const [drawn, setDrawn] = useState(false);
  const shown = drawsTree && !hasNoAnswer(tree);
  const settled = !shown || (names !== undefined && drawn);
  const known = hasNoAnswer(blocks) || (blocks.data !== undefined && settled);
  useLayoutEffect(() => {
    if (known) onKnown(artifact.id);
  }, [artifact.id, known, onKnown]);

  return shown ? children(steps, () => setDrawn(true)) : null;
}
