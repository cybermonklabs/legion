import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";
import {
  AskResolutionSchema,
  CheckStateChangedEventPayloadSchema,
  type DispatchEvent,
  issueClaimEventPayloadFields,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Page, Route } from "@playwright/test";
import { Ajv2020, type ValidateFunction } from "ajv/dist/2020";

import { apiPath, isApiPath } from "../api-path";
import { SOURCE_KINDS, stripQuestionDocuments } from "../question-documents";
import { listedRequests } from "../review-routes";
import { answers } from "../stub/fixtures/endpoint";
import { serveEndpoints } from "../stub/fixtures/fixtured";
import { world } from "../stub/fixtures/world";
import { recordedOrigin } from "../stub/origin";
import {
  bodyUnread,
  capturable,
  captureReads,
  type Har,
  type HarEntry,
  normalise,
  READS_ROUTE,
  type ReplayedAnswer,
  readAloneFromItsBatch,
  recordedWrite,
  retargeted,
} from "../stub/recording";
import {
  familyOf,
  recordingFamily,
  recordingsDirectory,
  recordingsUnder,
} from "../stub/recordings";
import { answerFromRecording } from "../stub/replay";
import { watchAnswers } from "../task-drawing/surfaces";
import { holdReads } from "../undo-updates";

const SHARED_TREE_PAIRS: readonly string[] = [
  "AcceptSuggestionResponse.body",
  "AgentConversationMessage.body",
  "ArchitectureComponentRead.prose",
  "ArchitectureTreeNoneRead.reason",
  "ArtifactApprovalWithTrees.reason",
  "ArtifactReviewRead.reason",
  "ArtifactVersionText.markdown",
  "AskAnswerWithTrees.selected",
  "AskAnswerWithTrees.text",
  "AskEditPreviousWithTrees.question",
  "AskOptionWithTrees.description",
  "AskOptionWithTrees.label",
  "AskResolutionWithTrees.reason",
  "BlockPinRead.text",
  "BroadcastCreated.body",
  "BroadcastRead.body",
  "BroadcastSummary.body",
  "Candidate.first_line",
  "CheckResult.observed",
  "CommentWithTrees.body",
  "CommentWriteResponse.body",
  "Decision.text",
  "GraphExcerptWithTrees.text",
  "GraphNodeRead.text",
  "IssueMessageResponse.body",
  "ItemBlock.text",
  "LensFinding.text",
  "LensFindingRead.text",
  "LensInvoked.verdict",
  "LensKindRead.words",
  "LensKindSourceRead.reference",
  "LensKindSourceRead.standard",
  "LensRead.verdict",
  "LensReadKind.words",
  "MessageReplyResult.body",
  "MessageWithTrees.body",
  "MyAnswerReply.body",
  "MyAnswerRow.question",
  "MyReplyReply.first_line",
  "MyReplyRow.subject",
  "PersonNode.title",
  "Priority.description",
  "PriorityAct.value",
  "PriorityRow.description",
  "ReferenceTarget.name",
  "ReferenceTargetPin.text",
  "ReplyBlockWithTrees.text",
  "RequirementCoverage.text",
  "RiskRead.early_warning",
  "RiskRead.heading",
  "RiskRead.prevention",
  "SearchResult.snippet",
  "SessionAnswer.selected",
  "SessionAnswer.text",
  "SessionAnswerAsk.question",
  "TextAsk.answer",
  "TextAsk.selected",
  "TextWordingWithTrees.body",
  "WriteSuggestion.snippet",
];

const V1_ONLY_TREE_PAIRS: readonly string[] = [
  "ArtifactText.markdown",
  "AskMentionResponse.question",
  "AskThreadRow.question",
  "AskWithTrees.question",
  "CheckBlock.text",
  "ConstraintRead.measurement",
  "ConstraintRead.reference",
  "ConstraintRead.standard",
  "ConstraintRead.taken_where",
  "ConstraintRead.value",
  "DecisionEntry.answer",
  "DecisionEntry.text",
  "GraphExcerpt.text",
  "InboxRow.question",
  "IssueAskRow.question",
  "IssueOpenAsk.question",
  "MyReviewRow.reason",
  "OpenAsk.question",
  "PostHistoryEntry.body",
  "PremortemLens.verdict",
  "PremortemRisk.early_warning",
  "PremortemRisk.heading",
  "PremortemRisk.prevention",
  "ReferenceLink.name",
  "ReferencedBy.excerpt",
  "RiskWritten.early_warning",
  "RiskWritten.heading",
  "RiskWritten.prevention",
];

const V2_ONLY_TREE_PAIRS: readonly string[] = [
  "AgentMessageV2.body",
  "ArtifactReferenceV2.excerpt",
  "ArtifactV2.markdown",
  "AskCreatedV2.question",
  "AskCreatedV2WithWriteAdviceOrSuggestionsOnlyAdvice.question",
  "AskV2.question",
  "AskWriteV2.question",
  "AskWriteV2WithWriteAdviceOrSuggestionsOnlyAdvice.question",
  "CheckV2.text",
  "CommentReadV2.body",
  "CommentWriteResponseWithWriteAdvice.body",
  "GoingRequest.words",
  "IssueMessageResponseWithWriteAdvice.body",
  "IssueTreeAnswer.text",
  "IssueTreeNode.text",
  "MeInboxAsk.question",
  "MessageReadV2.body",
  "MessageThreadV2.body",
  "PostCorrectionV2.body",
  "ReferenceRowV2.name",
  "WorkflowAskRead.question",
  "WorkflowIssueAskRead.question",
];

const TREE_PAIRS = {
  dispatch: [...SHARED_TREE_PAIRS, ...V1_ONLY_TREE_PAIRS].sort(),
  "dispatch-v2": [...SHARED_TREE_PAIRS, ...V2_ONLY_TREE_PAIRS].sort(),
};

const TREE_PAIR_KINDS: Readonly<Record<string, readonly string[]>> = {
  "ReferenceTarget.name": ["constraint", "interaction", "lens", "lens_kind", "risk"],
};

const TREE_HOLDERS: Readonly<Record<string, readonly string[]>> = {
  answer: ["asks", "entries"],
  description: ["options", "priorities"],
  label: ["options"],
  name: ["description_references", "linked_from", "links", "targets"],
  reference: ["constraints", "sources"],
  title: ["rows"],
  value: ["constraints"],
  verdict: ["lens", "lenses"],
  words: ["kind", "lens_kinds"],
};

