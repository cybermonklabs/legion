import { afterEach, expect, spyOn, test } from "bun:test";
import type { DragEndEvent } from "@dnd-kit/core";
import { QueryClient, QueryClientProvider, useQueries } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createElement, type ReactNode, useRef } from "react";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { issue } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, type ListIssuesV2Page, type ListIssuesV2Query } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { BOARD_MOVE_KEY, projectIssuesQuery } from "../../api/queries";
import {
  MIN_REFETCH_INTERVAL_MS,
  refreshQueries,
  trackQueryFetches,
} from "../../api/query-refresh";
import type { DispatchEvent, Issue } from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import { staleBoardMessage } from "../issue/rank-moves";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import rankFixture from "./fixtures/list-rank.json";
import { IssuesListPage } from "./IssuesListPage";
import {
  defaultListAddress,
  issuesListQueryKey,
  issuesListRankQueryKey,
  type ListAddress,
} from "./list-declaration";
import { ListMoveRows, type ListMoves, useListMoves } from "./list-moves";
import { compareListIssues, type ListIssue, listPosition } from "./list-order";
import { issueListPageQuery, type ListPage } from "./list-pages";
import { useIssueListRanks } from "./list-rank";
import { readListCapture } from "./list-test-capture";

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
});

/** This table tests cache boundaries, not server rank generation: two explicit 100-row pages
 *  with alternating projects, plus one unobserved page that no move may read or overwrite. */
function rows(count = 200): ListIssue[] {
  return Array.from({ length: count }, (_, index) => ({
    ...issue,
    key: `${index % 2 === 0 ? "A" : "B"}-${index + 1}`,
    rank: `r${String(index).padStart(4, "0")}`,
    title: `Row ${index}`,
    created_at: "2026-09-09T00:00:00Z",
    last_event_id: null,
    open_asks: 0,
    progress: { tasks: null, children: null },
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  }));
}

function page(items: ListIssue[], total = 300): ListIssuesV2Page {
  return { items, offset: 0, limit: 100, total, visible_projects: ["A", "B"] };
}

/** A page as the list holds it: its own rows after `overlap`, the last row of the page before. */
function heldPage(items: ListIssue[], overlap: ListIssue | null, total = 300): ListPage {
  return { ...page(items, total), overlap };
}

/** The rows as Dispatch holds them once a move is written: a row that no longer sorts after the
 *  row before it takes a rank just after that row's, as the server ranks a moved issue between
 *  its new neighbours. */
function ranked(rows: readonly ListIssue[], address: ListAddress): ListIssue[] {
  const held: ListIssue[] = [];
  for (const row of rows) {
    const before = held.at(-1);
    held.push(
      before !== undefined && compareListIssues(before, row, address) >= 0
        ? { ...row, rank: `${before.rank}m` }
        : row
    );
  }
  return held;
}

/** A headless instance of the real list controls, page queries and project rank writers. Keys
 *  go through KeymapProvider; drops call the very onDragEnd installed on DndContext. */
