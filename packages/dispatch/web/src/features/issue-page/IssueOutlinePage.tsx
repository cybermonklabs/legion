import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { Navigate, useLocation } from "react-router-dom";

import { type PageRead, usePageRead } from "../../api/page-error";
import { issueQuery } from "../../api/queries";
import { RefreshFailed } from "../../components/RefreshFailed";
import { useShownRowReads } from "../../hooks/row-reads";
import { DOCUMENT_SCROLL_ATTRIBUTE } from "../../hooks/useFootInset";
import { useReadAgainOnceBack } from "../../hooks/useReadAgainOnceBack";
import { type IssueRoute, parseIssuePath } from "../refs/page-routes";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { IssueContentsPane, useContentsPaneWidth } from "./contents-frame";
import { useDrawerPage } from "./drawer-page";
import { IssueLoadError } from "./IssueLoadError";
import { IssuePageFrame } from "./IssuePageFrame";
import { presetPath } from "./issue-address";
import { useIssuePageDrawn } from "./issue-page-drawn";
import { PAGE_INSET } from "./page-inset";
import { STAGE_COLUMN } from "./page-structure";
import { FollowingReaderActsProvider } from "./reader-acts";
import type { SlotProps } from "./slot-props";
import { DetailsSlot } from "./slots/details";
import { FootSlot } from "./slots/foot";
import { HeaderSlot } from "./slots/header";
import { ProvidersSlot } from "./slots/providers";
import { ReferencesSlot } from "./slots/references";
import { StageSlot } from "./slots/stage";
import { ViewRowSlot } from "./slots/view-row";

/** The new issue page's root, drawn at an issue's address for a reader who chose it. Everything
 *  it draws, a refused address included, is inside the element that carries `data-issue-page`,
 *  so a row can tell from the first frame which page drew a state; the document element carries
 *  `data-issue-page-drawn` for as long (`issue-page-drawn.ts`). */
export function IssueOutlinePage(): ReactNode {
  useIssuePageDrawn();
  const { hash, pathname, search } = useLocation();
  const route = parseIssuePath(pathname, search);
  return (
    <FollowingReaderActsProvider>
      <div data-issue-page="">
        {route === undefined ? (
          <NotFoundPage />
        ) : route.kind === "steps" ? (
          <>
            <IssuePageFrame />
            <Navigate
              replace
              state={{ fromSteps: true }}
              to={{ hash, pathname: presetPath(route.key, "plan"), search }}
            />
          </>
        ) : (
          // key={route.key}: a move to another issue starts every slot fresh, as today's page
          // keys `IssueDetail`.
          <IssueOutline key={route.key} route={route} />
        )}
      </div>
    </FollowingReaderActsProvider>
  );
}

/**
 * The page of one issue. A read that Dispatch refuses draws the failed state whether or not an
 * issue is held, and so does any failed read while none is held; then comes the loading frame, and
 * only a loaded issue mounts the slots. A background refetch keeps the issue, so the slots stay
 * mounted through it, and through one that ends with no answer.
 *
 * The words of the failed and missing states are copied from today's `IssueDetail` in
 * `features/issue/IssuePage.tsx`, because R33 of INFRA-1196 changes no file today's page uses
 * but by adding. The copy goes with INFRA-1196's last step, which removes today's page.
 */
function IssueOutline({ route }: { route: IssueRoute }): ReactNode {
  const read = issueQuery(route.key, true);
  const issue = useQuery(read);
  const [body, setBody] = useState<HTMLDivElement | null>(null);
  const contentsWidth = useContentsPaneWidth(body);
  // While the page is mounted, the shell's Details drawer draws its head in the page's words and
  // lands an address on its cards by the page's rule.
  useDrawerPage(issue.data);
  const issueRead = usePageRead(read.queryKey, issue);

  // The title bar holds no markup, so an issue's key and title go in as the characters they
  // are; the reading list's `issue-outline-page-title` (`DISPATCH_READING_SURFACES`) says why.
  useDocumentTitle(
    issue.data === undefined || issueRead.replaced
      ? "Dispatch"
      : `${issue.data.key} · ${issue.data.title} · Dispatch`
  );

  // The shell gives the page's column no padding of its own (`app.tsx`), so what the page draws
  // in place of its slots takes the inset its header would.
  if (issueRead.replaced) {
    return (
      <IssueLoadError
        className={`pt-2 ${PAGE_INSET}`}
        error={issueRead.error}
        issueKey={route.key}
        reads={[issueRead]}
      />
    );
  }
  if (issue.data === undefined) {
    return <IssuePageFrame />;
  }

  // The slots, each given the same props: the header and the view row across the page; then the
  // Contents pane against the rail with no view on (`contents-frame.tsx`), beside the one column
  // that holds the stage and the foot, 12 px under the row and inset 24 px each side (12 px
  // below 768 px), at least the screen's height so the foot stands at the screen's foot however
  // short the stage is; then Details' slot, whose fill the shell draws in its drawer
  // (R14). At 1440 px, beside the rail of 56 px, the page is 1384 px wide:
  // under a view the stage has 1336 px inside its insets, and beside the 360 px pane 976 px.
  // The column carries `data-document-scroll`, so the foot's end room for the floats goes here
  // (`FOOT_LAYERS` in `hooks/useFootInset.ts` says why).
  const props: SlotProps = { issue: issue.data, route };
  return (
    <ProvidersSlot {...props}>
      <OutlineRefreshFailed issueRead={issueRead} />
      <HeaderSlot {...props} />
      <ViewRowSlot {...props} contentsPaned={contentsWidth !== undefined} />
      <div className="flex min-w-0 items-start" ref={setBody}>
        <IssueContentsPane {...props} width={contentsWidth} />
        <div className="min-w-0 flex-1">
          <div
            className={`flex min-h-dvh min-w-0 flex-col pt-3 ${PAGE_INSET}`}
            data-testid="issue-column"
            {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}
          >
            <StageSlot {...props} />
            <FootSlot {...props} />
          </div>
          <div className={PAGE_INSET} {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
            <div className={STAGE_COLUMN}>
              <ReferencesSlot {...props} />
            </div>
          </div>
        </div>
      </div>
      <DetailsSlot {...props} />
    </ProvidersSlot>
  );
}

function OutlineRefreshFailed({ issueRead }: { issueRead: PageRead }): ReactNode {
  useReadAgainOnceBack([issueRead]);
  return (
    <RefreshFailed
      className={`pt-2 ${PAGE_INSET}`}
      reads={[issueRead, ...useShownRowReads()]}
      what="this issue"
    />
  );
}
