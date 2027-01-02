import { expect, test } from "bun:test";
import type { IssueSummary } from "@legion/contracts";
import { InfiniteQueryObserver, QueryClient } from "@tanstack/react-query";
import { http } from "msw";

import { cardBehind } from "../__tests__/board-reads";
import { issueListAnswer } from "../__tests__/issue-list-answers";
import { issueSummary } from "../__tests__/issue-picks";
import { answerRequests } from "../__tests__/network";
import { type BoardFilters, boardCountQuery, boardPageQuery } from "./board-reads";

const cell = { status: "done" } as const;

const card = (number: number, place = number): IssueSummary => ({
  ...issueSummary,
  key: `CORE-${number}`,
  rank: String(place).padStart(4, "0"),
  status: "done",
});

function columnOf(rows: IssueSummary[], filters: BoardFilters = {}) {
  const client = new QueryClient();
  const observer = new InfiniteQueryObserver(client, {
    ...boardPageQuery("CORE", filters, cell),
    enabled: false,
    retry: false,
  });
  const column = {
    rows,
    sent: [] as URLSearchParams[],
    first: () => observer.refetch({ throwOnError: true }),
    more: () => observer.fetchNextPage({ throwOnError: true }),
    result: () => observer.getCurrentResult(),
    keys: () =>
      observer.getCurrentResult().data?.pages.map(({ items }) => items?.map(({ key }) => key)),
    end() {
      observer.destroy();
      client.clear();
    },
  };
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      column.sent.push(new URL(request.url).searchParams);
      return Response.json(issueListAnswer(column.rows, request.url));
    })
  );
  return column;
}

const keysOf = (rows: readonly IssueSummary[]) => rows.map(({ key }) => key);

test("a Board filter refused by the old server retries with the same filter", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const sent: string[] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const query = new URL(request.url).search;
      sent.push(query);
      if (sent.length === 1) {
        return Response.json(
          { code: "QUERY_KEY_UNKNOWN", error: "Unknown query key", key: "q" },
          { status: 400 }
        );
      }
      return Response.json({ items: [], total: 24, next: null });
    })
  );
  try {
    await expect(
      client.fetchQuery(boardCountQuery("CORE", { q: "work" }, cell))
    ).resolves.toMatchObject({ total: 24 });
    expect(sent).toEqual([
      "?q=work&project=CORE&status=done&sort=status&limit=0",
      "?q=work&project=CORE&status=done&sort=status&limit=0",
    ]);
  } finally {
    client.clear();
  }
});

