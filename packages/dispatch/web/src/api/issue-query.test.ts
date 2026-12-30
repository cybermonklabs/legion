import { expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { http } from "msw";
import { issueSummary } from "../__tests__/issue-picks";
import { answerRequests } from "../__tests__/network";
import { documentIssueQuery } from "./issue-query";
import type { IssueSummary } from "./types";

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
