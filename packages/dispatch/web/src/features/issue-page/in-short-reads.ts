import type { IssueDetails } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { primarySpec, roleDocument } from "../../api/issue-cache";
import { artifactBlocksQuery, standingResultsQuery } from "../../api/queries";
import { EVENT_FRESH } from "../refs/reference-queries";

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