function rig(overrides: Partial<ListAddress> = {}, source = rows(), readRanks = false) {
  const address = { ...defaultListAddress, ...overrides };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  trackQueryFetches(client);
  const ranks = spyOn(api, "readDeliveryRank").mockResolvedValue(rankFixture.unread);
  let server = source;
  const original = [
    heldPage(source.slice(0, 100), null),
    heldPage(source.slice(100), source[99] ?? null),
  ];
  for (const [place, answer] of original.entries()) {
    client.setQueryData(issuesListQueryKey(address, place), answer);
  }
  const untouched = heldPage(rows(1), null);
  client.setQueryData(issuesListQueryKey(address, 2), untouched);
  // Each read by position: the server's rows after `after`. The place it reads is the page
  // after the one whose next-to-last row stands at `after`.
  const places: number[] = [];
  const reads = spyOn(api, "listIssuesV2").mockImplementation(async (sent) => {
    const { after, limit = 100 } = sent as ListIssuesV2Query;
    const from =
      after === undefined ? 0 : server.findIndex((row) => listPosition(row, address) === after) + 1;
    places.push(after === undefined ? 0 : (from + 1) / 100);
    return { ...page(server.slice(from, from + limit)), limit };
  });
  const gates: ReturnType<typeof Promise.withResolvers<Issue>>[] = [];
  const patch = answerIssuePatches().mockImplementation(() => {
    const gate = Promise.withResolvers<Issue>();
    gates.push(gate);
    return gate.promise;
  });
  let moves: ListMoves;
  function Harness(): ReactNode {
    useKeymapScope("issues");
    const root = useRef<HTMLDivElement>(null);
    const queries = useQueries({
      queries: [0, 1].map((place) => ({
        ...issueListPageQuery(address, place),
        staleTime: Infinity,
      })),
    });
    const held = queries.flatMap((query) => query.data?.items ?? []);
    useIssueListRanks(readRanks ? queries.map((query) => query.data) : []);
    moves = useListMoves(address, held, root, () => {});
    return createElement(
      "div",
      { ref: root },
      createElement(ListMoveRows, {
        moves,
        children: held.map((row) =>
          createElement(
            "button",
            {
              "data-issue-row": row.key,
              key: row.key,
              type: "button",
            },
            row.key
          )
        ),
      }),
      createElement("output", null, moves.announcement),
      moves.error === undefined ? null : createElement("p", { role: "alert" }, moves.error)
    );
  }
  const view = render(
    createElement(
      QueryClientProvider,
      { client },
      createElement(KeymapProvider, null, createElement(Harness))
    )
  );
  restores.push(() => {
    view.unmount();
    client.clear();
    reads.mockRestore();
    patch.mockRestore();
    ranks.mockRestore();
  });
  const held = () =>
    [0, 1].flatMap(
      (place) =>
        client.getQueryData<ListIssuesV2Page>(issuesListQueryKey(address, place))?.items ?? []
    );
  const press = async (index: number, direction = "J") => {
    const key = source[index]!.key;
    const row = view.container.querySelector<HTMLElement>(`[data-issue-row="${key}"]`)!;
    act(() => row.focus());
    await userEvent.setup().keyboard(`{Shift>}${direction}{/Shift}`);
  };
  const drop = async (from: number, to: number) => {
    await act(async () => {
      moves.onDragEnd({
        active: { id: source[from]!.key },
        over: { id: source[to]!.key },
      } as DragEndEvent);
    });
  };
  const answer = async (index = 0, refusal?: Error) => {
    await waitFor(() => expect(gates[index]).toBeDefined());
    const mutation = client
      .getMutationCache()
      .findAll({ mutationKey: BOARD_MOVE_KEY, status: "pending" })[0]!;
    if (refusal === undefined) server = ranked(held(), address);
    await act(async () => {
      if (refusal === undefined) gates[index]!.resolve({ ...issue, key: source[0]!.key });
      else gates[index]!.reject(refusal);
    });
    await waitFor(() => expect(mutation.state.status).not.toBe("pending"));
    await waitFor(() => expect(client.isFetching({ queryKey: ["issues-list"] })).toBe(0));
  };
  return {
    address,
    answer,
    client,
    drop,
    gates,
    held,
    original,
    patch,
    places,
    press,
    reads,
    ranks,
    source,
    untouched,
  };
}

/** The real page with explicit measurements, since happy-dom lays out no row. */
function drawPage(initialEntry = "/issues") {
  // happy-dom lays out nothing: give the virtualizer the same explicit box/row measurements
  // as IssuesListPage.test.tsx, so this row reaches the move rather than an empty window.
  for (const name of ["clientHeight", "offsetHeight"] as const) {
    const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, name);
    Object.defineProperty(HTMLElement.prototype, name, {
      configurable: true,
      get() {
        return this.dataset.index === undefined ? 800 : 64;
      },
    });
    restores.push(() => {
      if (descriptor) Object.defineProperty(HTMLElement.prototype, name, descriptor);
      else Reflect.deleteProperty(HTMLElement.prototype, name);
    });
  }
  const source = rows(10);
  const read = spyOn(api, "listIssuesV2").mockResolvedValue(page(source, 10));
  const ranks = spyOn(api, "readDeliveryRank").mockResolvedValue(rankFixture.unread);
  const gate = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockImplementation(() => gate.promise);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  trackQueryFetches(client);
  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: [initialEntry] },
      createElement(
        QueryClientProvider,
        { client },
        createElement(KeymapProvider, null, createElement(IssuesListPage))
      )
    )
  );
  restores.push(() => {
    view.unmount();
    client.clear();
    read.mockRestore();
    ranks.mockRestore();
    patch.mockRestore();
  });
  const drawn = () =>
    [...view.container.querySelectorAll("[data-issue-key]")].map((row) =>
      row.getAttribute("data-issue-key")
    );
  return { client, drawn, gate, patch, ranks, read, source, view };
}

