import { describe, expect, test } from "bun:test";
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import type { z } from "zod";
import * as contract from "./dispatch-api";

/**
 * The approval reader inventory: every reader and writer, deployed or exported, of a document's
 * review, its approval and the `artifact.approved` and `artifact.changes_requested` payload, with
 * the way each one parses what Dispatch sends it. It is
 * `packages/contracts/testdata/approval-readers.json`, whose `about` points here. This comment
 * describes each of its other members, every path in them relative to `packages/`:
 *
 * - `readers`: the entries. The ids are the inventory's: G for Dispatch's own Go shapes, writers
 *   and wrappers, D for the Legion daemon's reads, C for this package's contracts and the
 *   published OpenAPI documents, T for the deployed TypeScript readers. Each entry names what it
 *   reads (`reads`), the source it describes (`anchors`, each `[file, text]`: the file, or a
 *   package directory ending in `/` for an envoy anchor, and the text it cites there), how it
 *   parses (`mode`), the tests in this tree that hold the entry
 *   (`held`, each `[file, name]`), and the tests the change that alters its shape adds (`later`,
 *   named so that change knows what it owes). Where a later change deleted the reader, or a part
 *   of it, the entry keeps its id and says what went and the pull request that took it
 *   (`removed`); an entry whose whole reader went anchors, holds and owes nothing. The tests read
 *   an entry's `id` and its `anchors`, and `REPLAYS` below holds each contract parser's replays
 *   under the id of its entry. `reads`, `mode`, `held`, `later` and `removed` are the inventory's
 *   record: no test reads them.
 * - `shape_parsers`: each exported contract schema that reaches the three shapes: the approval,
 *   the artifact that nests it, the version, or a field of the review payload or of the version.
 *   A test below holds it to this package's exports, and the deployed scans look for these names.
 * - `deployed_sources`: the deployed TypeScript trees. The tests of the package that holds a tree
 *   scan it (`deployedApprovalReaders` in `packages/envoy-client/test/approval-readers.ts`).
 * - `other_approvals`: the daemon files that decode a JSON member named approval of a shape that
 *   is no document's approval, each with what it is. The daemon's scan takes each as known.
 *
 * Two kinds of test keep it whole. A source read guards completeness: a new exported parser that
 * reaches these shapes, and a new route or wrapper of either OpenAPI document that answers them,
 * each fail here until the inventory names them. A deployed file that starts parsing the shapes
 * with a contract schema fails the scan its own package's tests run until an entry anchors it, and
 * so does a daemon file that starts decoding a JSON member named approval
 * (`TestEveryDaemonFileThatDecodesAnApprovalIsInTheInventory` in
 * `packages/daemon/internal/dispatch`, over the daemon trees that test names). In the envoy
 * module, the code-rule analyzer `approvalreaders` (`packages/envoy/internal/lint/approvalreaders`)
 * refuses a declaration that starts holding `model.ArtifactReview` until the text of an entry's
 * anchor stands inside it, and a non-test file whose strings start naming `artifact_reviews` until
 * the text of an entry's anchor stands in the file. It reads its own copy of this file's envoy
 * anchors (`approvalreaders.Anchors`), which
 * `TestTheApprovalReadersAnalyzersAnchorsAreTheInventorys` (`packages/envoy/internal/dispatch/api`)
 * holds to this file. An anchor whose text is empty or not in its file, or whose file is gone,
 * fails the check of the package that owns that file: the analyzer and its tests for an envoy
 * file, the daemon's scan for a daemon file, the deployed scan
 * (`deadAnchors`) in the test of the package whose tree holds the file, and "every anchor of a
 * contracts file cites text that file holds" below for a file of this package. Real parser replay
 * proves each parse mode: the captured answers under `fixtures/approval-readers` are what this
 * build's routes answered (`TestTheApprovalReaderFixturesAreThisBuildsAnswers` in
 * `packages/envoy/internal/dispatch/api`), and each replay reads the captured value it names
 * through its contract parser, as captured and with a member no release names.
 */

/** The packages directory, which every path of the inventory is relative to. */
const PACKAGES = path.join(import.meta.dir, "..", "..");

type Json = Record<string, unknown>;

/** One captured fixture's answers, by scenario. */
function captured(name: string): Record<string, Json> {
  return JSON.parse(
    readFileSync(new URL(`../fixtures/approval-readers/${name}`, import.meta.url), "utf8")
  ) as Record<string, Json>;
}

/** The answer of `scenario` in the captured fixture `name`, failing where it holds none. */
function answer(name: string, scenario: string): Json {
  const held = captured(name)[scenario];
  if (held === undefined) throw new Error(`${name} holds no ${scenario}`);
  return held;
}

/** The payload of the captured event `scenario`. */
function payloadOf(scenario: string): Json {
  return answer("events.json", scenario).payload as Json;
}

/** The text of `file`, relative to `packages/`. */
function source(file: string): string {
  return readFileSync(path.join(PACKAGES, file), "utf8");
}

/** What the tests read of an entry. */
interface Reader {
  readonly id: string;
  readonly anchors: readonly (readonly [string, string])[];
}

/** What the tests read of the inventory. */
const INVENTORY = JSON.parse(source("contracts/testdata/approval-readers.json")) as {
  readonly readers: readonly Reader[];
  readonly shape_parsers: readonly string[];
};
const READERS = INVENTORY.readers;

/** A contract parser of an entry, replayed by name over a captured value: `at` is the path to the
 *  object a member no release names is added to, and `mode` what the parser does with it. */
interface Replay {
  readonly schema: string;
  readonly value: () => unknown;
  readonly at: readonly string[];
  readonly mode: "strict" | "strip" | "passthrough";
}

