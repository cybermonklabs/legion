/** The value comparison (e2e/stub/answers/compare.ts), row by row of plan section 5's table "The
 *  value comparison": a builder's answer for an entry against the real server's answer to its
 *  request, the summary of a run, and the before-and-after field count of plan D7.
 *
 *  The server's side of each row is an answer the real server gave, copied byte for byte from a
 *  committed recording of the base into e2e/__tests__/fixtures/server-answers/ (each file's header
 *  names the base, the recording and the command that captured it). A row that needs the server
 *  to answer otherwise changes that copy in the row itself and says how. Row C12, a 204 with no
 *  body, waits for the value test's own capture of one. */
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { defineBuilder, defineBytesBuilder } from "../stub/answers/answer";
import {
  compareAnswer,
  failLine,
  fieldChanges,
  passLine,
  type ServerAnswer,
  summariseRun,
} from "../stub/answers/compare";
import type { AnswerBody } from "../stub/answers/contract";
import type { AnswerComparison } from "../stub/answers/types";

interface CapturedAnswer {
  readonly recording: string;
  readonly request: { readonly method: string; readonly url: string };
  readonly response: {
    readonly status: number;
    readonly contentType: string;
    readonly text?: string;
    readonly base64?: string;
  };
}

interface Capture {
  readonly header: {
    readonly base: string;
    readonly sources: readonly { readonly recording: string; readonly command: string }[];
    readonly taken: string;
  };
  readonly answers: readonly CapturedAnswer[];
}

const CAPTURES = [
  "issue",
  "inbox",
  "not-found",
  "version-tree",
  "empty-text",
  "null-body",
  "picture",
  "block-address",
] as const;
type CaptureName = (typeof CAPTURES)[number];

function capture(name: CaptureName): Capture {
  const path = fileURLToPath(
    new URL(`fixtures/server-answers/${name}.answer.json`, import.meta.url)
  );
  // Each file is written in this suite's own format, which the "captures" row below holds.
  const parsed: Capture = JSON.parse(readFileSync(path, "utf8"));
  return parsed;
}

function captured(name: CaptureName, index = 0): CapturedAnswer {
  const answer = capture(name).answers[index];
  if (answer === undefined) throw new Error(`${name}.answer.json holds no answer ${index}`);
  return answer;
}

/** A captured answer as the value test hands the server's answer to the comparison. */
function serverAnswer(name: CaptureName, index = 0): ServerAnswer {
  const { response } = captured(name, index);
  const body =
    response.base64 !== undefined
      ? Uint8Array.from(atob(response.base64), (char) => char.charCodeAt(0))
      : new TextEncoder().encode(response.text ?? "");
  return { status: response.status, contentType: response.contentType, body };
}

function capturedText(name: CaptureName, index = 0): string {
  const text = captured(name, index).response.text;
  if (text === undefined) throw new Error(`${name}.answer.json answer ${index} holds bytes`);
  return text;
}

function capturedJson(name: CaptureName, index = 0): unknown {
  return JSON.parse(capturedText(name, index));
}

/** The server answering a JSON body of its own in place of the captured one. */
function serverSaying(status: number, body: unknown): ServerAnswer {
  return {
    status,
    contentType: "application/json",
    body: new TextEncoder().encode(`${JSON.stringify(body)}\n`),
  };
}

// The builders' defaults below are the bodies the real server answered for these routes, which
// stub-recordings.test.ts holds to dispatch-openapi.json, so each is its route's contract body.
const issueBody = capturedJson("issue") as AnswerBody<"/api/v1/issues/{key}", "GET", 200>;
const issue = defineBuilder(
  { name: "issue", route: "/api/v1/issues/{key}", method: "GET", status: 200 },
  issueBody
);
const issueFields = {
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/status" },
    { kind: "value", pointer: "/assignee" },
    { kind: "present", pointer: "/primary_artifact_id" },
  ],
  minted: ["/created_at", "/updated_at"],
} satisfies { compare: AnswerComparison[]; minted: string[] };

const notFound = defineBuilder(
  { name: "issueNotFound", route: "/api/v1/issues/{key}", method: "GET", status: 404 },
  { code: "NOT_FOUND", error: "not found" }
);

const textBody = capturedJson("empty-text") as AnswerBody<
  "/api/v1/artifacts/{id}/text",
  "GET",
  200
