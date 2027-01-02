import { expect, test } from "bun:test";
import { DISPATCH_AS_OF_ABSENT_HEADER, DISPATCH_AS_OF_HEADER } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { type AskMembers, askListAnswer, askListResponse } from "../../test/ask-answers";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import { formatOpenAsksSummary } from "../dispatch-commands/render-item";
import { AnswerCut, DispatchClient, LIST_KEPT_CHANGING } from "../dispatch-http";

const AS_OF = "2026-12-04T08:00:00Z";
const START = Date.parse("2026-12-01T08:00:00Z");

type AskRow = AskMembers & { readonly id: string };

function row(n: number, members: AskMembers = {}): AskRow {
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

const idsOf = (asks: readonly { readonly id: string }[]) => asks.map(({ id }) => id);

const without = (asks: readonly AskRow[], gone: readonly AskRow[]) => {
  const ids = new Set(idsOf(gone));
  return asks.filter(({ id }) => !ids.has(id));
};

function dispatchOf(answer: (url: URL, request: number) => Response) {
  const { calls, fetchImpl } = fakeDispatchFetch({
    handler: ({ url }) =>
      url.pathname === "/api/v2/asks"
        ? answer(url, calls.length)
        : Response.json({ code: "NOT_FOUND", error: url.pathname }, { status: 404 }),
  });
  const client = new DispatchClient(
    "https://dispatch.example",
    bearerCredential(fixtureSecret("dsp")),
    fetchImpl,
    { retryNoRoute: false }
  );
  return { client, queries: () => calls.map(({ url }) => Object.fromEntries(url.searchParams)) };
}

function pageAfter(asks: readonly AskRow[], url: URL, members: object = {}): Response {
  if (url.searchParams.has("offset")) {
    return Response.json(
      { code: "INVALID_INPUT", error: "offset: this list takes page_token", input: "offset" },
      { status: 400 }
    );
  }
  const after = url.searchParams.get("page_token") ?? "";
  const rest = asks.filter(({ id }) => id > after);
  const page = rest.slice(0, Number(url.searchParams.get("limit")));
  const following = new URL(url);
  following.searchParams.set("page_token", page.at(-1)?.id ?? "");
  return Response.json(
    {
      ...askListAnswer(page, { searchParams: new URLSearchParams({ limit: "200" }) }, AS_OF),
      total: asks.length,
      next: page.length < rest.length ? following.pathname + following.search : null,
      ...members,
    },
    { headers: { [DISPATCH_AS_OF_HEADER]: AS_OF } }
  );
}

const ASKED = { project: "CORE", state: "open", sort: "created_at", limit: "200" };

test("a list of 450 open asks is read whole, by resolved priority and then the oldest first", async () => {
  const inherits = row(420, { priority: null, resolved_priority: 1, priority_from: "CORE-9000" });
  const own = row(300, { priority: 2, resolved_priority: 2 });
  const listed = [...rows(1, 299), own, ...rows(301, 419), inherits, ...rows(421, 450)];
  const { client, queries } = dispatchOf((url) => askListResponse(listed, url, AS_OF));

  const { count, asks } = await client.openAsksForProject("CORE");

  expect(idsOf(asks)).toEqual(
    idsOf([inherits, own, ...rows(1, 299), ...rows(301, 419), ...rows(421, 450)])
  );
  expect(count).toBe(450);
  expect(queries()).toEqual([ASKED, { ...ASKED, offset: "199" }, { ...ASKED, offset: "398" }]);
});

for (const [name, answered] of [
  ["one ask of the first page is", rows(100, 100)],
  ["a dozen asks before the page edge are", rows(100, 111)],
  ["a dozen asks with the last of the page among them are", rows(189, 200)],
  ["a dozen asks on both sides of the page edge are", rows(195, 206)],
  ["a dozen asks after the page edge are", rows(215, 226)],
] as const) {
  const before = rows(1, 236);
  const stayed = without(before, answered);

  test(`no ask that stays open is lost when ${name} answered between two pages`, async () => {
    for (const made of [[], rows(1001, 1000 + answered.length)]) {
      const after = [...stayed, ...made];
      const { client } = dispatchOf((url, request) =>
        askListResponse(request === 1 ? before : after, url, AS_OF)
      );

      const { asks } = await client.openAsksForProject("CORE");

      expect(idsOf(asks)).toEqual(
        idsOf(asks.length === before.length && made.length === 0 ? before : after)
      );
    }
  });
}

test("a server that names the next page is read by it, without offset, and loses no ask that stays open", async () => {
  const before = rows(1, 236);
  const stayed = without(before, rows(195, 206));
  const { client, queries } = dispatchOf((url, request) =>
    pageAfter(request === 1 ? before : stayed, url)
  );

  const { asks } = await client.openAsksForProject("CORE");

  expect(idsOf(asks)).toEqual(idsOf(without(before, rows(201, 206))));
  expect(queries()).toEqual([ASKED, { ...ASKED, page_token: "ask-0200" }]);
});

test.each([
  ["a first page without items", 1, { items: undefined }, "Dispatch returned an invalid list."],
  ["a later page without items", 2, { items: undefined }, "Dispatch returned an invalid list."],
  ["a later page that names no next", 2, { next: undefined }, "Dispatch returned an invalid list."],
  ["a last page that leaves rows out", 2, { items: rows(201, 235) }, LIST_KEPT_CHANGING],
])(
  "%s is refused, and not read as the end of the open asks",
  async (_page, at, members, refusal) => {
    const { client } = dispatchOf((url, request) =>
      pageAfter(rows(1, 236), url, request === at ? members : {})
    );

    await expect(client.openAsksForProject("CORE")).rejects.toThrow(refusal);
  }
);

test("the pages are asked for in an order that no write changes, so an ask that rises between them is not lost", async () => {
  const risen = row(220, { resolved_priority: 1 });
  const before = rows(1, 236);
  const after = [...rows(1, 219), risen, ...rows(221, 236)];
  const ranked = (asks: readonly AskRow[]) =>
    [...asks].sort(
      (left, right) =>
        Number(left["resolved_priority"] ?? 9) - Number(right["resolved_priority"] ?? 9)
    );
  const { client } = dispatchOf((url, request) => {
    const asks = request === 1 ? before : after;
    const paged = url.searchParams.get("sort") === "created_at" ? asks : ranked(asks);
    return askListResponse(paged, url, AS_OF);
  });

  const { asks } = await client.openAsksForProject("CORE");

  expect(idsOf(asks)).toEqual(idsOf([risen, ...rows(1, 219), ...rows(221, 236)]));
});

test("a list that moves in all three readings is refused, not shown in part", async () => {
  const { client, queries } = dispatchOf((url, request) =>
    askListResponse(rows(request, 235 + request), url, AS_OF)
  );

  await expect(client.openAsksForProject("CORE")).rejects.toThrow(LIST_KEPT_CHANGING);
  const reading = [ASKED, { ...ASKED, offset: "199" }];
  expect(queries()).toEqual([...reading, ...reading, ...reading]);
});

test("the ages count to the time of the reading that is shown, not to the clock of this machine", async () => {
  const { client } = dispatchOf((url, request) =>
    askListResponse(
      request === 1 ? rows(1, 236) : rows(2, 237),
      url,
      `2026-12-04T08:00:0${request}Z`
    )
  );

  const { as_of, asks } = await client.openAsksForProject("CORE");

  expect(as_of).toBe("2026-12-04T08:00:03Z");
  expect(asks[0]).toMatchObject({ id: "ask-0002", age_seconds: 3 * 86_400 + 1 });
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

  const open = await client.openAsksForProject("OPS");

  expect(formatOpenAsksSummary(open, "https://dispatch.example/", { project: "OPS" })).toBe(
    [
      "2 unanswered asks on the OPS project's active issues and documents, whoever authored them.",
      "",
      "Waiting on human (1):",
      "- 2d 23h · CORE-1: Issue 1 · asked of person@example.org · Question 1? · https://dispatch.example/issues/CORE-1/asks/ask-0001",
      "",
      "Waiting on agent (1):",
      "- 2d 23h · OPS / Runbook · asked of nobody · Question 2? · https://dispatch.example/projects/OPS/documents/runbook?ask=ask-0002",
    ].join("\n")
  );
});

test("each page of a past time is read at that time, by offset and by the next page", async () => {
  const at = { ...ASKED, as_of: AS_OF };
  for (const [answer, second] of [
    [(url: URL) => askListResponse(rows(1, 236), url, AS_OF), { ...at, offset: "199" }],
    [(url: URL) => pageAfter(rows(1, 236), url), { ...at, page_token: "ask-0200" }],
  ] as const) {
    const { client, queries } = dispatchOf(answer);

    const { count } = await client.openAsksForProject("CORE", { asOf: AS_OF });

    expect(count).toBe(236);
    expect(queries()).toEqual([at, second]);
  }
});

test("what a past time leaves out of a later page is named, by offset and by the next page", async () => {
  const leftOut = "/items/*/question";
  for (const answer of [
    (url: URL) => askListResponse(rows(1, 236), url, AS_OF),
    (url: URL) => pageAfter(rows(1, 236), url),
  ]) {
    const { client } = dispatchOf((url, request) => {
      const response = answer(url);
      if (request === 2) response.headers.set(DISPATCH_AS_OF_ABSENT_HEADER, leftOut);
      return response;
    });
    const named: string[] = [];

    await client.openAsksForProject("CORE", {
      asOf: AS_OF,
      absent: (pointers) => named.push(...pointers),
    });

    expect(named).toEqual([leftOut]);
  }
});

test("the open asks of a session are read whole, and the next page is asked with the same filter", async () => {
  const asked = { author_session: "ses-1", state: "open", sort: "created_at", limit: "200" };
  for (const [answer, second] of [
    [(url: URL) => askListResponse(rows(1, 236), url, AS_OF), { ...asked, offset: "199" }],
    [(url: URL) => pageAfter(rows(1, 236), url), { ...asked, page_token: "ask-0200" }],
  ] as const) {
    const { client, queries } = dispatchOf(answer);

    const { asks } = await client.openAsks("ses-1");

    expect(idsOf(asks)).toEqual(idsOf(rows(1, 236)));
    expect(queries()).toEqual([asked, second]);
  }
});

test("a past time says which person and which question it does not know, and names no member that is not printed", async () => {
  const { waiting_on_person: _person, question: _question, ...unknown } = row(1);
  const { client, queries } = dispatchOf((url) =>
    askListResponse([unknown, row(2)], url, AS_OF, [
      "/items/*/options",
      "/items/*/waiting_on_person",
      "/items/*/question",
      "/items/*/rewrite",
    ])
  );
  const cut = new AnswerCut();
  const named: string[] = [];

  const open = await client.openAsksForProject("CORE", {
    asOf: AS_OF,
    answeredAt: (time) => cut.answeredAt(time),
    absent: (pointers) => named.push(...pointers),
  });

  expect(queries()).toEqual([{ ...ASKED, as_of: AS_OF }]);
  expect(cut.cut).toBe(AS_OF);
  expect(named).toEqual(["/items/*/waiting_on_person", "/items/*/question"]);
  const [, , , line] = formatOpenAsksSummary(open, undefined, { asOf: AS_OF }).split("\n");
  expect(line).toContain(`asked of (left out at ${AS_OF}) · left out at ${AS_OF} · `);
});