/** Each contract parser's replays, under the id of the entry whose parser it is. */
const REPLAYS: Readonly<Record<string, readonly Replay[]>> = {
  C1: [
    {
      schema: "ArtifactApprovalSchema",
      value: () => answer("v1-artifact.json", "own").approval,
      at: [],
      mode: "strict",
    },
  ],
  C2: [
    {
      schema: "ArtifactSchema",
      value: () => answer("v1-artifact.json", "own"),
      at: ["approval"],
      mode: "strict",
    },
    {
      schema: "WrittenArtifactCreatedEventPayloadSchema",
      value: () => payloadOf("draft_created"),
      at: ["artifact"],
      mode: "strict",
    },
    {
      schema: "ArtifactCreatedEventPayloadSchema",
      value: () => payloadOf("draft_created"),
      at: ["artifact"],
      mode: "strip",
    },
  ],
  C3: [
    {
      schema: "VersionSchema",
      value: () => payloadOf("carried_version").version,
      at: [],
      mode: "strict",
    },
    {
      schema: "WrittenArtifactVersionEventPayloadSchema",
      value: () => payloadOf("carried_version"),
      at: ["version"],
      mode: "strict",
    },
    {
      schema: "ArtifactVersionEventPayloadSchema",
      value: () => payloadOf("carried_version"),
      at: ["version"],
      mode: "strip",
    },
  ],
  C4: [
    {
      schema: "WrittenArtifactReviewEventPayloadSchema",
      value: () => payloadOf("carried_approved"),
      at: [],
      mode: "strict",
    },
  ],
  C5: [
    {
      schema: "ArtifactReviewEventPayloadSchema",
      value: () => payloadOf("carried_approved"),
      at: [],
      mode: "strip",
    },
  ],
  C6: [
    {
      schema: "DispatchEventSchema",
      value: () => answer("events.json", "carried_approved"),
      at: ["payload"],
      mode: "passthrough",
    },
    {
      schema: "DispatchEventSchema",
      value: () => answer("events.json", "carried_approved"),
      at: [],
      mode: "strip",
    },
  ],
};

/**
 * The five routes that answer the review a person or a plan review gives (G15), each with the API
 * version whose document declares it. The inventory reads them through the two documents the route
 * table generates: the route table writes each route's answer into both documents;
 * `TestTheOpenAPIWriterPreservesTheEmittersBytes` holds the whole-document writer to the emitter,
 * and `contracts / check` checks the registered outputs before generating them. G15's own test
 * fails while a generated document lacks one of these routes or answers its 201 with anything but
 * the review this build writes, or while G15's anchors are not these routes in their documents
 * followed by the Go routes of REVIEW_ROUTE_FILES.
 */
const REVIEW_ROUTES = [
  ["v1", "/api/v1/artifacts/{id}/reviews"],
  ["v1", "/api/v1/artifacts/{id}/versions/{number}/reviews"],
  ["v1", "/api/v1/artifacts/{id}/plan-reviews"],
  ["v2", "/api/v2/artifacts/{id}/reviews"],
  ["v2", "/api/v2/artifacts/{id}/plan-reviews"],
] as const;
/**
 * The Go route that declares each route of REVIEW_ROUTES, in its order, relative to `packages/`.
 * Each declares `Response: model.ArtifactReview{}`, which the holding arm of the code-rule
 * analyzer `approvalreaders` holds to an anchor, G15's.
 */
const REVIEW_ROUTE_FILES = [
  "envoy/internal/dispatch/api/route_api_v1_artifacts_{id}_reviews+post.go",
  "envoy/internal/dispatch/api/route_api_v1_artifacts_{id}_versions_{number}_reviews+post.go",
  "envoy/internal/dispatch/api/route_api_v1_artifacts_{id}_plan-reviews+post.go",
  "envoy/internal/dispatch/api/route_api_v2_artifacts_{id}_reviews+post.go",
  "envoy/internal/dispatch/api/route_api_v2_artifacts_{id}_plan-reviews+post.go",
] as const;
/** Each version's generated document, relative to `packages/`. */
const DOCUMENT_FILES = {
  v1: "contracts/generated/dispatch-api-v1/openapi.json",
  v2: "contracts/generated/dispatch-api-v2/openapi.json",
} as const;

/** The member no release names that the parse-mode replays add. */
const UNNAMED = "a_member_no_release_names";

/** `value` with `member` set to `set` on the object at `at`. */
function withMember(value: unknown, at: readonly string[], member: string, set: unknown): unknown {
  const copy = structuredClone(value) as Json;
  let object = copy;
  for (const step of at) object = object[step] as Json;
  object[member] = set;
  return copy;
}

/** The value at `at` in `value`, or undefined. */
function valueAt(value: unknown, at: readonly string[]): unknown {
  let held: unknown = value;
  for (const step of at) {
    if (held === null || typeof held !== "object") return undefined;
    held = (held as Json)[step];
  }
  return held;
}

/** Whether `value` is a zod schema. */
function isSchema(value: unknown): value is z.ZodType {
  return value !== null && typeof value === "object" && "_zod" in value;
}

/** What `schema` does with a member it does not declare on the object at `at` of `value`, which
 *  it must read as it stands: refuse it (strict), drop it (strip) or keep it (passthrough). */