>;
const artifactText = defineBuilder(
  { name: "artifactText", route: "/api/v1/artifacts/{id}/text", method: "GET", status: 200 },
  textBody
);

const versionBody = capturedJson("version-tree") as AnswerBody<
  "/api/v1/artifacts/{id}/versions/{number}",
  "GET",
  200
>;
const version = defineBuilder(
  {
    name: "artifactVersion",
    route: "/api/v1/artifacts/{id}/versions/{number}",
    method: "GET",
    status: 200,
  },
  versionBody
);

const asksBody = capturedJson("inbox", 0) as AnswerBody<"/api/v1/issues/{key}/asks", "GET", 200>;
const asks = defineBuilder(
  { name: "issueAsks", route: "/api/v1/issues/{key}/asks", method: "GET", status: 200 },
  asksBody
);
const inboxBody = capturedJson("inbox", 1) as AnswerBody<"/api/v1/inbox", "GET", 200>;
const inbox = defineBuilder(
  { name: "inbox", route: "/api/v1/inbox", method: "GET", status: 200 },
  inboxBody
);

const daemon = defineBuilder(
  {
    name: "projectDaemon",
    route: "/api/v1/projects/{key}/legion/daemon",
    method: "GET",
    status: 200,
  },
  null
);

const picture = defineBytesBuilder(
  {
    name: "artifactVersionBytes",
    route: "/api/v1/artifacts/{id}/versions/{number}",
    method: "GET",
    status: 200,
  },
  { contentType: "image/png", base64: captured("picture").response.base64 ?? "" }
);

describe("the captured server answers", () => {
  test("each names the base, the recording it was copied from and the command that captured it", () => {
    for (const name of CAPTURES) {
      const { header, answers } = capture(name);
      expect(header.base).toBe("6fe28d84be4f");
      expect(header.sources.length).toBeGreaterThan(0);
      for (const source of header.sources) {
        expect(source.recording).toStartWith("packages/dispatch/e2e/__recordings__/stub/");
        expect(source.command).toMatch(/^bun run e2e:stub:record -- [a-z-]+\.stub$/);
      }
      expect(answers.length).toBeGreaterThan(0);
      for (const answer of answers) {
        expect(header.sources.map(({ recording }) => recording)).toContain(answer.recording);
        expect(answer.response.status).toBeGreaterThan(0);
        expect(answer.response.text === undefined).toBe(answer.response.base64 !== undefined);
      }
    }
  });
});

