import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import { DOCUMENT_SCROLL_ATTRIBUTE } from "../../hooks/useFootInset";
import { textMutedOnCanvas } from "../../theme/classes";
import { type IssueRoute, parseIssuePath } from "../refs/page-routes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { IssueContentsPane, PAGE_INSET } from "./contents-frame";
import { useDrawerPage } from "./drawer-page";
import { IssueLoadError } from "./IssueLoadError";
import { useIssuePageDrawn } from "./issue-page-drawn";
import { FollowingReaderActsProvider } from "./reader-acts";
import type { SlotProps } from "./slot-props";
import { DetailsSlot } from "./slots/details";
import { FootSlot } from "./slots/foot";
import { HeaderSlot } from "./slots/header";
import { ProvidersSlot } from "./slots/providers";
import { StageSlot } from "./slots/stage";
import { ViewRowSlot } from "./slots/view-row";

export function IssueOutlinePage(): ReactNode {
  useIssuePageDrawn();
  const { pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  return (
    <FollowingReaderActsProvider>
      <div data-issue-page="">
        {route === undefined ? (
          <NotFoundPage />
        ) : (
          // key={route.key}: a move to another issue starts every slot fresh, as today's page
          // keys `IssueDetail`.
          <IssueOutline key={route.key} route={route} />
        )}
      </div>
    </FollowingReaderActsProvider>
  );
}

function IssueOutline({ route }: { route: IssueRoute }): ReactNode {
  const issue = useQuery(issueQuery(route.key));
  useDrawerPage(issue.data);

  useDocumentTitle(
    issue.data === undefined ? "Dispatch" : `${issue.data.key} · ${issue.data.title} · Dispatch`
  );

  if (issue.isError) {
    return (
      <IssueLoadError
        className={`pt-2 ${PAGE_INSET}`}
        error={issue.error}
        issueKey={route.key}
        onRetry={() => void issue.refetch()}
        retrying={issue.isFetching}
      />
    );
  }
  if (issue.data === undefined) {
    return <p className={`pt-2 ${PAGE_INSET} ${textMutedOnCanvas}`}>Loading issue…</p>;
  }

  const props: SlotProps = { issue: issue.data, route };
  return (
    <ProvidersSlot {...props}>
      <HeaderSlot {...props} />
      <ViewRowSlot {...props} />
      <div className="flex min-w-0 items-start">
        <IssueContentsPane {...props} />
        <div
          className={`flex min-h-dvh min-w-0 flex-1 flex-col pt-2.5 ${PAGE_INSET}`}
          data-testid="issue-column"
          {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}
        >
          <StageSlot {...props} />
          <FootSlot {...props} />
        </div>
      </div>
      <DetailsSlot {...props} />
    </ProvidersSlot>
  );
}
