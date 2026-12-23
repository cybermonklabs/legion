import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { http } from "msw";

import { answerRequests } from "../__tests__/network";
import { boardCountQuery } from "./board-reads";

const cell = { status: "done" } as const;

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
      return Response.json({ items: [], total: 24, limit: 1, offset: 0 });
    })
  );
  try {
    await expect(client.fetchQuery(boardCountQuery("CORE", { q: "work" }, cell))).resolves.toBe(24);
    expect(sent).toEqual([
      "?q=work&project=CORE&status=done&limit=1&offset=0",
      "?q=work&project=CORE&status=done&limit=1&offset=0",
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
