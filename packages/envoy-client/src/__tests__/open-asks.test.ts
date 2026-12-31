import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { type AskMembers, askListResponse, askListThatKeepsMoving } from "../../test/ask-answers";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import { AnswerCut, DispatchClient, LIST_KEPT_CHANGING } from "../dispatch-http";
import { executeDispatchTool, formatOpenAsksSummary } from "../dispatch-execute";
import { WHOAMI_NO_CUT } from "./whoami-stand-in";

const AS_OF = "2026-12-04T08:00:00Z";
const START = Date.parse("2026-12-01T08:00:00Z");
const SESSION = "session-1";
const WHOAMI = "/api/v1/whoami";

function row(n: number, members: AskMembers = {}): AskMembers & { readonly id: string } {
  return {
    id: `ask-${String(n).padStart(4, "0")}`,
    issue_key: `CORE-${n}`,
    issue: { key: `CORE-${n}`, title: `Issue ${n}`, assignee: null },
    kind: "question",
    question: `Question ${n}?`,
    urgency: "med",
    created_at: new Date(START + n * 1_000).toISOString(),
    waiting_on: "human",
    waiting_on_person: "person@example.org",
    ...members,
  };
}

const rows = (from: number, to: number) =>
  Array.from({ length: to - from + 1 }, (_, index) => row(from + index));

const byPriority = (left: AskMembers, right: AskMembers) =>
  Number(left.resolved_priority ?? 9) - Number(right.resolved_priority ?? 9);

const idsOf = (asks: readonly { readonly id: string }[]) => asks.map(({ id }) => id);

function dispatchOf(answer: (url: URL, request: number) => Response) {
  const { calls, fetchImpl } = fakeDispatchFetch({
    handler: (call) => {
      if (call.url.pathname !== "/api/v2/asks") {
        return Response.json({ code: "NO_ROUTE", error: call.url.pathname }, { status: 404 });
      }
      return answer(call.url, calls.length);
    },
  });
  const client = new DispatchClient(
    "https://dispatch.example",
    bearerCredential(fixtureSecret("dsp")),
    fetchImpl,
    { retryNoRoute: false }
  );
  return { client, queries: () => calls.map(({ url }) => Object.fromEntries(url.searchParams)) };
}

test("a list of 450 open asks is read whole, by resolved priority and then the oldest first", async () => {
  const underP1Parent = row(420, {
    priority: null,
    resolved_priority: 1,
    priority_from: "CORE-9000",
  });
  const own = row(300, { priority: 2, resolved_priority: 2 });
  const listed = rows(1, 450).map((each) =>
    each.id === underP1Parent.id ? underP1Parent : each.id === own.id ? own : each
  );
  const { client, queries } = dispatchOf((url) => askListResponse(listed, url, AS_OF));

  const { count, asks } = await client.openAsks(SESSION);

  const unranked = rows(1, 450)
    .map(({ id }) => id)
    .filter((id) => id !== "ask-0420" && id !== "ask-0300");
  expect(idsOf(asks)).toEqual(["ask-0420", "ask-0300", ...unranked]);
  expect(count).toBe(450);
  const read = { author_session: SESSION, sort: "created_at", limit: "200" };
  expect(queries()).toEqual([
    { ...read, offset: "0" },
    { ...read, offset: "199" },
    { ...read, offset: "398" },
  ]);
});

const DOZEN = 12;

for (const [name, answered] of [
  ["one ask of the first page is", rows(100, 100)],
  ["a dozen asks before the page edge are", rows(100, 99 + DOZEN)],
  ["a dozen asks with the last of the page among them are", rows(189, 200)],
  ["a dozen asks with the first of the next page among them are", rows(195, 206)],
  ["a dozen asks after the page edge are", rows(215, 214 + DOZEN)],
] as const) {
  test(`no ask that stays open is lost when ${name} answered as many are made between two pages`, async () => {
    const before = rows(1, 236);
    const gone = new Set(idsOf(answered));
    const after = [
      ...before.filter(({ id }) => !gone.has(id)),
      ...rows(1001, 1000 + answered.length),
    ];
    expect(after).toHaveLength(before.length);
    const { client } = dispatchOf((url, request) =>
      askListResponse(request === 1 ? before : after, url, AS_OF)
    );

    const read = idsOf((await client.openAsksForProject("CORE")).asks);

    const stayed = idsOf(before).filter((id) => !gone.has(id));
    expect(read.filter((id) => stayed.includes(id))).toEqual(stayed);
    expect(new Set(read).size).toBe(read.length);
  });
}

test("the pages are asked for in an order that no write changes, so an ask that rises between them is not lost", async () => {
  const first = { resolved_priority: 1 };
  const before = rows(1, 236).map((each) => (each.id === "ask-0210" ? row(210, first) : each));
  const after = [
    ...rows(1, 236)
      .filter(({ id }) => id !== "ask-0210")
      .map((each) => (each.id === "ask-0220" ? row(220, first) : each)),
    row(1001),
  ];
  const pagedBy = (asks: readonly AskMembers[], url: URL) =>
    url.searchParams.get("sort") === "created_at" ? asks : [...asks].sort(byPriority);
  const { client } = dispatchOf((url, request) =>
    askListResponse(pagedBy(request === 1 ? before : after, url), url, AS_OF)
  );

  const { asks } = await client.openAsksForProject("CORE");

  expect(asks[0]?.id).toBe("ask-0220");
  expect(idsOf(asks).sort()).toEqual(idsOf(after).sort());
});