describe("the value comparison (plan section 5)", () => {
  test("C1: equal status and compared fields give no difference", () => {
    expect(compareAnswer(issue(), issueFields, serverAnswer("issue"))).toEqual([]);
    expect(
      compareAnswer(
        notFound(),
        {
          compare: [
            { kind: "value", pointer: "/code" },
            { kind: "value", pointer: "/error" },
          ],
          minted: [],
        },
        serverAnswer("not-found")
      )
    ).toEqual([]);
    // An empty text: builder and server agree that it carries no tree.
    expect(
      compareAnswer(
        artifactText({ token: "sha256:0000" }),
        { compare: [{ kind: "value", pointer: "" }], minted: ["/token"] },
        serverAnswer("empty-text")
      )
    ).toEqual([]);
  });

  test("C2: another status names the route and both statuses", () => {
    expect(compareAnswer(issue(), issueFields, serverAnswer("not-found"))).toEqual([
      { route: "GET /api/v1/issues/{key}", pointer: "status", expected: "200", got: "404" },
    ]);
  });

  test("C3: a value field that differs names the route and the pointer, with both values", () => {
    expect(compareAnswer(issue({ title: "Ship it" }), issueFields, serverAnswer("issue"))).toEqual([
      {
        route: "GET /api/v1/issues/{key}",
        pointer: "/title",
        expected: '"Ship it"',
        got: '"Ship the release"',
      },
    ]);
    // A tree node that differs is named by its own pointer, not by the whole tree's.
    const otherTree = JSON.parse(
      JSON.stringify(versionBody.markdown_tree).replace('"strike_through"', '"em"')
    ) as typeof versionBody.markdown_tree;
    expect(
      compareAnswer(
        version({ markdown_tree: otherTree }),
        { compare: [{ kind: "value", pointer: "/markdown_tree" }], minted: [] },
        serverAnswer("version-tree")
      )
    ).toEqual([
      {
        route: "GET /api/v1/artifacts/{id}/versions/{number}",
        pointer: "/markdown_tree/content/3/content/1/marks/0/type",
        expected: '"em"',
        got: '"strike_through"',
      },
    ]);
  });

  test("C4: a minted field with the same type and another value gives no difference", () => {
    expect(
      compareAnswer(
        issue({ created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z" }),
        { ...issueFields, compare: [...issueFields.compare, { kind: "value", pointer: "" }] },
        serverAnswer("issue")
      )
    ).toEqual([]);
  });

  test("C5: a minted field of another type names the route and the pointer", () => {
    const server = serverSaying(200, { ...issueBody, created_at: 1764273101 });
    expect(compareAnswer(issue(), issueFields, server)).toEqual([
      {
        route: "GET /api/v1/issues/{key}",
        pointer: "/created_at",
        expected: "string",
        got: "number",
      },
    ]);
  });

  test("C6: a compared pointer the server's body lacks names the route and the pointer", () => {
    const [first] = inboxBody;
    if (first === undefined) throw new Error("the captured Inbox holds no row");
    const sixRows = [
      ...inboxBody,
      { ...first, id: "0d6c4c5e-0000-4000-8000-000000000006", question: "One more ask" },
    ];
    expect(
      compareAnswer(
        inbox(sixRows),
        { compare: [{ kind: "value", pointer: "/5/question" }], minted: [] },
        serverAnswer("inbox", 1)
      )
    ).toEqual([
      {
        route: "GET /api/v1/inbox",
        pointer: "/5/question",
        expected: '"One more ask"',
        got: "absent",
      },
    ]);
    // A builder that states a tree beside an empty text, where the server sends none.
    const tree = { type: "doc", content: [] };
    expect(
      compareAnswer(
        artifactText({ markdown_tree: tree }),
        { compare: [{ kind: "value", pointer: "/markdown_tree" }], minted: [] },
        serverAnswer("empty-text")
      )
    ).toEqual([
      {
        route: "GET /api/v1/artifacts/{id}/text",
        pointer: "/markdown_tree",
        expected: '{"type":"doc","content":[]}',
        got: "absent",
      },
    ]);
  });

  test("C7: length and present comparisons hold and fail as their kind says", () => {
    const lengthOfAll = { compare: [{ kind: "length", pointer: "" }], minted: [] } satisfies {
      compare: AnswerComparison[];
      minted: string[];
    };
    expect(compareAnswer(asks(), lengthOfAll, serverAnswer("inbox", 0))).toEqual([]);
    expect(compareAnswer(inbox(), lengthOfAll, serverAnswer("inbox", 1))).toEqual([]);
    expect(
      compareAnswer(inbox(inboxBody.slice(0, 4)), lengthOfAll, serverAnswer("inbox", 1))
    ).toEqual([{ route: "GET /api/v1/inbox", pointer: "", expected: "length 4", got: "length 5" }]);

    const treePresent = {
      compare: [{ kind: "present", pointer: "/0/question_tree" }],
      minted: [],
    } satisfies { compare: AnswerComparison[]; minted: string[] };
    expect(compareAnswer(inbox(), treePresent, serverAnswer("inbox", 1))).toEqual([]);
    // The server sends its rows with no question tree.
    const withoutTrees = inboxBody.map(({ question_tree: _tree, ...row }) => row);
    expect(compareAnswer(inbox(), treePresent, serverSaying(200, withoutTrees))).toEqual([
      {
        route: "GET /api/v1/inbox",
        pointer: "/0/question_tree",
        expected: "present",
        got: "absent",
      },
    ]);
    // A null answer, which `present` reads as not there.
    expect(
      compareAnswer(
        inbox(),
        { compare: [{ kind: "present", pointer: "/0/last_reply" }], minted: [] },
        serverAnswer("inbox", 1)
      )
    ).toEqual([]);
  });

  test("C8: a run that ran fewer ids than the inventory, or another id, fails naming them; 0 entries prints UNKNOWN", () => {
    expect(summariseRun(["a", "b", "c"], ["a", "b", "c"])).toEqual({
      ok: true,
      lines: ["ran 3 of 3 inventory entries"],
    });
    expect(summariseRun(["a", "c"], ["a", "b", "c"])).toEqual({
      ok: false,
      lines: [
        "NOT RUN b: an inventory entry this run did not compare",
        "ran 2 of 3 inventory entries",
      ],
    });
    expect(summariseRun(["a", "b", "x"], ["a", "b"])).toEqual({
      ok: false,
      lines: [
        "NOT IN INVENTORY x: run, and not in e2e/stub/answers/inventory.ts",
        "ran 2 of 2 inventory entries",
      ],
    });
    expect(summariseRun([], [])).toEqual({
      ok: false,
      lines: [
        "UNKNOWN: e2e/stub/answers/inventory.ts holds 0 entries, so this run compared none",
        "ran 0 of 0 inventory entries",
      ],
    });
  });

  test("C9: a bytes answer with the same type and bytes gives no difference; one byte or the type changed names the route with both", () => {
    const bytesOnly = { compare: [{ kind: "bytes" }], minted: [] } satisfies {
      compare: AnswerComparison[];
      minted: string[];
    };
    const server = serverAnswer("picture");
    expect(server.body.length).toBe(70);
    expect(compareAnswer(picture(), bytesOnly, server)).toEqual([]);

    const changed = Uint8Array.from(server.body);
    changed[33] = (changed[33] ?? 0) ^ 0xff;
    expect(
      compareAnswer(picture({ base64: btoa(String.fromCharCode(...changed)) }), bytesOnly, server)
    ).toEqual([
      {
        route: "GET /api/v1/artifacts/{id}/versions/{number}",
        pointer: "bytes",
        expected: `70 bytes, byte 33 0x${changed[33]?.toString(16).padStart(2, "0")}`,
        got: `70 bytes, byte 33 0x${server.body[33]?.toString(16).padStart(2, "0")}`,
      },
    ]);
    const shorter = server.body.slice(0, 69);
    expect(
      compareAnswer(picture({ base64: btoa(String.fromCharCode(...shorter)) }), bytesOnly, server)
    ).toEqual([
      {
        route: "GET /api/v1/artifacts/{id}/versions/{number}",
        pointer: "bytes",
        expected: "69 bytes",
        got: "70 bytes",
      },
    ]);
    expect(compareAnswer(picture({ contentType: "image/jpeg" }), bytesOnly, server)).toEqual([
      {
        route: "GET /api/v1/artifacts/{id}/versions/{number}",
        pointer: "content-type",
        expected: "image/jpeg",
        got: "image/png",
      },
    ]);
  });

  test("C10: a text and tree holding a block's address, built with the state's ids, give no difference; another text, block or document names the route and the pointer", () => {
    // The captured answer with each id it holds as a token, as an entry's answer(ids) fills them.
    const template = capturedText("block-address")
      .replaceAll("e9bc25f9-7540-41c5-ace3-948a1ede85d5", "{{block}}")
      .replaceAll("plan-md", "{{document}}")
      .replaceAll("CORE-1", "{{issue}}");
    const referencesBody = (text: string, ids: Readonly<Record<string, string>>) =>
      JSON.parse(
        text
          .replaceAll("{{block}}", ids.block ?? "")
          .replaceAll("{{document}}", ids.document ?? "")
          .replaceAll("{{issue}}", ids.issue ?? "")
      ) as AnswerBody<"/api/v1/references", "GET", 200>;
    const references = defineBuilder(
      { name: "references", route: "/api/v1/references", method: "GET", status: 200 },
      referencesBody(template, { block: "b", document: "d", issue: "CORE-9" })
    );
    const answer = (text: string, ids: Readonly<Record<string, string>>) =>
      references(referencesBody(text, ids));
    const excerpt = {
      compare: [
        { kind: "value", pointer: "/node/ref" },
        { kind: "value", pointer: "/edges/0/excerpt" },
      ],
      minted: [],
    } satisfies { compare: AnswerComparison[]; minted: string[] };
    const stateIds = {
      issue: "CORE-1",
      document: "plan-md",
      block: "e9bc25f9-7540-41c5-ace3-948a1ede85d5",
    };
    const server = serverAnswer("block-address");
    expect(compareAnswer(answer(template, stateIds), excerpt, server)).toEqual([]);

    const said =
      "Decided: dispatch://CORE-1/artifact/plan-md#b-e9bc25f9-7540-41c5-ace3-948a1ede85d5 holds.";
    const route = "GET /api/v1/references";
    const pointer = "/edges/0/excerpt/text";
    expect(
      compareAnswer(answer(template.replaceAll("Decided:", "Settled:"), stateIds), excerpt, server)
    ).toEqual([
      {
        route,
        pointer,
        expected: JSON.stringify(said.replace("Decided:", "Settled:")),
        got: JSON.stringify(said),
      },
    ]);
    const otherBlock = "0f0e0d0c-0b0a-4908-8706-050403020100";
    expect(
      compareAnswer(answer(template, { ...stateIds, block: otherBlock }), excerpt, server)
    ).toEqual([
      {
        route,
        pointer: "/node/ref",
        expected: `"dispatch://CORE-1/artifact/plan-md#b-${otherBlock}"`,
        got: `"dispatch://CORE-1/artifact/plan-md#b-${stateIds.block}"`,
      },
      {
        route,
        pointer,
        expected: JSON.stringify(said.replace(stateIds.block, otherBlock)),
        got: JSON.stringify(said),
      },
    ]);
    expect(
      compareAnswer(answer(template, { ...stateIds, document: "decisions-md" }), excerpt, server)
    ).toEqual([
      {
        route,
        pointer: "/node/ref",
        expected: `"dispatch://CORE-1/artifact/decisions-md#b-${stateIds.block}"`,
        got: `"dispatch://CORE-1/artifact/plan-md#b-${stateIds.block}"`,
      },
      {
        route,
        pointer,
        expected: JSON.stringify(said.replace("plan-md", "decisions-md")),
        got: JSON.stringify(said),
      },
    ]);
  });

  test('C11: a builder answering null, compared by value at the pointer "", agrees with the captured null; an object from the server names the route and the pointer ""', () => {
    const whole = { compare: [{ kind: "value", pointer: "" }], minted: [] } satisfies {
      compare: AnswerComparison[];
      minted: string[];
    };
    const server = serverAnswer("null-body");
    expect(new TextDecoder().decode(server.body)).toBe("null\n");
    expect(compareAnswer(daemon(), whole, server)).toEqual([]);

    const setting = {
      project: "CORE",
      state_url: "https://legion.example.test/state",
      created_by: { kind: "user", id: "alice", proven: true },
      updated_at: "2026-11-27T19:00:00Z",
    };
    expect(compareAnswer(daemon(), whole, serverSaying(200, setting))).toEqual([
      {
        route: "GET /api/v1/projects/{key}/legion/daemon",
        pointer: "",
        expected: "null",
        got: JSON.stringify(setting),
      },
    ]);
  });
});

describe("the value test's lines and plan D7's field count", () => {
  test("a PASS line and a FAIL line read as plan D5 prints them", () => {
    expect(passLine("nav-issue", "http", issue())).toBe(
      "PASS nav-issue http GET /api/v1/issues/{key} 200"
    );
    const [difference] = compareAnswer(
      issue({ title: "Ship it" }),
      issueFields,
      serverAnswer("issue")
    );
    if (difference === undefined) throw new Error("expected a difference");
    expect(failLine("nav-issue", "http", difference)).toBe(
      'FAIL nav-issue http GET /api/v1/issues/{key} /title: expected "Ship it" got "Ship the release"'
    );
  });

  test("a field that differs between the two reads before the write is volatile and not counted; every other changed field counts", () => {
    const before = { status: 200, body: { rows: [], total: 0, as_of: "2026-12-04T10:00:00Z" } };
    const again = { status: 200, body: { rows: [], total: 0, as_of: "2026-12-04T10:00:01Z" } };
    expect(
      fieldChanges([before, again], {
        status: 200,
        body: { rows: [], total: 0, as_of: "2026-12-04T10:00:02Z" },
      })
    ).toEqual({ changed: [], volatile: ["/as_of"] });
    expect(
      fieldChanges([before, again], {
        status: 200,
        body: { rows: [{ id: "r1" }], total: 1, as_of: "2026-12-04T10:00:02Z" },
      })
    ).toEqual({ changed: ["/rows", "/total", "/rows/0/id"], volatile: ["/as_of"] });
    expect(fieldChanges([before, before], { status: 404, body: { code: "NOT_FOUND" } })).toEqual({
      changed: ["status", "/rows", "/total", "/as_of", "/code"],
      volatile: [],
    });
  });
});
