import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { http } from "msw";

import { answerRequests } from "../__tests__/network";
import { dashboardRepliesQuery } from "../features/dashboard/unread-replies";
import { replyRow } from "../features/threads/replies-fixture";
import { dismissedThreadsQuery, myRepliesOwnerQuery } from "./queries";
import type { MyReplyRow } from "./types";

const AS_OF = "2026-10-12T02:00:00Z";

function threads(count: number, first = 0): MyReplyRow[] {
  return Array.from({ length: count }, (_, index) => {
    const at = new Date(Date.UTC(2026, 9, 12) - (first + index) * 60_000).toISOString();
    return replyRow(`thread-${first + index}`, { dismissed_at: at });
  });
}

function serve(answer: (query: URLSearchParams) => { rows: MyReplyRow[]; total: number | null }) {
  const reads: Record<string, string>[] = [];
  answerRequests(
    http.get("/api/v2/me/threads", ({ request }) => {
      const query = new URL(request.url).searchParams;
      reads.push(Object.fromEntries(query));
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

test("Done sends its kinds as one comma list, since the route reads only the first of repeated kinds", async () => {
  const kinds: string[][] = [];
  answerRequests(
    http.get("/api/v2/me/threads", ({ request }) => {
      kinds.push(new URL(request.url).searchParams.getAll("kind"));
      return Response.json({ as_of: AS_OF, items: [], limit: 200, offset: 0, total: null });
    })
  );

  await client().fetchInfiniteQuery(dismissedThreadsQuery());

  expect(kinds).toEqual([["reply,agent"]]);
});

test("Done reads its dismissed threads 200 at a time, each page before the last thread of the one above by its time as the route wrote it, and stops at a page that is not full", async () => {
  const last = replyRow("thread-199", { dismissed_at: "2026-10-11T20:41:00.25Z" });
  const held = [...threads(199), last, ...threads(1, 200)];
  const reads = serve((query) => ({
    rows: query.has("before") ? held.slice(200) : held.slice(0, 200),
    total: null,
  }));

  const { pages } = await client().fetchInfiniteQuery({ ...dismissedThreadsQuery(), pages: 3 });

  const page = { kind: "reply,agent", limit: "200", state: "dismissed" };
  expect(reads).toEqual([page, { ...page, before: "2026-10-11T20:41:00.25Z,thread-199" }]);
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

  const page = { issue: "CORE-1", limit: "200", state: "unread" };
  expect(reads).toEqual([
    { ...page, offset: "0" },
    { ...page, offset: "200" },
  ]);
  expect(answer.rows).toEqual(held);
});

test("a thread's read mark reads one page of the largest size of its owner's threads", async () => {
  const held = threads(200);
  const reads = serve(() => ({ rows: held, total: 230 }));

  const answer = await client().fetchQuery(myRepliesOwnerQuery({ issue: "CORE-1" }));

  expect(reads).toEqual([{ issue: "CORE-1", limit: "200" }]);
  expect(answer).toEqual({ as_of: AS_OF, limit: 200, offset: 0, rows: held, total: 230 });
});
