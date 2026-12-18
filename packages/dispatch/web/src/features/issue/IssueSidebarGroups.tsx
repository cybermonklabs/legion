import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Link, useLocation } from "react-router-dom";

import { apiErrorMessage } from "../../api/client";
import { issueCollaboratorsQuery } from "../../api/queries";
import type { Artifact, ExternalLink, IssueDetails } from "../../api/types";
import { CappedGroup, LAYOUT_GROUP_MAX } from "../../components/CappedGroup";
import { dsGhostControlStart } from "../../components/design-controls";
import { ARM_ON_PRESS, useFocusPlace } from "../../components/focus-place";
import { heldPress } from "../../components/held-press";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { dsGhostHoverOnHead, pageFailedText, pageSegmentBg } from "../../theme/classes";
import {
  dangerText,
  focusVisibleRing,
  linkHoverText,
  linkText,
  pageSegmentDoneBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { DOCUMENT_DRAWN_ATTRIBUTE } from "../doc/editor-attributes";
import {
  DetailsErrorLine,
  type RetryHandOff,
  useRetryHandOff,
  useSaidFailure,
} from "../issue-page/details-error";
import { IssueCollaboratorList } from "../issue-page/IssueCollaboratorList";
import { HEADER_SCROLLS_QUERY } from "../issue-page/identity-block";
import { useSidebarFoldClose } from "../issue-page/reader-acts";
import { useFollowing } from "../issue-page/slots/following";
import { firstUsableControlIn, firstUsableIn } from "../issue-page/usable-control";
import type { IssueHeaderWrites } from "../issue-page/useIssueHeaderWrites";
import { IssuePriorityLine } from "../priorities/IssuePriorityLine";
import { AgentName, useAgentText } from "../refs/AgentName";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-target";
import { Timestamp } from "../refs/Timestamp";
import { focusOnDocument } from "../shell/roving";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { ApprovalSteps } from "./ApprovalSteps";
import { AssigneeControl } from "./AssigneeControl";
import { BlockedByControl, IssueKeyList } from "./BlockedByControl";
import { ClaimChip } from "./ClaimChip";
import { DueDateControl, type DueDateControlFailure } from "./DueDateControl";
import { GitHubLink, isPullRequestLink } from "./GitHubLink";
import { gatedStepEntries } from "./gated-steps";
import { IssueComponentsLine } from "./IssueComponentsLine";
import { IssueParentDetails, IssueRouteDetails } from "./IssueHeaderForms";
import { IssueLabels } from "./IssueLabels";
import {
  CODE_GROUP_ID,
  EmptyValue,
  ISSUE_SIDEBAR_ATTRIBUTE,
  ISSUE_SIDEBAR_SELECTOR,
  SidebarGroup,
  SidebarRow,
  sidebarRowSelector,
} from "./IssueSidebar";
import { RepoControl, type RepoControlFailure } from "./RepoControl";
import { SHARED_PROGRESS_NOUNS, SHARED_PROPERTY_LABELS } from "./shared-page-words";
import type { SidebarBlockedBy } from "./useIssueBlockedBy";
import type { IssueDrafts } from "./useIssueDrafts";

/** The id of the Parent row's line that says why Dispatch refused a parent, which today's header
 *  carries on the line it says that refusal in (`IssueHeader.tsx`). */
export const PARENT_ERROR_ID = "issue-parent-error";

/**
 * The People group's Collaborators (the design's Part 2, 11.2): one control that reads who
 * worked the issue only when it is pressed, through today's Collaborators route, so the page
 * reads nothing more on load; while that read is out it says so beside the control; then the
 * control is the count, and a press of it opens the list in the row ("Collaborators: a count,
 * and the list one press away"; 11.3 lists the collaborators under "their count"); and, where
 * the read failed, what failed with its Retry.
 *
 * It is one control through all of those states, never a control replaced by another: the focus
 * a key or an address put on it stays there as the read lands and the list opens (`t o` and
 * `/collaborators`, `details-more.tsx`), where a second element in its place would drop that
 * focus to the page's body.
 *
 * Where this row owns the issue's `/collaborators` address (`openAtAddress`), that address
 * reads the count and owes the list an opening, which the row applies in the commit the count
 * lands in. A reader or host close of this following's sidebar fold withdraws an opening still
 * owed, whether it comes before the row mounts or while the read is out: the answer then leaves
 * the list shut inside the closed fold, reopening the fold does not revive it, and one press of
 * the control opens it. A press while the opening is owed withdraws it too, as a press of the
 * list the address opened closes it. A close once the list has opened, or once the reader shut
 * it, changes nothing, and a fresh following owes a fresh opening. An expired focus grant alone
 * withdraws nothing, so the list still expands inside a closed fold. The legacy page owns its
 * list in a tab instead, so its sidebar opens a list only when the reader presses the control.
 *
 * It lives here, and not in `IssueSidebar.tsx` beside the group and the row, because it draws
 * `IssueCollaboratorList` of the new page's own modules: a browser row that reads the sidebar's
 * group names imports `IssueSidebar.tsx`, and that module must pull in no page module of its
 * own.
 */
export function CollaboratorsValue({
  issueKey,
  openAtAddress,
}: {
  issueKey: string;
  openAtAddress: boolean;
}): ReactNode {
  const [asked, setAsked] = useState(false);
  const [open, setOpen] = useState(false);
  // The address's opening while it waits for the count, which the answer applies.
  const [owed, setOwed] = useState(false);
  const listId = useId();
  const countControl = useRef<HTMLButtonElement>(null);
  const { pathname } = useLocation();
  const following = useFollowing();
  const foldClose = useSidebarFoldClose();
  const addressedFollowing =
    openAtAddress && pathname === buildIssuePath({ key: issueKey, kind: "collaborators" })
      ? following
      : undefined;
  useEffect(() => {
    if (addressedFollowing === undefined || foldClose()?.aborted === true) return;
    setAsked(true);
    setOwed(true);
  }, [addressedFollowing, foldClose]);
  // A fold close withdraws the owed opening as it happens, so the answer cannot expand the list
  // inside the closed fold, even after the reader has moved on to another address. The watch's
  // own layout effect has set this following's signal before this one reads it.
  // biome-ignore lint/correctness/useExhaustiveDependencies: `following` is the trigger, not a read: each following has a signal of its own, which `foldClose` reads as it stands
  useLayoutEffect(() => {
    const close = foldClose();
    if (close === undefined) return;
    if (close.aborted) {
      setOwed(false);
      return;
    }
    const watching = new AbortController();
    close.addEventListener("abort", () => setOwed(false), {
      once: true,
      signal: watching.signal,
    });
    return () => watching.abort();
  }, [following, foldClose]);
  const query = useQuery({ ...issueCollaboratorsQuery(issueKey), enabled: asked });
  const counted = asked && query.isSuccess;
  // The owed opening applies in the commit the count lands in, so no frame paints the list shut.
  useLayoutEffect(() => {
    if (!owed || !counted) return;
    setOwed(false);
    setOpen(true);
  }, [counted, owed]);
  const people = counted ? (query.data.people ?? []) : [];
  const count = counted ? people.length + (query.data.agents ?? []).length : undefined;
  return (
    <>
      {/* Counted, the control's words are the number, and its name says what the number counts,
          so a voice reader who says what it reads presses it (WCAG 2.5.3). The one control
          stands through every state - not asked, reading, failed, counted - so a key's focus
          stays on it, and it says it is busy while the read is out rather than going and
          dropping that focus to the page. */}
      <button
        aria-busy={asked && query.isPending}
        aria-controls={listId}
        aria-expanded={counted ? open : false}
        aria-label={
          count === undefined ? undefined : `${SHARED_PROPERTY_LABELS.collaborators} ${count}`
        }
        className={`ds-control -ml-2 inline-flex h-7 items-center rounded-md px-2 text-sm outline-none focus-visible:ring-2 max-md:h-9 ${counted ? `${linkText} ${linkHoverText}` : `${textSecondaryOnSurface} ${dsGhostHoverOnHead}`} ${focusVisibleRing}`}
        data-sidebar-collaborators=""
        onClick={() => {
          // A press while the address's opening is owed withdraws it, as a press of the list the
          // address opened closes it.
          if (owed) {
            setOwed(false);
            setOpen(false);
            return;
          }
          if (!asked) {
            setAsked(true);
            setOpen(true);
            return;
          }
          setOpen((shown) => !shown);
        }}
        ref={countControl}
        type="button"
      >
        {count ?? "Count them"}
      </button>
      {asked && query.isPending ? <EmptyValue>Loading…</EmptyValue> : null}
      {asked && query.isError ? (
        <>
          <span className={dangerText}>Could not load the collaborators.</span>
          <button
            className={`ds-control inline-flex h-7 items-center rounded-md px-2 text-sm outline-none focus-visible:ring-2 max-md:h-9 ${textSecondaryOnSurface} ${dsGhostHoverOnHead} ${focusVisibleRing}`}
            onClick={() => void query.refetch()}
            type="button"
          >
            Retry
          </button>
        </>
      ) : null}
      {people.map((person) => (
        <span className={textSecondaryOnSurface} key={person.login}>
          {person.login}
        </span>
      ))}
      {counted && open ? (
        <div className="basis-full" id={listId}>
          <IssueCollaboratorList issueKey={issueKey} owner={countControl} />
        </div>
      ) : null}
    </>
  );
}

/** The claim on the issue, as the sidebar acts on it: whether its release is out, and the
 *  release itself, which each page makes as its own write. */
export interface SidebarClaim {
  readonly releasing: boolean;
  readonly release: () => void;
}

/** The issue's labels, saved as one set when the popover closes, as each page writes them. */
export interface SidebarLabels {
  readonly save: (labels: string[]) => Promise<unknown>;
  readonly saving: boolean;
}

/** What the sidebar reads of the page's one write of the issue's fields (`useIssueHeaderWrites`)
 *  to say a refusal of the parent or of the route at that field's row. */
export type IssueFieldSave = Pick<
  IssueHeaderWrites,
  "parentError" | "parentSaveFailed" | "updateIssue"
>;

/** A write that was never made, which a sidebar given no `fieldSave` reads: one shape, kept
 *  outside the component, so the hook that says a refusal sees no change from render to
 *  render. */
const NO_FIELD_SAVE = {
  error: null,
  isError: false,
  isPending: false,
  method: undefined,
  submittedAt: 0,
  variables: undefined,
} as const;

/** What the line of a write the reader stopped says on a closed issue, whose row draws no Retry
 *  and no control that would save `field` again, since Dispatch refuses that field of a closed
 *  issue (`ISSUE_CLOSED`); `undefined` where the issue is open or the write was not stopped, so
 *  the line says its own words instead. `what` is what Dispatch has not confirmed. */
function closedStoppedNote(
  write: { readonly isClosed: boolean; readonly stopped: boolean },
  what: string,
  field: string
): string | undefined {
  return write.isClosed && write.stopped
    ? stoppedWriteNote(what, "saved", {
        anew: `The issue is closed, so the ${field} cannot be saved again.`,
      })
    : undefined;
}

/** The issue's documents and files: the count, as the control that opens them, and the list it
 *  opens (the design's 11.2, Code; step 9's review, fix 29). The control's words are the count,
 *  the bare number in the quiet colour after the row's label, with no brackets (the design's
 *  22.4 fault 19; the triage's item 57: "(697)"), and its name is the row's label with that
 *  count after it, so a voice reader says what it reads and a screen reader hears which count
 *  it is (WCAG 2.5.3). Every document is one press from it, with no cap and no "+N": the list
 *  the press opens draws them all. */
function FilesAndDocuments({
  documents,
  issueKey,
}: {
  documents: readonly Artifact[];
  issueKey: string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  return (
    <span className="flex min-w-0 flex-col items-start gap-1">
      <button
        aria-controls={panelId}
        aria-expanded={open}
        aria-label={`${SHARED_PROPERTY_LABELS.files} ${documents.length}`}
        // At least 32 px wide, about as wide as "(1)" was: a count of one digit drew a box of
        // 24 px, which starts 8 px left of the value's edge (`dsGhostControlStart`), and its
        // 44 px press square then reached past the window's edge at 390 px, where a press lands
        // on nothing (the press-square audit of `e2e/header-ask-card.e2e.ts`).
        className={`${dsGhostControlStart} min-w-8 ${textMutedOnSurface}`}
        data-sidebar-files-count=""
        onClick={() => setOpen((shown) => !shown)}
        type="button"
      >
        {documents.length}
      </button>
      {open ? (
        <span className="flex min-w-0 flex-col items-start gap-1" id={panelId}>
          {documents.map((document) => (
            <Link
              className={`min-w-0 [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
              key={document.id}
              to={buildIssuePath({ key: issueKey, kind: "artifact", slug: document.slug })}
            >
              {document.name}
            </Link>
          ))}
        </span>
      ) : null}
    </span>
  );
}

/** What is done of a count, as both rows of "Where it sits" draw it (the design's 11.2, and
 *  Part 5's 21.2 rules 4 and 6; step 9's review, fix 12): the bar, then "N of M done". The two
 *  rows drew one form each - Children "N/M children" with a bar, and All under it the words
 *  with no bar - where the design gives them one. The bar's fill is the page's passed green,
 *  never the blue of the application's own bar (fix 32), and its track the page's hair. */
function ProgressValue({
  done,
  marks,
  total,
}: {
  done: number;
  /** What the rows that read this value find it by: a `data-` mark of the row's own. */
  marks: Record<string, string>;
  total: number;
}): ReactNode {
  return (
    <span
      className={`inline-flex min-w-0 items-center gap-2 text-xs ${textSecondaryOnSurface}`}
      {...marks}
    >
      <span
        aria-hidden="true"
        className={`h-1.5 w-16 shrink-0 overflow-hidden rounded-full ${pageSegmentBg}`}
      >
        <span
          className={`block h-full rounded-full ${pageSegmentDoneBg}`}
          style={{ width: `${total === 0 ? 0 : (100 * done) / total}%` }}
        />
      </span>
      <span className="whitespace-nowrap">{`${done} of ${total} done`}</span>
    </span>
  );
}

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

/** The places of the sidebar that answer a loss of their own focus, which the sidebar's own
 *  hand-off leaves alone (`noteSidebarFocus`): the Parent, Messages go to and Blocked by rows,
 *  whose editor hands the focus back to the row's control as the reader closes it and leaves it
 *  on the page's body where a closed issue draws no control (`IssueHeaderForms`'s
 *  `useSavedEditorHandOff`, `leftEditor` below); the Repository and Due date rows, whose Retry
 *  hands its focus to the row's own control once the write lands (`useRetryHandOff`); and the
 *  Review group, where the chip takes the focus of the approval it answers
 *  (`doc/ApprovalChip.tsx`). */
const ANSWERS_ITS_OWN_LOSS = [
  sidebarRowSelector(SHARED_PROPERTY_LABELS.parent),
  sidebarRowSelector(SHARED_PROPERTY_LABELS.route),
  sidebarRowSelector(SHARED_PROPERTY_LABELS.blocked_by),
  sidebarRowSelector(SHARED_PROPERTY_LABELS.repository),
  sidebarRowSelector(SHARED_PROPERTY_LABELS.due_date),
  '[data-testid="issue-review"]',
].join(", ");

/** The first control of the sidebar's row `label` that takes a press, where a Retry of that
 *  row hands its focus once its line goes (`useRetryHandOff`). */
function rowControl(label: string): () => HTMLElement | null {
  return () => firstUsableIn(document.querySelector(sidebarRowSelector(label))) ?? null;
}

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

/** Whether `main` still holds a displayed live document whose editor has not finished drawing
 *  every block (`DOCUMENT_DRAWN_ATTRIBUTE`). Hidden documents and final load errors are not
 *  pending. */
function hasPendingLiveDocument(main: Element | null | undefined): boolean {
  if (main == null) return false;
  for (const article of main.querySelectorAll(
    'section[aria-label="Document editor"] > article.dispatch-doc'
  )) {
    if (
      article.closest("[hidden]") === null &&
      article.parentElement?.querySelector(':scope > p[role="alert"]') === null &&
      !article.hasAttribute(DOCUMENT_DRAWN_ATTRIBUTE)
    ) {
      return true;
    }
  }
  return false;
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
 *   pending mark (`renderWithEngine`). Active live documents wait until their editors finish
 *   drawing every block (`DOCUMENT_DRAWN_ATTRIBUTE`); hidden documents and final load errors do
 *   not hold the wait. Visible live and historical documents above Review also keep
 *   `data-document-pending` until their editors finish their first draw. An empty mounting
 *   article still holds the wait; a hidden, failed or admission-blocked editor does not.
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
    // A quiet box with no fetch can still be waiting for either page's Dashboard chunk, for the
    // Markdown engine to paint its cards, or for a document's editor to finish its first draw or
    // to build every block. Their pending and drawn marks, not a quiet interval, say when those
    // drawings have finished.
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
          hasPendingLiveDocument(box.current?.closest("main")) ||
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
 * The issue page's sidebar, in the design's groups (Part 2, 11.2): every property that stood in
 * a Details panel, in named groups that always show, People first and History last. Both issue
 * pages draw this one sidebar - today's from its header (`IssueHeader.tsx`), the new page from
 * its own slot (`issue-page/slots/sidebar.tsx`) - so neither draws a second copy of a property
 * or of the control that writes it.
 *
 * The page places it (`IssuePage`, `IssueOutlinePage`): beside the body from 1280 px up, folded
 * to one line of its group names under the header from 761 to 1279 px (`SidebarFold`), and after
 * the body at 760 px and below. The groups it holds are drawn once, wherever that place is.
 *
 * The editors in it - the route's, the parent's - write through the drafts the page's header
 * holds (`drafts`), so a write made here and one made in the header keep their order in the
 * issue's one line of the keyed store. A write of one of those fields that Dispatch refuses is
 * said in the row it was saved from, with Dispatch's reason and a Retry (`fieldSave`, root R22):
 * a refusal is said where the reader acted. A page that says them elsewhere - today's, which
 * says them under its header - passes no `fieldSave`, and the rows then say nothing.
 */
export function IssueSidebarGroups({
  after,
  approvalActionsOn,
  blockedBy,
  claim,
  collaboratorsAtAddress = false,
  documentArtifact,
  drafts,
  fieldSave,
  isClosed,
  issue,
  labels,
  onParentEditing,
  onRouteEditing,
  parentEditing,
  routeEditing,
  routeMarkers,
  saving,
}: {
  /** The documents whose approval request waits on the reader, so each gated step the Review
   *  group draws for one of them carries its own Approve and Request changes (`ApprovalSteps`).
   *  A page that passes none - today's, which never drew them there - leaves each entry to the
   *  primary document's rule. */
  approvalActionsOn?: readonly string[];
  /** What the page draws after About: its own groups (the new page's History, the row the
   *  reader is on and their pins) and any panel one of the rows opened. */
  after?: ReactNode;
  /** The Blocked by row's editor, which the page holds as it holds the parent's and the
   *  route's: the list typed into it, whether it is open, and the write that saves it
   *  (`useIssueBlockedBy`). A page that passes none draws the issues it waits on and no
   *  control. */
  blockedBy?: SidebarBlockedBy;
  claim: SidebarClaim;
  /** Whether the sidebar owns the list at `/collaborators`, rather than the page's own tab. */
  collaboratorsAtAddress?: boolean;
  /** The issue's primary document, whose approval the Review group draws. */
  documentArtifact: Artifact | undefined;
  drafts: IssueDrafts;
  /** The page's one write of the issue's fields (`useIssueHeaderWrites`), whose refusal of the
   *  parent or the route this sidebar says at that field's row. Left out by a page that says
   *  those refusals itself. */
  fieldSave?: IssueFieldSave;
  isClosed: boolean;
  issue: IssueDetails;
  labels: SidebarLabels;
  onParentEditing: (editing: boolean) => void;
  onRouteEditing: (editing: boolean) => void;
  /** Whether the parent's and the route's editors are open: the page holds them, so the
   *  header's "⋯" can open one in a sidebar the header does not own. */
  parentEditing: boolean;
  routeEditing: boolean;
  /** What the page says of the route's reach beside its value, where it says anything: the
   *  quiet markers of a holder that missed its heartbeats and of a reach Dispatch could not
   *  judge. The one marker for a route that reaches nobody stands in the header. */
  routeMarkers?: ReactNode;
  /** Whether a write of the issue's fields is out, which the controls that queue behind it
   *  read. */
  saving: boolean;
}): ReactNode {
  const agentText = useAgentText(issue.created_by);
  // Whether this surface draws tooltips: today's page does, and the new issue page does not -
  // no element of it, outside the application's shell, carries one (root R6). Inside
  // `NoTooltips` the page's own words and marks are there too (`usePageWords`).
  const tooltips = useTooltips();
  const page = usePageWords();
  // Each list of the sidebar shows 10 entries, and 3 on a phone, then "+N" (the design's 11.2).
  const listMax = useMediaQuery(PHONE_VIEWPORT_QUERY) ? 3 : LAYOUT_GROUP_MAX;
  // The refusal of the last write of the issue's fields, said at the row it was saved from: a
  // refusal is said where the reader acted (root R22). The parent's line is the drafts' own
  // words, which already say a write the reader stopped and whether a closed issue takes the
  // parent again (`useIssueHeaderWrites`); the route's says Dispatch's reason, or the page's own
  // where Dispatch gave none, with a Retry that sends the draft again. The route's line stands
  // while the draft still holds a route the issue does not: a reader who leaves the editor puts
  // the saved route back, and Retry would then send nothing. On a closed issue it offers no
  // Retry, since Dispatch refuses every route of a closed issue (`ISSUE_CLOSED`), and says so.
  // It stays while the save its Retry sent again is out (`useSaidFailure`), and the row's
  // control takes the focus Retry held once the route lands (`useRetryHandOff`).
  const fieldFailure = useSaidFailure(fieldSave?.updateIssue ?? NO_FIELD_SAVE);
  const routeStopped = fieldFailure?.error instanceof SendStoppedError;
  const routeFailureShown =
    fieldFailure !== null &&
    fieldFailure.variables?.input.route !== undefined &&
    drafts.route !== (issue.route ?? "");
  const routeRetry = useRetryHandOff(rowControl(SHARED_PROPERTY_LABELS.route));
  // The box an editor of a row holds the focus in goes with the editor, so leaving it - by a
  // save, by Cancel or by Escape - gives the focus back to the row's own control, not to the
  // page; only where the focus fell to the document, the one focus the page takes back for the
  // reader (`shell/roving.ts`). The parent's link, which the Parent row draws before that
  // control, is no control of the row (`firstUsableControlIn`). On a closed issue the row's
  // control takes no press, so the focus goes to that link where the issue has one, and where
  // the row holds nothing that takes the focus it stays on the page's body: the sidebar names
  // its groups with plain headings, which take none (the design's 11.2).
  const leftEditor = useRef<"parent" | "route" | null>(null);
  if (parentEditing) leftEditor.current = "parent";
  if (routeEditing) leftEditor.current = "route";
  useEffect(() => {
    const left = leftEditor.current;
    if (left === null || parentEditing || routeEditing) return;
    leftEditor.current = null;
    if (!focusOnDocument()) return;
    const row = document.querySelector(
      sidebarRowSelector(
        left === "parent" ? SHARED_PROPERTY_LABELS.parent : SHARED_PROPERTY_LABELS.route
      )
    );
    (firstUsableControlIn(row) ?? firstUsableIn(row))?.focus();
  }, [parentEditing, routeEditing]);
  // A repository or a due date Dispatch refused is said at its row in the page's own line, with
  // a Retry that sends the pick again, as the parent's and the route's refusals are (root R22),
  // and the focus the Retry held goes on to the row's own first control once the line goes: the
  // box while one is drawn, else the text the row draws in its place. A day Dispatch takes for
  // no day of the calendar (`DUE_DATE_INPUT`) the Due date row says in the sentence both issue
  // pages say it in, which its control hands on as its message (`issue/due-date-words.ts`),
  // with no Retry, which would send the same day to the same refusal; every other refusal in
  // Dispatch's words, with the control's Retry. On a closed issue there is no Retry - Dispatch
  // saves no repository and no due date of a closed issue (`ISSUE_CLOSED`) - and a pick the
  // reader stopped says the issue is closed instead.
  const repoRetry = useRetryHandOff(rowControl(SHARED_PROPERTY_LABELS.repository));
  const dueDateRetry = useRetryHandOff(rowControl(SHARED_PROPERTY_LABELS.due_date));
  const sayFieldFailure =
    (field: string, retry: RetryHandOff) =>
    (failure: DueDateControlFailure | RepoControlFailure): ReactNode => (
      <DetailsErrorLine
        message={
          closedStoppedNote(
            { isClosed, stopped: failure.stopped },
            `the ${field} of ${issue.key}`,
            field
          ) ?? failure.message
        }
        onRetry={isClosed ? undefined : failure.retry}
        {...retry}
      />
    );
  const sayRepoFailure = sayFieldFailure("repository", repoRetry);
  const sayDueDateFailure = sayFieldFailure("due date", dueDateRetry);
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
  // Whether the Review group's three controls may be drawn: each stands in the place and at the
  // width it keeps, so they wait for what stands above them to land and for the page's own type
  // to land wherever they are drawn (row 26). Both waits end at the bound of the place the
  // group stands in: R43's 2.5 s of the navigation on the first screen, and the longer one at
  // 760 px and below, where the sidebar stands after the body.
  const reviewBox = useRef<HTMLDivElement>(null);
  const afterTheBody = useMediaQuery(HEADER_SCROLLS_QUERY);
  const settledAboveIt = useSettledAboveIt(afterTheBody, reviewBox);
  const typeLanded = useTypeLanded(reviewBox, afterTheBody);
  const approval = documentArtifact?.approval;
  const showApprovalActions =
    approval !== undefined && (approval.state !== "draft" || approvalRequestOpen);
  const pullRequests: ExternalLink[] = [];
  const otherLinks: ExternalLink[] = [];
  for (const link of issue.external_links ?? []) {
    (isPullRequestLink(link) ? pullRequests : otherLinks).push(link);
  }
  const linkList = (name: string, label: string, links: ExternalLink[]) =>
    links.length === 0 ? (
      <EmptyValue>None</EmptyValue>
    ) : (
      <CappedGroup
        className="flex min-w-0 flex-col items-start gap-1"
        label={label}
        max={listMax}
        name={name}
      >
        {links.map((link) => (
          <span className="flex min-w-0 max-w-full items-center" key={link.url}>
            <GitHubLink link={link} />
          </span>
        ))}
      </CappedGroup>
    );
  const blockers = issue.blocked_by ?? [];
  // What the issue blocks, and every issue under it, read from the issue read itself: its
  // `blocks`, and the subtree counts each of its children carries (the design's Part 2, 11.2,
  // "Where it sits"; no read of its own).
  const blocked = issue.blocks ?? [];
  const children = issue.children ?? [];
  const underIt = children.reduce(
    (sum, child) => ({
      done: sum.done + child.subtree_done,
      total: sum.total + child.subtree_total,
    }),
    { done: 0, total: 0 }
  );
  // Blocked by and Blocks draw each issue by its status, key, status word and title, 10 then
  // "+N" (the design's Part 2, 11.2; root R13, "what blocks it and what it blocks with each
  // blocker's title").
  const keyList = (keys: readonly string[], name: string, label: string) => (
    <IssueKeyList issueKeys={keys} label={label} max={listMax} name={name} />
  );
  const tasks = issue.progress?.tasks ?? null;
  const documents = issue.artifacts ?? [];
  const sidebarBox = useRef<HTMLDivElement>(null);
  const noteSidebarFocus = useFocusPlace(
    (element) => (element.closest(ANSWERS_ITS_OWN_LOSS) === null ? sidebarBox.current : null),
    () => null
  );
  // The sidebar's own hand-off (#3729's `useFocusPlace`, which the header's Attention group held
  // before the design moved the claim and the labels in here): a press of the reader's that
  // takes its own control away - Release, once its release has landed and the claim has gone
  // with it - leaves the focus on the control now at that control's place, else on the nearest
  // one before it that the reader can see, rather than on the page's body. A place of the
  // sidebar that answers a loss of its own keeps it (`ANSWERS_ITS_OWN_LOSS`): the walk back
  // would otherwise take a focus those rules leave on the page's body, or hand on themselves,
  // to a control of another group.
  return (
    // As many columns of groups as the sidebar's place holds: one in a column, two or more where
    // it opens under the header, so it costs the body little height there.
    // biome-ignore lint/a11y/noStaticElementInteractions: nothing here is made interactive - the focus handler only notes which control of the sidebar took the focus, for the hand-off when a commit takes that control away (`useFocusPlace`), and the capture handlers only arm that hand-off at a press inside it (`armOnPress`), so the box needs no role of its own.
    <div
      className="grid min-w-0 grid-cols-[repeat(auto-fill,minmax(min(18rem,100%),1fr))] gap-x-8 gap-y-4"
      {...{ [ISSUE_SIDEBAR_ATTRIBUTE]: "" }}
      {...ARM_ON_PRESS}
      onFocus={noteSidebarFocus}
      ref={sidebarBox}
    >
      <SidebarGroup title="People">
        <SidebarRow label={SHARED_PROPERTY_LABELS.assignee}>
          {/* The person as the design draws one - a round avatar with their initial, then their
              name - rather than a filled chip with neither (the design's Part 3, 15.2, Person,
              and Part 5, 21.2 rules 5 and 7; the triage's item 31). */}
          <AssigneeControl
            assignee={issue.assignee}
            disabled={isClosed}
            issueKey={issue.key}
            variant="header"
          />
        </SidebarRow>
        <SidebarRow label={SHARED_PROPERTY_LABELS.claim}>
          {issue.claim === null ? (
            <EmptyValue>No one</EmptyValue>
          ) : (
            <>
              {/* `inRow`: the row draws the label, so the chip does not draw "Claimed by" again
                  (the design's 11.2, a field is "its 12 px label, then its value"), and its
                  words wrap rather than being cut. */}
              <ClaimChip claim={issue.claim} inRow liveness={issue} />
              {/* The name says what the tooltip said, so the control says it where the page
                  carries no tooltip: no element of the new issue page does (root R6). Today's
                  page keeps the tooltip, which R6 does not bind. The name begins with the word
                  on the button, so a voice reader who says what it reads presses it (WCAG
                  2.5.3). */}
              <button
                aria-label={`Release the claim on ${issue.key} so another agent can take the issue`}
                className={dsGhostControlStart}
                // Held, not disabled, while its release is out: the pressed Release keeps the
                // keyboard focus, and a second press sends nothing. Once the release lands, the
                // claim goes and Release with it, and the sidebar's hand-off
                // (`noteSidebarFocus`) sends the focus on.
                {...heldPress(claim.releasing, claim.release)}
                title={
                  tooltips ? "Release this claim so another agent can take the issue" : undefined
                }
                type="button"
              >
                {claim.releasing ? "Releasing…" : "Release"}
              </button>
            </>
          )}
        </SidebarRow>
        <SidebarRow label={SHARED_PROPERTY_LABELS.route}>
          <IssueRouteDetails
            drafts={drafts}
            editing={routeEditing}
            isClosed={isClosed}
            onCancel={() => {
              drafts.discardRoute();
              onRouteEditing(false);
            }}
            onEditingChange={onRouteEditing}
            saved={issue.route}
            saving={saving}
          />
          {routeMarkers}
          {/* Where a person's answers, comments and messages go beside the route (the design's
              11.2, People): the agent holding the claim gets its own copy, and with neither a
              route nor a claim a person's comment goes to the agents that wrote the spec (step
              9's review, fix 10). The row said the route alone, so a reader with no route read
              nothing of where their words went. */}
          {issue.claim === null ? (
            (issue.route ?? "") === "" ? (
              <p className={`w-full text-xs ${textMutedOnSurface}`} data-route-goes="none">
                {page?.STATE_LINES.route_goes_to_spec ??
                  "With no route and no claim, a comment goes to the agents that wrote the spec."}
              </p>
            ) : null
          ) : (
            <p className={`w-full text-xs ${textMutedOnSurface}`} data-route-goes="claim">
              {page?.STATE_LINES.route_claim_copy ??
                "The agent that holds the claim gets its own copy."}
            </p>
          )}
          {routeFailureShown ? (
            <DetailsErrorLine
              error={fieldFailure.error}
              failure={fieldFailure.count}
              message={
                closedStoppedNote(
                  { isClosed, stopped: routeStopped },
                  "this change to the issue",
                  "route"
                ) ??
                (routeStopped
                  ? stoppedWriteNote("this change to the issue", "saved", {
                      anew: "Retry sends what the field holds now as a new write.",
                    })
                  : apiErrorMessage(fieldFailure.error, "Could not update this issue."))
              }
              onRetry={isClosed ? undefined : drafts.retry}
              refused={fieldSave?.updateIssue.isPending === true}
              {...routeRetry}
            />
          ) : null}
        </SidebarRow>
        <SidebarRow label={SHARED_PROPERTY_LABELS.collaborators}>
          <CollaboratorsValue issueKey={issue.key} openAtAddress={collaboratorsAtAddress} />
        </SidebarRow>
      </SidebarGroup>
      <SidebarGroup title="Labels">
        <div className="min-w-0 max-w-full">
          <IssueLabels
            disabled={isClosed}
            externalLinks={issue.external_links ?? []}
            // Inside `NoTooltips` the control the group draws while the issue has no label says
            // what it does, "Add a label", and its name ends with the issue's key, as the
            // Advances row's "Add a priority to" followed by the key does, so a voice user
            // saying what they read presses it (WCAG 2.5.3). The new page's key `l` finds it
            // by that name (`slots/sidebar.tsx`).
            issueKey={issue.key}
            labels={issue.labels ?? []}
            max={listMax}
            onSave={labels.save}
            project={issue.project}
            saving={labels.saving}
          />
        </div>
      </SidebarGroup>
      <SidebarGroup title="Where it sits">
        <SidebarRow label={SHARED_PROPERTY_LABELS.advances}>
          {/* The row draws the label, so the line draws none of its own, wraps rather than
              cutting a title, and says "Add a priority" on its trigger while the issue advances
              none: the sidebar raises no tooltip that could say what a bare "+" does. */}
          <IssuePriorityLine disabled={isClosed} inRow issue={issue} />
        </SidebarRow>
        <SidebarRow label={SHARED_PROPERTY_LABELS.parent}>
          <IssueParentDetails
            drafts={drafts}
            editing={parentEditing}
            isClosed={isClosed}
            onCancel={() => {
              drafts.discardParent();
              onParentEditing(false);
            }}
            onEditingChange={onParentEditing}
            parent={issue.parent}
            project={issue.project}
            saving={saving}
          />
          {fieldSave?.parentSaveFailed === true ? (
            <p className={`w-full text-sm ${pageFailedText}`} id={PARENT_ERROR_ID} role="alert">
              {/* On a closed issue the row draws no control that saves a parent, so a save the
                  reader stopped says the issue is closed rather than offer that save, as the
                  route's and the repository's lines do. */}
              {closedStoppedNote(
                { isClosed, stopped: fieldSave.updateIssue.error instanceof SendStoppedError },
                "the new parent",
                "parent"
              ) ?? fieldSave.parentError}
            </p>
          ) : null}
        </SidebarRow>
        {/* An issue with no child says "None", as its neighbours do, rather than draw a bar of
            nothing done out of nothing (the design's 11.2, "Every group shows even when a value
            is empty"; step 9's review, fix 29). A read that counts none and a read that carries
            no count say the same thing to a reader. */}
        <SidebarRow label="Children">
          {issue.progress?.children == null || issue.progress.children.total === 0 ? (
            <EmptyValue>None</EmptyValue>
          ) : (
            <ProgressValue
              done={issue.progress.children.done}
              marks={{ "data-sidebar-children": "" }}
              total={issue.progress.children.total}
            />
          )}
        </SidebarRow>
        <SidebarRow label="All under it">
          {children.length === 0 ? (
            <EmptyValue>None</EmptyValue>
          ) : (
            <ProgressValue
              done={underIt.done}
              marks={{ "data-sidebar-under-it": "" }}
              total={underIt.total}
            />
          )}
        </SidebarRow>
        {/* The day the issue is due, beside the children's progress: the row draws the day, or
            None, as text whose press opens the date box, and on a closed issue the text alone
            (the design's 11.2; `main`'s row of Details, which this sidebar stands in place of). */}
        <SidebarRow label={SHARED_PROPERTY_LABELS.due_date}>
          <DueDateControl
            disabled={isClosed}
            dueDate={issue.due_date}
            inRow
            issueKey={issue.key}
            sayFailure={fieldSave === undefined ? undefined : sayDueDateFailure}
          />
        </SidebarRow>
        {/* The checklist of the issue's spec, its Markdown task list, where it has one. */}
        <SidebarRow label={SHARED_PROPERTY_LABELS.tasks}>
          {tasks === null ? (
            <EmptyValue>None</EmptyValue>
          ) : (
            <span data-sidebar-tasks="">{`${tasks.done} of ${tasks.total} ${SHARED_PROGRESS_NOUNS.tasks}`}</span>
          )}
        </SidebarRow>
        <SidebarRow label={SHARED_PROPERTY_LABELS.blocked_by}>
          {blockedBy === undefined ? (
            keyList(blockers, "blocked-by", "blockers")
          ) : (
            <BlockedByControl
              draft={blockedBy.draft}
              editing={blockedBy.editing}
              issue={issue}
              listMax={listMax}
              onDraft={blockedBy.onDraft}
              onEditing={blockedBy.onEditing}
              write={blockedBy.write}
            />
          )}
        </SidebarRow>
        <SidebarRow label={SHARED_PROPERTY_LABELS.blocks}>
          {keyList(blocked, "blocks", "blocked issues")}
        </SidebarRow>
      </SidebarGroup>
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
              `#${REVIEW_GROUP_ID}` - finds that line in its place rather
              than an empty box, and the line
              stands one control tall, so what the sidebar draws below it does not move when the
              controls take its place. */}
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
      <SidebarGroup id={CODE_GROUP_ID} title="Code">
        <SidebarRow label="Pull requests">
          {linkList("pull-requests", "pull requests", pullRequests)}
        </SidebarRow>
        <SidebarRow label={SHARED_PROPERTY_LABELS.external_links}>
          {linkList("links", "links", otherLinks)}
        </SidebarRow>
        <SidebarRow label={SHARED_PROPERTY_LABELS.repository}>
          {/* The row draws the label, so each of these draws its value alone (`inRow`): the
              repository as a control that says what it holds, and the components as chips. */}
          <RepoControl
            disabled={isClosed || saving}
            inRow
            issueKey={issue.key}
            parentKey={issue.parent ?? undefined}
            project={issue.project}
            projectsFreshness={EVENT_FRESH}
            repo={issue.repo}
            resolvedRepo={issue.resolved_repo}
            sayFailure={fieldSave === undefined ? undefined : sayRepoFailure}
          />
        </SidebarRow>
        <SidebarRow label={SHARED_PROPERTY_LABELS.components}>
          <IssueComponentsLine inRow issue={issue} max={listMax} />
        </SidebarRow>
        {/* The count, as the control that opens the issue's documents and files (the design's
            11.2, Code; step 9's review, fix 29): the row drew a capped list with a "+676" after
            it, which filled the sidebar with names nobody asked for. Every document stays one
            press from the count. */}
        <SidebarRow label={SHARED_PROPERTY_LABELS.files}>
          {documents.length === 0 ? (
            <EmptyValue>None</EmptyValue>
          ) : (
            <FilesAndDocuments documents={documents} issueKey={issue.key} />
          )}
        </SidebarRow>
      </SidebarGroup>
      <SidebarGroup title="About">
        {/* Who opened the issue and when, both (the design's 11.2, About; step 9's review, fix
            19): the row said who alone, and the reader had to read the history for the day. */}
        <SidebarRow label={SHARED_PROPERTY_LABELS.opened_by}>
          {issue.created_by == null ? (
            <EmptyValue>Unknown</EmptyValue>
          ) : tooltips ? (
            <span title={agentText.label(issue.created_by)}>
              <AgentName actor={issue.created_by} inline />
            </span>
          ) : (
            // Where the page carries no tooltip (root R6), the row draws
            // in words what the tooltip said: the author's whole label, their name with the
            // owner it acts for. Today's page keeps the tooltip, which R6 does not bind.
            // Terminal icon-font characters have no glyph in the page's fonts. Keep the
            // author's words, but not a missing-glyph box or blank before them.
            <span {...page?.authorText}>
              {agentText
                .label(issue.created_by)
                .replace(/\p{Co}/gu, "")
                .trim()}
            </span>
          )}
          <Timestamp at={issue.created_at} />
        </SidebarRow>
        <SidebarRow label="Updated">
          <Timestamp at={issue.updated_at} />
        </SidebarRow>
      </SidebarGroup>
      {after}
    </div>
  );
}
