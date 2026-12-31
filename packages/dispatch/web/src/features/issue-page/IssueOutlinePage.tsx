import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useLayoutEffect, useRef, useState } from "react";
import { Navigate, useLocation } from "react-router-dom";

import { issueQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { usePageColumnEnd } from "../../hooks/useColumnEdges";
import { DOCUMENT_SCROLL_ATTRIBUTE } from "../../hooks/useFootInset";
import { textMutedOnCanvas } from "../../theme/classes";
import { pageLineBorder } from "../../theme/shell-classes";
import { placeInView } from "../doc/readers-place";
import { IssueReferencedBy } from "../issue/IssueReferencedBy";
import {
  CODE_GROUP_ID,
  SIDEBAR_GROUPS,
  SidebarFold,
  sidebarRowSelector,
  useIssueSidebar,
  useRowRefusals,
} from "../issue/IssueSidebar";
import { type IssueRoute, parseIssuePath } from "../refs/page-routes";
import { useKeymapScope } from "../shell/keymap";
import { NotFoundPage } from "../shell/NotFoundPage";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { IssueContentsPane, PAGE_INSET, useContentsPaneWidth } from "./contents-frame";
import { OutlineSidebarOpenContext } from "./focused-node";
import { IssueLoadError } from "./IssueLoadError";
import { presetPath } from "./issue-address";
import { useIssuePageDrawn } from "./issue-page-drawn";
import { FollowingReaderActsProvider } from "./reader-acts";
import type { SlotProps } from "./slot-props";
import { SidebarSlot } from "./slots/sidebar";
import { FootSlot } from "./slots/foot";
import { HeaderSlot } from "./slots/header";
import { ProvidersSlot } from "./slots/providers";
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
      <div className="pb-[var(--review-dock-inset,0px)]" data-issue-page="">
        {route === undefined ? (
          <NotFoundPage />
        ) : route.kind === "steps" ? (
          <Navigate
            replace
            state={{ fromSteps: true }}
            to={{ hash, pathname: presetPath(route.key, "plan"), search }}
          />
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
 * The page of one issue. A failed read draws the failed state whether or not an issue is held,
 * then, while no issue is held, the loading line, and only a loaded issue mounts the slots. A
 * background refetch keeps the issue, so the slots stay mounted through it.
 *
 * The words of the failed, missing and loading states are copied from today's `IssueDetail` in
 * `features/issue/IssuePage.tsx`, because R33 of INFRA-1196 changes no file today's page uses
 * but by adding. The copy goes with INFRA-1196's last step, which removes today's page.
 */
function IssueOutline({ route }: { route: IssueRoute }): ReactNode {
  const issue = useQuery(issueQuery(route.key, true));
  const [body, setBody] = useState<HTMLDivElement | null>(null);
  const contentsWidth = useContentsPaneWidth(body);
  const [sidebarBox, setSidebarBox] = useState<HTMLElement | null>(null);
  const { revealSidebar, setSidebarOpen, sidebarAfter, sidebarFolds, sidebarOpen } = useIssueSidebar();
  usePageColumnEnd(sidebarAfter || sidebarFolds ? null : body);
  const [parentEditing, setParentEditing] = useState(false);
  const pendingRow = useRef<string | null>(null);
  const folded = !sidebarOpen;
  const refusals = useRowRefusals();
  const openParent = useCallback(() => {
    pendingRow.current = sidebarRowSelector("Parent");
    revealSidebar();
    setParentEditing(true);
  }, [revealSidebar]);
  const openCode = useCallback(() => {
    pendingRow.current = `#${CODE_GROUP_ID}`;
    revealSidebar();
  }, [revealSidebar]);
  useLayoutEffect(() => {
    if (folded || pendingRow.current === null) return;
    const target = sidebarBox?.querySelector<HTMLElement>(pendingRow.current);
    if (target == null) return;
    pendingRow.current = null;
    placeInView(target, { block: "nearest" });
  }, [folded, parentEditing, sidebarBox]);
  useKeymapScope(issue.isPending ? "issue" : null);

  // The title bar holds no markup, so an issue's key and title go in as the characters they
  // are; the reading list's `issue-outline-page-title` (`DISPATCH_READING_SURFACES`) says why.
  useDocumentTitle(
    issue.data === undefined ? "Dispatch" : `${issue.data.key} · ${issue.data.title} · Dispatch`
  );

  // The shell gives the page's column no padding of its own (`app.tsx`), so what the page draws
  // in place of its slots takes the inset its header would.
  if (issue.isError && issue.data === undefined) {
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
      <HeaderSlot
        {...props}
        onOpenParent={openParent}
        onRevealCode={folded ? openCode : undefined}
        sidebarRefusals={folded ? refusals.rows : undefined}
      />
      {issue.isError ? (
        <QueryError
          message="Could not refresh the issue properties."
          onRetry={() => void issue.refetch()}
          retrying={issue.isFetching}
        />
      ) : null}
      {sidebarFolds ? (
        <div className={PAGE_INSET}>
          <SidebarFold
            groups={[...SIDEBAR_GROUPS, "History"]}
            onOpenChange={setSidebarOpen}
            open={sidebarOpen}
            slot={setSidebarBox}
          />
        </div>
      ) : null}
      <ViewRowSlot {...props} contentsPaned={contentsWidth !== undefined} />
      <div className="flex min-w-0 flex-col items-start xl:flex-row">
        <div className="flex w-full min-w-0 items-start xl:flex-1" ref={setBody}>
          <IssueContentsPane {...props} width={contentsWidth} />
          <div
            className={`flex min-h-dvh min-w-0 flex-1 flex-col pt-2.5 ${PAGE_INSET}`}
            data-testid="issue-column"
            {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}
          >
            <OutlineSidebarOpenContext.Provider value={sidebarOpen}>
              <StageSlot {...props} />
            </OutlineSidebarOpenContext.Provider>
            {sidebarAfter ? null : <IssueReferencedBy issue={issue.data} room="mt-3" />}
            <FootSlot {...props} />
          </div>
        </div>
        {sidebarFolds ? null : (
          <aside
            aria-label="Issue properties"
            className={`w-full min-w-0 border-t pt-4 [overflow-anchor:none] xl:sticky xl:top-[var(--issue-identity-height,0px)] xl:max-h-[calc(100dvh-var(--issue-identity-height,0px))] xl:w-[22rem] xl:shrink-0 xl:overflow-y-auto xl:border-t-0 xl:border-l ${PAGE_INSET} ${pageLineBorder}`}
            data-issue-sidebar-slot=""
            hidden={folded}
            ref={setSidebarBox}
          />
        )}
        {sidebarAfter ? (
          <div className={`w-full ${PAGE_INSET}`} {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}>
            <IssueReferencedBy issue={issue.data} />
          </div>
        ) : null}
      </div>
      <SidebarSlot
        {...props}
        place={{ box: sidebarBox, report: refusals.report }}
        parentEditing={parentEditing}
        onParentEditing={setParentEditing}
        revealSidebar={revealSidebar}
        sidebarOpen={sidebarOpen}
      />
    </ProvidersSlot>
  );
}
