import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { Link, useLocation } from "react-router-dom";

import { ApiError } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { QueryError } from "../../components/QueryError";
import { DOCUMENT_SCROLL_ATTRIBUTE } from "../../hooks/useFootInset";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  framePageInset,
  frameRailOffset,
  linkHoverText,
  linkText,
  pageColumn,
  pageLineBorder,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { IssueReferencedBy } from "../issue/IssueReferencedBy";
import { SIDEBAR_GROUPS, SidebarFold, useRowRefusals } from "../issue/IssueSidebar";
import { type IssueRoute, parseIssuePath } from "../refs/page-routes";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { NotFoundPage } from "../shell/NotFoundPage";
import { SIDEBAR_BESIDE_BODY_QUERY, useMediaQuery } from "../shell/useDialog";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { IssueContentsPane } from "./contents-frame";
import { useDrawerPage } from "./drawer-page";
import { COLUMNS_ROW_ATTRIBUTE, HEADER_SCROLLS_QUERY } from "./identity-block";
import { BodyFrame, BodyFrameSizeProvider } from "./page-frame";
import { CONTROL_LABELS } from "./page-words";
import { FollowingReaderActsProvider, useMarkSidebarFoldClosed } from "./reader-acts";
import type { SlotProps } from "./slot-props";
import { FootSlot, OutlineEndSlot } from "./slots/foot";
import { HeaderSlot } from "./slots/header";
import { ProvidersSlot } from "./slots/providers";
import { SidebarSlot } from "./slots/sidebar";
import { StageSlot } from "./slots/stage";
import { ViewRowSlot } from "./slots/view-row";

/** The groups the folded sidebar's one line names, the design's seven (Part 2, 11.2): today's
 *  six and the new page's History. The row the reader is on and their pins stand in the
 *  sidebar too, under About, and the line leaves them out: they are the facts of a row, not a
 *  property of the issue. */
const SIDEBAR_FOLD_GROUPS = [...SIDEBAR_GROUPS, "History"] as const;

/** The sidebar's width beside the body, the `xl:w-[22rem]` of its column below, in rem: the body
 *  frame's width before it is laid out is the page frame's less this (`BodyFrameSizeProvider`). */
const SIDEBAR_REM = 22;

/** The new issue page's root, drawn at an issue's address for a reader who chose it. Everything
 *  it draws, a refused address included, is inside the element that carries `data-issue-page`,
 *  so a row can tell from the first frame which page drew a state. */
