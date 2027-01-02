import { expect, test } from "bun:test";
import type { AskThreadV2, AskV2 } from "@legion/contracts/dispatch-api-v2";

import { askPage } from "../__tests__/ask-answers";
import { createApiClient } from "./client";

const THREAD = {
  answers: [],
  claimant: null,
  edits: [],
  followers: [],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};

function wireAsk(id: string): AskV2 {
  return {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "planner", kind: "session" },
    block_id: null,
    created_at: "2026-12-30T10:00:00Z",
    document: null,
    edited_at: null,
    id,
    issue: { key: "CORE-1", title: "Ship the widgets" },
    issue_key: "CORE-1",
    kind: "question",
    last_reply: null,
    multiple: false,
    options: [],
    priority: null,
    question: `Question ${id}?`,
    ref: `dispatch://CORE-1/ask/${id}`,
    state: "open",
    urgency: "med",
  } as unknown as AskV2;
}

const askThread = (index: number): AskThreadV2 => ({
  ...(wireAsk(`ask-${index}`) as AskThreadV2),
  last_activity_at: `2026-12-30T10:0${index}:00.000000Z`,
  thread: THREAD,
});

const asksNamed = (count: number) =>
  Array.from({ length: count }, (_, index) => wireAsk(`ask-${index}`));

const idsOf = (rows: readonly { readonly id: string }[]) => rows.map(({ id }) => id);

function askServer(list: () => readonly AskV2[]) {
  const urls: URL[] = [];
  const client = createApiClient(async (input) => {
    const url = new URL(input.toString(), "https://dispatch.example.test");
    urls.push(url);
    return askPage(new Request(url), list());
  });
  return { client, urls };
}

const pathsOf = (urls: readonly URL[]) => [...new Set(urls.map(({ pathname }) => pathname))];
const statesOf = (urls: readonly URL[]) => [
  ...new Set(urls.map(({ searchParams }) => searchParams.get("state"))),
];

test("an issue's asks are all read, each once and in the server's order, past one page", async () => {
  const asks = asksNamed(450);
  const { client, urls } = askServer(() => asks);

  const rows = await client.listIssueAsks("CORE-1", "open");

  expect(idsOf(rows)).toEqual(idsOf(asks));
  expect(pathsOf(urls)).toEqual(["/api/v2/issues/CORE-1/asks"]);
  expect(statesOf(urls)).toEqual(["open"]);
});

test("a document's questions are its own list and the issue's open one, asked for at once and joined", async () => {
  const at = (minute: number) => `2026-12-30T10:0${minute}:00Z`;
  const row = (id: string, minute: number) => ({ ...wireAsk(id), created_at: at(minute) });
  const answeredMeanwhile = {
    ...row("ask-1", 1),
    answer: { at: at(9), selected: [], text: "Yes.", user: "alice" },
    state: "answered",
  } as unknown as AskV2;
  const lists: Record<string, readonly AskV2[]> = {
    "artifact=spec-1": [answeredMeanwhile, row("ask-3", 3)],
    "issue=CORE-1&state=open": [row("ask-1", 1), row("ask-2", 2)],
  };
  const asked: string[] = [];
  const both = Promise.withResolvers<void>();
  const client = createApiClient(async (input) => {
    const url = new URL(input.toString(), "https://dispatch.example.test");
    expect(url.pathname).toBe("/api/v2/asks");
    const list = new URLSearchParams(url.search);
    list.delete("limit");
    list.delete("offset");
    asked.push(list.toString());
    if (asked.length === 2) both.resolve();
    await both.promise;
    return askPage(new Request(url), lists[list.toString()] ?? []);
  });

  const rows = await client.listIssueAsks("CORE-1", "all", "spec-1", true);

  expect([...asked].sort()).toEqual(Object.keys(lists));
  expect(rows.map(({ id, state }) => `${id} ${state}`)).toEqual([
    "ask-1 answered",
    "ask-2 open",
    "ask-3 open",
  ]);
});

test("a project document's questions are its own list alone", async () => {
  const { client, urls } = askServer(() => asksNamed(2));

  expect(idsOf(await client.listArtifactAsks("notes-1"))).toEqual(["ask-0", "ask-1"]);
  expect(urls.map(({ pathname, search }) => pathname + search)).toEqual([
    "/api/v2/asks?artifact=notes-1&limit=200&offset=0",
  ]);
});

test("an ask that leaves the list while its pages are read hides no other ask", async () => {
  const asks = asksNamed(450);
  let reads = 0;
  const { client } = askServer(() => (++reads === 1 ? asks : asks.slice(1)));

  expect(idsOf(await client.listIssueAsks("CORE-1", "open"))).toEqual(idsOf(asks.slice(1)));
});

test("a listed ask names no owner, so no card takes it for an Inbox row", async () => {
  const { client } = askServer(() => [askThread(1)]);

  const rows = [
    ...(await client.listIssueAsks("CORE-1")),
    ...(await client.listAskThreads("CORE-1")).threads,
  ];

  expect(rows).toHaveLength(2);
  for (const row of rows) {
    expect(Object.keys(row)).not.toContain("document");
    expect(Object.keys(row)).not.toContain("issue");
    expect(Object.keys(row)).not.toContain("priority");
  }
});

test("a page of ask threads names the last activity the next page is before, and how many are left", async () => {
  const urls: string[] = [];
  let total = 5;
  const client = createApiClient(async (input) => {
    urls.push(input.toString());
    return Response.json({
      items: [askThread(2), askThread(1)],
      limit: 2,
      offset: 0,
      total,
    });
  });

  const page = await client.listAskThreads("CORE-1", { author: "user:alice", limit: 2 });

  expect(page).toMatchObject({
    before: "2026-12-30T10:01:00.000000Z,ask-1",
    remaining: 3,
    threads: [
      { id: "ask-2", last_activity_at: "2026-12-30T10:02:00.000000Z", thread: THREAD },
      { id: "ask-1", last_activity_at: "2026-12-30T10:01:00.000000Z", thread: THREAD },
    ],
  });
  total = 2;
  expect(await client.listAskThreads("CORE-1", { before: page.before ?? undefined })).toMatchObject(
    {
      before: null,
      remaining: 0,
    }
  );
  expect(urls).toEqual([
    "/api/v2/issues/CORE-1/ask-threads?author=user%3Aalice&limit=2&include=thread",
    "/api/v2/issues/CORE-1/ask-threads?before=2026-12-30T10%3A01%3A00.000000Z%2Cask-1&include=thread",
  ]);
});

test("an ask that comes without the thread that was asked for is an error, not an empty thread", async () => {
  const { thread: _thread, ...bare } = askThread(1);
  const { client } = askServer(() => [bare as AskThreadV2]);

  await expect(client.listAskThreads("CORE-1")).rejects.toThrow("without its thread");
});
