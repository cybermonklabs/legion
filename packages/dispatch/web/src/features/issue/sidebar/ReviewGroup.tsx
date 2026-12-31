import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useEffect, useRef, useState } from "react";

import type { Artifact, IssueDetails } from "../../../api/types";
import { textMutedOnSurface } from "../../../theme/shell-classes";
import { ApprovalChip } from "../../doc/ApprovalChip";
import { HEADER_SCROLLS_QUERY } from "../../issue-page/identity-block";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { useMediaQuery } from "../../shell/useDialog";
import { ApprovalSteps } from "../ApprovalSteps";
import { gatedStepEntries } from "../gated-steps";
import { EmptyValue, ISSUE_SIDEBAR_SELECTOR, SidebarGroup } from "../IssueSidebar";

/** How long the page above the Review group must be quiet - no read in flight, no box changing
 *  - to be read as landed, and how long the group waits for that at the outside
 *  (`useSettledAboveIt`). The sidebar names its own, as each surface that re-places itself names
 *  the bound its own drawing needs: the Inbox's column has `COLUMN_QUIET_MS` and
 *  `COLUMN_LIMIT_MS` (`inbox/column-limit.ts`), and a deep link's landing correction, which must
 *  outlive the slowest drawing on the page, has its own far longer one
 *  (`doc/refocus-when-settled.ts`).
 *
 *  There are two bounds, because what a late drawing costs the reader differs by where the
 *  group stands (the design's 11.2):
 *
 *  - On the first screen, from 761 px up, the group is in front of the reader as the page
 *    opens, so root R43 holds it to 2.5 s of the navigation whatever the page is still reading.
 *    `FIRST_SCREEN_LIMIT_MS` is that 2.5 s less the frames it takes to draw the controls and
 *    read them, and it is counted from the navigation rather than from the group's own mount,
 *    which is where R43 counts from (Verification v58).
 *  - At 760 px and below the sidebar stands after the body, thousands of pixels below the first
 *    screen on an issue of real length: nothing of the group is in front of the reader until
 *    they scroll to it, so a late drawing costs them nothing, while a drawing the filling body
 *    then carries away is the fault itself. There the group keeps the longer bound, which is
 *    what a Dashboard of real length needs to fill under a loaded machine. At `929e82fb` three
 *    seconds was not enough: at 390 px the column above the group grew from 844 to
 *    11,011 px as that list filled, and Approve, drawn at the first quiet moment of that
 *    filling, was carried from y 2,375 to 12,542. The group says it is
 *    loading until then (`REVIEW_LOADING`), and the request is answerable on the Dashboard's own
 *    list of what waits on the reader meanwhile (`dashboard/WaitingList.tsx`). */
const SETTLED_QUIET_MS = 200;
const FIRST_SCREEN_LIMIT_MS = 2_200;
const AFTER_THE_BODY_LIMIT_MS = 30_000;

/** The group's own `#`, so a reader jumps to it from anywhere on the page - an address that
 *  names it - and finds the group where it stands, as the Code group's `#` does for a pull
 *  request's link (`HeaderPullRequest.tsx`). */
const REVIEW_GROUP_ID = "issue-sidebar-review";

/** What the group says while it waits for the place of its controls (`useSettledAboveIt`,
 *  `useTypeLanded`): the group is loading, rather than an empty box under its heading. */
const REVIEW_LOADING = "Loading…";

/** How long a wait of the group may run from now, where it stands `afterTheBody` or on the
 *  first screen.
 *
 *  On the first screen the bound is root R43's, which counts from the navigation, so what is
 *  left of it is what this wait may take; a group mounted later than the bound - a page the
 *  reader moved to inside the app, long after this document loaded - has none of it left and
 *  draws at once, which is right there: its place on that screen does not hang on what the
 *  page is still filling below it. After the body the bound is the group's own patience with a
 *  body that is still filling, which starts when the group does: a reader who moves to another
 *  issue inside the app meets the same filling body as one who loaded it. */
function boundLeft(afterTheBody: boolean): number {
  return afterTheBody
    ? AFTER_THE_BODY_LIMIT_MS
    : Math.max(0, FIRST_SCREEN_LIMIT_MS - performance.now());
}

