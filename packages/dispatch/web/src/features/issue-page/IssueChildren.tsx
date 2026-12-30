import { type ReactNode, useContext } from "react";
import { Link } from "react-router-dom";

import type { IssueChild } from "../../api/types";
import { HolderLine } from "../../components/list/holder";
import { StatusWord } from "../../components/list/status";
import { pageKindTag } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import { ChildBlockers, ChildBranchOwner } from "../issue/ChildRows";
import { buildIssuePath } from "../refs/page-routes";
import { PAGE_WORDS } from "./NoTooltips";
import { authorText, pageChrome } from "./page-structure";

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
  const showsProgress = useContext(ChildBranchOwner) !== undefined;
  return (
    <span
      className={`ml-1.5 text-xs leading-6 [overflow-wrap:anywhere] ${pageQuietText}`}
      data-child-facts=""
      data-child-status={child.status}
    >
      <StatusWord status={child.status} wording="page" words={PAGE_WORDS} {...pageChrome} />
      <ChildBlockers
        child={child}
        linkClassName={`dispatch-inline-link underline decoration-page-bullet underline-offset-[3px] ${pageInkText}`}
        tabStops={tabStops}
      />
      {showsProgress ? (
        <>
          <span aria-hidden="true"> · </span>
          <span>
            {child.subtree_done}/{child.subtree_total} done
          </span>
        </>
      ) : null}
      {child.claim == null ? null : <HolderLine claim={child.claim} words={PAGE_WORDS} />}
    </span>
  );
}
