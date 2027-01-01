import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { roleDocument } from "../../api/issue-cache";
import { artifactBlocksQuery, issueCoverageQuery, standingResultsQuery } from "../../api/queries";
import type { ArtifactBlock, IssueDetails } from "../../api/types";
import { drawsWritten, entriesDrawn, useTreeCounts } from "../conversation-tree/tree-counts";
import type { TreeViewsDrawn } from "../conversation-tree/tree-here";
import { issueDecisionsQuery } from "../doc/spec-marks";
import type { TabCounts } from "../issue/issue-tab-list";
import { EVENT_FRESH } from "../refs/reference-queries";

const planTasksIn = (blocks: readonly ArtifactBlock[]): number =>
  blocks.filter((block) => block.type === "plan_task").length;

/** How many entries each view of the issue draws. */
export function useViewCounts(issue: IssueDetails, views: TreeViewsDrawn): TabCounts {
  const { key } = issue;
  const written = drawsWritten(views);
  const plan = roleDocument(issue, "plan")?.id;
  const inTree = useTreeCounts(key, views);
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
  const spec = entriesDrawn(views, inTree?.spec, statements);
  const verification = entriesDrawn(views, inTree?.verification, checks);
  return useMemo(
    () => ({ decisions, plan: tasks, spec, verification }),
    [decisions, spec, tasks, verification]
  );
}
