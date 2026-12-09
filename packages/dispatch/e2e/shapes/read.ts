/** The one request function through which the census of production (`shapes/census.ts`) reads
 *  Dispatch, and the helpers that read its answers, so the census and any later reader of the
 *  same counts (`shapes/verify.ts`) read the same answers by the same code.
 *
 *  It sends GET alone: any other method throws before any request is sent. It records each read as
 *  `{method, path, query, status}`, where `path` is the route's pattern with each parameter named
 *  (`/api/v2/projects/{key}/issues`) and `query` the query with each value that names a row
 *  written as its name (`after={id}&limit=1000`, `limit=1&parent={key}`), so no recorded read
 *  holds a project key, an issue key or an event id. A non-2xx answer throws with the pattern, the
 *  query and the status.
 *
 *  Each route it reads is the GET its `operationId` names in the OpenAPI document of `/api/v2`
 *  (`packages/contracts/schemas/dispatch-openapi-v2.json`), read when this module loads.
 *  `packages/contracts/scripts/gen-api.ts` generates that document from the committed entries
 *  under `packages/contracts/schemas/dispatch-openapi-v2/`, which
 *  `TestTheCommittedOpenAPIDocumentIsWhatTheEmitterWrites` of
 *  `packages/envoy/internal/dispatch/api/openapi_test.go` holds to the server's route table. */

import { readFileSync } from "node:fs";
import type { BlockAttributeValue } from "@legion/contracts";

import { member } from "./member";

/** A query value that names a row: an id or a key, sent as itself and recorded as `{id}` or
 *  `{key}`. It is the contract's name and value pair (`BlockAttributeValue`), its name narrowed to
 *  the two names a row goes by and its value the text sent. */
export interface Named extends Readonly<Pick<BlockAttributeValue, "name" | "value">> {
  readonly name: "id" | "key";
}

/** A query value that names a row by its id (`after`, `before`). */
export function idValue(value: number): Named {
  return { name: "id", value: String(value) };
}

/** A query value that names a row by its key (`parent`). */
export function keyValue(value: string): Named {
  return { name: "key", value };
}

/** A request's query: each parameter once, sent in the order of its name. */
export type Query = Readonly<Record<string, string | number | boolean | Named>>;

/** One read as the census records it. */
export interface Read {
  readonly method: string;
  readonly path: string;
  readonly query: string;
  readonly status: number;
}

/** Sends `method path?query` with `params` filling the pattern's `{name}`s, and answers the
 *  parsed JSON body. */
export type RequestFunction = (
  method: string,
  path: string,
  query?: Query,
  params?: Readonly<Record<string, string>>
) => Promise<unknown>;

export interface DispatchReader {
  readonly request: RequestFunction;
  /** Every read answered so far, in the order it was sent. */
  readonly reads: readonly Read[];
}

/** A reader of the Dispatch at `baseUrl` with the bearer `token`. */
export function dispatchReader({
  baseUrl,
  token,
}: {
  readonly baseUrl: string;
  readonly token: string;
}): DispatchReader {
  const reads: Read[] = [];
  const origin = baseUrl.replace(/\/+$/, "");
  const request: RequestFunction = async (method, path, query = {}, params = {}) => {
    if (method !== "GET") throw new Error(`census sends GET alone, not ${method} ${path}`);
    const unused = new Set(Object.keys(params));
    const filled = path.replace(/\{(\w+)\}/g, (_, name: string) => {
      const value = params[name];
      if (value === undefined) throw new Error(`${path} names {${name}}, which no parameter fills`);
      unused.delete(name);
      return encodeURIComponent(value);
    });
    if (unused.size > 0) throw new Error(`${path} names no {${[...unused].join("}, {")}}`);
    const names = Object.keys(query).sort();
    const sent = names
      .map((name) => {
        const value = query[name] ?? "";
        return `${name}=${encodeURIComponent(typeof value === "object" ? value.value : value)}`;
      })
      .join("&");
    const recorded = names
      .map((name) => {
        const value = query[name] ?? "";
        return `${name}=${typeof value === "object" ? `{${value.name}}` : value}`;
      })
      .join("&");
    const response = await fetch(`${origin}${filled}${sent === "" ? "" : `?${sent}`}`, {
      headers: { accept: "application/json", authorization: `Bearer ${token}` },
      method,
    });
    reads.push({ method, path, query: recorded, status: response.status });
    if (!response.ok) {
      // The refusal's code, where its body names one, and never the rest of the body.
      const code = await response
        .json()
        .then((body: unknown) =>
          typeof body === "object" && body !== null ? Reflect.get(body, "code") : undefined
        )
        .catch(() => undefined);
      throw new Error(
        `${method} ${path}${recorded === "" ? "" : `?${recorded}`} answered ${response.status}` +
          (typeof code === "string" && /^[A-Z_]+$/.test(code) ? ` ${code}` : "")
      );
    }
    return response.json();
  };
  return { reads, request };
}

/** A list's page (`api/decode_v2.go:115-116`), an artifact page with blocks
 *  (`includedPageMax`, `api/envelope_v2.go:67`), and an event page (`maxEventReplay`). */
