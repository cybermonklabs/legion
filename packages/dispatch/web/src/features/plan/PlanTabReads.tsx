import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { artifactBlocksQuery } from "../../api/queries";
import type { Artifact } from "../../api/types";
import { planTasks, useBlockLinkLabel } from "./plan-tasks";

/** What one link of the list reads as it mounts (`BlockLink`). It draws nothing. */
function BlockLinkRead({ reference }: { reference: string }): null {
  useBlockLinkLabel(reference);
  return null;
}

/**
 * The reads the Plan tab's list of tasks makes as it mounts (`PlanTab`), started while the page's
 * code is still on its way (`features/issue/IssuePageReads.tsx`): the words of each task's own
 * link and of each block its pointers name, by the list's own rules (`planTasks`,
 * `useBlockLinkLabel`). It draws nothing. The plan's blocks are read from the cache alone, as the
 * landing put them there: where the cache does not hold them, the list reads them itself and its
 * links' reads go out once that read has answered.
 */
export function PlanTabReads({ artifact }: { artifact: Artifact }): ReactNode {
  const blocks = useQuery({ ...artifactBlocksQuery(artifact.id), enabled: false }).data;
  // A block two of a task's links name is one read, as it is on the tab.
  return planTasks(artifact, blocks ?? []).flatMap((task) =>
    [...new Set([task.reference, ...task.serves, ...task.needs])].map((reference) => (
      <BlockLinkRead key={`${task.id} ${reference}`} reference={reference} />
    ))
  );
}
