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

function servePriorities(rows: readonly PriorityRow[]): URLSearchParams[] {
  const asked: URLSearchParams[] = [];
  answerRequests(
    http.get("/api/v2/priorities", ({ request }) => {
      const query = new URL(request.url).searchParams;
      asked.push(query);
      return Response.json({
        ...pageOf(rows, query),
        priority_work_parked: { count: 2 },
        work_under_no_priority: { count: 3 },
      } satisfies PrioritiesV2);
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
    "limit=200&offset=200",
    "limit=200&offset=400",
  ]);
});

test("the priorities summary asks for the two counts and no priority", async () => {
  const asked = servePriorities([row(0)]);

  const read = await queryClient().fetchQuery(prioritySummaryQuery(["CORE", "DSP"]));

  expect(read.items).toEqual([]);
  expect(read.work_under_no_priority.count).toBe(3);
  expect(asked.map(String)).toEqual(["project=CORE&project=DSP&limit=0"]);
});

test("a priority's history holds every act past the route's largest page, newest first", async () => {
  const acts = Array.from({ length: 250 }, (_, index) => act(index));
  answerRequests(
    http.get("/api/v2/priorities/:id/acts", ({ params, request }) =>
      params["id"] === "p1"
        ? Response.json(pageOf(acts, new URL(request.url).searchParams) satisfies PageOfPriorityAct)
        : Response.json({ code: "PRIORITY_NOT_FOUND", error: "no priority" }, { status: 404 })
    )
  );

  expect(await queryClient().fetchQuery(priorityHistoryQuery("p1"))).toEqual(acts);
});
