import { Fragment, type ReactNode } from "react";
import { Link } from "react-router-dom";

import type { IssueChild } from "../../api/types";
import { HolderLine } from "../../components/list/holder";
import { StatusWord } from "../../components/list/status";
import { pageKindTag } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import { PAGE_WORDS } from "./NoTooltips";
import { authorText, pageChrome } from "./page-structure";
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
  const blockers = child.needs ?? [];
  return (
    <span
      className={`ml-1.5 text-xs leading-6 [overflow-wrap:anywhere] ${pageQuietText}`}
      data-child-facts=""
      data-child-status={child.status}
    >
      <StatusWord status={child.status} wording="page" words={PAGE_WORDS} {...pageChrome} />
      {blockers.length === 0 ? null : (
        <span data-testid="issue-child-blocked-by">
          <span {...pageChrome}> · </span>
          <span {...pageChrome}>{PROPERTY_LABELS.blocked_by}</span>{" "}
          {blockers.map((key, index) => (
            <Fragment key={key}>
              {index === 0 ? null : ", "}
              <Link
                className={`dispatch-inline-link underline decoration-page-bullet underline-offset-[3px] ${pageInkText}`}
                tabIndex={tabStops ? undefined : -1}
                to={buildIssuePath({ key, kind: "issue" })}
                {...authorText}
              >
                {key}
              </Link>
            </Fragment>
          ))}
        </span>
      )}
      {/* `== null`: a Dispatch older than this contract answers a child nobody holds with
          `claim: null`, and during a rollout two builds answer one load balancer
          (`e2e/two-builds.multiprocess.e2e.ts`). */}
      {child.claim == null ? null : <HolderLine claim={child.claim} words={PAGE_WORDS} />}
    </span>
  );
}