test("an unrelated unknown query key is not a Board rollout signal", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let sent = 0;
  answerRequests(
    http.get("/api/v2/issues", () => {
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

test("the Board's reads of a project that the server hides name that project alone, and bring no card and no count", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const named: string[][] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const projects = new URL(request.url).searchParams.getAll("project");
      named.push(projects);
      return Response.json(
        projects.join() === "PRIVATE"
          ? { items: [], total: 0, next: null }
          : { items: [{ key: "PRIVATE-1", title: "Private card" }], total: 1, next: null }
      );
    })
  );
  try {
    expect(await client.fetchQuery(boardCountQuery("PRIVATE", {}, cell))).toMatchObject({
      total: 0,
    });
    const { pages } = await client.fetchInfiniteQuery(boardPageQuery("PRIVATE", {}, cell));
    expect(pages).toEqual([{ items: [], total: 0, next: null }]);
    expect(named).toEqual([["PRIVATE"], ["PRIVATE"]]);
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
      http.get("/api/v2/issues", ({ request }) => {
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
          next: null,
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

test.each([50, 75])(
  "a second-page outage restarts at the first page with %i free cards",
  async (count) => {
    const client = new QueryClient();
    const observer = new InfiniteQueryObserver(client, {
      ...boardPageQuery("CORE", { claim: "takeable" }, cell),
      enabled: false,
      retry: false,
    });
    const sent: string[] = [];
    const lapsed = Array.from({ length: 25 }, (_, i) => card(1001 + i, 26 + i));
    const free = Array.from({ length: count }, (_, i) => card(i + 1, i < 25 ? i + 1 : i + 26));
    const takeable = [...free, ...lapsed];
    answerRequests(
      http.get("/api/v2/issues", ({ request }) => {
        const query = new URL(request.url).searchParams;
        const claim = query.get("claim");
        const behind = cardBehind(query);
        sent.push(`${claim}:${behind ?? "first"}`);
        if (claim === "takeable" && behind !== undefined) {
          return Response.json(
            { code: "ENVOY_UNAVAILABLE", error: "Roster lost" },
            { status: 503 }
          );
        }
        return Response.json(issueListAnswer(claim === "unclaimed" ? free : takeable, request.url));
      })
    );
    try {
      await observer.refetch({ throwOnError: true });
      const fallback = await observer.fetchNextPage({ throwOnError: true });
      expect(fallback.data?.pages).toMatchObject([{ total: count, items: free.slice(0, 50) }]);
      expect(fallback.data?.pageParams).toEqual([null]);
      expect(fallback.hasNextPage).toBe(count > 50);
      const tail = count > 50 ? await observer.fetchNextPage({ throwOnError: true }) : fallback;
      expect(tail.data?.pages.flatMap((page) => page.items?.map((row) => row.key) ?? [])).toEqual(
        free.map((row) => row.key)
      );
      expect(sent).toEqual([
        "takeable:first",
        "takeable:CORE-1025",
        "unclaimed:first",
        ...(count > 50 ? ["unclaimed:CORE-50"] : []),
      ]);
    } finally {
      observer.destroy();
      client.clear();
    }
  }
);

const column120 = () => Array.from({ length: 120 }, (_, i) => card(i + 1));

test("a column of three pages reads each card once, in order, and ends at the last one", async () => {
  const cards = column120();
  const column = columnOf([...cards].reverse());
  try {
    await column.first();
    expect((await column.more()).hasNextPage).toBe(true);
    expect((await column.more()).hasNextPage).toBe(false);
    expect(column.keys()).toEqual([
      keysOf(cards.slice(0, 50)),
      keysOf(cards.slice(50, 100)),
      keysOf(cards.slice(100)),
    ]);
    expect(column.sent.map(cardBehind)).toEqual([undefined, "CORE-50", "CORE-100"]);
    expect(column.sent.filter((query) => query.has("offset"))).toEqual([]);
  } finally {
    column.end();
  }
});

test.each([
  {
    change: "moves into",
    after: (cards: IssueSummary[]) => [card(110, 0), ...cards.filter((_, i) => i !== 109)],
    last: keysOf([...column120().slice(100, 109), ...column120().slice(110)]),
  },
  {
    change: "leaves",
    after: (cards: IssueSummary[]) => cards.filter((_, i) => i !== 9),
    last: keysOf(column120().slice(100)),
  },
])(
  "a card that $change the first page between two page reads costs no other card its place",
  async ({ after, last }) => {
    const cards = column120();
    const column = columnOf(cards);
    try {
      await column.first();
      column.rows = after(cards);
      await column.more();
      await column.more();
      expect(column.keys()).toEqual([
        keysOf(cards.slice(0, 50)),
        keysOf(cards.slice(50, 100)),
        last,
      ]);
    } finally {
      column.end();
    }
  }
);

test("a refresh of a three-page column reads three pages again, each from the fresh page before it", async () => {
  const cards = column120();
  const column = columnOf(cards);
  try {
    await column.first();
    await column.more();
    await column.more();
    column.sent.length = 0;
    column.rows = [card(121, 0), ...cards];
    await column.first();
    const { data, hasNextPage } = column.result();
    const fresh = keysOf(column.rows);
    expect(column.keys()).toEqual([fresh.slice(0, 50), fresh.slice(50, 100), fresh.slice(100)]);
    expect(column.sent.map(cardBehind)).toEqual([undefined, "CORE-49", "CORE-99"]);
    expect(data?.pageParams).toEqual([
      null,
      { next: data?.pages[0]?.next ?? "", page: 1 },
      { next: data?.pages[1]?.next ?? "", page: 2 },
    ]);
    expect(hasNextPage).toBe(false);
  } finally {
    column.end();
  }
});
