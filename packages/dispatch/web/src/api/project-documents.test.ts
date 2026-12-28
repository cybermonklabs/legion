import { afterEach, expect, spyOn, test } from "bun:test";
import { InfiniteQueryObserver, type Query, QueryClient } from "@tanstack/react-query";
import { http } from "msw";

import { answerRequests } from "../__tests__/network";
import { api } from "./client";
import {
  type DocumentWrite,
  projectArtifactHolding,
  projectDocumentsKey,
  projectDocumentsQuery,
  projectDocumentsTarget,
} from "./project-documents";

const WRITE: DocumentWrite = { artifact: "uploaded", version: 1 };

function page(after?: string) {
  return { after, items: [], limit: 50, offset: 0, total: 0 };
}

let spies: { mockRestore: () => void }[] = [];
afterEach(() => {
  for (const spy of spies) spy.mockRestore();
  spies = [];
});

// The list's reads: the first page names a next one, so a next page can be read too.
function answerReads(answer: (after: string | undefined) => Promise<unknown> | unknown) {
  const spy = spyOn(api, "get").mockImplementation((async (
    _path: string,
    _params: unknown,
    query?: { readonly after?: string }
  ) => answer(query?.after)) as never);
  spies.push(spy);
}

function listQuery(queryClient: QueryClient): Query {
  const query = queryClient
    .getQueryCache()
    .find({ exact: true, queryKey: projectDocumentsKey("CORE") });
  if (query === undefined) throw new Error("the list is in the cache");
  return query;
}

// The scheduler's check: false means this write was carried and the list is not read again.
function judged(queryClient: QueryClient, write: DocumentWrite | undefined = WRITE): boolean {
  const query = listQuery(queryClient);
  const when = projectDocumentsTarget("CORE", write).when;
  if (when === undefined) throw new Error("the document target is judged");
  return when(query.state.data, query, queryClient);
}

async function fullRead(queryClient: QueryClient): Promise<void> {
  await queryClient.fetchInfiniteQuery(projectDocumentsQuery("CORE"));
}

async function seeded(): Promise<QueryClient> {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  answerReads((after) => page(after ? undefined : "next"));
  await fullRead(queryClient);
  return queryClient;
}

function entries() {
  return Array.from({ length: 103 }, (_, n) => ({
    created_at: "2026-01-01T00:00:00Z",
    id: `00000000-0000-4000-8000-${String(n + 1).padStart(12, "0")}`,
    name: `Note ${n + 1}`,
  }));
}

function rejectCursor() {
  return Response.json({ code: "QUERY_KEY_UNKNOWN", key: "after" }, { status: 400 });
}

test("a cursor refused during rollout survives a deletion before the boundary", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const rows = entries();
  const sent: string[] = [];
  const after = "2026-01-01T00:00:00Z,00000000-0000-4000-8000-000000000050";
  answerRequests(
    http.get("/api/v2/projects/CORE/artifacts", ({ request }) => {
      const query = new URL(request.url).searchParams;
      sent.push(query.get("after") ?? "offset");
      if (sent.length === 1) return Response.json({ after, items: rows.slice(0, 50) });
      if (sent.length === 2) {
        rows.shift();
        return rejectCursor();
      }
      const start = query.get("after") === after ? 49 : Number(query.get("offset"));
      return Response.json({ items: rows.slice(start, start + 50) });
    })
  );
  await fullRead(client);
  const observer = new InfiniteQueryObserver(client, projectDocumentsQuery("CORE"));
  const next = await observer.fetchNextPage();
  expect(next.data?.pages[1]?.items?.[0]?.name).toBe("Note 51");
  expect(sent).toEqual(["", after, after]);
});

