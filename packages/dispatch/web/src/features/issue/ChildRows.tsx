import { Button } from "@legion/design/ui";
import { createContext, type ReactNode, useContext, useState } from "react";
import { Link } from "react-router-dom";

import { type ChildIssuePages, useChildIssuePages } from "../../api/issue-child-branch";
import type { IssueChild } from "../../api/types";
import { CappedGroup } from "../../components/CappedGroup";
import { Timestamp } from "../../components/list/age";
import { StatusPill } from "../../components/list/status";
import { QueryError } from "../../components/QueryError";
import { card, linkHoverText, linkText, textSecondaryOnSurface } from "../../theme/shell-classes";
import { statusText } from "../project/board-model";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { openChildBlockers } from "./child-blockers";
import { GitHubLink } from "./GitHubLink";

export const ChildBranchOwner = createContext<string | undefined>(undefined);

export function ChildBlockers({
  child,
  linkClassName = `${linkText} ${linkHoverText}`,
  tabStops = true,
}: {
  child: IssueChild;
  linkClassName?: string;
  tabStops?: boolean;
}): ReactNode {
  const blockers = openChildBlockers(child);
  if (blockers.length === 0) return null;
  return (
    <span
      className="inline-flex flex-wrap items-baseline gap-x-1"
      data-testid="issue-child-blocked-by"
    >
      <span> · Blocked by </span>
      {blockers.map(({ key, status, title }, index) => (
        <span className="inline-flex flex-wrap items-baseline gap-x-1" key={key}>
          {index === 0 ? null : ", "}
          <Link
            className={`min-w-0 [overflow-wrap:anywhere] ${linkClassName}`}
            tabIndex={tabStops ? undefined : -1}
            to={buildIssuePath({ key, kind: "issue" })}
            {...referenceTriggerProps({ key, kind: "issue" })}
          >
            {title === undefined ? key : `${key} · ${title}`}
          </Link>
          {status === undefined ? null : (
            <StatusPill status={status}>{statusText(status)}</StatusPill>
          )}
        </span>
      ))}
    </span>
  );
}

export interface ChildPageRead {
  readonly page: ChildIssuePages;
  readonly parent: string;
}

export function ChildPageStatus({ page, parent }: ChildPageRead): ReactNode {
  if (page.failed) {
    return (
      <QueryError
        message={`Could not read the children of ${parent}.`}
        onRetry={() => void page.retry()}
        retrying={page.fetching}
      />
    );
  }
  if (page.items === undefined) return <p role="status">Reading…</p>;
  if (!page.more) return null;
  return (
    <Button onClick={() => void page.next()} pending={page.fetching} type="button" variant="ghost">
      {`Show more children${page.remaining === null ? "" : ` (${page.remaining} remaining)`}`}
    </Button>
  );
}

function ExpandedChildren({ issueKey, level }: { issueKey: string; level: number }): ReactNode {
  const owner = useContext(ChildBranchOwner) ?? issueKey;
  const page = useChildIssuePages(owner, issueKey);
  return (
    <>
      {page.items === undefined ? null : page.items.length === 0 ? (
        <p>No child issues</p>
      ) : (
        <ChildRows items={page.items} level={level} />
      )}
      <ChildPageStatus page={page} parent={issueKey} />
    </>
  );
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
      <Button
        aria-expanded={open}
        onClick={() => setOpen(!open)}
        tabIndex={tabStops ? undefined : -1}
        type="button"
        variant="ghost"
      >
        {`${open ? "Hide" : "Show"} the children of ${child.key}`}
      </Button>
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
      className={level === 0 ? "min-w-0 space-y-2" : "ml-3 min-w-0 border-l border-page-line pl-2"}
    >
      {items.map((child, index) => (
        <li
          className={level === 0 ? `min-w-0 rounded-lg p-3 ${card}` : "min-w-0 py-2"}
          key={child.key}
        >
          <div
            className={`flex flex-wrap gap-x-3 gap-y-1 ${level === 0 ? "items-center" : "items-baseline"}`}
          >
            <Link
              className={`min-w-0 font-medium [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
              to={buildIssuePath({ key: child.key, kind: "issue" })}
              {...referenceTriggerProps({ key: child.key, kind: "issue" })}
              {...{ elementtiming: level === 0 && index === 0 ? "issue-panel-content" : undefined }}
            >
              {child.key} · {child.title}
            </Link>
            {level === 0 ? (
              <span
                className={`flex shrink-0 items-center gap-x-3 text-sm whitespace-nowrap ${textSecondaryOnSurface}`}
              >
                <StatusPill status={child.status}>{statusText(child.status)}</StatusPill>
                <span>
                  {child.subtree_done}/{child.subtree_total} done
                </span>
              </span>
            ) : (
              <>
                <StatusPill status={child.status}>{statusText(child.status)}</StatusPill>
                <span className={`text-sm ${textSecondaryOnSurface}`}>
                  {child.subtree_done}/{child.subtree_total} done
                </span>
              </>
            )}
            {child.claim == null ? null : (
              <span className={`text-sm ${textSecondaryOnSurface}`}>
                Held by <AgentName actor={child.claim.actor} author kind="static" />
              </span>
            )}
          </div>
          <ChildBlockers child={child} />
          <div
            className={`${level === 0 ? "mt-1 " : ""}flex flex-wrap items-center gap-x-3 gap-y-1 text-sm ${textSecondaryOnSurface}`}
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
