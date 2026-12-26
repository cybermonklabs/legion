import {
  type CollisionDetection,
  closestCorners,
  DndContext,
  type DragEndEvent,
  MouseSensor,
  pointerWithin,
  TouchSensor,
  useDndContext,
  useDroppable,
  useSensor,
  useSensors,
} from "@dnd-kit/core";
import { SortableContext, useSortable, verticalListSortingStrategy } from "@dnd-kit/sortable";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { CSSProperties, ReactNode, RefObject } from "react";
import {
  createContext,
  memo,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link, NavigationType, useNavigationType } from "react-router-dom";

import { type BoardReadScope, boardPageQuery, boardProjectKey } from "../../api/board-reads";
import { projectLabelsQuery, userStateQuery } from "../../api/queries";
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
import { useRowWindow } from "../../components/RowWindow";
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
import { boardCellId, boardMoveView, useBoardProjection } from "./board-cache";
import { useBoardCellRead } from "./board-cell-read";
import { useBoardClaimRoster } from "./board-claim-roster";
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
  type IssueStatus,
  issueStatuses,
  laneColumnId,
  laneDropTarget,
  laneFromKey,
  laneKey,
  laneLabel,
  type PriorityLane,
  priorityLanes,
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
        <ClaimChip claim={issue.claim} liveness={issue.claim_liveness ?? undefined} />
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

const BOARD_CARD_PX = 120;

const BOARD_CARD_GAP_PX = 12;

const BOARD_OVERSCAN = 6;

const BOARD_NEAR_SIDEWAYS_PX = 640;

interface BoardCell {
  readonly ask: (key: string | null) => void;
  readonly list: () => Element | null;
}

const BoardCellsContext = createContext<Map<string, BoardCell> | null>(null);

function boardCellKey(status: IssueStatus, laneId: string | null): string {
  return `${laneId ?? ""}|${status}`;
}

function sidewaysScroller(node: HTMLElement): HTMLElement | null {
  for (let parent = node.parentElement; parent !== null; parent = parent.parentElement) {
    const { overflowX } = getComputedStyle(parent);
    if (overflowX === "auto" || overflowX === "scroll") return parent;
  }
  return null;
}

interface ColumnPlace {
  readonly near: boolean;
  readonly onScreen: boolean;
}

function columnPlace(node: HTMLElement): ColumnPlace {
  const box = node.getBoundingClientRect();
  const clip = sidewaysScroller(node)?.getBoundingClientRect();
  const left = clip?.left ?? 0;
  const right = clip?.right ?? window.innerWidth;
  const laidOut = box.width > 0 || box.height > 0;
  const down = box.bottom > 0 && box.top < window.innerHeight;
  return {
    near:
      box.right > left - BOARD_NEAR_SIDEWAYS_PX &&
      box.left < right + BOARD_NEAR_SIDEWAYS_PX &&
      box.bottom > -window.innerHeight &&
      box.top < 2 * window.innerHeight,
    onScreen: !laidOut || (box.right > left && box.left < right && down),
  };
}

function useColumnPlace(element: RefObject<HTMLElement | null>): ColumnPlace {
  const [place, setPlace] = useState<ColumnPlace>({ near: true, onScreen: true });
  const measure = useCallback(() => {
    const node = element.current;
    if (node === null) return;
    const now = columnPlace(node);
    setPlace((before) =>
      before.near === now.near && before.onScreen === now.onScreen ? before : now
    );
  }, [element]);
  useLayoutEffect(measure);
  useEffect(() => {
    let frame = 0;
    const schedule = () => {
      if (frame !== 0) return;
      frame = requestAnimationFrame(() => {
        frame = 0;
        measure();
      });
    };
    window.addEventListener("scroll", schedule, { capture: true, passive: true });
    window.addEventListener("resize", schedule);
    return () => {
      cancelAnimationFrame(frame);
      window.removeEventListener("scroll", schedule, { capture: true });
      window.removeEventListener("resize", schedule);
    };
  }, [measure]);
  return place;
}