export const LIST_PAGE = 200;
export const ARTIFACT_PAGE = 20;
export const EVENT_PAGE = 1_000;

/** The generated OpenAPI document of `/api/v2`, read at a path resolved from this module, as
 *  `e2e/tab-work/reads.ts` reads it: `@legion/contracts` exports no schema, and the composite
 *  program of `e2e/tsconfig.json` refuses a JSON import of a file it does not list (TS6307), and
 *  it lists files under `e2e/` alone. */
const CONTRACT = new URL("../../../contracts/schemas/dispatch-openapi-v2.json", import.meta.url);

/** The contract's `paths`: each route's pattern, with its operations by their method. */
const contractPaths: unknown = member(JSON.parse(readFileSync(CONTRACT, "utf8")), "paths");

/** The pattern of the GET route `operationId` names in the contract, the path its document holds
 *  the operation under (`getApiV2ProjectsByKeyIssues`, `/api/v2/projects/{key}/issues`). An
 *  `operationId` the document does not hold throws, naming it, and so does an operation that is
 *  not a GET. */
export function routePattern(operationId: string): string {
  for (const [pattern, operations] of Object.entries(contractPaths ?? {})) {
    for (const [method, operation] of Object.entries(operations ?? {})) {
      if (member(operation, "operationId") !== operationId) continue;
      if (method !== "get") {
        throw new Error(
          `the operation ${operationId} of dispatch-openapi-v2.json is ` +
            `${method.toUpperCase()} ${pattern}, and the census sends GET alone`
        );
      }
      return pattern;
    }
  }
  throw new Error(`dispatch-openapi-v2.json holds no operation ${operationId}`);
}

/** Each route the census and `shapes:verify` read, by its `operationId` in the contract, as the
 *  pattern its reads record. A `{key}` of a pattern is filled from the request's `params`. */
export const ROUTES = {
  agents: routePattern("getApiV2Agents"),
  asks: routePattern("getApiV2Asks"),
  deploys: routePattern("getApiV2Deploys"),
  events: routePattern("getApiV2Events"),
  issues: routePattern("getApiV2Issues"),
  issueArtifacts: routePattern("getApiV2IssuesByKeyArtifacts"),
  issueAsks: routePattern("getApiV2IssuesByKeyAsks"),
  issueChecks: routePattern("getApiV2IssuesByKeyChecks"),
  issueComments: routePattern("getApiV2IssuesByKeyComments"),
  issueMessages: routePattern("getApiV2IssuesByKeyMessages"),
  priorities: routePattern("getApiV2Priorities"),
  projects: routePattern("getApiV2Projects"),
  projectIssues: routePattern("getApiV2ProjectsByKeyIssues"),
} as const;

/** The whole number of 0 or more at `value[name]`, or a throw naming `what` answered it. */
export function countIn(value: unknown, name: string, what: string): number {
  const count = member(value, name);
  if (typeof count !== "number" || !Number.isSafeInteger(count) || count < 0) {
    throw new Error(`${what} answered ${JSON.stringify(count)} as its ${name}, not a count`);
  }
  return count;
}

/** The list at `value[name]`, or a throw naming `what` answered it. */
export function listIn(value: unknown, name: string, what: string): unknown[] {
  const list = member(value, name);
  if (!Array.isArray(list)) throw new Error(`${what} answered no list as its ${name}`);
  return list;
}

/** The `total` of one read. */
export async function totalOf(
  request: RequestFunction,
  path: string,
  query: Query,
  params: Readonly<Record<string, string>> = {}
): Promise<number> {
  return countIn(await request("GET", path, query, params), "total", path);
}

/** Every item of a paged list, read `size` at a time by `offset` until a page comes back empty or
 *  the items reach the page's `total`, with the `total` the first page answered. Each page's
 *  `items` and `total` are read by `listIn` and `countIn`, and the answer's type is theirs. */
export async function pagedItems(
  request: RequestFunction,
  path: string,
  query: Query,
  size: number,
  params: Readonly<Record<string, string>> = {}
) {
  const items: unknown[] = [];
  let total: number | undefined;
  for (;;) {
    const paged = { ...query, limit: size };
    const page = await request(
      "GET",
      path,
      items.length > 0 ? { ...paged, offset: items.length } : paged,
      params
    );
    const pageItems = listIn(page, "items", path);
    const pageTotal = countIn(page, "total", path);
    total ??= pageTotal;
    items.push(...pageItems);
    if (pageItems.length === 0 || items.length >= pageTotal) return { items, total };
  }
}

/** An event's `created_at` in milliseconds. Its fraction is cut to the millisecond, never rounded,
 *  so an event of a day's last microseconds stays in that day. */
export function eventTime(event: unknown): number {
  const createdAt = member(event, "created_at");
  const time =
    typeof createdAt === "string"
      ? Date.parse(createdAt.replace(/(\.\d{3})\d+/, "$1"))
      : Number.NaN;
  if (Number.isNaN(time)) {
    throw new Error(
      `${ROUTES.events} answered an event with no time: ${JSON.stringify(createdAt)}`
    );
  }
  return time;
}

