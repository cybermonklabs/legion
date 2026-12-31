import { expect, test } from "bun:test";
import type { AskV2, MeInbox } from "@legion/contracts/dispatch-api-v2";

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

const asksNamed = (count: number) =>
  Array.from({ length: count }, (_, index) => wireAsk(`ask-${index}`));

const idsOf = (rows: readonly { readonly id: string }[]) => rows.map(({ id }) => id);

function askServer(list: () => readonly AskV2[]) {
  const urls: URL[] = [];
  const client = createApiClient(async (input) => {
    const url = new URL(input.toString(), "https://dispatch.example.test");
    urls.push(url);
    const withThread = url.searchParams.getAll("include").includes("thread");
    return askPage(
      new Request(url),
      list().map((ask) => (withThread ? { ...ask, thread: THREAD } : ask))
    );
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

test("an ask that leaves the list while its pages are read hides no other ask", async () => {
  const asks = asksNamed(450);
  let reads = 0;
  const { client } = askServer(() => (++reads === 1 ? asks : asks.slice(1)));

  expect(idsOf(await client.listIssueAsks("CORE-1", "open"))).toEqual(idsOf(asks.slice(1)));
});

test("an issue's asks with their threads are all read past one page", async () => {
  const asks = asksNamed(45);
  const { client, urls } = askServer(() => asks);

  const rows = await client.listIssueAskThreads("CORE-1");

  expect(idsOf(rows)).toEqual(idsOf(asks));
  expect(rows.map(({ thread }) => thread)).toEqual(asks.map(() => THREAD));
  expect(pathsOf(urls)).toEqual(["/api/v2/issues/CORE-1/asks"]);
});

test("a document's asks are all read past one page", async () => {
  const asks = asksNamed(250);
  const { client, urls } = askServer(() => asks);

  const rows = await client.listArtifactAsks("artifact-1", "answered");

  expect(idsOf(rows)).toEqual(idsOf(asks));
  expect(pathsOf(urls)).toEqual(["/api/v2/artifacts/artifact-1/asks"]);
  expect(statesOf(urls)).toEqual(["answered"]);
});

test("a listed ask names no owner, so no card takes it for an Inbox row", async () => {
  const { client } = askServer(() => asksNamed(1));

  const rows = [
    ...(await client.listIssueAsks("CORE-1")),
    ...(await client.listIssueAskThreads("CORE-1")),
    ...(await client.listArtifactAsks("artifact-1")),
  ];

  expect(rows).toHaveLength(3);
  for (const row of rows) {
    expect(Object.keys(row)).not.toContain("document");
    expect(Object.keys(row)).not.toContain("issue");
    expect(Object.keys(row)).not.toContain("priority");
  }
});

test("one ask is read with its thread beside it", async () => {
  const paths: string[] = [];
  const replies = [{ id: "reply-1" }];
  const client = createApiClient(async (input) => {
    paths.push(input.toString());
    return Response.json({ ...wireAsk("ask-1"), thread: { ...THREAD, replies } });
  });

  const read = await client.getAsk("ask-1");

  expect(paths).toEqual(["/api/v2/asks/ask-1?include=thread"]);
  expect(read).toMatchObject({ ...THREAD, ask: { id: "ask-1", issue_key: "CORE-1" }, replies });
  expect(Object.keys(read.ask)).not.toContain("document");
  expect(Object.keys(read.ask)).not.toContain("thread");
});

test("an ask that comes without the thread that was asked for is an error, not an empty thread", async () => {
  const client = createApiClient(async () => Response.json(wireAsk("ask-1")));

  await expect(client.getAsk("ask-1")).rejects.toThrow("without its thread");
});

test("the asks that wait on the reader are the asks of the one Inbox read, however many", async () => {
  const paths: string[] = [];
  const asks = asksNamed(250);
  const answer = {
    counts: { asks_waiting: 250, by_type: {}, needs_you: 260, threads_unread: 10 },
    items: asks.flatMap((ask, index) => [
      { ask, at: ask.created_at, kind: "ask", type: "question" },
      ...(index % 25 === 0
        ? [
            {
              at: ask.created_at,
              kind: "thread",
              thread: { id: `thread-${index}` },
              type: "thread",
            },
          ]
        : []),
    ]),
    total: 260,
  } as unknown as MeInbox;
  const client = createApiClient(async (input) => {
    paths.push(input.toString());
    return Response.json(answer, { headers: { "Dispatch-As-Of": "2026-12-30T10:00:00Z" } });
  });

  expect(idsOf(await client.getInbox())).toEqual(idsOf(asks));
  expect(paths).toEqual(["/api/v2/me/inbox"]);
});
