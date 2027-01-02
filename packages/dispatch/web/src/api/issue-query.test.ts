import { expect, jest, test } from "bun:test";
import type { IssueSummary } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { http } from "msw";
import { tick } from "../__tests__/fake-clock";
import { issueListAnswer } from "../__tests__/issue-list-answers";
import { issueSummary } from "../__tests__/issue-picks";
import { answerRequests } from "../__tests__/network";
import { documentIssueQuery } from "./issue-query";

const allStatuses = {
  projects: ["CORE", "OTHER"],
  labels: ["needs review", "verified"],
  statuses: [],
  priorities: [],
};

const listed = { ...issueSummary, labels: allStatuses.labels, last_event_id: 1 };

test("a document query walks the authorized list whole in server order, each page from the one before", async () => {
  const offered = new Set<string>();
  const sent: { readonly address: string; readonly query: URLSearchParams }[] = [];
  const rowCount = 513;
  const rows = Array.from(
    { length: rowCount },
    (_, index): IssueSummary & { last_event_id: number } => {
      const tie = index % 3;
      const createdAt = Date.UTC(2026, 8, 9) - (index - tie) * 60_000 + Math.min(tie, 1);
      const done = index >= 261;
      return {
        ...listed,
        closed_at: done ? new Date(Date.UTC(2026, 9, 1) - index * 60_000).toISOString() : null,
        created_at: new Date(createdAt).toISOString(),
        key: `${tie === 1 ? "CORE" : "OTHER"}-${rowCount - index}`,
        rank: `r${String((index - tie) / 3).padStart(3, "0")}`,
        status: done ? "done" : "todo",
        last_event_id: index + 1,
      };
    }
  );
  const unlisted = [
    { ...listed, key: "PRIVATE-1" },
    { ...listed, key: "CORE-900", labels: ["verified"] },
  ];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      const { pathname, search, searchParams: query } = new URL(request.url);
      sent.push({ address: `${pathname}${search}`, query });
      const page = issueListAnswer([...unlisted, ...rows], request.url);
      if (page.next !== null) offered.add(page.next);
      return Response.json(page);
    })
  );
  const client = new QueryClient();
  try {
    expect(await client.fetchQuery(documentIssueQuery(allStatuses))).toEqual(rows);
    for (const { query } of sent) {
      expect(query.getAll("project")).toEqual(["CORE", "OTHER"]);
      expect(query.getAll("label")).toEqual(["needs review", "verified"]);
      expect(query.has("offset")).toBe(false);
    }
    const continued = sent.filter(({ query }) => query.has("page_token"));
    expect(continued.length).toBeGreaterThan(0);
    expect(continued.filter(({ address }) => !offered.has(address))).toEqual([]);
    expect(sent.map(({ query }) => query.get("limit"))).toEqual([
      "0",
      ...sent.slice(2).map(() => "250"),
      "0",
    ]);
  } finally {
    client.clear();
  }
});

test("a list with no authorized total rejects instead of drawing its partial rows", async () => {
  const sent: URLSearchParams[] = [];
  answerRequests(
    http.get("/api/v2/issues", ({ request }) => {
      sent.push(new URL(request.url).searchParams);
      return Response.json({ ...issueListAnswer([listed], request.url), total: null });
    })
  );
  const options = documentIssueQuery({
    ...allStatuses,
    statuses: ["todo", "done"],
    priorities: ["none", "P2"],
  });
  const client = new QueryClient();
  try {
    await expect(client.fetchQuery(options)).rejects.toThrow("did not report a total");
    expect(sent).toHaveLength(1);
    expect(sent[0]?.getAll("status")).toEqual(["done", "todo"]);
    expect(sent[0]?.getAll("priority")).toEqual(["2", "none"]);
    expect(client.getQueryData(options.queryKey)).toBeUndefined();
  } finally {
    client.clear();
  }
});

for (const { statuses, expected, final } of [
  { statuses: [503, 503, 200, 200], expected: [503, 503, 200, 200], final: 200 },
  { statuses: [503, 503, 503, 200], expected: [503, 503, 503], final: 503 },
  { statuses: [403, 200], expected: [403], final: 403 },
  { statuses: [503, 404, 200], expected: [503, 404], final: 404 },
]) {
  test(`a document query stops at ${expected.join(", ")} when the server can answer ${statuses.join(", ")}`, async () => {
    const sent: number[] = [];
    answerRequests(
      http.get("/api/v2/issues", ({ request }) => {
        const status = statuses[sent.length] ?? 500;
        sent.push(status);
        if (status !== 200) return Response.json({ error: "Read refused" }, { status });
        return Response.json(issueListAnswer([listed], request.url));
      })
    );
    const client = new QueryClient({ defaultOptions: { queries: { retryDelay: 0 } } });
    const options = documentIssueQuery(allStatuses);
    try {
      const read = client.fetchQuery(options);
      if (final === 200) {
        expect(await read).toEqual([listed]);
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
