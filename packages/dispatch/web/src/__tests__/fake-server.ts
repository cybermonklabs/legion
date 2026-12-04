/**
 * The unit suite's one Dispatch, installed on the MSW network of `network.ts`: it answers each
 * request a page sends with an answer a test served (`serve` and the rest below) or, where the
 * test served none, with one of its default answers (`defaultAnswers`), and every answer it sends
 * is held to its route's contract as it is sent (`contract.ts`). A request it holds no answer for
 * goes on to the network, which fails the test that made it (`network.ts`).
 *
 * An answer outside its route's contract is recorded, `<METHOD> <route> <status> <field>:
 * <message>`, and the preload (`setup.ts`) fails the test with each one, as it fails a request
 * that reached the network. Where the problem is found before the answer's headers go out, the
 * request is answered with a 500 that names it instead, so the page under test never reads the
 * wrong answer; an answer streamed in chunks (`serveStream`) is read whole only at its end, after
 * its 200 went out, so its problem is recorded alone. A row that plants such an answer on purpose
 * takes what it planted (`takeRecordedProblems`).
 *
 * A route is a template of the documents' `paths` (`/api/v2/issues/{key}`), typed by the
 * generated contract through `api/paths.ts`, so an answer whose field has the wrong type does not
 * compile. Each request that reaches the server is recorded as it arrives (`received`), its body
 * read by its type, so a test asserts what the page sent rather than what a double recorded.
 *
 * What a test served, and what the server received, are that test's: the preload forgets both
 * after each test (`forgetServedAnswers`).
 */

import type { paths as V1Paths } from "@legion/contracts/dispatch-api";
import type { components, paths } from "@legion/contracts/dispatch-api-v2";
import { http } from "msw";
import type { Body, Op, PathParams, PathsOf, QueryParams, Result } from "../api/paths";
import type { AuthenticatedUser } from "../api/types";
import {
  type AnswerProblem,
  checkAnswer,
  checkAnswerBody,
  checkAnswerHeaders,
  checkErrorBody,
  checkGitHubAnswer,
  checkMediaType,
  checkRouterRefusal,
  documentHolds,
  documentOf,
  GITHUB_PROXY_ROUTE,
  githubPrefix,
  problemLine,
  routeOf,
  routerRefusalStatus,
  successStatus,
} from "./contract";
import { emptyPage, installFakeServer } from "./network";
import { TEST_ORIGIN } from "./register-dom";

export type Method = "get" | "post" | "put" | "patch" | "delete";

type ErrorBody = components["schemas"]["ErrorBody"];

/** What the routes no document holds answer at 200, by their TypeScript type: no schema reads
 *  them, and their refusals are read as the v2 document's `ErrorBody`. */
interface UndocumentedAnswers {
  "get /auth/whoami": AuthenticatedUser;
  "post /auth/logout": { ok: true };
}

type NoDocumentRoute = {
  [K in keyof UndocumentedAnswers]: K extends `${infer M extends Method} ${infer R}`
    ? { readonly method: M; readonly reason: string; readonly route: R }
    : never;
}[keyof UndocumentedAnswers];

/**
 * The routes the web app calls that neither OpenAPI document holds, each with the reason it is
 * not there yet. `serve` takes such a route only when this list names it, and a test that serves
 * any other route no document holds fails naming it. The list only shrinks: `fake-server.test.ts`
 * fails for a listed route a document has come to hold.
 */
export const routesNoDocumentHolds: readonly NoDocumentRoute[] = [
  {
    method: "get",
    reason: "dispatch://INFRA-7093, whose R7 adds it to the /api/v2 document",
    route: "/auth/whoami",
  },
  {
    method: "post",
    reason:
      "no issue documents it yet; noted on INFRA-7093 at " +
      "dispatch://INFRA-7093/comment/531fb869-6fdc-48b0-9832-e2e6880ad7c4",
    route: "/auth/logout",
  },
];

type UndocumentedRoute<M extends Method> = Extract<NoDocumentRoute, { method: M }>["route"];

/** Every route `serve` takes for `M`: a route of the v2 document, or one the list names. */
export type ServedRoute<M extends Method> = PathsOf<M> | UndocumentedRoute<M>;

/** What a route answers a success with. */
export type AnswerOf<M extends Method, P extends string> = P extends keyof paths
  ? Result<P, M>
  : `${M} ${P}` extends keyof UndocumentedAnswers
    ? UndocumentedAnswers[`${M} ${P}`]
    : never;

type SuccessCode = 200 | 201 | 202 | 203 | 204 | 205 | 206;

/** The JSON bodies an operation declares at its statuses that are no success. */
type RefusalBodies<O> = O extends { responses: infer R }
  ? {
      [C in keyof R]: C extends SuccessCode
        ? never
        : R[C] extends { content: { "application/json": infer B } }
          ? B
          : never;
    }[keyof R]
  : never;

/** The JSON bodies an operation declares at its success statuses. */
type SuccessBodies<O> = O extends { responses: infer R }
  ? {
      [C in keyof R]: C extends SuccessCode
        ? R[C] extends { content: { "application/json": infer B } }
          ? B
          : never
        : never;
    }[keyof R]
  : never;

/** What a route refuses with. */
export type RefusalOf<M extends Method, P extends string> = P extends keyof paths
  ? RefusalBodies<Op<P, M>>
  : ErrorBody;

/** A request as a function answer reads it: its path parameters, its query and its JSON body,
 *  named as its route's operation names them. Each parameter is the text the URL carried; a
 *  query parameter given more than once is the list of them. */