/** This drives the real page: removing its move wiring must fail the placement assertion. */
test("M1: Shift+J places row 5 at once, but reads its ranks only after the server's page and ignores the move's equal-rank event", async () => {
  const capture = await readListCapture();
  const template = capture.refresh.find((row) => row.id === "E2")!.event;
  await onFakeClock(async () => {
    const { client, drawn, gate, patch, ranks, read, source, view } = drawPage();
    const pageAnswer = Promise.withResolvers<ListIssuesV2Page>();
    try {
      await waitFor(() => expect(drawn()).toHaveLength(10));
      await waitFor(() => expect(ranks).toHaveBeenCalledTimes(1));
      const row = view.container.querySelector<HTMLElement>(
        `[data-issue-key="${source[5]!.key}"]`
      )!;
      act(() => row.focus());
      await userOnFakeClock().keyboard("{Shift>}J{/Shift}");
      const placed = [...source];
      [placed[5], placed[6]] = [placed[6]!, placed[5]!];
      const expected = placed.map((row) => row.key);
      expect(drawn()).toEqual(expected);
      expect(row).toHaveFocus();
      await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
      expect(patch).toHaveBeenCalledWith(
        source[5]!.key,
        { rank: { after: source[6]!.key, before: source[7]!.key } },
        keyedAttempt
      );
      expect(screen.getByRole("status", { name: "Issue move" })).toHaveTextContent(
        `${source[5]!.key} → position 7 of 10`
      );
      await tick(2 * MIN_REFETCH_INTERVAL_MS);
      expect(ranks).toHaveBeenCalledTimes(1);
      expect(read).toHaveBeenCalledTimes(1);
      const server = ranked(placed, defaultListAddress);
      const moved = server.find((row) => row.key === source[5]!.key)!;
      read.mockImplementation(() => pageAnswer.promise);
      await act(async () => gate.resolve({ ...issue, key: moved.key, rank: moved.rank }));
      await tick(0);
      expect(read).toHaveBeenCalledTimes(2);
      expect(ranks).toHaveBeenCalledTimes(1);
      await act(async () => pageAnswer.resolve(page(server, 10)));
      await tick(0);
      expect(ranks.mock.calls.map(([keys]) => keys)).toEqual([
        source.map((row) => row.key),
        expected,
      ]);
      expect(drawn()).toEqual(expected);
      read.mockResolvedValue(page(server, 10));
      // The move's own event, as Dispatch sends it for the row the server's page just answered.
      const event = {
        ...template,
        issue_key: moved.key,
        project: issueProject(moved.key),
        created_at: moved.updated_at,
        payload: {
          ...template.payload,
          key: moved.key,
          number: Number(moved.key.slice(2)),
          project: issueProject(moved.key),
          title: moved.title,
          status: moved.status,
          rank: moved.rank,
          labels: moved.labels ?? [],
          assignee: moved.assignee,
          priority: moved.priority,
          resolved_priority: moved.resolved_priority,
          priority_from: moved.priority_from,
          parent: moved.parent,
          ancestors: [],
          claim: moved.claim,
          created_at: moved.created_at,
          updated_at: moved.updated_at,
          closed_at: moved.closed_at,
          changed: ["rank"],
        },
        issue_list: {
          status: moved.status,
          labels: moved.labels ?? [],
          assignee: moved.assignee,
          resolved_priority: moved.resolved_priority,
          parent: moved.parent,
          ancestors: [],
        },
      } as DispatchEvent;
      await tick(2 * MIN_REFETCH_INTERVAL_MS);
      act(() => refreshQueries(client, eventRefreshTargets(event, "alice")));
      await tick(2 * MIN_REFETCH_INTERVAL_MS);
      expect(ranks).toHaveBeenCalledTimes(2);
      expect(read).toHaveBeenCalledTimes(2);
      const different = {
        ...event,
        payload: { ...event.payload, rank: `${moved.rank}m` },
      } as DispatchEvent;
      act(() => refreshQueries(client, eventRefreshTargets(different, "alice")));
      await tick(2 * MIN_REFETCH_INTERVAL_MS);
      expect(ranks).toHaveBeenCalledTimes(3);
      expect(client.isFetching()).toBe(0);
    } finally {
      await act(async () => {
        gate.resolve(issue);
        pageAnswer.resolve(page(source, 10));
      });
      act(() => view.unmount());
      client.clear();
    }
  });
});