function measuredMode(schema: z.ZodType, value: unknown, at: readonly string[]): string {
  const read = schema.safeParse(value);
  if (!read.success) return `refuses the captured value: ${read.error.message}`;
  const added = schema.safeParse(withMember(value, at, UNNAMED, true));
  if (!added.success) {
    const refusesTheMember = added.error.issues.some(
      (issue) =>
        issue.code === "unrecognized_keys" &&
        issue.keys.includes(UNNAMED) &&
        issue.path.join(".") === at.join(".")
    );
    return refusesTheMember ? "strict" : `refuses it otherwise: ${added.error.message}`;
  }
  const kept = valueAt(added.data, at);
  const holds = kept !== null && typeof kept === "object" && UNNAMED in kept;
  return holds ? "passthrough" : "strip";
}

/** The members `schema` refuses as undeclared on the object at `at` of `value`, or undefined
 *  where it reads `value`. */
function refused(
  schema: z.ZodType,
  value: unknown,
  at: readonly (string | number)[] = []
): string[] | undefined {
  const read = schema.safeParse(value);
  if (read.success) return undefined;
  return read.error.issues.flatMap((issue) =>
    issue.code === "unrecognized_keys" && issue.path.join(".") === at.join(".") ? issue.keys : []
  );
}

const ENTRIES = [
  ...Array.from({ length: 22 }, (_, index) => `G${index + 1}`),
  ...Array.from({ length: 6 }, (_, index) => `D${index + 1}`),
  ...Array.from({ length: 10 }, (_, index) => `C${index + 1}`),
  ...Array.from({ length: 12 }, (_, index) => `T${index + 1}`),
];

describe("the approval reader inventory", () => {
  test("names every reader once, G1 to G22, D1 to D6, C1 to C10 and T1 to T12", () => {
    expect(READERS.map((reader) => reader.id)).toEqual(ENTRIES);
  });

  test("every anchor of a contracts file cites text that file holds", () => {
    const dead = READERS.flatMap((reader) =>
      reader.anchors
        .filter(([file]) => file.startsWith("contracts/"))
        .filter(
          ([file, text]) =>
            text === "" || !existsSync(path.join(PACKAGES, file)) || !source(file).includes(text)
        )
        .map(([file, text]) => `${reader.id}: ${file}: ${JSON.stringify(text)}`)
    );
    expect(dead).toEqual([]);
  });

  test("each contract parser's replayed parse mode matches REPLAYS", () => {
    const replays = Object.entries(REPLAYS).flatMap(([id, held]) => {
      if (!READERS.some((reader) => reader.id === id)) throw new Error(`no entry ${id}`);
      return held.map((replay) => {
        const schema = (contract as Record<string, unknown>)[replay.schema];
        if (!isSchema(schema)) throw new Error(`the contract exports no schema ${replay.schema}`);
        const what = `${id} ${replay.schema} at ${replay.at.join(".") || "the top"}`;
        const mode = measuredMode(schema, replay.value(), replay.at);
        return { measured: `${what}: ${mode}`, declared: `${what}: ${replay.mode}` };
      });
    });
    expect(replays.map(({ measured }) => measured)).toEqual(
      replays.map(({ declared }) => declared)
    );
  });
});

/** Whether `schema` is one of `targets` or holds one at any depth of its definition. */
function reaches(schema: unknown, targets: ReadonlySet<unknown>, seen: Set<unknown>): boolean {
  if (targets.has(schema)) return true;
  if (!isSchema(schema) || seen.has(schema)) return false;
  seen.add(schema);
  const def: unknown = Reflect.get(schema, "def");
  if (def === null || typeof def !== "object") return false;
  return Object.values(def).some((field) => {
    const inner = Array.isArray(field)
      ? field
      : field !== null && typeof field === "object" && !isSchema(field)
        ? Object.values(field)
        : [field];
    return inner.some((child) => reaches(child, targets, seen));
  });
}

/** Each `$ref` to a component schema anywhere inside `node`, by the schema's name. */
function refsIn(node: unknown, into = new Set<string>()): Set<string> {
  if (Array.isArray(node)) {
    for (const item of node) refsIn(item, into);
  } else if (node !== null && typeof node === "object") {
    const ref: unknown = Reflect.get(node, "$ref");
    if (typeof ref === "string" && ref.startsWith("#/components/schemas/")) {
      into.add(ref.slice("#/components/schemas/".length));
    }
    for (const value of Object.values(node)) refsIn(value, into);
  }
  return into;
}

interface OpenApiDocument {
  readonly components: { readonly schemas: Record<string, Json> };
  readonly paths: Record<string, Record<string, { readonly responses?: Json }>>;
}

const V1 = JSON.parse(source(DOCUMENT_FILES.v1)) as OpenApiDocument;
const V2 = JSON.parse(source(DOCUMENT_FILES.v2)) as OpenApiDocument;
const V1_SHAPES = [
  "ArtifactApproval",
  "ArtifactApprovalWithTrees",
  "ArtifactReview",
  "ArtifactReviewRead",
  "Version",
];
const V2_SHAPES = ["ArtifactApprovalWithTrees", "ArtifactReview", "ArtifactReviewRead", "Version"];

/** Every component schema of `document` that holds one of `targets`, at any depth of `$ref`s,
 *  and every 2xx answer of a route that answers one, as `METHOD path status`. */
function answering(document: OpenApiDocument, targets: readonly string[]) {
  const holding = new Set(targets);
  const componentRefs = Object.entries(document.components.schemas).map(
    ([name, schema]) => [name, [...refsIn(schema)]] as const
  );
  for (let grew = true; grew; ) {
    grew = false;
    for (const [name, refs] of componentRefs) {
      if (holding.has(name)) continue;
      if (refs.some((ref) => holding.has(ref))) {
        holding.add(name);
        grew = true;
      }
    }
  }
  const routes = Object.entries(document.paths).flatMap(([route, operations]) =>
    Object.entries(operations).flatMap(([method, operation]) =>
      Object.entries(operation.responses ?? {}).flatMap(([status, answered]) =>
        status.startsWith("2") && [...refsIn(answered)].some((ref) => holding.has(ref))
          ? [`${method.toUpperCase()} ${route} ${status}`]
          : []
      )
    )
  );
  return {
    wrappers: [...holding].filter((name) => !targets.includes(name)).sort(),
    routes: routes.sort(),
  };
}