export interface ServedRequest<M extends Method, P extends string> {
  body: P extends keyof paths ? Body<P, M> : unknown;
  headers: Readonly<Record<string, string>>;
  params: P extends keyof paths
    ? { readonly [K in keyof PathParams<Op<P, M>>]: string }
    : Readonly<Record<string, string>>;
  path: string;
  query: P extends keyof paths
    ? { readonly [K in keyof QueryParams<Op<P, M>>]?: string | string[] }
    : Readonly<Record<string, string | string[]>>;
}

/** An answer, or a function of the request that makes one. */
export type Answered<T, Asked> = T | ((request: Asked) => T | Promise<T>);

/** What an answer's `when` reads of a request: its path parameters and its query, as
 *  `ReceivedRequest` holds them. */
export type RequestLine = Pick<ReceivedRequest, "params" | "query">;

/** What an answer's `when` reads of a request of `route`: its path parameters and its query,
 *  named as the route's operation names them. */
export type ServedRequestLine<M extends Method, P extends string> = Pick<
  ServedRequest<M, P>,
  "params" | "query"
>;

/** How an answer goes: its status (by default its operation's success status), its response
 *  headers, whether it answers one request (`once`) or every request of its route until the
 *  test ends, and which requests of its route it takes (`when`, read from their path parameters
 *  and query; every one where it is left out). The answers a test served once are given first,
 *  in the order they were served; of the others, the one served last answers. A request no
 *  served answer takes goes on to the default answers, then to the network, which fails the
 *  test that sent it. */
export interface AnswerOptions<Line = RequestLine> {
  headers?: Readonly<Record<string, string>>;
  once?: boolean;
  status?: number;
  when?: (request: Line) => boolean;
}

/** One request the server received, as it arrived: its method (upper case), its route (or its
 *  path, for a path no route holds), its path parameters and query, every request header (by its
 *  lower-cased name), its body read by its content type (JSON as its value; `multipart/form-data`
 *  as its fields, each a string or `{ name, type, size }` for a file; other text as a string;
 *  bytes as `{ size }`), its `Idempotency-Key`, and the test clock's `Date.now()` when it came. */
export interface ReceivedRequest {
  at: number;
  body: unknown;
  headers: Readonly<Record<string, string>>;
  idempotencyKey: string | undefined;
  method: string;
  params: Readonly<Record<string, string>>;
  path: string;
  query: Readonly<Record<string, string | string[]>>;
  route: string;
}

/** An answer the server holds: a default answer, a builder's default value or a named answer.
 *  `path` is the GitHub path a GitHub proxy answer is read for, and `member` the member of the
 *  route's schema a member builder's value stands for (`memberPointer` in `contract.ts`). */
export interface HeldAnswer {
  body: unknown;
  member?: string;
  method: Method;
  path?: string;
  route: string;
  status: number;
}

/** One answer a test served, and the requests it answers. */
interface Served {
  readonly method: string;
  readonly once: boolean;
  /** Which requests of its route it takes, where it takes only some (`AnswerOptions.when`). */
  readonly when?: (request: RequestLine) => boolean;
  matches(path: string, route: string | undefined): boolean;
  respond(request: ReceivedRequest, raw: Request): Response | Promise<Response>;
}

const served: Served[] = [];
const receivedLog: ReceivedRequest[] = [];
const recordedProblems: string[] = [];

function listed(method: string, route: string): boolean {
  return routesNoDocumentHolds.some((entry) => entry.method === method && entry.route === route);
}

function defaultStatus(method: string, route: string): number {
  return successStatus(method, route) ?? 200;
}

/**
 * Each way a held or sent answer is not what its route's contract says, and what it was read
 * against: the GitHub proxy's answers against `proxy-contract.json`, a route of a document
 * against that document, a refusal of a route the list names against the v2 document's
 * `ErrorBody`. A success of a listed route is typed and read by nothing; a route no document
 * holds and the list does not name is itself the problem.
 */
export function checkHeldAnswer(
  answer: HeldAnswer & { headers?: Readonly<Record<string, string>>; query?: string }
): {
  against: "/api/v1" | "/api/v2" | "proxy-contract.json" | "unchecked";
  problems: AnswerProblem[];
} {
  const { body, method, route, status } = answer;
  if (route === GITHUB_PROXY_ROUTE) {
    return {
      against: "proxy-contract.json",
      problems: checkGitHubAnswer({
        body,
        method,
        path: answer.path ?? "",
        query: answer.query ?? "",
        status,
      }),
    };
  }
  if (documentHolds(method, route)) {
    return { against: documentOf(route).name, problems: checkAnswer(answer) };
  }
  if (listed(method, route)) {
    return status < 400
      ? { against: "unchecked", problems: [] }
      : { against: "/api/v2", problems: checkErrorBody(answer) };
  }
  return {
    against: "unchecked",
    problems: [
      {
        field: "/",
        message: "no document holds this route, and routesNoDocumentHolds does not name it",
        method,
        route,
        status,
      },
    ],
  };
}

function record(problems: readonly AnswerProblem[]): void {
  recordedProblems.push(...problems.map(problemLine));
}

/** The 500 the server answers in place of an answer outside its route's contract, naming each
 *  problem, which it records. */
function refused(problems: readonly AnswerProblem[]): Response {
  record(problems);
  return Response.json(
    {
      code: "FAKE_SERVER_REFUSED",
      error:
        "the fake server sends no answer outside its route's contract: " +
        problems.map(problemLine).join("; "),
    },
    { status: 500 }
  );
}

