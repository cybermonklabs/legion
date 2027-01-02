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
  issueArtifactsQuery,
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
    "limit=200&offset=0",
    "limit=200&offset=199",
    "limit=200&offset=398",
  ]);
});

test("the priorities read asks once for a list of one page", async () => {
  const asked = servePriorities(Array.from({ length: 199 }, (_, index) => row(index)));

  expect((await queryClient().fetchQuery(prioritiesQuery())).items).toHaveLength(199);
  expect(asked.map(String)).toEqual(["limit=200&offset=0"]);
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
  [
    "moves down past the end of its page, the first ends and a new one is added",
    (rows: readonly PriorityRow[]) => [
      ...rows.slice(1, 199),
      ...rows.slice(200, 201),
      ...rows.slice(199, 200).map((moved) => ({ ...moved, rank: "0200a" })),
      ...rows.slice(201),
      row(900),
    ],
  ],
  [
    "moves up from the next page, the first ends and a new one is added",
    (rows: readonly PriorityRow[]) => [
      ...rows.slice(1, 100),
      ...rows.slice(220, 221),
      ...rows.slice(100, 220),
      ...rows.slice(221),
      row(900),
    ],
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
  expect(asked.map((query) => query.get("offset"))).toEqual(["0", "199", "0", "199", "0", "199"]);
});

test("the priorities read holds the list as it stands after one change during its second walk", async () => {
  const stood = Array.from({ length: 230 }, (_, index) => row(index));
  const asked = servePriorities(stood, (rows, request) => (request === 3 ? rows.slice(1) : rows));

  const read = await queryClient().fetchQuery(prioritiesQuery());

  expect(read.items?.map(({ id }) => id)).toEqual(stood.slice(1).map(({ id }) => id));
  expect(asked).toHaveLength(8);
});

test("the priorities read fails when a priority moves up between the pages of each of its walks", async () => {
  const stood = Array.from({ length: 230 }, (_, index) => row(index));
  const asked = servePriorities(stood, (rows, request) => [
    ...rows.slice(1, 100),
    ...rows.slice(220, 221),
    ...rows.slice(100, 220),
    ...rows.slice(221),
    row(900 + request),
  ]);

  await expect(queryClient().fetchQuery(prioritiesQuery())).rejects.toThrow(
    "The priorities kept changing while they were read. Try again."
  );
  expect(asked).toHaveLength(8);
});

test("the priorities read fails when the list changes in each of its three walks", async () => {
  const stood = Array.from({ length: 230 }, (_, index) => row(index));
  const asked = servePriorities(stood, (rows) => rows.slice(1));

  await expect(queryClient().fetchQuery(prioritiesQuery())).rejects.toThrow(
    "The priorities kept changing while they were read. Try again."
  );
  expect(asked).toHaveLength(6);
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

test("a priority's history holds each act once while one lands after every read", async () => {
  const acts = Array.from({ length: 430 }, (_, index) => act(index));
  serveHistory(acts, (landed, read) => [act(-read), ...landed]);

  expect(await queryClient().fetchQuery(priorityHistoryQuery("p1"))).toEqual([
    act(-2),
    act(-1),
    ...acts,
  ]);
});

const landsEarlier = (acts: readonly PriorityAct[], minutes: number) =>
  [...acts, { ...act(minutes), value: `Late at ${minutes}` }].sort((one, other) =>
    other.at.localeCompare(one.at)
  );

test("a priority's history holds an act that lands among the read ones between two pages", async () => {
  const acts = Array.from({ length: 230 }, (_, index) => act(index));
  serveHistory(acts, (landed, read) => (read === 1 ? landsEarlier(landed, 150.5) : landed));

  expect(await queryClient().fetchQuery(priorityHistoryQuery("p1"))).toEqual(
    landsEarlier(acts, 150.5)
  );
});

test("a priority's history fails when an earlier act lands in each of its three walks", async () => {
  const acts = Array.from({ length: 230 }, (_, index) => act(index));
  serveHistory(acts, (landed, read) => landsEarlier(landed, 150 + read / 10));

  await expect(queryClient().fetchQuery(priorityHistoryQuery("p1"))).rejects.toThrow(
    "The history kept changing while it was read. Try again."
  );
});

const documents = (count: number) =>
  Array.from({ length: count }, (_, index) => ({ id: `d${index + 1}` }));

function serveDocuments(
  stood: readonly { readonly id: string }[],
  change: (rows: readonly { readonly id: string }[], read: number) => typeof rows
) {
  let rows = stood;
  const asked: number[] = [];
  answerRequests(
    http.get("/api/v2/issues/CORE-1/artifacts", ({ request }) => {
      const { searchParams } = new URL(request.url);
      asked.push(Number(searchParams.get("offset")));
      const answer = pageOf(rows, searchParams);
      rows = change(rows, asked.length);
      return Response.json(answer);
    })
  );
  return asked;
}

const readDocuments = () => queryClient().fetchQuery(issueArtifactsQuery("CORE-1"));
const documentIds = async () => (await readDocuments()).map(({ id }) => id);

test("an issue's documents hold every one that stays when one is deleted between two pages", async () => {
  const stood = documents(205);
  const left = stood.filter(({ id }) => id !== "d3");
  serveDocuments(stood, () => left);

  expect(await documentIds()).toEqual(left.map(({ id }) => id));
});

test("an issue's documents are read once, each of them once, while one is added after every page", async () => {
  const stood = documents(590);
  const asked = serveDocuments(stood, (_, read) => documents(590 + read));

  const ids = await documentIds();

  expect(asked).toEqual([0, 199, 398]);
  expect(ids).toEqual(documents(592).map(({ id }) => id));
});

test("an issue's documents hold one that is added as the last page fills", async () => {
  const asked = serveDocuments(documents(399), (_, read) => documents(399 + read));

  const ids = await documentIds();

  expect(asked).toEqual([0, 199, 398]);
  expect(ids).toEqual(documents(401).map(({ id }) => id));
});

test("an issue's documents are shown, each of them once, while one is deleted in every walk", async () => {
  const stood = documents(205);
  const asked = serveDocuments(stood, (rows, read) => (read % 2 === 1 ? rows.slice(1) : rows));

  const ids = await documentIds();

  expect(asked).toEqual([0, 199, 0, 199, 0, 199]);
  expect(new Set(ids).size).toBe(ids.length);
  expect(ids.slice(0, 2)).toEqual(["d3", "d4"]);
  expect(ids.at(-1)).toBe("d205");
});

test("an issue's documents fail when a page of the last walk is refused", async () => {
  let rows = documents(205);
  let read = 0;
  answerRequests(
    http.get("/api/v2/issues/CORE-1/artifacts", ({ request }) => {
      read += 1;
      if (read === 6)
        return Response.json({ code: "FORBIDDEN", error: "refused" }, { status: 403 });
      const answer = pageOf(rows, new URL(request.url).searchParams);
      if (read % 2 === 1) rows = rows.slice(1);
      return Response.json(answer);
    })
  );

  await expect(readDocuments()).rejects.toThrow("refused");
  expect(read).toBe(6);
});
