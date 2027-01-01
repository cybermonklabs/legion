import { type ReactNode, useMemo } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { briefCounts, IssueThreeThings } from "../IssueThreeThings";
import { issueAddress } from "../issue-address";
import { NoTooltips } from "../NoTooltips";
import { useIssueNames } from "../one-line";
import { useOutlineReads } from "../outline-reads";
import type { SlotProps } from "../slot-props";
import { specSummary } from "../spec-summary";

export function InShortSlot({ issue, route }: SlotProps): ReactNode {
  const { hash, search } = useLocation();
  const specSlug = primarySpec(issue)?.slug ?? "";
  const address = issueAddress(route, search, hash, specSlug);
  const { namesHeld, readsHeld, root } = useOutlineReads(issue);
  const summary = useMemo(() => specSummary(root, specSlug), [root, specSlug]);
  const counts = useMemo(
    () => briefCounts({ namesHeld, readsHeld, root }, address.filter),
    [address.filter, namesHeld, readsHeld, root]
  );
  const lineNames = useIssueNames(issue.key);
  return (
    <NoTooltips>
      <IssueThreeThings
        counts={counts}
        issueKey={issue.key}
        lineNames={lineNames}
        look="contents"
        summary={summary}
      />
    </NoTooltips>
  );
}
