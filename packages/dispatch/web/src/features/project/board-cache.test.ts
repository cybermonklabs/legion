import { expect, test } from "bun:test";
import type { IssueSummary } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQueries, useQuery } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import { http } from "msw";
import { createElement, type ReactNode } from "react";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { answerRequests } from "../../__tests__/network";
import {
  type BoardCellAddress,
  type BoardPages,
  type BoardReadScope,
  boardCountQuery,
  boardPageQuery,
} from "../../api/board-reads";
import { projectsQuery } from "../../api/queries";
import { ONE_POPULATION, queryContinuation } from "../../components/row-paging";
import { issueStatuses } from "../../lib/issue-status";
import { cachedBoardCards, placeInBoardCache, useBoardProjection } from "./board-cache";
import { placeInNewLanes } from "./board-lanes";
import { moveIssue, moveIssueToLane } from "./board-model";

function issue(overrides: Partial<IssueSummary>): IssueSummary {
  return {
    advances: [],
    advances_revision: 0,
    route: null,
    repo: null,
    resolved_repo: null,
    due_date: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    key: "CORE-1",
    title: "Core work",
    status: "todo",
    priority: null,
    resolved_priority: overrides.priority ?? null,
    priority_from: null,
    rank: "U",
    labels: [],
    parent: null,
    blocked_by: [],
    needs: [],
    primary_artifact_id: "artifact-1",
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    updated_at: "2026-09-12T00:00:00Z",
    closed_at: null,
    created_by: null,
    created_at: "2026-09-12T00:00:00Z",
    last_seq: 1,
    open_asks: 0,
    progress: { tasks: null, children: null },
    ...overrides,
  };
}

const scope: BoardReadScope = { project: "CORE", filters: {}, lanes: true };

function page(items: IssueSummary[]): BoardPages {
  return {
    pageParams: [null],
    pages: [{ items, total: items.length, next: null }],
  };
}

function cell(client: QueryClient, address: BoardCellAddress): BoardPages | undefined {
  return client.getQueryData<BoardPages>(
    boardPageQuery(scope.project, scope.filters, address).queryKey
  );
}

test("a lane drop of a card shown in another lane by a pick that is out takes it from the cell that holds it", () => {
  const client = new QueryClient();
  const anchor = issue({ key: "CORE-1", priority: 0, rank: "a" });
  const picked = issue({ key: "CORE-2", priority: 1, rank: "b" });
  const seeded: [BoardCellAddress, IssueSummary[]][] = [
    [{ status: "todo", lane: 0 }, [anchor]],
    [{ status: "todo", lane: 1 }, []],
    [{ status: "todo", lane: 3 }, [picked]],
  ];
  for (const [address, items] of seeded) {
    client.setQueryData(
      boardPageQuery(scope.project, scope.filters, address).queryKey,
      page(items)
    );
  }
  const previous = cachedBoardCards(client, scope);
  const moved = moveIssueToLane(previous, "CORE-2", "todo", 0, 0);
  expect(moved).toBeDefined();

  placeInBoardCache(client, scope, moved?.issues ?? [], previous);

  const left = cell(client, { status: "todo", lane: 1 })?.pages[0];
  expect(left, "the P1 cell, which showed the card but never held it").toMatchObject({
    items: [],
    total: 0,
  });
  const held = cell(client, { status: "todo", lane: 3 })?.pages[0];
  expect(held, "the P3 cell, whose page held the card").toMatchObject({ items: [], total: 0 });
  const landed = cell(client, { status: "todo", lane: 0 })?.pages[0];
  expect(landed?.items?.map(({ key }) => key)).toEqual(["CORE-2", "CORE-1"]);
  expect(landed?.total).toBe(2);
});

function keys(client: QueryClient, address: BoardCellAddress): (string[] | undefined)[] {
  return (cell(client, address)?.pages ?? []).map(({ items }) => items?.map(({ key }) => key));
}

const behind = (items: readonly IssueSummary[]) => `/api/v2/issues?page_token=${items.at(-1)?.key}`;

