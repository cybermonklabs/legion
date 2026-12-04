/**
 * The one reader of wire data for Dispatch's tests: what an answer of a route must be, read from
 * the documents the server's route table renders - `packages/contracts/schemas/dispatch-openapi-v2.json`
 * for `/api/v2` and `dispatch-openapi.json` for `/api/v1`, each loaded once - and, for the GitHub
 * proxy (`/api/github/rest/...`), which forwards GitHub's own answer and is no route of either,
 * from the proxy's contract, `packages/envoy/internal/dispatch/githubapi/testdata/proxy-contract.json`,
 * which a Go test of that package holds to the proxy's own declarations.
 *
 * The unit suite's fake server (`fake-server.ts`) checks every answer it sends here, and
 * `e2e/__tests__/stub-recordings.test.ts` reads every committed recording through the same route
 * matcher, schema pointer and proxy check, so the repository reads wire data one way. It reads no
 * DOM: the harness lane imports it without the web preloads.
 *
 * A schema is reached by a JSON pointer into the document itself, never copied out of it: a
 * response schema is almost always a `$ref` into `components`, and a copy would carry the
 * reference without the components it points at. Each pointer is compiled once.
 */

import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { Ajv2020, type ErrorObject, type ValidateFunction } from "ajv/dist/2020";

/** One declared response of an operation: its bodies by media type and its headers. */
export interface OpenApiResponse {
  content?: Record<string, { schema?: unknown } | undefined>;
  headers?: Record<string, { schema?: unknown } | undefined>;
}

/** One operation of a document, as far as an answer's check reads it. `x-refusal-codes` maps each
 *  refusal code the operation can answer to its status, or to `"*"` for a code it answers at any
 *  status (a replay of an answer Dispatch did not keep). The `/api/v1` document writes none. */
export interface OpenApiOperation {
  responses?: Record<string, OpenApiResponse | undefined>;
  "x-refusal-codes"?: Record<string, number | "*">;
}

export interface OpenApiDocument {
  components?: {
    schemas?: Record<string, unknown>;
    "x-refusal-codes"?: Record<string, number | "*">;
  };
  paths: Record<string, Record<string, OpenApiOperation | undefined> | undefined>;
}

function readJson(path: string): unknown {
  return JSON.parse(readFileSync(fileURLToPath(new URL(path, import.meta.url)), "utf8"));
}

export const apiV2Document = readJson(
  "../../../../contracts/schemas/dispatch-openapi-v2.json"
) as OpenApiDocument;
export const apiV1Document = readJson(
  "../../../../contracts/schemas/dispatch-openapi.json"
) as OpenApiDocument;

/** The registration each document's pointers start from (`schemaPointer`'s `root`). */
export const API_V2_ROOT = "dispatch";
export const API_V1_ROOT = "dispatch-v1";

/** The validator of every pointer into the two documents, under the options every reader of
 *  wire data takes: no format is read, and a keyword ajv does not know is passed over. */
export const contractAjv = new Ajv2020({ allErrors: false, strict: false, validateFormats: false });
contractAjv.addSchema({ $id: API_V2_ROOT, ...apiV2Document });
contractAjv.addSchema({ $id: API_V1_ROOT, ...apiV1Document });

/** The document a route or a path belongs to: `/api/v1` to the v1 document, every other to the
 *  v2 document, whose `components` the routes no document holds are read against too. */
export function documentOf(route: string): {
  document: OpenApiDocument;
  name: "/api/v1" | "/api/v2";
  root: string;
} {
  return route === "/api/v1" || route.startsWith("/api/v1/")
    ? { document: apiV1Document, name: "/api/v1", root: API_V1_ROOT }
    : { document: apiV2Document, name: "/api/v2", root: API_V2_ROOT };
}

/** Each document's routes with their segments, split once. `routeOf` runs for every entry of
 *  every recording - thousands over a hundred and fifty routes - and splitting the table inside
 *  it cost 424 ms of the recordings' check against 67 ms with the split hoisted. */
function routeTable(document: OpenApiDocument): { route: string; segments: string[] }[] {
  return Object.keys(document.paths).map((route) => ({ route, segments: route.split("/") }));
}
const routeTables = new Map([
  [apiV2Document, routeTable(apiV2Document)],
  [apiV1Document, routeTable(apiV1Document)],
]);

