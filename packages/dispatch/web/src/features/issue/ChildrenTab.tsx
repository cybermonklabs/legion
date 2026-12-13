import { CappedGroup } from "@legion/design/components/CappedGroup";
import { EmptyState } from "@legion/design/components/EmptyState";
import { StatusPill } from "@legion/design/components/Pill";
import {
  Row,
  RowBody,
  RowGrid,
  RowMetadata,
  RowState,
  RowWords,
} from "@legion/design/components/Row";
import {
  card,
  linkHoverText,
  linkText,
  textSecondaryOnSurface,
} from "@legion/design/theme/shell-classes";
import { lazy, type ReactNode, Suspense } from "react";
import { Link } from "react-router-dom";
import type { IssueDetails } from "../../api/types";
import { statusText } from "../project/board-model";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { Timestamp } from "../refs/Timestamp";
import { GitHubLink } from "./GitHubLink";

/** The map has its own chunk, fetched only while the Children tab is visible and has children.
 *  The tab's list stays mounted across tab switches, but the map's read does not. */
const IssueMap = lazy(() =>
  import("../issue-map/IssueMap").then((it) => ({ default: it.IssueMap }))
);

/**
 * The issue's children, one row each, under the map of its tree. A row's places: the child (its
 * key and title, which wrap inside the link) in its words, its state (the status pill and how
 * much of its subtree is done) in its status place, when it was last active in its time place,
 * and its links (at most 10, then "+N") under them.
 */
export function ChildrenTab({
  issue,
  visible,
}: {
  issue: IssueDetails;
  visible: boolean;
}): ReactNode {
  if ((issue.children ?? []).length === 0) {
    return <EmptyState label="Children empty state" message="No child issues" />;
  }

  return (
    <>
      {visible ? (
        <Suspense fallback={null}>
          <IssueMap issueKey={issue.key} />
        </Suspense>
      ) : null}
      <ul className="space-y-2">
        {(issue.children ?? []).map((child) => (
          <li className={`rounded-card p-3 ${card}`} key={child.key}>
            <Row>
              <RowGrid>
                <RowWords>
                  <Link
                    className={`min-w-0 font-medium [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
                    to={buildIssuePath({ key: child.key, kind: "issue" })}
                    {...referenceTriggerProps({ key: child.key, kind: "issue" })}
                  >
                    {child.key} · {child.title}
                  </Link>
                </RowWords>
                <RowState
                  className={`gap-x-3 type-body whitespace-nowrap ${textSecondaryOnSurface}`}
                >
                  <StatusPill>{statusText(child.status)}</StatusPill>
                  <span>
                    {child.subtree_done}/{child.subtree_total} done
                  </span>
                </RowState>
                <RowMetadata className={`type-body ${textSecondaryOnSurface}`}>
                  <Timestamp at={child.active_at} ownStop />
                </RowMetadata>
                {(child.external_links ?? []).length === 0 ? null : (
                  <RowBody>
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
                  </RowBody>
                )}
              </RowGrid>
            </Row>
          </li>
        ))}
      </ul>
    </>
  );
}
