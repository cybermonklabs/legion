import { expect, test } from "bun:test";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { InfiniteQueryObserver, QueryClient } from "@tanstack/react-query";
import { http } from "msw";
import { answerRequests } from "../__tests__/network";
import { documentsIn, projectDocumentHolding, projectDocumentsQuery } from "./project-documents";

function entry(n: number, overrides: Partial<ArtifactV2> = {}): ArtifactV2 {
  return {
    created_at: "2026-09-10T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: `entry-id-${n}`,
    issue_key: null,
    kind: "doc",
    latest_version: 1,
    latest_version_at: "2026-09-10T00:05:00Z",
    latest_version_size: null,
    name: `Entry ${n}`,
    primary: false,
    project: "CORE",
    ref_key: `CORE/entry-${n}`,
    session_id: null,
    slug: `entry-${n}`,
    unsettled: null,
    version_count: 1,
    ...overrides,
  };
}

function entries(count: number): ArtifactV2[] {
  return Array.from({ length: count }, (_, index) => entry(index + 1));
}

function serve(rows: readonly ArtifactV2[]): URLSearchParams[] {
  const reads: URLSearchParams[] = [];
  answerRequests(
    http.get("/api/v2/artifacts", ({ request }) => {
      const asked = new URL(request.url).searchParams;
      reads.push(new URLSearchParams(asked));
      const reference = asked.get("reference");
      const matching = rows.filter(
        ({ id, name, slug }) => reference === null || [id, name, slug].includes(reference)
      );
      const start = Number(asked.get("page_token") ?? 0);
      const end = start + Number(asked.get("limit"));
      asked.set("page_token", String(end));
      return Response.json({
        items: matching.slice(start, end),
        next: end < matching.length ? `/api/v2/artifacts?${asked}` : null,
        total: matching.length,
      });
    })
  );
  return reads;
}

test("the project's documents are read 50 at a time, and the last page names no next one", async () => {
  const reads = serve(entries(103));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const observer = new InfiniteQueryObserver(client, projectDocumentsQuery("CORE"));
  await observer.fetchNextPage();
  await observer.fetchNextPage();
  const last = await observer.fetchNextPage();

  expect(reads.map((asked) => Object.fromEntries(asked))).toEqual([
    { issue: "none", limit: "50", project: "CORE" },
    { issue: "none", limit: "50", page_token: "50", project: "CORE" },
    { issue: "none", limit: "50", page_token: "100", project: "CORE" },
  ]);
  expect(last.data?.pages.map(({ items }) => items?.length)).toEqual([50, 50, 3]);
  expect(last.hasNextPage).toBe(false);
});

test("a page that ends at the total names no next one", async () => {
  serve(entries(50));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const observer = new InfiniteQueryObserver(client, projectDocumentsQuery("CORE"));
  expect((await observer.fetchNextPage()).hasNextPage).toBe(false);
});

test("a document that two pages hold is listed once, where it was first", () => {
  const [first, second, third] = [entry(1), entry(2), entry(3)];
  const listed = documentsIn([
    { items: [first, second], total: 3 },
    { items: [second, third], total: 3 },
  ]);
  expect(listed.map(({ name }) => name)).toEqual(["Entry 1", "Entry 2", "Entry 3"]);
});

test("the server says which document holds a title, by its name or its slug", async () => {
  const reads = serve(entries(103));
  expect((await projectDocumentHolding("CORE", "Entry 99"))?.id).toBe("entry-id-99");
  expect((await projectDocumentHolding("CORE", "entry-99"))?.id).toBe("entry-id-99");
  expect(await projectDocumentHolding("CORE", "Entry 104")).toBeUndefined();
  expect(Object.fromEntries(reads[0] ?? [])).toEqual({
    issue: "none",
    limit: "2",
    project: "CORE",
    reference: "Entry 99",
  });
});

test("a title that is one document's name and another's slug is held by the one with the slug", async () => {
  serve([entry(1, { name: "entry-2" }), entry(2)]);
  expect((await projectDocumentHolding("CORE", "entry-2"))?.id).toBe("entry-id-2");
});

test("a document with the title as its id holds no title, and hides no document that does", async () => {
  serve([entry(1)]);
  expect(await projectDocumentHolding("CORE", "entry-id-1")).toBeUndefined();
  serve([entry(1), entry(2, { name: "entry-id-1" })]);
  expect((await projectDocumentHolding("CORE", "entry-id-1"))?.id).toBe("entry-id-2");
});