test("M2: Shift+K on row zero does nothing", async () => {
  const r = rig();
  await r.press(0, "K");
  expect(r.held()).toEqual(r.source);
  expect(r.patch).not.toHaveBeenCalled();
  expect(r.reads).not.toHaveBeenCalled();
});

test("M3: Shift+K on row one places it first and sends only before", async () => {
  const r = rig();
  await r.press(1, "K");
  expect(r.held()[0]?.key).toBe(r.source[1]!.key);
  await waitFor(() =>
    expect(r.patch).toHaveBeenCalledWith(
      r.source[1]!.key,
      { rank: { before: r.source[0]!.key } },
      keyedAttempt
    )
  );
  await r.answer();
});

test("M4: Shift+J on the last held row does nothing even when more pages follow", async () => {
  const r = rig();
  await r.press(199);
  expect(r.held()).toEqual(r.source);
  expect(r.patch).not.toHaveBeenCalled();
  expect(r.reads).not.toHaveBeenCalled();
});

test("M5: row 99 crosses into page one's query and both changed pages read again", async () => {
  const r = rig();
  await r.press(99);
  expect(
    r.client.getQueryData<ListIssuesV2Page>(issuesListQueryKey(r.address, 1))?.items?.[0]?.key
  ).toBe(r.source[99]!.key);
  expect(
    r.client.getQueryData<ListIssuesV2Page>(issuesListQueryKey(r.address, 0))?.items?.[99]?.key
  ).toBe(r.source[100]!.key);
  await waitFor(() =>
    expect(r.patch).toHaveBeenCalledWith(
      r.source[99]!.key,
      { rank: { after: r.source[100]!.key, before: r.source[101]!.key } },
      keyedAttempt
    )
  );
  expect(r.reads).not.toHaveBeenCalled();
  await r.answer();
  expect([...r.places].sort()).toEqual([0, 1]);
});

test("M6: dropping a1 between b1 and b2 sends the cross-project pair", async () => {
  const source = rows();
  source[2] = { ...source[2]!, key: "B-3" };
  const r = rig({}, source);
  await r.drop(0, 1);
  expect(
    r
      .held()
      .slice(0, 3)
      .map((row) => row.key)
  ).toEqual(["B-2", "A-1", "B-3"]);
  await waitFor(() =>
    expect(r.patch).toHaveBeenCalledWith(
      "A-1",
      { rank: { after: "B-2", before: "B-3" } },
      keyedAttempt
    )
  );
  await r.answer();
});

test("M7: an accepted answer reads only changed pages and shows the server's rows", async () => {
  const r = rig();
  await r.press(5);
  await r.answer();
  expect(r.places).toEqual([0]);
  expect(r.held()[6]?.key).toBe(r.source[5]!.key);
  expect(r.client.getQueryData<ListIssuesV2Page>(issuesListQueryKey(r.address, 1))).toBe(
    r.original[1]
  );
  expect(r.client.getQueryData<ListIssuesV2Page>(issuesListQueryKey(r.address, 2))).toBe(
    r.untouched
  );
});