test("an old list checks its boundary in the page response and resumes by cursor", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const rows = entries();
  const reads: string[] = [];
  let upgraded = false;
  answerRequests(
    http.get("/api/v2/projects/CORE/artifacts", ({ request }) => {
      const query = new URL(request.url).searchParams;
      const after = query.get("after");
      if (after !== null && !upgraded) return rejectCursor();
      const offset = Number(query.get("offset"));
      const limit = Number(query.get("limit"));
      const start = after === null ? offset : rows.findIndex((row) => after.endsWith(row.id)) + 1;
      reads.push(after === null ? "offset" : "cursor");
      return Response.json({ items: rows.slice(start, start + limit), limit, offset });
    })
  );
  await fullRead(client);
  const observer = new InfiniteQueryObserver(client, projectDocumentsQuery("CORE"));
  rows.shift();
  const next = await observer.fetchNextPage();
  expect(next.data?.pages[1]?.items?.[0]?.name).toBe("Note 51");
  upgraded = true;
  const last = await observer.fetchNextPage();
  expect(last.data?.pages[2]?.items?.map((row) => row.name)).toEqual([
    "Note 101",
    "Note 102",
    "Note 103",
  ]);
  expect(reads).toEqual(["offset", "offset", "cursor"]);
  expect(last.hasNextPage).toBe(false);
});

test("a missing legacy boundary leaves the first page intact for retry", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const rows = entries();
  answerRequests(
    http.get("/api/v2/projects/CORE/artifacts", ({ request }) => {
      const query = new URL(request.url).searchParams;
      if (query.has("after")) return rejectCursor();
      const start = Number(query.get("offset"));
      const limit = Number(query.get("limit"));
      return Response.json({ items: rows.slice(start, start + limit) });
    })
  );
  await fullRead(client);
  const observer = new InfiniteQueryObserver(client, projectDocumentsQuery("CORE"));
  rows.splice(49, 1);
  const next = await observer.fetchNextPage();
  expect(next.isFetchNextPageError).toBe(true);
  expect(next.data?.pages).toHaveLength(1);
  expect(next.data?.pages[0]?.items?.at(-1)?.name).toBe("Note 50");
});

test("Documents never drops a rejected population or authorization to read by offset", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const sent: string[] = [];
  answerRequests(
    http.get("/api/v2/projects/CORE/artifacts", ({ request }) => {
      sent.push(new URL(request.url).search);
      return sent.length === 1
        ? Response.json({ code: "QUERY_KEY_UNKNOWN", key: "issue" }, { status: 400 })
        : Response.json({ code: "ACCESS_DENIED" }, { status: 403 });
    })
  );
  await expect(fullRead(client)).rejects.toMatchObject({ code: "QUERY_KEY_UNKNOWN" });
  await expect(fullRead(client)).rejects.toMatchObject({ status: 403 });
  expect(sent).toHaveLength(2);
  expect(sent.every((search) => new URLSearchParams(search).get("issue") === "none")).toBe(true);
});

test("a legacy title lookup ignores a reference that matches only by ID", async () => {
  const seen: string[] = [];
  answerRequests(
    http.get("/api/v2/projects/CORE/artifacts", ({ request }) => {
      const query = new URL(request.url).searchParams;
      seen.push(query.get("issue") ?? "");
      if (query.has("name")) {
        return Response.json({ code: "QUERY_KEY_UNKNOWN", key: "name" }, { status: 400 });
      }
      const item = { id: "held-id", slug: "entry", name: "Entry", kind: "file" };
      return Response.json({ items: query.has("reference") ? [item] : [] });
    })
  );
  await expect(projectArtifactHolding("CORE", "held-id")).resolves.toBeUndefined();
  expect(seen).toEqual(["none", "none", "none"]);
});

test("a full read that lands after the write's trim carries it", async () => {
  const queryClient = await seeded();
  expect(judged(queryClient), "a write no read has carried was skipped").toBe(true);
  await fullRead(queryClient);
  expect(judged(queryClient), "the read that landed did not carry the write").toBe(false);
});

