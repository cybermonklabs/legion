import { lazy, type ReactNode, Suspense } from "react";
import { Link } from "react-router-dom";

import type { IssueDetails } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { EmptyState } from "../../components/EmptyState";
import { Timestamp } from "../../components/list/age";
import { StatusPill } from "../../components/list/status";
import { card, linkHoverText, linkText, textSecondaryOnSurface } from "../../theme/shell-classes";
import { PlannedChanges } from "../going/PlannedChanges";
import { statusText } from "../project/board-model";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { GitHubLink } from "./GitHubLink";

/** The map has its own chunk, fetched only while the Children tab is visible and has children.
 *  The tab's list stays mounted across tab switches, but the map's read does not. */
const IssueMap = lazy(() =>
  import("../issue-map/IssueMap").then((it) => ({ default: it.IssueMap }))
);

/**
 * The issue's children, under the open conversation's planned changes of them and the new issues
 * it plans under this one (`PlannedChanges`) and the map of its tree, one row each. A row's
 * groups, in this order: the child (its key and title, which wrap inside the link), its state (the
 * status pill and how much of its subtree is done, one group that does not split), when it was
 * last active, and its links (at most 10, then "+N"). When a line is too narrow, a group moves to
 * the next line whole. The planned changes stand in a box of their own that is hidden while it is
 * empty, so the map and the list (`#issue-children-panel > ul`) stay the panel's own children.
 */
export function ChildrenTab({
  issue,
  visible,
}: {
  issue: IssueDetails;
  visible: boolean;
}): ReactNode {
  const children = issue.children ?? [];
  return (
    <>
      <div className="mb-3 empty:hidden">
        <PlannedChanges
          surface={{
            children: children.map((child) => child.key),
            issue: issue.key,
            kind: "children",
          }}
        />
      </div>
      {children.length === 0 ? (
        <EmptyState label="Children empty state" message="No child issues" />
      ) : (
        <>
          {visible ? (
            <Suspense fallback={null}>
              <IssueMap issueKey={issue.key} />
            </Suspense>
          ) : null}
          <ul className="space-y-2">
            {children.map((child) => (
              <li className={`rounded-lg p-3 ${card}`} key={child.key}>
                <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
                  <Link
                    className={`min-w-0 font-medium [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
                    to={buildIssuePath({ key: child.key, kind: "issue" })}
                    {...referenceTriggerProps({ key: child.key, kind: "issue" })}
                  >
                    {child.key} · {child.title}
                  </Link>
                  <span
                    className={`flex shrink-0 items-center gap-x-3 text-sm whitespace-nowrap ${textSecondaryOnSurface}`}
                  >
                    <StatusPill>{statusText(child.status)}</StatusPill>
                    <span>
                      {child.subtree_done}/{child.subtree_total} done
                    </span>
                  </span>
                </div>
                <div
                  className={`mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-sm ${textSecondaryOnSurface}`}
                >
                  <Timestamp at={child.active_at} />
                  {(child.external_links ?? []).length === 0 ? null : (
                    <CappedGroup
                      className="flex min-w-0 max-w-full flex-wrap items-center gap-x-3 gap-y-1"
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
              </li>
            ))}
          </ul>
        </>
      )}
    </>
  );
}