test("M8: RANK_INPUT rolls back, says staleBoardMessage and reads changed pages again", async () => {
  const r = rig();
  await r.press(99);
  await r.answer(
    0,
    new ApiError(400, { code: "RANK_INPUT", error: "rank neighbors are not ordered" })
  );
  expect(r.held()).toEqual(r.source);
  expect(screen.getByRole("alert")).toHaveTextContent(staleBoardMessage);
  expect([...r.places].sort()).toEqual([0, 1]);
});

test("M9: another API refusal or stopped send rolls back and says the exact shared message", async () => {
  const r = rig();
  await r.press(5);
  await r.answer(0, new ApiError(403, { code: "FORBIDDEN", error: "You cannot move this issue." }));
  expect(r.held()).toEqual(r.source);
  expect(screen.getByRole("alert")).toHaveTextContent("You cannot move this issue.");
  await r.press(5);
  await r.answer(1, new SendStoppedError());
  expect(r.held()).toEqual(r.source);
  expect(screen.getByRole("alert").textContent).toBe(
    stoppedWriteNote(`the move of ${r.source[5]!.key}`, "made", {
      anew: "The board is read again from Dispatch, and moving the card again sends a new move.",
    })
  );
});

test("M10: a second Shift+J waits and plans from the first move's rows", async () => {
  const r = rig();
  await r.press(5);
  await waitFor(() => expect(r.patch).toHaveBeenCalledTimes(1));
  await r.press(5);
  expect(r.patch).toHaveBeenCalledTimes(1);
  expect(r.held()[6]?.key).toBe(r.source[5]!.key);
  await r.answer();
  await waitFor(() => expect(r.patch).toHaveBeenCalledTimes(2));
  expect(r.patch.mock.calls[1]).toEqual([
    r.source[5]!.key,
    { rank: { after: r.source[7]!.key, before: r.source[8]!.key } },
    keyedAttempt,
  ]);
  expect(r.held()[7]?.key).toBe(r.source[5]!.key);
  await r.answer(1);
});

test("M11: an event-marked page reads after the answer, never over the placed row", async () => {
  const r = rig();
  await r.press(5);
  await waitFor(() => expect(r.patch).toHaveBeenCalledTimes(1));
  act(() =>
    refreshQueries(r.client, [{ queryKey: issuesListQueryKey(r.address, 0), exact: true }])
  );
  await waitFor(() => expect(r.client.isFetching()).toBe(1));
  expect(r.reads).not.toHaveBeenCalled();
  expect(r.held()[6]?.key).toBe(r.source[5]!.key);
  await r.answer();
  expect(r.places).toEqual([0]);
});

test("M11 rank: event-marked placed keys stay unread until the server answers their page", async () => {
  await onFakeClock(async () => {
    const r = rig({}, rows(), true);
    try {
      await tick(0);
      expect(r.ranks).toHaveBeenCalledTimes(2);
      await r.drop(5, 6);
      const placed = r
        .held()
        .slice(0, 100)
        .map((row) => row.key);
      act(() =>
        refreshQueries(r.client, [{ queryKey: issuesListRankQueryKey(placed), exact: true }])
      );
      await tick(2 * MIN_REFETCH_INTERVAL_MS);
      expect(r.ranks).toHaveBeenCalledTimes(2);
      expect(r.reads).not.toHaveBeenCalled();
      await r.answer();
      await tick(0);
      expect(r.ranks.mock.calls.map(([keys]) => keys)).toEqual([
        r.source.slice(0, 100).map((row) => row.key),
        r.source.slice(100).map((row) => row.key),
        placed,
      ]);
      expect(r.places).toEqual([0]);
    } finally {
      act(() => {
        for (const restore of restores.splice(0).reverse()) restore();
      });
    }
  });
});

