import { useDroppable } from "@dnd-kit/core";
import { SortableContext, verticalListSortingStrategy } from "@dnd-kit/sortable";
import { replaceEqualDeep } from "@tanstack/react-query";
import type { ReactNode, RefObject } from "react";
import { memo, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

import type { BoardReadScope } from "../../api/board-reads";
import type { IssueSummary, UserState } from "../../api/types";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { IssueCard } from "../../components/list/IssueCard";
import { StatusPill } from "../../components/list/status";
import { issueIsUnread } from "../../components/list/UnreadDot";
import { Pill } from "../../components/Pill";
import { type RowHeights, RowWindow, useWindowRow } from "../../components/RowWindow";
import { selectedCardBorder, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  listFocusRing,
  surfaceMutedBg,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useBoardCellRead } from "./board-cell-read";
import {
  type BoardColumn,
  type BoardLane,
  type IssueStatus,
  laneColumnId,
  laneKey,
  laneLabel,
  type PriorityLane,
  statusLabel,
} from "./board-model";
import { CollapsedColumn } from "./CollapsedColumn";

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

export function cardsIn(column: BoardColumn, keys: readonly string[]): readonly string[] {
  const own = keys.filter((key) => column.issues.some((issue) => issue.key === key));
  return own.length === 0 ? NO_CARDS : own;
}

export const BoardColumnView = memo(function BoardColumnView({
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

export const BoardLaneRow = memo(function BoardLaneRow({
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