/** `answer` as a response, once it holds to its route's contract, else the 500 that names why. */
function sent(
  answer: HeldAnswer & { headers?: Readonly<Record<string, string>>; query?: string }
): Response {
  const { problems } = checkHeldAnswer(answer);
  if (problems.length > 0) return refused(problems);
  const init = { headers: answer.headers, status: answer.status };
  return answer.body === undefined ? new Response(null, init) : Response.json(answer.body, init);
}

/** Serves `respond` for `method` on `route`, a route a document holds or the list names, to each
 *  request `when` takes (once, with `once`); any other route is recorded as the problem it is,
 *  and nothing is served. */
function serveOn(
  method: Method,
  route: string,
  { once, when }: { once: boolean; when?: Served["when"] },
  respond: Served["respond"],
  status = defaultStatus(method, route)
): void {
  if (!documentHolds(method, route) && !listed(method, route)) {
    record(checkHeldAnswer({ body: undefined, method, route, status }).problems);
    return;
  }
  served.push({
    matches: (_path, requested) => requested === route,
    method,
    once,
    respond,
    when,
  });
}

async function answerFor<T, Asked>(answer: Answered<T, Asked>, request: Asked): Promise<T> {
  if (typeof answer !== "function") return answer;
  // An answer is JSON, which is never a function, so a function is the answer's maker.
  const make = answer as (request: Asked) => T | Promise<T>;
  return make(request);
}

/** Answers each request of `route` that `when` takes (once, with `once`) with `answer`, or with
 *  what it makes of the request, at `status` - by default the operation's success status. */
function serveAnswer<M extends Method, T, Asked, Line>(
  method: M,
  route: string,
  answer: Answered<T, Asked>,
  { headers, once = false, status = defaultStatus(method, route), when }: AnswerOptions<Line>
): void {
  serveOn(
    method,
    route,
    // `when` reads the request as the route's operation names it; its values are the URL's text.
    { once, when: when as Served["when"] },
    async (request) => {
      // The request is read as the route's operation names it; its values are the URL's text.
      const typed = request as unknown as Asked;
      return sent({ body: await answerFor(answer, typed), headers, method, route, status });
    },
    status
  );
}

/** Serves `answer`, a success of `route` as its operation declares it, or a function of the
 *  typed request that makes one. */
export function serve<M extends Method, P extends ServedRoute<M>>(
  method: M,
  route: P,
  answer: Answered<AnswerOf<M, P>, ServedRequest<M, P>>,
  options: AnswerOptions<ServedRequestLine<M, P>> = {}
): void {
  serveAnswer(method, route, answer, options);
}
/** One dynamic answer of `route`: its JSON body, and optionally its response headers and status
 *  (by default the operation's success status). */
export interface DynamicAnswer<T> {
  readonly body: T;
  readonly headers?: Readonly<Record<string, string>>;
  readonly status?: number;
}

/** Answers each request of `route` that `when` takes (once, with `once`) with the status, headers
 *  and body `respond` computes for that request, checked against the route's contract just like
 *  `serve` and `serveError`. */
export function serveDynamic<M extends Method, P extends ServedRoute<M>>(
  method: M,
  route: P,
  respond: (
    request: ServedRequest<M, P>
  ) =>
    | DynamicAnswer<AnswerOf<M, P> | RefusalOf<M, P>>
    | Promise<DynamicAnswer<AnswerOf<M, P> | RefusalOf<M, P>>>,
  options: Pick<AnswerOptions<ServedRequestLine<M, P>>, "once" | "when"> = {}
): void {
  serveOn(
    method,
    route,
    { once: options.once ?? false, when: options.when as Served["when"] },
    async (request) => {
      const {
        body,
        headers,
        status = defaultStatus(method, route),
      } = await respond(request as unknown as ServedRequest<M, P>);
      return sent({ body, headers, method, route, status });
    }
  );
}
type V1PathsOf<M extends Method> = {
  [P in keyof V1Paths]: V1Paths[P] extends { [K in M]: infer O }
    ? O extends never
      ? never
      : P
    : never;
}[keyof V1Paths];

type V1Op<P extends keyof V1Paths, M extends Method> = V1Paths[P] extends { [K in M]: infer O }
  ? O
  : never;

/** What a `/api/v1` route answers: a success, or a refusal at its `default`. */
export type V1AnswerOf<M extends Method, P extends V1PathsOf<M>> =
  | SuccessBodies<V1Op<P, M>>
  | RefusalBodies<V1Op<P, M>>;

/** Serves `answer` on a `/api/v1` route - a write a build older than `/api/v2` kept - typed from
 *  the v1 document's own contract and read against that document, whose refusals are its
 *  operation's `default`. */
export function serveV1<M extends Method, P extends V1PathsOf<M>>(
  method: M,
  route: P,
  answer: Answered<V1AnswerOf<M, P>, ReceivedRequest>,
  options: AnswerOptions = {}
): void {
  serveAnswer(method, route, answer, options);
}

/** Serves `body` with `status`, a refusal of `route`. */
export function serveError<M extends Method, P extends ServedRoute<M>>(
  method: M,
  route: P,
  status: number,
  body: RefusalOf<M, P>,
  options: Omit<AnswerOptions<ServedRequestLine<M, P>>, "status"> = {}
): void {
  serveAnswer(method, route, body, { ...options, status });
}

/** Serves a replayed answer - the answer the first request under the same key got, sent with
 *  `Idempotency-Replayed: ?1` - such as a replayed refusal at the original status
 *  (`ANSWER_NOT_KEPT`), which is read as a refusal, or the replayed success itself. */
