import { useQuery } from "@tanstack/react-query";

import { primarySpec, roleDocument } from "../../api/issue-cache";
import { artifactBlocksQuery, standingResultsQuery } from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import { EVENT_FRESH } from "../refs/reference-queries";

/** The reads "In short" needs that ask for nothing but the issue: the spec's blocks, where its
 *  summary stands; the plan's blocks, its steps; and the checks with their standing results, the
 *  read the Verification tab draws. A page calls this where its own first reads start, so these
 *  start with them. */
export function useInShortReads(issue: IssueDetails | undefined, enabled: boolean) {
  const spec = primarySpec(issue);
  const plan = roleDocument(issue, "plan");
  const specBlocks = useQuery({
    ...artifactBlocksQuery(spec?.id ?? ""),
    ...EVENT_FRESH,
    enabled: enabled && spec !== undefined,
  });
  const planBlocks = useQuery({
    ...artifactBlocksQuery(plan?.id ?? ""),
    ...EVENT_FRESH,
    enabled: enabled && plan !== undefined,
  });
  const results = useQuery({
    ...standingResultsQuery(issue?.key ?? "", true),
    ...EVENT_FRESH,
    enabled: enabled && issue !== undefined,
  });
  return { planBlocks, results, spec, specBlocks };
}