/** The templated route of its document that `path` is an instance of, or undefined where none
 *  is. A route's `{name}` segment takes one path segment, which is what the Go route table
 *  writes and what the generator copies. The route with the most literal segments wins, so a
 *  path that two routes match is read as the more specific one's. */
export function routeOf(path: string): string | undefined {
  const wanted = path.split("/");
  let best: string | undefined;
  let bestLiterals = -1;
  for (const { route, segments } of routeTables.get(documentOf(path).document) ?? []) {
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

/** Whether a document declares `method` (`get`, `post`, …) on `route`. */
export function documentHolds(method: string, route: string): boolean {
  return documentOf(route).document.paths[route]?.[method.toLowerCase()] !== undefined;
}

/** The status an operation answers a success with: its `201` where it declares one (a create
 *  that may also answer `200`, as `POST /api/v2/issues` answers the advice alone), else its
 *  first `2xx`; undefined for a route no document holds. */
export function successStatus(method: string, route: string): number | undefined {
  const declared = Object.keys(
    documentOf(route).document.paths[route]?.[method.toLowerCase()]?.responses ?? {}
  );
  if (declared.includes("201")) return 201;
  const success = declared.filter((code) => /^2\d\d$/.test(code)).sort();
  return success.length === 0 ? undefined : Number(success[0]);
}

/** One step of a JSON pointer, escaped as RFC 6901 writes it. */
function step(name: string): string {
  return name.replaceAll("~", "~0").replaceAll("/", "~1");
}

/** The pointer at one operation's JSON response schema inside the document registered as `root`.
 *  The recordings' check reads the same schema under two registrations, so the pointer is written
 *  once: a second spelling of it would fail as "the contract holds no schema" rather than as a
 *  typo. */
export function schemaPointer(root: string, route: string, method: string, code: string): string {
  return (
    `${root}#/paths/${step(route)}/${method}/responses/${step(code)}` +
    `/content/${step("application/json")}/schema`
  );
}

/** The node a local pointer (`/paths/…`, a `$ref`'s fragment) names in `document`. */
function nodeAt(document: unknown, fragment: string): unknown {
  let node = document;
  for (const raw of fragment.split("/").slice(1)) {
    const name = raw.replaceAll("~1", "/").replaceAll("~0", "~");
    node = node !== null && typeof node === "object" ? Reflect.get(node, name) : undefined;
  }
  return node;
}

/** The `$ref` a schema node is, where it is one. */
function refOf(node: unknown): string | undefined {
  return node !== null &&
    typeof node === "object" &&
    "$ref" in node &&
    typeof node.$ref === "string"
    ? node.$ref
    : undefined;
}

/** The pointer at a member of the schema `pointer` names, `member` being the schema keywords that
 *  lead to it: `properties/legion` for the `legion` member of an object, `items` for each element
 *  of an array. Each `$ref` on the way is followed into `components`, since a pointer cannot step
 *  through one. */
export function memberPointer(pointer: string, member: string): string {
  const [root, fragment = ""] = pointer.split("#");
  const { document } = root === API_V1_ROOT ? documentOf("/api/v1") : documentOf("/api/v2");
  let at = fragment;
  for (const name of member.split("/")) {
    for (;;) {
      const ref = refOf(nodeAt(document, at));
      if (ref === undefined || !ref.startsWith("#/")) break;
      at = ref.slice(1);
    }
    at = `${at}/${step(name)}`;
  }
  return `${root}#${at}`;
}

/** One way an answer is not what its route's contract says: the route and status it was sent
 *  at, the member it is about (ajv's `instancePath`, `/` for the whole body, or `header <Name>`
 *  for a response header) and what is wrong with it. */
export interface AnswerProblem {
  field: string;
  message: string;
  method: string;
  route: string;
  status: number;
}

/** A problem as one line, which the fake server records and the preload fails a test with. */
export function problemLine({ field, message, method, route, status }: AnswerProblem): string {
  return `${method.toUpperCase()} ${route} ${status} ${field}: ${message}`;
}

/** An answer as a route sends it: its response headers (any case) and its JSON body, or the
 *  `member` of the route's schema the body stands for (`memberPointer`). */
export interface WireAnswer {
  body: unknown;
  headers?: Readonly<Record<string, string>>;
  member?: string;
  method: string;
  route: string;
  status: number;
}

/** The value of the header `name` among `headers`, whatever the case either is written in. */
function headerOf(
  headers: Readonly<Record<string, string>> | undefined,
  name: string
): string | undefined {
  const wanted = name.toLowerCase();
  for (const [given, value] of Object.entries(headers ?? {})) {
    if (given.toLowerCase() === wanted) return value;
  }
  return undefined;
}

/** The refusal code a body carries: its `code` member, where it is a string. */
function codeOf(body: unknown): string | undefined {
  if (body === null || typeof body !== "object" || !("code" in body)) return undefined;
  return typeof body.code === "string" ? body.code : undefined;
}

function messageOf(error: ErrorObject): string {
  const message = error.message ?? error.keyword;
  if (error.params.additionalProperty !== undefined) {
    return `${message} (${error.params.additionalProperty})`;
  }
  if (error.params.allowedValues !== undefined) {
    return `${message} (${JSON.stringify(error.params.allowedValues)})`;
  }
  return message;
}

/** Each pointer's validator, compiled the first time it is asked for. */
const validators = new Map<string, ValidateFunction | undefined>();

function validatorAt(pointer: string): ValidateFunction | undefined {
  if (!validators.has(pointer)) validators.set(pointer, contractAjv.getSchema(pointer));
  return validators.get(pointer);
}

type Problem = (field: string, message: string) => AnswerProblem;

function problemsAgainst(pointer: string, value: unknown, problem: Problem): AnswerProblem[] {
  const validate = validatorAt(pointer);
  if (validate === undefined) return [problem("/", `the contract holds no schema at ${pointer}`)];
  if (validate(value)) return [];
  return (validate.errors ?? []).map((error) =>
    problem(error.instancePath === "" ? "/" : error.instancePath, messageOf(error))
  );
}

function problemOf({ method, route, status }: Omit<WireAnswer, "body">): Problem {
  return (field, message) => ({ field, message, method, route, status });
}

/**
 * The schema an answer's body is read through, chosen this way. A `/api/v1` route is read against
 * the v1 document, every other route against the v2 document. An answer that carries
 * `Idempotency-Replayed: ?1` and whose body's `code` the operation's `x-refusal-codes` maps to
 * `"*"` is a replayed refusal at the original status (`ANSWER_NOT_KEPT`, which `POST
 * /api/v2/issues` sends at 201 under that header), read as `components.schemas.ErrorBody`. Every
 * other answer is read through the schema of its exact status, else of the operation's `default`.
 * `pointer` is undefined where the operation declares no JSON body at that status, and `problems`
 * says why where no schema applies.
 */
export function answerSchemaPointer(answer: WireAnswer): {
  pointer: string | undefined;
  problems: AnswerProblem[];
  replayedRefusal: boolean;
} {
  const { method, route, status } = answer;
  const problem = problemOf(answer);
  const { document, name, root } = documentOf(route);
  const operation = document.paths[route]?.[method.toLowerCase()];
  if (operation === undefined) {
    return {
      pointer: undefined,
      problems: [problem("/", `the ${name} document holds no ${method.toUpperCase()} ${route}`)],
      replayedRefusal: false,
    };
  }
  const code = codeOf(answer.body);
  if (
    headerOf(answer.headers, "Idempotency-Replayed") === "?1" &&
    code !== undefined &&
    operation["x-refusal-codes"]?.[code] === "*"
  ) {
    return {
      pointer: `${root}#/components/schemas/ErrorBody`,
      problems: [],
      replayedRefusal: true,
    };
  }
  const declared = operation.responses ?? {};
  const at = declared[String(status)] === undefined ? "default" : String(status);
  const response = declared[at];
  if (response === undefined) {
    return {
      pointer: undefined,
      problems: [problem("/", `the operation declares no ${status} and no default`)],
      replayedRefusal: false,
    };
  }
  if (response.content?.["application/json"]?.schema === undefined) {
    return { pointer: undefined, problems: [], replayedRefusal: false };
  }
  const pointer = schemaPointer(root, route, method.toLowerCase(), at);
  return {
    pointer: answer.member === undefined ? pointer : memberPointer(pointer, answer.member),
    problems: [],
    replayedRefusal: false,
  };
}

/**
 * Each way an answer's body is not what its route's contract says, read through the schema
 * `answerSchemaPointer` chooses. A refusal there - a body carrying a `code` at a status of 400 or
 * more - must carry a code the operation's `x-refusal-codes` maps to that status or to `"*"`; and
 * a replay at a success status whose body is a refusal of a code not mapped to `"*"` is refused
 * naming that code. The `/api/v1` document writes no codes, so its refusals are read against the
 * operation's `default` alone.
 */
export function checkAnswerBody(answer: WireAnswer): AnswerProblem[] {
  const choice = answerSchemaPointer(answer);
  if (choice.pointer === undefined) {
    if (choice.problems.length > 0 || answer.body === undefined) return choice.problems;
    return [problemOf(answer)("/", `the operation declares no JSON body at ${answer.status}`)];
  }
  const problem = problemOf(answer);
  const found = problemsAgainst(choice.pointer, answer.body, problem);
  if (choice.replayedRefusal) return found;
  const refusals = documentOf(answer.route).document.paths[answer.route]?.[
    answer.method.toLowerCase()
  ]?.["x-refusal-codes"];
  const code = codeOf(answer.body);
  if (code === undefined || refusals === undefined) return found;
  const mapped = refusals[code];
  if (
    found.length > 0 &&
    answer.status < 300 &&
    headerOf(answer.headers, "Idempotency-Replayed") === "?1"
  ) {
    return [
      problem(
        "/code",
        mapped === undefined
          ? `the operation's x-refusal-codes lists no ${code}`
          : `the operation's x-refusal-codes maps ${code} to ${mapped}, not "*"`
      ),
    ];
  }
  if (answer.status >= 400 && mapped !== answer.status && mapped !== "*") {
    found.push(
      problem(
        "/code",
        mapped === undefined
          ? `the operation's x-refusal-codes lists no ${code}`
          : `the operation's x-refusal-codes maps ${code} to ${mapped}, not ${answer.status}`
      )
    );
  }
  return found;
}

/** The validator of a header's value, with formats read: a header is always a string, so its
 *  format (`date-time` for `Dispatch-As-Of`) is what tells a value of the declared type from
 *  another, which the body's validators pass over. */
const headerAjv = new Ajv2020({ allErrors: false, strict: false, validateFormats: true });
headerAjv.addFormat(
  "date-time",
  /^\d{4}-\d{2}-\d{2}[Tt ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[Zz]|[+-]\d{2}:\d{2})$/
);
const headerValidators = new Map<string, ValidateFunction>();

/** Each response header the operation declares at the answer's status that the answer carries
 *  and whose value its schema refuses, named `header <Name>`. A header the operation does not
 *  declare (`Retry-After`, `Dispatch-As-Of-Absent`, `Idempotency-Replayed`) passes as given. */
export function checkAnswerHeaders(answer: Omit<WireAnswer, "body">): AnswerProblem[] {
  const { document, root } = documentOf(answer.route);
  const method = answer.method.toLowerCase();
  const declared = document.paths[answer.route]?.[method]?.responses ?? {};
  const at = declared[String(answer.status)] === undefined ? "default" : String(answer.status);
  const problems: AnswerProblem[] = [];
  for (const [name, header] of Object.entries(declared[at]?.headers ?? {})) {
    const value = headerOf(answer.headers, name);
    if (value === undefined || header?.schema === undefined) continue;
    const key = `${root}#/paths/${step(answer.route)}/${method}/responses/${at}/headers/${step(name)}`;
    let validate = headerValidators.get(key);
    if (validate === undefined) {
      const ref = refOf(header.schema);
      // A header's schema is a schema object of the document, a type the document's own does not
      // spell; a `$ref` is followed, since this validator holds no document to resolve it in.
      const schema = (
        ref?.startsWith("#/") ? nodeAt(document, ref.slice(1)) : header.schema
      ) as object;
      validate = headerAjv.compile(schema);
      headerValidators.set(key, validate);
    }
    if (validate(value)) continue;
    for (const error of validate.errors ?? []) {
      problems.push(problemOf(answer)(`header ${name}`, messageOf(error)));
    }
  }
  return problems;
}

/** Each way an answer - its body and its headers - is not what its route's contract says. */
export function checkAnswer(answer: WireAnswer): AnswerProblem[] {
  return [...checkAnswerBody(answer), ...checkAnswerHeaders(answer)];
}

/** Whether the operation declares the media type `contentType` at `status` (else at its
 *  `default`), by its exact type or by `*\/*`: a body in a non-JSON type has no schema to read. */
export function checkMediaType({
  contentType,
  ...answer
}: Omit<WireAnswer, "body"> & { contentType: string }): AnswerProblem[] {
  const problem = problemOf(answer);
  const { document, name } = documentOf(answer.route);
  const operation = document.paths[answer.route]?.[answer.method.toLowerCase()];
  if (operation === undefined) {
    return [
      problem("/", `the ${name} document holds no ${answer.method.toUpperCase()} ${answer.route}`),
    ];
  }
  const declared = operation.responses ?? {};
  const at = declared[String(answer.status)] === undefined ? "default" : String(answer.status);
  const types = Object.keys(declared[at]?.content ?? {});
  const essence = (contentType.split(";")[0] ?? "").trim().toLowerCase();
  if (types.includes(essence) || types.includes("*/*")) return [];
  return [problem("header Content-Type", `the operation declares no ${essence} at ${at}`)];
}

/** Each way `body` is not the v2 document's `ErrorBody` (`{ code, error }`, nothing else): the
 *  refusal of a route no document holds, read as every refusal of the server is written. */
export function checkErrorBody(answer: WireAnswer): AnswerProblem[] {
  return problemsAgainst(
    `${API_V2_ROOT}#/components/schemas/ErrorBody`,
    answer.body,
    problemOf(answer)
  );
}

/** The status the v2 document's `components.x-refusal-codes` gives a refusal code the router
 *  answers before any operation runs; undefined for a code it does not list at one status. */
export function routerRefusalStatus(code: string): number | undefined {
  const status = apiV2Document.components?.["x-refusal-codes"]?.[code];
  return typeof status === "number" ? status : undefined;
}

/** Each way a refusal the router answers in front of every route (`NO_ROUTE`, and the guards
 *  `info.description` names) is not what the v2 document says of it: its code and status against
 *  `components.x-refusal-codes`, its body against `ErrorBody`. `route` is the path it answered. */
export function checkRouterRefusal(answer: WireAnswer): AnswerProblem[] {
  const problem = problemOf(answer);
  const code = codeOf(answer.body);
  const listed =
    code === undefined ? undefined : apiV2Document.components?.["x-refusal-codes"]?.[code];
  const problems: AnswerProblem[] = [];
  if (code !== undefined && listed === undefined) {
    problems.push(problem("/code", `components.x-refusal-codes lists no ${code}`));
  } else if (code !== undefined && listed !== answer.status) {
    problems.push(
      problem(
        "/code",
        `components.x-refusal-codes lists ${code} at ${listed}, not ${answer.status}`
      )
    );
  }
  return [...problems, ...checkErrorBody(answer)];
}

/** The GitHub proxy's contract, which `contract_test.go` in its package holds to the proxy's own
 *  declarations, as the OpenAPI document is held to the route table. */
export interface ProxyContract {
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
export const proxyContract = readJson(
  "../../../../envoy/internal/dispatch/githubapi/testdata/proxy-contract.json"
) as ProxyContract;

export const githubPrefix = proxyContract.prefix;
export const githubReadable = new RegExp(proxyContract.readable);
const checkRunsParameter = new RegExp(proxyContract.checkRunsQuery);
const workflowRunsParameter = new RegExp(proxyContract.workflowRunsQuery);

/** The proxy's one route, as the fake server and its answers name it. */
export const GITHUB_PROXY_ROUTE = `${githubPrefix}{path}`;

/** `queryHolds` of proxy.go: whether `query` carries only parameters `allowed` matches, each at
 *  most once, and carries `required` unless it is empty. An empty query carries none. The
 *  contract carries the proxy's own verdicts on a set of queries, which this is held to by
 *  `e2e/__tests__/stub-recordings.test.ts`. */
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

/** The proxy's rule for a workflow-runs read's query: one commit, by its full sha, and its page. */
export function workflowRunsOfOneCommit(query: string): boolean {
  return queryHolds(query, workflowRunsParameter, proxyContract.workflowRunsCommit);
}

/** The proxy's rule for a check-runs read's query: its page alone. */
export function checkRunsByPage(query: string): boolean {
  return queryHolds(query, checkRunsParameter, "");
}

/** A JSON schema of exactly the fields the contract lists: "integer" or "string" for a field, a
 *  one-entry list holding an element's fields for a list, and `{"$nullable": fields}` for a field
 *  that is null when GitHub gives none. */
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

/** What the dashboard reads of each answer the proxy forwards, as a schema of the members it
 *  reads: a pull request's or issue's answer passes through whole, so a member the dashboard does
 *  not read may be there or not. A check-runs or workflow-runs answer is held to exactly the
 *  members the proxy's `checkRuns` or `workflowRuns` struct keeps, the members the dashboard
 *  reads: the proxy trims both, and the workflow runs' trim also keeps a run's commit message and
 *  author from the browser. */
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
export const githubValidators = Object.fromEntries(
  Object.entries(githubShapes).map(([name, schema]) => [name, contractAjv.compile(schema)])
) as Record<keyof typeof githubShapes, ValidateFunction>;

/** An answer of the GitHub proxy: the GitHub path it forwards (below `githubPrefix`) and the
 *  query the request carried, its status and its parsed body (undefined for none). */
export interface GitHubAnswer {
  body: unknown;
  method: string;
  path: string;
  query: string;
  status: number;
}

/** Each way a read of the GitHub proxy and its answer is not what `proxy-contract.json` says: the
 *  proxy reads only, forwards only the paths it declares, takes only the queries it declares for
 *  each, answers 200 or an error, and each answer is what the dashboard reads of it. Each
 *  problem names the path the proxy was asked for as its route. */
export function checkGitHubAnswer(answer: GitHubAnswer): AnswerProblem[] {
  const problem = problemOf({ ...answer, route: `${githubPrefix}${answer.path}` });
  if (answer.method.toUpperCase() !== "GET") return [problem("/", "the GitHub proxy reads only")];
  const match = githubReadable.exec(answer.path);
  if (match === null) return [problem("/", "the GitHub proxy forwards no such path")];
  const problems: AnswerProblem[] = [];
  const workflowRuns = match.groups?.[proxyContract.workflowRunsGroup] !== undefined;
  const checkRuns = match.groups?.[proxyContract.checkRunsGroup] !== undefined;
  if (workflowRuns && !workflowRunsOfOneCommit(answer.query)) {
    problems.push(
      problem("/", "a workflow-runs read the proxy refuses - its query names no one commit")
    );
  } else if (checkRuns && !checkRunsByPage(answer.query)) {
    problems.push(
      problem("/", "a check-runs read the proxy refuses - its query is not its page alone")
    );
  } else if (!workflowRuns && !checkRuns && answer.query !== "") {
    problems.push(
      problem("/", "a pull request or issue read the proxy refuses - it takes no query")
    );
  }
  if (answer.status !== 200 && answer.status < 400) {
    problems.push(problem("/", "the proxy answers 200 or an error"));
  }
  if (answer.body === undefined) return [...problems, problem("/", "a GitHub answer with no body")];
  let shape: keyof typeof githubShapes;
  if (answer.status !== 200) shape = "error";
  else if (workflowRuns) shape = "workflowRuns";
  else if (checkRuns) shape = "checkRuns";
  else shape = "reference";
  const validate = githubValidators[shape];
  if (validate(answer.body)) return problems;
  return [
    ...problems,
    ...(validate.errors ?? []).map((error) =>
      problem(
        error.instancePath === "" ? "/" : error.instancePath,
        `the ${answer.status} answer is not what the dashboard reads of it - ${messageOf(error)}`
      )
    ),
  ];
}
