import type { IssueSummary } from "@legion/contracts";
import { hashKey, notifyManager, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useMemo, useRef, useSyncExternalStore } from "react";
import {
  type BoardCellAddress,
  type BoardClaimWarning,
  type BoardCount,
  type BoardPages,
  type BoardReadScope,
  boardCountQuery,
  boardPageQuery,
  withTotalChanged,
} from "../../api/board-reads";
import { failedRead } from "../../api/query-client";
import { holdHandOff } from "../../components/focus-place";
import { issueStatuses } from "../../lib/issue-status";
import { issuePriority } from "../issue/issue-priority";
import { cardsInPages, withCardByRank } from "./board-lanes";
import { laneColumnId, priorityLanes } from "./board-model";
import type { BoardMoveView } from "./board-moves";
import { useStillListed } from "./still-listed";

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
  readonly id: string;
  readonly cards: IssueSummary[];
}

function cellCards(client: QueryClient, scope: BoardReadScope): CellCards[] {
  return addressSet(scope).map((cell) => ({
    cell,
    id: boardCellId(cell),
    cards: cardsInPages(
      client.getQueryData<BoardPages>(boardPageQuery(scope.project, scope.filters, cell).queryKey)
    ),
  }));
}

function cardHomes(cells: readonly CellCards[]): Map<string, string> {
  const homes = new Map<string, string>();
  for (const { cell, cards, id } of cells) {
    for (const card of cards) {
      if (belongsIn(cell, card) || !homes.has(card.key)) homes.set(card.key, id);
    }
  }
  return homes;
}

function drawnCards<Cell extends CellCards>(cells: readonly Cell[]) {
  const homes = cardHomes(cells);
  const waiting: { readonly card: IssueSummary; readonly id: string }[] = [];
  const own = cells.map((each) => {
    const drawn = each.cards.filter((card) => {
      if (belongsIn(each.cell, card)) return true;
      if (homes.get(card.key) !== each.id) return false;
      const id = cellDrawing(each.cell, card);
      if (id !== each.id) waiting.push({ card, id });
      return id === each.id;
    });
    return { ...each, drawn: drawn.length === each.cards.length ? each.cards : drawn };
  });
  return own.map((each) => ({
    ...each,
    drawn: waiting
      .filter(({ id }) => id === each.id)
      .reduce((cards, { card }) => withCardByRank(cards, card), each.drawn),
  }));
}

export function cachedBoardCards(client: QueryClient, scope: BoardReadScope): IssueSummary[] {
  const cards = drawnCards(cellCards(client, scope)).flatMap(({ drawn }) => drawn);
  const last = new Map(cards.map((card) => [card.key, card]));
  return cards.filter((card) => last.get(card.key) === card);
}

interface CellSnapshot {
  readonly cards: IssueSummary[];
  readonly count: number | undefined;
}

interface BoardProjection {
  readonly snapshot: Readonly<Record<string, CellSnapshot>>;
  readonly loading: boolean;
  readonly reading: boolean;
  readonly empty: boolean;
  readonly error: Error | null;
  readonly claimWarning: BoardClaimWarning | undefined;
  readonly foundNone: boolean;
}

const NOTHING_SHOWN: Pick<BoardProjection, "empty" | "loading" | "snapshot"> = {
  empty: false,
  loading: true,
  snapshot: {},
};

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
      const error = failedRead(query)?.error ?? null;
      if (old?.active === active && old.data === data && old.error === error) continue;
      changed = true;
      states.set(hash, { active, data, error });
    }
    if (!changed && previous !== undefined) {
      if (previous.reading !== reading) previous = { ...previous, reading };
      return previous;
    }
    const loaded = cells.map((each) => {
      const page = states.get(each.page);
      const pages = page?.active ? (page.data as BoardPages | undefined) : undefined;
      return { ...each, cards: cardsInPages(pages), count: states.get(each.count), page, pages };
    });
    const snapshot: Record<string, CellSnapshot> = {};
    let total = 0;
    let answered = 0;
    let awaiting = 0;
    let error: Error | null = null;
    let claimWarning: BoardClaimWarning | undefined;
    for (const { cards, count, drawn, id, page, pages } of drawnCards(loaded)) {
      const latest = pages?.pages.at(-1);
      const counted = count?.data as BoardCount | undefined;
      const size = latest?.total ?? counted?.total;
      claimWarning ??= page?.active ? latest?.claimWarning : counted?.claimWarning;
      const failure = (page?.active ? page.error : count?.error) ?? null;
      total += size ?? 0;
      answered += Number(size !== undefined);
      awaiting += Number(size === undefined && failure === null);
      error ??= failure;
      snapshot[id] = {
        cards: drawn,
        count: size === undefined ? undefined : size + drawn.length - cards.length,
      };
    }
    previous = {
      snapshot,
      loading: awaiting > 0,
      reading,
      empty: awaiting === 0 && total === 0 && error === null,
      error,
      claimWarning,
      foundNone: answered > 0 && total === 0,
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
  const answer = useSyncExternalStore(watch.subscribe, watch.read, watch.read);
  const { error, foundNone, loading, snapshot } = answer;
  const listed = useStillListed(scope.project, foundNone && !loading ? snapshot : undefined);
  const doubted = foundNone && !listed;
  const trusted = useRef<{ readonly answer: BoardProjection; readonly scope: BoardReadScope }>(
    undefined
  );
  const kept = trusted.current?.scope === scope ? trusted.current.answer : NOTHING_SHOWN;
  useLayoutEffect(() => {
    if (!doubted) trusted.current = { answer, scope };
  }, [answer, doubted, scope]);
  const holdsFocus = doubted && !kept.loading;
  useLayoutEffect(() => (holdsFocus ? holdHandOff() : undefined), [holdsFocus]);
  if (!doubted) return answer;
  return {
    ...answer,
    empty: kept.empty && error === null,
    loading: kept.loading,
    snapshot: kept.snapshot,
  };
}

