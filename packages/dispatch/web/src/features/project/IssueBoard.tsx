import {
  type CollisionDetection,
  closestCorners,
  DndContext,
  type DragEndEvent,
  type DragStartEvent,
  MouseSensor,
  pointerWithin,
  TouchSensor,
  useDroppable,
  useSensor,
  useSensors,
} from "@dnd-kit/core";
import { SortableContext, verticalListSortingStrategy } from "@dnd-kit/sortable";
import { Chip } from "@legion/design/ui";
import { replaceEqualDeep, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  memo,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { NavigationType, useNavigationType } from "react-router-dom";
import { type BoardReadScope, boardPageQuery } from "../../api/board-reads";
import { projectLabelsQuery, userStateQuery } from "../../api/queries";
import type { IssueSummary, UserState } from "../../api/types";
import { useOpenedGroups } from "../../components/CappedGroup";
import { CONTROL } from "../../components/control-names";
import { EmptyState } from "../../components/EmptyState";
import {
  focusNoScroll,
  inSightNow,
  landWhole,
  useFocusLossOwner,
} from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { ControlRow } from "../../components/list/ControlRow";
import { IssueCard } from "../../components/list/IssueCard";
import { OpenedLabelsContext } from "../../components/list/labels";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import { StatusPill } from "../../components/list/status";
import { issueIsUnread } from "../../components/list/UnreadDot";
import { MultiSelect } from "../../components/MultiSelect";
import { Pill } from "../../components/Pill";
import {
  type RowHeights,
  RowWindow,
  useWindowRow,
  WINDOW_ROW_ATTRIBUTE,
} from "../../components/RowWindow";
import { useNestedPanels } from "../../components/useNestedPanels";
import { useUserPreference } from "../../hooks/userPreference";
import { copyText } from "../../lib/clipboard";
import { firstLoadTrigger, startFirstLoad } from "../../lib/first-load";
import { usePageAddress } from "../../lib/page-address";
import { selectedCardBorder, textMutedOnCanvas, textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  card,
  listFocusRing,
  surfaceMutedBg,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { whatScrolls, whereTheReaderIs } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { issueFieldWrite } from "../issue/issue-field-writes";
import { issuePriority } from "../issue/issue-priority";
import { ParentStatusDialog } from "../issue/parent-status/ParentStatusDialog";
import { closeRefPreview } from "../refs/RefPreview";
import { buildDispatchReference } from "../refs/routes";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { closestMatching, focusOnDocument } from "../shell/roving";
import { writesOf } from "../writes/write-store";
import { followCardAnswers } from "./board-answers";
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
import { usePriorityPick } from "./usePriorityPick";

const boardCollisionDetection: CollisionDetection = (args) => {
  const pointerCollisions = pointerWithin(args);
  return pointerCollisions.length > 0 ? pointerCollisions : closestCorners(args);
};

const CARD_SELECTOR = "[data-board-card]";
const ISSUE_LINK = "[data-issue-link]";
const COLUMN_SELECTOR = "[data-board-column]";

function cardAround(node: Element | null): HTMLElement | null {
  return closestMatching(node, CARD_SELECTOR);
}

const cardSelector = (key: string): string => `[data-board-card="${key}"]`;

function partOf(card: Element, control: Element): string {
  if (control === card) return "";
  const group = control.closest<HTMLElement>("[data-list-part]");
  const inGroup =
    group === null || group === card ? "" : `[data-list-part="${group.dataset.listPart}"] `;
  return `${inGroup}${control.localName}`;
}

interface PickedCard {
  readonly key: string;
  readonly stop: () => void;
  scrolled: boolean;
  shownBeforeNextPage?: number;
}

interface FocusClaim {
  readonly key: string;
  landing: string;
  readonly column: string;
  held: Element;
  readonly move?: {
    readonly press: object;
    readonly scrolled: boolean;
    readonly statuses: ReadonlySet<string>;
    at: readonly number[];
    readonly where: () => number[];
  };
}

function endPick(picked: RefObject<PickedCard | null>, claim: RefObject<FocusClaim | null>): void {
  picked.current?.stop();
  picked.current = null;
  if (claim.current?.move === undefined) claim.current = null;
}

function columnAround(node: Element | null): HTMLElement | null {
  return closestMatching(node, COLUMN_SELECTOR);
}

const CARD_PX = 120;
const CARD_GAP_PX = 12;
const CARD_OVERSCAN = 6;
const NEAR_SIDEWAYS_PX = 640;

function columnPlace(column: HTMLElement): { near: boolean; onScreen: boolean } {
  const box = column.getBoundingClientRect();
  const clip = column.closest('[data-layout-scroll="board"]')?.getBoundingClientRect();
  const left = clip?.left ?? 0;
  const right = clip?.right ?? window.innerWidth;
  const screen = window.innerHeight;
  return {
    near:
      box.right >= left - NEAR_SIDEWAYS_PX &&
      box.left <= right + NEAR_SIDEWAYS_PX &&
      box.bottom >= -screen &&
      box.top <= 2 * screen,
    onScreen: box.right >= left && box.left <= right && box.bottom >= 0 && box.top <= screen,
  };
}

function useColumnPlace(column: RefObject<HTMLElement | null>): {
  near: boolean;
  onScreen: boolean;
} {
  const [near, setNear] = useState(true);
  const [onScreen, setOnScreen] = useState(true);
  const measure = useCallback(() => {
    if (column.current === null) return;
    const place = columnPlace(column.current);
    setNear(place.near);
    setOnScreen(place.onScreen);
  }, [column]);
  useLayoutEffect(measure);
  useEffect(() => {
    let frame: number | undefined;
    const measureNextFrame = () => {
      frame ??= requestAnimationFrame(() => {
        frame = undefined;
        measure();
      });
    };
    window.addEventListener("scroll", measureNextFrame, { capture: true, passive: true });
    window.addEventListener("resize", measureNextFrame);
    return () => {
      if (frame !== undefined) cancelAnimationFrame(frame);
      window.removeEventListener("scroll", measureNextFrame, { capture: true });
      window.removeEventListener("resize", measureNextFrame);
    };
  }, [measure]);
  return { near, onScreen };
}

function BoardRow({
  onFocus,
  ...card
}: {
  firstScreen: boolean;
  issue: IssueSummary;
  onFocus: (key: string) => void;
  unread: boolean;
}): ReactNode {
  return (
    <li {...useWindowRow()} onFocus={() => onFocus(card.issue.key)}>
      <IssueCard {...card} />
    </li>
  );
}

const measuredCards = new WeakMap<IssueSummary, number>();
const lastMeasured = new Map<string, IssueSummary>();

const cardHeights: RowHeights<IssueSummary> = {
  get(issue) {
    const last = lastMeasured.get(issue.key);
    if (!measuredCards.has(issue) && last !== undefined && replaceEqualDeep(last, issue) === last) {
      const height = measuredCards.get(last);
      if (height !== undefined) measuredCards.set(issue, height);
    }
    return measuredCards.get(issue);
  },
  set(issue, height) {
    measuredCards.set(issue, height);
    lastMeasured.set(issue.key, issue);
  },
};

const NO_CARDS: readonly string[] = [];

function cardsIn(column: BoardColumn, keys: readonly string[]): readonly string[] {
  const own = keys.filter((key) => column.issues.some((issue) => issue.key === key));
  return own.length === 0 ? NO_CARDS : own;
}

const BoardColumnView = memo(function BoardColumnView({
  column,
  kept,
  lane,
  onCardFocus,
  scope,
  userState,
}: {
  column: BoardColumn;
  kept: readonly string[];
  lane?: PriorityLane;
  onCardFocus: (key: string) => void;
  userState: UserState | undefined;
  scope: BoardReadScope;
}): ReactNode {
  const { isOver, setNodeRef } = useDroppable({
    id: lane === undefined ? `status:${column.status}` : laneColumnId(column.status, lane),
  });
  const end = useRef<HTMLButtonElement>(null);
  const read = useBoardCellRead(end, scope.project, scope.filters, {
    status: column.status,
    ...(lane === undefined ? {} : { lane }),
  });
  const section = useRef<HTMLElement>(null);
  const { near, onScreen } = useColumnPlace(section);

  return (
    <section
      aria-label={statusLabel(column.status)}
      className={`w-72 shrink-0 snap-start ${listFocusRing}`}
      data-board-column={column.status}
      data-board-lane={lane === undefined ? undefined : laneKey(lane)}
      data-board-loaded={column.issues.length}
      ref={useCallback(
        (node: HTMLElement | null) => {
          section.current = node;
          setNodeRef(node);
        },
        [setNodeRef]
      )}
      tabIndex={-1}
    >
      <header
        className={`min-h-[52px] rounded-lg border px-3 py-2 ${isOver ? selectedCardBorder : borderDefault} ${surfaceMutedBg}`}
        data-testid="board-column-header"
      >
        <div className="flex items-center justify-between gap-2">
          <StatusPill status={column.status}>{statusLabel(column.status)}</StatusPill>
          <Pill>{column.total ?? "–"}</Pill>
        </div>
      </header>
      {column.total !== 0 && column.issues.length === 0 ? (
        <LoadingSkeleton label={`Loading ${statusLabel(column.status)} cards`} />
      ) : column.issues.length === 0 ? (
        <div
          className={`mt-3 min-h-40 rounded-lg border border-dashed px-3 py-6 text-center text-xs ${textMutedOnCanvas} ${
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
          <RowWindow
            after={read.after}
            className="mt-3"
            estimate={() => CARD_PX}
            gap={CARD_GAP_PX}
            kept={kept}
            label={`${statusLabel(column.status)} cards`}
            mounts={near}
            overscan={CARD_OVERSCAN}
            pageButton={{
              read: read.read,
              reading: read.reading,
              ref: end,
              words: {
                "next-page": `Loading more ${statusLabel(column.status)} cards…`,
                ready: `Load more ${statusLabel(column.status)} cards`,
                refresh: `Refreshing ${statusLabel(column.status)} cards…`,
              },
            }}
            reads={onScreen}
            rowKey={(issue) => issue.key}
            rows={column.issues}
            sharedScroll={cardHeights}
            total={column.total}
          >
            {(issue) => (
              <BoardRow
                firstScreen={issue === column.issues[0]}
                issue={issue}
                onFocus={onCardFocus}
                unread={issueIsUnread(issue, userState?.[issue.key]?.last_read_seq ?? 0)}
              />
            )}
          </RowWindow>
        </SortableContext>
      )}
    </section>
  );
});

const BoardLaneRow = memo(function BoardLaneRow({
  boardLane,
  dragging,
  isCollapsed,
  kept,
  onCardFocus,
  userState,
  scope,
}: {
  boardLane: BoardLane;
  dragging: boolean;
  isCollapsed: (status: IssueStatus) => boolean;
  kept: readonly string[];
  onCardFocus: (key: string) => void;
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
        className={`mb-2 flex items-center gap-2 text-xs font-semibold ${textSecondaryOnSurface}`}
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
                kept={cardsIn(column, kept)}
                key={column.status}
                lane={boardLane.lane}
                onCardFocus={onCardFocus}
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

const EMPTY_ATTRIBUTE = "data-board-empty";
const EMPTY_SELECTOR = `[${EMPTY_ATTRIBUTE}]`;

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
  const [dragged, setDragged] = useState<string | null>(null);
  const [focused, setFocused] = useState<string | null>(null);
  const [wanted, setWanted] = useState<string | null>(null);
  const dragging = dragged !== null;
  const kept = useMemo(
    () => [dragged, focused, wanted].filter((key) => key !== null),
    [dragged, focused, wanted]
  );
  const onCardFocus = useCallback((key: string) => {
    setFocused(key);
    setWanted(null);
  }, []);
  const boardRef = useRef<HTMLElement>(null);
  const clickBelongsToDrop = useRef(false);
  const { pathname } = usePageAddress();
  const pushed = useNavigationType() === NavigationType.Push;
  const startBoardLoad = useEffectEvent(() =>
    startFirstLoad(
      { kind: "board", lanes, project },
      firstLoadTrigger(pathname, { opening: openedBy, pushed })
    )
  );
  useEffect(() => startBoardLoad(), []);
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
  const liftCard = ({ active }: DragStartEvent) => {
    clickBelongsToDrop.current = true;
    closeRefPreview();
    setDragged(String(active.id));
  };
  const landCard = () => {
    clickBelongsToDrop.current = true;
    setDragged(null);
  };
  const { columns, boardLanes } = useMemo(() => {
    const columnsForLane = (lane?: PriorityLane): BoardColumn[] =>
      issueStatuses.map((status) => {
        const view =
          projection.snapshot[boardCellId({ status, ...(lane === undefined ? {} : { lane }) })];
        return { status, issues: view?.cards ?? [], total: view?.count };
      });
    return {
      columns: lanes ? [] : columnsForLane(),
      boardLanes: lanes
        ? priorityLanes.map((lane) => ({ lane, columns: columnsForLane(lane) }))
        : [],
    };
  }, [lanes, projection.snapshot]);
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
  const moveFocus = useRef<FocusClaim | null>(null);
  const stopMoveAnswers = useRef<(() => void) | null>(null);
  const focusedInCard = useRef<{
    column: string;
    element: Element;
    key: string;
    landing: string;
    status: IssueStatus;
  } | null>(null);
  const pickedCard = useRef<PickedCard | null>(null);
  const followsPriorityPick = usePriorityPick();
  const lastPressedKey = useRef<string | null>(null);
  const questionTookFocusFrom = useRef<Element | null>(null);
  const boardNode = (selector: string) => boardRef.current?.querySelector<HTMLElement>(selector);
  const listOpenIn = (key: string): boolean =>
    boardNode(`${cardSelector(key)} ${PRIORITY_TRIGGER_SELECTOR}[aria-expanded="true"]`) != null;
  const endFollow = (): void => {
    stopMoveAnswers.current?.();
    moveFocus.current = null;
    endPick(pickedCard, moveFocus);
  };
  const nextFocus = useRef<{
    held: HTMLElement;
    laneId: string | null;
    status: IssueStatus;
    shown: number;
    move?: { key: string; status: IssueStatus; lane: PriorityLane | undefined };
  } | null>(null);
  const neighbourPress = useRef<object | null>(null);
  const laneColumnSelector = (status: IssueStatus, laneId: string | null): string =>
    laneId === null
      ? `[data-board-column="${status}"]`
      : `[data-board-column="${status}"][data-board-lane="${laneId}"]`;
  const readerScrolled = (): boolean =>
    pickedCard.current?.scrolled === true || theReaderIsScrolling();
  const landForPick = (landing: HTMLElement, inTheCard: boolean): void => {
    if (readerScrolled() || (!inTheCard && inSightNow(landing, new Map()))) focusNoScroll(landing);
    else landWhole(landing);
  };
  const nextPageMayBring = (claim: FocusClaim, shownBefore: number): boolean => {
    if (boardNode(cardSelector(claim.key)) == null) {
      const readsOn = boardNode(`${claim.column} [data-window-next]`) != null;
      return readsOn && pickedCard.current?.scrolled !== true;
    }
    if (readerScrolled()) return false;
    const card = boardNode(`${claim.column} ${cardSelector(claim.key)}`) ?? null;
    const row = closestMatching(card, `[${WINDOW_ROW_ATTRIBUTE}]`);
    return row !== null && Number(row.dataset.index) >= shownBefore;
  };
  const pickAnswered = (): void => {
    const picked = pickedCard.current;
    const claim = moveFocus.current;
    if (picked !== null && claim !== null && claim.move === undefined) {
      const shown = Number(boardNode(claim.column)?.dataset.boardLoaded ?? 0);
      if (nextPageMayBring(claim, shown)) {
        picked.shownBeforeNextPage = shown;
        return;
      }
    }
    endPick(pickedCard, moveFocus);
  };
  const followPick = ({ key, status }: { key: string; status: IssueStatus }): void => {
    if (pickedCard.current?.key === key) return;
    endFollow();
    const stopScrolls = watchTheReadersScroll((scrolled) => {
      picked.scrolled ||= scrolled;
    });
    const statuses = new Set([status]);
    const stopAnswers = followCardAnswers(queryClient, scope, { key, statuses }, pickAnswered);
    const picked: PickedCard = {
      key,
      scrolled: false,
      stop: () => {
        stopScrolls();
        stopAnswers();
      },
    };
    pickedCard.current = picked;
  };
  const readPickedCardLoss = (): boolean => {
    const lost = focusedInCard.current;
    if (lost === null || lost.element.isConnected || !focusOnDocument()) return false;
    const picked =
      pickedCard.current?.key === lost.key ||
      (!lost.element.matches(`${CARD_SELECTOR}, ${ISSUE_LINK}`) && followsPriorityPick(lost));
    if (!picked) return false;
    focusedInCard.current = null;
    followPick(lost);
    moveFocus.current = {
      column: lost.column,
      held: lost.element,
      key: lost.key,
      landing: lost.landing,
    };
    return readMoveFocusLoss();
  };
  const readMoveFocusLoss = (): boolean => {
    const claim = moveFocus.current;
    if (claim === null) return readPickedCardLoss();
    if (listOpenIn(claim.key)) return false;
    const shownBefore = pickedCard.current?.shownBeforeNextPage;
    const stands =
      document.activeElement === claim.held || (!claim.held.isConnected && focusOnDocument());
    if (!stands || (shownBefore !== undefined && !nextPageMayBring(claim, shownBefore))) {
      moveFocus.current = null;
      if (shownBefore !== undefined) endPick(pickedCard, moveFocus);
      return readPickedCardLoss();
    }
    const drawn = boardNode(claim.landing) ?? boardNode(cardSelector(claim.key)) ?? null;
    const landing = drawn ?? boardNode(projection.empty ? EMPTY_SELECTOR : claim.column) ?? null;
    if (landing !== null && landing !== document.activeElement) {
      claim.held = landing;
      if (claim.move === undefined) {
        landForPick(landing, drawn !== null);
      } else {
        landing.focus({ preventScroll: claim.move.scrolled });
        claim.move.at = claim.move.where();
      }
    }
    if (claim.move === undefined && drawn !== null) {
      moveFocus.current = null;
      if (shownBefore !== undefined) endPick(pickedCard, moveFocus);
    }
    return landing !== null && document.activeElement === landing;
  };
  useFocusLossOwner(boardRef, readMoveFocusLoss);
  // biome-ignore lint/correctness/useExhaustiveDependencies: the names left out read refs alone, and a second run would end the follow of a card.
  useEffect(() => {
    const leaves = ({ target, type }: Event) => {
      if (type === "focusin" && target !== nextFocus.current?.held) nextFocus.current = null;
      const key = pickedCard.current?.key ?? moveFocus.current?.key;
      if (key === undefined || target === moveFocus.current?.held) return;
      const card = boardNode(cardSelector(key));
      const inTheCard = target instanceof Node && card?.contains(target) === true;
      if (!inTheCard && !listOpenIn(key)) endFollow();
    };
    document.addEventListener("focusin", leaves, true);
    document.addEventListener("pointerdown", leaves, true);
    return () => {
      document.removeEventListener("focusin", leaves, true);
      document.removeEventListener("pointerdown", leaves, true);
      endFollow();
    };
  }, []);
  // biome-ignore lint/correctness/useExhaustiveDependencies: the names left out read refs, the client and the scope, which are listed.
  useEffect(() => {
    if (!scope.lanes) return;
    return writesOf(queryClient).subscribe(() => {
      const focused = focusedInCard.current;
      if (focused !== null && followsPriorityPick(focused)) followPick(focused);
    }, [{ kind: issueFieldWrite.name }]);
  }, [queryClient, scope]);

  useLayoutEffect(() => {
    readMoveFocusLoss();
  });
  // biome-ignore lint/correctness/useExhaustiveDependencies: the drawn cards are what this effect is of, and it runs with the functions of that draw.
  useLayoutEffect(() => {
    const issueKey = pickedCard.current?.key;
    if (issueKey === undefined) return;
    const focused = document.activeElement;
    if (focused instanceof HTMLElement && cardAround(focused)?.dataset.boardCard === issueKey) {
      landForPick(focused, true);
    }
  }, [columns, boardLanes, isCollapsed, projection.reading]);
  const boardCard = (key: string) => boardNode(cardSelector(key));
  const focusCard = (key: string) => {
    const card = boardCard(key);
    if (card == null) setWanted(key);
    else card.focus();
  };
  const focusWanted = useEffectEvent((key: string) => {
    const card = boardCard(key);
    card?.focus();
    card?.scrollIntoView({ block: "center", inline: "nearest" });
    setWanted(null);
  });
  useLayoutEffect(() => {
    if (wanted !== null) focusWanted(wanted);
  }, [wanted]);
  const focusFirstNew = useEffectEvent(() => {
    const next = nextFocus.current;
    if (next === null) return;
    if (document.activeElement !== next.held) {
      nextFocus.current = null;
      return;
    }
    const cards = focusedLaneColumns(next.laneId).find(({ status }) => status === next.status);
    const firstNew = cards?.issues[next.shown];
    if (firstNew !== undefined) {
      nextFocus.current = null;
      if (next.move === undefined) {
        focusCard(firstNew.key);
      } else {
        const { key, status, lane } = next.move;
        moveWithFocus(key, { status, insertionIndex: next.shown }, lane, "keys");
      }
    }
  });
  // biome-ignore lint/correctness/useExhaustiveDependencies: `projection.snapshot` is the trigger: a column's first new card can be focused only once the cards the board shows have changed
  useLayoutEffect(() => focusFirstNew(), [projection.snapshot]);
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
  const crossPage = (
    column: BoardColumn,
    laneId: string | null,
    move?: { key: string; status: IssueStatus; lane: PriorityLane | undefined }
  ): boolean => {
    const more = boardNode(`${laneColumnSelector(column.status, laneId)} [data-window-next]`);
    const held = document.activeElement;
    if (more == null || more.dataset.windowNext === "refresh" || !(held instanceof HTMLElement)) {
      return false;
    }
    nextFocus.current = { held, laneId, move, shown: column.issues.length, status: column.status };
    if (more.dataset.windowNext === "ready") more.click();
    return true;
  };
  const rove = (key: RoveKey) => {
    nextFocus.current = null;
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
      active.index === cell.issues.length - 1 &&
      crossPage(cell, laneId)
    ) {
      return;
    }
    const target = focusTarget(laneColumns, isCollapsed, active, key);
    const issue =
      target.index === null
        ? undefined
        : laneColumns.find((entry) => entry.status === target.status)?.issues[target.index];
    if (issue === undefined) boardNode(laneColumnSelector(target.status, laneId))?.focus();
    else focusCard(issue.key);
  };
  const move = (direction: MoveDirection) => {
    nextFocus.current = null;
    const pressed = cardAround(document.activeElement);
    const key = pressed?.dataset.boardCard;
    if (pressed === null || key === undefined) {
      return;
    }
    const laneId = currentLaneId();
    const laneColumns = focusedLaneColumns(laneId);
    const lane = laneId === null ? undefined : laneFromKey(laneId);
    const from = laneColumns.find((column) => column.issues.some((card) => card.key === key));
    if (
      direction === "down" &&
      from?.issues.at(-1)?.key === key &&
      crossPage(from, laneId, { key, status: from.status, lane })
    ) {
      return;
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
    const pressed = boardCard(key);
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
    const claim = () => (moveFocus.current?.move?.press === press ? moveFocus.current : null);
    const ours = (node: Element | null): node is Element =>
      inTheCard(node) || (node !== null && node === claim()?.held);
    const pressedIn = columnAround(pressed ?? null)?.dataset.boardColumn ?? target.status;
    const claimFocus = (held: Element, scrolled: boolean) => {
      const movedThrough = moveFocus.current?.move?.statuses ?? [];
      const statuses = new Set([...movedThrough, pressedIn, target.status]);
      moveFocus.current = {
        column: laneColumnSelector(target.status, lane === undefined ? null : laneKey(lane)),
        held,
        key,
        landing: claim()?.landing ?? cardSelector(key),
        move: { at: where(), press, scrolled, statuses, where },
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
    const restored = () => {
      if (lastPressedKey.current !== key) return;
      const own = claim();
      const active = listOpenIn(key) ? (own?.held ?? null) : document.activeElement;
      if (!ours(active)) {
        if (own !== null) moveFocus.current = null;
        return;
      }
      claimFocus(active, (own?.move?.scrolled ?? false) || movedSince(own?.move?.at ?? pressedAt));
    };
    const listener = { placed, restored };
    const moved =
      lanes && lane !== undefined
        ? moveCardToLane(key, target.status, lane, target.insertionIndex, listener)
        : moveCard(key, target.status, target.insertionIndex, listener);
    void moved.finally(() => {
      const own = claim();
      if (own?.move === undefined) return;
      stopMoveAnswers.current?.();
      const { statuses } = own.move;
      stopMoveAnswers.current = followCardAnswers(queryClient, scope, { key, statuses }, () => {
        if (claim() !== null) moveFocus.current = null;
      });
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
          endFollow();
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
                data-control={CONTROL.chip}
                label="Unclaimed"
                onClick={() => filters.setUnclaimed(!filters.unclaimed)}
                selected={filters.unclaimed}
              />
              <Chip
                data-control={CONTROL.chip}
                label="Roots only"
                onClick={() => filters.setRoots(!filters.roots)}
                selected={filters.roots}
              />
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
        if (!event.currentTarget.contains(target)) return;
        const card = cardAround(target);
        const key = card?.dataset.boardCard;
        const column = columnAround(target);
        if (card === null || key === undefined || column === null) {
          focusedInCard.current = null;
          return;
        }
        const landing = `${cardSelector(key)} ${partOf(card, target)}`.trimEnd();
        focusedInCard.current = {
          column: laneColumnSelector(
            column.dataset.boardColumn as IssueStatus,
            column.dataset.boardLane ?? null
          ),
          element: target,
          key,
          landing,
          status: column.dataset.boardColumn as IssueStatus,
        };
        const claim = moveFocus.current;
        if (claim?.move !== undefined && claim.key === key) {
          claim.held = target;
          claim.landing = landing;
        }
      }}
      ref={boardRef}
    >
      {error === undefined ? null : (
        <div
          aria-live="assertive"
          className={`mb-4 rounded-lg border px-4 py-3 text-sm ${card} ${textPrimaryOnSurface}`}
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
          marks={{ [EMPTY_ATTRIBUTE]: "" }}
          tabIndex={-1}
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
                  kept={kept}
                  key={laneKey(boardLane.lane)}
                  onCardFocus={onCardFocus}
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
                      kept={cardsIn(column, kept)}
                      key={column.status}
                      onCardFocus={onCardFocus}
                      scope={scope}
                      userState={userState.data}
                    />
                  )
                )}
              </div>
            </div>
          )}
        </DndContext>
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
