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

interface CellCards {
  readonly cell: BoardCellAddress;
  readonly cards: readonly IssueSummary[];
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
    for (const card of cards) {
      if (belongsIn(cell, card) || !homes.has(card.key)) homes.set(card.key, boardCellId(cell));
    }
  }
  return homes;
}

export function cachedBoardCards(client: QueryClient, scope: BoardReadScope): IssueSummary[] {
  const cells = cellCards(client, scope);
  const homes = cardHomes(cells);
  return cells.flatMap(({ cell, cards }) =>
    cards.filter(({ key }) => homes.get(key) === boardCellId(cell))
  );
}

interface CellSnapshot {
  readonly cards: IssueSummary[];
  readonly count: number | undefined;
  readonly error: Error | null;
}

function rehomeLaneCards(snapshot: Record<string, CellSnapshot>): void {
  const moved: { card: IssueSummary; to: string }[] = [];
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
  for (const { card, to } of moved) {
    const target = snapshot[to];
    if (target === undefined || target.cards.some(({ key }) => key === card.key)) continue;
    snapshot[to] = {
      ...target,
      cards: withCardByRank(target.cards, card),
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
    const snapshot: Record<string, CellSnapshot> = {};
    let total = 0;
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
      total += size ?? 0;
      awaiting += Number(size === undefined && failure === null);
      error ??= failure;
      snapshot[cell.id] = { cards: cardsInPages(pages), count: size, error: failure };
    }
    if (scope.lanes) rehomeLaneCards(snapshot);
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
  const home = cardHomes(cells);
  const prior = new Map(previous.map((issue) => [issue.key, issue]));
  const stays = (issue: IssueSummary) => {
    const was = prior.get(issue.key);
    return (
      was !== undefined &&
      was.status === issue.status &&
      issuePriority(was).level === issuePriority(issue).level
    );
  };
  const left = new Set(next.filter((issue) => !stays(issue)).map(({ key }) => key));
  const moved = new Set(
    next.filter((issue) => prior.get(issue.key) !== issue).map(({ key }) => key)
  );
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
    const belongs = (issue: IssueSummary) => {
      const held = home.get(issue.key);
      return held !== undefined && stays(issue) ? held === id : belongsIn(cell, issue);
    };
    const before = previous.filter(belongs);
    const after = next.filter(belongs);
    const strays = cards.filter(({ key }) => home.get(key) !== id);
    if (
      before.length === after.length &&
      before.every((row, index) => row === after[index]) &&
      !strays.some(({ key }) => left.has(key))
    )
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
          total: page.total + change - strays.length,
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
