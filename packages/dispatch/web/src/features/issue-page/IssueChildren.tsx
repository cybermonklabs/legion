import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { IssueChild } from "../../api/types";
import { pageKindTag } from "../../theme/classes";
import { pageQuietText } from "../../theme/shell-classes";
import { ChildBlockers } from "../issue/ChildRows";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { authorText, pageChrome } from "./page-structure";
import { issueStatusWord } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";

export function ChildIssueTag({
  child,
  tabStops = false,
}: {
  child: IssueChild;
  tabStops?: boolean;
}): ReactNode {
  return (
    <Link
      className={`dispatch-inline-link font-semibold whitespace-nowrap ${pageKindTag.child}`}
      data-child-key=""
      tabIndex={tabStops ? undefined : -1}
      to={buildIssuePath({ key: child.key, kind: "issue" })}
      {...authorText}
    >
      {child.key}
    </Link>
  );
}

export function ChildIssueFacts({
  child,
  tabStops = false,
}: {
  child: IssueChild;
  tabStops?: boolean;
}): ReactNode {
  return (
    <span
      className={`ml-1.5 text-xs leading-6 [overflow-wrap:anywhere] ${pageQuietText}`}
      data-child-facts=""
      data-child-status={child.status}
    >
      <span {...pageChrome}>{issueStatusWord(child.status)}</span>
      <ChildBlockers child={child} tabStops={tabStops} />
      {}
      {child.claim == null ? null : (
        <span>
          <span {...pageChrome}> · </span>
          <span {...pageChrome}>{PROPERTY_LABELS.claim}</span>{" "}
          <span data-child-holder="" {...authorText}>
            <AgentName actor={child.claim.actor} author kind="static" />
          </span>
        </span>
      )}
    </span>
  );
}
