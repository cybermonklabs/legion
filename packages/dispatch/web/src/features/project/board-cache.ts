import { hashKey, notifyManager, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useMemo, useSyncExternalStore } from "react";

import {
  type BoardCellAddress,
  type BoardClaimWarning,
  type BoardCount,
  type BoardPages,
  type BoardReadScope,
  boardCountQuery,
  boardPageQuery,
} from "../../api/board-reads";
import type { IssueSummary } from "../../api/types";
import { issuePriority } from "../issue/issue-priority";
import { issueStatuses, laneColumnId, priorityLanes } from "./board-model";
import type { BoardMoveView } from "./board-moves";

export const boardCellId = ({ status, lane }: BoardCellAddress) =>
  lane === undefined ? `status:${status}` : laneColumnId(status, lane);

const COLUMN_CELLS = issueStatuses.map((status) => ({ status }));
const LANE_CELLS = priorityLanes.flatMap((lane) =>
  issueStatuses.map((status) => ({ status, lane }))
);
const NO_CARDS: IssueSummary[] = [];

export function cardsInPages(data: BoardPages | undefined): IssueSummary[] {
  if (data === undefined) return NO_CARDS;
  if (data.pages.length === 1) return data.pages[0]?.items ?? NO_CARDS;
  const byKey = new Map<string, IssueSummary>();
  for (const page of data.pages) {
    for (const card of page.items ?? NO_CARDS) byKey.set(card.key, card);
  }
  return [...byKey.values()];
}

const addressSet = (scope: BoardReadScope): readonly BoardCellAddress[] =>
  scope.lanes ? LANE_CELLS : COLUMN_CELLS;

export function cachedBoardCards(client: QueryClient, scope: BoardReadScope): IssueSummary[] {
  return addressSet(scope).flatMap((cell) =>
    cardsInPages(
      client.getQueryData<BoardPages>(boardPageQuery(scope.project, scope.filters, cell).queryKey)
    )
  );
}

interface CellSnapshot {
  readonly cards: IssueSummary[];
  readonly count: number | undefined;
  readonly error: Error | null;
}

interface LaneMove {
  readonly card: IssueSummary;
  readonly to: string;
}

function takeMovedCards(snapshot: Record<string, CellSnapshot>): LaneMove[] {
  const moved: LaneMove[] = [];
  for (const cell of LANE_CELLS) {
    const from = boardCellId(cell);
    const window = snapshot[from];
    if (window === undefined) continue;
    let remaining: IssueSummary[] | undefined;
    for (const [index, card] of window.cards.entries()) {
      const lane = issuePriority(card).level;
      if (lane === cell.lane) {
        remaining?.push(card);
        continue;
      }
      remaining ??= window.cards.slice(0, index);
      moved.push({ card, to: boardCellId({ status: cell.status, lane }) });
    }
    if (remaining !== undefined) {
      snapshot[from] = {
        ...window,
        cards: remaining,
        count:
          window.count === undefined
            ? undefined
            : window.count - window.cards.length + remaining.length,
      };
    }
  }
  return moved;
}

function placeMovedCards(snapshot: Record<string, CellSnapshot>, moved: readonly LaneMove[]): void {
  for (const { card, to } of moved) {
    const target = snapshot[to];
    if (target === undefined || target.cards.some(({ key }) => key === card.key)) continue;
    const at = target.cards.findIndex(
      (row) =>
        row.rank > card.rank ||
        (row.rank === card.rank &&
          (row.created_at > card.created_at ||
            (row.created_at === card.created_at && row.key > card.key)))
    );
    const cards = [...target.cards];
    cards.splice(at < 0 ? cards.length : at, 0, card);
    snapshot[to] = {
      ...target,
      cards,
      count: target.count === undefined ? undefined : target.count + 1,
    };
  }
}

interface BoardProjection {
  readonly snapshot: Record<string, CellSnapshot>;
  readonly loading: boolean;
  readonly reading: boolean;
  readonly empty: boolean;
  readonly error: Error | null;
  readonly claimWarning: BoardClaimWarning | undefined;
}

