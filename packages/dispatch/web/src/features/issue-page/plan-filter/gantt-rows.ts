import { roleDocument } from "../../../api/issue-cache";
import type { ArtifactBlock, IssueDetails } from "../../../api/types";
import { estimateMinutes } from "../../plan/task-size";
import { drawnLine, firstLineOf } from "../first-line";
import { artifactsBySlug, documentOfNode } from "../issue-artifacts";
import { nodeWords, type TreeNode } from "../issue-tree";
import { type GanttRow, neededIds } from "./plan-order";

export interface PlanTaskReads {
  readonly issue: IssueDetails;
  /** The plan's blocks read (artifactBlocksQuery); undefined while out or refused. */
  readonly blocks: readonly ArtifactBlock[] | undefined;
  /** The whole plan's tasks in writtenOrder, before the words filter. */
  readonly tasks: readonly TreeNode[];
}

export function planTaskRows({ issue, blocks, tasks }: PlanTaskReads): readonly GanttRow[] {
  const plan = roleDocument(issue, "plan");
  const bySlug = artifactsBySlug(issue);
  const byBlock = new Map((blocks ?? []).map((block) => [block.id, block]));
  const notTasks = new Set(tasks.flatMap((task) => (task.type === "plan_task" ? [] : [task.id])));
  return tasks.map((task): GanttRow => {
    const held = documentOfNode(task.id, bySlug);
    const block = task.type === "plan_task" && held?.artifact.id === plan?.id ? held : undefined;
    const estimate = estimateMinutes(
      block === undefined
        ? undefined
        : byBlock.get(block.blockId)?.attributes?.find((attribute) => attribute.name === "size")
            ?.value
    );
    return {
      dependsOn: neededIds(task).filter((id) => !notTasks.has(id)),
      ...(estimate === undefined ? {} : { estimate }),
      key: task.id,
      label: drawnLine(firstLineOf(nodeWords(task))),
    };
  });
}
