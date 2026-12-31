import { expect, test } from "bun:test";
import type {
  PageOfPriorityAct,
  PrioritiesV2,
  PriorityAct,
  PriorityRow,
} from "@legion/contracts/dispatch-api-v2";
import { QueryClient } from "@tanstack/react-query";
import { http } from "msw";

import { answerRequests } from "../__tests__/network";
import { prioritiesQuery, priorityHistoryQuery, prioritySummaryQuery } from "./queries";

const queryClient = () => new QueryClient({ defaultOptions: { queries: { retry: false } } });

function row(index: number): PriorityRow {
  return {
    description: "",
    id: `p${index}`,
    made_at: "2026-12-01T00:00:00Z",
    made_by: { id: "alice", kind: "user" },
    owner: "alice",
    rank: String(index).padStart(4, "0"),
    state: "live",
    title: `Priority ${index}`,
    work: {
      by_status: {},
      claimed: 0,
      closed_last_7_days: 0,
      newest_event_at: null,
      open_asks: 0,
    },
  };
}

function act(index: number): PriorityAct {
  return {
    actor: { id: "alice", kind: "user" },
    asserted: true,
    at: new Date(Date.UTC(2026, 11, 1) - index * 60_000).toISOString(),
    field: "title",
    issue: "",
    value: `Title ${index}`,
  };
}

function pageOf<Row>(rows: readonly Row[], asked: URLSearchParams) {
  const limit = Number(asked.get("limit") ?? 50);
  const offset = Number(asked.get("offset") ?? 0);
  return { items: rows.slice(offset, offset + limit), limit, offset, total: rows.length };
}

function servePriorities(
  stood: readonly PriorityRow[],
  change = (rows: readonly PriorityRow[], _request: number) => rows
): URLSearchParams[] {
  const asked: URLSearchParams[] = [];
  let rows = stood;
  answerRequests(
    http.get("/api/v2/priorities", ({ request }) => {
      const query = new URL(request.url).searchParams;
      asked.push(query);
      const answer = {
        ...pageOf(rows, query),
        priority_work_parked: { count: 2 },
        work_under_no_priority: { count: 3 },
      } satisfies PrioritiesV2;
      rows = change(rows, asked.length);
      return Response.json(answer);
    })
  );
  return asked;
}

test("the priorities read holds every priority past the route's largest page, in order", async () => {
  const rows = Array.from({ length: 401 }, (_, index) => row(index));
  const asked = servePriorities(rows);

  const read = await queryClient().fetchQuery(prioritiesQuery());

  expect(read.items?.map(({ id }) => id)).toEqual(rows.map(({ id }) => id));
  expect(read.work_under_no_priority.count).toBe(3);
  expect(read.priority_work_parked.count).toBe(2);
  expect(asked.map(String)).toEqual([
    "limit=200&offset=0",
    "limit=200&offset=199",
    "limit=200&offset=398",
  ]);
});

test("the priorities summary asks for the two counts and no priority", async () => {
  const asked = servePriorities([row(0)]);

  const read = await queryClient().fetchQuery(prioritySummaryQuery(["CORE", "DSP"]));

  expect(read.items).toEqual([]);
  expect(read.work_under_no_priority.count).toBe(3);
  expect(asked.map(String)).toEqual(["project=CORE&project=DSP&limit=0"]);
});

const swapped = (rows: readonly PriorityRow[], one: number, other: number) =>
  rows.map((kept, index) => rows[index === one ? other : index === other ? one : index] ?? kept);

test.each([
  ["ends", (rows: readonly PriorityRow[]) => rows.filter(({ id }) => id !== "p1")],
  ["is added", (rows: readonly PriorityRow[]) => [row(900), ...rows]],
  [
    "changes places with one of the next page",
    (rows: readonly PriorityRow[]) => swapped(rows, 1, 220),
  ],
] as const)(
  "the priorities read holds each priority once when one %s between two pages",
  async (_, change) => {
    const stood = Array.from({ length: 230 }, (_, index) => row(index));
    servePriorities(stood, (rows, request) => (request === 1 ? change(rows) : rows));

    const read = await queryClient().fetchQuery(prioritiesQuery());

    expect(read.items?.map(({ id }) => id)).toEqual(change(stood).map(({ id }) => id));
  }
);

test("the priorities read holds a priority that is added between the count and the rows of a full page", async () => {
  const stood = Array.from({ length: 200 }, (_, index) => row(index));
  const all = [...stood, row(200)];
  const asked: URLSearchParams[] = [];
  answerRequests(
    http.get("/api/v2/priorities", ({ request }) => {
      const query = new URL(request.url).searchParams;
      asked.push(query);
      return Response.json({
        ...pageOf(all, query),
        total: asked.length === 1 ? stood.length : all.length,
        priority_work_parked: { count: 0 },
        work_under_no_priority: { count: 0 },
      } satisfies PrioritiesV2);
    })
  );

  const read = await queryClient().fetchQuery(prioritiesQuery());

  expect(read.items?.map(({ id }) => id)).toEqual(all.map(({ id }) => id));
  expect(asked.map((query) => query.get("offset"))).toEqual(["0", "199", "0", "199"]);
});

test("the priorities read fails when the list changes in each of its three walks", async () => {
  const stood = Array.from({ length: 230 }, (_, index) => row(index));
  const asked = servePriorities(stood, (rows) => rows.slice(1));

  await expect(queryClient().fetchQuery(prioritiesQuery())).rejects.toThrow(
    "The priorities kept changing while they were read. Try again."
  );
  expect(asked).toHaveLength(6);
});

function serveHistory(stood: readonly PriorityAct[], landsAfterEachRead = false) {
  let acts = stood;
  let landed = 0;
  answerRequests(
    http.get("/api/v2/priorities/:id/acts", ({ params, request }) => {
      if (params["id"] !== "p1") {
        return Response.json({ code: "PRIORITY_NOT_FOUND", error: "no priority" }, { status: 404 });
      }
      const query = new URL(request.url).searchParams;
      const listed = query.get("sort") === "at" ? [...acts].reverse() : acts;
      const answer = pageOf(listed, query) satisfies PageOfPriorityAct;
      if (landsAfterEachRead) {
        landed += 1;
        acts = [act(-landed), ...acts];
      }
      return Response.json(answer);
    })
  );
}

test("a priority's history holds every act past the route's largest page, newest first", async () => {
  const acts = Array.from({ length: 401 }, (_, index) => act(index));
  serveHistory(acts);

  expect(await queryClient().fetchQuery(priorityHistoryQuery("p1"))).toEqual(acts);
});

test("a priority's history holds each act once while one lands after every read", async () => {
  const acts = Array.from({ length: 430 }, (_, index) => act(index));
  serveHistory(acts, true);

  expect(await queryClient().fetchQuery(priorityHistoryQuery("p1"))).toEqual([
    act(-2),
    act(-1),
    ...acts,
  ]);
});