interface MoveReceipt {
  readonly cells: ReadonlySet<BoardCellAddress>;
  readonly restore: () => void;
}

export function placeInBoardCache(
  client: QueryClient,
  scope: BoardReadScope,
  next: readonly IssueSummary[],
  previous: readonly IssueSummary[]
): MoveReceipt {
  const touched = new Set<BoardCellAddress>();
  const cells = cellCards(client, scope);
  const homes = cardHomes(cells);
  const unmoved = new Set(previous);
  const placed = next.filter((card) => !unmoved.has(card));
  const moved = new Set(placed.map(({ key }) => key));
  for (const { cell, cards, id } of cells) {
    const pagesKey = boardPageQuery(scope.project, scope.filters, cell).queryKey;
    const countKey = boardCountQuery(scope.project, scope.filters, cell).queryKey;
    const own = (card: IssueSummary) => (homes.get(card.key) ?? id) === id && belongsIn(cell, card);
    const before = previous.filter(own);
    const after = next.filter((card) => (moved.has(card.key) ? belongsIn(cell, card) : own(card)));
    const leaving = cards.filter((card) => !own(card) && moved.has(card.key)).length;
    if (
      before.length === after.length &&
      before.every((row, index) => row === after[index]) &&
      leaving === 0
    )
      continue;
    touched.add(cell);
    const pages = client.getQueryData<BoardPages>(pagesKey);
    const count = client.getQueryData(countKey);
    const change = after.length - before.length - leaving;
    if (pages !== undefined) {
      let held = 0;
      const places = pages.pages.map(({ items }) => {
        const place = held;
        held += items?.filter(own).length ?? 0;
        return place;
      });
      void client.cancelQueries({ queryKey: pagesKey, exact: true });
      client.setQueryData<BoardPages>(pagesKey, {
        pageParams: pages.pageParams,
        pages: pages.pages.map((page, index) => ({
          ...withTotalChanged(page, change),
          items: (page.items ?? [])
            .filter((card) => !own(card) && !moved.has(card.key))
            .reduce(withCardByRank, after.slice(places[index], places[index + 1])),
        })),
      });
    }
    if (count !== undefined && change !== 0) {
      void client.cancelQueries({ queryKey: countKey, exact: true });
      client.setQueryData(countKey, { ...count, total: count.total + change });
    }
  }
  return {
    cells: touched,
    restore: () => {
      const now = cachedBoardCards(client, scope);
      const held = new Set(now.map(({ key }) => key));
      const drawn = [...now, ...placed.filter(({ key }) => !held.has(key))];
      const back = placed.reduce(
        (cards, card) => withMoveUndone(scope, cards, previous, card),
        drawn
      );
      for (const cell of placeInBoardCache(client, scope, back, drawn).cells) touched.add(cell);
    },
  };
}

function withMoveUndone(
  scope: BoardReadScope,
  cards: IssueSummary[],
  previous: readonly IssueSummary[],
  placed: IssueSummary
): IssueSummary[] {
  const cellOf = (card: IssueSummary) => addressSet(scope).find((cell) => belongsIn(cell, card));
  const from = previous.findIndex(({ key }) => key === placed.key);
  const was = previous[from];
  const card = cards.find(({ key }) => key === placed.key);
  if (was === undefined || card === undefined) return cards;
  const back = { ...card };
  for (const field of Object.keys(placed) as (keyof IssueSummary)[]) {
    if (card[field] === placed[field]) Object.assign(back, { [field]: was[field] });
  }
  const cell = cellOf(back);
  if (cell === cellOf(card) && cell !== cellOf(placed)) return cards;
  const below = previous
    .slice(from + 1)
    .find(
      (other) =>
        cellOf(other) === cell &&
        cards.some((each) => each.key === other.key && cellOf(each) === cell)
    );
  const others = cards.filter((other) => other !== card);
  const at = below === undefined ? others.length : others.findIndex(({ key }) => key === below.key);
  return [...others.slice(0, at), back, ...others.slice(at)];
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
            [...placement.cells].map((cell) =>
              client.invalidateQueries({
                queryKey: boardPageQuery(scope.project, scope.filters, cell).queryKey.slice(0, -1),
              })
            )
          ),
      };
    },
  };
}
