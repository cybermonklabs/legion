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
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { CSSProperties, ReactNode, RefObject } from "react";
import {
  createContext,
  memo,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { projectIssuesQuery, projectIssuesQueryKey, userStateQuery } from "../../api/queries";
import type { IssueSummary, UserState } from "../../api/types";
import { AttentionBadge } from "../../components/Badge";
import { useOpenedGroups } from "../../components/CappedGroup";
import { Chip } from "../../components/Chip";
import { ControlRow } from "../../components/ControlRow";
import { EmptyState } from "../../components/EmptyState";
import { focusedPress } from "../../components/held-press";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { MultiSelect } from "../../components/MultiSelect";
import { PanelTrigger } from "../../components/PanelTrigger";
import { Pill, StatusPill } from "../../components/Pill";
import { useNestedPanels } from "../../components/useNestedPanels";
import { copyText } from "../../lib/clipboard";
import {
  cardHoverBorder,
  enabledCardHoverBorder,
  hasFocusVisibleRing,
  selectedCardBg,
  selectedCardBorder,
  surfaceMutedHoverBg,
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
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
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
  placesIn,
  type RoveKey,
} from "./board-keys";
import {
  type BoardColumn,
  type BoardLane,
  dropTarget,
  groupIssuesByLane,
  groupIssuesByStatus,
  type IssueStatus,
  issueStatuses,
  laneColumnId,
  laneDropTarget,
  laneFromKey,
  laneKey,
  laneLabel,
  moveIssue,
  moveIssueToLane,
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
/** Where focus lands after a board move draws the card in its new place (falling back to the
 *  destination column or collapsed rail when the card is not drawn): `"card"` for moves matching
 *  Shift+J/K/H/L, `"move"` for every other Move menu placement. */
type MoveFocusTarget = "card" | "move";

interface BoardMoveTarget {
  readonly status: IssueStatus;
  readonly lane?: PriorityLane;
  readonly insertionIndex: number;
}

interface BoardMoveMenuValue {
  readonly allIssues: readonly IssueSummary[];
  readonly boardLanes: readonly BoardLane[];
  readonly columns: readonly BoardColumn[];
  readonly isCollapsed: (status: IssueStatus) => boolean;
  readonly isVisible: (issue: IssueSummary) => boolean;
  readonly lanes: boolean;
  readonly moveTo: (
    key: string,
    target: BoardMoveTarget,
    focusOn: MoveFocusTarget,
    moveButton?: HTMLElement | null
  ) => void;
  readonly visible: readonly IssueSummary[];
}

const BoardMoveMenuContext = createContext<BoardMoveMenuValue | null>(null);

const BOARD_MOVE_MARKS = { "data-board-move": "" } as const;

function MoveIcon(): ReactNode {
  return (
    <svg
      aria-hidden="true"
      className="size-3.5"
      fill="none"
      stroke="currentColor"
      viewBox="0 0 16 16"
    >
      <path
        d="M8 2.5v11M5 5.5 8 2.5l3 3M5 10.5l3 3 3-3"
        strokeLinecap="round"
        strokeLinejoin="round"
        strokeWidth="1.5"
      />
    </svg>
  );
}

/**
 * The Move menu's open panel, mounted only while open so closed cards do not subscribe to board
 * list updates. Its sections, top to bottom: Steps (`Move <KEY> up` and `Move <KEY> down` side by
 * side), Lane (five priority-lane radios when swimlanes are on), Status (the nine lifecycle status
 * radios) and Place (every valid insertion slot in the chosen destination cell). Lane and status
 * picks stage the destination without writing; pressing a live step or Place button closes the
 * panel and runs `moveTo` once.
 */
function BoardCardMovePanel({
  close,
  issue,
  moveButton,
}: {
  close: () => void;
  issue: IssueSummary;
  moveButton: () => HTMLElement | null;
}): ReactNode {
  const menu = useContext(BoardMoveMenuContext);
  const id = useId();
  const priority = issuePriority(issue);
  const currentLane = priority.level;
  const currentStatus = issue.status as IssueStatus;
  const [targetLane, setTargetLane] = useState<PriorityLane>(currentLane);
  const [targetStatus, setTargetStatus] = useState<IssueStatus>(currentStatus);
  if (menu === null) {
    return null;
  }
  const { allIssues, boardLanes, columns, isCollapsed, isVisible, lanes, moveTo, visible } = menu;
  const currentColumns = lanes
    ? (boardLanes.find((entry) => entry.lane === currentLane)?.columns ?? [])
    : columns;
  const upTarget = keyboardMove(currentColumns, issue.key, "up");
  const downTarget = keyboardMove(currentColumns, issue.key, "down");
  const inheritedPriority = priority.own === null && priority.level !== null;
  const destLane = lanes ? targetLane : undefined;
  const places = placesIn(visible, issue, targetStatus, destLane, isCollapsed);
  const sameLane = !lanes || targetLane === currentLane;

  const focusForPlace = (insertionIndex: number): MoveFocusTarget => {
    if (!sameLane) return "move";
    const matchesKey = (["up", "down", "prev", "next"] as const).some((direction) => {
      const keyTarget = keyboardMove(currentColumns, issue.key, direction);
      return (
        keyTarget !== undefined &&
        keyTarget.status === targetStatus &&
        keyTarget.insertionIndex === insertionIndex
      );
    });
    return matchesKey ? "card" : "move";
  };

  const step = (target: { status: IssueStatus; insertionIndex: number } | undefined) => {
    if (target === undefined) return;
    const trigger = moveButton();
    close();
    moveTo(
      issue.key,
      {
        insertionIndex: target.insertionIndex,
        lane: lanes ? currentLane : undefined,
        status: target.status,
      },
      "card",
      trigger
    );
  };

  const stepClass = `flex min-h-[24px] min-w-[24px] flex-1 items-center justify-center rounded border px-2 py-1 text-xs font-medium outline-none focus-visible:ring-2 ${focusVisibleRing} ${borderDefault} ${textPrimaryOnSurface} ${enabledCardHoverBorder} refused:cursor-default refused:opacity-40`;
  const legendClass = `px-2 pb-1 text-xs font-semibold tracking-wide uppercase ${textMutedOnCanvas}`;

  return (
    <div className="flex flex-col gap-1">
      <div className="flex gap-1 p-1">
        <button
          aria-label={`Move ${issue.key} up`}
          className={stepClass}
          type="button"
          {...focusedPress(upTarget === undefined, () => step(upTarget))}
        >
          Up
        </button>
        <button
          aria-label={`Move ${issue.key} down`}
          className={stepClass}
          type="button"
          {...focusedPress(downTarget === undefined, () => step(downTarget))}
        >
          Down
        </button>
      </div>
      {lanes ? (
        <fieldset className="py-1">
          <legend className={legendClass}>Lane</legend>
          <div className="flex flex-wrap gap-1 px-1">
            {priorityLanes.map((lane) => {
              const held = lane === null && inheritedPriority;
              const chosen = targetLane === lane;
              return (
                <label
                  className={`inline-flex min-h-[24px] min-w-[24px] items-center justify-center rounded border px-2 py-0.5 text-xs has-focus-visible:ring-2 ${hasFocusVisibleRing} ${
                    held
                      ? `cursor-default opacity-40 ${borderDefault} ${textSecondaryOnCanvas}`
                      : chosen
                        ? `cursor-pointer font-semibold ${selectedCardBorder} ${selectedCardBg} ${textPrimaryOnSurface}`
                        : `cursor-pointer ${borderDefault} ${surfaceMutedHoverBg} ${textSecondaryOnCanvas}`
                  }`}
                  key={laneKey(lane)}
                >
                  <input
                    aria-disabled={held || undefined}
                    checked={chosen}
                    className="sr-only"
                    name={`${id}-lane`}
                    onChange={() => {
                      if (!held) setTargetLane(lane);
                    }}
                    onClick={(event) => {
                      event.currentTarget.focus({ preventScroll: true });
                      if (held) event.preventDefault();
                    }}
                    type="radio"
                    value={laneKey(lane)}
                  />
                  {laneLabel(lane)}
                </label>
              );
            })}
          </div>
        </fieldset>
      ) : null}
      <fieldset className="py-1">
        <legend className={legendClass}>Status</legend>
        <div className="flex flex-wrap gap-1 px-1">
          {issueStatuses.map((status) => {
            const chosen = targetStatus === status;
            return (
              <label
                className={`inline-flex min-h-[24px] min-w-[24px] cursor-pointer items-center justify-center rounded border px-2 py-0.5 text-xs has-focus-visible:ring-2 ${hasFocusVisibleRing} ${
                  chosen
                    ? `font-semibold ${selectedCardBorder} ${selectedCardBg} ${textPrimaryOnSurface}`
                    : `${borderDefault} ${surfaceMutedHoverBg} ${textSecondaryOnCanvas}`
                }`}
                key={status}
              >
                <input
                  checked={chosen}
                  className="sr-only"
                  name={`${id}-status`}
                  onChange={() => setTargetStatus(status)}
                  onClick={(event) => event.currentTarget.focus({ preventScroll: true })}
                  type="radio"
                  value={status}
                />
                {statusLabel(status)}
              </label>
            );
          })}
        </div>
      </fieldset>
      <fieldset className="py-1">
        <legend className={legendClass}>Place</legend>
        <div className="flex flex-col gap-1 px-1">
          {places.map((place) => {
            const planned = lanes
              ? moveIssueToLane(
                  allIssues,
                  issue.key,
                  targetStatus,
                  targetLane,
                  place.insertionIndex,
                  isVisible
                )
              : moveIssue(allIssues, issue.key, targetStatus, place.insertionIndex, isVisible);
            const held = planned === undefined;
            return (
              <button
                className={`flex min-h-[24px] min-w-[24px] w-full items-center rounded border px-2 py-1 text-left text-xs [overflow-wrap:anywhere] outline-none focus-visible:ring-2 ${focusVisibleRing} ${borderDefault} ${textPrimaryOnSurface} ${enabledCardHoverBorder} refused:cursor-default refused:opacity-40`}
                key={place.insertionIndex}
                type="button"
                {...focusedPress(held, () => {
                  const trigger = moveButton();
                  const focusOn = focusForPlace(place.insertionIndex);
                  close();
                  moveTo(
                    issue.key,
                    {
                      insertionIndex: place.insertionIndex,
                      lane: destLane,
                      status: targetStatus,
                    },
                    focusOn,
                    trigger
                  );
                })}
              >
                {place.label}
              </button>
            );
          })}
        </div>
      </fieldset>
    </div>
  );
}

/**
 * The card's Move trigger and its portalled Move panel. Its wrapper stops pointer, mouse and
 * touch starts from reaching the card's whole-card drag activator (`useSortable`), like
 * `PriorityControl` does, so pressing the trigger never lifts the card.
 */
function BoardCardMoveMenu({ issue }: { issue: IssueSummary }): ReactNode {
  const [open, setOpen] = useState(false);
  const wrapperRef = useRef<HTMLDivElement>(null);
  const moveButton = () =>
    wrapperRef.current?.querySelector<HTMLElement>("[data-board-move]") ?? null;
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: stops mouse, pointer and touch starts from bubbling to the card's drag activator (`useSortable`), matching `PriorityControl`.
    <div
      className="shrink-0"
      onMouseDown={(event) => event.stopPropagation()}
      onPointerDown={(event) => event.stopPropagation()}
      onTouchStart={(event) => event.stopPropagation()}
      ref={wrapperRef}
    >
      <PanelTrigger
        align="right"
        appearance={{
          className: `inline-flex min-h-[24px] min-w-[24px] shrink-0 items-center justify-center rounded border outline-none focus-visible:ring-2 ${focusVisibleRing} ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnCanvas} ${surfaceMutedHoverBg}`,
          kind: "class",
        }}
        label={<MoveIcon />}
        onOpenChange={setOpen}
        open={open}
        title={`Move ${issue.key}`}
        triggerMarks={BOARD_MOVE_MARKS}
      >
        {(close) => <BoardCardMovePanel close={close} issue={issue} moveButton={moveButton} />}
      </PanelTrigger>
    </div>
  );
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
 * Its first line has two groups, in this order: Title (the issue's key and title link, wrapping
 * inside its own width) and Move (the `Move <KEY>` button opening the card's Move menu, at the
 * end of the line). Under its key and title, the card's row has these groups, in this order:
 * Unread (the dot), Priority, Claim, Progress (its task and child counts, together), Route (the
 * mark of a route nobody holds), Labels (the first ten, then "+N" for the rest, wrapping inside
 * their own box) and Asks (the open-asks count). Each is one flex item, so a card too narrow for
 * them moves the last group that does not fit to the next line whole. Which cards' labels the
 * reader opened is the board's (`OpenedLabelsContext`), so a card drawn again in another column
 * keeps them open.
 */
function IssueCard({ issue, unread }: { issue: IssueSummary; unread: boolean }): ReactNode {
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
      <div className="flex items-start justify-between gap-2">
        <Link
          className={`flex min-w-0 flex-1 flex-col text-sm ${linkText} ${linkHoverText}`}
          data-issue-link
          to={buildIssuePath({ key: issue.key, kind: "issue" })}
          {...referenceTriggerProps({ key: issue.key, kind: "issue" })}
        >
          <span className="max-w-full self-start font-semibold [overflow-wrap:anywhere]">
            {issue.key}
          </span>
          <span
            className={`mt-1 max-w-full self-start [overflow-wrap:anywhere] ${textPrimaryOnSurface}`}
          >
            {issue.title}
          </span>
        </Link>
        <BoardCardMoveMenu issue={issue} />
      </div>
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
        >
          Nothing here
        </div>
      ) : (
        <SortableContext
          items={column.issues.map((issue) => issue.key)}
          strategy={verticalListSortingStrategy}
        >
          <div className="mt-3 space-y-3">
            {column.issues.map((issue) => (
              <IssueCard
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
 * its search, its Filters and the chips of what narrows it, `ControlRow`), Refusal (a move the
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
  project,
  showEdges = false,
  lanes = false,
}: {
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
  const visibleIssues = useMemo(
    () => (issues.data === undefined ? [] : issues.data.filter(isVisible)),
    [issues.data, isVisible]
  );
  const columns = useMemo(
    () => (issues.data === undefined ? [] : groupIssuesByStatus(visibleIssues)),
    [issues.data, visibleIssues]
  );
  const boardLanes = useMemo(
    () => (!lanes || issues.data === undefined ? [] : groupIssuesByLane(visibleIssues)),
    [lanes, issues.data, visibleIssues]
  );
  const onDragEnd = ({ active, over }: DragEndEvent) => {
    landCard();
    const current = queryClient.getQueryData<IssueSummary[]>(queryKey);
    if (over === null || current === undefined) {
      return;
    }
    // Indices count the rendered - visible - cards, so a move sends visible neighbours.
    const visible = current.filter(isVisible);
    if (lanes) {
      const target = laneDropTarget(visible, String(active.id), String(over.id));
      if (target !== undefined) {
        void moveCardToLane(String(active.id), target.status, target.lane, target.insertionIndex);
      }
      return;
    }
    const target = dropTarget(visible, String(active.id), String(over.id));
    if (target !== undefined) {
      void moveCard(String(active.id), target.status, target.insertionIndex);
    }
  };
  /** Icebox and Done are rails - no cards to focus, still a move target - while the edges are
   *  hidden. The render below and the roving keys read the same rule. Memoised so a toggle
   *  that does not change `showEdges` leaves `BoardLaneRow`'s memo intact. */
  const isCollapsed = useCallback(
    (status: IssueStatus) => !showEdges && (status === "icebox" || status === "done"),
    [showEdges]
  );

  // One `aria-live` sentence per keyboard move; `focusAfterMove` names the card focus follows
  // once the optimistic list has rendered (a status move remounts the article under its new
  // column, so the old node cannot keep focus; a card moved into a rail has no node, and focus
  // lands on the rail). A move sets it only once it has placed the card (its `onPlaced`), and only
  // while the focus then stands in the card the press moved (`pressed`): on the card itself, or on
  // a control inside it, such as the card's link that a Tab reaches while the move's dry run is
  // out. The move draws the card in its new column, which takes that control away with the card,
  // so the focus goes with the card. A move sets it too where the rule's question took the focus
  // from that card or from a control inside it (`questionTookFocusFrom`). The question's choice
  // places the card, and the question gives the focus back where it took it from as it closes
  // (`useDialog`). The plan's `from` is the element the focus stood on in that card, or the one
  // the question took it from. Another dialog gives a move no focus, and nor does a question that
  // took the focus from the body or from another control. The move reads this as it places the
  // card, before the board draws the card in its new place and so takes the focus off that card.
  // So a move that ends without placing the card takes no focus later, and nor does a move the
  // rule's dry run checks first, placed once the dry run answers, where the reader has moved the
  // focus out of the card by then - a key to another card, a Tab out of the card, a click, a
  // click on a blank spot that leaves the focus on the body too. A move that takes no focus
  // leaves the plan of an earlier move as it is: the effect checks that plan against its own
  // press. The effect runs on the `columns`/`boardLanes` render - the announcement's own render
  // comes first, before the query observer has notified, and would focus the doomed node. It
  // moves the focus only while the focus still stands on the plan's `from`, or on the body where
  // that element's going with the card left it, or where the question's hand-back left it once
  // that element had gone.
  const [announcement, setAnnouncement] = useState("");
  const focusAfterMove = useRef<{
    focusOn: MoveFocusTarget;
    key: string;
    status: IssueStatus;
    laneId: string | null;
    from: Element | null;
  } | null>(null);
  /** The element the rule's question took the focus from as it opened, while the question is
   *  open, else `null` (`QuestionOpening`). */
  const questionTookFocusFrom = useRef<Element | null>(null);
  const boardNode = (selector: string) => boardRef.current?.querySelector<HTMLElement>(selector);
  /** The `data-board-column` selector for `status`, scoped to `laneId` (`null` outside a
   *  swimlane). */
  const laneColumnSelector = (status: IssueStatus, laneId: string | null): string =>
    laneId === null
      ? `[data-board-column="${status}"]`
      : `[data-board-column="${status}"][data-board-lane="${laneId}"]`;
  // biome-ignore lint/correctness/useExhaustiveDependencies: `columns`/`boardLanes` are the trigger, not a read; `boardNode` reads a ref
  useEffect(() => {
    const pending = focusAfterMove.current;
    if (pending === null) {
      return;
    }
    focusAfterMove.current = null;
    const { from } = pending;
    const stands = document.activeElement === from || (!from?.isConnected && focusOnDocument());
    if (!stands) return;
    const cardTarget =
      pending.focusOn === "move"
        ? boardNode(`[data-board-card="${pending.key}"] [data-board-move]`)
        : boardNode(`[data-board-card="${pending.key}"]`);
    (cardTarget ?? boardNode(laneColumnSelector(pending.status, pending.laneId)))?.focus();
  }, [columns, boardLanes]);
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
  const moveTo = (
    key: string,
    target: BoardMoveTarget,
    focusOn: MoveFocusTarget,
    moveButton?: HTMLElement | null
  ) => {
    // The card the press moves: the card holding `moveButton` (a Move menu press) or the focus
    // (a keyboard move).
    const pressed = cardAround(moveButton ?? document.activeElement);
    if (pressed === null) {
      return;
    }
    // Each move function tells `placed` (its `onPlaced`) once it has placed the card in the cache:
    // in the call itself, before its request goes out, or, for a move the rule's question checks
    // first, after the dry run or a choice of the question. So the announcement reads the
    // optimistic position - the one the user sees - and, after a choice, each other issue it
    // moved is already in its cell, so the count holds them. A move that ends without placing
    // the card (kept, cancelled or refused) says nothing and takes no focus.
    const targetLane = lanes ? target.lane : undefined;
    const targetLaneId = targetLane === undefined ? null : laneKey(targetLane);
    /** Says where the card stands now - its position and count in the visible cell, the one the
     *  user sees, or nothing while it is not in that cell - and, while the focus stands in the
     *  card the press moved, has focus follow the card (or its Move button, per D8) once the
     *  board has drawn it there (`focusAfterMove`). */
    const placed = () => {
      const column = (queryClient.getQueryData<IssueSummary[]>(queryKey) ?? []).filter(
        (issue) =>
          issue.status === target.status &&
          isVisible(issue) &&
          (targetLane === undefined || issuePriority(issue).level === targetLane)
      );
      const position = column.findIndex((issue) => issue.key === key);
      if (position !== -1) {
        setAnnouncement(announceMove(key, target.status, position + 1, column.length));
      }
      // Read now, before the query observer notifies the board: the draw that follows takes the
      // focus off the press's card, so after it a focus on the body cannot tell that draw from a
      // reader's click. A choice of the question places the card while the question is still
      // open, so `questionTookFocusFrom` still holds what the question took the focus from.
      const active = document.activeElement;
      const stood = pressed.contains(active) ? active : questionTookFocusFrom.current;
      if (pressed.contains(stood)) {
        focusAfterMove.current = {
          focusOn,
          from: stood,
          key,
          laneId: targetLaneId,
          status: target.status,
        };
      }
    };
    if (lanes && targetLane !== undefined) {
      void moveCardToLane(key, target.status, targetLane, target.insertionIndex, placed);
    } else {
      void moveCard(key, target.status, target.insertionIndex, placed);
    }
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
    const lane: PriorityLane | undefined = laneId === null ? undefined : laneFromKey(laneId);
    moveTo(key, { insertionIndex: target.insertionIndex, lane, status: target.status }, "card");
  };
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
  // list keeps the controls that did it: the search box, **Filters** over the labels and the
  // three flags, and the chips, which the trigger's panel lists at its top too. Nothing they can
  // press here makes the header taller: the bar is one line that never wraps, the chips stand in
  // it, and the filter panel is portalled over the page (`AnchoredPanel`). Show Icebox & Done and
  // Show lanes stay in the project's header.
  const controls = (
    <>
      <ControlRow
        chips={activeFilters}
        className="mb-4"
        search={{
          label: "Search issues",
          onChange: filters.setSearch,
          placeholder: "Issue key or title",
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
            </>
          ),
          count: activeFilterCount,
          focusOnOpen: pressedOpen,
          label: "Filters",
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
  // first, so it reads what the question takes the focus from (`focusAfterMove`).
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
    <section aria-label="Project board" className="min-w-0" ref={boardRef}>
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
          <EmptyState label="Empty project board" message="No issues in this project." />
        ) : (
          <EmptyState label="No matching project issues" message="No issues match these filters." />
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
  const moveMenuValue: BoardMoveMenuValue = {
    allIssues: issues.data ?? [],
    boardLanes,
    columns,
    isCollapsed,
    isVisible,
    lanes,
    moveTo,
    visible: visibleIssues,
  };
  return (
    <OpenedLabelsContext.Provider value={openedLabels}>
      <BoardMoveMenuContext.Provider value={moveMenuValue}>
        {questionDialog}
        {controls}
        {body}
      </BoardMoveMenuContext.Provider>
    </OpenedLabelsContext.Provider>
  );
}
