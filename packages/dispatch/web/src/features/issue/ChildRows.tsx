import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { Link } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import type { IssueChild } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { StatusPill } from "../../components/Pill";
import { QueryError } from "../../components/QueryError";
import { linkHoverText, linkText, textSecondaryOnSurface } from "../../theme/shell-classes";
import { statusText } from "../project/board-model";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { Timestamp } from "../refs/Timestamp";
import { openChildBlockers } from "./child-blockers";
import { GitHubLink } from "./GitHubLink";

export function ChildBlockers({
  child,
  tabStops = true,
}: {
  child: IssueChild;
  tabStops?: boolean;
}): ReactNode {
  const blockers = openChildBlockers(child);
  if (blockers.length === 0) return null;
  return (
    <span
      className="inline-flex flex-wrap items-baseline gap-x-1.5"
      data-testid="issue-child-blocked-by"
    >
      <span> · Blocked by </span>
      {blockers.map(({ key, status, title }, index) => (
        <span className="inline-flex flex-wrap items-baseline gap-x-1" key={key}>
          {index === 0 ? null : ", "}
          <Link
            className={`min-w-0 [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
            tabIndex={tabStops ? undefined : -1}
            to={buildIssuePath({ key, kind: "issue" })}
            {...referenceTriggerProps({ key, kind: "issue" })}
          >
            {title === undefined ? key : `${key} · ${title}`}
          </Link>
          {status === undefined ? null : <StatusPill>{statusText(status)}</StatusPill>}
        </span>
      ))}
    </span>
  );
}

function ExpandedChildren({ issueKey, level }: { issueKey: string; level: number }): ReactNode {
  const issue = useQuery(issueQuery(issueKey));
  if (issue.isError && issue.data === undefined) {
    return (
      <QueryError
        message={`Could not read the children of ${issueKey}.`}
        onRetry={() => void issue.refetch()}
        retrying={issue.isFetching}
      />
    );
  }
  if (issue.data === undefined) return <p role="status">Reading…</p>;
  const children = issue.data.children ?? [];
  if (children.length === 0) return <p>No child issues</p>;
  return <ChildRows items={children} level={level} />;
}

export function ChildExpansion({
  child,
  level,
  tabStops = true,
}: {
  child: IssueChild;
  level: number;
  tabStops?: boolean;
}): ReactNode {
  const [open, setOpen] = useState(false);
  if (child.subtree_total <= 1) return null;
  return (
    <div className="min-w-0">
      <button
        aria-expanded={open}
        className={`text-sm underline ${linkText} ${linkHoverText}`}
        onClick={() => setOpen(!open)}
        tabIndex={tabStops ? undefined : -1}
        type="button"
      >
        {open ? "Hide" : "Show"} the children of {child.key}
      </button>
      {open ? <ExpandedChildren issueKey={child.key} level={level} /> : null}
    </div>
  );
}

export function ChildRows({
  items,
  level,
}: {
  items: readonly IssueChild[];
  level: number;
}): ReactNode {
  return (
    <ul
      aria-label="Child issues"
      className={
        level === 0
          ? "min-w-0 divide-y divide-page-line"
          : "ml-3 min-w-0 border-l border-page-line pl-2"
      }
    >
      {items.map((child, index) => (
        <li className="min-w-0 py-2" key={child.key}>
          <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
            <Link
              className={`min-w-0 font-medium [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
              to={buildIssuePath({ key: child.key, kind: "issue" })}
              {...referenceTriggerProps({ key: child.key, kind: "issue" })}
              {...{ elementtiming: level === 0 && index === 0 ? "issue-panel-content" : undefined }}
            >
              {child.key} · {child.title}
            </Link>
            <StatusPill>{statusText(child.status)}</StatusPill>
            <span className={`text-sm ${textSecondaryOnSurface}`}>
              {child.subtree_done}/{child.subtree_total} done
            </span>
          </div>
          <ChildBlockers child={child} />
          <div
            className={`flex flex-wrap items-center gap-x-3 gap-y-1 text-sm ${textSecondaryOnSurface}`}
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
          <ChildExpansion child={child} level={level + 1} />
        </li>
      ))}
    </ul>
  );
}
