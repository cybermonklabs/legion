import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { IssueDetails } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { EmptyState } from "../../components/EmptyState";
import { Timestamp } from "../../components/list/age";
import { StatusPill } from "../../components/list/status";
import {
  card,
  linkHoverText,
  linkText,
  pressClearanceMore,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { PlannedChanges, PlannedNewIssues } from "../going/page/Planned";
import { statusText } from "../project/board-model";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { GitHubLink } from "./GitHubLink";

export function ChildrenTab({ issue }: { issue: IssueDetails }): ReactNode {
  if ((issue.children ?? []).length === 0) {
    return (
      <>
        <EmptyState
          elementTiming="issue-panel-empty"
          label="Children empty state"
          message="No child issues"
        />
        <PlannedNewIssues parent={issue.key} />
      </>
    );
  }

  return (
    <>
      <ul className="space-y-2">
        {(issue.children ?? []).map((child, index) => (
          <li className={`rounded-lg p-3 ${card}`} key={child.key}>
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <Link
                className={`min-w-0 font-medium [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
                to={buildIssuePath({ key: child.key, kind: "issue" })}
                {...referenceTriggerProps({ key: child.key, kind: "issue" })}
                {...{ elementtiming: index === 0 ? "issue-panel-content" : undefined }}
              >
                {child.key} · {child.title}
              </Link>
              <span
                className={`flex shrink-0 items-center gap-x-3 text-sm whitespace-nowrap ${textSecondaryOnSurface}`}
              >
                <StatusPill status={child.status}>{statusText(child.status)}</StatusPill>
                <span>
                  {child.subtree_done}/{child.subtree_total} done
                </span>
              </span>
            </div>
            <div
              className={`mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-sm xl:any-pointer-coarse:has-[[data-layout-more]]:mt-3 ${textSecondaryOnSurface}`}
            >
              <Timestamp at={child.active_at} />
              {(child.external_links ?? []).length === 0 ? null : (
                <CappedGroup
                  className={`flex min-w-0 max-w-full flex-wrap items-center gap-x-3 gap-y-1 ${pressClearanceMore}`}
                  label="links"
                  name="child-links"
                >
                  {(child.external_links ?? []).map((link) => (
                    <span className="flex min-w-0 max-w-full items-center" key={link.url}>
                      <GitHubLink link={link} />
                    </span>
                  ))}
                </CappedGroup>
              )}
            </div>
            <PlannedChanges item={child.key} />
          </li>
        ))}
      </ul>
      <PlannedNewIssues parent={issue.key} />
    </>
  );
}