describe("the inventory is complete", () => {
  test("every exported contract parser of the three shapes is an entry's", () => {
    const targets = new Set<unknown>([
      contract.ArtifactApprovalSchema,
      contract.ArtifactSchema,
      contract.VersionSchema,
      contract.artifactReviewEventPayloadFields.content_sha256,
      contract.versionFields.number,
    ]);
    const exported = Object.entries(contract as Record<string, unknown>)
      .filter(([, value]) => isSchema(value) && reaches(value, targets, new Set()))
      .map(([name]) => name)
      .sort();
    expect<readonly string[]>(exported).toEqual(INVENTORY.shape_parsers);
    const anchored = READERS.flatMap((reader) => reader.anchors.map(([, text]) => text));
    const unanchored = INVENTORY.shape_parsers.filter(
      (name) => !anchored.some((text) => text.includes(`export const ${name} =`))
    );
    expect(unanchored).toEqual([]);
  });

  test("every wrapper and route of both documents that answers the shapes is known", () => {
    expect(answering(V1, V1_SHAPES)).toEqual({
      wrappers: [
        "ApprovalGateLine",
        "ApprovalRequestResponse",
        "Artifact",
        "ArtifactReferences",
        "ArtifactUploadResponse",
        "ArtifactWithTrees",
        "EditArtifactResponse",
        "InboxRow",
        "IssueDetails",
        "IssueReferences",
        "MyRepliesResponse",
        "MyReplyRow",
        "OutgoingReference",
        "ReferenceMember",
        "StoredVersionAnswer",
      ],
      routes: [
        "GET /api/v1/agents/{session_id}/artifacts 200",
        "GET /api/v1/agents/{session_id}/artifacts/{slug} 200",
        "GET /api/v1/artifacts/{id} 200",
        "GET /api/v1/artifacts/{id}/references 200",
        "GET /api/v1/artifacts/{id}/reviews 200",
        "GET /api/v1/inbox 200",
        "GET /api/v1/issues/{key} 200",
        "GET /api/v1/issues/{key}/artifacts 200",
        "GET /api/v1/issues/{key}/artifacts/{slug} 200",
        "GET /api/v1/issues/{key}/references 200",
        "GET /api/v1/me/replies 200",
        "GET /api/v1/projects/{key}/artifacts 200",
        "GET /api/v1/projects/{key}/artifacts/{slug} 200",
        "PATCH /api/v1/artifacts/{id} 200",
        "POST /api/v1/agents/{session_id}/artifacts 201",
        "POST /api/v1/artifacts/{id}/_test/stored-version 200",
        "POST /api/v1/artifacts/{id}/approval-requests 200",
        "POST /api/v1/artifacts/{id}/approval-requests 201",
        "POST /api/v1/artifacts/{id}/edits 200",
        "POST /api/v1/artifacts/{id}/plan-reviews 201",
        "POST /api/v1/artifacts/{id}/restores 200",
        "POST /api/v1/artifacts/{id}/reviews 201",
        "POST /api/v1/artifacts/{id}/versions 201",
        "POST /api/v1/artifacts/{id}/versions/{number}/reviews 201",
        "POST /api/v1/issues/{key}/artifacts 201",
        "POST /api/v1/issues/{key}/artifacts/{slug}/edits 200",
        "POST /api/v1/issues/{key}/artifacts/{slug}/versions 201",
        "POST /api/v1/projects/{key}/artifacts 201",
        "POST /api/v1/projects/{key}/artifacts/{slug}/edits 200",
        "POST /api/v1/projects/{key}/artifacts/{slug}/versions 201",
      ],
    });
    expect(answering(V2, V2_SHAPES)).toEqual({
      wrappers: [
        "ApprovalRequestV2",
        "Artifact",
        "ArtifactReferenceV2",
        "ArtifactUploadV2",
        "ArtifactUploadV2WithDocumentWriteAdvice",
        "ArtifactUploadV2WithWriteAdviceOrDocumentWriteAdvice",
        "ArtifactV2",
        "EditArtifactResponse",
        "EditArtifactResponseWithWriteAdviceOrDocumentWriteAdvice",
        "IssueReadV2",
        "PageOfArtifactReferenceV2",
        "PageOfArtifactReviewRead",
        "PageOfArtifactV2",
        "PageOfReferenceRowV2",
        "PageOfVersion",
        "ReferenceRowV2",
        "StoredVersionAnswer",
      ],
      routes: [
        "GET /api/v2/agents/{session_id}/artifacts 200",
        "GET /api/v2/artifacts/{id} 200",
        "GET /api/v2/artifacts/{id}/references 200",
        "GET /api/v2/artifacts/{id}/reviews 200",
        "GET /api/v2/artifacts/{id}/versions 200",
        "GET /api/v2/issues/{key} 200",
        "GET /api/v2/issues/{key}/artifacts 200",
        "GET /api/v2/issues/{key}/references 200",
        "GET /api/v2/projects/{key}/artifacts 200",
        "PATCH /api/v2/artifacts/{id} 200",
        "POST /api/v2/_test/artifacts/{id}/stored-version 200",
        "POST /api/v2/agents/{session_id}/artifacts 201",
        "POST /api/v2/artifacts/{id}/approval-requests 200",
        "POST /api/v2/artifacts/{id}/approval-requests 201",
        "POST /api/v2/artifacts/{id}/edits 200",
        "POST /api/v2/artifacts/{id}/plan-reviews 201",
        "POST /api/v2/artifacts/{id}/restores 200",
        "POST /api/v2/artifacts/{id}/reviews 201",
        "POST /api/v2/artifacts/{id}/versions 201",
        "POST /api/v2/issues/{key}/artifacts 201",
        "POST /api/v2/projects/{key}/artifacts 201",
      ],
    });
  });
});