function seed(
  client: QueryClient,
  lane: 0 | 3,
  pages: readonly (readonly IssueSummary[])[],
  total = pages.flat().length
): void {
  const loaded = pages.flat().length;
  client.setQueryData<BoardPages>(
    boardPageQuery(scope.project, scope.filters, { lane, status: "todo" }).queryKey,
    {
      pageParams: pages.map((_, page) =>
        page === 0 ? null : { next: behind(pages[page - 1] ?? []), page }
      ),
      pages: pages.map((items, index) => ({
        items: [...items],
        total,
        next: index + 1 < pages.length || loaded < total ? behind(items) : null,
      })),
    }
  );
}

const p0 = { lane: 0, status: "todo" } as const;
const picked = issue({ key: "CORE-9", priority: 0, rank: "m" });
const only = new Set(["CORE-9"]);
const row = (key: string, rank: string) => issue({ key, priority: 0, rank });

test("a card picked into a lane of two loaded pages stands by its rank, and the lane counts it", () => {
  const client = new QueryClient();
  seed(client, 0, [
    [row("CORE-1", "a"), row("CORE-2", "f")],
    [row("CORE-3", "k"), row("CORE-4", "t")],
  ]);
  seed(client, 3, [[picked]]);
  placeInNewLanes(client, only);
  placeInNewLanes(client, only);
  expect(keys(client, p0)).toEqual([
    ["CORE-1", "CORE-2"],
    ["CORE-3", "CORE-9", "CORE-4"],
  ]);
  expect(cell(client, p0)?.pages.map(({ total }) => total)).toEqual([5, 5]);
});

test("the list of a lane takes a card that may belong behind its loaded cards only when the whole lane is loaded", () => {
  const above = issue({ key: "CORE-1", priority: 0, rank: "a" });
  const placed = (total: number) => {
    const client = new QueryClient();
    seed(client, 0, [[above]], total);
    seed(client, 3, [[picked]]);
    placeInNewLanes(client, only);
    return keys(client, p0);
  };
  expect(placed(2), "one more card is not loaded").toEqual([["CORE-1"]]);
  expect(placed(1), "the whole lane is loaded").toEqual([["CORE-1", "CORE-9"]]);
});

test("a lane that is loaded to its last card takes two picked cards at once and then has no more to load", () => {
  const client = new QueryClient();
  seed(client, 0, [[row("CORE-1", "a"), row("CORE-2", "b")]]);
  seed(client, 3, [[picked, row("CORE-8", "n")]]);
  placeInNewLanes(client, new Set(["CORE-8", "CORE-9"]));
  expect(keys(client, p0)).toEqual([["CORE-1", "CORE-2", "CORE-9", "CORE-8"]]);
  const { pageParams, pages } = cell(client, p0) ?? { pageParams: [], pages: [] };
  const last = pages.at(-1);
  expect(last?.total).toBe(4);
  expect(
    last &&
      boardPageQuery(scope.project, scope.filters, p0).getNextPageParam(
        last,
        pages,
        null,
        pageParams
      )
  ).toBeUndefined();
});

test("a card picked into a lane whose next page is being read stays when that read answers without it", async () => {
  const client = new QueryClient();
  const page = Promise.withResolvers<BoardPages["pages"][number]>();
  seed(client, 0, [[row("CORE-1", "a"), row("CORE-2", "t")]], 3);
  seed(client, 3, [[picked]]);
  const query = {
    ...boardPageQuery(scope.project, scope.filters, p0),
    queryFn: () => page.promise,
  };
  const after = queryContinuation(
    client,
    query,
    ({ page }) => String(page),
    { data: cell(client, p0), fetchStatus: "idle" },
    ONE_POPULATION
  );
  const read = after.load("1", after.population);
  placeInNewLanes(client, only);
  page.resolve({ items: [row("CORE-3", "x")], total: 3, next: null });
  expect(await read).toBe("skipped");
  expect(keys(client, p0)).toEqual([["CORE-1", "CORE-9", "CORE-2"]]);
});

test("a pick puts no other card into the lane that answered without it", () => {
  const client = new QueryClient();
  seed(client, 0, [[]]);
  seed(client, 3, [[picked, issue({ key: "CORE-8", priority: 0, rank: "n" })]]);
  placeInNewLanes(client, only);
  expect(keys(client, p0)).toEqual([["CORE-9"]]);
});