/**
 * Whether what stands above the Review group has landed, so a control drawn in it now is drawn
 * in the place it will keep (row 26; the owner, 2026-12-02 04:44Z: "'Approve,' 'Approved V1,'
 * and 'Request changes' just appear on the page wherever they happen to flow after the page
 * reloads").
 *
 * The group lets go at the first window of `SETTLED_QUIET_MS` in which nothing that can move it
 * where it stands has moved, and never later than the bound of that place. What can move it
 * differs by where the sidebar stands (the design's 11.2), and nothing else is waited for:
 *
 * - On the first screen, from 761 px up, the sidebar is a column beside the body or a fold
 *   under the header, so the body's own filling moves nothing of the group: what moves it is
 *   the column of groups it stands in, which the groups above it grow, and the header that
 *   column hangs under. Those two boxes are watched and the page's reads are not: a read that
 *   fills the body beside the group would otherwise hold the controls back to the cap on every
 *   issue of real length (on the preview of `8642fe22`: the group drawn
 *   at 2,257 to 2,651 ms, against 956 to 1,246 ms at `b959aba2`).
 * - At 760 px and below the sidebar stands after the body, so the whole body is above the
 *   group: there the body's box is watched, and the page's reads with it. The group also waits
 *   for either page's Dashboard host (today's visible `#issue-dashboard-panel`, the new page's
 *   `[data-dashboard]`) to mount its lazy content, for the shared Markdown engine to finish
 *   loading, and for the host's Markdown bodies to finish painting (`MarkdownBody`'s
 *   `data-markdown-pending`). A stored tree can still be waiting for that engine without a
 *   pending mark (`renderWithEngine`). Visible live and historical documents above Review
 *   also keep `data-document-pending` until their editors finish their first draw. An empty
 *   mounting article still holds the wait; a hidden, failed or admission-blocked editor does
 *   not.
 */
function useSettledAboveIt(afterTheBody: boolean, box: RefObject<HTMLElement | null>): boolean {
  const reads = useQueryClient();
  const [settled, setSettled] = useState(false);
  useEffect(() => {
    let quiet: number | undefined;
    let bound: number | undefined;
    let markdownReady = !afterTheBody;
    if (afterTheBody) {
      void warmMarkdownRenderer().then(
        () => {
          markdownReady = true;
        },
        () => {
          // The renderer's final fallback is the stored text, which is already drawn.
          markdownReady = true;
        }
      );
    }
    // A place read as landed is the place the group keeps: the controls are drawn there and
    // whatever lands later moves nothing of theirs, so the answer never goes back, and nothing
    // is watched or timed once it is given.
    const done = () => {
      setSettled(true);
      window.clearTimeout(quiet);
      window.clearTimeout(bound);
      watching.disconnect();
    };
    // A quiet box with no fetch can still be waiting for the Dashboard chunk, Markdown paint
    // or a document's first editor draw. Their pending marks, not a quiet interval, say when
    // those drawings have finished.
    const landed = () => {
      const dashboard = afterTheBody
        ? document.querySelector("#issue-dashboard-panel:not([hidden]), [data-dashboard]")
        : null;
      if (
        afterTheBody &&
        (!markdownReady ||
          reads.isFetching() > 0 ||
          dashboard?.childElementCount === 0 ||
          dashboard?.querySelector("[data-markdown-pending]") != null ||
          [...document.querySelectorAll("[data-document-pending]")].some((editor) => {
            if (editor.closest("[hidden]") !== null) return false;
            // Read visibility, not dimensions: an empty mounting article has no height yet.
            if (typeof editor.checkVisibility === "function") {
              return editor.checkVisibility({ checkVisibilityCSS: true, visibilityProperty: true });
            }
            // Older browsers have no checkVisibility; read the same CSS hiding rules there.
            const { visibility } = getComputedStyle(editor);
            if (visibility === "hidden" || visibility === "collapse") return false;
            for (let node: Element | null = editor; node !== null; node = node.parentElement) {
              if (getComputedStyle(node).display === "none") return false;
            }
            return true;
          }))
      ) {
        quiet = window.setTimeout(landed, SETTLED_QUIET_MS);
        return;
      }
      done();
    };
    const restart = () => {
      window.clearTimeout(quiet);
      quiet = window.setTimeout(landed, SETTLED_QUIET_MS);
    };
    // The window starts with the group, and starts again at every change of a box below.
    restart();
    const watching = new ResizeObserver(restart);
    if (afterTheBody) {
      watching.observe(document.body);
    } else {
      const column = box.current?.closest(ISSUE_SIDEBAR_SELECTOR);
      if (column != null) watching.observe(column);
      // The header the column hangs under, where the page draws one above it: the new page's
      // own header stands over the row that holds the body and the sidebar, so its growing
      // carries the group down with it. Today's page draws the sidebar in the margin's column,
      // which no header of the page stands over.
      const header = document.querySelector("[data-issue-header]");
      if (header !== null && box.current !== null && !header.contains(box.current)) {
        watching.observe(header);
      }
    }
    bound = window.setTimeout(done, boundLeft(afterTheBody));
    return () => {
      window.clearTimeout(quiet);
      window.clearTimeout(bound);
      watching.disconnect();
    };
  }, [afterTheBody, box, reads]);
  return settled;
}