export function IssueOutlinePage(): ReactNode {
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
  const issue = useQuery(issueQuery(route.key));
  // While the page is mounted, the shell's margin draws its head in the page's words and lands
  // an address on its cards by the page's rule.
  useDrawerPage(issue.data);
  // Where the sidebar's groups are drawn, and whether the reader has opened them where the page
  // folds them to one line (the design's 11.2): from 761 to 1279 px. Shift+M opens and closes
  // them there, the key that opened Details (the design's 11.5); from 1280 px up and at 760 px
  // and below they are always drawn, and the key does nothing.
  const [sidebarBox, setSidebarBox] = useState<HTMLElement | null>(null);
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const markSidebarFoldClosed = useMarkSidebarFoldClosed();
  const changeSidebarOpen = (open: boolean) => {
    if (sidebarOpen && !open) markSidebarFoldClosed();
    setSidebarOpen(open);
  };
  const besideTheBody = useMediaQuery(SIDEBAR_BESIDE_BODY_QUERY);
  const afterTheBody = useMediaQuery(HEADER_SCROLLS_QUERY);
  const folded = !besideTheBody && !afterTheBody;
  // What the sidebar's rows hold refused: the header says them under its state line while the
  // groups are folded to their one line and shut, out of sight (the design's 11.6), as today's
  // page does.
  const sidebarRefusals = useRowRefusals();
  const sidebarFolded = folded && !sidebarOpen;
  useKeymap("issue", [
    {
      // The groups open and close where they stand, above the body: no focus moves with them,
      // and the page keeps the reader's place in the body through the change, as it does for
      // the margin's own toggle (`app.tsx`'s `toggle-margin`).
      effect: "moves nothing",
      id: "sidebar",
      keys: "Shift+M",
      label: CONTROL_LABELS.issue_properties,
      run: () => changeSidebarOpen(!sidebarOpen),
      when: () => folded,
    },
  ]);
  // The view row pushes the `issue` scope (`useIssueKeymap`) only once the issue is held, so the
  // page pushes it while its read is out: a Shift+M pressed over "Loading issue…" opens the fold
  // the issue then draws. It pushes nothing once the issue is held: a page that mounts holding
  // its issue runs its layout effects after its slots', so a scope it pushed would stand above,
  // and outrank, the ones they push.
  useKeymapScope(issue.isPending ? "issue" : null);

  // The title bar holds no markup, so an issue's key and title go in as the characters they
  // are; the reading list's `issue-outline-page-title` (`DISPATCH_READING_SURFACES`) says why.
  useDocumentTitle(
    issue.data === undefined ? "Dispatch" : `${issue.data.key} · ${issue.data.title} · Dispatch`
  );

  // The shell gives the page's column no padding of its own (`app.tsx`), and the page frame pads
  // nothing for the rail (`PageFrame`), so what the page draws in place of its slots takes the
  // rail's room and the inset its header would.
  // jscpd:ignore-start: a copy of today's failed states in `issue/IssuePage.tsx`, kept because today's page changes by additions alone while the new page stands beside it; it goes when that page is removed.
  if (issue.isError) {
    const notFound = issue.error instanceof ApiError && issue.error.status === 404;
    return (
      <section className={`pt-2 ${frameRailOffset} ${framePageInset}`}>
        <h1 className={`text-xl font-semibold ${textPrimaryOnCanvas}`}>
          {notFound ? "Issue not found" : "Couldn't load this issue"}
        </h1>
        {notFound ? (
          <p className={`mt-2 text-sm ${textSecondaryOnCanvas}`}>
            {route.key} doesn&apos;t exist, or you don&apos;t have access to it.
          </p>
        ) : (
          <div className="mt-2">
            <QueryError message="Couldn't load this issue." onRetry={() => void issue.refetch()} />
          </div>
        )}
        <Link
          className={`mt-4 inline-block text-sm font-medium underline ${linkText} ${linkHoverText}`}
          to="/"
        >
          Back to inbox
        </Link>
      </section>
    );
  }
  // jscpd:ignore-end
  if (issue.data === undefined) {
    return (
      <p className={`pt-2 ${frameRailOffset} ${framePageInset} ${textMutedOnCanvas}`}>
        Loading issue…
      </p>
    );
  }

  // The header and view row span the page frame P, each box of theirs clear of the rail by its
  // own margin (`frameRailOffset`). Under them the body row spans P and holds the body frame B
  // (`BodyFrame`) and, beside it from 1280 px, the sidebar's column; B's width is what that column
  // leaves, and B's own row deducts the rail once and holds Contents and the column. The stage,
  // the outline's end and the foot fill the column beside Contents, if that pane is open. The
  // column is at least as tall as the screen so the foot stays at the bottom even when the stage
  // is short. The sidebar holds every property (`slots/sidebar.tsx`).
  // The column carries `data-document-scroll`, so the foot's end room for the floats over the
  // outline goes here, above the box (`FOOT_LAYERS` in `hooks/useFootInset.ts` says why). At 760
  // px and below the sidebar and the page's own foot stand after the body frame, in the body row
  // (`data-issue-body-row`), so that row carries the attribute too: the hook's walk up from the
  // outline stops at the column, and its walk up from the sidebar or the page's foot stops at the
  // body row, which takes its room as padding at the document's end. The body row never carries
  // it where the Contents pane stands: the pane is stuck in the body frame's own row, and room at
  // the end of a row that holds it would carry it off its place at the end of the scroll.
  //
  // Where the sidebar stands (the design's Part 2, 11.2): beside the body from 1280 px up, in a
  // column of its own; from 761 to 1279 px under the header, folded to one line of its group
  // names that Shift+M and a press open (`SidebarFold`); and at 760 px and below after the
  // body, so a card on Dashboard is the first thing under the header. The groups are drawn once,
  // into whichever box this is (`SidebarSlot`).
  //
  // Beside the body the sidebar's column stands under the band that stays at the top of the
  // screen and ends at the window's foot, as the Contents pane does (`contents-frame.tsx`): it is
  // never taller than the window less that band and less how far below the band the row it
  // stands in starts (`identity-block.ts`'s `COLUMNS_DROP_PROPERTY`), which is the properties
  // line and the view row until the page scrolls them away under the band, so no part of it
  // stands below the window. A sidebar taller than that scrolls inside its own column, so a wheel
  // over it reads its lower groups and leaves the body where the reader had it, and it stays in
  // view beside a body scrolled deep. A shorter one keeps its own height. Folded, and after the
  // body, it stays in the page's flow.
  const props: SlotProps = { issue: issue.data, route };
  return (
    <ProvidersSlot {...props}>
      <HeaderSlot {...props} sidebarFolded={sidebarFolded} sidebarRefusals={sidebarRefusals.rows} />
      {/* Above the view row, which decides for the body whether the Contents pane or the
          Outline control stands: the sources of P and B (`BodyFrameSizeContext`). */}
      <BodyFrameSizeProvider sidebarRem={besideTheBody ? SIDEBAR_REM : 0}>
        <ViewRowSlot {...props} />
        {folded ? (
          <div className={`${frameRailOffset} ${framePageInset}`} data-sidebar-fold-band="">
            <SidebarFold
              groups={SIDEBAR_FOLD_GROUPS}
              onOpenChange={changeSidebarOpen}
              open={sidebarOpen}
              slot={setSidebarBox}
            />
          </div>
        ) : null}
        {/* The body row turns where the sidebar's column stands beside the body, at 1280 px
            (`xl:`), where it is no longer folded. The body frame's own row turns where the
            Contents pane stands beside the column (`BodyFrame`). The body row carries
            `COLUMNS_ROW_ATTRIBUTE`, by which the band's hook reads how far below the band it
            starts, the drop both stuck columns take off their height: the body frame's own row,
            which holds the Contents pane, starts where the body row does. */}
        <div
          className="flex min-w-0 flex-col items-stretch xl:flex-row xl:items-start"
          data-issue-body-row=""
          {...{ [COLUMNS_ROW_ATTRIBUTE]: "" }}
          {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: afterTheBody ? "" : undefined }}
        >
          <BodyFrame>
            <IssueContentsPane {...props} />
            {/* The column carries no `data-issue-body`: that is the body's own mark, which tells it
                from a view drawn in its place (`slots/body.tsx`, `StageSlot`), and on the column it
                stood over a view's rows too. The column is `issue-column`. */}
            <div
              className={`flex min-h-dvh flex-1 flex-col pt-2.5 ${pageColumn} ${framePageInset}`}
              data-page-column=""
              data-testid="issue-column"
              {...{ [DOCUMENT_SCROLL_ATTRIBUTE]: "" }}
            >
              <StageSlot {...props} />
              <OutlineEndSlot {...props} />
              {/* What references the issue, at the foot of the page (the design's 11.3), under the
                  body and over the box the reader writes in, which sticks to the screen's foot. The
                  outline's last row already carries 12 px under it (`IssueTree.tsx`'s `mb-3`), so
                  12 px here is the 24 px a reader sees above it, a step of the spacing scale; its
                  own 24 px made 36 px, which is no step of it (step 9's review, fix 22).
                  At 760 px and below the sidebar stands after the body (the design's 11.2), so the
                  page's foot is under it and this stands there instead: in the body's column it
                  came between the body and the sidebar, which is no foot of anything (the triage's
                  item 42). */}
              {issue.data === undefined || afterTheBody ? null : (
                <IssueReferencedBy issue={issue.data} room="mt-3" />
              )}
              <FootSlot {...props} />
            </div>
          </BodyFrame>
          {folded ? null : (
            <aside
              aria-label={CONTROL_LABELS.issue_properties}
              className={`order-last min-w-0 border-t pt-4 ${framePageInset} ${pageLineBorder} xl:sticky xl:top-[var(--issue-identity-height,0px)] xl:max-h-[calc(100dvh-var(--issue-identity-height,0px)-var(--issue-columns-drop,0px))] xl:w-[22rem] xl:shrink-0 xl:overflow-y-auto xl:border-t-0 xl:border-l xl:pt-2.5`}
              data-issue-sidebar-slot=""
              ref={setSidebarBox}
            />
          )}
          {/* The page's own foot below 761 px: under the sidebar, 24 px under it, the room the
              body's column gives it above 760 px (row 46). */}
          {issue.data === undefined || !afterTheBody ? null : (
            <div className={`order-last ${frameRailOffset} ${framePageInset}`}>
              <IssueReferencedBy issue={issue.data} room="mt-6" />
            </div>
          )}
        </div>
      </BodyFrameSizeProvider>
      <SidebarSlot {...props} place={{ box: sidebarBox, report: sidebarRefusals.report }} />
    </ProvidersSlot>
  );
}
