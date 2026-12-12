/**
 * The reads of the tab-work measure: which request is a read of what, the key a shown read goes
 * by, and the compare that says whether a window's event changed it.
 *
 * A route is named by the two OpenAPI documents, `/api/v1`'s and `/api/v2`'s: its path template
 * and its operation id. The assembled documents are not committed, so this module reads their
 * committed entries when it loads (`web/scripts/openapi-entries.ts`): one file per path under
 * `packages/contracts/schemas/dispatch-openapi/paths/` and `dispatch-openapi-v2/paths/`. Two Go
 * tests hold those entries to the server's route table:
 * TestOpenAPIDocumentHasOneOperationPerMountedRoute and
 * TestTheCommittedOpenAPIDocumentIsWhatTheEmitterWrites (`packages/envoy/internal/dispatch/api/
 * openapi_test.go`), so a route the server mounts is a route here. Three prefixes sit outside
 * them: the sign-in routes under `/auth/` (`/auth/whoami` among them), the GitHub reads under
 * `/api/github/`, which the server answers as the GitHub App, and the live and document sockets
 * under `/ws/` (`packages/envoy/internal/dispatch/routes/router.go`).
 *
 * A shown read is a GET a tab sent to a Dispatch route or to a sign-in route. Its key is its
 * method, its path and its query sorted by name and then value, so two requests of one read with
 * their parameters in another order are one read. A GitHub read is no shown read: GitHub's answer
 * is not Dispatch's to change, so the measure lists those reads apart, under `polls`.
 *
 * "Changed" is judged by the server's answers, read before and after a window as the tab's viewer
 * (`readAsTheTab` in `e2e/api.ts`): each answer is normalized, its digest kept, and two digests
 * compared. A server error is no answer: a read the server answers 503 `EVENT_HEAD_UNAVAILABLE`
 * is asked again until its deadline, and an answer of 500 or more that stands at the end makes
 * the window UNKNOWN (`readShownAnswer` in `e2e/tab-work/orchestration.ts`). Two lists of fields
 * are left out of the compare, each field with its reason, and the measure prints both:
 *
 * - the volatile fields (`VOLATILE_FIELDS`), which change on every read whatever was written;
 * - the log-position fields (`LOG_POSITION_FIELDS`), which every committed event anywhere moves, so
 *   they change between any two windows whatever a window's event changed.
 *
 * Every other field compares: two `/auth/whoami` answers that differ only in `event_head` are
 * one answer, and two that name different logins are two. An answer is kept as the digest of its
 * normalized form, never whole, so a run at ten times production's counts does not hold every
 * answer. The double read after the load (`doubleRead`) holds each field that changed there to
 * the two lists: a field on neither list is UNKNOWN for the run, naming the read and the field, so
 * a new volatile field is added to the list with its reason rather than passed over.
 */

import { createHash } from "node:crypto";
import { join } from "node:path";

import {
  CONTRACT_SCHEMAS,
  OPENAPI_DOCUMENTS,
  readOpenApiEntries,
} from "../../web/scripts/openapi-entries";
import type { TabAnswer } from "../api";

export type { TabAnswer };

/** One operation the committed OpenAPI entries name, by its path template and operation id. */
export interface ApiOperation {
  readonly method: string;
  readonly template: string;
  readonly operationId: string;
  /** The template's path segments, `{name}` for a parameter. */
  readonly pathSegments: readonly string[];
  /** The names of the operation's query parameters. */
  readonly queryNames: readonly string[];
}

/** A request a tab sent, as the measure sorts it. */
export type RequestKind =
  /** A route under `/api/` other than the GitHub reads, whether or not a document names it. */
  | "dispatch"
  /** A sign-in route (`/auth/`), outside the documents. */
  | "auth"
  /** A GitHub read the server answers as the GitHub App (`/api/github/`). */
  | "github"
  /** A live or document socket's upgrade (`/ws/`). */
  | "socket"
  /** Anything else of the origin: the app's document, its scripts, its styles, its fonts. */
  | "page"
  /** Another origin's request, which no count of this measure holds. */
  | "elsewhere";

/** The sign-in routes' prefix, beside the API and outside its documents. */
export const AUTH_PREFIX = "/auth/";
/** The GitHub reads' prefix: the server's proxy to GitHub's REST API as the App. */
const GITHUB_PREFIX = "/api/github/";
/** The API's prefix, under which every route of the documents lies. */
const API_PREFIX = "/api/";
/** The sockets' prefix: `/ws/live` and `/ws/doc`. */
export const SOCKET_PREFIX = "/ws/";