test("a cache write after the trim carries nothing", async () => {
  const queryClient = await seeded();
  expect(judged(queryClient)).toBe(true);
  queryClient.setQueryData(projectDocumentsKey("CORE"), (kept: unknown) => kept);
  queryClient.setQueryData(projectDocumentsKey("CORE"), {
    pageParams: [""],
    pages: [page("next")],
  });
  expect(judged(queryClient), "a cache write was taken for a read").toBe(true);
});

test("a read cancelled with its state reverted carries nothing", async () => {
  const queryClient = await seeded();
  expect(judged(queryClient)).toBe(true);
  const held = Promise.withResolvers<ReturnType<typeof page>>();
  answerReads(() => held.promise);
  const read = fullRead(queryClient).catch(() => undefined);
  await queryClient.cancelQueries({ queryKey: projectDocumentsKey("CORE") });
  held.resolve(page("next"));
  await read;
  expect(listQuery(queryClient).state.fetchStatus).toBe("idle");
  expect(judged(queryClient), "a cancelled read was taken for one that landed").toBe(true);
  // A later cache write raises the data count past where the cancelled read started; the
  // cancelled read must still count for nothing.
  queryClient.setQueryData(projectDocumentsKey("CORE"), { pageParams: [""], pages: [page()] });
  expect(judged(queryClient), "a cache write after a cancel made the cancelled read count").toBe(
    true
  );
});

test("a read that failed carries nothing", async () => {
  const queryClient = await seeded();
  expect(judged(queryClient)).toBe(true);
  answerReads(() => {
    throw new Error("refused");
  });
  await fullRead(queryClient).catch(() => undefined);
  expect(judged(queryClient), "a failed read was taken for one that landed").toBe(true);
});

test("a next page's read carries nothing", async () => {
  const queryClient = await seeded();
  expect(judged(queryClient)).toBe(true);
  const observer = new InfiniteQueryObserver(queryClient, projectDocumentsQuery("CORE"));
  await observer.fetchNextPage();
  expect(
    (queryClient.getQueryData(projectDocumentsKey("CORE")) as { pages: unknown[] }).pages
  ).toHaveLength(2);
  expect(judged(queryClient), "a next page's read was taken for a read of the list").toBe(true);
});

test("a write that names no version is never skipped", async () => {
  const queryClient = await seeded();
  expect(judged(queryClient, { artifact: "renamed" })).toBe(true);
  await fullRead(queryClient);
  expect(judged(queryClient, { artifact: "renamed" }), "a rename was skipped").toBe(true);
});

test("the trim leaves one page, and a carried write leaves the pages alone", async () => {
  const queryClient = await seeded();
  const observer = new InfiniteQueryObserver(queryClient, projectDocumentsQuery("CORE"));
  await observer.fetchNextPage();
  expect(judged(queryClient)).toBe(true);
  const held = () =>
    (queryClient.getQueryData(projectDocumentsKey("CORE")) as { pages: unknown[] }).pages.length;
  expect(held(), "the trim kept the later pages, which a read of the list reads again").toBe(1);
  await fullRead(queryClient);
  await observer.fetchNextPage();
  expect(judged(queryClient)).toBe(false);
  expect(held(), "a skipped write still trimmed the reader's pages").toBe(2);
});

// The scheduler judges a deferred check inside the notification of the success that settles the
// read out, which can come before this module has seen that success.
test("a check judged inside the success of the read that carries the write passes", async () => {
  const queryClient = await seeded();
  const verdicts: boolean[] = [];
  // Subscribed before the module's own count, as the scheduler's subscription is.
  const unsubscribe = queryClient.getQueryCache().subscribe((event) => {
    if (event.type !== "updated" || event.action.type !== "success" || event.action.manual) return;
    if (event.query.queryHash !== listQuery(queryClient).queryHash) return;
    verdicts.push(judged(queryClient));
  });
  try {
    expect(judged(queryClient)).toBe(true);
    await fullRead(queryClient);
    expect(verdicts, "the read that settled was not seen to carry the write").toEqual([false]);
  } finally {
    unsubscribe();
  }
});
