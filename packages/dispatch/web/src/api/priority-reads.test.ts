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
import {
  listAllProjectDocuments,
  prioritiesQuery,
  priorityHistoryQuery,
  prioritySummaryQuery,
} from "./queries";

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
  change = (rows: readonly PriorityRow[]) => rows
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
      rows = change(rows);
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

test("the priorities read that finds a change in every walk fails with its text", async () => {
  servePriorities(
    Array.from({ length: 230 }, (_, index) => row(index)),
    (rows) => rows.slice(1)
  );

  await expect(queryClient().fetchQuery(prioritiesQuery())).rejects.toThrow(
    "The priorities kept changing while they were read. Try again."
  );
});

function serveHistory(
  stood: readonly PriorityAct[],
  land = (acts: readonly PriorityAct[], _read: number) => acts
) {
  let acts = stood;
  let read = 0;
  answerRequests(
    http.get("/api/v2/priorities/:id/acts", ({ params, request }) => {
      if (params["id"] !== "p1") {
        return Response.json({ code: "PRIORITY_NOT_FOUND", error: "no priority" }, { status: 404 });
      }
      const query = new URL(request.url).searchParams;
      const listed = query.get("sort") === "at" ? [...acts].reverse() : acts;
      const answer = pageOf(listed, query) satisfies PageOfPriorityAct;
      read += 1;
      acts = land(acts, read);
      return Response.json(answer);
    })
  );
}

test("a priority's history holds every act past the route's largest page, newest first", async () => {
  const acts = Array.from({ length: 401 }, (_, index) => act(index));
  serveHistory(acts);

  expect(await queryClient().fetchQuery(priorityHistoryQuery("p1"))).toEqual(acts);
});

const landsEarlier = (acts: readonly PriorityAct[], minutes: number) =>
  [...acts, { ...act(minutes), value: `Late at ${minutes}` }].sort((one, other) =>
    other.at.localeCompare(one.at)
  );

test("a priority's history that an earlier act changes in every walk fails with its text", async () => {
  const acts = Array.from({ length: 230 }, (_, index) => act(index));
  serveHistory(acts, (landed, read) => landsEarlier(landed, 150 + read / 10));

  await expect(queryClient().fetchQuery(priorityHistoryQuery("p1"))).rejects.toThrow(
    "The history kept changing while it was read. Try again."
  );
});

test("a project's documents hold every one that stays when one is deleted between two pages", async () => {
  const stood = Array.from({ length: 205 }, (_, index) => ({ id: `d${index + 1}` }));
  const left = stood.filter(({ id }) => id !== "d3");
  let documents = stood;
  answerRequests(
    http.get("/api/v2/projects/CORE/artifacts", ({ request }) => {
      const answer = pageOf(documents, new URL(request.url).searchParams);
      documents = left;
      return Response.json(answer);
    })
  );

  const read = await listAllProjectDocuments("CORE");

  expect(read.map(({ id }) => id)).toEqual(left.map(({ id }) => id));
});
