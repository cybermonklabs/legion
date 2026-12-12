import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { isDocument, primarySpec } from "../../../api/issue-cache";
import { userStateQuery } from "../../../api/queries";
import { issuePriority } from "../../issue/issue-priority";
import { stateForIssue } from "../../issue/pins";
import { useIssuePriority } from "../../issue/useIssuePriority";
import { useOpenDetailsAt } from "../details-rows";
import { IssueHeader } from "../IssueHeader";
import { issueAddress } from "../issue-address";
import { NoTooltips } from "../NoTooltips";
import type { SlotProps } from "../slot-props";
import { useHeaderKeys } from "../useHeaderKeys";
import { useIssueHeaderWrites } from "../useIssueHeaderWrites";
import { readsAddress, useViewReads } from "../view-reads";

/**
 * The header (`IssueHeader.tsx`): the key, the title and the one properties line, inside
 * `NoTooltips`, so each shared control in it draws the page's words and no tooltip.
 *
 * The document it draws the approval of is the issue's primary document, as the page's own issue
 * read holds it (`primarySpec`, the `drawn.spec` of today's page's `useIssueDetail`), and the
 * reader's state of the issue is the shell's one read of their state, as Details reads it
 * (`slots/details.tsx`): the slot makes no read of the whole issue, which the page does not hold.
 * The count of what waits on the reader reads the coverage as the view the address opens reads it
 * (`view-reads.ts`), whole on a view that reads it whole and without the requirements' words on
 * one that reads that, so it sends no read beyond the view's own.
 * The header makes its own set of the issue's writes; Details makes another, and each write goes
 * in the issue's one line of the keyed store (`issue:<key>`), so the two keep their order. The
 * picker, the digits and the palette's Set priority rows share one priority write, so a refusal
 * is said once, here.
 */
export function HeaderSlot({ issue, route }: SlotProps): ReactNode {
  const { hash, search } = useLocation();
  const spec = primarySpec(issue);
  const view = useViewReads(
    issue,
    readsAddress(issueAddress(route, search, hash, spec?.slug), route, search)
  );
  const state = useQuery(userStateQuery()).data;
  const issueState = stateForIssue(state, issue.key);
  const writes = useIssueHeaderWrites(issue, issueState);
  const priorityWrite = useIssuePriority(issue.key, issuePriority(issue));
  useHeaderKeys(priorityWrite);
  const openDetailsAt = useOpenDetailsAt();
  return (
    <NoTooltips>
      <IssueHeader
        documentArtifact={spec !== undefined && isDocument(spec) ? spec : undefined}
        isClosed={issue.closed_at !== null}
        issue={issue}
        onOpenField={(field) => openDetailsAt(field, true)}
        onOpenLabels={() => openDetailsAt("labels")}
        priorityWrite={priorityWrite}
        state={issueState}
        waitingCoverage={view.coverage}
        writes={writes}
      />
    </NoTooltips>
  );
}
