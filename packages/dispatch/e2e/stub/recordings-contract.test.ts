import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import {
  AskResolutionSchema,
  CheckStateChangedEventPayloadSchema,
  type DispatchEvent,
  issueClaimEventPayloadFields,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { Ajv2020, type ValidateFunction } from "ajv/dist/2020";

import {
  pairField,
  TREE_HOLDERS,
  TREE_PAIR_KINDS,
  TREE_PAIRS,
} from "../../web/src/__tests__/tree-pairs";
import { recordedOrigin } from "../stub/origin";
import { bodyUnread, type Har, type HarEntry } from "../stub/recording";
import {
  familyOf,
  recordingFamily,
  recordingsDirectory,
  recordingsUnder,
} from "../stub/recordings";

interface OpenApiDocument {
  components?: { schemas?: Record<string, unknown> };
  paths: Record<string, Record<string, OpenApiOperation | undefined> | undefined>;
}

interface OpenApiOperation {
  responses?: Record<string, { content?: Record<string, { schema?: unknown } | undefined> }>;
}

const documentPath = fileURLToPath(
  new URL("../../../contracts/schemas/dispatch-openapi.json", import.meta.url)
);
const document = JSON.parse(readFileSync(documentPath, "utf8")) as OpenApiDocument;
const v2DocumentPath = fileURLToPath(
  new URL("../../../contracts/schemas/dispatch-openapi-v2.json", import.meta.url)
);
const v2Document = JSON.parse(readFileSync(v2DocumentPath, "utf8")) as OpenApiDocument;

/** One generated document a recorded `/api` path is held to, with the ids it is registered under:
 *  `id` as generated, `trees` with the display-tree demand added (`demandingTrees`). Each is
 *  registered apart, so every `$ref` resolves into its own components. */
interface Contract {
  readonly document: OpenApiDocument;
  readonly id: string;
  readonly trees: string;
}

const v1Contract: Contract = { document, id: "dispatch", trees: "trees" };
const v2Contract: Contract = { document: v2Document, id: "dispatch-v2", trees: "trees-v2" };

const recordings = recordingsDirectory();

const files = recordingsUnder(recordings);

const routeTable = [v1Contract, v2Contract].flatMap((contract) =>
  Object.keys(contract.document.paths).map((route) => ({
    contract,
    route,
    segments: route.split("/"),
  }))
);

function routeOf(path: string): { contract: Contract; route: string } | undefined {
  const wanted = path.split("/");
  let best: { contract: Contract; route: string } | undefined;
  let bestLiterals = -1;
  for (const { contract, route, segments } of routeTable) {
    if (segments.length !== wanted.length) continue;
    let literals = 0;
    let matches = true;
    for (const [index, segment] of segments.entries()) {
      if (segment.startsWith("{") && segment.endsWith("}")) continue;
      if (segment !== wanted[index]) {
        matches = false;
        break;
      }
      literals += 1;
    }
    if (matches && literals > bestLiterals) {
      best = { contract, route };
      bestLiterals = literals;
    }
  }
  return best;
}

function step(name: string): string {
  return name.replaceAll("~", "~0").replaceAll("/", "~1");
}

function schemaPointer(root: string, route: string, method: string, code: string): string {
  return (
    `${root}#/paths/${step(route)}/${method}/responses/${step(code)}` +
    `/content/${step("application/json")}/schema`
  );
}

interface TreePair {
  schema: string;
  field: string;
}

const TREED_WHERE: Readonly<Record<string, Record<string, unknown>>> = {
  "PriorityAct.value": { properties: { field: { const: "description" } }, required: ["field"] },
};

function demandingTrees(node: unknown, name: string, demanded: TreePair[]): unknown {
  if (node === null || typeof node !== "object") return node;
  if (Array.isArray(node)) return node.map((held) => demandingTrees(held, name, demanded));
  const copied: Record<string, unknown> = {};
  for (const [key, held] of Object.entries(node)) copied[key] = demandingTrees(held, key, demanded);
  const properties = copied.properties;
  if (properties === null || typeof properties !== "object" || Array.isArray(properties)) {
    return copied;
  }
  const holdingContent = {
    properties: { content: { type: "array", minItems: 1 } },
    required: ["content"],
  };
  const demands: unknown[] = [];
  for (const field of Object.keys(properties)) {
    const one = Object.hasOwn(properties, `${field}_tree`);
    if (!one && !Object.hasOwn(properties, `${field}_trees`)) continue;
    demanded.push({ schema: name, field });
    const trees = one ? `${field}_tree` : `${field}_trees`;
    const pair = `${name}.${field}`;
    const kinds = Object.hasOwn(TREE_PAIR_KINDS, pair) ? TREE_PAIR_KINDS[pair] : undefined;
    const holdsText = {
      properties: {
        [field]: one ? { type: "string", minLength: 1 } : { type: "array", minItems: 1 },
        ...(kinds === undefined ? {} : { kind: { enum: kinds } }),
      },
      required: [field],
    };
    const where = TREED_WHERE[pair];
    demands.push({
      if: where === undefined ? holdsText : { allOf: [holdsText, where] },
      // biome-ignore lint/suspicious/noThenProperty: the JSON Schema keyword, never a thenable
      then: {
        properties: {
          [trees]: one ? holdingContent : { type: "array", minItems: 1, items: holdingContent },
        },
        required: [trees],
      },
    });
    if (kinds !== undefined) {
      demands.push({
        if: { properties: { kind: { not: { enum: kinds } } }, required: ["kind"] },
        // biome-ignore lint/suspicious/noThenProperty: the JSON Schema keyword, as above
        then: { not: { required: [trees] } },
      });
    }
  }
  if (demands.length === 0) return copied;
  const held = Array.isArray(copied.allOf) ? copied.allOf : [];
  return { ...copied, allOf: [...held, ...demands] };
}

const demandedPairs: TreePair[] = [];

const demandedV2Pairs: TreePair[] = [];

const demandedDocument = demandingTrees(document, "", demandedPairs) as Record<string, unknown>;
const demandedV2Document = demandingTrees(v2Document, "", demandedV2Pairs) as Record<
  string,
  unknown
>;
const withTrees = new Ajv2020({ allErrors: false, strict: false, validateFormats: false });
withTrees.addSchema({ $id: v1Contract.trees, ...demandedDocument });
withTrees.addSchema({ $id: v2Contract.trees, ...demandedV2Document });

const ajv = new Ajv2020({ allErrors: false, strict: false, validateFormats: false });
ajv.addSchema({ $id: v1Contract.id, ...document });
ajv.addSchema({ $id: v2Contract.id, ...v2Document });

interface ProxyContract {
  prefix: string;
  readable: string;
  referenceGroup: string;
  checkRunsGroup: string;
  checkRunsQuery: string;
  checkRunsQueries: Record<string, boolean>;
  workflowRunsGroup: string;
  workflowRunsQuery: string;
  workflowRunsCommit: string;
  workflowRunsQueries: Record<string, boolean>;
  errorCodes: string[];
  checkRuns: Record<string, unknown>;
  workflowRuns: Record<string, unknown>;
}
const proxyContract = JSON.parse(
  readFileSync(
    fileURLToPath(
      new URL(
        "../../../envoy/internal/dispatch/githubapi/testdata/proxy-contract.json",
        import.meta.url
      )
    ),
    "utf8"
  )
) as ProxyContract;

const githubPrefix = proxyContract.prefix;
const githubReadable = new RegExp(proxyContract.readable);
const checkRunsParameter = new RegExp(proxyContract.checkRunsQuery);
const workflowRunsParameter = new RegExp(proxyContract.workflowRunsQuery);

function queryHolds(query: string, allowed: RegExp, required: string): boolean {
  if (query === "") return required === "";
  const seen = new Set<string>();
  for (const parameter of query.split("&")) {
    const match = allowed.exec(parameter);
    if (match === null) return false;
    const name = match.slice(1).find((group) => group !== undefined) ?? "";
    if (seen.has(name)) return false;
    seen.add(name);
  }
  return required === "" || seen.has(required);
}

function workflowRunsOfOneCommit(query: string): boolean {
  return queryHolds(query, workflowRunsParameter, proxyContract.workflowRunsCommit);
}

function checkRunsByPage(query: string): boolean {
  return queryHolds(query, checkRunsParameter, "");
}

function exactSchema(fields: unknown): Record<string, unknown> {
  if (typeof fields === "string") return { type: fields };
  if (Array.isArray(fields)) return { items: exactSchema(fields[0]), type: "array" };
  const entries = Object.entries(fields as Record<string, unknown>);
  const [only] = entries;
  if (entries.length === 1 && only !== undefined && only[0] === "$nullable") {
    return { oneOf: [{ type: "null" }, exactSchema(only[1])] };
  }
  return {
    additionalProperties: false,
    properties: Object.fromEntries(entries.map(([name, field]) => [name, exactSchema(field)])),
    required: entries.map(([name]) => name),
    type: "object",
  };
}

const githubShapes = {
  reference: {
    properties: {
      body: { type: ["string", "null"] },
      head: { properties: { sha: { type: "string" } }, type: "object" },
      merged: { type: "boolean" },
      state: { type: "string" },
      title: { type: "string" },
    },
    required: ["state", "title"],
    type: "object",
  },
  checkRuns: exactSchema(proxyContract.checkRuns),
  workflowRuns: exactSchema(proxyContract.workflowRuns),
  error: {
    oneOf: [
      {
        properties: { code: { enum: proxyContract.errorCodes }, error: { type: "string" } },
        required: ["error", "code"],
        type: "object",
      },
      { properties: { message: { type: "string" } }, required: ["message"], type: "object" },
    ],
  },
} as const;
const githubValidators = Object.fromEntries(
  Object.entries(githubShapes).map(([name, schema]) => [name, ajv.compile(schema)])
) as Record<keyof typeof githubShapes, ValidateFunction>;

function checkGithubRead(entry: Har["log"]["entries"][number], url: URL, where: string): void {
  expect(entry.request.method, `${where}: the GitHub proxy reads only`).toBe("GET");
  const path = url.pathname.slice(githubPrefix.length);
  const match = githubReadable.exec(path);
  expect(match, `${where}: the GitHub proxy forwards no such path`).not.toBeNull();
  if (match === null) return;
  const query = url.search.slice(1);
  const workflowRuns = match.groups?.[proxyContract.workflowRunsGroup] !== undefined;
  const checkRuns = match.groups?.[proxyContract.checkRunsGroup] !== undefined;
  if (workflowRuns) {
    expect(
      workflowRunsOfOneCommit(query),
      `${where}: a workflow-runs read the proxy refuses - its query names no one commit`
    ).toBe(true);
  } else if (checkRuns) {
    expect(
      checkRunsByPage(query),
      `${where}: a check-runs read the proxy refuses - its query is not its page alone`
    ).toBe(true);
  } else {
    expect(
      query,
      `${where}: a pull request or issue read the proxy refuses - it takes no query`
    ).toBe("");
  }
  const status = entry.response.status;
  let shape: keyof typeof githubShapes;
  if (status !== 200) shape = "error";
  else if (workflowRuns) shape = "workflowRuns";
  else if (checkRuns) shape = "checkRuns";
  else shape = "reference";
  expect(status === 200 || status >= 400, `${where}: the proxy answers 200 or an error`).toBe(true);
  const body = entry.response.content.text;
  expect(body, `${where}: a GitHub answer with no body`).toBeDefined();
  if (body === undefined) return;
  const validate = githubValidators[shape];
  expect(
    validate(JSON.parse(body)),
    `${where}: the ${status} answer is not what the dashboard reads of it - ${ajv.errorsText(validate.errors)}`
  ).toBe(true);
}

const storedTextFields = new Set(TREE_PAIRS.map(pairField));

const claimReasons = new Set<string>(issueClaimEventPayloadFields.reason.options);

const checkStateReasons = new Set<string>(
  CheckStateChangedEventPayloadSchema.unwrap().shape.reason.options
);

const reasonWords: Readonly<Record<string, ReadonlySet<string> | "any">> = {
  "issue.claimed": claimReasons,
  "issue.released": claimReasons,
  "check.state_changed": checkStateReasons,
  "issue.pull_request_attribution_changed": "any",
};

function isReasonWord(event: RecordedEvent, at: string): boolean {
  if (at !== "payload.reason") return false;
  const words = Object.hasOwn(reasonWords, event.type) ? reasonWords[event.type] : undefined;
  if (words === undefined) return false;
  if (words === "any") return true;
  const payload = event.payload;
  if (payload === null || typeof payload !== "object" || !("reason" in payload)) return false;
  return typeof payload.reason === "string" && words.has(payload.reason);
}

function carriesEventTrees(schema: unknown): boolean {
  if (schema === null || typeof schema !== "object" || !("properties" in schema)) return false;
  const properties = schema.properties;
  if (properties === null || typeof properties !== "object") return false;
  return Object.hasOwn(properties, "payload") && Object.hasOwn(properties, "trees");
}

const eventRefs = new Set(
  Object.entries(document.components?.schemas ?? {})
    .filter(([, schema]) => carriesEventTrees(schema))
    .map(([name]) => `#/components/schemas/${name}`)
);

function isEventList(schema: unknown): boolean {
  if (schema === null || typeof schema !== "object" || !("items" in schema)) return false;
  const items = schema.items;
  if (items === null || typeof items !== "object" || !("$ref" in items)) return false;
  return typeof items.$ref === "string" && eventRefs.has(items.$ref);
}

interface RecordedEvent {
  id: number;
  type: string;
  payload: unknown;
  trees?: Record<string, unknown>;
}

function eventTextPaths(node: unknown, at: string, holder: string, found: string[]): string[] {
  if (node === null || typeof node !== "object") return found;
  if (Array.isArray(node)) {
    for (const [index, held] of node.entries()) {
      eventTextPaths(held, `${at}.${index}`, holder, found);
    }
    return found;
  }
  for (const [key, held] of Object.entries(node)) {
    const stored =
      storedTextFields.has(key) &&
      (!Object.hasOwn(TREE_HOLDERS, key) || TREE_HOLDERS[key].includes(holder));
    if (stored && typeof held === "string" && held !== "") {
      found.push(`${at}.${key}`);
    }
    eventTextPaths(held, `${at}.${key}`, key, found);
  }
  return found;
}

function holdsContent(tree: unknown): boolean {
  if (tree === null || typeof tree !== "object" || !("content" in tree)) return false;
  return Array.isArray(tree.content) && tree.content.length > 0;
}

function checkTrees(file: string): number {
  let events = 0;
  const har = JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har;
  for (const entry of har.log.entries) {
    if (entry.response.status !== 200) continue;
    const found = routeOf(new URL(entry.request.url).pathname);
    if (found === undefined) continue;
    const { contract, route } = found;
    const method = entry.request.method.toLowerCase();
    const declared = contract.document.paths[route]?.[method]?.responses ?? {};
    const code = declared["200"] === undefined ? "default" : "200";
    const schema = declared[code]?.content?.["application/json"]?.schema;
    const body = entry.response.content.text;
    if (
      schema === undefined ||
      body === undefined ||
      body.trim() === "" ||
      !(entry.response.content.mimeType ?? "").includes("json")
    ) {
      continue;
    }
    const validate = withTrees.getSchema(schemaPointer(contract.trees, route, method, code));
    if (validate === undefined) continue;
    const where = `${entry.request.method} ${new URL(entry.request.url).pathname} in ${file}`;
    const answered: unknown = JSON.parse(body);
    expect(
      validate(answered),
      `${where}: a stored text is answered without a display tree that draws it, so the row ` +
        `that reads it reads the browser's own parse - ${withTrees.errorsText(validate.errors)}`
    ).toBe(true);
    if (!isEventList(schema)) continue;
    for (const event of answered as RecordedEvent[]) {
      events += 1;
      for (const at of eventTextPaths(event.payload, "payload", "payload", [])) {
        if (isReasonWord(event, at)) continue;
        expect(
          holdsContent(event.trees?.[at]),
          `${where}: event ${event.id} (${event.type}) answers ${at} without a display tree ` +
            `to draw, so the row that reads it reads the browser's own parse`
        ).toBe(true);
      }
    }
  }
  return events;
}

describe("every committed recording answers what the generated contract declares", () => {
  test("there is at least one recording to check", () => {
    expect(files.length).toBeGreaterThan(0);
  });

  test("the GitHub proxy rule takes what the proxy forwards and refuses the rest", () => {
    expect(githubPrefix).toBe("/api/github/rest/");
    for (const forwarded of [
      "repos/acme/web/pulls/7",
      "repos/acme/web/issues/7",
      "repos/acme/web/commits/0123abc/check-runs",
      "repos/acme/web/actions/runs",
    ]) {
      expect(githubReadable.test(forwarded), forwarded).toBe(true);
    }
    for (const refused of [
      "repos/acme/web/contents/README.md",
      "user",
      "repos/acme/web/pulls/7/files",
    ]) {
      expect(githubReadable.test(refused), refused).toBe(false);
    }
    for (const [rule, verdicts] of [
      [workflowRunsOfOneCommit, proxyContract.workflowRunsQueries],
      [checkRunsByPage, proxyContract.checkRunsQueries],
    ] as const) {
      const entries = Object.entries(verdicts);
      expect(entries.length).toBeGreaterThan(0);
      expect(entries.filter(([query, verdict]) => rule(query) !== verdict)).toEqual([]);
    }
    for (const [path, group] of [
      ["repos/acme/web/pulls/7", proxyContract.referenceGroup],
      ["repos/acme/web/commits/0123abc/check-runs", proxyContract.checkRunsGroup],
      ["repos/acme/web/actions/runs", proxyContract.workflowRunsGroup],
    ] as const) {
      const groups = githubReadable.exec(path)?.groups ?? {};
      expect(
        Object.keys(groups).filter((name) => groups[name] !== undefined),
        path
      ).toEqual([group]);
    }
    expect(githubValidators.reference({ state: "open", title: "Ship it" })).toBe(true);
    expect(githubValidators.reference({ state: "open" })).toBe(false);
    const checkRun = {
      app: { id: 2 },
      check_suite: null,
      conclusion: null,
      id: 1,
      name: "ci",
      status: "queued",
    };
    expect(githubValidators.checkRuns({ check_runs: [checkRun] })).toBe(true);
    expect(githubValidators.checkRuns({ check_runs: [{ id: 1, name: "ci" }] })).toBe(false);
    expect(githubValidators.checkRuns({ check_runs: [{ ...checkRun, html_url: "" }] })).toBe(false);
    expect(githubValidators.checkRuns({ check_runs: [], total_count: 0 })).toBe(false);
    const run = { check_suite_id: 6, event: "push", name: "CI" };
    expect(githubValidators.workflowRuns({ total_count: 1, workflow_runs: [run] })).toBe(true);
    expect(
      githubValidators.workflowRuns({ total_count: 1, workflow_runs: [{ ...run, actor: {} }] })
    ).toBe(false);
    expect(githubValidators.error({ code: "GITHUB_PATH_REFUSED", error: "refused" })).toBe(true);
    expect(githubValidators.error({ code: "SOMETHING_ELSE", error: "refused" })).toBe(false);
  });

  test("an event's reason word carries no tree, and a written reason still does", () => {
    const claimed = { id: 1, payload: { reason: "takeover" }, type: "issue.claimed" };
    const changed = { id: 1, payload: { reason: "no_result" }, type: "check.state_changed" };
    const moved = {
      id: 1,
      payload: { reason: "the body's trailer names CORE-2" },
      type: "issue.pull_request_attribution_changed",
    };
    expect(claimReasons.size).toBeGreaterThan(1);
    expect(checkStateReasons.size).toBeGreaterThan(1);
    const rows: [string, RecordedEvent, string, boolean][] = [
      ["a claim's reason word", claimed, "payload.reason", true],
      ["a release's reason word", { ...claimed, type: "issue.released" }, "payload.reason", true],
      [
        "a claim's written reason",
        { ...claimed, payload: { reason: "the lane stalled overnight" } },
        "payload.reason",
        false,
      ],
      [
        "a claim word on a comment",
        { ...claimed, type: "comment.created" },
        "payload.reason",
        false,
      ],
      [
        "a reason on a type named for a prototype key",
        { ...claimed, type: "constructor" },
        "payload.reason",
        false,
      ],
      ["a check state's reason word", changed, "payload.reason", true],
      [
        "an empty check state reason",
        { ...changed, payload: { reason: "" } },
        "payload.reason",
        true,
      ],
      [
        "a check state's written reason",
        { ...changed, payload: { reason: "the runner lost its disk" } },
        "payload.reason",
        false,
      ],
      [
        "a check state word on a claim",
        { ...changed, type: "issue.claimed" },
        "payload.reason",
        false,
      ],
      [
        "a check state word on a comment",
        { ...changed, type: "comment.created" },
        "payload.reason",
        false,
      ],
      ["a check state's body", changed, "payload.body", false],
      ["an attribution move's reason", moved, "payload.reason", true],
      ["an attribution move's nested reason", moved, "payload.details.reason", false],
    ];
    for (const [what, event, at, word] of rows) {
      expect(isReasonWord(event, at), what).toBe(word);
    }
  });

  test("no layout recording replays an answer whose body it never read", () => {
    const layout = [
      "layout.stub.e2e.ts",
      "issue-header-layout.stub.e2e.ts",
      "inbox-approval-layout.stub.e2e.ts",
    ].flatMap((spec) => {
      const family = files.filter((file) => recordingFamily(file) === familyOf(spec));
      expect(family.length, `recordings for ${spec}`).toBeGreaterThan(0);
      return family;
    });
    const unread = layout.flatMap((file) =>
      (JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har).log.entries
        .filter(bodyUnread)
        .map(({ request }) => `${file}: ${request.method} ${new URL(request.url).pathname}`)
    );
    expect(unread, "answers whose body the recording never read").toEqual([]);
  });

  for (const file of files) {
    test(file, () => {
      const har = JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har;
      for (const entry of har.log.entries) {
        const url = new URL(entry.request.url);
        const where = `${entry.request.method} ${url.pathname} in ${file}`;
        expect(url.origin, `${where}: a committed recording names the placeholder origin`).toBe(
          recordedOrigin
        );
        if (url.pathname.startsWith(githubPrefix)) {
          checkGithubRead(entry, url, where);
          continue;
        }
        if (!/^\/api\/v[12]\//.test(url.pathname)) {
          expect(url.pathname, `${where}: no contract covers this route`).toBe("/auth/whoami");
          continue;
        }
        const found = routeOf(url.pathname);
        expect(found, `${where}: no route of the generated contract takes this path`).toBeDefined();
        if (found === undefined) continue;
        const { contract, route } = found;
        const method = entry.request.method.toLowerCase();
        const operation = contract.document.paths[route]?.[method];
        expect(operation, `${where}: the route declares no such method`).toBeDefined();
        const status = String(entry.response.status);
        const declared = operation?.responses ?? {};
        const code = declared[status] === undefined ? "default" : status;
        expect(
          declared[code],
          `${where}: the operation declares no ${status} and no default`
        ).toBeDefined();
        const body = entry.response.content.text;
        const mime = entry.response.content.mimeType ?? "";
        if (
          declared[code]?.content?.["application/json"]?.schema === undefined ||
          body === undefined ||
          body.trim() === "" ||
          !mime.includes("json")
        ) {
          continue;
        }
        const pointer = schemaPointer(contract.id, route, method, code);
        const validate = ajv.getSchema(pointer);
        expect(validate, `${where}: the contract holds no schema at ${pointer}`).toBeDefined();
        if (validate === undefined) continue;
        expect(
          validate(JSON.parse(body)),
          `${where}: the body fails the schema - ${ajv.errorsText(validate.errors)}`
        ).toBe(true);
      }
    });
  }
});

describe("every committed recording answers the display tree of every stored text", () => {
  test("the contract declares which stored texts carry a tree", () => {
    expect(demandedPairs.map(({ schema, field }) => `${schema}.${field}`).sort()).toEqual([
      ...TREE_PAIRS,
    ]);
    // The v2 document's pairs are its own schemas', which no list beside it names; a walk that
    // found none would leave every v2 answer demanded nothing.
    expect(demandedV2Pairs.length, "the pairs the v2 document declares").toBeGreaterThan(0);
  });

  test("every condition on a demand names a pair the contract declares", () => {
    const pairs = new Set(demandedPairs.map(({ schema, field }) => `${schema}.${field}`));
    expect(Object.keys(TREED_WHERE).filter((pair) => !pairs.has(pair))).toEqual([]);
  });

  test("the contract declares which schema an event is", () => {
    expect([...eventRefs].sort()).toEqual(["#/components/schemas/Event"]);
  });

  for (const file of files) {
    test(file, () => {
      checkTrees(file);
    });
  }

  test("the rows above read the events the recordings answer", () => {
    let checkedEvents = 0;
    for (const file of files) {
      checkedEvents += checkTrees(file);
      if (checkedEvents > 0) break;
    }
    expect(checkedEvents).toBeGreaterThan(0);
  });
});

describe("recorded event reasons keep the display-tree boundary", () => {
  const directories = temporaryDirectories("attribution-reason-recordings");
  const literalReason = `the body's trailer "Dispatch: CORE-2"`;
  let recording: Har;
  let response: HarEntry;
  let attribution: RecordedEvent;
  let payload: Record<string, unknown>;
  let drawing: unknown;

  function* issueEventResponses() {
    for (const file of files) {
      const har = JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har;
      for (const entry of har.log.entries) {
        if (
          entry.request.method !== "GET" ||
          !/^\/api\/v1\/issues\/[^/]+\/events$/.test(new URL(entry.request.url).pathname) ||
          entry.response.status !== 200 ||
          entry.response.content.text === undefined
        ) {
          continue;
        }
        const events = JSON.parse(entry.response.content.text) as DispatchEvent[];
        yield { har, entry, events };
      }
    }
  }

  beforeAll(() => {
    for (const { har, entry, events } of issueEventResponses()) {
      const found = events.find((event) => event.type === "issue.pull_request_attribution_changed");
      const tree = events.flatMap((event) => Object.values(event.trees ?? {})).find(holdsContent);
      if (found === undefined || tree === undefined) continue;
      recording = har;
      response = entry;
      attribution = { ...found, trees: undefined };
      payload = { ...found.payload, reason: literalReason };
      drawing = tree;
      return;
    }
    throw new Error(
      "No recorded issue events response carries an attribution move and a display tree"
    );
  });

  function checkEvents(events: unknown[]): number {
    const file = join(directories(), "events.har");
    const har: Har = {
      ...recording,
      log: {
        ...recording.log,
        entries: [
          {
            ...response,
            response: {
              ...response.response,
              content: { ...response.response.content, text: JSON.stringify(events) },
            },
          },
        ],
      },
    };
    writeFileSync(file, JSON.stringify(har));
    return checkTrees(relative(recordings, file));
  }

  function expectTreeRequired(event: RecordedEvent, at: string): void {
    for (const trees of [undefined, { [at]: { type: "doc", content: [] } }]) {
      expect(() => checkEvents([{ ...event, trees }])).toThrow(
        `(${event.type}) answers ${at} without a display tree`
      );
    }
    expect(checkEvents([{ ...event, trees: { [at]: drawing } }])).toBe(1);
  }

  test("recorded check-state reason codes do not hide unknown codes or ask resolution text", () => {
    for (const { events } of issueEventResponses()) {
      const state = events.find(
        (event) => event.type === "check.state_changed" && event.payload.reason !== ""
      );
      const ask = events.find(
        (event) => event.type === "ask.opened" && holdsContent(event.trees?.["payload.question"])
      );
      if (state?.type !== "check.state_changed" || ask?.type !== "ask.opened") continue;

      const code = { ...state, trees: undefined };
      expect(checkEvents([code])).toBe(1);
      expect(() =>
        checkEvents([{ ...code, payload: { ...state.payload, reason: "a new reason in prose" } }])
      ).toThrow("(check.state_changed) answers payload.reason without a display tree");
      expect(() =>
        checkEvents([
          { ...code, payload: { ...state.payload, details: { reason: ask.payload.question } } },
        ])
      ).toThrow("(check.state_changed) answers payload.details.reason without a display tree");

      const resolution = AskResolutionSchema.parse({
        kind: "resolved",
        reason: ask.payload.question,
        actor: ask.actor,
        at: ask.created_at,
      });
      const resolved = {
        ...ask,
        type: "ask.resolved",
        payload: { ...ask.payload, state: "resolved", resolution },
      };
      expect(() => checkEvents([code, resolved])).toThrow(
        "(ask.resolved) answers payload.resolution.reason without a display tree"
      );
      const trees = { ...ask.trees, "payload.resolution.reason": ask.trees?.["payload.question"] };
      expect(checkEvents([code, { ...resolved, trees }])).toBe(2);
      return;
    }
    throw new Error("No recorded issue events response carries a check state and an ask tree");
  });

  test("literal attribution reasons need no display tree", () => {
    for (const reason of [
      undefined,
      "",
      literalReason,
      "**bold** _emphasis_ `code` [link](https://example.com/path?q=a&b=c)",
      "CORE-2 dispatch://CORE-2/artifact/spec#b-choice @reviewer acme/widgets#42",
      String.raw`the body's trailer "Dispatch: CORE-2 \"quoted\" \\branch\tname"`,
    ]) {
      expect(
        checkEvents([{ ...attribution, payload: { ...payload, reason } }]),
        `literal reason ${JSON.stringify(reason)}`
      ).toBe(1);
    }
  });

  test("other event types still require a nonempty reason tree", () => {
    for (const type of [
      "comment.created",
      "result.retracted",
      "issue.claimed",
      "issue.released",
      "future.event",
      "issue.pull_request_attribution_change",
      "issue.pull_request_attribution_changed.extra",
      "issue.pull_request_attribution_changed ",
    ]) {
      expectTreeRequired({ ...attribution, type, payload }, "payload.reason");
    }
  });

  test("nested reasons in an attribution event still require a nonempty tree", () => {
    for (const [at, nested] of [
      ["payload.details.reason", { details: { reason: literalReason } }],
      ["payload.history.0.reason", { history: [{ reason: literalReason }] }],
    ] as const) {
      expectTreeRequired({ ...attribution, payload: { ...payload, ...nested } }, at);
    }
  });

  test("other Markdown fields in the same attribution event still require a nonempty tree", () => {
    for (const [at, added] of [
      ["payload.body", { body: "Stored body" }],
      ["payload.question", { question: "Stored question" }],
      ["payload.options.0.label", { options: [{ label: "Stored option" }] }],
    ] as const) {
      expectTreeRequired({ ...attribution, payload: { ...payload, ...added } }, at);
    }
  });

  test("an attribution event does not hide another event's missing or empty tree", () => {
    const literal = { ...attribution, payload };
    const comment = {
      ...attribution,
      id: attribution.id + 1,
      type: "comment.created",
      payload: { body: "Stored comment" },
    };
    for (const trees of [undefined, { "payload.body": { type: "doc", content: [] } }]) {
      const withoutTree = { ...comment, trees };
      for (const events of [
        [literal, withoutTree],
        [withoutTree, literal],
      ]) {
        expect(() => checkEvents(events)).toThrow(
          "(comment.created) answers payload.body without a display tree"
        );
      }
    }
    expect(checkEvents([literal, { ...comment, trees: { "payload.body": drawing } }])).toBe(2);
  });

  test("an attribution event still answers the response schema", () => {
    expect(() => checkEvents([{ ...attribution, payload, id: "not-an-event-id" }])).toThrow(
      "a stored text is answered without a display tree"
    );
    expect(checkEvents([{ ...attribution, payload }])).toBe(1);
  });
});
