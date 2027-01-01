import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { roleDocument } from "../../api/issue-cache";
import { artifactBlocksQuery, issueCoverageQuery, standingResultsQuery } from "../../api/queries";
import type { ArtifactBlock, IssueDetails } from "../../api/types";
import { treeCountsOf } from "../conversation-tree/tree-counts";
import type { TreeViewsDrawn } from "../conversation-tree/tree-here";
import { conversationTreeQuery } from "../conversation-tree/useConversationTree";
import { issueDecisionsQuery } from "../doc/spec-marks";
import type { TabCounts } from "../issue/issue-tab-list";
import { EVENT_FRESH } from "../refs/reference-target";

const planTasksIn = (blocks: readonly ArtifactBlock[]): number =>
  blocks.filter((block) => block.type === "plan_task").length;

/**
 * How many entries each view of the issue draws: from the tree, from the written documents, or
 * from both where the page draws both. A count waits for every read it adds up.
 */
export function useViewCounts(issue: IssueDetails, views: TreeViewsDrawn): TabCounts {
  const { key } = issue;
  const inTree = views === "tree" || views === "both";
  const written = views === "today" || views === "both";
  const plan = roleDocument(issue, "plan")?.id;
  const tree = useQuery({
    ...conversationTreeQuery(key),
    ...EVENT_FRESH,
    enabled: inTree,
    select: treeCountsOf,
  }).data;
  const statements = useQuery({
    ...issueCoverageQuery(key),
    ...EVENT_FRESH,
    enabled: written,
    select: ({ requirements }) => requirements?.length ?? 0,
  }).data;
  const checks = useQuery({
    ...standingResultsQuery(key, false),
    ...EVENT_FRESH,
    enabled: written,
    select: (results) => results.checks?.length ?? 0,
  }).data;
  const decisions = useQuery({
    ...issueDecisionsQuery(key, true),
    ...EVENT_FRESH,
    select: ({ entries }) => entries?.length ?? 0,
  }).data;
  const tasks = useQuery({
    ...artifactBlocksQuery(plan ?? ""),
    ...EVENT_FRESH,
    enabled: plan !== undefined,
    select: planTasksIn,
  }).data;
  const added = (drawn: number | undefined, read: number | undefined) => {
    const nodes = inTree ? drawn : 0;
    const blocks = written ? read : 0;
    return views === "wait" || nodes === undefined || blocks === undefined
      ? undefined
      : nodes + blocks;
  };
  const spec = added(tree?.spec, statements);
  const verification = added(tree?.verification, checks);
  return useMemo(
    () => ({ decisions, plan: tasks, spec, verification }),
    [decisions, spec, tasks, verification]
  );
}