test("a refused move after a refused pick of its neighbour leaves the neighbour in its old lane alone", () => {
  const client = new QueryClient();
  const top = issue({ key: "CORE-1", priority: 0, rank: "a" });
  const bottom = issue({ key: "CORE-2", priority: 0, rank: "z" });
  seed(client, 0, [[top, bottom]]);
  seed(client, 3, [[picked]]);
  placeInNewLanes(client, only);
  const previous = cachedBoardCards(client, scope);
  const moved = moveIssue(previous, "CORE-1", "todo", 1);
  const { restore } = placeInBoardCache(client, scope, moved?.issues ?? [], previous);
  expect(keys(client, p0)).toEqual([["CORE-9", "CORE-1", "CORE-2"]]);
  const refused = { ...picked, priority: 3, resolved_priority: 3 } as const;
  for (const lane of [0, 3] as const) {
    client.setQueryData<BoardPages>(
      boardPageQuery(scope.project, scope.filters, { lane, status: "todo" }).queryKey,
      (data) =>
        data && {
          ...data,
          pages: data.pages.map((each) => ({
            ...each,
            items: each.items?.map((card) => (card.key === "CORE-9" ? refused : card)) ?? null,
          })),
        }
    );
  }
  restore();
  const priorities = [0, 3].map((lane) =>
    cell(client, { lane: lane as 0 | 3, status: "todo" })
      ?.pages.flatMap(({ items }) => items ?? [])
      .filter(({ key }) => key === "CORE-9")
      .map(({ priority }) => priority)
  );
  expect(priorities, "CORE-9 says P3 wherever it is kept").toEqual([[3], [3]]);
  expect(cachedBoardCards(client, scope).map(({ key }) => key)).toEqual([
    "CORE-1",
    "CORE-2",
    "CORE-9",
  ]);
});

test("a next page that answers while a card picked into the loaded ones waits for its save leaves no card unread", () => {
  const client = new QueryClient();
  const query = boardPageQuery(scope.project, scope.filters, p0);
  const second = [row("CORE-3", "u"), row("CORE-4", "v")];
  seed(client, 0, [[row("CORE-1", "a"), row("CORE-2", "t")]], 5);
  seed(client, 3, [[picked]]);
  placeInNewLanes(client, only);
  client.setQueryData<BoardPages>(
    query.queryKey,
    (data) =>
      data && {
        pageParams: [null, { next: data.pages[0]?.next ?? "", page: 1 }],
        pages: [...data.pages, { items: second, total: 5, next: behind(second) }],
      }
  );
  const { pageParams, pages } = cell(client, p0) ?? { pageParams: [], pages: [] };
  const last = pages.at(-1);
  expect(
    last && query.getNextPageParam(last, pages, pageParams.at(-1) ?? null, pageParams)
  ).toEqual({ next: behind(second), page: 2 });
});

test("a move across two loaded pages keeps each card in one page, in its order, and both pages their size", () => {
  const client = new QueryClient();
  seed(
    client,
    0,
    [
      [row("CORE-1", "a"), row("CORE-2", "b")],
      [row("CORE-3", "c"), row("CORE-4", "d")],
    ],
    5
  );
  const previous = cachedBoardCards(client, scope);
  const moved = moveIssue(previous, "CORE-1", "todo", 2);
  placeInBoardCache(client, scope, moved?.issues ?? [], previous);
  expect(keys(client, p0)).toEqual([
    ["CORE-2", "CORE-3"],
    ["CORE-1", "CORE-4"],
  ]);
  expect(cell(client, p0)?.pages.map(({ total }) => total)).toEqual([5, 5]);
});

function kept(client: QueryClient, lanes: readonly (0 | 3)[]) {
  return lanes.map((lane) =>
    cell(client, { lane, status: "todo" })?.pages.map(({ items, total }) => ({
      keys: items?.map(({ key }) => key),
      total,
    }))
  );
}

