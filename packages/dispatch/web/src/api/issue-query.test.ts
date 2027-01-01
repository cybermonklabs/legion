import { expect, jest, test } from "bun:test";
import type { IssueSummary } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { http } from "msw";
import { tick } from "../__tests__/fake-clock";
import { issueSummary } from "../__tests__/issue-picks";
import { answerRequests } from "../__tests__/network";
import { documentIssueQuery } from "./issue-query";

const allStatuses = {
  projects: ["CORE", "OTHER"],
  labels: ["needs review", "verified"],
  statuses: [],
  priorities: [],
};

test("a document query walks the authorized list in server order across its overlapping pages", async () => {
  const sent: URLSearchParams[] = [];
  const rowCount = 513;
  const rows = Array.from(
    { length: rowCount },
    (_, index): IssueSummary & { last_event_id: number } => ({
      ...issueSummary,
      key: `${index % 2 === 0 ? "OTHER" : "CORE"}-${rowCount - index}`,
      rank: `r${index}`,
      status: index < 150 ? "todo" : "done",
      last_event_id: index + 1,
    })
  );
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const query = new URL(request.url).searchParams;
      sent.push(query);
      const limit = Number(query.get("limit"));
      const offset = Number(query.get("offset"));
      return Response.json({
        items: rows.slice(offset, offset + limit),
        total: rows.length,
        limit,
        offset,
      });
    })
  );
  const client = new QueryClient();
  try {
    expect(await client.fetchQuery(documentIssueQuery(allStatuses))).toEqual(rows);
    expect(sent.length).toBeGreaterThan(1);
    expect(sent[0]?.get("offset")).toBe("0");
    for (const [index, request] of sent.entries()) {
      expect(request.getAll("project")).toEqual(["CORE", "OTHER"]);
      expect(request.getAll("label")).toEqual(["needs review", "verified"]);
      const previous = sent[index - 1];
      if (previous === undefined) continue;
      const offset = Number(request.get("offset"));
      expect(offset).toBeGreaterThan(Number(previous.get("offset")));
      expect(offset).toBeLessThan(Number(previous.get("offset")) + Number(previous.get("limit")));
    }
  } finally {
    client.clear();
  }
});

test("a list with no authorized total rejects instead of drawing its partial rows", async () => {
  let address: URLSearchParams | undefined;
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      address = new URL(request.url).searchParams;
      return Response.json({
        items: [{ ...issueSummary, last_event_id: 1 }],
        total: null,
        limit: Number(address.get("limit")),
        offset: 0,
      });
    })
  );
  const options = documentIssueQuery({
    ...allStatuses,
    statuses: ["todo", "done"],
    priorities: ["none", "P2"],
  });
  const client = new QueryClient();
  try {
    await expect(client.fetchQuery(options)).rejects.toThrow();
    expect(address?.getAll("status")).toEqual(["done", "todo"]);
    expect(address?.getAll("priority")).toEqual(["2", "none"]);
    expect(client.getQueryData(options.queryKey)).toBeUndefined();
  } finally {
    client.clear();
  }
});

for (const { statuses, expected, final } of [
  { statuses: [503, 503, 200], expected: [503, 503, 200], final: 200 },
  { statuses: [503, 503, 503, 200], expected: [503, 503, 503], final: 503 },
  { statuses: [403, 200], expected: [403], final: 403 },
  { statuses: [503, 404, 200], expected: [503, 404], final: 404 },
]) {
  test(`a document query stops at ${expected.join(", ")} when the server can answer ${statuses.join(", ")}`, async () => {
    const sent: number[] = [];
    const row = { ...issueSummary, last_event_id: 1 };
    answerRequests(
      http.get("/api/v2/issues", ({ request }) => {
        const query = new URL(request.url).searchParams;
        const status = statuses[sent.length] ?? 500;
        sent.push(status);
        if (status !== 200) return Response.json({ error: "Read refused" }, { status });
        return Response.json({
          items: [row],
          total: 1,
          limit: Number(query.get("limit")),
          offset: Number(query.get("offset")),
        });
      })
    );
    const client = new QueryClient({ defaultOptions: { queries: { retryDelay: 0 } } });
    const options = documentIssueQuery(allStatuses);
    try {
      const read = client.fetchQuery(options);
      if (final === 200) {
        expect(await read).toEqual([row]);
      } else {
        await expect(read).rejects.toMatchObject({ status: final });
        expect(client.getQueryData(options.queryKey)).toBeUndefined();
      }
      expect(sent).toEqual(expected);
    } finally {
      client.clear();
    }
  });
}

test("cancelling a document query during retry delay leaves the next attempt unsent", async () => {
  let sent = 0;
  answerRequests(
    http.get("/api/v2/issues", () => {
      sent += 1;
      return Response.json({ error: "Try again" }, { status: 503 });
    })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retryDelay: 500 } } });
  const options = documentIssueQuery(allStatuses);
  const retrying = Promise.withResolvers<string>();
  const stop = client.getQueryCache().subscribe((event) => {
    if (event.type === "updated" && event.action.type === "failed") retrying.resolve("retry");
  });
  jest.useFakeTimers();
  try {
    const fetched = client.fetchQuery(options);
    const ended = fetched.catch(() => undefined);
    expect(await Promise.race([retrying.promise, ended])).toBe("retry");
    await client.cancelQueries({ exact: true, queryKey: options.queryKey });
    await ended;
    await tick(2_000);
    expect(sent).toBe(1);
    expect(client.getQueryData(options.queryKey)).toBeUndefined();
  } finally {
    stop();
    client.clear();
    jest.useRealTimers();
  }
});