/**
 * Whether the faces the Review group's own controls draw in have loaded, so a control drawn in
 * it now is as wide as it will stay (row 26; Verification v40).
 *
 * The page's type is a web font with `font-display: swap` whose metric-compatible fallback is
 * not its equal (`@font-face` for `Dispatch Inter` and `Inter fallback`, `web/src/styles.css`),
 * and the issue page is the first surface to ask for it (`html:has([data-issue-page])`), so the
 * swap lands after the page's own fonts were ready and after the group has drawn: the state
 * chip went from 120 px to 124 px of the same words at 1440 px, and Approve, which stands after
 * it on the line, went 4 px along with it. The faces are asked for by the group's own computed
 * font, so no face name is written down here, and a page whose type is no web font answers at
 * once. A request the browser will not make lets the controls be drawn rather than holding
 * them back.
 */
function useTypeLanded(box: RefObject<HTMLElement | null>, afterTheBody: boolean): boolean {
  const [landed, setLanded] = useState(false);
  useEffect(() => {
    const element = box.current;
    if (element === null) return;
    let watching = true;
    const letGo = () => {
      if (watching) setLanded(true);
    };
    // The page's font set, which a DOM that keeps none - happy-dom, where this group is drawn
    // in the app's unit tests - does not answer for: there, as on a page whose type is no web
    // font, the controls are drawn at once.
    const fonts: FontFaceSet | undefined = document.fonts;
    if (fonts === undefined || typeof fonts.load !== "function") {
      letGo();
      return;
    }
    const style = getComputedStyle(element);
    // The group's own size and family at the weights its chip and its two actions carry: one
    // request for each, which a variable face answers from the one file it is.
    const faces = ["400", "500", "600"].map(
      (weight) => `${weight} ${style.fontSize} ${style.fontFamily}`
    );
    // Never longer than the bound the place the group stands in holds every wait of it to: a
    // request that is never answered leaves the request answerable all the same.
    const letGoAnyway = window.setTimeout(letGo, boundLeft(afterTheBody));
    try {
      // Let go on either end of it: a face that loaded, and a request the set refused.
      void Promise.all(faces.map((face) => fonts.load(face))).then(letGo, letGo);
    } catch {
      letGo();
    }
    return () => {
      watching = false;
      window.clearTimeout(letGoAnyway);
    };
  }, [afterTheBody, box]);
  return landed;
}

/**
 * The sidebar's Review group (the design's Part 2, 11.2): the primary document's approval with
 * Approve and Request changes, or a gated root issue's steps, each naming its document, and
 * "Not requested" where nobody has asked for an approval.
 */
