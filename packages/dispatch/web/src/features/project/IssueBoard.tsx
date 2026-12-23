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
import { useFocusLossOwner } from "../../components/focus-place";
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
import { usePriorityPick } from "./usePriorityPick";

const boardCollisionDetection: CollisionDetection = (args) => {
  const pointerCollisions = pointerWithin(args);
  return pointerCollisions.length > 0 ? pointerCollisions : closestCorners(args);
};

const CARD_SELECTOR = "[data-board-card]";
const ISSUE_LINK = "[data-issue-link]";
const COLUMN_SELECTOR = "[data-board-column]";

const boardFocusRing = `outline-none focus-visible:ring-2 ${focusVisibleRing}`;

function cardAround(node: Element | null): HTMLElement | null {
  return closestMatching(node, CARD_SELECTOR);
}

function columnAround(node: Element | null): HTMLElement | null {
  return closestMatching(node, COLUMN_SELECTOR);
}

function IssueCard({
  firstScreen,
  issue,
  unread,
}: {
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
      {}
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

const BoardColumnView = memo(function BoardColumnView({
  column,
  lane,
  userState,
}: {
  column: BoardColumn;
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

function QuestionOpening({ tookFocusFrom }: { tookFocusFrom: RefObject<Element | null> }): null {
  useLayoutEffect(() => {
    tookFocusFrom.current = document.activeElement;
    return () => {
      tookFocusFrom.current = null;
    };
  }, [tookFocusFrom]);
  return null;
}

export function IssueBoard({
  openedBy,
  project,
  showEdges = false,
  lanes = false,
}: {
  openedBy?: number;
  project: string;
  showEdges?: boolean;
  lanes?: boolean;
}): ReactNode {
  const queryClient = useQueryClient();
  const openedLabels = useOpenedGroups();
  const allIssues = useQuery(projectIssuesQuery(project, []));
  const filters = useIssueFilters(allIssues.data);
  const { activeFilterCount, activeFilters, labels, matches, setLabels } = filters;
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
  const [filtersExpanded, setFiltersExpanded] = useUserPreference(
    "project.issue-filters",
    (stored) => activeFilterCount > 0 && stored !== "collapsed",
    (open) => (open ? "expanded" : "collapsed"),
    { failed: noIdentityFiltersExpanded, pending: noIdentityFiltersExpanded }
  );
  const filterPanel = useNestedPanels<"labels">(filtersExpanded);
  const [pressedOpen, setPressedOpen] = useState(false);
  const openFilterPanel = (open: boolean) => {
    setPressedOpen(open);
    if (open !== filtersExpanded) setFiltersExpanded(open);
  };
  const isVisible = useCallback(
    (issue: IssueSummary) => matches(issue, userState.data?.[issue.key]?.last_read_seq ?? 0),
    [matches, userState.data]
  );
  const { error, moveCard, moveCardToLane, question } = useBoardMoves(project, labels, isVisible);
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 5 } })
  );
  const [dragging, setDragging] = useState(false);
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
    at: readonly number[];
    where: () => number[];
    press: object;
    ended: boolean;
  } | null>(null);
  /** The card's Priority trigger that took the focus last, with its card's key. A pick from its
   *  list that moves the card to another lane draws another copy of the trigger there, and the
   *  reader's pick (`causedByReader`, armed at the pick by `MultiSelect`) hands the focus to that
   *  copy (`readPriorityLoss`), by the rule the List shares (`usePriorityPick`). */
  const focusedPriority = useRef<{ element: Element; key: string } | null>(null);
  const followsPriorityPick = usePriorityPick();
  /** The key of the card the latest move's press moved. An earlier move of another card,
   *  answered after it, takes no focus, since the focus belongs to the card the reader pressed
   *  last; an earlier move of that same card still does. */
  const lastPressedKey = useRef<string | null>(null);
  const questionTookFocusFrom = useRef<Element | null>(null);
  const boardNode = (selector: string) => boardRef.current?.querySelector<HTMLElement>(selector);
  const projectReads = { queryKey: projectIssuesQueryKey(project, []) };
  const readsOut = useIsFetching(projectReads);
  const drawnList = useRef<readonly IssueSummary[] | undefined>(undefined);
  const laneColumnSelector = (status: IssueStatus, laneId: string | null): string =>
    laneId === null
      ? `[data-board-column="${status}"]`
      : `[data-board-column="${status}"][data-board-lane="${laneId}"]`;
  const readPriorityLoss = (): boolean => {
    const lost = focusedPriority.current;
    if (lost === null || lost.element.isConnected || !focusOnDocument()) return false;
    if (!followsPriorityPick(lost)) return false;
    focusedPriority.current = null;
    const trigger = boardNode(`[data-board-card="${lost.key}"]`)?.querySelector<HTMLElement>(
      PRIORITY_TRIGGER_SELECTOR
    );
    if (trigger == null) return false;
    trigger.focus();
    return document.activeElement === trigger;
  };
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
    const reading = queryClient.isFetching(projectReads) > 0;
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
  const focusedLaneColumns = (laneId: string | null): BoardColumn[] =>
    lanes && laneId !== null
      ? (boardLanes.find((entry) => laneKey(entry.lane) === laneId)?.columns ?? [])
      : columns;
  const currentLaneId = (): string | null => {
    const explicit = columnAround(document.activeElement)?.dataset.boardLane;
    if (explicit !== undefined) {
      return explicit;
    }
    return lanes ? laneKey(boardLanes[0]?.lane ?? null) : null;
  };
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
    const press = {};
    lastPressedKey.current = key;
    if (moveFocus.current?.key !== key) moveFocus.current = null;
    const scrollBox = pressed?.closest('[data-layout-scroll="board"]');
    const scroller = pressed == null ? null : whatScrolls(pressed);
    const where = () => [window.scrollX, whereTheReaderIs(scroller), scrollBox?.scrollLeft ?? 0];
    const pressedAt = where();
    const movedSince = (at: readonly number[]) =>
      where().some((now, index) => Math.abs(now - (at[index] ?? now)) > 1);
    const inTheCard = (node: Element | null) =>
      node !== null && cardAround(node)?.dataset.boardCard === key;
    const claim = () => (moveFocus.current?.press === press ? moveFocus.current : null);
    const ours = (node: Element | null): node is Element =>
      inTheCard(node) || (node !== null && node === claim()?.held);
    const claimFocus = (held: Element, scrolled: boolean) => {
      moveFocus.current = { at: where(), ended: false, held, key, press, scrolled, where };
    };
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
      const active = document.activeElement;
      const stood = ours(active) ? active : questionTookFocusFrom.current;
      if (lastPressedKey.current === key && ours(stood)) {
        claimFocus(stood, movedSince(pressedAt));
      }
    };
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