const BoardColumnView = memo(function BoardColumnView({
  column,
  lane,
  scope,
  userState,
}: {
  column: BoardColumn;
  lane?: PriorityLane;
  userState: UserState | undefined;
  scope: BoardReadScope;
}): ReactNode {
  const { isOver, setNodeRef } = useDroppable({
    id: lane === undefined ? `status:${column.status}` : laneColumnId(column.status, lane),
  });
  const read = useBoardCellRead(scope.project, scope.filters, {
    status: column.status,
    ...(lane === undefined ? {} : { lane }),
  });
  const section = useRef<HTMLElement | null>(null);
  const { near, onScreen } = useColumnPlace(section);
  const { active } = useDndContext();
  const keys = useMemo(() => column.issues.map((issue) => issue.key), [column.issues]);
  const dragged = typeof active?.id === "string" && keys.includes(active.id) ? [active.id] : [];
  const cards = useRowWindow({
    after: read,
    enabled: near,
    estimate: () => BOARD_CARD_PX,
    gap: BOARD_CARD_GAP_PX,
    kept: dragged,
    keys,
    overscan: BOARD_OVERSCAN,
    reads: onScreen,
  });
  const pending = useRef<{ key: string; scrolled: boolean } | null>(null);
  const mountedCard = (key: string) =>
    section.current?.querySelector<HTMLElement>(`[data-board-card="${CSS.escape(key)}"]`) ?? null;
  const cells = useContext(BoardCellsContext);
  const listNode = useRef<HTMLElement | null>(null);
  const cell = boardCellKey(column.status, lane === undefined ? null : laneKey(lane));
  useEffect(() => {
    if (cells === null) return;
    cells.set(cell, {
      ask: (key) => {
        if (key === null) {
          pending.current = null;
          return;
        }
        const card = mountedCard(key);
        if (card !== null) {
          pending.current = null;
          card.focus();
          return;
        }
        pending.current = { key, scrolled: false };
        if (!near) section.current?.scrollIntoView({ block: "nearest", inline: "nearest" });
      },
      list: () => listNode.current,
    });
    return () => {
      cells.delete(cell);
    };
  });
  useLayoutEffect(() => {
    const wanted = pending.current;
    if (wanted === null) return;
    if (!keys.includes(wanted.key)) {
      // A card the Board asks for can be named before this column's own read carries it, as a
      // refused move names the card while the column is still reading the rows it returns to.
      if (read.query === "idle") pending.current = null;
      return;
    }
    const card = mountedCard(wanted.key);
    if (card !== null) {
      pending.current = null;
      card.focus();
      return;
    }
    // A move reveals the card it names, wherever the reader has scrolled: the card's own column
    // scrolls its window to the card's place, which the Board scroller follows, so the card mounts
    // and the next pass focuses it.
    if (!wanted.scrolled) {
      wanted.scrolled = true;
      cards.scrollToKey(wanted.key);
    }
  });

  return (
    <section
      aria-label={statusLabel(column.status)}
      className={`w-72 shrink-0 snap-start ${boardFocusRing}`}
      data-board-column={column.status}
      data-board-lane={lane === undefined ? undefined : laneKey(lane)}
      ref={(node) => {
        setNodeRef(node);
        section.current = node;
      }}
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
          <Pill>{column.total ?? "–"}</Pill>
        </div>
      </header>
      {column.total !== 0 && column.issues.length === 0 ? (
        <LoadingSkeleton label={`Loading ${statusLabel(column.status)} cards`} />
      ) : column.issues.length === 0 ? (
        <div
          className={`mt-3 min-h-40 rounded-xl border border-dashed px-3 py-6 text-center text-xs ${textMutedOnCanvas} ${
            isOver ? selectedCardBorder : borderStrong
          }`}
          {...{ elementtiming: "board-empty" }}
        >
          Nothing here
        </div>
      ) : (
        <SortableContext items={keys} strategy={verticalListSortingStrategy}>
          <div
            className="mt-3 flex flex-col"
            ref={(node) => {
              listNode.current = node;
              cards.listRef(node);
            }}
            style={{
              paddingBottom: cards.paddingBottom,
              paddingTop: cards.paddingTop,
              rowGap: BOARD_CARD_GAP_PX,
            }}
          >
            {cards.mounted.map(({ index, inWindow, key, spaceBefore }) => {
              const issue = column.issues[index];
              if (issue === undefined) return null;
              return (
                <div
                  data-index={index}
                  inert={!inWindow}
                  key={key}
                  ref={cards.measure}
                  style={spaceBefore === 0 ? undefined : { marginTop: spaceBefore }}
                >
                  <IssueCard
                    firstScreen={index === 0}
                    issue={issue}
                    unread={issueIsUnread(issue, userState?.[issue.key]?.last_read_seq ?? 0)}
                  />
                </div>
              );
            })}
          </div>
        </SortableContext>
      )}
      {cards.paging.shown === "end" ? null : (
        <button
          className={`mt-3 w-full rounded-xl border px-3 py-2 text-sm ${borderDefault} ${boardFocusRing}`}
          data-board-next
          disabled={cards.paging.shown === "loading"}
          onClick={cards.paging.press}
          type="button"
        >
          Load more {statusLabel(column.status)} cards
        </button>
      )}
    </section>
  );
});