export function serveReplay<M extends Method, P extends ServedRoute<M>>(
  method: M,
  route: P,
  status: number,
  body: AnswerOf<M, P> | ErrorBody,
  options: Omit<AnswerOptions<ServedRequestLine<M, P>>, "status"> = {}
): void {
  serveAnswer(method, route, body, {
    ...options,
    headers: { ...options.headers, "Idempotency-Replayed": "?1" },
    status,
  });
}

/** A non-JSON answer's bytes, media type, and optional headers and status. */
export interface BodyAnswer {
  readonly body: BodyInit;
  readonly contentType: string;
  readonly headers?: Readonly<Record<string, string>>;
  readonly status?: number;
}

function bodyResponse({
  body,
  contentType,
  headers,
  method,
  route,
  status,
}: BodyAnswer & { method: Method; route: string; status: number }): Response {
  const problems = /^application\/json\s*(;|$)/i.test(contentType)
    ? [
        {
          field: "header Content-Type",
          message: "a JSON answer is served with serve, which reads its body",
          method,
          route,
          status,
        },
      ]
    : [
        ...checkMediaType({ contentType, method, route, status }),
        ...checkAnswerHeaders({ headers, method, route, status }),
      ];
  if (problems.length > 0) return refused(problems);
  return new Response(body, { headers: { ...headers, "Content-Type": contentType }, status });
}

/** Serves `body` in `contentType`, a media type other than JSON that the operation declares at
 *  `status` (by its exact type, else `*\/*`): a version's bytes, a document version's Markdown,
 *  an event stream. A type the status does not declare is refused, naming the route and the
 *  type; a body in a declared non-JSON type has no schema to read. */
export function serveBody<M extends Method, P extends PathsOf<M>>(
  method: M,
  route: P,
  {
    body,
    contentType,
    headers,
    once = false,
    status = defaultStatus(method, route),
  }: { body: BodyInit; contentType: string } & Omit<AnswerOptions, "when">
): void {
  serveOn(
    method,
    route,
    { once },
    () => bodyResponse({ body, contentType, headers, method, route, status }),
    status
  );
}

/** Holds the next request of `route` until the test releases a non-JSON body answer, checked as
 *  `serveBody`'s is. One never released is held until the test ends. */
export function serveHeldBody<M extends Method, P extends PathsOf<M>>(
  method: M,
  route: P
): {
  arrived(): Promise<ReceivedRequest>;
  release(answer: BodyAnswer): void;
} {
  const arrival = Promise.withResolvers<ReceivedRequest>();
  const release = Promise.withResolvers<BodyAnswer>();
  serveOn(method, route, { once: true }, async (request) => {
    arrival.resolve(request);
    const {
      body,
      contentType,
      headers,
      status = defaultStatus(method, route),
    } = await release.promise;
    return bodyResponse({ body, contentType, headers, method, route, status });
  });
  return {
    arrived: () => arrival.promise,
    release: (answer) => release.resolve(answer),
  };
}

/** A JSON answer sent in separately timed pieces: its status and headers, then each chunk, then
 *  its end. */
export interface StreamedAnswer {
  /** Sends the status and the headers. */
  head(): void;
  /** Sends one chunk of the body's text. */
  write(text: string): void;
  /** Ends the body, and reads it whole as `serve`'s answer is read. */
  end(): void;
}

/** Answers the next request of `route` with a JSON body that arrives in chunks, as the test
 *  sends them (`StreamedAnswer`). The headers are checked as they go; the body is read whole at
 *  `end()`, after the 200 went out, so a problem there is recorded alone. A request whose client
 *  gives up has its body errored, as a browser errors it. One that never ends is held until the
 *  test ends. */
export function serveStream<M extends Method, P extends PathsOf<M>>(
  method: M,
  route: P,
  {
    headers: given,
    status = defaultStatus(method, route),
  }: Omit<AnswerOptions, "once" | "when"> = {}
): StreamedAnswer {
  const headers = { "Content-Type": "application/json", ...given };
  const headSent = Promise.withResolvers<void>();
  const pieces: string[] = [];
  const encoder = new TextEncoder();
  let body: ReadableStreamDefaultController<Uint8Array> | undefined;
  const stream = new ReadableStream<Uint8Array>({
    start: (controller) => {
      body = controller;
    },
  });
  serveOn(
    method,
    route,
    { once: true },
    async (_request, raw) => {
      raw.signal.addEventListener("abort", () => body?.error(raw.signal.reason), { once: true });
      await headSent.promise;
      const problems = checkAnswerHeaders({ headers, method, route, status });
      return problems.length > 0 ? refused(problems) : new Response(stream, { headers, status });
    },
    status
  );
  return {
    end: () => {
      body?.close();
      const text = pieces.join("");
      let whole: unknown;
      try {
        whole = JSON.parse(text);
      } catch (error) {
        record([{ field: "/", message: `the body is no JSON: ${error}`, method, route, status }]);
        return;
      }
      record(checkAnswerBody({ body: whole, headers, method, route, status }));
    },
    head: () => headSent.resolve(),
    write: (text) => {
      pieces.push(text);
      body?.enqueue(encoder.encode(text));
    },
  };
}

/** A request the server holds until the test answers it. */
export interface HeldRequest<T> {
  /** The request, once it has come. */
  arrived(): Promise<ReceivedRequest>;
  /** Sends `answer`, checked as `serve`'s is. */
  release(answer: T, options?: Omit<AnswerOptions, "once" | "when">): void;
}