/** The members of a review every route and list answers, in both documents and the generated
 *  type. */
const REVIEW_MEMBERS = [
  "id",
  "artifact_id",
  "version",
  "state",
  "kind",
  "carries_version",
  "actor",
  "reason",
  "ask_id",
  "created_at",
  "content_sha256",
  "content_sha256_source",
] as const satisfies readonly (keyof contract.ArtifactReview)[];

/** The members of the review a review route answers: the review's own and, since a review is a
 *  write, who the write reached (`write_recipients`), which a read of the review leaves out. */
const REVIEW_ANSWER_MEMBERS = [
  ...REVIEW_MEMBERS,
  "write_recipients",
] as const satisfies readonly (keyof contract.ArtifactReview)[];

/** The 201 answer each review route declares: the review and nothing else. */
const REVIEW_ANSWER = {
  "application/json": { schema: { $ref: "#/components/schemas/ArtifactReview" } },
};

/** How each document closes the review: the v1 document leaves it open, the v2 document closes
 *  it. */
const REVIEW_CLOSED = { v1: undefined, v2: false } as const;

/** Each way `documents` differs from what G15 holds: a review route that is gone or whose 201
 *  answer is not exactly the review, and a review whose members or closure are not what this
 *  build's routes answer. */
function reviewRouteProblems(documents: Record<keyof typeof DOCUMENT_FILES, unknown>): string[] {
  const problems: string[] = [];
  for (const [version, route] of REVIEW_ROUTES) {
    const where = `${version} POST ${route} 201`;
    const answer = valueAt(documents[version], ["paths", route, "post", "responses", "201"]);
    const content = valueAt(answer, ["content"]);
    if (answer === undefined) problems.push(`${where}: no answer`);
    else if (!isDeepStrictEqual(content, REVIEW_ANSWER)) {
      problems.push(`${where}: answers ${JSON.stringify(content)}`);
    }
  }
  for (const version of ["v1", "v2"] as const) {
    const review = valueAt(documents[version], ["components", "schemas", "ArtifactReview"]);
    const members = Object.keys((valueAt(review, ["properties"]) ?? {}) as Json).sort();
    if (!isDeepStrictEqual(members, [...REVIEW_ANSWER_MEMBERS].sort())) {
      problems.push(`${version} ArtifactReview: members ${members.join(", ")}`);
    }
    const closed = valueAt(review, ["additionalProperties"]);
    if (closed !== REVIEW_CLOSED[version]) {
      problems.push(`${version} ArtifactReview: additionalProperties ${String(closed)}`);
    }
  }
  return problems;
}

describe("the review routes' answers, as the route table generates them (G15)", () => {
  test("each review route answers the review in both generated documents", () => {
    expect(reviewRouteProblems({ v1: V1, v2: V2 })).toEqual([]);
    expect(READERS.find((reader) => reader.id === "G15")?.anchors).toEqual([
      ...REVIEW_ROUTES.map(([version, route]) => [DOCUMENT_FILES[version], `"${route}"`] as const),
      ...REVIEW_ROUTE_FILES.map((file) => [file, "Response: model.ArtifactReview{}"] as const),
    ]);
  });

  // The negative control: copies of the generated documents, each with a change the route table
  // could make, which the check must name. The generated documents are left as they are.
  test("a document whose review route answers another shape or none fails the route check", () => {
    const gone = structuredClone(V1) as unknown;
    const paths = valueAt(gone, ["paths"]) as Json;
    Reflect.deleteProperty(paths, "/api/v1/artifacts/{id}/versions/{number}/reviews");
    const plan = valueAt(paths, ["/api/v1/artifacts/{id}/plan-reviews", "post", "responses"]);
    Reflect.deleteProperty(plan as Json, "201");
    expect(reviewRouteProblems({ v1: gone, v2: V2 })).toEqual([
      "v1 POST /api/v1/artifacts/{id}/versions/{number}/reviews 201: no answer",
      "v1 POST /api/v1/artifacts/{id}/plan-reviews 201: no answer",
    ]);

    const read = structuredClone(V2) as unknown;
    const schema = valueAt(read, [
      "paths",
      "/api/v2/artifacts/{id}/reviews",
      "post",
      "responses",
      "201",
      "content",
      "application/json",
      "schema",
    ]) as Json;
    schema.$ref = "#/components/schemas/ArtifactReviewRead";
    const readAnswer = {
      "application/json": { schema: { $ref: "#/components/schemas/ArtifactReviewRead" } },
    };
    expect(reviewRouteProblems({ v1: V1, v2: read })).toEqual([
      `v2 POST /api/v2/artifacts/{id}/reviews 201: answers ${JSON.stringify(readAnswer)}`,
    ]);

    const added = structuredClone(V2) as unknown;
    const properties = valueAt(added, ["components", "schemas", "ArtifactReview", "properties"]);
    (properties as Json).carried_from_version = { type: "integer" };
    const opened = valueAt(added, ["components", "schemas", "ArtifactReview"]) as Json;
    Reflect.deleteProperty(opened, "additionalProperties");
    const members = [...REVIEW_ANSWER_MEMBERS, "carried_from_version"].sort().join(", ");
    expect(reviewRouteProblems({ v1: V1, v2: added })).toEqual([
      `v2 ArtifactReview: members ${members}`,
      "v2 ArtifactReview: additionalProperties undefined",
    ]);
  });
});