test("M11 rank rollback: a refusal re-enables the original keys' marked rank read before the page answers", async () => {
  await onFakeClock(async () => {
    const r = rig({}, rows(), true);
    const pageAnswer = Promise.withResolvers<ListIssuesV2Page>();
    try {
      await tick(0);
      expect(r.ranks).toHaveBeenCalledTimes(2);
      await r.drop(5, 6);
      const originalKeys = r.source.slice(0, 100).map((row) => row.key);
      act(() =>
        refreshQueries(r.client, [{ queryKey: issuesListRankQueryKey(originalKeys), exact: true }])
      );
      await tick(2 * MIN_REFETCH_INTERVAL_MS);
      expect(r.ranks).toHaveBeenCalledTimes(2);
      r.reads.mockImplementation(() => pageAnswer.promise);
      await act(async () => {
        r.gates[0]!.reject(
          new ApiError(403, { code: "FORBIDDEN", error: "You cannot move this issue." })
        );
      });
      await tick(0);
      expect(r.held()).toEqual(r.source);
      expect(r.ranks).toHaveBeenCalledTimes(3);
      expect(r.ranks.mock.calls[2]![0]).toEqual(originalKeys);
      expect(r.places).toEqual([]);
    } finally {
      await act(async () => pageAnswer.resolve(page(r.source.slice(0, 100))));
      act(() => {
        for (const restore of restores.splice(0).reverse()) restore();
      });
    }
  });
});

test("M12: priority sort has no move by key or drag and draws no drag handle", async () => {
  const { drawn, patch, source, view } = drawPage("/issues?sort=priority");
  await waitFor(() => expect(drawn()).toHaveLength(10));
  const first = view.container.querySelector<HTMLElement>(`[data-issue-key="${source[0]!.key}"]`)!;
  const second = view.container.querySelector<HTMLElement>(`[data-issue-key="${source[1]!.key}"]`)!;
  act(() => first.focus());
  const user = userEvent.setup();
  await user.keyboard("{Shift>}J{/Shift}");
  await user.pointer([
    { target: first, keys: "[MouseLeft>]", coords: { x: 10, y: 10 } },
    { target: second, coords: { x: 20, y: 80 } },
    { keys: "[/MouseLeft]" },
  ]);
  expect(drawn()).toEqual(source.map((row) => row.key));
  expect(patch).not.toHaveBeenCalled();
  expect(view.container.querySelector("[data-list-drag-handle]")).toBeNull();
});

test("M13: key and drag cannot cross a status group, while a move inside it can", async () => {
  const source = rows().map((row, index) => ({ ...row, status: index < 10 ? "triage" : "todo" }));
  const r = rig({ group: "status" }, source);
  await r.press(9);
  await r.drop(9, 10);
  expect(r.held()).toEqual(r.source);
  expect(r.patch).not.toHaveBeenCalled();
  await r.press(8);
  await waitFor(() =>
    expect(r.patch).toHaveBeenCalledWith(
      r.source[8]!.key,
      { rank: { after: r.source[9]!.key } },
      keyedAttempt
    )
  );
  await r.answer();
});

test("M14: nolabel neighbours are exactly the filtered rows shown", async () => {
  const r = rig(
    { nolabel: ["L"] },
    rows().filter((_row, index) => index !== 6)
  );
  await r.press(5);
  await waitFor(() =>
    expect(r.patch).toHaveBeenCalledWith(
      r.source[5]!.key,
      { rank: { after: r.source[6]!.key, before: r.source[7]!.key } },
      keyedAttempt
    )
  );
  expect(r.patch.mock.calls[0]?.[1]).toEqual({ rank: { after: "B-8", before: "A-9" } });
  await r.answer();
});

test("M15: moving A uses its board-move mutation key and holds A's board read", async () => {
  const r = rig();
  const board = spyOn(api, "listIssues").mockResolvedValue([]);
  restores.push(() => board.mockRestore());
  await r.press(0);
  await waitFor(() => expect(r.patch).toHaveBeenCalledTimes(1));
  expect(
    r.client
      .getMutationCache()
      .findAll({ status: "pending" })
      .map((mutation) => mutation.options.mutationKey)
  ).toEqual([["board-move", "A"]]);
  let read: Promise<unknown> = Promise.resolve();
  act(() => {
    read = r.client.fetchQuery(projectIssuesQuery("A", []));
  });
  expect(board).not.toHaveBeenCalled();
  await r.answer();
  await act(async () => {
    await read;
  });
  expect(board).toHaveBeenCalledTimes(1);
});