/** `value` as an object's fields, or undefined where it is no object, or an array. */
export function plainObject(value: unknown): Readonly<Record<string, unknown>> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? Object.fromEntries(Object.entries(value))
    : undefined;
}

function operationsOf(document: string): ApiOperation[] {
  const directory = join(CONTRACT_SCHEMAS, document);
  const paths = Object.entries(readOpenApiEntries(directory, { components: false }).paths);
  if (paths.length === 0) throw new Error(`${directory} holds no path entries`);
  const operations: ApiOperation[] = [];
  for (const [template, item] of paths) {
    for (const [method, operation] of Object.entries(plainObject(item) ?? {})) {
      const read = plainObject(operation);
      const operationId = read?.operationId;
      if (typeof operationId !== "string") continue;
      const parameters = Array.isArray(read?.parameters) ? read.parameters : [];
      const queryNames = parameters
        .map((parameter) => plainObject(parameter))
        .filter((parameter) => parameter?.in === "query")
        .map((parameter) => parameter?.name)
        .filter((name): name is string => typeof name === "string");
      operations.push({
        method: method.toUpperCase(),
        operationId,
        pathSegments: template.split("/"),
        queryNames,
        template,
      });
    }
  }
  if (operations.length === 0) throw new Error(`${directory} names no operation`);
  return operations;
}

/** Every operation of both documents, read from their committed entries. */
export const API_OPERATIONS: readonly ApiOperation[] = OPENAPI_DOCUMENTS.flatMap(operationsOf);

const byOperationId = new Map(
  API_OPERATIONS.map((operation) => [operation.operationId, operation])
);

/** The operation `operationId` names; one neither document holds throws. */
export function operationNamed(operationId: string): ApiOperation {
  const operation = byOperationId.get(operationId);
  if (operation === undefined) {
    throw new Error(`no committed OpenAPI entry holds the operation ${operationId}`);
  }
  return operation;
}

const isParameter = (segment: string): boolean => segment.startsWith("{") && segment.endsWith("}");

/** A request's route: its operation, and the value of each path parameter by its name. */
export interface RouteMatch {
  readonly operation: ApiOperation;
  readonly pathValues: Readonly<Record<string, string>>;
}

/** `routeOf`'s answer for each `${method} ${pathname}` asked: a run asks it of every request a tab
 *  sends, and each answer walks every operation of both documents. */
const routes = new Map<string, RouteMatch | undefined>();

/**
 * The operation that serves `method` at `pathname`, or undefined for none: of the templates whose
 * segments match the path's, a literal its own segment and a `{name}` any one, the most specific,
 * read segment by segment with a literal over a parameter, the precedence Go's ServeMux gives the
 * route table (`/api/v1/asks/open` serves that path, `/api/v1/asks/{id}` every other).
 */
export function routeOf(method: string, pathname: string): RouteMatch | undefined {
  const asked = `${method} ${pathname}`;
  if (routes.has(asked)) return routes.get(asked);
  const match = matchRoute(method, pathname);
  routes.set(asked, match);
  return match;
}

function matchRoute(method: string, pathname: string): RouteMatch | undefined {
  const segments = pathname.split("/");
  let best: ApiOperation | undefined;
  for (const operation of API_OPERATIONS) {
    if (operation.method !== method.toUpperCase()) continue;
    const route = operation.pathSegments;
    if (route.length !== segments.length) continue;
    if (!route.every((part, at) => isParameter(part) || part === segments[at])) continue;
    const chosen = best?.pathSegments;
    if (chosen === undefined) {
      best = operation;
      continue;
    }
    const differs = route.findIndex(
      (part, at) => isParameter(part) !== isParameter(chosen[at] ?? "")
    );
    if (differs >= 0 && !isParameter(route[differs] ?? "")) best = operation;
  }
  if (best === undefined) return undefined;
  const pathValues: Record<string, string> = {};
  best.pathSegments.forEach((part, at) => {
    if (isParameter(part)) pathValues[part.slice(1, -1)] = decodeURIComponent(segments[at] ?? "");
  });
  return { operation: best, pathValues };
}

/** The path and query of `operationId` with `values` in its path parameters and `query` after
 *  it, each parameter refused unless the template names it. */
export function pathOf(
  operationId: string,
  values: Readonly<Record<string, string>> = {},
  query: Readonly<Record<string, string>> = {}
): string {
  const operation = operationNamed(operationId);
  const filled = operation.pathSegments.map((part) => {
    if (!isParameter(part)) return part;
    const value = values[part.slice(1, -1)];
    if (value === undefined) throw new Error(`${operation.template} needs ${part}`);
    return encodeURIComponent(value);
  });
  for (const name of Object.keys(query)) {
    if (!operation.queryNames.includes(name)) {
      throw new Error(`${operation.template} takes no query parameter ${name}`);
    }
  }
  const search = new URLSearchParams(query).toString();
  return `${filled.join("/")}${search === "" ? "" : `?${search}`}`;
}

