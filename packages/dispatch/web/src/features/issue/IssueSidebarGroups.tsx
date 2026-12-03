import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { apiErrorMessage } from "../../api/client";
import { projectsQuery } from "../../api/queries";
import type { Artifact, ExternalLink, IssueDetails } from "../../api/types";
import { CappedGroup, LAYOUT_GROUP_MAX } from "../../components/CappedGroup";
import {
  pageFailedText,
  surfaceMutedStrongBg,
  textSecondaryHoverToPrimary,
} from "../../theme/classes";
import {
  focusVisibleRing,
  linkHoverText,
  linkText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { DetailsErrorLine, useRetryHandOff, useSaidFailure } from "../issue-page/details-error";
import { PARENT_ERROR_ID } from "../issue-page/IssueMargin";
import { HEADER_SCROLLS_QUERY } from "../issue-page/identity-block";
import { firstUsableControlIn, firstUsableIn } from "../issue-page/usable-control";
import type { IssueHeaderWrites } from "../issue-page/useIssueHeaderWrites";
import { IssuePriorityLine } from "../priorities/IssuePriorityLine";
import { AgentName, useAgentText } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { EVENT_FRESH } from "../refs/reference-target";
import { Timestamp } from "../refs/Timestamp";
import { focusOnDocument } from "../shell/roving";
import { PHONE_VIEWPORT_QUERY, useMediaQuery } from "../shell/useDialog";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { ApprovalSteps } from "./ApprovalSteps";
import { AssigneeControl } from "./AssigneeControl";
import { ClaimChip } from "./ClaimChip";
import { DueDateControl, type DueDateControlFailure } from "./DueDateControl";
import { GitHubLink, isPullRequestLink } from "./GitHubLink";
import { gatedStepEntries, isProjectRoot } from "./gated-steps";
import { IssueComponentsLine } from "./IssueComponentsLine";
import { IssueParentDetails, IssueRouteDetails } from "./IssueHeaderForms";
import { IssueLabels } from "./IssueLabels";
import {
  CollaboratorsValue,
  EmptyValue,
  ISSUE_SIDEBAR_ATTRIBUTE,
  SidebarGroup,
  SidebarRow,
} from "./IssueSidebar";
import { ProgressChips } from "./ProgressChips";
import { RepoControl, type RepoControlFailure } from "./RepoControl";
import type { IssueDrafts } from "./useIssueDrafts";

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

/** The sidebar's own quiet control: the height of every other control of the design language,
 *  in the quiet grey that darkens under the pointer. */
const quietButton = `ds-control inline-flex h-7 items-center rounded-md px-2 text-sm font-medium outline-none focus-visible:ring-2 max-md:h-9 ${surfaceMutedStrongBg} ${textSecondaryHoverToPrimary} ${focusVisibleRing}`;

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
 *    which is where R43 counts from (Verification v58, the INFRA-6758 architect of 2026-12-02,
 *    dispatch://INFRA-6758/comment/1a1d5aa3-3bdd-451d-a5fa-31383406cdc6).
 *  - At 760 px and below the sidebar stands after the body, thousands of pixels below the first
 *    screen on an issue of real length: nothing of the group is in front of the reader until
 *    they scroll to it, so a late drawing costs them nothing, while a drawing the filling body
 *    then carries away is the fault itself. There the group keeps the longer bound, which is
 *    what a Dashboard of real length needs to fill under a loaded machine. At `929e82fb` three
 *    seconds was not enough: on INFRA-481 at 390 px the column above the group grew from 844 to
 *    11,011 px as that list filled, and Approve, drawn at the first quiet moment of that
 *    filling, was carried from y 2,375 to 12,542
 *    (dispatch://INFRA-6758/comment/257ac11d-e0e7-474e-a032-1f22161d247e). The group says it is
 *    loading until then (`REVIEW_LOADING`), and the request is answerable on the Dashboard's own
 *    list of what waits on the reader meanwhile (`dashboard/WaitingList.tsx`). */
const SETTLED_QUIET_MS = 200;
const FIRST_SCREEN_LIMIT_MS = 2_200;
const AFTER_THE_BODY_LIMIT_MS = 30_000;

/** The group's own `#`, so a reader jumps to it from anywhere on the page - Details' link to
 *  the review, an address that names it - and finds the group where it stands, as the Code
 *  group's `#` does for a pull request's link (`HeaderPullRequest.tsx`). */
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
 *   issue of real length (INFRA-6758's architect on the preview of `8642fe22`: the group drawn
 *   at 2,257 to 2,651 ms, against 956 to 1,246 ms at `b959aba2`).
 * - At 760 px and below the sidebar stands after the body, so the whole body is above the
 *   group: there the body's box is watched, and the page's reads with it, since the Dashboard
 *   draws each item of what waits on the reader only once that item's own read has answered
 *   (`dashboard/WaitingList.tsx`), and a gap between two of those answers is what a quiet
 *   window alone reads as the end of the filling.
 */
function useSettledAboveIt(afterTheBody: boolean, box: RefObject<HTMLElement | null>): boolean {
  const reads = useQueryClient();
  const [settled, setSettled] = useState(false);
  useEffect(() => {
    let quiet: number | undefined;
    // The end of the window: nothing that can move the group changed over it, so it lets go -
    // unless the body is what stands above it and a read is still out, which is a body that can
    // still grow; then the window runs again.
    const landed = () => {
      if (afterTheBody && reads.isFetching() > 0) {
        quiet = window.setTimeout(landed, SETTLED_QUIET_MS);
        return;
      }
      setSettled(true);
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
      const column = box.current?.closest(`[${ISSUE_SIDEBAR_ATTRIBUTE}]`);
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
    // A place read as landed is the place the group keeps: the controls are drawn there and
    // whatever lands later moves nothing of theirs, so the answer never goes back.
    const bound = window.setTimeout(() => setSettled(true), boundLeft(afterTheBody));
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
  claim,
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
  /** What the page draws after About: its own groups (the new page's History, the row the
   *  reader is on and their pins) and any panel one of the rows opened. */
  after?: ReactNode;
  claim: SidebarClaim;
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
  const agentText = useAgentText();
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
  const routeRetry = useRetryHandOff(
    () => firstUsableIn(document.querySelector('[data-sidebar-row="Messages go to"]')) ?? null
  );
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
      `[data-sidebar-row="${left === "parent" ? "Parent" : "Messages go to"}"]`
    );
    (firstUsableControlIn(row) ?? firstUsableIn(row))?.focus();
  }, [parentEditing, routeEditing]);
  // A repository Dispatch refused is said at its row in the page's own line, with a Retry that
  // sends the pick again, as the parent's and the route's refusals are (root R22). On a closed
  // issue there is no Retry - Dispatch saves no repository of a closed issue - and the line
  // says so. The focus the Retry held goes on to the row's control once the line goes.
  const repoRetry = useRetryHandOff(
    () => firstUsableIn(document.querySelector('[data-sidebar-row="Repository"]')) ?? null
  );
  const sayRepoFailure = (failure: RepoControlFailure): ReactNode => (
    <DetailsErrorLine
      message={
        closedStoppedNote(
          { isClosed, stopped: failure.stopped },
          `the repository of ${issue.key}`,
          "repository"
        ) ?? failure.message
      }
      onRetry={isClosed ? undefined : failure.retry}
      {...repoRetry}
    />
  );
  // The Due date row's control hands its refused or stopped write to the row to say
  // (`sayFailure`), as the Repository row's does, with Retry's focus handed on in the same way,
  // to the row's own first control: the box while one is drawn, else the text the row draws in
  // its place. A day Dispatch takes for no day of the calendar (`DUE_DATE_INPUT`) it says in the
  // sentence both issue pages say it in, which the control hands on as its message
  // (`issue/due-date-words.ts`; the new page's own list takes the same table in, and this file,
  // which today's pages draw too, reads none of that list), with no Retry, which would send the
  // same day to the same refusal; every other refusal in Dispatch's words, with the control's
  // Retry. On a closed issue the line has no Retry, since Dispatch refuses every due date of a
  // closed issue (`ISSUE_CLOSED`), and a pick the reader stopped says the issue is closed
  // instead.
  const dueDateRetry = useRetryHandOff(
    () => firstUsableIn(document.querySelector('[data-sidebar-row="Due date"]')) ?? null
  );
  const sayDueDateFailure = (failure: DueDateControlFailure): ReactNode => (
    <DetailsErrorLine
      message={
        closedStoppedNote(
          { isClosed, stopped: failure.stopped },
          `the due date of ${issue.key}`,
          "due date"
        ) ?? failure.message
      }
      onRetry={isClosed ? undefined : failure.retry}
      {...dueDateRetry}
    />
  );
  // palette already hold, so the daemon's `project.updated` publish refreshes these steps with
  // no reload and the sidebar makes no second, per-issue read. While that read is pending or
  // failed there is no row, so the steps are empty and the group draws its one chip rather than
  // claiming a gate it has not read. Only a root of the issue's project has steps at all
  // (`isProjectRoot`), so a child issue does not ask for the list.
  const projects = useQuery({
    ...projectsQuery(),
    ...EVENT_FRESH,
    enabled: isProjectRoot(issue),
  });
  const projectRow = projects.data?.find((candidate) => candidate.key === issue.project);
  const entries = gatedStepEntries(projectRow, issue);
  // Which document a step reviews is `gated-steps.ts`'s to say, so the chip asks the drawn
  // entries rather than the gate's words: a gate that names no step for the primary document
  // leaves that document's own state and its two controls to the chip.
  const stepHoldsPrimaryDocument = entries.some(
    (entry) => entry.document?.id === issue.primary_artifact_id
  );
  // Approve and Request changes stand here while a request waits on the reader (the design's
  // 11.2), which the document's own approval says: `awaiting` is a request waiting, and
  // `stale` has no open request but keeps them, since the chip's "Approve vM" is the one way
  // to approve the version written since (9.5). An approval another reviewer answered takes
  // both away at once, and a draft never had them. The document's record is the issue's own
  // read, so the group sends no read of its own for this.
  const approvalState = documentArtifact?.approval?.state;
  // Whether the Review group's three controls may be drawn: each stands in the place and at the
  // width it keeps, so they wait for what stands above them to land and for the page's own type
  // to land wherever they are drawn (row 26). Both waits end at the bound of the place the
  // group stands in: R43's 2.5 s of the navigation on the first screen, and the longer one at
  // 760 px and below, where the sidebar stands after the body.
  const reviewBox = useRef<HTMLDivElement>(null);
  const afterTheBody = useMediaQuery(HEADER_SCROLLS_QUERY);
  const settledAboveIt = useSettledAboveIt(afterTheBody, reviewBox);
  const typeLanded = useTypeLanded(reviewBox, afterTheBody);
  const showApprovalActions = approvalState === "awaiting" || approvalState === "stale";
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
  const keyList = (keys: readonly string[], name: string, label: string) =>
    keys.length === 0 ? (
      <EmptyValue>None</EmptyValue>
    ) : (
      <CappedGroup
        className="flex min-w-0 flex-col items-start gap-1"
        label={label}
        max={listMax}
        name={name}
      >
        {keys.map((key) => (
          <Link
            className={`${linkText} ${linkHoverText}`}
            key={key}
            to={buildIssuePath({ key, kind: "issue" })}
          >
            {key}
          </Link>
        ))}
      </CappedGroup>
    );
  const tasks = issue.progress?.tasks ?? null;
  const documents = issue.artifacts ?? [];
  return (
    // As many columns of groups as the sidebar's place holds: one in a column, two or more where
    // it opens under the header, so it costs the body little height there.
    <div
      className="grid min-w-0 grid-cols-[repeat(auto-fill,minmax(min(18rem,100%),1fr))] gap-x-8 gap-y-4"
      data-issue-sidebar=""
    >
      <SidebarGroup title="People">
        <SidebarRow label="Assignee">
          <AssigneeControl assignee={issue.assignee} disabled={isClosed} issueKey={issue.key} />
        </SidebarRow>
        <SidebarRow label="Claimed by">
          {issue.claim === null ? (
            <EmptyValue>No one</EmptyValue>
          ) : (
            <>
              <ClaimChip claim={issue.claim} liveness={issue} />
              <button
                aria-label={`Release the claim on ${issue.key}`}
                className={quietButton}
                disabled={claim.releasing}
                onClick={claim.release}
                title="Release this claim so another agent can take the issue"
                type="button"
              >
                {claim.releasing ? "Releasing…" : "Release"}
              </button>
            </>
          )}
        </SidebarRow>
        <SidebarRow label="Messages go to">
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
        <SidebarRow label="Collaborators">
          <CollaboratorsValue issueKey={issue.key} />
        </SidebarRow>
      </SidebarGroup>
      <SidebarGroup title="Labels">
        <div className="min-w-0 max-w-full">
          <IssueLabels
            disabled={isClosed}
            externalLinks={issue.external_links ?? []}
            // Inside `NoTooltips` the control the group draws while the issue has no label says
            // what it does, "Add a label", and its name ends with the issue's key, as the
            // Advances row's "Add a priority to CORE-1" does, so a voice user saying what they
            // read presses it (WCAG 2.5.3). The new page's key `l` finds it by that name
            // (`slots/sidebar.tsx`).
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
        <SidebarRow label="Advances">
          {/* The row draws the label, so the line draws none of its own, wraps rather than
              cutting a title, and says "Add a priority" on its trigger while the issue advances
              none: the sidebar raises no tooltip that could say what a bare "+" does. */}
          <IssuePriorityLine disabled={isClosed} inRow issue={issue} />
        </SidebarRow>
        <SidebarRow label="Parent">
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
        <SidebarRow label="Children">
          {issue.progress === undefined ? (
            <EmptyValue>None</EmptyValue>
          ) : (
            <ProgressChips bar progress={issue.progress} />
          )}
        </SidebarRow>
        <SidebarRow label="All under it">
          {children.length === 0 ? (
            <EmptyValue>None</EmptyValue>
          ) : (
            <span data-sidebar-under-it="">{`${underIt.done} of ${underIt.total} done`}</span>
          )}
        </SidebarRow>
        {/* The day the issue is due, beside the children's progress: the row draws the day, or
            None, as text whose press opens the date box, and on a closed issue the text alone
            (the design's 11.2; `main`'s row of Details, which this sidebar stands in place of). */}
        <SidebarRow label="Due date">
          <DueDateControl
            disabled={isClosed}
            dueDate={issue.due_date}
            inRow
            issueKey={issue.key}
            sayFailure={fieldSave === undefined ? undefined : sayDueDateFailure}
          />
        </SidebarRow>
        {/* The checklist of the issue's spec, its Markdown task list, where it has one. */}
        <SidebarRow label="Checklist">
          {tasks === null ? (
            <EmptyValue>None</EmptyValue>
          ) : (
            <span data-sidebar-tasks="">{`${tasks.done} of ${tasks.total} tasks`}</span>
          )}
        </SidebarRow>
        <SidebarRow label="Blocked by">{keyList(blockers, "blocked-by", "blockers")}</SidebarRow>
        <SidebarRow label="Blocks">{keyList(blocked, "blocks", "blocked issues")}</SidebarRow>
      </SidebarGroup>
      <SidebarGroup id={REVIEW_GROUP_ID} title="Review">
        <div
          className="flex min-w-0 flex-wrap items-center gap-2 text-sm"
          data-testid="issue-review"
          ref={reviewBox}
        >
          {/* The group holds its place with a line saying it is loading until what stands above
              it has landed, where that can still move it (`useSettledAboveIt`), and until the
              faces it draws in have loaded (`useTypeLanded`): the state chip, Approve and
              Request changes are drawn in the place and at the width they will keep, and never
              in a place they leave (row 26). A reader who jumps to the group before then - by
              `#${REVIEW_GROUP_ID}`, or Details' link to it - finds that line in its place rather
              than an empty box (INFRA-1196's architect, 2026-12-02,
              dispatch://INFRA-6758/comment/6255de3e-7a3b-473e-908f-f54ee1fb7557), and the line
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
                <ApprovalSteps entries={entries} primaryArtifactId={issue.primary_artifact_id} />
              )}
              {/* "Not requested" where no approval has been asked for: the chip draws nothing
                  for a document with no approval or one still in draft (the design's 11.2,
                  Review). */}
              {(documentArtifact?.approval === undefined ||
                documentArtifact.approval.state === "draft") &&
              entries.length === 0 ? (
                <EmptyValue>Not requested</EmptyValue>
              ) : null}
            </>
          )}
        </div>
      </SidebarGroup>
      <SidebarGroup id="issue-sidebar-code" title="Code">
        <SidebarRow label="Pull requests">
          {linkList("pull-requests", "pull requests", pullRequests)}
        </SidebarRow>
        <SidebarRow label="Links">{linkList("links", "links", otherLinks)}</SidebarRow>
        <SidebarRow label="Repository">
          {/* The row draws the label, so each of these draws its value alone (`inRow`): the
              repository as a control that says what it holds, and the components as chips. */}
          <RepoControl
            disabled={isClosed || saving}
            inRow
            issueKey={issue.key}
            project={issue.project}
            projectsFreshness={EVENT_FRESH}
            repo={issue.repo}
            resolvedRepo={issue.resolved_repo}
            sayFailure={fieldSave === undefined ? undefined : sayRepoFailure}
          />
        </SidebarRow>
        <SidebarRow label="Components">
          <IssueComponentsLine inRow issue={issue} />
        </SidebarRow>
        {/* Every document and file of the issue, each opening its own address, 10 at a time and
            3 on a phone. */}
        <SidebarRow label="Files and documents">
          {documents.length === 0 ? (
            <EmptyValue>None</EmptyValue>
          ) : (
            <CappedGroup
              className="flex min-w-0 flex-col items-start gap-1"
              label="files and documents"
              max={listMax}
              name="files"
            >
              {documents.map((document) => (
                <Link
                  className={`min-w-0 [overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
                  key={document.id}
                  to={buildIssuePath({ key: issue.key, kind: "artifact", slug: document.slug })}
                >
                  {document.name}
                </Link>
              ))}
            </CappedGroup>
          )}
        </SidebarRow>
      </SidebarGroup>
      <SidebarGroup title="About">
        <SidebarRow label="Opened by">
          {issue.created_by == null ? (
            <EmptyValue>Unknown</EmptyValue>
          ) : (
            <span title={agentText.label(issue.created_by)}>
              <AgentName actor={issue.created_by} inline />
            </span>
          )}
        </SidebarRow>
        <SidebarRow label="Updated">
          <Timestamp at={issue.updated_at} />
        </SidebarRow>
      </SidebarGroup>
      {after}
    </div>
  );
}