test("a card moved into a lane with more cards than are loaded takes none of them off the board, and its undo leaves both lanes as they were", () => {
  const client = new QueryClient();
  seed(client, 0, [[row("CORE-1", "a"), row("CORE-2", "b")]], 3);
  seed(client, 3, [[issue({ key: "CORE-8", priority: 3, rank: "c" })]]);
  const before = kept(client, [0, 3]);
  const previous = cachedBoardCards(client, scope);
  const moved = moveIssueToLane(previous, "CORE-8", "todo", 0, 1);
  const { restore } = placeInBoardCache(client, scope, moved?.issues ?? [], previous);
  expect(kept(client, [0, 3])).toEqual([
    [{ keys: ["CORE-1", "CORE-8", "CORE-2"], total: 4 }],
    [{ keys: [], total: 0 }],
  ]);
  restore();
  expect(kept(client, [0, 3])).toEqual(before);
});

test("the undo of a move puts its card back where it stood among cards that earlier moves took out of their rank", () => {
  const client = new QueryClient();
  seed(client, 0, [[row("CORE-1", "a"), row("CORE-2", "b"), row("CORE-3", "c")]]);
  const move = (key: string, index: number) => {
    const previous = cachedBoardCards(client, scope);
    const moved = moveIssue(previous, key, "todo", index);
    return placeInBoardCache(client, scope, moved?.issues ?? [], previous);
  };
  move("CORE-3", 0);
  const { restore } = move("CORE-1", 2);
  expect(keys(client, p0)).toEqual([["CORE-3", "CORE-2", "CORE-1"]]);
  restore();
  expect(keys(client, p0)).toEqual([["CORE-3", "CORE-1", "CORE-2"]]);
});

test("the undo of a move into a column that is only counted takes the card out of the count", () => {
  const client = new QueryClient();
  const done = boardCountQuery(scope.project, scope.filters, { lane: 0, status: "done" }).queryKey;
  seed(client, 0, [[row("CORE-1", "a"), row("CORE-2", "b")]]);
  client.setQueryData(done, { total: 7 });
  const previous = cachedBoardCards(client, scope);
  const moved = moveIssueToLane(previous, "CORE-1", "done", 0, 0);
  const { restore } = placeInBoardCache(client, scope, moved?.issues ?? [], previous);
  expect(client.getQueryData(done)?.total).toBe(8);
  restore();
  expect(client.getQueryData(done)?.total).toBe(7);
  expect(kept(client, [0])).toEqual([[{ keys: ["CORE-1", "CORE-2"], total: 2 }]]);
});

async function boardWithoutIssues(project: string, listed: readonly string[]) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const board: BoardReadScope = { project, filters: {}, lanes: false };
  let projectReads = 0;
  answerRequests(
    http.get("/api/v1/projects", () => {
      projectReads += 1;
      return Response.json(listed.map((key) => ({ key, name: key })));
    }),
    http.get("/api/v2/issues", ({ request }) =>
      Response.json(
        new URL(request.url).searchParams.getAll("project").join() === project
          ? { items: [], total: 0, next: null }
          : { items: [issue({ key: `${project}-1` })], total: 1, next: null }
      )
    )
  );
  const view = renderHook(
    () => {
      useQuery(projectsQuery());
      useQueries({
        queries: issueStatuses.map((status) => boardCountQuery(project, {}, { status })),
      });
      return useBoardProjection(board);
    },
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    }
  );
  await waitFor(() => expect(projectReads).toBe(2));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  await afterFrameAndTasks();
  const { empty, error, loading, snapshot } = view.result.current;
  view.unmount();
  client.clear();
  const columns = Object.values(snapshot);
  return {
    cards: columns.flatMap(({ cards }) => cards),
    counts: columns.flatMap(({ count }) => count ?? []),
    empty,
    error,
    loading,
  };
}

test("a full member outside a private project gets no Board cards or counts, and no word that the project is empty", async () => {
  expect(await boardWithoutIssues("PRIVATE", ["CORE"])).toEqual({
    cards: [],
    counts: [],
    empty: false,
    error: null,
    loading: true,
  });
});

test("the Board of a listed project without issues says that it is empty, with a count of 0 in each column", async () => {
  expect(await boardWithoutIssues("CORE", ["CORE"])).toEqual({
    cards: [],
    counts: issueStatuses.map(() => 0),
    empty: true,
    error: null,
    loading: false,
  });
});