/** What `url`, a request a tab sent, is, against the origin the measure serves the app from. A
 *  path under `/api/` that no document names is still a Dispatch request, counted by its path. */
export function requestKind(url: URL, origin: string): RequestKind {
  if (url.origin !== origin) return "elsewhere";
  if (url.pathname.startsWith(SOCKET_PREFIX)) return "socket";
  if (url.pathname.startsWith(GITHUB_PREFIX)) return "github";
  if (url.pathname.startsWith(AUTH_PREFIX)) return "auth";
  return url.pathname.startsWith(API_PREFIX) ? "dispatch" : "page";
}

/** The key of a read: its method, its path, and its query sorted by name and then by value. */
export function readKey(method: string, url: URL): string {
  const query = [...url.searchParams.entries()].sort(([a, x], [b, y]) =>
    a === b ? x.localeCompare(y) : a.localeCompare(b)
  );
  const search = new URLSearchParams(query).toString();
  return `${method.toUpperCase()} ${url.pathname}${search === "" ? "" : `?${search}`}`;
}

/** A read's key taken apart again: its method, its path and its query, and the route it compares
 *  under. */
export function parseReadKey(key: string): {
  readonly method: string;
  readonly url: URL;
  readonly route: string;
} {
  const space = key.indexOf(" ");
  const method = space < 0 ? "GET" : key.slice(0, space);
  const url = new URL(space < 0 ? key : key.slice(space + 1), "http://read.invalid");
  return { method, route: compareRoute(method, url.pathname), url };
}

/** Whether a request is a shown read: a GET of a Dispatch route or of a sign-in route. */
export function isShownRead(method: string, kind: RequestKind): boolean {
  return method.toUpperCase() === "GET" && (kind === "dispatch" || kind === "auth");
}

/** A field left out of the compare, and why. `route` names the one read it is left out of, by
 *  its template; absent, it is left out of every read, at any depth. */
export interface LeftOutField {
  readonly field: string;
  readonly route?: string;
  readonly reason: string;
}

/** The fields that change on every read, whatever was written. */
export const VOLATILE_FIELDS: readonly LeftOutField[] = [
  {
    field: "as_of",
    reason: "the moment the server read the answer at, which every read moves",
  },
];

/** The fields every committed event anywhere moves: left in, every window would change
 *  them, the closing marker's included, whatever its own event changed. */
export const LOG_POSITION_FIELDS: readonly LeftOutField[] = [
  {
    field: "event_head",
    reason:
      "the head of the whole event log, which every committed event moves, the marker on project M among them (packages/envoy/internal/dispatch/routes/router.go, authWhoami)",
    route: "/auth/whoami",
  },
];

/** `body` with every field `rules` leave out of `route`'s answer taken out. */
export function normalized(route: string, body: unknown, rules: readonly LeftOutField[]): unknown {
  const anywhere = new Set(
    rules.filter((rule) => rule.route === undefined).map((rule) => rule.field)
  );
  const top = new Set(rules.filter((rule) => rule.route === route).map((rule) => rule.field));
  const walk = (value: unknown, depth: number): unknown => {
    if (Array.isArray(value)) return value.map((item) => walk(item, depth + 1));
    const object = plainObject(value);
    if (object === undefined) return value;
    const kept: Record<string, unknown> = {};
    for (const key of Object.keys(object).sort()) {
      if (anywhere.has(key) || (depth === 0 && top.has(key))) continue;
      kept[key] = walk(object[key], depth + 1);
    }
    return kept;
  };
  return walk(body, 0);
}

/** Every field left out of the compare: the volatile fields and the log-position fields. */
export const LEFT_OUT_FIELDS: readonly LeftOutField[] = [
  ...VOLATILE_FIELDS,
  ...LOG_POSITION_FIELDS,
];

/** The route a read's key is compared under: its template, or its path where no document names
 *  it (a sign-in route). */
export function compareRoute(method: string, pathname: string): string {
  return routeOf(method, pathname)?.operation.template ?? pathname;
}

/** The digest of `answer`'s normalized form under `route`: its status and its body with every
 *  left-out field taken out, as canonical JSON (keys sorted), hashed with SHA-256. */
export function answerDigest(
  route: string,
  answer: TabAnswer,
  rules: readonly LeftOutField[] = LEFT_OUT_FIELDS
): string {
  const canonical = JSON.stringify([answer.status, normalized(route, answer.body, rules)]);
  return createHash("sha256").update(canonical).digest("hex");
}