const BoardLaneRow = memo(function BoardLaneRow({
  boardLane,
  dragging,
  isCollapsed,
  userState,
  scope,
}: {
  boardLane: BoardLane;
  dragging: boolean;
  isCollapsed: (status: IssueStatus) => boolean;
  userState: UserState | undefined;
  scope: BoardReadScope;
}): ReactNode {
  const count = boardLane.columns.reduce((total, column) => total + (column.total ?? 0), 0);
  const drawsCard = boardLane.columns.some(
    (column) => column.issues.length > 0 && !isCollapsed(column.status)
  );
  return (
    <section aria-label={`${laneLabel(boardLane.lane)} lane`}>
      <h2
        className={`mb-2 flex items-center gap-2 text-xs font-semibold uppercase tracking-wide ${textSecondaryOnSurface}`}
      >
        {laneLabel(boardLane.lane)}
        <Pill>{boardLane.columns.every((column) => column.total !== undefined) ? count : "–"}</Pill>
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
              <CollapsedColumn
                column={column}
                key={column.status}
                lane={boardLane.lane}
                scope={scope}
              />
            ) : (
              <BoardColumnView
                column={column}
                key={column.status}
                lane={boardLane.lane}
                scope={scope}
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
  const filters = useIssueFilters();
  const { activeFilterCount, activeFilters, labels, setLabels } = filters;
  const scope = useMemo<BoardReadScope>(
    () => ({
      project,
      lanes,
      filters: {
        ...(labels.length > 0 ? { label: [...labels] } : {}),
        ...(filters.search.trim() === "" ? {} : { q: filters.search.trim() }),
        ...(filters.needsYou ? { open_asks: true } : {}),
        ...(filters.unread ? { unread: true } : {}),
        ...(filters.unclaimed ? { claim: "takeable" } : {}),
        ...(filters.roots ? { roots: true } : {}),
      },
    }),
    [
      project,
      lanes,
      labels,
      filters.search,
      filters.needsYou,
      filters.unread,
      filters.unclaimed,
      filters.roots,
    ]
  );
  const projection = useBoardProjection(scope);
  useBoardClaimRoster(project, filters.unclaimed);
  const moveView = useMemo(() => boardMoveView(queryClient, scope), [queryClient, scope]);
  const userState = useQuery(userStateQuery());
  const noIdentityFiltersExpanded = labels.length > 0;
  const [filtersExpanded, setFiltersExpanded] = useUserPreference(
    "project.issue-filters",
    (stored) => activeFilterCount > 0 && stored !== "collapsed",
    (open) => (open ? "expanded" : "collapsed"),
    { failed: noIdentityFiltersExpanded, pending: noIdentityFiltersExpanded }
  );
  const filterPanel = useNestedPanels<"labels">(filtersExpanded);
  const labelsPanel = filterPanel("labels");
  const { data: availableLabels = [] } = useQuery({
    ...projectLabelsQuery(project),
    enabled: filtersExpanded,
  });
  const [pressedOpen, setPressedOpen] = useState(false);
  const openFilterPanel = (open: boolean) => {
    setPressedOpen(open);
    if (open !== filtersExpanded) setFiltersExpanded(open);
  };
  const { error, moveCard, moveCardToLane, question } = useBoardMoves(project, moveView);
  const sensors = useSensors(
    useSensor(MouseSensor, { activationConstraint: { distance: 8 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 5 } })
  );
  const [dragging, setDragging] = useState(false);
  const boardRef = useRef<HTMLElement>(null);
  const clickBelongsToDrop = useRef(false);
  const { pathname } = usePageAddress();
  const pushed = useNavigationType() === NavigationType.Push;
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
  const columnsForLane = (lane?: PriorityLane): BoardColumn[] =>
    issueStatuses.map((status) => {
      const view =
        projection.snapshot[boardCellId({ status, ...(lane === undefined ? {} : { lane }) })];
      return { status, issues: view?.cards ?? [], total: view?.count };
    });
  const columns = lanes ? [] : columnsForLane();
  const boardLanes = lanes
    ? priorityLanes.map((lane) => ({ lane, columns: columnsForLane(lane) }))
    : [];
  const onDragEnd = ({ active, over }: DragEndEvent) => {
    landCard();
    if (over === null) return;
    const key = String(active.id);
    const visible = moveView.cards();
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
  const [announcement, setAnnouncement] = useState("");
  const moveFocus = useRef<{
    key: string;
    column: string;
    cell: string;
    from: string;
    asked: boolean;
    sawFocus: boolean;
    held: Element;
    scrolled: boolean;
    at: readonly number[];
    where: () => number[];
    press: object;
    ended: boolean;
  } | null>(null);
  const focusedPriority = useRef<{ element: Element; key: string } | null>(null);
  const followsPriorityPick = usePriorityPick();
  const lastPressedKey = useRef<string | null>(null);
  const questionTookFocusFrom = useRef<Element | null>(null);
  const boardNode = (selector: string) => boardRef.current?.querySelector<HTMLElement>(selector);
  const projectReads = { queryKey: boardProjectKey(project) };
  const nextFocus = useRef<{
    held: HTMLElement;
    status: IssueStatus;
    laneId: string | null;
    shown: number;
    move?: { key: string; status: IssueStatus; lane: PriorityLane | undefined };
  } | null>(null);
  const cellFocus = useRef(new Map<string, BoardCell>());
  const focusAsked = useRef<string | null>(null);
  const cancelCardRequest = () => {
    const asked = focusAsked.current;
    if (asked === null) return;
    focusAsked.current = null;
    cellFocus.current.get(asked)?.ask(null);
  };
  // The window a card leaves hands the focus to its own list. That element, and the document
  // itself, are the only places the focus can sit and still be the move's: a reader who chooses
  // another card or another column has taken it, and their choice stands.
  const handedOffTo = (held: Element, ...cells: readonly string[]): boolean => {
    if (held.isConnected) return false;
    const active = document.activeElement;
    if (focusOnDocument()) return true;
    if (active === null) return false;
    return cells.some((cell) => cellFocus.current.get(cell)?.list() === active);
  };
  const askCell = (cell: string, key: string | null) => {
    const asked = focusAsked.current;
    if (asked !== null && asked !== cell) cellFocus.current.get(asked)?.ask(null);
    focusAsked.current = key === null ? null : cell;
    cellFocus.current.get(cell)?.ask(key);
  };
  const focusOwed = useRef<{ status: IssueStatus; laneId: string | null; key: string } | null>(
    null
  );
  const focusCard = (status: IssueStatus, laneId: string | null, key: string) => {
    const cell = boardCellKey(status, laneId);
    const card = boardNode(`[data-board-card="${CSS.escape(key)}"]`);
    if (card != null) {
      focusOwed.current = null;
      askCell(cell, null);
      card.focus();
      return;
    }
    focusOwed.current = { key, laneId, status };
    askCell(cell, key);
  };
  useEffect(() => {
    const settle = () => {
      focusOwed.current = null;
    };
    document.addEventListener("focusin", settle, true);
    return () => document.removeEventListener("focusin", settle, true);
  }, []);
  const neighbourPress = useRef<object | null>(null);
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
  const cellOfCard = (key: string): { status: IssueStatus; laneId: string | null } | null => {
    for (const { columns: laneColumns, lane } of boardLanes) {
      for (const column of laneColumns) {
        if (column.issues.some((issue) => issue.key === key)) {
          return { laneId: laneKey(lane), status: column.status };
        }
      }
    }
    for (const column of columns) {
      if (column.issues.some((issue) => issue.key === key)) {
        return { laneId: null, status: column.status };
      }
    }
    return null;
  };
  const readMoveFocusLoss = (): boolean => {
    const claim = moveFocus.current;
    if (claim === null) return readPriorityLoss();
    const at = cellOfCard(claim.key);
    if (at !== null) {
      const cell = boardCellKey(at.status, at.laneId);
      if (cell !== claim.cell) {
        claim.cell = cell;
        claim.column = laneColumnSelector(at.status, at.laneId);
        claim.asked = false;
      }
    }
    const active = document.activeElement;
    const card = boardNode(`[data-board-card="${claim.key}"]`);
    if (card !== null && active === card) {
      claim.held = card;
      claim.sawFocus = true;
    }
    // A reader who put the focus somewhere of their own ends the move's claim for good: it is not
    // the card, not what the claim last landed on, and not the document.
    if (active !== null && active !== claim.held && !focusOnDocument() && card !== active) {
      moveFocus.current = null;
      return readPriorityLoss();
    }
    const reading = queryClient.isFetching(projectReads) > 0;
    // The refused move's trace: the Board lands the focus on a column section, that section loses it
    // to the document while the card this claim names is still undrawn, and the column that will
    // draw it is still reading. The claim stands only in that state and lands the card when it comes.
    const ownRedraw = card === null && focusOnDocument() && reading;
    const stands =
      active === claim.held || handedOffTo(claim.held, claim.cell, claim.from) || ownRedraw;
    {
      const sink = (globalThis as unknown as { claimTrace?: unknown[] }).claimTrace ?? [];
      (globalThis as unknown as { claimTrace?: unknown[] }).claimTrace = sink;
      sink.push({
        at: "readMoveFocusLoss",
        card: card !== null,
        handed: handedOffTo(claim.held, claim.cell, claim.from),
        heldConnected: claim.held.isConnected,
        ms: Math.round(performance.now()),
        onDocument: focusOnDocument(),
        ownRedraw,
        reading,
        sameAsHeld: active === claim.held,
        stands,
      });
    }
    if (!stands) {
      moveFocus.current = null;
      return readPriorityLoss();
    }
    const rail = boardNode(claim.column);
    if (card == null && !claim.asked) {
      claim.asked = true;
      askCell(claim.cell, claim.key);
    }
    const landing = card ?? rail ?? null;
    if (landing !== null && landing !== document.activeElement) {
      claim.held = landing;
      if (claim.scrolled) landing.focus({ preventScroll: true });
      else landing.focus();
      claim.at = claim.where();
    }
    // A card the board is still drawing has no element to take the focus yet, and the claim is
    // what brings the focus to it when it arrives.
    if (claim.ended && !reading && (card != null || cellOfCard(claim.key) === null)) {
      moveFocus.current = null;
    }
    return landing !== null && document.activeElement === landing;
  };
  useFocusLossOwner(boardRef, readMoveFocusLoss);

  useLayoutEffect(() => {
    readMoveFocusLoss();
  }, [columns, boardLanes, isCollapsed, projection.reading]);
  useLayoutEffect(() => {
    const next = nextFocus.current;
    if (next === null) return;
    if (document.activeElement !== next.held) {
      nextFocus.current = null;
      return;
    }
    const key = focusedLaneColumns(next.laneId).find((cell) => cell.status === next.status)?.issues[
      next.shown
    ]?.key;
    if (key !== undefined) {
      nextFocus.current = null;
      if (next.move === undefined) {
        focusCard(next.status, next.laneId, key);
      } else {
        const { key: moved, status, lane } = next.move;
        moveWithFocus(moved, { status, insertionIndex: next.shown }, lane, "keys");
      }
    }
  }, [projection.snapshot]);
  const focusedLaneColumns = (laneId: string | null): BoardColumn[] =>
    lanes && laneId !== null
      ? (boardLanes.find((entry) => laneKey(entry.lane) === laneId)?.columns ?? [])
      : columns;
  const currentLaneId = (): string | null => {
    if (focusOwed.current !== null) return focusOwed.current.laneId;
    const explicit = columnAround(document.activeElement)?.dataset.boardLane;
    if (explicit !== undefined) {
      return explicit;
    }
    return lanes ? laneKey(boardLanes[0]?.lane ?? null) : null;
  };
  const currentFocus = (): BoardFocus | null => {
    const owed = focusOwed.current;
    if (owed !== null) {
      const index = focusedLaneColumns(owed.laneId)
        .find((entry) => entry.status === owed.status)
        ?.issues.findIndex((issue) => issue.key === owed.key);
      if (index !== undefined && index !== -1) return { index, status: owed.status };
      focusOwed.current = null;
    }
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
    cancelCardRequest();
    const laneId = currentLaneId();
    const laneColumns = focusedLaneColumns(laneId);
    const active = currentFocus();
    const cell =
      active === null ? undefined : laneColumns.find(({ status }) => status === active.status);
    if (
      key === "j" &&
      active !== null &&
      cell !== undefined &&
      active.index !== null &&
      active.index === cell.issues.length - 1
    ) {
      const column = laneColumnSelector(active.status, laneId);
      const more = boardNode(`${column} [data-board-next]:not(:disabled)`);
      const held = document.activeElement;
      if (more != null && held instanceof HTMLElement) {
        nextFocus.current = { held, laneId, shown: cell.issues.length, status: active.status };
        more.click();
        return;
      }
    }
    const target = focusTarget(laneColumns, isCollapsed, active, key);
    const issue =
      target.index === null
        ? undefined
        : laneColumns.find((entry) => entry.status === target.status)?.issues[target.index];
    if (issue === undefined) boardNode(laneColumnSelector(target.status, laneId))?.focus();
    else focusCard(target.status, laneId, issue.key);
  };
  const move = (direction: MoveDirection) => {
    const pressed = cardAround(document.activeElement);
    const key = pressed?.dataset.boardCard;
    if (pressed === null || key === undefined) {
      return;
    }
    const laneId = currentLaneId();
    const laneColumns = focusedLaneColumns(laneId);
    const lane = laneId === null ? undefined : laneFromKey(laneId);
    const from = laneColumns.find((column) => column.issues.some((card) => card.key === key));
    if (direction === "down" && from?.issues.at(-1)?.key === key) {
      const column = laneColumnSelector(from.status, laneId);
      const more = boardNode(`${column} [data-board-next]:not(:disabled)`);
      const held = document.activeElement;
      if (more != null && held instanceof HTMLElement) {
        nextFocus.current = {
          held,
          laneId,
          move: { key, status: from.status, lane },
          shown: from.issues.length,
          status: from.status,
        };
        more.click();
        return;
      }
    }
    const target = keyboardMove(laneColumns, key, direction);
    if (target === undefined) {
      return;
    }
    const arrival = laneColumns.find((column) => column.status === target.status);
    if (
      (direction === "prev" || direction === "next") &&
      arrival?.issues.length === 0 &&
      arrival.total !== 0
    ) {
      const press = {};
      neighbourPress.current = press;
      const address = { status: target.status, ...(lane === undefined ? {} : { lane }) };
      void queryClient.fetchInfiniteQuery(boardPageQuery(project, scope.filters, address)).then(
        () => {
          if (neighbourPress.current === press && cardAround(document.activeElement) === pressed) {
            moveWithFocus(key, target, lane, "keys");
          }
        },
        () => {
          if (neighbourPress.current === press)
            setAnnouncement("Could not load the move destination.");
        }
      );
      return;
    }
    neighbourPress.current = null;
    moveWithFocus(key, target, lane, "keys");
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
    const ours = (node: Element | null): node is Element => {
      if (inTheCard(node)) return true;
      const own = claim();
      if (own === null) return false;
      if (node !== null && node === own.held) return true;
      return handedOffTo(own.held, own.cell, own.from);
    };
    const claimFocus = (held: Element, scrolled: boolean) => {
      moveFocus.current = {
        asked: false,
        sawFocus: false,
        at: where(),
        cell: boardCellKey(target.status, lane === undefined ? null : laneKey(lane)),
        from: boardCellKey(target.status, lane === undefined ? null : laneKey(lane)),
        column: laneColumnSelector(target.status, lane === undefined ? null : laneKey(lane)),
        ended: false,
        held,
        key,
        press,
        scrolled,
        where,
      };
    };
    const placed = () => {
      if (madeBy === "keys") {
        const column = moveView
          .cards()
          .filter(
            (issue) =>
              issue.status === target.status &&
              (lane === undefined || issuePriority(issue).level === lane)
          );
        const position = column.findIndex((issue) => issue.key === key);
        if (position !== -1 || target.status === "done") {
          setAnnouncement(announceMove(key, target.status, position + 1, column.length));
        }
      }
      const active = document.activeElement;
      const stood = ours(active) ? active : questionTookFocusFrom.current;
      if (lastPressedKey.current === key && ours(stood)) {
        claimFocus(stood, movedSince(pressedAt));
      }
    };
    const trace = (at: string, fields: Record<string, unknown>) => {
      const sink = (globalThis as unknown as { claimTrace?: unknown[] }).claimTrace ?? [];
      (globalThis as unknown as { claimTrace?: unknown[] }).claimTrace = sink;
      sink.push({ at, ms: Math.round(performance.now()), ...fields });
    };
    const placeOf = (node: Element | null): string =>
      node === null
        ? "null"
        : node === document.body
          ? "body"
          : (cardAround(node)?.dataset.boardCard ??
            node.closest("section[data-board-column]")?.getAttribute("data-board-column") ??
            "elsewhere");
    const restored = () => {
      const activeAt = document.activeElement;
      const ownAt = claim();
      trace("restored", {
        active: placeOf(activeAt),
        card: boardNode(`[data-board-card="${key}"]`) !== null,
        claim: ownAt === null ? null : placeOf(ownAt.held),
        connected: ownAt?.held.isConnected ?? null,
        ours: ours(activeAt),
        samePress: lastPressedKey.current === key,
      });
      if (lastPressedKey.current !== key) return;
      const active = document.activeElement;
      const own = claim();
      if (!ours(active)) {
        if (own !== null) moveFocus.current = null;
        trace("restored.dropped", { active: placeOf(active) });
        return;
      }
      claimFocus(active, (own?.scrolled ?? false) || movedSince(own?.at ?? pressedAt));
      trace("restored.kept", { active: placeOf(active) });
    };
    const listener = { placed, restored };
    const moved =
      lanes && lane !== undefined
        ? moveCardToLane(key, target.status, lane, target.insertionIndex, listener)
        : moveCard(key, target.status, target.insertionIndex, listener);
    void moved.finally(() => {
      const own = claim();
      trace("settled", {
        card: boardNode(`[data-board-card="${key}"]`) !== null,
        claim: own === null ? null : placeOf(own.held),
        connected: own?.held.isConnected ?? null,
        fetching: queryClient.isFetching(projectReads),
      });
      if (own === null) return;
      const drawOwed = queryClient.isFetching(projectReads) > 0 || !own.held.isConnected;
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
          maxLength: 200,
          onChange: filters.setSearch,
          placeholder: "Search by key or title",
          value: filters.search,
        }}
        trigger={{
          children: () => (
            <>
              <MultiSelect
                {...labelsPanel}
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
      <UnclaimedUnchecked reason={projection.claimWarning} />
    </>
  );
  const questionDialog =
    question === undefined ? null : (
      <>
        <QuestionOpening tookFocusFrom={questionTookFocusFrom} />
        <ParentStatusDialog question={question} />
      </>
    );
  const body = (
    <section
      aria-busy={projection.loading}
      aria-label={projection.loading ? "Loading project board" : "Project board"}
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
      {projection.empty ? (
        <EmptyState
          elementTiming="board-empty"
          label={activeFilterCount === 0 ? "Empty project board" : "No matching project issues"}
          message={
            activeFilterCount === 0
              ? "No issues in this project."
              : "No issues match these filters."
          }
        />
      ) : null}
      {projection.error === null ? null : (
        <p className={textSecondaryOnSurface} role="alert">
          Could not load some board columns.
        </p>
      )}
      <div hidden={projection.empty}>
        <BoardCellsContext value={cellFocus.current}>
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
                    scope={scope}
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
                      <CollapsedColumn column={column} key={column.status} scope={scope} />
                    ) : (
                      <BoardColumnView
                        column={column}
                        key={column.status}
                        scope={scope}
                        userState={userState.data}
                      />
                    )
                  )}
                </div>
              </div>
            )}
          </DndContext>
        </BoardCellsContext>
      </div>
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