/**
 * The chain G16 reads in the /api/v1 document, from the caller's reviews route to the members its
 * rows answer, as model.MyReviewsResponse, model.MyReviewRow and model.MyReviewDocument declare
 * them: each `$ref` on the way, at its path, with the schema it must name. The route's 200 answer
 * names MyReviewsResponse, whose `rows` items name MyReviewRow, whose `document` names
 * MyReviewDocument.
 */
const MY_REVIEWS_REFS = [
  [
    [
      "paths",
      "/api/v1/me/reviews",
      "get",
      "responses",
      "200",
      "content",
      "application/json",
      "schema",
      "$ref",
    ],
    "MyReviewsResponse",
  ],
  [
    ["components", "schemas", "MyReviewsResponse", "properties", "rows", "items", "$ref"],
    "MyReviewRow",
  ],
  [["components", "schemas", "MyReviewRow", "properties", "document", "$ref"], "MyReviewDocument"],
] as const;
/** The members G16 reads of those schemas, each at its path: the row's carried version, which the
 *  row takes from the review it embeds, and the slug of the row's document. */
const MY_REVIEWS_MEMBERS = [
  ["components", "schemas", "MyReviewRow", "properties", "carries_version"],
  ["components", "schemas", "MyReviewDocument", "properties", "slug"],
] as const;

/** Each way `document` differs from the chain G16 holds, named by its path: a `$ref` of
 *  MY_REVIEWS_REFS that is gone or names another schema, and a member of MY_REVIEWS_MEMBERS its
 *  schema does not declare. The check names each schema of the chain rather than following the
 *  `$ref`s, so neither a member another schema declares nor a `$ref` that stands elsewhere in the
 *  document stands in for the chain's own. */
function myReviewsProblems(document: unknown): string[] {
  const problems: string[] = [];
  for (const [at, schema] of MY_REVIEWS_REFS) {
    const ref = valueAt(document, at);
    if (ref !== `#/components/schemas/${schema}`) problems.push(`${at.join(".")}: ${String(ref)}`);
  }
  for (const at of MY_REVIEWS_MEMBERS) {
    if (valueAt(document, at) === undefined) problems.push(`${at.join(".")}: not declared`);
  }
  return problems;
}

describe("the caller's reviews route's answer, as the route table generates it (G16)", () => {
  test("the caller's reviews route answers rows that declare the carried version and the document's slug", () => {
    expect(myReviewsProblems(V1)).toEqual([]);
  });

  // The negative control: copies of the /api/v1 document, each with changes the route table could
  // make that leave the member or the `$ref` standing elsewhere in the document, which the check
  // must name by the chain's own path. The generated document is left as it is.
  test("a document whose reviews chain names another schema or drops a member fails the chain check", () => {
    // ArtifactReview still declares carries_version, and Artifact slug.
    const dropped = structuredClone(V1) as unknown;
    const rowMembers = valueAt(dropped, ["components", "schemas", "MyReviewRow", "properties"]);
    Reflect.deleteProperty(rowMembers as Json, "carries_version");
    const documentMembers = valueAt(dropped, [
      "components",
      "schemas",
      "MyReviewDocument",
      "properties",
    ]);
    Reflect.deleteProperty(documentMembers as Json, "slug");
    expect(myReviewsProblems(dropped)).toEqual([
      "components.schemas.MyReviewRow.properties.carries_version: not declared",
      "components.schemas.MyReviewDocument.properties.slug: not declared",
    ]);

    // The caller's reviews and replies routes swap their answers, so the `$ref` to
    // MyReviewsResponse still stands, under /api/v1/me/replies; and the row's document names
    // InboxDocument, which declares slug too.
    const retargeted = structuredClone(V1) as unknown;
    const answered = ["get", "responses", "200", "content", "application/json", "schema"];
    const reviews = valueAt(retargeted, ["paths", "/api/v1/me/reviews", ...answered]) as Json;
    reviews.$ref = "#/components/schemas/MyRepliesResponse";
    const replies = valueAt(retargeted, ["paths", "/api/v1/me/replies", ...answered]) as Json;
    replies.$ref = "#/components/schemas/MyReviewsResponse";
    const documentField = valueAt(retargeted, [
      "components",
      "schemas",
      "MyReviewRow",
      "properties",
      "document",
    ]) as Json;
    documentField.$ref = "#/components/schemas/InboxDocument";
    expect(myReviewsProblems(retargeted)).toEqual([
      "paths./api/v1/me/reviews.get.responses.200.content.application/json.schema.$ref: #/components/schemas/MyRepliesResponse",
      "components.schemas.MyReviewRow.properties.document.$ref: #/components/schemas/InboxDocument",
    ]);
  });
});

/** The members a later Dispatch adds to an approval, which no schema here declares. */
const ADDED_APPROVAL_MEMBERS = ["carried_from_version", "current_sha256", "digest_owed"] as const;

/** The captured review events, a person's own approval, a carried one, a plan review's and a
 *  request for changes. */
const REVIEW_EVENTS = [
  "own_approved",
  "carried_approved",
  "plan_review_approved",
  "changes_requested",
];