/** Whether two answers of one read differ beyond the left-out fields. */
export function answersDiffer(
  route: string,
  first: TabAnswer,
  second: TabAnswer,
  rules: readonly LeftOutField[] = LEFT_OUT_FIELDS
): boolean {
  return answerDigest(route, first, rules) !== answerDigest(route, second, rules);
}

/** The paths at which two values differ, an array's items written `[]` whatever their index, a
 *  status `(status)`: `agents[].last_seen`. */
export function differingPaths(first: unknown, second: unknown, at = ""): string[] {
  if (Array.isArray(first) && Array.isArray(second)) {
    if (first.length !== second.length) return [at === "" ? "(length)" : `${at}(length)`];
    const found = new Set<string>();
    first.forEach((item, index) => {
      for (const path of differingPaths(item, second[index], `${at}[]`)) found.add(path);
    });
    return [...found];
  }
  const a = plainObject(first);
  const b = plainObject(second);
  if (a !== undefined && b !== undefined) {
    const found = new Set<string>();
    for (const key of new Set([...Object.keys(a), ...Object.keys(b)])) {
      for (const path of differingPaths(a[key], b[key], at === "" ? key : `${at}.${key}`)) {
        found.add(path);
      }
    }
    return [...found];
  }
  return JSON.stringify(first) === JSON.stringify(second) ? [] : [at === "" ? "(body)" : at];
}

/** The field a differing path ends at: `agents[].last_seen` ends at `last_seen`. */
export function fieldOfPath(path: string): string {
  const last = path.split(".").at(-1) ?? path;
  return last.replace(/\[\]$/u, "").replace(/\(length\)$/u, "");
}

/** What the double read of one shown read after the load finds: each path that changed at a
 *  field on neither list, which is UNKNOWN for the run. */
export interface DoubleReadVerdict {
  readonly key: string;
  readonly unlisted: readonly string[];
}

/** Judges the double read of the read `key` (its route `route`): every path at which the two
 *  answers differ must end at a field one of the two lists leaves out of that read. */
export function doubleRead(
  key: string,
  route: string,
  first: TabAnswer,
  second: TabAnswer,
  rules: readonly LeftOutField[] = LEFT_OUT_FIELDS
): DoubleReadVerdict {
  const paths =
    first.status === second.status
      ? differingPaths(first.body, second.body)
      : ["(status)", ...differingPaths(first.body, second.body)];
  const unlisted = new Set<string>();
  for (const path of paths) {
    const field = fieldOfPath(path);
    const listed = rules.some(
      (rule) =>
        rule.field === field &&
        (rule.route === undefined || (rule.route === route && !path.includes(".")))
    );
    if (!listed) unlisted.add(path);
  }
  return { key, unlisted: [...unlisted].sort() };
}

/** One shown read of one tab: its key, the route it compares under, and what the tab sent it with
 *  (`Dispatch-Trees`, `Dispatch-Asks`), which the server read sends again. */
export interface ShownRead {
  readonly key: string;
  readonly route: string;
  readonly pathWithQuery: string;
  readonly tabHeaders: Readonly<Record<string, string>>;
}

/** What the server answered a shown read before and after a window, as digests. */
export interface ReadAcrossWindow {
  readonly key: string;
  readonly beforeDigest: string;
  readonly afterDigest: string;
}

/** What the server said a read of a window did: its answer changed, it did not, or the read was
 *  first requested in the window, a read the tab had not requested before it (a new read). */
export type ReadAnswer = "changed" | "unchanged" | "new";

/** What the read `key` of a window did: new where the tab had not requested it before the window
 *  (`shownBefore`), else changed or unchanged by the server's answers before and after. */
export function readAnswer(
  key: string,
  shownBefore: ReadonlySet<string>,
  across: ReadAcrossWindow | undefined
): ReadAnswer {
  if (!shownBefore.has(key)) return "new";
  if (across === undefined) throw new Error(`the shown read ${key} was not read across the window`);
  return across.beforeDigest === across.afterDigest ? "unchanged" : "changed";
}

/** The text a report prints for the two lists of left-out fields. */
export function leftOutLines(): string[] {
  const line = (kind: string, rule: LeftOutField) =>
    `${kind} ${rule.field}${rule.route === undefined ? "" : ` of ${rule.route}`}: ${rule.reason}`;
  return [
    ...VOLATILE_FIELDS.map((rule) => line("volatile", rule)),
    ...LOG_POSITION_FIELDS.map((rule) => line("log position", rule)),
  ];
}