function watchBoardCache(client: QueryClient, scope: BoardReadScope) {
  const { project, filters } = scope;
  const cache = client.getQueryCache();
  const cells = addressSet(scope).map((cell) => ({
    id: boardCellId(cell),
    count: hashKey(boardCountQuery(project, filters, cell).queryKey),
    page: hashKey(boardPageQuery(project, filters, cell).queryKey),
  }));
  const hashes = new Set(cells.flatMap(({ count, page }) => [count, page]));
  const pageOf = new Map(cells.map(({ id, page }) => [id, page]));
  const owesAnswer = ({ to }: LaneMove): boolean => {
    const query = cache.get(pageOf.get(to) ?? "");
    if (query?.isActive() !== true) return false;
    const { fetchStatus, isInvalidated, status } = query.state;
    return fetchStatus !== "idle" || isInvalidated || status === "error";
  };
  let previous: BoardProjection | undefined;
  let moved: readonly LaneMove[] = [];
  let between: readonly LaneMove[] = [];
  const states = new Map<
    string,
    { readonly active: boolean; readonly data: unknown; readonly error: Error | null }
  >();
  const read = () => {
    let changed = previous === undefined || !between.every(owesAnswer);
    let reading = false;
    for (const hash of hashes) {
      const query = cache.get(hash);
      const state = query?.state;
      const active = query?.isActive() === true;
      reading ||= state?.fetchStatus === "fetching";
      const old = states.get(hash);
      const data = state?.data;
      const error = state?.error ?? null;
      if (old?.active === active && old.data === data && old.error === error) continue;
      changed = true;
      states.set(hash, { active, data, error });
    }
    if (!changed && previous !== undefined && previous.reading === reading) return previous;
    const snapshot: Record<string, CellSnapshot> = {};
    let awaiting = 0;
    let error: Error | null = null;
    let claimWarning: BoardClaimWarning | undefined;
    for (const cell of cells) {
      const page = states.get(cell.page);
      const count = states.get(cell.count);
      const pages = page?.active ? (page.data as BoardPages | undefined) : undefined;
      const latest = pages?.pages.at(-1);
      const counted = count?.data as BoardCount | undefined;
      const size = latest?.total ?? counted?.total;
      claimWarning ??= page?.active ? latest?.claimWarning : counted?.claimWarning;
      const failure = (page?.active ? page.error : count?.error) ?? null;
      awaiting += Number(size === undefined && failure === null);
      error ??= failure;
      snapshot[cell.id] = { cards: cardsInPages(pages), count: size, error: failure };
    }
    if (scope.lanes) {
      const held = new Set(Object.values(snapshot).flatMap(({ cards }) => cards.map((c) => c.key)));
      between = moved.filter((move) => !held.has(move.card.key) && owesAnswer(move));
      moved = [...takeMovedCards(snapshot), ...between];
      placeMovedCards(snapshot, moved);
    }
    const total = Object.values(snapshot).reduce((sum, { count }) => sum + (count ?? 0), 0);
    previous = {
      snapshot,
      loading: awaiting > 0,
      reading,
      empty: awaiting === 0 && total === 0 && error === null,
      error,
      claimWarning,
    };
    return previous;
  };
  return {
    read,
    subscribe: (changed: () => void) => {
      const notify = notifyManager.batchCalls(changed);
      return cache.subscribe(({ query, type }) => {
        if (hashes.has(query.queryHash) && type !== "observerResultsUpdated") notify();
      });
    },
  };
}

export function useBoardProjection(scope: BoardReadScope): BoardProjection {
  const client = useQueryClient();
  const watch = useMemo(() => watchBoardCache(client, scope), [client, scope]);
  return useSyncExternalStore(watch.subscribe, watch.read, watch.read);
}

interface MoveReceipt {
  readonly cells: readonly BoardCellAddress[];
  readonly restore: () => void;
}

export function placeInBoardCache(
  client: QueryClient,
  scope: BoardReadScope,
  next: readonly IssueSummary[],
  previous: readonly IssueSummary[]
): MoveReceipt {
  const touched: BoardCellAddress[] = [];
  const restores: (() => void)[] = [];
  const cells = addressSet(scope).map((cell) => ({
    cell,
    pagesKey: boardPageQuery(scope.project, scope.filters, cell).queryKey,
    countKey: boardCountQuery(scope.project, scope.filters, cell).queryKey,
  }));
  const home = new Map<string, string>();
  for (const { cell, pagesKey } of cells) {
    for (const card of cardsInPages(client.getQueryData<BoardPages>(pagesKey))) {
      home.set(card.key, boardCellId(cell));
    }
  }
  const prior = new Map(previous.map((issue) => [issue.key, issue]));
  const inCell = (cell: BoardCellAddress, issue: IssueSummary) =>
    issue.status === cell.status &&
    (cell.lane === undefined || issuePriority(issue).level === cell.lane);
  const stays = (issue: IssueSummary) => {
    const was = prior.get(issue.key);
    return (
      was !== undefined &&
      was.status === issue.status &&
      issuePriority(was).level === issuePriority(issue).level
    );
  };
  for (const { cell, pagesKey, countKey } of cells) {
    const id = boardCellId(cell);
    const belongs = (issue: IssueSummary) => {
      const held = home.get(issue.key);
      return held !== undefined && stays(issue) ? held === id : inCell(cell, issue);
    };
    const before = previous.filter(belongs);
    const after = next.filter(belongs);
    if (before.length === after.length && before.every((row, index) => row === after[index]))
      continue;
    touched.push(cell);
    const pages = client.getQueryData<BoardPages>(pagesKey);
    const count = client.getQueryData(countKey);
    const change = after.length - before.length;
    if (pages !== undefined) {
      void client.cancelQueries({ queryKey: pagesKey, exact: true });
      client.setQueryData<BoardPages>(pagesKey, {
        pageParams: pages.pageParams,
        pages: pages.pages.map((page) => ({
          ...page,
          items: after.slice(page.offset, page.offset + page.limit),
          total: page.total + change,
        })),
      });
      restores.push(() => {
        client.setQueryData(pagesKey, pages);
      });
    }
    if (count !== undefined && change !== 0) {
      void client.cancelQueries({ queryKey: countKey, exact: true });
      client.setQueryData(countKey, { ...count, total: count.total + change });
      restores.push(() => {
        client.setQueryData(countKey, count);
      });
    }
  }
  return {
    cells: touched,
    restore: () => {
      for (const restore of restores) restore();
    },
  };
}

export function boardMoveView(client: QueryClient, scope: BoardReadScope): BoardMoveView {
  return {
    cards: () => cachedBoardCards(client, scope),
    place: (next, previous) => {
      const placement = placeInBoardCache(client, scope, next, previous);
      return {
        restore: placement.restore,
        refresh: () =>
          Promise.all(
            placement.cells.map((cell) =>
              client.invalidateQueries({
                queryKey: boardPageQuery(scope.project, scope.filters, cell).queryKey.slice(0, -1),
              })
            )
          ),
      };
    },
  };
}