describe("the contract parsers replayed over what Dispatch's routes answered", () => {
  // C1: `ArtifactApprovalSchema` is strict. It reads every approval the default read answered and
  // the /api/v2 read's approval, in every approval state, and refuses each member a later Dispatch
  // adds, each on its own, as it refuses the reason's tree the dashboard's read adds: no deployed
  // reader invokes it, so the change that adds a member declares it here in the same change. The
  // hash-gate example of the daemon's fixtures carries two of those members, which it refuses.
  test("baseline strict approval schema rejects undeclared members", () => {
    const schema = contract.ArtifactApprovalSchema;
    for (const name of ["v1-artifact.json", "v2-artifact.json"]) {
      for (const [scenario, read] of Object.entries(captured(name))) {
        const approval = read.approval as Json;
        expect(refused(schema, approval), `${name} ${scenario}`).toBeUndefined();
        for (const member of ADDED_APPROVAL_MEMBERS) {
          const added = { ...approval, [member]: null };
          expect(refused(schema, added), `${name} ${scenario} ${member}`).toEqual([member]);
        }
      }
    }
    const withTrees: string[] = [];
    for (const [scenario, read] of Object.entries(captured("v1-artifact-trees.json"))) {
      const approval = read.approval as Json;
      const tree = "reason_tree" in approval;
      if (tree) withTrees.push(scenario);
      expect(refused(schema, approval), scenario).toEqual(tree ? ["reason_tree"] : undefined);
    }
    expect(withTrees).toEqual(["carried", "changes_requested"]);
    const hashGate = JSON.parse(
      readFileSync(new URL("../fixtures/hash-gate/artifact.json", import.meta.url), "utf8")
    ) as Json;
    expect(refused(schema, hashGate.approval)).toEqual(["current_sha256", "digest_owed"]);
  });

  // C2: the strict artifact nests the strict approval, so a member added to the approval is refused
  // wherever an artifact is parsed whole: the artifact read, and the created, renamed and removed
  // payloads that carry an artifact. The default read's projection parses; the dashboard's adds the
  // reason's tree, which the strict artifact refuses on the approvals that carry a reason. The
  // bus's reading of artifact.created keeps three fields of the artifact and drops the rest.
  test("nested artifact surfaces use the selected approval projection", () => {
    const removed = contract.ArtifactRemovedEventPayloadSchema;
    const renamed = contract.ArtifactRenamedEventPayloadSchema;
    for (const [scenario, read] of Object.entries(captured("v1-artifact.json"))) {
      expect(refused(contract.ArtifactSchema, read), scenario).toBeUndefined();
      expect(refused(removed, { artifact: read }), scenario).toBeUndefined();
      expect(refused(renamed, { artifact: read, previous_name: "x.md" }), scenario).toBeUndefined();
      const added = { ...read, approval: { ...(read.approval as Json), carried_from_version: 1 } };
      expect(refused(contract.ArtifactSchema, added, ["approval"]), scenario).toEqual([
        "carried_from_version",
      ]);
      expect(refused(removed, { artifact: added }, ["artifact", "approval"]), scenario).toEqual([
        "carried_from_version",
      ]);
    }
    for (const [scenario, read] of Object.entries(captured("v1-artifact-trees.json"))) {
      const tree = "reason_tree" in (read.approval as Json);
      expect(refused(contract.ArtifactSchema, read, ["approval"]), scenario).toEqual(
        tree ? ["reason_tree"] : undefined
      );
    }

    const written = contract.WrittenArtifactCreatedEventPayloadSchema;
    const created = payloadOf("draft_created");
    const artifact = created.artifact as Json;
    const draft = answer("v1-artifact.json", "draft").approval as Json;
    expect(refused(written, created)).toBeUndefined();
    const withDraft = { ...created, artifact: { ...artifact, approval: draft } };
    expect(refused(written, withDraft)).toBeUndefined();
    const addedApproval = { ...draft, digest_owed: false };
    const withAdded = { ...created, artifact: { ...artifact, approval: addedApproval } };
    expect(refused(written, withAdded, ["artifact", "approval"])).toEqual(["digest_owed"]);
    const bus = contract.ArtifactCreatedEventPayloadSchema.safeParse(withAdded);
    expect(bus.success && bus.data).toEqual({
      artifact: { id: "00000000-0000-4000-8000-000000000012", slug: "draft-md", name: "draft.md" },
    });
  });

  // C3: a version's `sha256` is the hash of its stored bytes and is declared; a `digest` is not,
  // so the strict version refuses it, alone and nested in the version event, and the bus's
  // reading of artifact.version keeps the version's number and summary alone.
  test("version digest is separate from byte sha256", () => {
    const schema = contract.VersionSchema;
    const versions = [
      ...Object.values(captured("v1-artifact.json")).flatMap((read) => read.versions as Json[]),
      payloadOf("carried_version").version as Json,
    ];
    for (const version of versions) {
      expect(refused(schema, version)).toBeUndefined();
      expect(refused(schema, { ...version, sha256: "b".repeat(64) })).toBeUndefined();
      expect(refused(schema, { ...version, digest: "a".repeat(64) })).toEqual(["digest"]);
    }
    const written = contract.WrittenArtifactVersionEventPayloadSchema;
    const event = payloadOf("carried_version");
    const digest = "a".repeat(64);
    const withDigest = { ...event, version: { ...(event.version as Json), digest } };
    expect(refused(written, event)).toBeUndefined();
    expect(refused(written, withDigest, ["version"])).toEqual(["digest"]);
    const bus = contract.ArtifactVersionEventPayloadSchema.safeParse(withDigest);
    expect(bus.success && bus.data).toEqual({
      artifact_id: "00000000-0000-4000-8000-000000000004",
      name: "notes.md",
      version: { number: 3, summary: null },
    });
  });

  // C4: the written review payload is the producer's exact contract: every captured
  // artifact.approved and artifact.changes_requested payload, a person's own, a carried one, a plan
  // review's and a request for changes, is one it declares member for member, and it refuses the
  // carry's source version, which a later producer adds with its declaration here.
  test("written review payloads match the producer", () => {
    const schema = contract.WrittenArtifactReviewEventPayloadSchema;
    const declared = Object.keys(contract.artifactReviewEventPayloadFields).sort();
    for (const scenario of REVIEW_EVENTS) {
      const payload = payloadOf(scenario);
      expect(refused(schema, payload), scenario).toBeUndefined();
      expect(Object.keys(payload).sort(), scenario).toEqual(declared);
      for (const provenance of [1, null]) {
        const added = { ...payload, carried_from_version: provenance };
        expect(refused(schema, added), scenario).toEqual(["carried_from_version"]);
      }
    }
  });

  // C5: the bus's reading of a review payload declares every member optional and drops what it
  // does not declare: the reviewer's kind and a carry's source version among them. It keeps the
  // content hash and its source, which it declares, and reads frames an older Dispatch wrote, with
  // no kind and no hash (the envelopes the daemon's intake tests replay, captured from one).
  test("tolerant review parsing keeps declared provenance and accepts old frames", () => {
    const schema = contract.ArtifactReviewEventPayloadSchema;
    for (const scenario of REVIEW_EVENTS) {
      const payload = payloadOf(scenario);
      const parsed = schema.safeParse({ ...payload, carried_from_version: 1 });
      const { kind: _kind, ...declared } = payload;
      expect(parsed.success && parsed.data, scenario).toEqual(declared);
    }
    for (const file of ["artifact-approved.json", "artifact-changes-requested.json"]) {
      const envelope = JSON.parse(
        source(`daemon/internal/intake/testdata/dispatch/${file}`)
      ) as Json;
      const event = JSON.parse(String(envelope.payload)) as Json;
      const old = event.payload as Json;
      expect("content_sha256" in old || "kind" in old, file).toBe(false);
      const parsed = schema.safeParse(old);
      expect(parsed.success && parsed.data, file).toEqual(old);
    }
  });

  // C6: the general event reader keeps every member of an event's payload, so a review event with a
  // member a later Dispatch adds reads whole, by the event schema and by the frame reader every
  // renderer goes through, which also keeps the event as it arrived.
  test("baseline general event reader accepts added review members", () => {
    for (const [scenario, event] of Object.entries(captured("events.json"))) {
      const payload = { ...(event.payload as Json), carried_from_version: 1, digest_owed: false };
      const added = { ...event, payload };
      const parsed = contract.DispatchEventSchema.safeParse(added);
      expect(parsed.success && parsed.data.payload, scenario).toEqual(payload);
      const reading = contract.readDispatchPayload(added);
      expect(reading.kind, scenario).toBe("event");
      if (reading.kind === "event") {
        expect(reading.event.payload, scenario).toEqual(payload);
        expect(reading.wireEvent, scenario).toBe(added);
      }
    }
  });

  // C7: the generated types are types only, erased before a test runs: what holds them is the type
  // check, which compiles REVIEW_MEMBERS and each member list below against the generated type,
  // and the documents they are generated from, which must list each member and no other. So none
  // of the members a later Dispatch adds is declared.
  test("generated review and approval types keep old members", () => {
    const reviewRead = [
      ...REVIEW_MEMBERS,
      "reason_tree",
    ] as const satisfies readonly (keyof contract.ArtifactReviewRead)[];
    const approval = [
      "state",
      "latest_version",
      "carries_version",
      "version",
      "by",
      "at",
      "seq",
      "reason",
      "ask_id",
      "content_sha256",
      "content_sha256_source",
      "requested_by",
      "waiting_on",
      "kind",
      "documents",
    ] as const satisfies readonly (keyof contract.ArtifactApproval)[];
    const approvalRead = [
      ...approval,
      "reason_tree",
    ] as const satisfies readonly (keyof contract.ArtifactApprovalWithTrees)[];
    const version = [
      "number",
      "named",
      "summary",
      "authors",
      "created_at",
      "size",
      "mime",
      "sha256",
      "token",
      // A new version is a write, so its answer names who the write reached.
      "write_recipients",
    ] as const satisfies readonly (keyof contract.Version)[];
    for (const [document, name, list] of [
      [V1, "ArtifactReview", REVIEW_ANSWER_MEMBERS],
      [V2, "ArtifactReview", REVIEW_ANSWER_MEMBERS],
      [V1, "ArtifactReviewRead", reviewRead],
      [V2, "ArtifactReviewRead", reviewRead],
      [V1, "ArtifactApproval", approval],
      [V1, "ArtifactApprovalWithTrees", approvalRead],
      [V2, "ArtifactApprovalWithTrees", approvalRead],
      [V1, "Version", version],
      [V2, "Version", version],
    ] as const) {
      const properties = (document.components.schemas[name]?.properties ?? {}) as Json;
      const members = Object.keys(properties).sort();
      expect(members, name).toEqual([...list].sort());
    }
  });

  // C8 and C9: the /api/v1 document closes none of these objects and the /api/v2 document closes
  // each, which is the one place a validator of an old document refuses a member Dispatch adds
  // (envoy-client's approval-readers test replays it with a validator).
  test("the published documents close what each one closes", () => {
    for (const name of V1_SHAPES) {
      expect(V1.components.schemas[name]?.additionalProperties, name).toBeUndefined();
    }
    for (const name of V2_SHAPES) {
      expect(V2.components.schemas[name]?.additionalProperties, name).toBe(false);
    }
  });
});
