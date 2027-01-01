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
import { cardsInPages, withCardByRank } from "./board-lanes";
import { issueStatuses, laneColumnId, priorityLanes } from "./board-model";
import type { BoardMoveView } from "./board-moves";

export const boardCellId = ({ status, lane }: BoardCellAddress) =>
  lane === undefined ? `status:${status}` : laneColumnId(status, lane);

const COLUMN_CELLS = issueStatuses.map((status) => ({ status }));
const LANE_CELLS = priorityLanes.flatMap((lane) =>
  issueStatuses.map((status) => ({ status, lane }))
);

const addressSet = (scope: BoardReadScope): readonly BoardCellAddress[] =>
  scope.lanes ? LANE_CELLS : COLUMN_CELLS;

const belongsIn = ({ status, lane }: BoardCellAddress, card: IssueSummary) =>
  card.status === status && (lane === undefined || issuePriority(card).level === lane);

const cellDrawing = (cell: BoardCellAddress, card: IssueSummary) =>
  boardCellId(cell.lane === undefined ? cell : { ...cell, lane: issuePriority(card).level });

interface CellCards {
  readonly cell: BoardCellAddress;
  readonly cards: IssueSummary[];
}

function cellCards(client: QueryClient, scope: BoardReadScope): CellCards[] {
  return addressSet(scope).map((cell) => ({
    cell,
    cards: cardsInPages(
      client.getQueryData<BoardPages>(boardPageQuery(scope.project, scope.filters, cell).queryKey)
    ),
  }));
}

function cardHomes(cells: readonly CellCards[]): Map<string, string> {
  const homes = new Map<string, string>();
  for (const { cell, cards } of cells) {
    const id = boardCellId(cell);
    for (const card of cards) {
      if (belongsIn(cell, card) || !homes.has(card.key)) homes.set(card.key, id);
    }
  }
  return homes;
}

function drawnCards(cells: readonly CellCards[]): Map<string, IssueSummary[]> {
  const homes = cardHomes(cells);
  const drawn = new Map<string, IssueSummary[]>();
  const waiting: { readonly card: IssueSummary; readonly id: string }[] = [];
  for (const { cell, cards } of cells) {
    const home = boardCellId(cell);
    const own = cards.filter((card) => {
      if (belongsIn(cell, card)) return true;
      if (homes.get(card.key) !== home) return false;
      const id = cellDrawing(cell, card);
      if (id !== home) waiting.push({ card, id });
      return id === home;
    });
    drawn.set(home, own.length === cards.length ? cards : own);
  }
  for (const { card, id } of waiting) drawn.set(id, withCardByRank(drawn.get(id) ?? [], card));
  return drawn;
}

export function cachedBoardCards(client: QueryClient, scope: BoardReadScope): IssueSummary[] {
  const drawn = [...drawnCards(cellCards(client, scope)).values()].flat();
  const last = new Map(drawn.map((card) => [card.key, card]));
  return drawn.filter((card) => last.get(card.key) === card);
}

interface CellSnapshot {
  readonly cards: IssueSummary[];
  readonly count: number | undefined;
  readonly error: Error | null;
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
    cell,
    id: boardCellId(cell),
    count: hashKey(boardCountQuery(project, filters, cell).queryKey),
    page: hashKey(boardPageQuery(project, filters, cell).queryKey),
  }));
  const hashes = new Set(cells.flatMap(({ count, page }) => [count, page]));
  let previous: BoardProjection | undefined;
  const states = new Map<
    string,
    { readonly active: boolean; readonly data: unknown; readonly error: Error | null }
  >();
  const read = () => {
    let changed = previous === undefined;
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
    const loaded = cells.map((each) => {
      const page = states.get(each.page);
      const pages = page?.active ? (page.data as BoardPages | undefined) : undefined;
      return { ...each, cards: cardsInPages(pages), count: states.get(each.count), page, pages };
    });
    const drawn = drawnCards(loaded);
    const snapshot: Record<string, CellSnapshot> = {};
    let total = 0;
    let awaiting = 0;
    let error: Error | null = null;
    let claimWarning: BoardClaimWarning | undefined;
    for (const { cards, count, id, page, pages } of loaded) {
      const latest = pages?.pages.at(-1);
      const counted = count?.data as BoardCount | undefined;
      const size = latest?.total ?? counted?.total;
      claimWarning ??= page?.active ? latest?.claimWarning : counted?.claimWarning;
      const failure = (page?.active ? page.error : count?.error) ?? null;
      total += size ?? 0;
      awaiting += Number(size === undefined && failure === null);
      error ??= failure;
      const own = drawn.get(id) ?? cards;
      snapshot[id] = {
        cards: own,
        count: size === undefined ? undefined : size + own.length - cards.length,
        error: failure,
      };
    }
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
  const cells = cellCards(client, scope);
  const homes = cardHomes(cells);
  const unmoved = new Set(previous);
  const moved = new Set(next.filter((card) => !unmoved.has(card)).map(({ key }) => key));
  const othersAsNow = (pages: BoardPages): BoardPages => {
    const now = new Map(cachedBoardCards(client, scope).map((card) => [card.key, card]));
    const asNow = (card: IssueSummary) =>
      moved.has(card.key) ? card : (now.get(card.key) ?? card);
    return {
      ...pages,
      pages: pages.pages.map((page) => ({ ...page, items: page.items?.map(asNow) ?? null })),
    };
  };
  for (const { cell, cards } of cells) {
    const id = boardCellId(cell);
    const pagesKey = boardPageQuery(scope.project, scope.filters, cell).queryKey;
    const countKey = boardCountQuery(scope.project, scope.filters, cell).queryKey;
    const own = (card: IssueSummary) => homes.get(card.key) === id && belongsIn(cell, card);
    const before = previous.filter(own);
    const after = next.filter((card) => (moved.has(card.key) ? belongsIn(cell, card) : own(card)));
    const drawnElsewhere = cards.filter((card) => !own(card));
    const leaving = drawnElsewhere.filter(({ key }) => moved.has(key)).length;
    if (
      before.length === after.length &&
      before.every((row, index) => row === after[index]) &&
      leaving === 0
    )
      continue;
    touched.push(cell);
    const pages = client.getQueryData<BoardPages>(pagesKey);
    const count = client.getQueryData(countKey);
    const change = after.length - before.length - leaving;
    if (pages !== undefined) {
      void client.cancelQueries({ queryKey: pagesKey, exact: true });
      client.setQueryData<BoardPages>(pagesKey, {
        pageParams: pages.pageParams,
        pages: pages.pages.map((page) => ({
          ...page,
          items: (page.items ?? [])
            .filter((card) => !own(card) && !moved.has(card.key))
            .reduce(withCardByRank, after.slice(page.offset, page.offset + page.limit)),
          total: page.total + change,
        })),
      });
      restores.push(() => {
        client.setQueryData(pagesKey, othersAsNow(pages));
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
