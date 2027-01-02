import { expect, test } from "bun:test";
import { DISPATCH_AS_OF_ABSENT_HEADER, DISPATCH_AS_OF_HEADER } from "@legion/contracts";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  type AskMembers,
  askListAnswer,
  askListResponse,
  ownedAsksResponse,
} from "../../test/ask-answers";
import { fakeDispatchFetch } from "../../test/fake-dispatch";
import { bearerCredential } from "../bearer";
import { formatOpenAsksSummary } from "../dispatch-commands/render-item";
import { executeDispatchTool } from "../dispatch-execute";
import { AnswerCut, type AsOfRead, DispatchClient, LIST_KEPT_CHANGING } from "../dispatch-http";
import { messageFor } from "../errors";
import { WHOAMI_NO_CUT } from "./whoami-stand-in";

const SERVER = "https://dispatch.example";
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
  const client = new DispatchClient(SERVER, bearerCredential(fixtureSecret("dsp")), fetchImpl, {
    retryNoRoute: false,
  });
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

const askedOf = (url: URL): Record<string, string> => ({
  ...Object.fromEntries(url.searchParams),
  path: url.pathname,
});

const OWNED_LISTS: readonly [
  string,
  string,
  string,
  (client: DispatchClient, read?: AsOfRead) => Promise<readonly { readonly id: string }[]>,
][] = [
  [
    "an issue",
    "/api/v2/issues/CORE-1/asks",
    "/api/v1/issues/CORE-1/asks",
    (client, read) => client.listIssueAsks("CORE-1", "open", read),
  ],
  [
    "a document",
    "/api/v2/artifacts/doc-1/asks",
    "/api/v1/artifacts/doc-1/asks",
    (client, read) => client.getArtifactAsks("doc-1", "open", read),
  ],
];

test.each(OWNED_LISTS)(
  "the asks of %s are read whole, page by page at the present, and in one answer of the old address at a past time",
  async (_of, path, pastPath, list) => {
    const page = { path, state: "open", limit: "200" };
    for (const [read, asked] of [
      [
        {},
        [
          { ...page, offset: "0" },
          { ...page, offset: "199" },
        ],
      ],
      [{ asOf: AS_OF }, [{ path: pastPath, state: "open", as_of: AS_OF }]],
    ] as const) {
      const { calls, fetchImpl } = fakeDispatchFetch({
        handler: ({ url }) => {
          const answer = ownedAsksResponse(rows(1, 236), url);
          answer.headers.set(DISPATCH_AS_OF_HEADER, AS_OF);
          return answer;
        },
      });
      const credential = bearerCredential(fixtureSecret("dsp"));

      const asks = await list(new DispatchClient(SERVER, credential, fetchImpl), read);

      expect(idsOf(asks)).toEqual(idsOf(rows(1, 236)));
      expect(calls.map(({ url }) => askedOf(url))).toEqual([...asked]);
    }
  }
);

async function refusedRun(
  tool: string,
  args: Readonly<Record<string, unknown>>,
  handler: (route: string) => Response
) {
  const { calls, fetchImpl } = fakeDispatchFetch({
    handler: ({ method, url }) => handler(`${method} ${url.pathname}`),
  });
  const refusal = await executeDispatchTool({
    tool,
    args: { ...args },
    cwd: "/workspace",
    host: "omp",
    sessionId: "ses-1",
    config: {
      url: SERVER,
      credential: bearerCredential(fixtureSecret("dsp")),
    },
    env: {},
    exec: async () => ({ code: 1, stdout: "", stderr: "" }),
    sleep: async () => {},
    fetchImpl,
  }).then(
    ({ text }) => `printed: ${text}`,
    (error: unknown) => messageFor(error)
  );
  return { calls, refusal };
}

const refused = (status: number, code: string) =>
  Response.json({ code, error: "the server's words" }, { status });

const MADE_LATER = "7430fab3-1c2d-4e5f-8a9b-0c1d2e3f4a5b";

for (const [time, args, cut] of [
  ["--as-of", { as_of: AS_OF }, null],
  ["a token that carries a time", {}, AS_OF],
] as const) {
  test.each([
    ["its id", MADE_LATER, "this Dispatch holds no issue CORE-9"],
    ["a prefix of its id", MADE_LATER.slice(0, 8), "matches none of the asks on CORE-9"],
    ["the id of its block", "which-store", "the id of an :::ask block on CORE-9"],
  ])(
    `an ask read by %s with ${time}, of an issue that was made later, is refused by the empty list of the old address`,
    async (_by, id, sentence) => {
      const { calls, refusal } = await refusedRun(
        "dispatch_read",
        { ref: `dispatch://CORE-9/ask/${id}`, ...args },
        (route) => {
          if (route === "GET /api/v1/whoami") return Response.json({ ...WHOAMI_NO_CUT, cut });
          if (route === "GET /api/v1/issues/CORE-9/asks") {
            return Response.json([], { headers: { [DISPATCH_AS_OF_HEADER]: AS_OF } });
          }
          return refused(404, route.includes("/issues/") ? "ISSUE_NOT_FOUND" : "ASK_NOT_FOUND");
        }
      );

      expect(refusal).toContain(sentence);
      const reads = calls.filter(({ url }) => url.pathname !== "/api/v1/whoami");
      expect(reads.map(({ url }) => url.pathname)).toContain("/api/v1/issues/CORE-9/asks");
      expect(reads.map(({ url }) => url.searchParams.get("as_of"))).toEqual(reads.map(() => AS_OF));
    }
  );
}

const SPEC = { id: "doc-1", slug: "spec", name: "spec.md", kind: "doc", primary: true };

for (const [status, code] of [
  [404, "ISSUE_NOT_FOUND"],
  [403, "AS_OF_TOKEN_NOT_SERVED"],
] as const) {
  test.each([
    ["doc-edit", "dispatch_doc_edit", { ops: [{ op: "delete", block: "which-store" }] }],
    ["request-approval", "dispatch_request_approval", { summary: "The design is ready." }],
  ])(
    `%s writes nothing when the asks of its blocks are refused ${code} to a token that carries a time`,
    async (_name, tool, args) => {
      const { calls, refusal } = await refusedRun(
        tool,
        { issue: "CORE-9", artifact: "spec", ...args },
        (route) => {
          switch (route) {
            case "GET /api/v2/issues/CORE-9":
              return Response.json({
                key: "CORE-9",
                primary_artifact_id: SPEC.id,
                artifacts: [
                  {
                    ...SPEC,
                    approval: { state: "draft", latest_version: 4, carries_version: null },
                  },
                ],
              });
            case "GET /api/v2/artifacts/doc-1":
              return Response.json({
                blocks: [{ id: "which-store", type: "ask", from: 0, to: 90 }],
              });
            case "GET /api/v1/artifacts/doc-1/versions/4":
              return Response.json({ number: 4, markdown: "# Design" });
            case "GET /api/v2/issues/CORE-9/asks":
              return refused(status, code);
            default:
              return refused(403, "READ_ONLY_TOKEN");
          }
        }
      );

      expect(refusal).toContain(`${code}: `);
      expect(calls.map(({ url }) => url.pathname)).toContain("/api/v2/issues/CORE-9/asks");
      expect(calls.filter(({ method }) => method !== "GET")).toEqual([]);
    }
  );
}
