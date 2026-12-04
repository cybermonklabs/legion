import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";

/**
 * Each member that dispatch://INFRA-7682 adds to an answer is new and optional: how an ask's
 * person was reached (R1), and who made a version, a decision and a merge (R2). A client built
 * before the change reads every answer as before, and a client built after it reads the answers
 * of a server built before, which sends none of these members.
 *
 * The server declares each member with `omitempty`, which is what renders it optional in the
 * OpenAPI documents, and `go run ./cmd/dispatch openapi --check` (in `packages/envoy`) holds the
 * documents to the Go route table. Neither that check nor `dispatch-api-spellings.test.ts` says
 * whether a member is optional: the first compares a fresh render with the committed bytes, and
 * the second reads only the shapes that a zod schema spells a second time. So this file reads
 * both committed documents for each member by name, and fails where one is missing from its
 * schema's `properties` or stands in its `required`.
 *
 * The documents are read from their files rather than imported, so the reading here is of their
 * JSON and of no type inferred from it.
 */

type Json = Record<string, unknown>;

function isObject(value: unknown): value is Json {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

/** The two documents, each by the API it declares. */
const DOCUMENTS = {
  "/api/v1": "dispatch-openapi.json",
  "/api/v2": "dispatch-openapi-v2.json",
} as const;

type Api = keyof typeof DOCUMENTS;

function schemasOf(api: Api): Json {
  const file = path.join(import.meta.dir, "../schemas", DOCUMENTS[api]);
  const document: unknown = JSON.parse(readFileSync(file, "utf8"));
  const components = isObject(document) ? document.components : undefined;
  const schemas = isObject(components) ? components.schemas : undefined;
  if (!isObject(schemas)) throw new Error(`${DOCUMENTS[api]} declares no components.schemas`);
  return schemas;
}

/**
 * The members the change added, each as the document that declares it, its schema by the name
 * that document gives it, and the member: one name for a member of the schema itself, and a
 * dotted path for a member of an object inside it (`run.model` is the `model` of the object that
 * `run` is).
 *
 * The two documents do not declare the same shapes. /api/v1 declares five ask rows and the
 * open-asks row `OpenAsk`, and answers an ask's write with `AskWithTrees`, one of the five.
 * /api/v2 declares one ask read, `AskV2`, and the write's answer apart: `AskWriteV2`, and
 * `AskWriteV2WithWriteAdviceOrSuggestionsOnlyAdvice` for a create. /api/v2's issue read
 * (`IssueReadV2`) names no pull request, so the merge members are /api/v1's alone.
 */
const NEW_MEMBERS: readonly (readonly [api: Api, schema: string, member: string])[] = [
  // R1: the step that gave an ask its person, on every shape that carries the person.
  ["/api/v1", "InboxRow", "waiting_on_source"],
  ["/api/v1", "IssueOpenAsk", "waiting_on_source"],
  ["/api/v1", "AskWithTrees", "waiting_on_source"],
  ["/api/v1", "AskThreadRow", "waiting_on_source"],
  ["/api/v1", "IssueAskRow", "waiting_on_source"],
  ["/api/v1", "OpenAsk", "waiting_on_source"],
  ["/api/v2", "AskV2", "waiting_on_source"],
  ["/api/v2", "AskWriteV2", "waiting_on_source"],
  ["/api/v2", "AskWriteV2WithWriteAdviceOrSuggestionsOnlyAdvice", "waiting_on_source"],
  // R2: the step run an agent session's write was made in, and the model its record names.
  ["/api/v1", "Actor", "run"],
  ["/api/v1", "Actor", "run.model"],
  ["/api/v2", "Actor", "run"],
  ["/api/v2", "Actor", "run.model"],
  // R2: who made the version that last changed a decision.
  ["/api/v1", "Decision", "changed_by"],
  ["/api/v2", "Decision", "changed_by"],
  // R2: a merged pull request's merge commit and merger, the agent session a bot's merge names,
  // and every merged pull request of an issue.
  ["/api/v1", "IssuePullRequest", "merge_commit"],
  ["/api/v1", "IssuePullRequest", "merger"],
  ["/api/v1", "IssuePullRequest", "merger.session"],
  ["/api/v1", "IssueDetails", "merged_pull_requests"],
];

interface Shape {
  readonly properties: Json;
  readonly required: readonly string[];
}

const SCHEMA_REF = "#/components/schemas/";

/**
 * The object a schema node declares, with every member it requires: its own `properties` and
 * `required`, together with those of the schema its `$ref` names and of each member of its
 * `allOf`. A document may declare a shape directly or as either wrapper around the schema that
 * holds the members, and a member that any part of an `allOf` requires is required. A node that
 * holds none of them answers nothing.
 */
function shapeOf(schemas: Json, node: unknown, seen = new Set<unknown>()): Shape | undefined {
  if (!isObject(node) || seen.has(node)) return undefined;
  seen.add(node);
  const wrapped = [
    ...(typeof node.$ref === "string" && node.$ref.startsWith(SCHEMA_REF)
      ? [schemas[node.$ref.slice(SCHEMA_REF.length)]]
      : []),
    ...(Array.isArray(node.allOf) ? node.allOf : []),
  ];
  const parts = wrapped
    .map((inner) => shapeOf(schemas, inner, seen))
    .filter((shape) => shape !== undefined);
  const own = isObject(node.properties) ? node.properties : undefined;
  const required: string[] = Array.isArray(node.required)
    ? node.required.filter((name) => typeof name === "string")
    : [];
  if (own === undefined && parts.length === 0 && required.length === 0) return undefined;
  return {
    properties: Object.assign({}, ...parts.map((part) => part.properties), own),
    required: [...parts.flatMap((part) => part.required), ...required],
  };
}

/** What is wrong with one member of the list, in words that name the document, the schema and
 *  the member, or nothing where the member is a property that its schema does not require. */
function problemOf(
  schemas: Json,
  file: string,
  schema: string,
  member: string
): string | undefined {
  if (!Object.hasOwn(schemas, schema)) return `${file} declares no schema ${schema}`;
  const names = member.split(".");
  let node = schemas[schema];
  let at = schema;
  for (const [index, name] of names.entries()) {
    const shape = shapeOf(schemas, node);
    if (shape === undefined) return `${file}: ${at} declares no object`;
    if (!Object.hasOwn(shape.properties, name)) {
      return `${file}: ${at} declares no property ${name}`;
    }
    if (index === names.length - 1 && shape.required.includes(name)) {
      return `${file}: ${at} requires ${name}`;
    }
    node = shape.properties[name];
    at = `${at}.${name}`;
  }
  return undefined;
}

test("each new response field is a property and none is required", () => {
  const schemas = { "/api/v1": schemasOf("/api/v1"), "/api/v2": schemasOf("/api/v2") };

  const problems = NEW_MEMBERS.map(([api, schema, member]) =>
    problemOf(schemas[api], DOCUMENTS[api], schema, member)
  ).filter((problem) => problem !== undefined);

  expect(
    problems,
    "a new member that a document does not declare reaches no client built from it, and one " +
      "that a document requires refuses the answer of a server built before the member"
  ).toEqual([]);
});

// The row above passes only through the branch that finds nothing wrong, so the reading is driven
// here over a small document of its own: a shape declared through `allOf` and `$ref`, with a
// member that is required, one that is missing and a schema that is not there.
test("the reading names a required member, a missing member and a missing schema", () => {
  const schemas: Json = {
    Row: {
      allOf: [
        { $ref: `${SCHEMA_REF}Base` },
        { properties: { added: { type: "string" } }, required: ["kept"] },
      ],
    },
    Base: {
      type: "object",
      properties: { kept: { type: "string" }, maker: { $ref: `${SCHEMA_REF}Maker` } },
    },
    Maker: {
      type: "object",
      properties: { login: { type: "string" }, session: { type: "string" } },
      required: ["login"],
    },
  };
  const read = (schema: string, member: string) => problemOf(schemas, "document", schema, member);

  expect(read("Row", "added")).toBeUndefined();
  expect(read("Row", "maker")).toBeUndefined();
  expect(read("Row", "maker.session")).toBeUndefined();
  expect(read("Row", "kept")).toBe("document: Row requires kept");
  expect(read("Row", "maker.login")).toBe("document: Row.maker requires login");
  expect(read("Row", "gone")).toBe("document: Row declares no property gone");
  expect(read("Row", "added.inside")).toBe("document: Row.added declares no object");
  expect(read("Absent", "added")).toBe("document declares no schema Absent");
});
