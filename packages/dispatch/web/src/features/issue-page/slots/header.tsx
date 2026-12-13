import { hashKey, useQuery } from "@tanstack/react-query";
import { memo, type ReactNode } from "react";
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
import { readsAddress, useViewReads, type ViewReads } from "../view-reads";

/**
 * The header (`IssueHeader.tsx`): the key, the title and the one properties line, inside
 * `NoTooltips`, so each shared control in it draws the page's words and no tooltip.
 *
 * The primary document comes from the issue already held by the page, not a whole-issue read.
 * The waiting count shares its view's coverage shape so it adds no request.
 * The header makes its own set of the issue's writes; Details makes another, and each write goes
 * in the issue's one line of the keyed store (`issue:<key>`), so the two keep their order. The
 * picker, the digits and the palette's Set priority rows share one priority write, so a refusal
 * is said once, here.
 */
export function HeaderSlot({ issue, route }: SlotProps): ReactNode {
  const { hash, search } = useLocation();
  const view = useViewReads(
    issue,
    readsAddress(issueAddress(route, search, hash, primarySpec(issue)?.slug), route, search)
  );
  return <HeaderContents issue={issue} waitingCoverage={view.coverage} />;
}

/** Equivalent coverage reads must not redraw the properties line on a preset-only switch. */
const HeaderContents = memo(
  function HeaderContents({
    issue,
    waitingCoverage,
  }: Pick<SlotProps, "issue"> & { readonly waitingCoverage: ViewReads["coverage"] }): ReactNode {
    const spec = primarySpec(issue);
    const state = useQuery(userStateQuery());
    const issueState = stateForIssue(state.data, issue.key);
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
          waitingCoverage={waitingCoverage}
          writes={writes}
        />
      </NoTooltips>
    );
  },
  (before, after) =>
    before.issue === after.issue &&
    hashKey(before.waitingCoverage.queryKey) === hashKey(after.waitingCoverage.queryKey)
);
