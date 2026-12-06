import type { ReactNode } from "react";

import type { RefusedRow } from "../../issue/IssueSidebar";
import { issuePriority } from "../../issue/issue-priority";
import { stateForIssue } from "../../issue/pins";
import { useIssueDetail } from "../../issue/useIssueDetail";
import { useIssuePriority } from "../../issue/useIssuePriority";
import { IssueHeader } from "../IssueHeader";
import { NoTooltips } from "../NoTooltips";
import type { SlotProps } from "../slot-props";
import { useHeaderKeys } from "../useHeaderKeys";
import { useIssueHeaderWrites } from "../useIssueHeaderWrites";

/**
 * The header (`IssueHeader.tsx`): the tree, the title and the one line of state, inside
 * `NoTooltips`, so each shared control in it draws the page's words and no tooltip.
 *
 * The primary document and the reader's state of the issue are the reads today's page makes
 * (`useIssueDetail`'s `stateForIssue`).
 * The header makes its own set of the issue's writes; the sidebar makes another, and each write
 * goes in the issue's one line of the keyed store (`issue:<key>`), so the two keep their order.
 * The picker, the digits and the palette's Set priority rows share one priority write, so a
 * refusal is said once, here. What the sidebar's rows hold refused while the page folds the
 * sidebar away is the page's to hand it (`IssueOutlinePage`), since slots share no state.
 */
export function HeaderSlot({
  issue,
  route,
  sidebarFolded,
  sidebarRefusals,
}: SlotProps & {
  readonly sidebarFolded?: boolean;
  readonly sidebarRefusals?: readonly RefusedRow[];
}): ReactNode {
  const { state } = useIssueDetail(route);
  const issueState = stateForIssue(state.data, issue.key);
  const writes = useIssueHeaderWrites(issue, issueState);
  const priorityWrite = useIssuePriority(issue.key, issuePriority(issue));
  useHeaderKeys(priorityWrite);
  return (
    <NoTooltips>
      <IssueHeader
        isClosed={issue.closed_at !== null}
        issue={issue}
        priorityWrite={priorityWrite}
        sidebarFolded={sidebarFolded}
        sidebarRefusals={sidebarRefusals}
        state={issueState}
        writes={writes}
      />
    </NoTooltips>
  );
}