interface OpenApiDocument {
  components?: { schemas?: Record<string, unknown> };
  paths: Record<string, Record<string, OpenApiOperation | undefined> | undefined>;
}

interface OpenApiOperation {
  requestBody?: unknown;
  responses?: Record<string, { content?: Record<string, { schema?: unknown } | undefined> }>;
}

function readDocument(file: string): OpenApiDocument {
  const path = fileURLToPath(new URL(`../../../contracts/schemas/${file}`, import.meta.url));
  return JSON.parse(readFileSync(path, "utf8")) as OpenApiDocument;
}

interface Contract {
  /** The id each Ajv instance below holds the document under. */
  readonly id: keyof typeof TREE_PAIRS;
  /** Every path under this prefix is a route of `document`. */
  readonly prefix: string;
  readonly document: OpenApiDocument;
  readonly routes: readonly { readonly route: string; readonly segments: readonly string[] }[];
  /** The `$ref` of each schema in `document` that is an event with its display trees. */
  readonly eventRefs: ReadonlySet<string>;
}

function contractOf(id: Contract["id"], prefix: string, document: OpenApiDocument): Contract {
  const routes = Object.keys(document.paths).map((route) => ({
    route,
    segments: route.split("/"),
  }));
  const eventRefs = new Set(
    Object.entries(document.components?.schemas ?? {})
      .filter(([, schema]) => carriesEventTrees(schema))
      .map(([name]) => `#/components/schemas/${name}`)
  );
  return { document, eventRefs, id, prefix, routes };
}

const v1 = contractOf("dispatch", "/api/v1/", readDocument("dispatch-openapi.json"));
const v2 = contractOf("dispatch-v2", "/api/v2/", readDocument("dispatch-openapi-v2.json"));
const contracts: readonly Contract[] = [v1, v2];

function contractFor(path: string): Contract | undefined {
  return contracts.find(({ prefix }) => path.startsWith(prefix));
}

const recordings = recordingsDirectory();

const files = recordingsUnder(recordings);