/** Holds the next request of `route` until the test releases its answer, so a test reads the
 *  page while the request is out. One never released is held until the test ends. */
export function serveHeld<M extends Method, P extends ServedRoute<M>>(
  method: M,
  route: P
): HeldRequest<AnswerOf<M, P> | RefusalOf<M, P>> {
  const arrival = Promise.withResolvers<ReceivedRequest>();
  const release = Promise.withResolvers<{
    answer: AnswerOf<M, P> | RefusalOf<M, P>;
    options: Omit<AnswerOptions, "once" | "when">;
  }>();
  serveOn(method, route, { once: true }, async (request) => {
    arrival.resolve(request);
    const { answer, options } = await release.promise;
    return sent({
      body: answer,
      headers: options.headers,
      method,
      route,
      status: options.status ?? defaultStatus(method, route),
    });
  });
  return {
    arrived: () => arrival.promise,
    release: (answer, options = {}) => release.resolve({ answer, options }),
  };
}

/** Serves a refusal the router answers before any operation runs, on `path` whether or not a
 *  route holds it: `NO_ROUTE` for a path no route of this process serves, or a guard the document
 *  names in front of every route (`ORIGIN_REFUSED`, `HOST_MISMATCH`, `FORWARDED_FOR_INVALID`,
 *  `SLOW_WRITE_CUT_OFF`, `DATABASE_UNAVAILABLE`). Its status is the one
 *  `components.x-refusal-codes` gives the code, unless `status` says otherwise, and both are
 *  checked against that map. The body holds the documented members alone. */
export function serveRouterRefusal(
  method: Method,
  path: string,
  code: string,
  {
    error,
    headers,
    once = false,
    status = routerRefusalStatus(code) ?? 500,
  }: Omit<AnswerOptions, "when"> & { error?: string } = {}
): void {
  const pathname = new URL(path, TEST_ORIGIN).pathname;
  served.push({
    matches: (requested) => requested === pathname,
    method,
    once,
    respond: () => {
      const body = {
        code,
        error: error ?? `${method.toUpperCase()} ${pathname}: refused with ${code}`,
      };
      const problems = checkRouterRefusal({ body, method, route: pathname, status });
      return problems.length > 0 ? refused(problems) : Response.json(body, { headers, status });
    },
  });
}

/** Serves `answer` on the GitHub proxy's read of `path` (below `/api/github/rest/`), checked
 *  against `proxy-contract.json` with the query the request carries. */
export function serveGitHub(
  path: string,
  answer: unknown,
  { headers, once = false, status = 200 }: Omit<AnswerOptions, "when"> = {}
): void {
  served.push({
    matches: (requested) => requested === `${githubPrefix}${path}`,
    method: "get",
    once,
    respond: (_request, raw) =>
      sent({
        body: answer,
        headers,
        method: "get",
        path,
        query: new URL(raw.url).search.slice(1),
        route: GITHUB_PROXY_ROUTE,
        status,
      }),
  });
}

/** Holds the next GitHub proxy read of `path` (below `/api/github/rest/`) until the test releases
 *  its answer, checked against `proxy-contract.json` just like `serveGitHub`. One never released
 *  is held until the test ends. */
export function serveHeldGitHub(path: string): HeldRequest<unknown> {
  const arrival = Promise.withResolvers<ReceivedRequest>();
  const release = Promise.withResolvers<{
    answer: unknown;
    options: Omit<AnswerOptions, "once" | "when">;
  }>();
  served.push({
    matches: (requested) => requested === `${githubPrefix}${path}`,
    method: "get",
    once: true,
    respond: async (request, raw) => {
      arrival.resolve(request);
      const { answer, options } = await release.promise;
      return sent({
        body: answer,
        headers: options.headers,
        method: "get",
        path,
        query: new URL(raw.url).search.slice(1),
        route: GITHUB_PROXY_ROUTE,
        status: options.status ?? 200,
      });
    },
  });
  return {
    arrived: () => arrival.promise,
    release: (answer, options = {}) => release.resolve({ answer, options }),
  };
}

/** What a transport does that is no answer of Dispatch: a fetch that fails, a body that is no
 *  JSON (a proxy's page), a body stream that errors part way down, or a JSON body Dispatch never
 *  sends at that status. */
export type TransportFault =
  | "failed fetch"
  | { bodyError: unknown; status: number }
  | { contentType?: string; status: number; text: string }
  | { headers?: Readonly<Record<string, string>>; json: unknown; status: number };

/** Answers each request of `route` that `when` takes (once, with `once`) with `fault`, for a row
 *  about what the client does with no Dispatch answer. It is neither checked nor counted. */
export function failTransport<
  M extends Method,
  P extends ServedRoute<M> | (M extends "get" ? typeof GITHUB_PROXY_ROUTE : never),
>(
  method: M,
  route: P,
  fault: TransportFault,
  { once = false, when }: Pick<AnswerOptions<ServedRequestLine<M, P>>, "once" | "when"> = {}
): void {
  const respond: Served["respond"] = () => {
    if (fault === "failed fetch") return Response.error();
    if ("bodyError" in fault) {
      return new Response(
        new ReadableStream<Uint8Array>({
          pull: (controller) => controller.error(fault.bodyError),
        }),
        { status: fault.status }
      );
    }
    if ("text" in fault) {
      return new Response(fault.text, {
        headers: { "Content-Type": fault.contentType ?? "text/html" },
        status: fault.status,
      });
    }
    return Response.json(fault.json, { headers: fault.headers, status: fault.status });
  };
  if (route === GITHUB_PROXY_ROUTE) {
    served.push({
      matches: (_path, requested) => requested === GITHUB_PROXY_ROUTE,
      method,
      once,
      respond,
      when: when as Served["when"],
    });
    return;
  }
  // `when` reads the request as the route's operation names it; its values are the URL's text.
  serveOn(method, route, { once, when: when as Served["when"] }, respond);
}