test("a list that moves in all three readings is refused, not shown in part", async () => {
  const { client, queries } = dispatchOf((url, request) =>
    askListResponse(rows(request, 235 + request), url, AS_OF)
  );

  await expect(client.openAsks(SESSION)).rejects.toThrow(LIST_KEPT_CHANGING);
  expect(queries().map(({ offset }) => offset)).toEqual(["0", "199", "0", "199", "0", "199"]);
});

test.each([
  ["dispatch_open_asks", {}],
  ["dispatch_open_asks", { project: "CORE" }],
  ["dispatch_resolve_ask", { ask: "a5c42000", kind: "resolved", reason: "Done." }],
])("%s %j refuses open asks that move in all three readings", async (tool, args) => {
  const openAsks = askListThatKeepsMoving(AS_OF);
  const { calls, fetchImpl } = fakeDispatchFetch({
    handler: ({ url }) => (url.pathname === WHOAMI ? Response.json(WHOAMI_NO_CUT) : openAsks(url)),
  });

  await expect(
    executeDispatchTool({
      tool,
      args,
      cwd: "/workspace",
      host: "omp",
      sessionId: SESSION,
      config: {
        url: "https://dispatch.example",
        credential: bearerCredential(fixtureSecret("dsp")),
        publicUrl: "https://dispatch.example",
      },
      env: {},
      fetchImpl,
    })
  ).rejects.toThrow(LIST_KEPT_CHANGING);
  expect(calls.map(({ url }) => url.pathname).filter((route) => route !== WHOAMI)).toEqual(
    Array(6).fill("/api/v2/asks")
  );
});

test("the time and the ages are those of the reading that is shown", async () => {
  const { client } = dispatchOf((url, request) =>
    askListResponse(
      request === 1 ? rows(1, 236) : rows(2, 237),
      url,
      `2026-12-04T08:00:0${request}Z`
    )
  );
  const cut = new AnswerCut();

  const snapshot = await client.openAsks(SESSION, cut);

  expect(snapshot.as_of).toBe("2026-12-04T08:00:03Z");
  expect(cut.cut).toBe("2026-12-04T08:00:03Z");
  expect(snapshot.asks[0]).toMatchObject({ id: "ask-0002", age_seconds: 3 * 86_400 + 1 });
});

test("each ask links to its page and names its owner, on an issue and on a project's document", async () => {
  const onDocument = row(2, {
    issue_key: null,
    issue: null,
    document: { project: "OPS", slug: "runbook", name: "Runbook" },
    waiting_on: "agent",
    waiting_on_person: undefined,
  });
  const { client } = dispatchOf((url) =>
    askListResponse([row(1), JSON.parse(JSON.stringify(onDocument))], url, AS_OF)
  );

  const summary = formatOpenAsksSummary(
    await client.openAsks(SESSION),
    "https://dispatch.example/"
  );

  expect(summary).toBe(
    [
      "2 unanswered asks you authored on active issues and project documents.",
      "",
      "Waiting on human (1):",
      "- 2d 23h · CORE-1: Issue 1 · asked of person@example.org · Question 1? · https://dispatch.example/issues/CORE-1/asks/ask-0001",
      "",
      "Waiting on agent (1):",
      "- 2d 23h · OPS / Runbook · asked of nobody · Question 2? · https://dispatch.example/projects/OPS/documents/runbook?ask=ask-0002",
    ].join("\n")
  );
});

test("a past time says which person and which question it does not know, and names no other member", async () => {
  const { waiting_on_person: _person, question: _question, ...unknown } = row(1);
  const { client, queries } = dispatchOf((url) =>
    askListResponse([unknown, row(2)], url, AS_OF, [
      "/items/*/referenced_by_count",
      "/items/*/waiting_on_person",
      "/items/*/question",
      "/items/*/rewrite",
    ])
  );
  const named: string[] = [];

  const snapshot = await client.openAsksForProject("CORE", {
    asOf: AS_OF,
    absent: (pointers) => named.push(...pointers),
  });

  expect(queries()).toEqual([
    { project: "CORE", sort: "created_at", limit: "200", offset: "0", as_of: AS_OF },
  ]);
  expect(named).toEqual(["/items/*/waiting_on_person", "/items/*/question"]);
  expect(formatOpenAsksSummary(snapshot, undefined, { project: "CORE", asOf: AS_OF })).toBe(
    [
      "2 unanswered asks on the CORE project's active issues and documents, whoever authored them.",
      "",
      "Waiting on human (2):",
      `- 2d 23h · CORE-1: Issue 1 · asked of (left out at ${AS_OF}) · left out at ${AS_OF} · dispatch://CORE-1/ask/ask-0001`,
      "- 2d 23h · CORE-2: Issue 2 · asked of person@example.org · Question 2? · dispatch://CORE-2/ask/ask-0002",
      "",
      "Waiting on agent (0):",
    ].join("\n")
  );
});
