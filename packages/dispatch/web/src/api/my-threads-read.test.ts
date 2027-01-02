import { expect, test } from "bun:test";
import type { MyReplyRow } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { http } from "msw";

import { answerRequests } from "../__tests__/network";
import { dashboardRepliesQuery } from "../features/dashboard/unread-replies";
import { replyRow } from "../features/threads/replies-fixture";
import { dismissedThreadsQuery, myRepliesOwnerQuery } from "./queries";

const AS_OF = "2026-10-12T02:00:00Z";

function threads(count: number, first = 0): MyReplyRow[] {
  return Array.from({ length: count }, (_, index) => {
    const at = new Date(Date.UTC(2026, 9, 12) - (first + index) * 60_000).toISOString();
    return replyRow(`thread-${first + index}`, { dismissed_at: at });
  });
}

function serve(answer: (query: URLSearchParams) => { rows: MyReplyRow[]; total: number | null }) {
  const reads: [string, string][][] = [];
  answerRequests(
    http.get("/api/v2/me/threads", ({ request }) => {
      const query = new URL(request.url).searchParams;
      reads.push([...query].sort(([a, x], [b, y]) => `${a}=${x}`.localeCompare(`${b}=${y}`)));
      const { rows, total } = answer(query);
      return Response.json({
        as_of: AS_OF,
        items: rows,
        limit: Number(query.get("limit") ?? 50),
        offset: Number(query.get("offset") ?? 0),
        total,
      });
    })
  );
  return reads;
}

function client(): QueryClient {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

test("Done reads its dismissed threads 200 at a time, each page before the last thread of the one above by its time as the route wrote it, and stops at a page that is not full", async () => {
  const last = replyRow("thread-199", { dismissed_at: "2026-10-11T20:41:00.25Z" });
  const held = [...threads(199), last, ...threads(1, 200)];
  const reads = serve((query) => ({
    rows: query.has("before") ? held.slice(200) : held.slice(0, 200),
    total: null,
  }));

  const { pages } = await client().fetchInfiniteQuery({ ...dismissedThreadsQuery(), pages: 3 });

  const page: [string, string][] = [
    ["kind", "agent"],
    ["kind", "reply"],
    ["limit", "200"],
    ["state", "dismissed"],
  ];
  expect(reads).toEqual([page, [["before", "2026-10-11T20:41:00.25Z,thread-199"], ...page]]);
  expect(pages.flatMap(({ rows }) => rows ?? [])).toEqual(held);
  expect(pages.map(({ total }) => total)).toEqual([200, 1]);
});

test("Dashboard reads every unread thread of its issue, past the largest page of the route", async () => {
  const held = threads(201);
  const reads = serve((query) => {
    const offset = Number(query.get("offset") ?? 0);
    const limit = Number(query.get("limit") ?? 50);
    return { rows: held.slice(offset, offset + limit), total: held.length };
  });

  const answer = await client().fetchQuery(dashboardRepliesQuery("CORE-1"));

  expect(reads.map((read) => Object.fromEntries(read))).toEqual([
    { issue: "CORE-1", limit: "200", offset: "0", state: "unread" },
    { issue: "CORE-1", limit: "200", offset: "199", state: "unread" },
  ]);
  expect(answer).toEqual({ as_of: AS_OF, limit: 201, offset: 0, rows: held, total: 201 });
});

test("a thread's read mark reads one page of the largest size of its owner's threads", async () => {
  const held = threads(200);
  const reads = serve(() => ({ rows: held, total: 230 }));

  const answer = await client().fetchQuery(myRepliesOwnerQuery({ issue: "CORE-1" }));

  expect(reads.map((read) => Object.fromEntries(read))).toEqual([
    { issue: "CORE-1", limit: "200" },
  ]);
  expect(answer).toEqual({ as_of: AS_OF, limit: 200, offset: 0, rows: held, total: 230 });
});