/** The requests the server received in this test, in the order they came, those of `method`
 *  and `route` alone where the filter names them. */
export function received(filter: { method?: Method; route?: string } = {}): ReceivedRequest[] {
  return receivedLog.filter(
    (request) =>
      (filter.method === undefined || request.method === filter.method.toUpperCase()) &&
      (filter.route === undefined || request.route === filter.route)
  );
}

/** Every problem the server recorded since this was last called, and forgets them: the
 *  preload's `afterEach` fails the test with them, and a row that planted one takes it here. */
export function takeRecordedProblems(): string[] {
  return recordedProblems.splice(0);
}

/** Forgets every answer this test served and every request it received: the preload's
 *  `afterEach`. A held request or stream left unanswered stays unanswered. */
export function forgetServedAnswers(): void {
  served.length = 0;
  receivedLog.length = 0;
}

/** A default answer: an answer the server gives every test that served none on its route, and
 *  the requests it answers (`when`, all of them where it is left out). */
export interface DefaultAnswer extends HeldAnswer {
  readonly when?: (url: URL) => boolean;
}

function defaultAnswer<M extends Method, P extends PathsOf<M>>(
  method: M,
  route: P,
  body: Result<P, M>,
  when?: (url: URL) => boolean
): DefaultAnswer {
  return { body, method, route, status: defaultStatus(method, route), when };
}

/**
 * The routes the application shell reads on every rendered page, answered with the API's empty
 * shape so that a page under test renders its loaded-empty state rather than its error state. A
 * test that asserts one of these answers serves its own, or spies the `api` method that fetches
 * it, and such a test never reaches the server. Every other route is answered by the test that
 * needs it. `fake-server.test.ts` holds each of these to its route's contract.
 */
export const defaultAnswers: readonly DefaultAnswer[] = [
  // No identity, which is what a page with no `api.whoami` spy showed before MSW: the read failed
  // and the shell rendered signed out. This is Dispatch's own answer for a visitor it does not
  // know, status and code both.
  {
    body: { code: "NO_IDENTITY", error: "no identity" } satisfies ErrorBody,
    method: "get",
    route: "/auth/whoami",
    status: 401,
  },
  // Settings reads the scopes Dispatch says the signed-in person's own credential holds, and offers
  // the Set P0 box only where they name p0 (`features/settings/AgentTokensSection.tsx`), so every
  // test that renders Settings makes this read without being about scopes. The answer is the
  // server's own for a person at a browser, who holds every scope of a person's own credential,
  // p0 among them. A test about another answer - a build before p0, a read still out, a failed
  // read - answers this route itself.
  defaultAnswer("get", "/api/v2/me", {
    cut: null,
    kind: "user",
    person: "alice",
    project: null,
    project_scope: null,
    scopes: ["person", "approve", "p0"],
    service: null,
    session: null,
    sign_in_required: false,
  }),
  defaultAnswer("get", "/api/v2/agents", emptyPage),
  // The sidebar reads the project list wherever it is drawn - on a wide viewport with the sidebar
  // shown, or in the compact navigation drawer while it is open - with no `enabled` guard
  // (`features/sidebar/Sidebar.tsx:91`, drawn by `app.tsx:375`). The issue header reads the same
  // `projectsQuery` key for every root issue, to learn which design steps are gated
  // (`features/issue/IssueHeader.tsx:292`, `enabled: issue.parent === null`), and that is the
  // reader this answer exists for: without it, 36 rows of pages carrying the header fail on an
  // unanswered read, none of them about projects. `CreateIssueDialog`, `ProjectPage`, the
  // palette's project mode and three settings sections (`ArchitectureSourcesSection.tsx:52`,
  // `ProjectsSection.tsx:42`, `SettingsPage.tsx:75`) read it too. An empty list is a project with
  // no gate, which is what a page with no `api.listProjects` spy drew before, and every row that
  // asserts on project content spies that method above MSW.
  defaultAnswer("get", "/api/v2/projects", emptyPage),
  // The Settings page's daemon section reads every project's Legion daemon with no `enabled` guard
  // beyond the project being known (`useLegionDaemons`), so the read happens wherever that section
  // is drawn. `null` is a project that names no daemon, not a failure (`legionDaemonQuery`'s own
  // doc), and that is what the page drew before MSW: an empty daemon list. Every row that asserts
  // on a daemon spies `api.getLegionDaemon` above MSW and never reaches this.
  defaultAnswer("get", "/api/v2/projects/{key}/legion/daemon", null),
  defaultAnswer("get", "/api/v2/me/threads", { ...emptyPage, as_of: "2026-09-01T00:00:00Z" }),
  defaultAnswer("get", "/api/v2/credential-requests", emptyPage),
  // The person's marks, of every kind the page reads them by (`?kind=agent`, `?kind=issue`).
  defaultAnswer("get", "/api/v2/me/marks", emptyPage),
  // The base an upload names: before it posts a markdown file, the Upload control reads the
  // token of the document the owner already holds under that name, the owner's list at that slug
  // with its text (`features/artifacts/ArtifactUpload.tsx`'s `captureUploadBase`,
  // `api.ownerArtifactText`), so every page that can take a dropped or pasted `.md` reads it. The
  // owner holds no such document in a unit test's world, which is an empty page and what
  // `captureUploadBase` takes as no base, so the upload it sends is the one those pages asserted
  // before this read existed. A list read with no `slug` is no base read and is left to the test
  // that answers it. A test about the base spies `api.ownerArtifactText` and never reaches this.
  defaultAnswer("get", "/api/v2/issues/{key}/artifacts", emptyPage, (url) =>
    url.searchParams.has("slug")
  ),
  defaultAnswer("get", "/api/v2/projects/{key}/artifacts", emptyPage, (url) =>
    url.searchParams.has("slug")
  ),
  // The navigation rail reads the two fault counts on every page it is drawn on
  // (`features/sidebar/Sidebar.tsx`, `prioritySummaryQuery`), so every test that renders the
  // rail or the shell around it makes this read without being about priorities. The answer is
  // the server's own for a deployment that has written no priority: both counts zero and the
  // sentence that says why, which is the case where the rail draws no number at all. A test
  // that asserts on a count spies `api.listPriorities` above MSW.
  defaultAnswer("get", "/api/v2/priorities", {
    ...emptyPage,
    empty:
      "No priority is live now, so the list is empty. Write one, then say which work advances it.",
    priority_work_parked: { by_priority: {}, count: 0, issues: [] },
    work_under_no_priority: { by_project: {}, count: 0, issues: [] },
  }),
];