export function ReviewGroup({
  approvalActionsOn,
  documentArtifact,
  issue,
}: {
  /** The documents whose approval request waits on the reader, so each gated step the group
   *  draws for one of them carries its own Approve and Request changes (`ApprovalSteps`). A
   *  page that passes none - today's, which never drew them there - leaves each entry to the
   *  primary document's rule. */
  approvalActionsOn: readonly string[] | undefined;
  /** The issue's primary document, whose approval the group draws. */
  documentArtifact: Artifact | undefined;
  issue: IssueDetails;
}): ReactNode {
  const entries = gatedStepEntries(issue);
  // Which document a step reviews is `gated-steps.ts`'s to say, so the chip asks the drawn
  // entries rather than the gate's words: a gate that names no step for the primary document
  // leaves that document's own state and its two controls to the chip.
  const stepHoldsPrimaryDocument = entries.some(
    (entry) => entry.document?.id === issue.primary_artifact_id
  );
  // Approve and Request changes stand here under the rule of today's page's header
  // (`IssueHeader.tsx` on `main`): every approval that is not a draft keeps them, and a draft
  // keeps them while a request for it is open. A draft with no open request has neither. Root
  // R13 ("Every control the page offers today it keeps ... and nothing becomes read-only") and
  // R31 hold the new page to that rule, so an approval another reviewer answered, and one
  // already approved, still offer what today's page offers for them: the chip itself draws no
  // Approve for an approved document (`doc/ApprovalChip.tsx`), as today's header does not. The
  // document's record and the issue's open asks are the issue's own reads, so the group sends
  // no read of its own for this.
  const approvalRequestOpen = (issue.open_asks ?? []).some(
    (ask) => ask.state === "open" && ask.kind === "approval"
  );
  // Whether the group's three controls may be drawn: each stands in the place and at the width
  // it keeps, so they wait for what stands above them to land and for the page's own type to
  // land wherever they are drawn (row 26). Both waits end at the bound of the place the group
  // stands in: R43's 2.5 s of the navigation on the first screen, and the longer one at 760 px
  // and below, where the sidebar stands after the body.
  const reviewBox = useRef<HTMLDivElement>(null);
  const afterTheBody = useMediaQuery(HEADER_SCROLLS_QUERY);
  const settledAboveIt = useSettledAboveIt(afterTheBody, reviewBox);
  const typeLanded = useTypeLanded(reviewBox, afterTheBody);
  const approval = documentArtifact?.approval;
  const showApprovalActions =
    approval !== undefined && (approval.state !== "draft" || approvalRequestOpen);
  return (
    <SidebarGroup id={REVIEW_GROUP_ID} title="Review">
      <div
        // One control tall whatever it holds: the line that says it is loading, the words that
        // say nobody has asked for an approval, or the chip and its two actions. The line gave
        // way to "Not requested" on an issue with no approval and the sidebar below it moved
        // up 16 px, which took every row in the reader's view with it at 390 px, where the
        // sidebar is the page's one column (`issue-page-m.e2e.ts`'s wheel rows).
        className="flex min-h-7 min-w-0 flex-wrap items-center gap-2 text-sm max-md:min-h-9"
        data-testid="issue-review"
        ref={reviewBox}
      >
        {/* The group holds its place with a line saying it is loading until what stands above
            it has landed, where that can still move it (`useSettledAboveIt`), and until the
            faces it draws in have loaded (`useTypeLanded`): the state chip, Approve and
            Request changes are drawn in the place and at the width they will keep, and never
            in a place they leave (row 26). A reader who jumps to the group before then - by
            `#${REVIEW_GROUP_ID}` - finds that line in its place rather than an empty box, and
            the line stands one control tall, so what the sidebar draws below it does not move
            when the controls take its place. */}
        {!(settledAboveIt && typeLanded) ? (
          <p
            className={`inline-flex h-7 items-center max-md:h-9 ${textMutedOnSurface}`}
            data-approval-loading=""
          >
            {REVIEW_LOADING}
          </p>
        ) : (
          <>
            {/* A root issue of a gated project reads its gate step by step; the chip stays
                beside those steps whenever no step drawn reviews the primary document, so an
                open request on that document can always be answered here. Every other issue
                keeps the chip. */}
            {documentArtifact === undefined || stepHoldsPrimaryDocument ? null : (
              <ApprovalChip
                artifact={documentArtifact}
                layout="contents"
                showActions={showApprovalActions}
                variant="header"
              />
            )}
            {entries.length === 0 ? null : (
              <ApprovalSteps
                actionsOn={approvalActionsOn}
                entries={entries}
                primaryArtifactId={issue.primary_artifact_id}
              />
            )}
            {/* "Not requested" where no approval has been asked for: the chip draws nothing
                for a document with no approval or one still in draft (the design's 11.2,
                Review). */}
            {(approval === undefined || approval.state === "draft") && entries.length === 0 ? (
              <EmptyValue>Not requested</EmptyValue>
            ) : null}
          </>
        )}
      </div>
    </SidebarGroup>
  );
}
