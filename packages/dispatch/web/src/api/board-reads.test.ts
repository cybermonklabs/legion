import { expect, test } from "bun:test";
import { InfiniteQueryObserver, QueryClient } from "@tanstack/react-query";
import { http } from "msw";

import { answerRequests } from "../__tests__/network";
import { boardCountQuery, boardPageQuery } from "./board-reads";
import type { IssueSummary } from "./types";

const cell = { status: "done" } as const;

test("a Board filter refused by the old server retries with the same filter", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const sent: string[] = [];
  answerRequests(
    http.get("/api/v2/projects/CORE/issues", ({ request }) => {
      const query = new URL(request.url).search;
      sent.push(query);
      if (sent.length === 1) {
        return Response.json(
          { code: "QUERY_KEY_UNKNOWN", error: "Unknown query key", key: "q" },
          { status: 400 }
        );
      }
      return Response.json({ items: [], total: 24, limit: 1, offset: 0 });
    })
  );
  try {
    await expect(
      client.fetchQuery(boardCountQuery("CORE", { q: "work" }, cell))
    ).resolves.toMatchObject({ total: 24 });
    expect(sent).toEqual([
      "?q=work&status=done&limit=1&offset=0",
      "?q=work&status=done&limit=1&offset=0",
    ]);
  } finally {
    client.clear();
  }
});

test("an unrelated unknown query key is not a Board rollout signal", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let sent = 0;
  answerRequests(
    http.get("/api/v2/projects/CORE/issues", () => {
      sent += 1;
      return Response.json(
        { code: "QUERY_KEY_UNKNOWN", error: "Unknown query key", key: "project" },
        { status: 400 }
      );
    })
  );
  try {
    await expect(
      client.fetchQuery(boardCountQuery("CORE", { q: "work" }, cell))
    ).rejects.toMatchObject({ code: "QUERY_KEY_UNKNOWN" });
    expect(sent).toBe(1);
  } finally {
    client.clear();
  }
});

test("a full member outside a private project gets no Board cards or counts", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let globalReads = 0;
  answerRequests(
    http.get("/api/v2/issues", () => {
      globalReads += 1;
      return Response.json({
        items: [{ key: "PRIVATE-1", title: "Private card" }],
        total: 1,
        limit: 1,
        offset: 0,
      });
    }),
    http.get("/api/v2/projects/PRIVATE/issues", () =>
      Response.json({ code: "PROJECT_NOT_FOUND", error: "Project not found" }, { status: 404 })
    )
  );
  try {
    await expect(client.fetchQuery(boardCountQuery("PRIVATE", {}, cell))).rejects.toMatchObject({
      code: "PROJECT_NOT_FOUND",
    });
    await expect(
      client.fetchInfiniteQuery(boardPageQuery("PRIVATE", {}, cell))
    ).rejects.toMatchObject({ code: "PROJECT_NOT_FOUND" });
    expect(globalReads).toBe(0);
  } finally {
    client.clear();
  }
});

for (const refusal of ["ENVOY_UNAVAILABLE", "ENVOY_REFILLING"] as const) {
  test(`an Unclaimed Board keeps cards without a claim during ${refusal}`, async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const filters = { claim: "takeable" } as const;
    const seen: (string | null)[] = [];
    answerRequests(
      http.get("/api/v2/projects/CORE/issues", ({ request }) => {
        const query = new URL(request.url).searchParams;
        const claim = query.get("claim");
        seen.push(claim);
        if (claim === "takeable")
          return Response.json(
            { code: refusal, error: "Could not read the roster" },
            { status: 503 }
          );
        if (claim !== "unclaimed")
          return Response.json({ error: "A held issue might escape this query" }, { status: 400 });
        return Response.json({
          items: [{ key: "CORE-1", claim: null }],
          total: 1,
          limit: Number(query.get("limit")),
          offset: 0,
        });
      })
    );
    const warning = refusal === "ENVOY_REFILLING" ? "refilling" : "unreachable";
    try {
      await expect(
        client.fetchQuery(boardCountQuery("CORE", filters, cell))
      ).resolves.toMatchObject({ total: 1, claimWarning: warning });
      const { pages } = await client.fetchInfiniteQuery(boardPageQuery("CORE", filters, cell));
      expect(pages[0]).toMatchObject({
        items: [{ key: "CORE-1", claim: null }],
        total: 1,
        claimWarning: warning,
      });
      expect(seen).toEqual(["takeable", "unclaimed", "takeable", "unclaimed"]);
    } finally {
      client.clear();
    }
  });
}

test.each([50, 75])("a second-page outage restarts at zero with %i free cards", async (count) => {
  const client = new QueryClient();
  const observer = new InfiniteQueryObserver(client, {
    ...boardPageQuery("CORE", { claim: "takeable" }, cell),
    enabled: false,
    retry: false,
  });
  const sent: string[] = [];
  const free = Array.from({ length: count }, (_, i) => ({ key: `CORE-${i + 1}`, claim: null }));
  const takeable = [
    ...free.slice(0, 25),
    ...Array.from({ length: 25 }, (_, i) => ({ key: `LAPSED-${i + 1}` })),
    ...free.slice(25),
  ];
  answerRequests(
    http.get("/api/v2/projects/CORE/issues", ({ request }) => {
      const query = new URL(request.url).searchParams;
      const claim = query.get("claim");
      const offset = Number(query.get("offset"));
      sent.push(`${claim}:${offset}`);
      if (claim === "takeable" && offset > 0) {
        return Response.json({ code: "ENVOY_UNAVAILABLE", error: "Roster lost" }, { status: 503 });
      }
      const rows = claim === "unclaimed" ? free : takeable;
      return Response.json({
        items: rows.slice(offset, offset + 50),
        total: rows.length,
        offset,
        limit: 50,
      });
    })
  );
  try {
    await observer.refetch({ throwOnError: true });
    const fallback = await observer.fetchNextPage({ throwOnError: true });
    expect(fallback.data?.pages).toMatchObject([
      { offset: 0, total: count, items: free.slice(0, 50) },
    ]);
    expect(fallback.hasNextPage).toBe(count > 50);
    const tail = count > 50 ? await observer.fetchNextPage({ throwOnError: true }) : fallback;
    expect(tail.data?.pages.flatMap((page) => page.items?.map((row) => row.key) ?? [])).toEqual(
      free.map((row) => row.key)
    );
    expect(sent).toEqual([
      "takeable:0",
      "takeable:50",
      "unclaimed:0",
      ...(count > 50 ? ["unclaimed:50"] : []),
    ]);
  } finally {
    observer.destroy();
    client.clear();
  }
});

test("a Board column read again that lost the roster goes on from the cards of its restart", () => {
  const page = { items: [], limit: 2, offset: 0 };
  const rows = (...keys: string[]) => keys.map((key) => ({ key })) as IssueSummary[];
  const restart = {
    ...page,
    claimWarning: "unreachable",
    items: rows("CORE-1", "CORE-2"),
    total: 3,
  } as const;
  const pages = [{ ...page, items: rows("CORE-1", "CORE-2"), total: 5 }, restart];
  expect(
    boardPageQuery("CORE", { claim: "takeable" }, cell).getNextPageParam(restart, pages, 2, [0, 2])
  ).toEqual({ offset: 2, warning: "unreachable" });
});