/** The route a request's path is an instance of, and its path parameters. */
interface Routed {
  params: Record<string, string>;
  route: string;
}

/** The route a request's path is an instance of: a route of a document, the GitHub proxy's, or
 *  one the list names; undefined for a path none of them holds. */
function routed(path: string): Routed | undefined {
  if (path.startsWith(githubPrefix)) {
    return { params: { path: path.slice(githubPrefix.length) }, route: GITHUB_PROXY_ROUTE };
  }
  const route = routeOf(path) ?? routesNoDocumentHolds.find((entry) => entry.route === path)?.route;
  if (route === undefined) return undefined;
  const given = path.split("/");
  const params: Record<string, string> = {};
  for (const [index, segment] of route.split("/").entries()) {
    if (segment.startsWith("{") && segment.endsWith("}")) {
      params[segment.slice(1, -1)] = decodeURIComponent(given[index] ?? "");
    }
  }
  return { params, route };
}

/** The answer the server gives a request: the first answer served once that takes it, else the
 *  last served answer that takes it, else the first default answer that does. */
function answerOf(
  method: string,
  url: URL,
  found: Routed | undefined,
  query: RequestLine["query"]
): Served | undefined {
  const line: RequestLine = { params: found?.params ?? {}, query };
  const fits = (entry: Served) =>
    entry.method === method &&
    entry.matches(url.pathname, found?.route) &&
    (entry.when?.(line) ?? true);
  const once = served.findIndex((entry) => entry.once && fits(entry));
  if (once !== -1) return served.splice(once, 1)[0];
  for (let index = served.length - 1; index >= 0; index -= 1) {
    const entry = served[index];
    if (entry !== undefined && !entry.once && fits(entry)) return entry;
  }
  const fallback = defaultAnswers.find(
    (row) => row.method === method && row.route === found?.route && (row.when?.(url) ?? true)
  );
  if (fallback === undefined) return undefined;
  return { matches: () => true, method, once: false, respond: () => sent(fallback) };
}

/** A request's body, read by its content type (`ReceivedRequest`). */
async function bodyOf(request: Request, contentType: string): Promise<unknown> {
  if (request.method === "GET" || request.method === "HEAD") return undefined;
  const copy = request.clone();
  const type = (contentType.split(";")[0] ?? "").trim().toLowerCase();
  if (type === "multipart/form-data") {
    const fields: Record<string, unknown> = {};
    for (const [name, value] of await copy.formData()) {
      const field =
        typeof value === "string"
          ? value
          : { name: value.name, size: value.size, type: value.type };
      const held = fields[name];
      fields[name] = held === undefined ? field : [...(Array.isArray(held) ? held : [held]), field];
    }
    return fields;
  }
  const bytes = await copy.arrayBuffer();
  if (bytes.byteLength === 0) return undefined;
  const text = new TextDecoder().decode(bytes);
  if (type === "application/json" || type.endsWith("+json")) {
    try {
      return JSON.parse(text);
    } catch {
      return text;
    }
  }
  if (type === "" || type.startsWith("text/") || type === "application/x-www-form-urlencoded") {
    return text;
  }
  return { size: bytes.byteLength };
}

/** The answer chosen for each request the server takes, with its route and when it came: chosen
 *  as MSW asks whether the server takes the request, and given as it asks for the answer. */
const taken = new WeakMap<
  Request,
  {
    answer: Served;
    at: number;
    found: Routed | undefined;
    query: RequestLine["query"];
    url: URL;
  }
>();

/** The server itself: the one handler every test keeps (`network.ts`'s `installFakeServer`). It
 *  takes only a request it holds an answer for: a handler MSW matches performs a request it
 *  answers nothing for for real, where one it does not match goes on to the network's report of
 *  a request nothing answered. */