/** The artifacts of the issue `key`, each document with its blocks, 20 to a page: documents,
 *  files and images, any other kind refused, and a document that answers no blocks refused. */
export async function artifactsOf(request: RequestFunction, key: string): Promise<unknown[]> {
  const query = { include: "blocks" };
  const { items } = await pagedItems(request, ROUTES.issueArtifacts, query, ARTIFACT_PAGE, { key });
  for (const artifact of items) {
    const kind = member(artifact, "kind");
    if (kind !== "doc" && kind !== "file" && kind !== "image") {
      throw new Error(`${key} holds an artifact of the kind ${JSON.stringify(kind)}`);
    }
    if (kind === "doc" && !Array.isArray(member(artifact, "blocks"))) {
      throw new Error(`a document of ${key} answered no blocks to include=blocks`);
    }
  }
  return items;
}

/** Document count, total blocks, largest-document blocks and file count from `artifactsOf`.
 *  Every document contributes its blocks, including role documents; files include both `file`
 *  and `image` artifacts. The census and verifier share these definitions. */
export function artifactCounts(artifacts: readonly unknown[]): {
  documents: number;
  document_blocks: number;
  largest_document_blocks: number;
  files: number;
} {
  const blocks = artifacts
    .filter((artifact) => member(artifact, "kind") === "doc")
    .map((document) => listIn(document, "blocks", ROUTES.issueArtifacts).length);
  return {
    documents: blocks.length,
    document_blocks: blocks.reduce((sum, count) => sum + count, 0),
    largest_document_blocks: Math.max(0, ...blocks),
    files: artifacts.filter((artifact) => member(artifact, "kind") !== "doc").length,
  };
}

/** How many blocks of each type the document holds. */
function blockTypes(document: unknown): Map<string, number> {
  const types = new Map<string, number>();
  for (const block of listIn(document, "blocks", ROUTES.issueArtifacts)) {
    const type = String(member(block, "type"));
    types.set(type, (types.get(type) ?? 0) + 1);
  }
  return types;
}

/** How many of `comments` are of each kind: its replies, those with a `reply_to`; its text
 *  comments, those with an `anchor` and no `reply_to`; and its posts, the rest. */
function commentKinds(comments: readonly unknown[]): {
  posts: number;
  replies: number;
  text_comments: number;
} {
  let posts = 0;
  let replies = 0;
  let textComments = 0;
  for (const comment of comments) {
    const replyTo = member(comment, "reply_to");
    const anchor = member(comment, "anchor");
    if (replyTo !== null && replyTo !== undefined) replies += 1;
    else if (anchor !== null && anchor !== undefined) textComments += 1;
    else posts += 1;
  }
  return { posts, replies, text_comments: textComments };
}

/** Each kind of the largest issue `key`: its spec and plan blocks, asks by state, comments by
 *  kind, checks, children and messages. The spec is exactly one primary document. */
export async function readLargestIssue(request: RequestFunction, key: string) {
  const documents = (await artifactsOf(request, key)).filter(
    (artifact) => member(artifact, "kind") === "doc"
  );
  const specs = documents.filter((document) => member(document, "primary") === true);
  if (specs.length !== 1) {
    throw new Error(
      `${key} holds ${specs.length} documents with primary true, where its spec is one`
    );
  }
  const plans = documents.filter((document) => member(document, "role") === "plan");
  if (plans.length > 1) throw new Error(`${key} holds ${plans.length} plans`);
  const spec = blockTypes(specs[0]);
  const plan = blockTypes(plans[0] ?? { blocks: [] });
  // Count only the spec's decision blocks, as include=blocks lists them. The Decisions route's
  // total also includes answered question asks and decision blocks in the issue's other documents.
  const { items: comments } = await pagedItems(request, ROUTES.issueComments, {}, LIST_PAGE, {
    key,
  });
  const { posts, replies, text_comments: textComments } = commentKinds(comments);
  return {
    requirements: spec.get("requirement") ?? 0,
    decisions: spec.get("decision") ?? 0,
    questions: spec.get("ask") ?? 0,
    headings: spec.get("heading") ?? 0,
    paragraphs: spec.get("paragraph") ?? 0,
    tables: spec.get("table") ?? 0,
    checks: await totalOf(request, ROUTES.issueChecks, { limit: 1 }, { key }),
    plan_tasks: plan.get("plan_task") ?? 0,
    children: await totalOf(request, ROUTES.issues, { limit: 1, parent: keyValue(key) }),
    asks: await totalOf(request, ROUTES.issueAsks, { limit: 1, state: "all" }, { key }),
    answered_asks: await totalOf(
      request,
      ROUTES.issueAsks,
      { limit: 1, state: "answered" },
      { key }
    ),
    resolved_asks: await totalOf(
      request,
      ROUTES.issueAsks,
      { limit: 1, state: "resolved" },
      { key }
    ),
    posts,
    replies,
    text_comments: textComments,
    messages: await totalOf(request, ROUTES.issueMessages, { limit: 1 }, { key }),
  };
}
