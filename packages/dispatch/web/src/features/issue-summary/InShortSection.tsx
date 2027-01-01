import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import type { IssueDetails } from "../../api/types";
import { keptConversationSwitch } from "../issue/conversation-switch";
import { useIssueNames } from "../issue-page/one-line";
import { buildIssuePath } from "../refs/page-routes";
import { IssueThreeThings } from "./IssueThreeThings";
import type { InShort } from "./useInShort";

/** "In short" where the issue page draws it from `useInShort`: its two rows open the page's own
 *  Plan and Verification tabs, keeping the page's switch as the tab row does. */
export function InShortSection({
  inShort,
  issue,
}: {
  readonly inShort: InShort;
  readonly issue: IssueDetails;
}): ReactNode {
  const { search } = useLocation();
  const lineNames = useIssueNames(issue.key);
  return (
    <IssueThreeThings
      counts={inShort.counts}
      lineNames={lineNames}
      look="contents"
      summary={inShort.summary}
      to={(filter) => ({
        pathname: buildIssuePath({ key: issue.key, kind: filter }),
        search: keptConversationSwitch(search),
      })}
    />
  );
}