function routeOf({ routes }: Contract, path: string): string | undefined {
  const wanted = path.split("/");
  let best: string | undefined;
  let bestLiterals = -1;
  for (const { route, segments } of routes) {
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
      best = route;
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

interface TreeChecks {
  readonly demandsByContract: readonly {
    readonly contract: Contract;
    readonly pairs: readonly string[];
  }[];
  readonly fieldsByPair: ReadonlyMap<string, string>;
  readonly storedTextFields: ReadonlySet<string>;
  readonly withTrees: Ajv2020;
}

const TREED_WHERE: Readonly<Record<string, Record<string, unknown>>> = {
  "PriorityAct.value": { properties: { field: { const: "description" } }, required: ["field"] },
};

function demandingTrees(
  node: unknown,
  name: string,
  demanded: Map<string, string>,
  pairs: string[]
): unknown {
  if (node === null || typeof node !== "object") return node;
  if (Array.isArray(node)) return node.map((held) => demandingTrees(held, name, demanded, pairs));
  const copied: Record<string, unknown> = {};
  for (const [key, held] of Object.entries(node)) {
    copied[key] = demandingTrees(held, key, demanded, pairs);
  }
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
    const trees = one ? `${field}_tree` : `${field}_trees`;
    const pair = `${name}.${field}`;
    demanded.set(pair, field);
    pairs.push(pair);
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

function treeChecksFor(active: readonly Contract[]): TreeChecks {
  const fieldsByPair = new Map<string, string>();
  const withTrees = new Ajv2020({ allErrors: false, strict: false, validateFormats: false });
  const demandsByContract = active.map((contract) => {
    const pairs: string[] = [];
    const demanded = demandingTrees(contract.document, "", fieldsByPair, pairs);
    withTrees.addSchema({ $id: `trees-${contract.id}`, ...(demanded as Record<string, unknown>) });
    return { contract, pairs };
  });
  return {
    demandsByContract,
    fieldsByPair,
    storedTextFields: new Set(fieldsByPair.values()),
    withTrees,
  };
}

const treeChecks = treeChecksFor(contracts);
const ajv = new Ajv2020({ allErrors: false, strict: false, validateFormats: false });
for (const contract of contracts) {
  ajv.addSchema({ $id: contract.id, ...contract.document });
}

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

function isEventList({ eventRefs }: Contract, schema: unknown): boolean {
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

function eventTextPaths(
  node: unknown,
  at: string,
  holder: string,
  found: string[],
  storedTextFields: ReadonlySet<string>
): string[] {
  if (node === null || typeof node !== "object") return found;
  if (Array.isArray(node)) {
    for (const [index, held] of node.entries()) {
      eventTextPaths(held, `${at}.${index}`, holder, found, storedTextFields);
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
    eventTextPaths(held, `${at}.${key}`, key, found, storedTextFields);
  }
  return found;
}

function holdsContent(tree: unknown): boolean {
  if (tree === null || typeof tree !== "object" || !("content" in tree)) return false;
  return Array.isArray(tree.content) && tree.content.length > 0;
}

const treesAsked = { name: "dispatch-trees", value: "1" };

function asksForTrees({ request }: HarEntry): boolean {
  const first = request.headers.find(({ name }) => name.toLowerCase() === treesAsked.name);
  return first?.value === treesAsked.value;
}

function mayAskForNoTrees({ request }: HarEntry): boolean {
  const { pathname, searchParams } = new URL(request.url);
  if (request.method !== "GET") return false;
  const read = /^\/api\/v1\/issues\/[^/]+\/(coverage|results)$/.exec(pathname)?.[1];
  if (read === "coverage") return true;
  searchParams.sort();
  return read === "results" && searchParams.toString() === "comparisons=none&results=standing";
}

function treeFields(node: unknown): string[] {
  if (node === null || typeof node !== "object") return [];
  if (Array.isArray(node)) return node.flatMap((held) => treeFields(held));
  return Object.entries(node).flatMap(([key, held]) => [
    ...(/(^|_)trees?$/.test(key) ? [key] : []),
    ...treeFields(held),
  ]);
}

function checkTrees(file: string, checks: TreeChecks = treeChecks): number {
  const { storedTextFields, withTrees } = checks;
  let events = 0;
  const har = JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har;
  for (const entry of har.log.entries) {
    if (entry.response.status !== 200) continue;
    const path = new URL(entry.request.url).pathname;
    const contract = contractFor(path);
    if (contract === undefined) continue;
    const route = routeOf(contract, path);
    if (route === undefined) continue;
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
    const where = `${entry.request.method} ${path} in ${file}`;
    const answered: unknown = JSON.parse(body);
    if (!asksForTrees(entry) && mayAskForNoTrees(entry)) {
      expect(
        treeFields(answered),
        `${where}: a read that asks for no display trees is answered with some`
      ).toEqual([]);
      continue;
    }
    const validate = withTrees.getSchema(
      schemaPointer(`trees-${contract.id}`, route, method, code)
    );
    if (validate === undefined) continue;
    expect(
      validate(answered),
      `${where}: a stored text is answered without a display tree that draws it, so the row ` +
        `that reads it reads the browser's own parse - ${withTrees.errorsText(validate.errors)}`
    ).toBe(true);
    if (!isEventList(contract, schema)) continue;
    for (const event of answered as RecordedEvent[]) {
      events += 1;
      for (const at of eventTextPaths(event.payload, "payload", "payload", [], storedTextFields)) {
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

const MINTED_TOKEN = '"#/components/schemas/CreatedAgentToken"';

function answersMintedToken(answer: unknown): boolean {
  return JSON.stringify(answer ?? {}).includes(MINTED_TOKEN);
}

const SECRET_BODY_FIELDS: readonly string[] = ["auth", "code", "p256dh", "registration_proof"];

const SECRETS_NO_SCHEMA_NAMES: readonly string[] = [
  "POST /api/v2/rum/forward",
  "PUT /api/v2/issues/{key}/runs/{run}/reports",
];

function bodyFields(document: OpenApiDocument, node: unknown, seen = new Set<string>()): string[] {
  if (node === null || typeof node !== "object") return [];
  if (Array.isArray(node)) return node.flatMap((held) => bodyFields(document, held, seen));
  const fields: string[] = [];
  if ("$ref" in node && typeof node.$ref === "string" && !seen.has(node.$ref)) {
    seen.add(node.$ref);
    const named = document.components?.schemas?.[node.$ref.split("/").at(-1) ?? ""];
    fields.push(...bodyFields(document, named, seen));
  }
  if ("properties" in node) fields.push(...Object.keys(node.properties ?? {}));
  return [...fields, ...Object.values(node).flatMap((held) => bodyFields(document, held, seen))];
}

function routesWhere(
  holds: (document: OpenApiDocument, operation: OpenApiOperation | undefined) => boolean
): string[] {
  return contracts
    .flatMap(({ document }) =>
      Object.entries(document.paths).flatMap(([route, operations]) =>
        Object.entries(operations ?? {})
          .filter(([, operation]) => holds(document, operation))
          .map(([method]) => `${method.toUpperCase()} ${route}`)
      )
    )
    .sort();
}

function mintedTokenRoutes(): string[] {
  return routesWhere((_document, operation) => answersMintedToken(operation?.responses));
}

function secretBodyRoutes(): string[] {
  return routesWhere((document, operation) =>
    bodyFields(document, operation?.requestBody).some((field) => SECRET_BODY_FIELDS.includes(field))
  );
}

function secretWrites(): { readonly method: string; readonly path: string }[] {
  return [...mintedTokenRoutes(), ...secretBodyRoutes(), ...SECRETS_NO_SCHEMA_NAMES].map(
    (route) => {
      const [method = "", path = ""] = route.split(" ");
      return { method, path: path.replaceAll(/\{[^}]+\}/g, "one") };
    }
  );
}

function checkContract(har: Har, file: string): void {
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
    const contract = contractFor(url.pathname);
    if (contract === undefined) {
      expect(url.pathname, `${where}: no contract covers this route`).toBe("/auth/whoami");
      continue;
    }
    expect(
      capturable(entry.request.method, entry.request.url),
      `${where}: the request or its answer carries a secret, and a recording is committed to a ` +
        "public repository"
    ).toBe(true);
    const route = routeOf(contract, url.pathname);
    expect(route, `${where}: no route of the generated contract takes this path`).toBeDefined();
    if (route === undefined) continue;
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
    expect(
      answersMintedToken(declared[code]),
      `${where}: the answer carries a minted token in plaintext, and a recording is committed to ` +
        "a public repository"
    ).toBe(false);
    if (declared[code]?.content?.["application/json"]?.schema === undefined) continue;
    // The page dropped this request before it was answered (`status` -1), or the browser never
    // read the body, so the recording holds no answer to check: the layout rows, which read their
    // answers, refuse the second below.
    if (entry.response.status <= 0 || bodyUnread(entry)) continue;
    const body = entry.response.content.text ?? "";
    const mime = entry.response.content.mimeType ?? "";
    expect(
      body.trim(),
      `${where}: the contract declares a JSON answer and the recording holds an empty body`
    ).not.toBe("");
    expect(
      mime,
      `${where}: the contract declares a JSON answer and the recording's is ${mime}`
    ).toContain("json");
    const pointer = schemaPointer(contract.id, route, method, code);
    const validate = ajv.getSchema(pointer);
    expect(validate, `${where}: the contract holds no schema at ${pointer}`).toBeDefined();
    if (validate === undefined) continue;
    expect(
      validate(JSON.parse(body)),
      `${where}: the body fails the schema - ${ajv.errorsText(validate.errors)}`
    ).toBe(true);
  }
}

function answered(method: string, url: string, status: number, body: unknown): HarEntry {
  const text = JSON.stringify(body);
  return {
    request: { headers: [], method, url },
    response: {
      content: { mimeType: "application/json", size: text.length, text },
      headers: [],
      status,
    },
  };
}

function recordedAnswer(path: string): Record<string, unknown> {
  for (const file of files) {
    const har = JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har;
    const entry = har.log.entries.find(({ request }) => request.url === `${recordedOrigin}${path}`);
    if (entry?.response.content.text !== undefined) return JSON.parse(entry.response.content.text);
  }
  throw new Error(`no recording holds ${path}`);
}

function checkTreeAnswer(
  directory: string,
  path: string,
  body: unknown,
  checks: TreeChecks = treeChecks,
  headers: HarEntry["request"]["headers"] = []
): number {
  const file = join(directory, "answer.har");
  const entry = answered("GET", `${recordedOrigin}${path}`, 200, body);
  const har: Har = { log: { entries: [{ ...entry, request: { ...entry.request, headers } }] } };
  writeFileSync(file, JSON.stringify(har));
  return checkTrees(relative(recordings, file), checks);
}

async function capturing(quietMs?: number) {
  let handle: ((route: Route) => Promise<unknown>) | undefined;
  const page = {
    route: async (_url: unknown, handler: (route: Route) => Promise<unknown>) => {
      handle = handler;
    },
  };
  const captured = await captureReads(page as unknown as Pick<Page, "route">, quietMs);
  const send = async (method: string, url: string, answer: unknown, answeredAt?: Promise<void>) => {
    let outcome = "";
    const route = {
      abort: async () => {
        outcome = "abort";
      },
      continue: async () => {
        outcome = "continue";
      },
      fetch: async () => {
        await answeredAt;
        return {
          body: async () => Buffer.from(JSON.stringify(answer)),
          headers: () => ({ "content-type": "application/json" }),
          headersArray: () => [{ name: "content-type", value: "application/json" }],
          status: () => 200,
          statusText: () => "OK",
        };
      },
      fulfill: async () => {
        outcome = "fulfill";
      },
      request: () => ({
        headersArray: async () => [],
        headerValue: async () => "application/json",
        method: () => method,
        postDataBuffer: () => (method === "GET" ? null : Buffer.from("{}")),
        url: () => url,
      }),
    };
    await handle?.(route as unknown as Route);
    return outcome;
  };
  return { captured, send };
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
    const run = { check_suite_id: 6, event: "push", path: ".github/workflows/ci.yml" };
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
    const layout = ["issue-header-layout.stub.e2e.ts", "inbox-approval-layout.stub.e2e.ts"].flatMap(
      (spec) => {
        const family = files.filter((file) => recordingFamily(file) === familyOf(spec));
        expect(family.length, `recordings for ${spec}`).toBeGreaterThan(0);
        return family;
      }
    );
    const unread = layout.flatMap((file) =>
      (JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har).log.entries
        .filter(bodyUnread)
        .map(({ request }) => `${file}: ${request.method} ${new URL(request.url).pathname}`)
    );
    expect(unread, "answers whose body the recording never read").toEqual([]);
  });

  test("each recorded /api/v1 and /api/v2 read is held to its own version's document", () => {
    const board = "/api/v2/projects/INFRA/issues";
    expect(contractFor(board)).toBe(v2);
    expect(routeOf(v2, board)).toBe("/api/v2/projects/{key}/issues");
    expect(contractFor("/api/v1/projects/INFRA/issues")).toBe(v1);
    expect(contractFor("/api/v3/projects/INFRA/issues")).toBeUndefined();
    expect(contractFor("/auth/whoami")).toBeUndefined();
    const pointer = schemaPointer(v2.id, "/api/v2/projects/{key}/issues", "get", "200");
    const page = ajv.getSchema(pointer);
    expect(page, pointer).toBeDefined();
    expect(page?.({ items: [], limit: 50, offset: 0, total: 0 })).toBe(true);
    expect(page?.({ items: [] })).toBe(false);
  });

  const boardRow =
    "stub/hover-preview/hovering-a-board-card-previews-the-issue-and-moving-onto-the-card-keeps-it-open.har";
  const boardRecording = (): { har: Har; read: HarEntry } => {
    const har = JSON.parse(readFileSync(join(recordings, boardRow), "utf8")) as Har;
    const read = har.log.entries.find(
      ({ request, response }) =>
        new URL(request.url).pathname === "/api/v2/projects/CORE/issues" && response.status === 200
    );
    if (read === undefined) throw new Error(`${boardRow} holds no Board column read`);
    return { har, read };
  };

  test("a Board recording as written passes, and each planted fault in it fails", () => {
    expect(() => checkContract(boardRecording().har, boardRow)).not.toThrow();

    const empty = boardRecording();
    empty.read.response.content = { ...empty.read.response.content, size: 0, text: "" };
    expect(() => checkContract(empty.har, boardRow)).toThrow("holds an empty body");

    const undeclared = boardRecording();
    undeclared.read.request = { ...undeclared.read.request, method: "PATCH" };
    expect(() => checkContract(undeclared.har, boardRow)).toThrow("declares no such method");
  });

  test("a recorded /api/v2 write is held to its contract as an /api/v1 one is", () => {
    const cancelled = answered(
      "PUT",
      `${recordedOrigin}/api/v2/going-requests/one/cancellation`,
      200,
      {}
    );
    expect(() => checkContract({ log: { entries: [cancelled] } }, "planted.har")).toThrow(
      "fails the schema"
    );
    const removed = answered(
      "DELETE",
      `${recordedOrigin}/api/v2/me/push-subscriptions/one`,
      204,
      null
    );
    expect(() => checkContract({ log: { entries: [removed] } }, "planted.har")).not.toThrow();
  });

  test("the contract names the writes that carry a secret", () => {
    expect(mintedTokenRoutes()).toEqual([
      "POST /api/v1/me/agent-tokens",
      "POST /api/v2/me/agent-tokens",
    ]);
    expect(secretBodyRoutes()).toEqual([
      "POST /api/v1/credential-requests/machine-lookup",
      "POST /api/v1/credential-requests/{id}/approve",
      "POST /api/v1/credential-requests/{id}/deny",
      "POST /api/v1/me/push-subscriptions",
      "POST /api/v2/machine-login-lookups",
      "POST /api/v2/me/push-subscriptions",
      "POST /api/v2/session-moves",
      "PUT /api/v2/credential-requests/{id}/state",
    ]);
    expect(v2.document.paths["/api/v2/issues/{key}/runs/{run}/reports"]?.put).toBeDefined();
  });

  const live = "http://127.0.0.1:4319";
  const SECRET = "planted-secret-0123456789abcdef";

  function secretEntry(method: string, url: string, status: number): HarEntry {
    const entry = answered(method, url, status, { token: SECRET });
    const postData = { mimeType: "application/json", text: JSON.stringify({ code: SECRET }) };
    return { ...entry, request: { ...entry.request, postData } };
  }

  interface Asked {
    readonly body?: string;
    readonly method: string;
    readonly path: string;
  }

  async function recordingRun(asked: readonly Asked[], answer: unknown = {}) {
    const { captured, send } = await capturing();
    const done: string[] = [];
    for (const { method, path } of asked) {
      done.push(`${await send(method, `${live}${path}`, answer)} ${method} ${path}`);
    }
    return { done, har: captured.har };
  }

  test("no write that carries a secret reaches a recording, and one that holds it fails", async () => {
    for (const { method, path } of secretWrites()) {
      const what = `${method} ${path}`;
      const { done, har } = await recordingRun([{ method, path }], { token: SECRET });
      expect(done, what).toEqual([`continue ${what}`]);
      expect(har.log.entries, what).toEqual([]);
      for (const status of [200, 201, 403]) {
        expect(
          () =>
            normalise({ log: { entries: [secretEntry(method, `${live}${path}`, status)] } }, live),
          `${what} answered ${status}`
        ).toThrow("carries a secret");
        const planted: Har = {
          log: { entries: [secretEntry(method, `${recordedOrigin}${path}`, status)] },
        };
        expect(() => checkContract(planted, "planted.har"), `${what} answered ${status}`).toThrow(
          "carries a secret"
        );
      }
    }
  });

  test("a recording settles once the request a row left out as it ended is answered and kept", async () => {
    const { captured, send } = await capturing(1);
    const answer = Promise.withResolvers<void>();
    const left = send("GET", "http://127.0.0.1:4319/api/v1/issues/CORE-1", {}, answer.promise);
    const settled = captured.settled().then(() => "settled");
    expect(await Promise.race([settled, sleep(200, "waiting")])).toBe("waiting");
    answer.resolve();
    expect(await settled).toBe("settled");
    expect(await left).toBe("fulfill");
    expect(captured.har.log.entries).toHaveLength(1);
  });

  test("a recording run keeps each read and each write of both versions that carries no secret", async () => {
    const asked = [
      ["GET", "/api/v2/projects/CORE/issues?status=todo"],
      ["PATCH", "/api/v2/issues/CORE-1"],
      ["POST", "/api/v2/issues/CORE-1/comments"],
      ["DELETE", "/api/v2/me/push-subscriptions/one"],
      ["GET", "/api/v2/me/agent-tokens"],
      ["GET", "/api/v1/me/agent-tokens"],
      ["PATCH", "/api/v1/me/agent-tokens/one"],
      ["PATCH", "/api/v1/issues/CORE-1"],
    ].map(([method = "", path = ""]) => ({ method, path }));
    const { done, har } = await recordingRun(asked);
    expect(done).toEqual(asked.map(({ method, path }) => `fulfill ${method} ${path}`));
    const kept = ({ log }: Har, origin: string) =>
      log.entries.map(({ request }) => `${request.method} ${request.url.slice(origin.length)}`);
    expect(kept(har, live)).toEqual(asked.map(({ method, path }) => `${method} ${path}`));
    expect(kept(normalise(har, live), recordedOrigin).sort()).toEqual(kept(har, live).sort());
  });

  function routedPage(origin: string, har: Har = { log: { entries: [] } }) {
    type Handler = (route: Route) => Promise<unknown>;
    const handlers: { readonly handler: Handler; readonly matches: (url: string) => boolean }[] =
      [];
    const matching = (url: unknown) => (href: string) =>
      url instanceof RegExp ? url.test(href) : (url as (address: URL) => boolean)(new URL(href));
    const page = {
      route: async (url: unknown, handler: Handler) => {
        handlers.unshift({ handler, matches: matching(url) });
      },
      routeFromHAR: async (_file: string, { url }: { url: RegExp }) => {
        const handler = async (route: Route) => {
          const request = route.request();
          const answer = recordedWrite(
            har,
            request.method(),
            request.url(),
            request.postDataBuffer()
          );
          return answer === undefined
            ? route.fallback()
            : route.fulfill({ body: answer.body, status: answer.status });
        };
        handlers.unshift({ handler, matches: matching(url) });
      },
    };
    const send = async ({ body, method, path }: Asked): Promise<string> => {
      const url = `${origin}${path}`;
      const chain = handlers.filter(({ matches }) => matches(url));
      let outcome = "";
      const run = async (at: number): Promise<unknown> => {
        const route = {
          abort: async () => {
            outcome = "aborted";
          },
          continue: async () => {
            outcome = "reached the static server";
          },
          fallback: () => run(at + 1),
          fulfill: async (answer: { body?: Buffer | string; json?: unknown; status: number }) => {
            outcome = `${answer.status} ${answer.body ?? JSON.stringify(answer.json)}`;
          },
          request: () => ({
            method: () => method,
            postDataBuffer: () => (body === undefined ? null : Buffer.from(body)),
            url: () => url,
          }),
        };
        const next = chain[at];
        return next === undefined ? route.continue() : next.handler(route as unknown as Route);
      };
      await run(0);
      return outcome;
    };
    return { page: page as unknown as Pick<Page, "route" | "routeFromHAR">, send };
  }

  async function replayed(har: Har, asked: readonly Asked[]) {
    const { page, send } = routedPage(recordedOrigin, har);
    const unanswered = await answerFromRecording(page, "recording.har", har);
    const outcomes: string[] = [];
    for (const one of asked) outcomes.push(await send(one));
    return {
      outcomes,
      unanswered: unanswered.map(({ method, url }) => `${method} ${new URL(url).pathname}`),
    };
  }

  test("the replay answers a recorded write of either version, and counts each other one as unanswered", async () => {
    for (const version of ["v1", "v2"]) {
      for (const method of ["DELETE", "PATCH", "POST", "PUT"]) {
        const path = `/api/${version}/issues/CORE-1`;
        const what = `${method} ${path}`;
        const entry = answered(method, `${recordedOrigin}${path}`, 200, { key: "CORE-1" });
        entry.request.postData = { mimeType: "application/json", text: '{"title":"One"}' };
        const har: Har = { log: { entries: [entry] } };
        const { outcomes, unanswered } = await replayed(har, [
          { body: '{"title":"One"}', method, path },
          { body: '{"title":"Two"}', method, path },
          { body: '{"title":"One"}', method, path: `${path}-other` },
        ]);
        expect(outcomes, what).toEqual(['200 {"key":"CORE-1"}', "aborted", "aborted"]);
        expect(unanswered, what).toEqual([what, `${what}-other`]);
      }
    }
  });

  test("the replay counts a write that carries a secret as unanswered", async () => {
    for (const { method, path } of secretWrites()) {
      const { outcomes, unanswered } = await replayed({ log: { entries: [] } }, [
        { body: "{}", method, path },
      ]);
      expect(outcomes, path).toEqual(["aborted"]);
      expect(unanswered, path).toEqual([`${method} ${path}`]);
    }
  });

  test("a typed fixture answers a write of either version, and counts one without an endpoint as unanswered", async () => {
    for (const version of ["v1", "v2"]) {
      const path = `/api/${version}/issues/CORE-1`;
      const endpoint = { answer: () => answers({ key: "CORE-1" }), method: "PATCH", path };
      const { page, send } = routedPage(live);
      const unanswered = await serveEndpoints(page, [endpoint], world(), live);
      expect(await send({ body: "{}", method: "PATCH", path })).toBe('200 {"key":"CORE-1"}');
      expect(unanswered).toEqual([]);
      expect(await send({ body: "{}", method: "DELETE", path })).toBe("aborted");
      expect(unanswered).toHaveLength(1);
      expect(unanswered[0]).toStartWith("DELETE ");
      expect(unanswered[0]).toContain(path);
    }
  });

  test("a read sent alone takes its answer from the batches that hold it, when they agree", () => {
    const [ask, other] = ["/api/v1/asks/a", "/api/v1/asks/b"];
    const batch = (...members: { body?: unknown; read: string; status: number }[]): HarEntry => {
      const query = new URLSearchParams(members.map(({ read }) => ["read", read]));
      const entry = answered("GET", `${recordedOrigin}${READS_ROUTE}?${query}`, 200, {
        items: members,
        limit: 50,
        offset: 0,
        total: members.length,
      });
      entry.response.headers = [
        { name: "Content-Type", value: "application/json" },
        { name: "Link", value: '<?offset=0>; rel="first"' },
      ];
      return entry;
    };
    const paged = (entry: HarEntry, page: string): HarEntry => ({
      ...entry,
      request: { ...entry.request, url: `${entry.request.url}&${page}` },
    });
    const failed = (entry: HarEntry): HarEntry => ({
      ...entry,
      response: { ...entry.response, status: 500 },
    });
    const answering = (entry: HarEntry, items: unknown[]): HarEntry => ({
      ...entry,
      response: { ...entry.response, content: { text: JSON.stringify({ items }) } },
    });
    const alone = (path: string, entries: HarEntry[], method = "GET", origin = recordedOrigin) =>
      readAloneFromItsBatch({ log: { entries } }, method, `${origin}${path}`);
    const open = { body: { id: "a", state: "open" }, read: ask, status: 200 };
    const gone = { body: { code: "NOT_FOUND" }, read: other, status: 404 };
    const lost = { ...gone, read: ask };

    expect(alone(ask, [batch(open, gone), batch(open)])).toEqual({
      body: JSON.stringify(open.body),
      headers: [{ name: "Content-Type", value: "application/json" }],
      status: 200,
    });
    expect(alone(ask, [batch({ ...open, body: null })])?.body).toBe("null");
    const unread = [paged(batch(gone), "limit=1"), batch(gone, gone), failed(batch(gone))];
    expect(alone(ask, [batch(open), ...unread])?.body).toBe(JSON.stringify(open.body));
    const settled = { ...open, body: { id: "a", state: "answered" } };
    const [both, last] = [`${ask}\n${other}`, "/api/v1/asks/c"];
    const crossed = answering(batch(open, { ...gone, read: both }, { ...gone, read: last }), [
      open,
      lost,
      { ...gone, read: `${other}\n${last}` },
    ]);
    const refused: [string, ReplayedAnswer | undefined][] = [
      ["members that match the names asked only when joined", alone(ask, [crossed])],
      ["two batches that answer it differently", alone(ask, [batch(open), batch(settled)])],
      ["a member the server refused", alone(other, [batch(open, gone)])],
      ["a member the server answered, then refused", alone(ask, [batch(open), batch(lost)])],
      ["a refusal beside a read named twice", alone(ask, [batch(open), batch(lost, gone, gone)])],
      ["a refusal in a page by limit", alone(ask, [batch(open), paged(batch(lost), "limit=1")])],
      ["a page that agrees", alone(ask, [batch(open), paged(batch(open), "offset=0")])],
      ["a batch that failed whole", alone(ask, [batch(open), failed(batch(open, gone))])],
      ["a member with no body", alone(ask, [batch({ read: ask, status: 200 })])],
      ["a read no batch holds", alone("/api/v1/asks/c", [batch(open)])],
      ["the same path with a query", alone(`${ask}?at=1`, [batch(open)])],
      ["the same path with a bare question mark", alone(`${ask}?`, [batch(open)])],
      ["a bare question mark before a fragment", alone(`${ask}?#top`, [batch(open)])],
      ["a write", alone(ask, [batch(open)], "PATCH")],
      ["a read of another origin", alone(ask, [batch(open)], "GET", "http://other.stub")],
    ];
    for (const [what, answer] of refused) expect(answer, what).toBeUndefined();
  });

  test("a recorded write answers only the body it was recorded with, each body its own answer", () => {
    const url = `${recordedOrigin}/api/v1/me/issues/CORE-1/state`;
    const sent = (seq: number) => Buffer.from(JSON.stringify({ last_read_seq: seq }));
    const recorded = (seq: number, status: number): HarEntry => {
      const entry = answered("PUT", url, status, { answered: seq });
      const postData = { mimeType: "application/json", text: sent(seq).toString("utf8") };
      return { ...entry, request: { ...entry.request, postData } };
    };
    const har: Har = { log: { entries: [recorded(24, 200), recorded(25, 409)] } };
    expect(recordedWrite(har, "PUT", url, sent(24))?.status).toBe(200);
    expect(recordedWrite(har, "PUT", url, sent(25))?.status).toBe(409);
    expect(recordedWrite(har, "PUT", url, sent(25))?.body.toString("utf8")).toBe(
      JSON.stringify({ answered: 25 })
    );
    expect(recordedWrite(har, "PUT", url, sent(26))).toBeUndefined();
    expect(recordedWrite(har, "PUT", url, null)).toBeUndefined();
    expect(recordedWrite(har, "PATCH", url, sent(24))).toBeUndefined();
    expect(recordedWrite(har, "PUT", `${url}?again=1`, sent(24))).toBeUndefined();
  });

  test("a write recorded with no body answers only a write with none, and a base64 body matches by its bytes", () => {
    const url = `${recordedOrigin}/api/v1/me/threads/thread-1/read`;
    const bytes = Buffer.from([0, 255, 16]);
    const postData = {
      encoding: "base64",
      mimeType: "application/octet-stream",
      text: bytes.toString("base64"),
    };
    const binary = answered("PUT", url, 200, {});
    const har: Har = {
      log: {
        entries: [
          answered("DELETE", url, 204, {}),
          { ...binary, request: { ...binary.request, postData } },
        ],
      },
    };
    expect(recordedWrite(har, "DELETE", url, null)?.status).toBe(204);
    expect(recordedWrite(har, "DELETE", url, Buffer.alloc(0))?.status).toBe(204);
    expect(recordedWrite(har, "DELETE", url, Buffer.from("{}"))).toBeUndefined();
    expect(recordedWrite(har, "PUT", url, bytes)?.status).toBe(200);
    expect(recordedWrite(har, "PUT", url, Buffer.from(postData.text))).toBeUndefined();
  });

  test("retargeting a recorded write preserves its literal request bytes", () => {
    const live = "http://replay.example";
    const path = "/api/v1/me/threads/thread-1/read";
    const recordedUrl = `${recordedOrigin}${path}`;
    const unrelatedUrl = `${recordedOrigin}.example${path}`;
    const literal = JSON.stringify({ text: recordedOrigin });
    const changed = JSON.stringify({ text: live });
    const write = answered("PUT", recordedUrl, 202, { accepted: true });
    const har: Har = {
      log: {
        entries: [
          {
            ...write,
            request: {
              ...write.request,
              postData: { mimeType: "application/json", text: literal },
            },
          },
          answered("DELETE", recordedUrl, 204, {}),
          answered("DELETE", unrelatedUrl, 200, {}),
        ],
      },
    };
    const replayed = retargeted(JSON.stringify(har), live);
    const url = `${live}${path}`;

    expect(recordedWrite(replayed, "PUT", url, Buffer.from(changed))).toBeUndefined();
    const answer = recordedWrite(replayed, "PUT", url, Buffer.from(literal));
    expect(answer?.status).toBe(202);
    expect(answer?.body.toString("utf8")).toBe('{"accepted":true}');
    expect(recordedWrite(replayed, "DELETE", url, null)?.status).toBe(204);
    expect(recordedWrite(replayed, "DELETE", url, Buffer.from("{}"))).toBeUndefined();
    expect(recordedWrite(replayed, "DELETE", unrelatedUrl, null)?.status).toBe(200);
  });

  for (const file of files) {
    test(file, () => {
      checkContract(JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har, file);
    });
  }
});

describe("recorded v2 texts keep the display-tree boundary", () => {
  const directories = temporaryDirectories("v2-tree-recordings");
  const drawing = {
    content: [{ content: [{ text: "Stored v2 message", type: "text" }], type: "paragraph" }],
    type: "doc",
  };
  const message = {
    author: { id: "reader", kind: "person" },
    body: "Stored v2 message",
    body_tree: drawing,
    broadcast_id: null,
    created_at: "2026-12-24T00:00:00Z",
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    edited_at: null,
    id: "message-1",
    in_reply_to: null,
    issue_key: "CORE-1",
    replies: [],
    reply_block: null,
    target: null,
  };
  const event = {
    actor: message.author,
    artifact_id: null,
    created_at: message.created_at,
    id: 1,
    issue_key: "CORE-1",
    notify: false,
    project: "CORE",
    seq: 1,
    type: "message.created",
  };

  test("a v2 message read rejects a missing or empty body tree", () => {
    const path = "/api/v2/messages/message-1";
    expect(checkTreeAnswer(directories(), path, message)).toBe(0);
    for (const body_tree of [undefined, { content: [], type: "doc" }]) {
      expect(() => checkTreeAnswer(directories(), path, { ...message, body_tree })).toThrow(
        "a stored text is answered without a display tree"
      );
    }
  });

  test("only an issue's coverage and its standing results without comparisons may be read without display trees", () => {
    const standing = "/api/v1/issues/CORE-1/results?results=standing&comparisons=none";
    const plain = recordedAnswer(standing);
    for (const path of ["/api/v1/issues/CORE-1/coverage", standing]) {
      expect(checkTreeAnswer(directories(), path, plain)).toBe(0);
      const withTree = { ...plain, text_tree: { content: [], type: "doc" } };
      expect(() => checkTreeAnswer(directories(), path, withTree)).toThrow(
        "a read that asks for no display trees is answered with some"
      );
    }
    const firstSaysNo = [
      { name: "Dispatch-Trees", value: "0" },
      { name: "dispatch-trees", value: "1" },
    ];
    expect(checkTreeAnswer(directories(), standing, plain, treeChecks, firstSaysNo)).toBe(0);
    expect(() =>
      checkTreeAnswer(directories(), standing, plain, treeChecks, [...firstSaysNo].reverse())
    ).toThrow("a stored text is answered without a display tree");
    for (const [query, headers] of [
      ["results=standing&comparisons=none", [treesAsked]],
      ["results=standing", []],
      ["comparisons=none", []],
      ["results=standing&comparisons=none&at=0123456789abcdef0123456789abcdef01234567", []],
    ] as const) {
      const path = `/api/v1/issues/CORE-1/results?${query}`;
      expect(() => checkTreeAnswer(directories(), path, plain, treeChecks, [...headers])).toThrow(
        "a stored text is answered without a display tree"
      );
    }
  });

  test("a field declared only by an active v2 schema reaches recorded event validation", () => {
    const document: OpenApiDocument = {
      ...v2.document,
      components: {
        schemas: {
          ...v2.document.components?.schemas,
          RecordingText: {
            additionalProperties: false,
            properties: {
              recording_text: { type: "string" },
              recording_text_tree: {
                properties: { type: { type: "string" } },
                required: ["type"],
                type: "object",
              },
              unpaired_tree: { type: "object" },
            },
            required: ["recording_text"],
            type: "object",
          },
        },
      },
    };
    const checks = treeChecksFor([v1, contractOf(v2.id, v2.prefix, document)]);
    const path = "/api/v1/issues/CORE-1/events";
    const payload = { recording_text: "Stored v2 message", unpaired: "Not declared as text" };
    expect(
      checkTreeAnswer(
        directories(),
        path,
        [{ ...event, payload, trees: { "payload.recording_text": drawing } }],
        checks
      )
    ).toBe(1);
    for (const trees of [undefined, { "payload.recording_text": { content: [], type: "doc" } }]) {
      expect(() =>
        checkTreeAnswer(directories(), path, [{ ...event, payload, trees }], checks)
      ).toThrow("(message.created) answers payload.recording_text without a display tree");
    }
  });
});

describe("every committed recording answers the display tree of every stored text", () => {
  for (const { contract, pairs } of treeChecks.demandsByContract) {
    test(`${contract.prefix} declares which stored texts carry a tree`, () => {
      expect([...pairs].sort()).toEqual(TREE_PAIRS[contract.id]);
    });
  }

  test("every condition on a demand names a pair the contract declares", () => {
    expect(
      [...Object.keys(TREED_WHERE), ...Object.keys(TREE_PAIR_KINDS)].filter(
        (pair) => !treeChecks.fieldsByPair.has(pair)
      )
    ).toEqual([]);
  });

  test("the contract declares which schema an event is", () => {
    expect([...v1.eventRefs].sort()).toEqual([
      "#/components/schemas/Event",
      "#/components/schemas/ScopedEvent",
    ]);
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
        yield events;
      }
    }
  }

  beforeAll(() => {
    for (const events of issueEventResponses()) {
      const found = events.find((event) => event.type === "issue.pull_request_attribution_changed");
      const tree = events.flatMap((event) => Object.values(event.trees ?? {})).find(holdsContent);
      if (found === undefined || tree === undefined) continue;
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
    return checkTreeAnswer(directories(), "/api/v1/issues/CORE-1/events", events);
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
    for (const events of issueEventResponses()) {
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

describe("the helpers for every route of the API take both versions", () => {
  const VERSIONS = ["v1", "v2"] as const;
  const origin = "http://127.0.0.1:4319";

  interface Routed {
    readonly answer?: unknown;
    readonly method?: string;
    readonly path: string;
  }

  function routedPage() {
    let taken: { handler: (route: Route) => Promise<void>; matches: (url: URL) => boolean };
    const page = {
      route: async (matches: (url: URL) => boolean, handler: (route: Route) => Promise<void>) => {
        taken = { handler, matches };
      },
    };
    const send = async ({ answer = {}, method = "GET", path }: Routed) => {
      const url = new URL(path, origin);
      if (!taken.matches(url)) return "not routed";
      const outcomes: unknown[] = [];
      await taken.handler({
        fallback: async () => {
          outcomes.push("fell back");
        },
        fetch: async () => ({
          headers: () => ({ "content-type": "application/json" }),
          json: async () => answer,
          ok: () => true,
        }),
        fulfill: async ({ json }: { json?: unknown }) => {
          outcomes.push(json ?? "answered");
        },
        request: () => ({ method: () => method, url: () => url.href }),
      } as unknown as Route);
      return outcomes[0] ?? "held";
    };
    return { page: page as unknown as Page, send };
  }

  test("a path of either version is one of the API's, and no other path is", () => {
    for (const version of VERSIONS) {
      expect(apiPath(`/api/${version}/me/inbox`)).toBe("me/inbox");
      expect(isApiPath(`/api/${version}/issues/CORE-1`)).toBe(true);
    }
    for (const path of [
      "/api/v3/issues",
      "/api/v1",
      "/api/github/rest/user",
      "/auth/whoami",
      "/",
    ]) {
      expect(isApiPath(path), path).toBe(false);
    }
  });

  test("holdReads holds a read and passes a write", async () => {
    for (const version of VERSIONS) {
      const { page, send } = routedPage();
      const reads = await holdReads(page);
      reads.hold();
      expect(await send({ path: `/api/${version}/issues/CORE-1` }), version).toBe("held");
      expect(reads.held(), version).toBe(1);
      expect(await send({ method: "PATCH", path: `/api/${version}/issues/CORE-1` })).toBe(
        "fell back"
      );
    }
  });

  test("stripQuestionDocuments strips an answer and leaves the question map alone", async () => {
    for (const version of VERSIONS) {
      const { page, send } = routedPage();
      const removed = await stripQuestionDocuments(page, SOURCE_KINDS);
      const answer = { id: "one", question_document: "spec" };
      expect(await send({ answer, path: `/api/${version}/asks/one` }), version).toEqual({
        id: "one",
      });
      expect(removed.fields, version).toBe(1);
      expect(await send({ answer, path: `/api/${version}/references/questions` })).toBe(
        "fell back"
      );
    }
  });

  test("watchAnswers with isApiPath keeps the answer of a read", async () => {
    const listeners: ((request: unknown) => void)[] = [];
    const page = { on: (_event: string, listener: () => void) => listeners.push(listener) };
    const answers = watchAnswers(page as unknown as Page, isApiPath);
    const paths = [...VERSIONS.map((version) => `/api/${version}/references`), "/auth/whoami"];
    for (const path of paths) {
      for (const listener of listeners) {
        listener({
          method: () => "GET",
          response: async () => ({ json: async () => ({}) }),
          timing: () => ({ responseEnd: 1, startTime: 0 }),
          url: () => `${origin}${path}`,
        });
      }
    }
    await answers.settled();
    expect(answers.answers.map(({ path }) => path)).toEqual([
      "/api/v1/references",
      "/api/v2/references",
    ]);
  });

  test("the Inbox number waits for each read that feeds it", async () => {
    const frame = {};
    const asked = [
      ...VERSIONS.flatMap((version) => [
        `/api/${version}/me/threads`,
        `/api/${version}/credential-requests`,
      ]),
      "/auth/whoami",
    ].map((path) => `${origin}${path}`);
    const page = {
      mainFrame: () => frame,
      requests: async () =>
        [...asked, `${origin}/api/v2/issues/CORE-1`].map((url) => ({
          existingResponse: () => null,
          failure: () => null,
          isNavigationRequest: () => false,
          response: () => new Promise(() => undefined),
          url: () => url,
        })),
    };
    expect(await listedRequests(page as unknown as Page).inFlight()).toEqual(asked);
  });
});
