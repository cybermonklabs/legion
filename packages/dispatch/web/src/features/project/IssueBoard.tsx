import {
  type CollisionDetection,
  closestCorners,
  DndContext,
  type DragEndEvent,
  MouseSensor,
  pointerWithin,
  TouchSensor,
  useDroppable,
  useSensor,
  useSensors,
} from "@dnd-kit/core";
import { SortableContext, useSortable, verticalListSortingStrategy } from "@dnd-kit/sortable";
import { useIsFetching, useQuery, useQueryClient } from "@tanstack/react-query";
import type { CSSProperties, ReactNode, RefObject } from "react";
import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { Link, NavigationType, useNavigationType } from "react-router-dom";

import { projectIssuesQuery, projectIssuesQueryKey, userStateQuery } from "../../api/queries";
import type { IssueSummary, UserState } from "../../api/types";
import { AttentionBadge } from "../../components/Badge";
import { useOpenedGroups } from "../../components/CappedGroup";
import { Chip } from "../../components/Chip";
import { ControlRow } from "../../components/ControlRow";
import { EmptyState } from "../../components/EmptyState";
import {
  causedByReader,
  pressOfWrite,
  useFocusLossOwner,
  type WritePress,
} from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { MultiSelect } from "../../components/MultiSelect";
import { Pill, StatusPill } from "../../components/Pill";
import { useNestedPanels } from "../../components/useNestedPanels";
import { copyText } from "../../lib/clipboard";
import { firstLoadTrigger, startFirstLoad } from "../../lib/first-load";
import { usePageAddress } from "../../lib/page-address";
import {
  cardHoverBorder,
  selectedCardBorder,
  textMutedOnCanvas,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  card,
  focusVisibleRing,
  linkHoverText,
  linkText,
  surfaceMutedBg,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { whatScrolls, whereTheReaderIs } from "../doc/readers-place";
import { ClaimChip } from "../issue/ClaimChip";
import { issuePriority } from "../issue/issue-priority";
import { PRIORITY_TRIGGER_SELECTOR, PriorityControl } from "../issue/PriorityControl";
import { ProgressChips } from "../issue/ProgressChips";
import { ParentStatusDialog } from "../issue/parent-status/ParentStatusDialog";
import { UnreachableRouteMarker } from "../issue/RouteReach";
import { buildIssuePath } from "../refs/page-routes";
import { closeRefPreview } from "../refs/RefPreview";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { buildDispatchReference } from "../refs/routes";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { closestMatching, focusOnDocument } from "../shell/roving";
import { useUserPreference } from "../shell/userPreference";
import { pressStillReaders } from "../writes/write-store";
import {
  announceMove,
  type BoardFocus,
  focusTarget,
  keyboardMove,
  type MoveDirection,
  type RoveKey,
} from "./board-keys";
import {
  type BoardColumn,
  type BoardLane,
  dropTarget,
  groupIssuesByLane,
  groupIssuesByStatus,
  type IssueStatus,
  laneColumnId,
  laneDropTarget,
  laneFromKey,
  laneKey,
  laneLabel,
  type PriorityLane,
  statusLabel,
} from "./board-model";
import { useBoardMoves } from "./board-moves";
import { CollapsedColumn } from "./CollapsedColumn";
import { IssueFlagChips, UnclaimedUnchecked } from "./IssueFlags";
import { useIssueFilters } from "./issue-filters";
import { LabelsGroup, OpenedLabelsContext } from "./LabelsGroup";
import { issueIsUnread, UnreadDot } from "./UnreadDot";

const boardCollisionDetection: CollisionDetection = (args) => {
  const pointerCollisions = pointerWithin(args);
  return pointerCollisions.length > 0 ? pointerCollisions : closestCorners(args);
};

const CARD_SELECTOR = "[data-board-card]";
/** A card's title link, which the open keys follow: the card holds other links (a claim's
 *  agent), so "the first link" is not the issue's. */
const ISSUE_LINK = "[data-issue-link]";
const COLUMN_SELECTOR = "[data-board-column]";

/** The focus ring every board focus target draws: cards, columns and rails alike. */
const boardFocusRing = `outline-none focus-visible:ring-2 ${focusVisibleRing}`;

function cardAround(node: Element | null): HTMLElement | null {
  return closestMatching(node, CARD_SELECTOR);
}

function columnAround(node: Element | null): HTMLElement | null {
  return closestMatching(node, COLUMN_SELECTOR);
}

/**
 * The whole card is the drag activator: press and move 8 px (mouse) or hold 150 ms (touch)
 * anywhere on it to lift it, so a plain click on the title still follows the link and a
 * vertical swipe still scrolls. Mouse and touch are separate sensors on purpose: a pointer
 * sensor would also see a finger's first pointermove and lift the card for an instant before
 * the browser's pan cancels it. The keyboard never lifts a card: the board's registry rows
 * (`j`/`k`/`h`/`l` rove focus, `Shift+J/K/H/L` move through `moveCard`) are the accessible path,
 * so the card is `tabIndex={-1}` - reached by those keys, not by Tab - and `data-board-card`
 * names it for them. dnd-kit's default drag attributes would make the card a `button`; it stays
 * an `article` so nothing interactive is nested in a control.
 *
 * Under its key and title, the card's row has these groups, in this order: Unread (the dot),
 * Priority, Claim, Progress (its task and child counts, together), Route (the mark of a route
 * nobody holds), Labels (the first ten, then "+N" for the rest, wrapping inside their own box)
 * and Asks (the open-asks count). Each is one flex item, so a card too narrow for them moves the
 * last group that does not fit to the next line whole. Which cards' labels the reader opened is
 * the board's (`OpenedLabelsContext`), so a card drawn again in another column keeps them open.
 */
function IssueCard({
  firstScreen,
  issue,
  unread,
}: {
  /** Its column's first card: the first paint of a column's first card, empty body or rail is
   *  the Board's first screen (`lib/first-load.ts`), and every column draws in one commit. */
  firstScreen: boolean;
  issue: IssueSummary;
  unread: boolean;
}): ReactNode {
  const {
    attributes,
    isDragging,
    listeners,
    setActivatorNodeRef,
    setNodeRef,
    transform,
    transition,
  } = useSortable({
    attributes: { role: "article", roleDescription: "card", tabIndex: -1 },
    id: issue.key,
  });
  const setCardRef = useCallback(
    (node: HTMLElement | null) => {
      setNodeRef(node);
      setActivatorNodeRef(node);
    },
    [setActivatorNodeRef, setNodeRef]
  );
  const style: CSSProperties = {
    transform:
      transform === null ? undefined : `translate3d(${transform.x}px, ${transform.y}px, 0)`,
    transition,
  };

  // `relative` is load-bearing: a marker's `sr-only` words (`UnreachableRouteMarker`) are
  // absolutely positioned, and without a positioned ancestor inside the lane's scroll box their
  // containing block is the page, so a card far along the lanes widened the page past the
  // viewport instead of being clipped by its lane.
  return (
    <article
      aria-label={`${issue.key} ${issue.title}`}
      className={`relative cursor-grab rounded-xl border p-3 ${card} ${cardHoverBorder} ${boardFocusRing} ${
        isDragging ? "opacity-50" : ""
      }`}
      data-board-card={issue.key}
      ref={setCardRef}
      style={style}
      {...attributes}
      {...listeners}
    >
      {/* Below 1280 px, where a pointer of the device is coarse, the 44 px touch rule in
          `styles.css` makes the link `inline-flex` with centred items. The key and title are
          stacked and start-aligned explicitly and bounded to the card, so even an unbroken
          title wraps inside the card rather than past it. */}
      <Link
        className={`flex max-w-full flex-col text-sm ${linkText} ${linkHoverText}`}
        data-issue-link
        to={buildIssuePath({ key: issue.key, kind: "issue" })}
        {...referenceTriggerProps({ key: issue.key, kind: "issue" })}
      >
        <span
          className="max-w-full self-start font-semibold [overflow-wrap:anywhere]"
          {...{ elementtiming: firstScreen ? "board-card" : undefined }}
        >
          {issue.key}
        </span>
        <span
          className={`mt-1 max-w-full self-start [overflow-wrap:anywhere] ${textPrimaryOnSurface}`}
        >
          {issue.title}
        </span>
      </Link>
      <div className="mt-3 flex flex-wrap items-center gap-2">
        {unread ? <UnreadDot /> : null}
        <PriorityControl
          disabled={issue.status === "done"}
          issueKey={issue.key}
          priority={issuePriority(issue)}
        />
        <ClaimChip claim={issue.claim} />
        <span className="flex flex-wrap items-center gap-2 empty:hidden">
          <ProgressChips progress={issue.progress} />
        </span>
        <UnreachableRouteMarker issue={issue} />
        <LabelsGroup
          className="flex min-w-0 max-w-full flex-wrap items-center gap-2"
          issue={issue}
        />
        {issue.open_asks === 0 ? null : (
          <span title={`${issue.open_asks} open asks`}>
            <AttentionBadge count={issue.open_asks} />
          </span>
        )}
      </div>
    </article>
  );
}

/**
 * One lifecycle column: the `status:<s>` droppable (`lane:<l>|status:<s>` inside a swimlane).
 * Every column stretches to the board's height, so a card can be dropped anywhere in a column's
 * body - below its last card, or into an empty column whose header has scrolled out of view on
 * a phone - not only on the header.
 */
const BoardColumnView = memo(function BoardColumnView({
  column,
  lane,
  userState,
}: {
  column: BoardColumn;
  /** The swimlane this column sits inside, when it does; the flat board omits it. */
  lane?: PriorityLane;
  userState: UserState | undefined;
}): ReactNode {
  const { isOver, setNodeRef } = useDroppable({
    id: lane === undefined ? `status:${column.status}` : laneColumnId(column.status, lane),
  });

  return (
    <section
      aria-label={statusLabel(column.status)}
      className={`w-72 shrink-0 snap-start ${boardFocusRing}`}
      data-board-column={column.status}
      data-board-lane={lane === undefined ? undefined : laneKey(lane)}
      ref={setNodeRef}
      tabIndex={-1}
    >
      <header
        className={`min-h-[52px] rounded-xl border px-3 py-2 ${isOver ? selectedCardBorder : borderDefault} ${surfaceMutedBg}`}
        data-testid="board-column-header"
      >
        <div
          className={`flex items-center justify-between gap-2 text-base font-semibold ${textPrimaryOnSurface}`}
        >
          <StatusPill>{statusLabel(column.status)}</StatusPill>
          <Pill>{column.issues.length}</Pill>
        </div>
      </header>
      {column.issues.length === 0 ? (
        // An empty column rendered as a bare header: the board lost its shape wherever a
        // status had no work, and the droppable - which is the whole section - was 52 px tall.
        // A dashed body keeps the column's width and its drop area visible.
        <div
          className={`mt-3 min-h-40 rounded-xl border border-dashed px-3 py-6 text-center text-xs ${textMutedOnCanvas} ${
            isOver ? selectedCardBorder : borderStrong
          }`}
          {...{ elementtiming: "board-empty" }}
        >
          Nothing here
        </div>
      ) : (
        <SortableContext
          items={column.issues.map((issue) => issue.key)}
          strategy={verticalListSortingStrategy}
        >
          <div className="mt-3 space-y-3">
            {column.issues.map((issue, index) => (
              <IssueCard
                firstScreen={index === 0}
                issue={issue}
                key={issue.key}
                unread={issueIsUnread(issue, userState?.[issue.key]?.last_read_seq ?? 0)}
              />
            ))}
          </div>
        </SortableContext>
      )}
    </section>
  );
});

/**
 * One swimlane: a heading naming the priority band and its issue count, then the same
 * horizontally scrolling row of nine lifecycle columns a flat board renders - each column's
 * droppable id scoped to this lane (`laneColumnId`) so a card dropped in it takes on the lane's
 * priority along with its status.
 */
const BoardLaneRow = memo(function BoardLaneRow({
  boardLane,
  dragging,
  isCollapsed,
  userState,
}: {
  boardLane: BoardLane;
  dragging: boolean;
  isCollapsed: (status: IssueStatus) => boolean;
  userState: UserState | undefined;
}): ReactNode {
  const count = boardLane.columns.reduce((total, column) => total + column.issues.length, 0);
  const drawsCard = boardLane.columns.some(
    (column) => column.issues.length > 0 && !isCollapsed(column.status)
  );
  return (
    <section aria-label={`${laneLabel(boardLane.lane)} lane`}>
      <h2
        className={`mb-2 flex items-center gap-2 text-xs font-semibold uppercase tracking-wide ${textSecondaryOnSurface}`}
      >
        {laneLabel(boardLane.lane)}
        <Pill>{count}</Pill>
      </h2>
      {/* biome-ignore lint/a11y/useAriaPropsSupportedByRole: aria-label is given only with role="group", while the lane draws no card and keeps its Tab stop */}
      <div
        aria-label={drawsCard ? undefined : `${laneLabel(boardLane.lane)} lane columns`}
        className={`overflow-x-auto pb-3 ${dragging ? "" : "snap-x snap-mandatory"}`}
        data-layout-scroll="board"
        data-testid="board-lane-scroll-container"
        role={drawsCard ? undefined : "group"}
        // Firefox makes a box that scrolls and holds controls a Tab stop of its own, which
        // Chromium and WebKit do not: -1 takes that stop away while the lane draws a card, whose
        // link still takes the focus by Tab and is scrolled into view. A collapsed rail draws no
        // card. A lane that draws none keeps the browser's default, so a reader can still reach it
        // and scroll it by keys: the board's `j`/`k`/`h`/`l` keys rove within one lane and never
        // into another. That stop is a named group, never a stop that reads as nothing.
        tabIndex={drawsCard ? -1 : undefined}
      >
        <div className="flex w-max items-stretch gap-4">
          {boardLane.columns.map((column) =>
            isCollapsed(column.status) ? (
              <CollapsedColumn column={column} key={column.status} lane={boardLane.lane} />
            ) : (
              <BoardColumnView
                column={column}
                key={column.status}
                lane={boardLane.lane}
                userState={userState}
              />
            )
          )}
        </div>
      </div>
    </section>
  );
});

/**
 * Draws nothing. While the rule's question is open, `tookFocusFrom` holds the element the question
 * took the focus from as it opened, which the question gives the focus back to as it closes
 * (`useDialog`). Once the question has closed, it holds `null`. The board draws this just before
 * the question, in one fragment with it. A commit runs the layout effects of siblings in their
 * order, so this effect reads the focus before the question's own effect takes it. A development
 * build's StrictMode runs the effects of a new subtree a second time, the whole fragment at once:
 * the question has given the focus back by then, so the second read finds the same element.
 */
function QuestionOpening({ tookFocusFrom }: { tookFocusFrom: RefObject<Element | null> }): null {
  useLayoutEffect(() => {
    tookFocusFrom.current = document.activeElement;
    return () => {
      tookFocusFrom.current = null;
    };
  }, [tookFocusFrom]);
  return null;
}

/**
 * A project's issues as a board. Its groups, top to bottom: Controls (the board's control row:
 * its search, its Filter and the chips of what narrows it, `ControlRow`), Refusal (a move the
 * server refused, while there is one), then Board - the status columns side by side, or, with
 * `lanes`, one `BoardLaneRow` per priority band, each its heading over its columns - or, with no
 * issue, the empty state. Where a moved card landed is said to screen readers only, and the
 * question a move asks opens over the page. Board is the layout rule's board exception: the
 * columns stay side by side at every width and scroll sideways inside their own box
 * (`data-layout-scroll="board"`), never the page. Each card wraps its own groups (`IssueCard`).
 * Which cards' labels the reader opened is the board's (`OpenedLabelsContext`), held for as long
 * as the board is mounted.
 */
export function IssueBoard({
  openedBy,
  project,
  showEdges = false,
  lanes = false,
}: {
  /** The time of the press that opened the Board from the List on this page, by its button or
   *  `v` (`pressNow`): it moved the view without moving the address, so the Board's first load
   *  starts at it where no load has started since. A Board the page opened on starts at the
   *  navigation, or at a press that moved the page to its address (`firstLoadTrigger`). */
  openedBy?: number;
  project: string;
  /** Render Icebox and Done as full columns instead of collapsed rails. */
  showEdges?: boolean;
  /** Group the board into swimlanes by priority - rows across the nine status columns, one band
   *  per priority plus one for no priority - rank still ordering cards within a lane+column
   *  cell. */
  lanes?: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
  const openedLabels = useOpenedGroups();
  // Every issue of the project, whatever the labels pick: the issues the Unclaimed filter judges
  // are among them, so the filters name each one's claim holder.
  const allIssues = useQuery(projectIssuesQuery(project, []));
  const filters = useIssueFilters(allIssues.data);
  const { activeFilterCount, activeFilters, labels, matches, setLabels } = filters;
  // The same query-key pair the List keeps: the plain project list, or the server-filtered
  // list while labels are active - shared keys, shared caches.
  const queryKey = projectIssuesQueryKey(project, labels);
  const labelledIssues = useQuery({
    ...projectIssuesQuery(project, labels),
    enabled: labels.length > 0,
  });
  const issues = labels.length === 0 ? allIssues : labelledIssues;
  const userState = useQuery(userStateQuery());
  const availableLabels = useMemo(
    () =>
      [...new Set((allIssues.data ?? []).flatMap((issue) => issue.labels ?? []))].sort(
        (left, right) => left.localeCompare(right)
      ),
    [allIssues.data]
  );
  const noIdentityFiltersExpanded = labels.length > 0;
  // The saved preference is the only owner of the panel's open state: the Board reads it when it
  // mounts, when the signed-in identity resolves and when another browser tab stores it, never
  // because the filter count moved. Arriving from another page, another of the project's tabs or
  // another project mounts a new board, so the read as it mounts covers the filters the route
  // brings. On a board that is up the count moves when the reader filters in it, and when Back or
  // Forward crosses entries of the Issues tab. A re-read as the count moves would close the panel
  // the moment the last filter goes (clearing the search box), taking the control being typed in
  // with it, or open or close it against the reader's choice on the others, while its trigger and
  // chips already show every filter. So it stays as they left it until they close it, another
  // browser tab of theirs opens or closes it, or they leave the project or its Issues tab.
  const [filtersExpanded, setFiltersExpanded] = useUserPreference(
    "project.issue-filters",
    (stored) => activeFilterCount > 0 && stored !== "collapsed",
    (open) => (open ? "expanded" : "collapsed"),
    { failed: noIdentityFiltersExpanded, pending: noIdentityFiltersExpanded }
  );
  const filterPanel = useNestedPanels<"labels">(filtersExpanded);
  // Whether the panel stands open because the reader pressed it open. A panel the stored choice
  // opens - as the Board mounts, or as the signed-in identity resolves - moves no focus into
  // itself, so the focus starts where the page starts and the reader is not put in a panel they
  // did not open.
  const [pressedOpen, setPressedOpen] = useState(false);
  /** The reader's own open or close of the panel - the trigger's press either way, Escape, Tab
   *  past either end, a press outside it that closes it - which is the one thing that writes the
   *  stored choice, and only when it changes what the panel shows. A press while the panel is
   *  shut, a chip's removal while it is shut or from the keyboard beside a panel the stored
   *  choice opened, and the choice read again on a new identity write nothing. A pointer press on
   *  a chip while the panel is open is a press outside it - the chips sit in the control row, and
   *  the panel is portalled over the page - so it closes the panel and writes that close, as any
   *  press outside it does. */
  const openFilterPanel = (open: boolean) => {
    setPressedOpen(open);
    if (open !== filtersExpanded) setFiltersExpanded(open);
  };
  /** The control row's client-side filters against this viewer's read state: what the board renders,
   *  what drop indices count, and what the PATCH names as neighbours. */
  const isVisible = useCallback(
    (issue: IssueSummary) => matches(issue, userState.data?.[issue.key]?.last_read_seq ?? 0),
    [matches, userState.data]
  );
  const { error, moveCard, moveCardToLane, question } = useBoardMoves(project, labels, isVisible);
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 5 } })
  );
  // While a card is in flight the scroller must not snap: dnd-kit auto-scrolls the board when
  // the pointer nears an edge, and with mandatory snapping every scroll tick jumps a whole
  // column, so one drag near the edge flies to the far end. Snapping is for finger swipes at
  // rest, so it is switched off from lift to drop.
  const [dragging, setDragging] = useState(false);
  // The click that trails a drop (mouseup or touchend on the card) is stopped by dnd-kit before
  // React sees it, which is enough for buttons but not for the title link: the browser's own
  // navigation still runs and reloads the app on the issue page. The drop itself marks that
  // click as the drag's, rather than a window of milliseconds after it: the browser fires the
  // click in the gesture that was dropped, however long a busy main thread takes to deliver it,
  // and a window that has lapsed by then lets the drop navigate away from the board. The mark is
  // spent by the first click after the drop, and the press that begins the next gesture - of a
  // pointer or of a key, since `o` and Enter open the focused card by clicking its link - drops
  // it, so a drop that draws no click of its own (a touch drag, a drag the browser cancels)
  // never swallows a later one. Only the board's own clicks are cancelled - a link elsewhere on
  // the page must keep working meanwhile.
  const boardRef = useRef<HTMLElement>(null);
  const clickBelongsToDrop = useRef(false);
  const { pathname } = usePageAddress();
  const pushed = useNavigationType() === NavigationType.Push;
  // biome-ignore lint/correctness/useExhaustiveDependencies: the Board's mount is the trigger (`ProjectPage` keys it by its project); its lanes, opening press and address are read as they stand
  useEffect(
    () =>
      startFirstLoad(
        { kind: "board", lanes, project },
        firstLoadTrigger(pathname, { opening: openedBy, pushed })
      ),
    []
  );
  useEffect(() => {
    // `capture: true` on `window` is load-bearing, not decoration: the keymap listens for keys on
    // window's bubble phase (`shell/KeymapProvider.tsx`), and `o` and Enter open the focused card
    // by clicking its link, so this has to have dropped the mark before that key is acted on. In
    // the bubble phase it would run after the click it is meant to let through.
    const forgetDrop = () => {
      clickBelongsToDrop.current = false;
    };
    const cancelTrailingClick = (event: MouseEvent) => {
      if (!clickBelongsToDrop.current) {
        return;
      }
      clickBelongsToDrop.current = false;
      if (event.target instanceof Node && boardRef.current?.contains(event.target)) {
        event.preventDefault();
      }
    };
    window.addEventListener("keydown", forgetDrop, { capture: true });
    window.addEventListener("pointerdown", forgetDrop, { capture: true });
    window.addEventListener("click", cancelTrailingClick, { capture: true });
    return () => {
      window.removeEventListener("keydown", forgetDrop, { capture: true });
      window.removeEventListener("pointerdown", forgetDrop, { capture: true });
      window.removeEventListener("click", cancelTrailingClick, { capture: true });
    };
  }, []);
  // The title link is both the hover-card trigger and part of the whole-card drag activator, and
  // the click that would dismiss an open card after the drop is the one swallowed above - so a
  // lift closes the card (open or still pending) itself. The lift marks the gesture's click as
  // well as the drop does: dnd-kit builds its drop event from a lift React has committed, so a
  // flick fast enough to release before that commit - which a stalled main thread makes of any
  // flick - ends with no drop event at all, and the mark has to be there already.
  const liftCard = () => {
    clickBelongsToDrop.current = true;
    closeRefPreview();
    setDragging(true);
  };
  const landCard = () => {
    clickBelongsToDrop.current = true;
    setDragging(false);
  };
  const columns = useMemo(
    () => (issues.data === undefined ? [] : groupIssuesByStatus(issues.data.filter(isVisible))),
    [issues.data, isVisible]
  );
  const boardLanes = useMemo(
    () =>
      !lanes || issues.data === undefined ? [] : groupIssuesByLane(issues.data.filter(isVisible)),
    [lanes, issues.data, isVisible]
  );
  const onDragEnd = ({ active, over }: DragEndEvent) => {
    landCard();
    const current = queryClient.getQueryData<IssueSummary[]>(queryKey);
    if (over === null || current === undefined) {
      return;
    }
    const key = String(active.id);
    // Indices count the rendered - visible - cards, so a move sends visible neighbours.
    const visible = current.filter(isVisible);
    if (lanes) {
      const target = laneDropTarget(visible, key, String(over.id));
      if (target !== undefined) {
        moveWithFocus(key, target, target.lane, "drag");
      }
      return;
    }
    const target = dropTarget(visible, key, String(over.id));
    if (target !== undefined) {
      moveWithFocus(key, target, undefined, "drag");
    }
  };
  /** Icebox and Done are rails - no cards to focus, still a move target - while the edges are
   *  hidden. The render below and the roving keys read the same rule. Memoised so a toggle
   *  that does not change `showEdges` leaves `BoardLaneRow`'s memo intact. */
  const isCollapsed = useCallback(
    (status: IssueStatus) => !showEdges && (status === "icebox" || status === "done"),
    [showEdges]
  );
  // One `aria-live` sentence per keyboard move; `moveFocus` is the claim that keeps the focus
  // with the card a move works on, for as long as that move draws it. A move draws its
  // card more than once: where it places it, where a refusal puts it back where the page last
  // read it, where a choice of the rule's question places it again, and where the read that
  // follows answers. Each of those draws takes the card's node away and makes another (a status
  // move draws the card under another column; a card moved into a collapsed cell is drawn as no
  // node at all, and the focus lands on the rail), so one hand-off is not enough: the claim
  // lives on and each draw hands the focus to where the card stands then.
  //
  // A move claims the focus as it places the card (its listener's `placed`), while the focus
  // then stands in the card the press moved - on the card itself, or on a control inside it,
  // such as the card's link that a Tab reaches while the move's dry run is out - or where the
  // rule's question took the focus from that card or from a control inside it
  // (`questionTookFocusFrom`, given back as the question closes). So a move that ends without
  // placing its card takes no focus, and nor does one where the reader has moved the focus out
  // of the card by then: a key to another card, a Tab out of the card, a click, or a click on a
  // blank spot that leaves the focus on the body.
  //
  // `held` is the element the board last gave the focus to for this move: the card, the control
  // inside it the claim started on, or the rail. The effect runs on the board's draws - a new
  // `columns` or `boardLanes`, or Icebox and Done turned into rails or columns, which another
  // tab's toggle does while the focus stays here - and as the reads of the project's issues end,
  // not on every render: the announcement's own render comes first, before the query observer
  // has notified, and would focus the doomed node. It moves the focus while it still stands on
  // `held`, or on the body where `held` went away with the card, and then holds the node it
  // moved it to. A focus the reader puts anywhere else ends the claim, since neither test holds
  // again. That focus asks for no scroll (`preventScroll`) where the window, or the card's own
  // sideways box (`data-layout-scroll="board"`), moved by more than 1 px between the press and
  // the move's placing of the card - the reader scrolled while the dry run was out - so they
  // stay where they scrolled; else it scrolls as the browser's own focus does, which brings a
  // card moved into a column outside the box's view into it, as `h` and `l` do. The focus a
  // refusal gives back asks for no scroll where the reader scrolled at any time the move was
  // out: before its placing, or since the board last gave the card the focus, whose own scroll
  // is not theirs.
  const [announcement, setAnnouncement] = useState("");
  const moveFocus = useRef<{
    key: string;
    held: Element;
    scrolled: boolean;
    /** Where the boxes a focus on the card can scroll stand (`where`) as the board last gave the
     *  card the focus, or as the move claimed it: a refusal reads the reader's scroll from there. */
    at: readonly number[];
    /** Reads where those boxes stand now. */
    where: () => number[];
    /** The press that claimed the focus: the move ends its own claim and no later one's. */
    press: object;
    /** Whether the move has ended: the draw of its last read, or that read's end where it draws
     *  nothing, is the claim's last. */
    ended: boolean;
  } | null>(null);
  /** The card's Priority trigger that took the focus last, with its card's key. A pick from its
   *  list that moves the card to another lane draws another copy of the trigger there, and the
   *  reader's pick (`causedByReader`, armed at the pick by `MultiSelect`) hands the focus to that
   *  copy (`readPriorityLoss`). */
  const focusedPriority = useRef<{ element: Element; key: string } | null>(null);
  /** The press whose pick last handed the focus to a copy of a card's trigger, with that card's
   *  key: a later draw of the same pick - the read after a pick that may have been made, or its
   *  put-back - takes that copy away in turn, and the copy is no place of that press's. */
  const priorityPick = useRef<{ key: string; press: WritePress } | null>(null);
  /** The key of the card the latest move's press moved. An earlier move of another card,
   *  answered after it, takes no focus, since the focus belongs to the card the reader pressed
   *  last; an earlier move of that same card still does. */
  const lastPressedKey = useRef<string | null>(null);
  /** The element the rule's question took the focus from as it opened, while the question is
   *  open, else `null` (`QuestionOpening`). */
  const questionTookFocusFrom = useRef<Element | null>(null);
  const boardNode = (selector: string) => boardRef.current?.querySelector<HTMLElement>(selector);
  /** Every read of the project's issues: the board's own list, and the labelled one's. */
  const projectReads = { queryKey: projectIssuesQueryKey(project, []) };
  /** How many of those reads are out. The end of the last one ends the claim of a move whose
   *  last read drew nothing new. */
  const readsOut = useIsFetching(projectReads);
  /** The list the board drew last, as the hand-off read it at that draw. A list in the cache that
   *  is not this one is a draw still to come: the app tells React of a cache write a task after
   *  it (`oneTaskNotifications`), after the move's promise has settled. */
  const drawnList = useRef<readonly IssueSummary[] | undefined>(undefined);
  /** The `data-board-column` selector for `status`, scoped to `laneId` (`null` outside a
   *  swimlane). */
  const laneColumnSelector = (status: IssueStatus, laneId: string | null): string =>
    laneId === null
      ? `[data-board-column="${status}"]`
      : `[data-board-column="${status}"][data-board-lane="${laneId}"]`;
  const readPriorityLoss = (): boolean => {
    const lost = focusedPriority.current;
    if (lost === null || lost.element.isConnected || !focusOnDocument()) return false;
    const pick = priorityPick.current;
    const samePick = pick?.key === lost.key && pressStillReaders(pick.press);
    if (!causedByReader(lost.element) && !samePick) return false;
    if (!samePick) priorityPick.current = { key: lost.key, press: pressOfWrite() };
    focusedPriority.current = null;
    const trigger = boardNode(`[data-board-card="${lost.key}"]`)?.querySelector<HTMLElement>(
      PRIORITY_TRIGGER_SELECTOR
    );
    if (trigger == null) return false;
    trigger.focus();
    return document.activeElement === trigger;
  };
  /** Gives the claimed focus to where the claim's card stands at this draw, and ends the claim
   *  once its move and the read it ends with are over. */
  const readMoveFocusLoss = (): boolean => {
    drawnList.current = issues.data;
    const claim = moveFocus.current;
    if (claim === null) return readPriorityLoss();
    const stands =
      document.activeElement === claim.held || (!claim.held.isConnected && focusOnDocument());
    if (!stands) {
      moveFocus.current = null;
      return readPriorityLoss();
    }
    // A move that has ended draws its card once more with the read it ends with, and that read
    // can answer after the move's own promise has: the claim ends on the first draw with no read
    // of the project's issues out, or as the last of those reads ends where it draws nothing.
    const reading = queryClient.isFetching(projectReads) > 0;
    // The card's own node, else the rail of the collapsed cell the list puts it in now - the
    // cell a placement drew it into, the one a refusal put it back in, or the one a read moved
    // it to - and nothing where the card is in no cell this board draws.
    const now = (queryClient.getQueryData<IssueSummary[]>(queryKey) ?? []).find(
      (issue) => issue.key === claim.key
    );
    const cell = now?.status as IssueStatus | undefined;
    const rail =
      now !== undefined && cell !== undefined && isVisible(now) && isCollapsed(cell)
        ? boardNode(laneColumnSelector(cell, lanes ? laneKey(issuePriority(now).level) : null))
        : undefined;
    const landing = boardNode(`[data-board-card="${claim.key}"]`) ?? rail ?? null;
    if (landing !== null && landing !== document.activeElement) {
      claim.held = landing;
      if (claim.scrolled) landing.focus({ preventScroll: true });
      else landing.focus();
      claim.at = claim.where();
    }
    if (claim.ended && !reading) moveFocus.current = null;
    return landing !== null && document.activeElement === landing;
  };
  useFocusLossOwner(boardRef, readMoveFocusLoss);

  useLayoutEffect(() => {
    readMoveFocusLoss();
  }, [columns, boardLanes, isCollapsed, readsOut]);
  /** The columns `j`/`k`/`h`/`l` and `Shift+J/K/H/L` act on: the swimlane holding the current
   *  focus (by its `data-board-lane` key) while lanes are on, the board's flat columns
   *  otherwise. */
  const focusedLaneColumns = (laneId: string | null): BoardColumn[] =>
    lanes && laneId !== null
      ? (boardLanes.find((entry) => laneKey(entry.lane) === laneId)?.columns ?? [])
      : columns;
  /** The focused card or column's lane key; outside lane mode, or with nothing focused yet,
   *  `null`. With lanes on and nothing focused, the first roving key lands in the first band
   *  (P0) rather than the flat board's cross-lane order. */
  const currentLaneId = (): string | null => {
    const explicit = columnAround(document.activeElement)?.dataset.boardLane;
    if (explicit !== undefined) {
      return explicit;
    }
    return lanes ? laneKey(boardLanes[0]?.lane ?? null) : null;
  };
  /** Where keyboard focus sits on the board right now, or `null` when it is elsewhere. */
  const currentFocus = (): BoardFocus | null => {
    const active = document.activeElement;
    const column = columnAround(active);
    if (column === null) {
      return null;
    }
    const status = column.dataset.boardColumn as IssueStatus;
    const key = cardAround(active)?.dataset.boardCard;
    const index =
      key === undefined
        ? -1
        : (focusedLaneColumns(column.dataset.boardLane ?? null)
            .find((entry) => entry.status === status)
            ?.issues.findIndex((issue) => issue.key === key) ?? -1);
    return { status, index: index === -1 ? null : index };
  };
  const rove = (key: RoveKey) => {
    const laneId = currentLaneId();
    const laneColumns = focusedLaneColumns(laneId);
    const target = focusTarget(laneColumns, isCollapsed, currentFocus(), key);
    const issue =
      target.index === null
        ? undefined
        : laneColumns.find((entry) => entry.status === target.status)?.issues[target.index];
    (issue === undefined
      ? boardNode(laneColumnSelector(target.status, laneId))
      : boardNode(`[data-board-card="${issue.key}"]`)
    )?.focus();
  };
  const move = (direction: MoveDirection) => {
    // The card the press moves: the focus stands on it, or on a control inside it.
    const pressed = cardAround(document.activeElement);
    const key = pressed?.dataset.boardCard;
    if (pressed === null || key === undefined) {
      return;
    }
    const laneId = currentLaneId();
    const laneColumns = focusedLaneColumns(laneId);
    const target = keyboardMove(laneColumns, key, direction);
    if (target === undefined) {
      return;
    }
    moveWithFocus(key, target, laneId === null ? undefined : laneFromKey(laneId), "keys");
  };
  function moveWithFocus(
    key: string,
    target: { status: IssueStatus; insertionIndex: number },
    lane: PriorityLane | undefined,
    madeBy: "drag" | "keys"
  ): void {
    const pressed = boardNode(`[data-board-card="${key}"]`);
    /** This press. Its claim carries it, so this move reads and ends its own claim alone: the
     *  reader can press again while this move is unanswered, on another card, whose press takes
     *  the focus over at once, or on this one, whose move takes the claim over as it places the
     *  card. */
    const press = {};
    lastPressedKey.current = key;
    if (moveFocus.current?.key !== key) moveFocus.current = null;
    // Where the box that scrolls the board up and down (`whatScrolls`, the page itself on the
    // board's page), the window across and the card's own sideways box (the board's, or its
    // swimlane's) stand, the only boxes a focus on the card can scroll: read as the press is
    // handled, again as the move places the card (`moveFocus`), and as a refusal puts it back.
    const scrollBox = pressed?.closest('[data-layout-scroll="board"]');
    const scroller = pressed == null ? null : whatScrolls(pressed);
    const where = () => [window.scrollX, whereTheReaderIs(scroller), scrollBox?.scrollLeft ?? 0];
    const pressedAt = where();
    /** Whether any of those boxes moved by more than 1 px since they stood at `at`. */
    const movedSince = (at: readonly number[]) =>
      where().some((now, index) => Math.abs(now - (at[index] ?? now)) > 1);
    // The move tells `placed` once it has placed the card in the cache: in the call itself,
    // before its request goes out, or, for a move the rule's question checks first, after the
    // dry run or a choice of the question; and it tells `restored` as a refusal puts the card
    // back. So the announcement reads the optimistic position - the one the user sees - and,
    // after a choice, each other issue it moved is already in its cell, so the count holds
    // them. A move that ends without placing the card (kept, cancelled or refused) says nothing
    // and takes no focus.
    /** Whether `node` stands in the card this press moved, read by the card's key rather than by
     *  the node the press stood on: each draw of the card gives it a node of its own. */
    const inTheCard = (node: Element | null) =>
      node !== null && cardAround(node)?.dataset.boardCard === key;
    /** This press's claim, while it is the one the board holds; `null` once a later press has
     *  taken the focus over. */
    const claim = () => (moveFocus.current?.press === press ? moveFocus.current : null);
    /** Whether the focus stands where this move put it: in its card, or on the rail that a card
     *  drawn into a collapsed cell leaves it on. */
    const ours = (node: Element | null): node is Element =>
      inTheCard(node) || (node !== null && node === claim()?.held);
    /** Claims the focus for this move's card, standing now on `held` (`moveFocus`). */
    const claimFocus = (held: Element, scrolled: boolean) => {
      moveFocus.current = { at: where(), ended: false, held, key, press, scrolled, where };
    };
    /** Says where the card stands now - its position and count in the visible cell, the one the
     *  user sees, or nothing while it is not in that cell - and, while the focus stands where
     *  this move put it, claims the focus for the card (`moveFocus`). */
    const placed = () => {
      // dnd-kit announces a drag itself; a move made from the keys is said here.
      if (madeBy === "keys") {
        const column = (queryClient.getQueryData<IssueSummary[]>(queryKey) ?? []).filter(
          (issue) =>
            issue.status === target.status &&
            isVisible(issue) &&
            (lane === undefined || issuePriority(issue).level === lane)
        );
        const position = column.findIndex((issue) => issue.key === key);
        if (position !== -1) {
          setAnnouncement(announceMove(key, target.status, position + 1, column.length));
        }
      }
      // Read now, before the query observer notifies the board: the draw that follows takes the
      // focus off the press's card, so after it a focus on the body cannot tell that draw from a
      // reader's click. A choice of the question places the card while the question is still
      // open, so `questionTookFocusFrom` still holds what the question took the focus from.
      const active = document.activeElement;
      const stood = ours(active) ? active : questionTookFocusFrom.current;
      if (lastPressedKey.current === key && ours(stood)) {
        claimFocus(stood, movedSince(pressedAt));
      }
    };
    /** A refusal puts the placed card back where the page last read it, and the focus goes with
     *  it while it still stands where this move put it. A focus the reader has moved elsewhere
     *  ends the claim here: this is the last moment it can be told from the focus the card
     *  leaves on the body as it goes. That focus asks for no scroll where the reader scrolled
     *  while the move was out. */
    const restored = () => {
      if (lastPressedKey.current !== key) return;
      const active = document.activeElement;
      const own = claim();
      if (!ours(active)) {
        if (own !== null) moveFocus.current = null;
        return;
      }
      claimFocus(active, (own?.scrolled ?? false) || movedSince(own?.at ?? pressedAt));
    };
    const listener = { placed, restored };
    const moved =
      lanes && lane !== undefined
        ? moveCardToLane(key, target.status, lane, target.insertionIndex, listener)
        : moveCard(key, target.status, target.insertionIndex, listener);
    // A claim that outlived its move would take the focus to this card at a draw of someone
    // else's making. So the claim ends as the move does, unless a draw of the move is still to
    // come: the read it ends with is still out, or the cache holds a list the board has not drawn
    // yet. That draw, or the read's end where it draws nothing, is then the claim's last.
    void moved.finally(() => {
      const own = claim();
      if (own === null) return;
      const drawOwed =
        queryClient.isFetching(projectReads) > 0 ||
        queryClient.getQueryData(queryKey) !== drawnList.current;
      if (drawOwed) own.ended = true;
      else moveFocus.current = null;
    });
  }
  const focusedCard = () => cardAround(document.activeElement) !== null;
  /** Copies the focused card's key or `dispatch://` reference and announces which. */
  const copyFocusedCard = (form: "key" | "reference") => {
    const key = cardAround(document.activeElement)?.dataset.boardCard;
    if (key === undefined) {
      return;
    }
    const text = form === "key" ? key : buildDispatchReference({ key, kind: "issue" });
    void copyText(text).then((copied) =>
      setAnnouncement(copied ? `Copied ${text}` : `Copy failed - ${text}`)
    );
  };
  const focusedBoardNode = () =>
    document.activeElement?.matches(`${CARD_SELECTOR}, ${COLUMN_SELECTOR}`) === true;
  useKeymapScope("board");
  useKeymap("board", [
    // Movement is what the arrow keys are for; a palette row that moves the cursor helps nobody.
    {
      effect: "moves the reader",
      id: "next",
      keys: "j",
      label: "Next card",
      palette: false,
      run: () => rove("j"),
    },
    {
      effect: "moves the reader",
      id: "previous",
      keys: "k",
      label: "Previous card",
      palette: false,
      run: () => rove("k"),
    },
    {
      effect: "moves the reader",
      id: "column",
      keys: "l",
      label: "Next column",
      palette: false,
      run: () => rove("l"),
    },
    {
      effect: "moves the reader",
      id: "previous-column",
      keys: "h",
      label: "Previous column",
      palette: false,
      run: () => rove("h"),
    },
    {
      effect: "moves the reader",
      id: "arrows-vertical",
      keys: ["ArrowDown", "ArrowUp"],
      label: "Next / previous card while one is focused",
      run: (event) => rove(event.key === "ArrowDown" ? "j" : "k"),
      when: focusedBoardNode,
    },
    {
      effect: "moves the reader",
      id: "arrows-horizontal",
      keys: ["ArrowRight", "ArrowLeft"],
      label: "Next / previous column while one is focused",
      run: (event) => rove(event.key === "ArrowRight" ? "l" : "h"),
      when: focusedBoardNode,
    },
    {
      // The card goes to its new place, and the focus on it with it.
      effect: "moves the reader",
      id: "move-down",
      keys: "Shift+J",
      label: "Move card down",
      run: () => move("down"),
      when: focusedCard,
    },
    {
      effect: "moves the reader",
      id: "move-up",
      keys: "Shift+K",
      label: "Move card up",
      run: () => move("up"),
      when: focusedCard,
    },
    {
      effect: "moves the reader",
      id: "move-next",
      keys: "Shift+L",
      label: "Move card to the next status",
      run: () => move("next"),
      when: focusedCard,
    },
    {
      effect: "moves the reader",
      id: "move-previous",
      keys: "Shift+H",
      label: "Move card to the previous status",
      run: () => move("prev"),
      when: focusedCard,
    },
    {
      effect: "moves the reader",
      id: "open",
      keys: "o",
      label: "Open issue",
      run: () =>
        cardAround(document.activeElement)?.querySelector<HTMLElement>(ISSUE_LINK)?.click(),
      when: focusedCard,
    },
    {
      // Only from the card itself: Enter on the title link is the browser's own navigation. Out of
      // the palette, where `open` above is already the row for the same action.
      effect: "moves the reader",
      id: "open-enter",
      keys: "Enter",
      label: "Open the focused card's issue",
      palette: false,
      run: () =>
        cardAround(document.activeElement)?.querySelector<HTMLElement>(ISSUE_LINK)?.click(),
      when: () => document.activeElement?.matches(CARD_SELECTOR) === true,
    },
    {
      effect: "moves the reader",
      id: "priority",
      keys: "p",
      label: "Focus the card's priority",
      run: () =>
        cardAround(document.activeElement)
          ?.querySelector<HTMLElement>(PRIORITY_TRIGGER_SELECTOR)
          ?.focus(),
      when: focusedCard,
    },
    {
      // Copies the reference and moves nobody, as `copy-key` copies the key.
      effect: "moves nothing",
      id: "copy-ref",
      keys: "y",
      label: "Copy the card's issue reference",
      run: () => copyFocusedCard("reference"),
      when: focusedCard,
    },
    {
      effect: "moves nothing",
      id: "copy-key",
      keys: "Shift+Y",
      label: "Copy the card's issue key",
      run: () => copyFocusedCard("key"),
      when: focusedCard,
    },
    {
      effect: "moves the reader",
      id: "back",
      inEditable: true,
      keys: "Escape",
      label: "Back to the card, then out",
      run: () => {
        const active = document.activeElement;
        const card = cardAround(active);
        if (card === active || (card === null && columnAround(active) === active)) {
          (active as HTMLElement).blur();
        } else {
          card?.focus();
        }
      },
      when: () =>
        cardAround(document.activeElement) !== null ||
        columnAround(document.activeElement) === document.activeElement,
    },
  ]);
  // One bar holds the Board's search and filtering (`ControlRow`), above whatever the board
  // itself is showing - its cards, the skeleton or a refusal - so a reader who has narrowed the
  // list keeps the controls that did it: the search box, **Filter** over the labels, the three
  // flags and Roots only, and the chips, which the trigger's panel lists at its top too. Nothing
  // they can press here makes the header taller: the bar is one line that never wraps, the chips
  // stand in it, and the filter panel is portalled over the page (`AnchoredPanel`). Show Icebox
  // and Done and Show lanes stay in the project's header.
  const controls = (
    <>
      <ControlRow
        chips={activeFilters}
        className="mb-4"
        search={{
          label: "Search issues",
          onChange: filters.setSearch,
          placeholder: "Search by key or title",
          value: filters.search,
        }}
        trigger={{
          children: () => (
            <>
              <MultiSelect
                {...filterPanel("labels")}
                emptyMessage="No labels yet."
                label="Labels"
                onChange={setLabels}
                options={availableLabels}
                searchLabel="Search labels"
                selected={labels}
              />
              <IssueFlagChips />
              <Chip
                onClick={() => filters.setUnclaimed(!filters.unclaimed)}
                selected={filters.unclaimed}
              >
                Unclaimed
              </Chip>
              <Chip onClick={() => filters.setRoots(!filters.roots)} selected={filters.roots}>
                Roots only
              </Chip>
            </>
          ),
          count: activeFilterCount,
          focusOnOpen: pressedOpen,
          onOpenChange: openFilterPanel,
          open: filtersExpanded,
          stacked: true,
        }}
      />
      <UnclaimedUnchecked reason={filters.unclaimedUnchecked} />
    </>
  );
  // The question belongs to the board's moves (`useBoardMoves`), not to the list: it is drawn
  // whatever the list read shows, so a read that fails while it is open leaves it to be answered,
  // and its answer ends the move that holds every later read of the list. `QuestionOpening` comes
  // first, so it reads what the question takes the focus from (`moveFocus`).
  const questionDialog =
    question === undefined ? null : (
      <>
        <QuestionOpening tookFocusFrom={questionTookFocusFrom} />
        <ParentStatusDialog question={question} />
      </>
    );
  const body = issues.isPending ? (
    <LoadingSkeleton label="Loading board" />
  ) : issues.isError ? (
    <p className={textSecondaryOnSurface}>Could not load board.</p>
  ) : (
    <section
      aria-label="Project board"
      className="min-w-0"
      onFocusCapture={(event) => {
        const { target } = event;
        const key = target.matches(PRIORITY_TRIGGER_SELECTOR)
          ? cardAround(target)?.dataset.boardCard
          : undefined;
        focusedPriority.current = key === undefined ? null : { element: target, key };
      }}
      ref={boardRef}
    >
      {error === undefined ? null : (
        <div
          aria-live="assertive"
          className={`mb-4 rounded-xl border px-4 py-3 text-sm ${card} ${textPrimaryOnSurface}`}
          role="alert"
        >
          {error}
        </div>
      )}
      <p aria-label="Board announcements" aria-live="polite" className="sr-only" role="status">
        {announcement}
      </p>
      {issues.data.length === 0 ? (
        // The active query is the label-filtered list, so an empty answer under a label filter
        // means "nothing matches", not "empty project" - the same copy the List shows.
        labels.length === 0 ? (
          <EmptyState
            elementTiming="board-empty"
            label="Empty project board"
            message="No issues in this project."
          />
        ) : (
          <EmptyState
            elementTiming="board-empty"
            label="No matching project issues"
            message="No issues match these filters."
          />
        )
      ) : (
        <DndContext
          accessibility={{
            screenReaderInstructions: {
              draggable:
                "Focus a card and press Shift with J, K, H or L to move it; press ? for every shortcut.",
            },
          }}
          collisionDetection={boardCollisionDetection}
          onDragCancel={landCard}
          onDragEnd={onDragEnd}
          onDragStart={liftCard}
          sensors={sensors}
        >
          {lanes ? (
            <div className="flex flex-col gap-6" data-testid="board-lanes-container">
              {boardLanes.map((boardLane) => (
                <BoardLaneRow
                  boardLane={boardLane}
                  dragging={dragging}
                  isCollapsed={isCollapsed}
                  key={laneKey(boardLane.lane)}
                  userState={userState.data}
                />
              ))}
            </div>
          ) : (
            <div
              className={`overflow-x-auto pb-3 ${dragging ? "" : "snap-x snap-mandatory"}`}
              data-layout-scroll="board"
              data-testid="board-scroll-container"
              // Firefox makes a box that scrolls and holds controls a Tab stop of its own, which
              // Chromium and WebKit do not: -1 takes that stop away, and each card's link still
              // takes the focus by Tab and is scrolled into view. A search that hides every card
              // leaves no link here, and the board's `h`/`l` keys still focus each column and
              // scroll it into view.
              tabIndex={-1}
            >
              <div className="flex w-max items-stretch gap-4">
                {columns.map((column) =>
                  isCollapsed(column.status) ? (
                    <CollapsedColumn column={column} key={column.status} />
                  ) : (
                    <BoardColumnView
                      column={column}
                      key={column.status}
                      userState={userState.data}
                    />
                  )
                )}
              </div>
            </div>
          )}
        </DndContext>
      )}
    </section>
  );
  return (
    <OpenedLabelsContext.Provider value={openedLabels}>
      {questionDialog}
      {controls}
      {body}
    </OpenedLabelsContext.Provider>
  );
}
