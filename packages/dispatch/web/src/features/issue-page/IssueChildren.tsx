import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { IssueChild } from "../../api/types";
import { HolderLine } from "../../components/list/holder";
import { StatusWord } from "../../components/list/status";
import { pageKindTag } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import { ChildBlockers } from "../issue/ChildRows";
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
  return (
    <span
      className={`ml-1.5 text-xs leading-6 [overflow-wrap:anywhere] ${pageQuietText}`}
      data-child-facts=""
      data-child-status={child.status}
    >
      <StatusWord status={child.status} wording="page" words={PAGE_WORDS} {...pageChrome} />
      {" · "}
      <span>
        {child.subtree_done}/{child.subtree_total} done
      </span>
      <ChildBlockers
        child={child}
        linkClass={`dispatch-inline-link underline decoration-page-bullet underline-offset-[3px] ${pageInkText}`}
        tabStops={tabStops}
      />
      {child.claim == null ? null : <HolderLine claim={child.claim} words={PAGE_WORDS} />}
    </span>
  );
}