const fakeServer = http.all(
  ({ request }) => {
    const url = new URL(request.url);
    const pageOrigin = window.location.origin;
    if (url.origin !== TEST_ORIGIN && (pageOrigin === "null" || url.origin !== pageOrigin)) {
      return false;
    }
    const found = routed(url.pathname);
    const query: Record<string, string | string[]> = {};
    for (const name of new Set(url.searchParams.keys())) {
      const values = url.searchParams.getAll(name);
      query[name] = values.length === 1 ? (values[0] ?? "") : values;
    }
    const answer = answerOf(request.method.toLowerCase(), url, found, query);
    if (answer === undefined) return false;
    taken.set(request, { answer, at: Date.now(), found, query, url });
    return true;
  },
  async ({ request }) => {
    const chosen = taken.get(request);
    if (chosen === undefined) {
      throw new Error(`the fake server took ${request.method} ${request.url} with no answer`);
    }
    const { answer, at, found, query, url } = chosen;
    const headers: Record<string, string> = {};
    for (const [name, value] of request.headers) headers[name.toLowerCase()] = value;
    const arrived: ReceivedRequest = {
      at,
      body: await bodyOf(request, headers["content-type"] ?? ""),
      headers,
      idempotencyKey: headers["idempotency-key"],
      method: request.method.toUpperCase(),
      params: found?.params ?? {},
      path: url.pathname,
      query,
      route: found?.route ?? url.pathname,
    };
    receivedLog.push(arrived);
    return answer.respond(arrived, request);
  }
);

installFakeServer(fakeServer);

/** What a builder makes: its route's answer, from overrides of its default value. It carries its
 *  method, route and status, so `fake-server.test.ts` checks its default value against the
 *  route's contract, `path`, the GitHub path a GitHub proxy answer is read for, and `member`,
 *  the member of the route's schema a member builder's value is. */
export interface AnswerBuilder<M extends Method, P extends string, T> {
  (overrides?: Partial<T>): T;
  readonly member?: string;
  readonly method: M;
  readonly path?: string;
  readonly route: P;
  readonly status: number;
}

/** A builder of `route`'s success answer, whose default value is `defaults`. */
export function answerBuilder<M extends Method, P extends ServedRoute<M>>(
  method: M,
  route: P,
  defaults: AnswerOf<M, P>
): AnswerBuilder<M, P, AnswerOf<M, P>> {
  // A builder's route answers a JSON object, whose members its overrides replace.
  const members = defaults as Record<string, unknown>;
  const build = (overrides?: Partial<AnswerOf<M, P>>) =>
    ({ ...members, ...overrides }) as AnswerOf<M, P>;
  return Object.assign(build, { method, route, status: defaultStatus(method, route) });
}

/** A builder of one member of `route`'s success answer, whose default value is `defaults`:
 *  `member` is the schema keywords that lead to it (`memberPointer` in `contract.ts`), as
 *  `properties/items/items/properties/steps/items` leads to one run of a page of step tasks. Its
 *  type is the one `defaults` is declared with, which no generated type of a member gives, so
 *  `fake-server.test.ts` holds its default value to that member's schema. */
export function memberAnswerBuilder<M extends Method, P extends PathsOf<M>, T extends object>(
  method: M,
  route: P,
  member: string,
  defaults: T
): AnswerBuilder<M, P, T> {
  const build = (overrides?: Partial<T>): T => ({ ...defaults, ...overrides });
  return Object.assign(build, { member, method, route, status: defaultStatus(method, route) });
}

/** A builder of the GitHub proxy's answer to a read of `path`, whose default value is
 *  `defaults`: what GitHub answers, as far as the dashboard reads it. */
export function gitHubAnswerBuilder<T extends object>(
  path: string,
  defaults: T
): AnswerBuilder<"get", typeof GITHUB_PROXY_ROUTE, T> {
  const build = (overrides?: Partial<T>): T => ({ ...defaults, ...overrides });
  return Object.assign(build, {
    method: "get" as const,
    path,
    route: GITHUB_PROXY_ROUTE,
    status: 200,
  });
}

/** An answer of a `/api/v1` route the server holds by name. */
export interface NamedAnswer<M extends Method, P extends string, B> {
  readonly body: B;
  readonly method: M;
  readonly route: P;
  readonly status: number;
}

/** A named answer of a `/api/v1` route: `body` at `status`. */
export function namedV1Answer<M extends Method, P extends V1PathsOf<M>>(
  method: M,
  route: P,
  status: number,
  body: V1AnswerOf<M, P>
): NamedAnswer<M, P, V1AnswerOf<M, P>> {
  return { body, method, route, status };
}

function isMethod(method: unknown): method is Method {
  return (
    method === "get" ||
    method === "post" ||
    method === "put" ||
    method === "patch" ||
    method === "delete"
  );
}

/** The answer an export of a `fake-answers/` module holds, for the check of every answer the
 *  server holds: a builder's default value, or a named answer's body; undefined for an export
 *  that is neither, which no check can read. */
export function heldAnswerOf(value: unknown): HeldAnswer | undefined {
  if (typeof value === "function") return heldOf(value, () => value());
  if (typeof value !== "object" || value === null || !("body" in value)) return undefined;
  return heldOf(value, () => value.body);
}

function heldOf(value: object, body: () => unknown): HeldAnswer | undefined {
  if (!("method" in value) || !("route" in value) || !("status" in value)) return undefined;
  const { method, route, status } = value;
  if (!isMethod(method) || typeof route !== "string" || typeof status !== "number") {
    return undefined;
  }
  const path = "path" in value && typeof value.path === "string" ? value.path : undefined;
  const member = "member" in value && typeof value.member === "string" ? value.member : undefined;
  return { body: body(), member, method, path, route, status };
}
