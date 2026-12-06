import { AGENT_STREAM_LIMITS, DISPATCH_ASKS_HEADER } from "@legion/contracts";
import type {
  DeclineAskStateInput,
  paths,
  ResolveAskStateInput,
  RetractResultStateInput,
} from "@legion/contracts/dispatch-api-v2";
import type { Cookie } from "@playwright/test";
import {
  type Answer,
  type Body,
  type Op,
  type PathParams,
  type PathsOf,
  type Query,
  type QueryParams,
  type RequestBody,
  type Result,
  repoParams,
  routeUrl,
} from "../web/src/api/paths";
import {
  type Actor,
  type AgentMarkV2Input,
  type AnswerAskStateInput,
  type ArtifactText,
  type AskWithThread,
  type DispatchEvent,
  type GatedStep,
  type HandoffV2,
  type InboxRow,
  ISSUE_DETAILS,
  type IssueDetails,
  type IssueMarkV2Input,
  type MarkV2,
} from "../web/src/api/types";
import {
  actKey,
  byId,
  byMark,
  type DrawnRow,
  type InstantRead,
  type ItemOf,
  keyedBy,
  type ListPattern,
  type PageAt,
  type PageRead,
  type PageRefusal,
  pageReadOf,
  questionKey,
  readRefusal,
  readWhole,
  refusedPage,
  type WholeList,
  type WholeListAt,
  type WholeListHow,
  type WholeListReadAs,
  type WholePage,
} from "../web/src/api/whole-list";
import { harnessPorts } from "./harness-ports";
import { type DispatchProcess, pinnedTo } from "./harness-processes";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { DRIVER_INSTANT_READS } from "./whole-list-census";

/** The Dispatch server a process of `env`'s stack addresses: the deployed server `env` names,
 *  else the harness server of that stack, whose port e2e/global-setup.ts writes into the
 *  environment of every worker before the worker imports this module (e2e/harness-ports.ts).
 *  `e2e/global-setup.ts` resolves another stack's the same way this one resolves its own. */
export function baseUrlOf(env: NodeJS.ProcessEnv = process.env): string {
  return env.PLAYWRIGHT_BASE_URL || `http://127.0.0.1:${harnessPorts(env).dispatch.port}`;
}

export const baseUrl = baseUrlOf();
/** The origin the server compares every cookie-authenticated write against (enforceCookieOrigin). */
export const dashboardOrigin = new URL(baseUrl).origin;
// A deployed server has its own agent token; the local harness pins `e2e-token` in
// e2e/run-server.sh, so an E2E_AGENT_TOKEN left in the shell from a deployed run would only
// make every bearer-seeded call 401 against it.
export const e2eAgentToken = process.env.PLAYWRIGHT_BASE_URL
  ? (process.env.E2E_AGENT_TOKEN ?? "e2e-token")
  : "e2e-token";
const seedActor: Actor = { kind: "session", id: "e2e-seed" };

interface ApiOptions {
  actor?: Actor;
  as?: "agent" | "user";
  /** The Dispatch server the call goes to; this module's `baseUrl`, the stack of the process
   *  that imported it, when absent. Only e2e/global-setup.ts names another: it checks every
   *  stack. */
  baseUrl?: string;
  /** The `Idempotency-Key` header the write carries, naming one intent: a repeat under it is
   *  answered what the first was answered. None when absent, which Dispatch handles unkeyed. */
  idempotencyKey?: string;
  login?: string;
  /** The bearer an `as: "agent"` call sends; the shared `e2eAgentToken` when absent. */
  token?: string;
  /** In two-process mode, the process the round-robin proxy sends the call to; absent, whichever
   *  takes its turn (e2e/round-robin-proxy.ts). */
  process?: DispatchProcess;
  /** Headers the call sends beside the harness's own: a text read's `Dispatch-Asks`
   *  (`asTheDashboardReadsIt`). */
  headers?: Readonly<Record<string, string>>;
}

/** The name of the session cookie the server issues at sign-in, dev or GitHub. */
export const sessionCookieName = "dsession";

/** The server's dev sign-in route for `login`, relative to the dashboard origin; it answers a
 *  sign-in with a 302 that sets the session cookie. */
export function devSignInPath(login: string): string {
  return `/auth/_dev/signin?login=${encodeURIComponent(login)}`;
}

/** The whole `Set-Cookie` the server set the session cookie with, or undefined when it set
 *  none. */
function sessionSetCookie(response: Response): string | undefined {
  return response.headers
    .getSetCookie()
    .find((header) => header.startsWith(`${sessionCookieName}=`));
}

/** The `name=value` of the session cookie `response` sets, or undefined when it sets none. */
export function sessionCookieFrom(response: Response): string | undefined {
  return sessionSetCookie(response)?.split(";")[0];
}

/** The SameSite values a `Set-Cookie` carries, by their lowercased spelling, as Playwright spells
 *  them. */
const sameSiteValues: Record<string, Cookie["sameSite"]> = {
  lax: "Lax",
  none: "None",
  strict: "Strict",
};

/** The session cookie `response` sets, as `BrowserContext.addCookies` takes one, or undefined
 *  when it sets none: the attributes the server itself set, never invented ones. The session
 *  cookie is `HttpOnly`, `Path=/`, `SameSite=Strict`, `Max-Age=2592000`, and `Secure` only where
 *  the server is not under DISPATCH_INSECURE_COOKIE (auth.IssueSessionCookie). It names no
 *  `Domain`, which makes it host-only: the host of `from`, the URL that set it, is then its
 *  domain. Playwright dates a cookie in whole seconds, and -1 is one that lasts the context's
 *  life, which a header with no `Max-Age` gets. */
function sessionCookieOf(response: Response, from: URL): Cookie | undefined {
  const setCookie = sessionSetCookie(response);
  if (setCookie === undefined) {
    return undefined;
  }
  const [pair, ...attributes] = setCookie.split(";");
  const assigned = pair.indexOf("=");
  const cookie: Cookie = {
    domain: from.hostname,
    expires: -1,
    httpOnly: false,
    name: pair.slice(0, assigned),
    path: "/",
    sameSite: "Lax",
    secure: false,
    value: pair.slice(assigned + 1),
  };
  for (const attribute of attributes) {
    const equals = attribute.indexOf("=");
    const name = (equals === -1 ? attribute : attribute.slice(0, equals)).trim().toLowerCase();
    const value = equals === -1 ? "" : attribute.slice(equals + 1).trim();
    if (name === "domain") cookie.domain = value;
    else if (name === "path") cookie.path = value;
    else if (name === "max-age") cookie.expires = Math.floor(Date.now() / 1000) + Number(value);
    else if (name === "httponly") cookie.httpOnly = true;
    else if (name === "secure") cookie.secure = true;
    else if (name === "samesite") cookie.sameSite = sameSiteValues[value.toLowerCase()] ?? "Lax";
  }
  return cookie;
}

export function devSignInError(login: string, status: number, responseText: string): Error {
  return new Error(`dev sign-in as ${login} failed: ${status} ${responseText}`);
}

/** The people the reset re-creates, each with a `user_sessions` row at generation 0
 *  (`resetDatabaseOnce`, e2e/seed.ts): the only logins whose session cookie outlives a reset. */
export const resetLogins: readonly string[] = ["alice", "bob"];

/** One cached session cookie, of one login signed in at one process. */
interface CachedSession {
  cookie: Promise<Cookie>;
  /** The login the cookie signs in as. The cache is keyed by login and process asked, so a key
   *  is not a login. */
  login: string;
  /** Whether the cookie names generation 0, which is where the reset puts `user_sessions` back
   *  (e2e/seed.ts). A cookie minted after a sign-out names a later generation, and the server
   *  admits only the login's current one (identity.CookieIdentity.Login), so the reset would
   *  leave such a cookie refused rather than usable. */
  atGenerationZero: boolean;
}

const sessionCookies = new Map<string, CachedSession>();

/** The session cookie the server issues `login` at its dev sign-in route, minted once per
 *  spelling of a login and process asked, and kept until something revokes it: the generation
 *  the cookie names lives in `user_sessions`, which `resetDatabase` empties and refills for
 *  `resetLogins` alone (it calls `forgetSessions`), and a browser context's Sign out as the same
 *  login advances it. With `target` set the sign-in is pinned to that process, so every request
 *  a pinned call makes, its sign-in included, is served by the process it names. A sign-in that
 *  fails, by its answer or by the request itself, is not kept, so the next call asks again. */
export function sessionCookie(login: string, target?: DispatchProcess): Promise<Cookie> {
  const key = `${target ?? ""} ${login}`;
  const cached = sessionCookies.get(key);
  if (cached !== undefined) {
    return cached.cookie;
  }
  const mint = new URL(devSignInPath(login), baseUrl);
  const session: CachedSession = {
    atGenerationZero: false,
    cookie: fetch(mint, {
      headers: target === undefined ? {} : pinnedTo(target),
      redirect: "manual",
    }).then(async (response) => {
      const cookie = sessionCookieOf(response, mint);
      if (response.status !== 302 || cookie === undefined) {
        throw devSignInError(login, response.status, await response.text());
      }
      // The cookie's value is `2.<base64url email>.<generation>.<expiry>.<mac>`
      // (auth.sessionPayload), whose generation strconv.FormatInt writes, so "0" is the only
      // spelling of the generation the reset puts back.
      session.atGenerationZero = cookie.value.split(".")[2] === "0";
      return cookie;
    }),
    login,
  };
  sessionCookies.set(key, session);
  session.cookie.catch(() => {
    if (sessionCookies.get(key) === session) {
      sessionCookies.delete(key);
    }
  });
  return session.cookie;
}

/** The logins a browser context has signed in as since the last reset by carrying the cached
 *  cookie rather than minting one (`signIn`, e2e/users.ts). */
const reusedSignIns = new Set<string>();

/** The cookie a context signing in as `login` can carry instead of minting one, or undefined when
 *  that sign-in must mint, which is the sign-in every row paid before this cache.
 *
 *  Only a `resetLogins` login reuses: the reset re-creates no other person, so no other login's
 *  cookie outlives it. Only the first sign-in of that login since the reset reuses: a row that
 *  signs the same login in twice has almost always signed it out in between, which advances the
 *  login's generation, and the cached cookie, which names the generation before it, would then be
 *  refused. */
export function reusableSessionCookie(login: string): Promise<Cookie> | undefined {
  if (!resetLogins.includes(login) || reusedSignIns.has(login)) {
    return undefined;
  }
  reusedSignIns.add(login);
  return sessionCookie(login);
}

/** Forgets the cached session cookies the reset leaves unusable, and the sign-ins it undoes;
 *  `resetDatabase` calls it after emptying the tables.
 *
 *  The cookies of `resetLogins`, alice and bob, are kept: the reset re-inserts their people rows
 *  and their `user_sessions` rows at generation 0 (e2e/seed.ts), the generation a cookie minted
 *  after the previous reset names, so those two cookies authenticate again and the next row pays
 *  no sign-in for them. Every other login's cookie is forgotten, since the reset re-creates no
 *  other person, and so is a kept login's cookie minted at a later generation, which a sign-out
 *  in the row just ended leaves behind. A kept cookie carries no state of its row into the next
 *  one: it names a login and a generation, both of which the emptied database holds again. */
export function forgetSessions(): void {
  for (const [key, session] of sessionCookies) {
    if (!resetLogins.includes(session.login) || !session.atGenerationZero) {
      sessionCookies.delete(key);
    }
  }
  reusedSignIns.clear();
}

/** Headers that make a plain fetch act as `login`: the session cookie (signed by `target` when it
 *  is given), and the dashboard origin the server requires on every cookie-authenticated write
 *  (enforceCookieOrigin admits a write whose `Origin` is the dashboard's). */
export async function userHeaders(
  login = "alice",
  target?: DispatchProcess
): Promise<Record<string, string>> {
  const cookie = await sessionCookie(login, target);
  return { Cookie: `${cookie.name}=${cookie.value}`, Origin: dashboardOrigin };
}

/** One request to the Dispatch server, as the harness half sends it (sign-in or bearer, `Origin`,
 *  `Idempotency-Key`, process pinning), answered with the response whatever its status. */
export async function fetchResponse(
  path: string,
  method: string,
  body?: object,
  options: ApiOptions = {}
): Promise<Response> {
  const as = options.as ?? "user";
  const headers: Record<string, string> = { "Content-Type": "application/json" };
  const payload =
    body === undefined
      ? undefined
      : as === "agent"
        ? { ...body, actor: options.actor ?? seedActor }
        : body;

  if (as === "agent") {
    headers.Authorization = `Bearer ${options.token ?? e2eAgentToken}`;
  } else {
    Object.assign(headers, await userHeaders(options.login, options.process));
  }
  if (options.idempotencyKey !== undefined) {
    headers["Idempotency-Key"] = options.idempotencyKey;
  }
  if (options.process !== undefined) Object.assign(headers, pinnedTo(options.process));
  if (options.headers !== undefined) Object.assign(headers, options.headers);

  return fetch(new URL(path, options.baseUrl ?? baseUrl), {
    body: payload === undefined ? undefined : JSON.stringify(payload),
    headers,
    method,
  });
}

async function request<T>(
  path: string,
  method: string,
  body?: object,
  options: ApiOptions = {}
): Promise<T> {
  const response = await fetchResponse(path, method, body, options);

  if (!response.ok) {
    throw new Error(`${method} ${path} failed: ${response.status} ${await response.text()}`);
  }

  return (response.status === 204 ? undefined : await response.json()) as T;
}

// Every wrapper below names its route's own path pattern, and reads that route's path
// parameters, its query parameters, its request body and its answer from the generated document
// (`paths`, rendered from the Go route table): nothing here spells a shape of its own. A route
// the document no longer holds, a renamed path parameter and a changed query parameter are then
// errors at the wrapper, and a changed response body an error at the row that reads it. The
// helpers that read the document are the dashboard client's own (web/src/api/paths.ts), so the
// two clients cannot drift apart.

/** One call's own arguments. A route with no path parameter takes no `params`, and one the
 *  document gives no request body takes no `body`; `& object` keeps each an object type, which
 *  is what `request` takes. */
type CallArgs<P extends keyof paths, M extends string> = {
  body?: RequestBody<Op<P, M>> & object;
  query?: QueryParams<Op<P, M>> & object;
} & ([keyof PathParams<Op<P, M>>] extends [never]
  ? { params?: Record<never, never> }
  : { params: PathParams<Op<P, M>> & object });

/** The one place a route's path pattern becomes a request: `request` sends it, with the harness
 *  half's sign-in, bearer, `Origin`, `Idempotency-Key` and process pinning. */
function send<T>(
  pattern: string,
  method: string,
  args: { body?: object; params?: object; query?: object },
  options: ApiOptions
): Promise<T> {
  return request<T>(
    routeUrl(pattern, args.params ?? {}, args.query ?? {}),
    method,
    args.body,
    options
  );
}

function get<P extends PathsOf<"get">>(
  pattern: P,
  args: CallArgs<P, "get">,
  options: ApiOptions = {}
): Promise<Result<P, "get">> {
  return send(pattern, "GET", args, options);
}

function post<P extends PathsOf<"post">>(
  pattern: P,
  args: CallArgs<P, "post">,
  options: ApiOptions = {}
): Promise<Result<P, "post">> {
  return send(pattern, "POST", args, options);
}

function put<P extends PathsOf<"put">>(
  pattern: P,
  args: CallArgs<P, "put">,
  options: ApiOptions = {}
): Promise<Result<P, "put">> {
  return send(pattern, "PUT", args, options);
}

function patch<P extends PathsOf<"patch">>(
  pattern: P,
  args: CallArgs<P, "patch">,
  options: ApiOptions = {}
): Promise<Result<P, "patch">> {
  return send(pattern, "PATCH", args, options);
}

function del<P extends PathsOf<"delete">>(
  pattern: P,
  args: CallArgs<P, "delete">,
  options: ApiOptions = {}
): Promise<Result<P, "delete">> {
  return send(pattern, "DELETE", args, options);
}

/** One comment as `listComments` and `listArtifactComments` answer it: the document's row with,
 *  of the members a cut can leave out, those the callers read (`DRIVER_INSTANT_READS`). */
export type ListedComment = DrawnRow<
  (typeof DRIVER_INSTANT_READS)["listComments"]["route"],
  (typeof DRIVER_INSTANT_READS)["listComments"]["drawn"][number]
>;

/** One ask as `listIssueAsks` answers it: the document's row with, of the members a cut can leave
 *  out, those the callers read (`DRIVER_INSTANT_READS`). */
export type ListedAsk = DrawnRow<
  (typeof DRIVER_INSTANT_READS)["listIssueAsks"]["route"],
  (typeof DRIVER_INSTANT_READS)["listIssueAsks"]["drawn"][number]
>;

/** One artifact as `listIssueArtifacts` and `listProjectArtifacts` answer it: the document's row
 *  (`DRIVER_INSTANT_READS`), of whose members a cut leaves out none that a caller reads. */
export type ListedArtifact = DrawnRow<
  (typeof DRIVER_INSTANT_READS)["listProjectArtifacts"]["route"],
  (typeof DRIVER_INSTANT_READS)["listProjectArtifacts"]["drawn"][number]
>;

/** One handoff as `listHandoffs` answers it: the document's row (`HandoffV2`) with the `body` that
 *  the route answers only as `include=body` asks for it. */
export type HandoffWithBody = HandoffV2 & { readonly body: string };

/** One page of a list route, read as `readWhole` asks for it (`PageAt`): the page, the instant its
 *  answer names in `Dispatch-As-Of` and the members it names in `Dispatch-As-Of-Absent`; or that
 *  the route refused the page's `as_of` or `after` (`refusedPage`). */
function pageReader<Row>(
  pattern: ListPattern,
  args: { params?: object; query?: object },
  options: ApiOptions
) {
  return async (at: PageAt): Promise<PageRead<WholePage<Row>>> => {
    const path = routeUrl(pattern, args.params ?? {}, { ...args.query, ...at });
    const response = await fetchResponse(path, "GET", undefined, options);
    if (!response.ok) {
      const refusal = await response.text();
      const refused = refusedPage(at, refusalOf(response.status, refusal));
      if (refused !== undefined) return refused;
      throw new Error(`GET ${path} failed: ${response.status} ${refusal}`);
    }
    return pageReadOf(response.headers, (await response.json()) as WholePage<Row>);
  };
}

/** Every row of a list route, read as the dashboard reads one (`readWhole`,
 *  web/src/api/whole-list.ts, which the dashboard's `readWholeList` reads through too): each page
 *  asks for no `limit`, so it is the route's own default, and the next starts where the rows read
 *  so far end (`offset`), until the rows read are the `total` the route counts or a page comes
 *  back short of its limit. `how` says how the list is kept while it is read - by key, by
 *  position or as it comes (`WholeListReadAs`) - which a row of a browser test needs for a list
 *  that its own page, or a stand-in it started, can write while this reads; a list a cut serves
 *  is read at one instant (`getWholeListAt`). Answers the first page's members beside the rows,
 *  with every page's rows in the route's own order. */
async function getWholeList<P extends ListPattern>(
  pattern: P,
  args: CallArgs<P, "get">,
  how: WholeListReadAs<P>,
  options: ApiOptions = {}
): Promise<WholeList<P>> {
  type Row = ItemOf<P>;
  const { first, items } = await readWhole<Row, WholePage<Row>>(
    pageReader<Row>(pattern, args, options),
    how as WholeListHow<Row>
  );
  return { ...(first as object), items } as WholeList<P>;
}

/** Every row of a list route a cut serves, read at one instant as the dashboard reads one
 *  (`readWholeListAt`, web/src/api/client.ts): the first page at the present, every later page at
 *  the instant its answer names. `entry` is the read's census entry (`DRIVER_INSTANT_READS`): the
 *  route and the members of its rows the callers draw. A later page that leaves out one of them,
 *  or whose `as_of` the route refuses, makes the read begin again at the present; a page that
 *  leaves out only others is kept. */
async function getWholeListAt<E extends InstantRead>(
  entry: E,
  args: CallArgs<E["route"], "get">,
  key: (row: DrawnRow<E["route"], E["drawn"][number]>) => string,
  options: ApiOptions = {}
): Promise<WholeListAt<E>> {
  type Row = DrawnRow<E["route"], E["drawn"][number]>;
  const { first, items } = await readWhole<Row, WholePage<Row>>(
    pageReader<Row>(entry.route, args, options),
    { drawn: entry.drawn, how: "instant", key }
  );
  return { ...(first as object), items } as WholeListAt<E>;
}

/** What an error answer says of its refusal (`PageRefusal`): its status, and the `code` and the
 *  `key` of its JSON body (`readRefusal`), each undefined where the body is not JSON or names
 *  none. */
export function refusalOf(status: number, body: string): PageRefusal {
  let named: unknown;
  try {
    named = JSON.parse(body);
  } catch {
    // A body that is not JSON names no code and no key.
  }
  return readRefusal(status, named);
}

export function createProject(input: Body<"/api/v2/projects", "post">, options: ApiOptions = {}) {
  return post("/api/v2/projects", { body: input }, options);
}

/** `PATCH /api/v2/projects/{key}` with `gated_steps`: the design-gate steps the Legion deployment
 *  that serves `project` gates, in the order it gates them, published as that deployment's daemon
 *  publishes them - over the agent bearer, naming its session in `actor`, since the list is the
 *  daemon's own configuration rather than a choice a person makes. The empty list is a
 *  deployment that gates nothing. Answers the project as the write left it. */
export function setGatedSteps(
  project: string,
  steps: GatedStep[],
  options: ApiOptions = { as: "agent" }
) {
  return patch(
    "/api/v2/projects/{key}",
    { body: { gated_steps: steps }, params: { key: project } },
    options
  );
}

/** `PATCH /api/v2/projects/{key}` with `default_repository`: sets `project`'s default repository
 *  (`owner/name`), as the Settings page's Projects table does, or clears it with `null`. An issue
 *  of the project resolves to it when neither the issue nor an issue above it names a repository.
 *  The call is a person's by default; the route refuses a project-scoped credential. */
export function putProjectDefaultRepository(
  project: string,
  repo: string | null,
  options: ApiOptions = {}
) {
  return patch(
    "/api/v2/projects/{key}",
    { body: { default_repository: repo }, params: { key: project } },
    options
  );
}

/** Mints a personal agent token for `login`; the returned bearer acts for that human. */
export async function mintAgentToken(name: string, login: string): Promise<string> {
  const minted = await post("/api/v2/me/agent-tokens", { body: { name } }, { login });
  return minted.token;
}

/** One issue with every member its read can include - its open asks, its children, its
 *  progress, its design gates, where its route reaches and how many items cite it - as the issue
 *  page reads it. The route answers each only as `include` asks for it, so this read names the
 *  answer they make present (`IssueDetails`). */
export async function getIssue(key: string, options: ApiOptions = {}): Promise<IssueDetails> {
  return (await get(
    "/api/v2/issues/{key}",
    { params: { key }, query: { include: [...ISSUE_DETAILS] } },
    options
  )) as IssueDetails;
}

/** `GET /api/v2/issues/{key}/decisions`, every page: the issue's Decisions read, whose `entries`
 *  are its decision nodes - each `decision` block, and each ask of the issue with its answer
 *  state - as the Decisions tab reads them, beside its decision records, each with whether it
 *  waits for the reader's review and the Keep a person recorded. A record is kept by its `ref`,
 *  the dispatch:// address of its node: two records can share a `block_id` (a decision of each
 *  of two documents, or two answered asks of the issue itself, which name none). */
export function getIssueDecisions(key: string, options: ApiOptions = {}) {
  return getWholeList(
    "/api/v2/issues/{key}/decisions",
    { params: { key } },
    keyedBy("ref"),
    options
  );
}

/** `GET /api/v2/issues/{key}?include=legion`: the issue's Legion state as the sampler recorded
 *  the daemon of its project, which Dashboard's track and agents part draw from. The route
 *  answers the member only as `include` asks for it. */
export async function getIssueLegion(key: string, options: ApiOptions = {}) {
  const issue = await get(
    "/api/v2/issues/{key}",
    { params: { key }, query: { include: ["legion"] } },
    options
  );
  if (issue.legion === undefined) {
    throw new Error(`GET /api/v2/issues/${key}?include=legion answered no legion member`);
  }
  return issue.legion;
}

/** `GET /api/v2/issues/{key}/events`: the issue's events in the server's order, every page of
 *  them; a query that names a `limit` or an `offset` reads that one page.
 *
 *  The rows are typed `DispatchEvent[]`, not the document's `Event[]`: Go's `model.Event.Payload`
 *  is bytes, so the document carries `payload` as `unknown` and cannot say which payload each
 *  `type` brings, while `DispatchEvent` is exactly that union. The route, its path parameter and
 *  its query parameters are still the document's. */
export async function getIssueEvents(
  key: string,
  page: Query<"/api/v2/issues/{key}/events", "get"> = {},
  options: ApiOptions = {}
): Promise<DispatchEvent[]> {
  const args = { params: { key }, query: page };
  const read =
    page.limit === undefined && page.offset === undefined
      ? await getWholeListAt(
          DRIVER_INSTANT_READS.getIssueEvents,
          args,
          ({ id }) => String(id),
          options
        )
      : await get("/api/v2/issues/{key}/events", args, options);
  return (read.items ?? []) as unknown as DispatchEvent[];
}

/** `PATCH /api/v2/issues/{key}` with none of its status-change options: the issue as the write
 *  left it, with the server's advice. The route answers a write that names one of them
 *  (`include_children`, `unlink_children`, `include_parent`, `dry_run`) with its plan instead,
 *  which `changeIssueStatus` asks for. */
export async function patchIssue(
  key: string,
  input: Omit<
    Body<"/api/v2/issues/{key}", "patch">,
    "dry_run" | "include_children" | "include_parent" | "unlink_children"
  >,
  options: ApiOptions = {}
) {
  const answer = await patch("/api/v2/issues/{key}", { body: input, params: { key } }, options);
  if (!("key" in answer)) {
    throw new Error(`PATCH /api/v2/issues/${key} answered a status change's plan, not the issue`);
  }
  return answer;
}

/** `PATCH /api/v2/issues/{key}` with a status-change option: the issue's status, with what
 *  happens to the open issues under it or the issues above it (`include_children`,
 *  `unlink_children`, `include_parent`) so that each parent's status stays in line with its
 *  children's. With `dry_run` it writes nothing and answers what the call would change. The
 *  answer is the plan `{changed, issue}`; a body that names no such option is `patchIssue`'s. */
export async function changeIssueStatus(
  key: string,
  input: Body<"/api/v2/issues/{key}", "patch">,
  options: ApiOptions = {}
) {
  const answer = await patch("/api/v2/issues/{key}", { body: input, params: { key } }, options);
  if (!("changed" in answer)) {
    throw new Error(`PATCH /api/v2/issues/${key} answered the issue, not a status change's plan`);
  }
  return answer;
}

/** `POST /api/v2/issues/{key}/results`: one result of one check, recorded on `issue`, which
 *  need not be the issue whose Verification document holds the check. The answer carries the
 *  stored result and the pull-request body line it implies. The role stored is the one the
 *  recording session, `options.actor`, holds on `issue` (`putIssueRoleHolders`), and "" for a
 *  session that holds none, whatever role `input` names. */
export function recordCheckResult(
  issue: string,
  input: Body<"/api/v2/issues/{key}/results", "post">,
  options: ApiOptions = { as: "agent" }
) {
  return post("/api/v2/issues/{key}/results", { body: input, params: { key: issue } }, options);
}

/** `PUT /api/v2/results/{id}/state` to `retracted`: one recorded result marked wrong, with the
 *  reason it is wrong. The result is neither updated nor deleted, and the retraction is a record
 *  of its own. The seeded agent is the session that recorded the result, which is one of the
 *  three callers the route admits. */
export function retractCheckResult(
  id: string,
  input: Omit<RetractResultStateInput, "state">,
  options: ApiOptions = { as: "agent" }
) {
  return put(
    "/api/v2/results/{id}/state",
    { body: { ...input, state: "retracted" }, params: { id } },
    options
  );
}

/** `GET /api/v2/issues/{key}/checks`, every page: the checks of the issue's Verification
 *  document in document order, each with the results recorded against it. */
export function getIssueResults(issue: string, options: ApiOptions = {}) {
  return getWholeList(
    "/api/v2/issues/{key}/checks",
    { params: { key: issue } },
    { how: "by key", key: ({ ref }) => ref },
    options
  );
}

/** `POST /api/v2/_test/settings/new-issue`: what the bar files a person's unmatched typed words
 *  as, in place of what the server's environment set. Test-only endpoint (mounted when
 *  DISPATCH_TEST_HOOKS=1, see run-server.sh); the server starts with both unset, and no
 *  deployment setting can change while it runs. */
export function setNewIssueSettings(
  input: Body<"/api/v2/_test/settings/new-issue", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/_test/settings/new-issue", { body: input }, options);
}

/** `GET /api/v2/issues/{key}/coverage`: what each requirement of the issue's spec lacks. */
export function getIssueCoverage(issue: string, options: ApiOptions = {}) {
  return get("/api/v2/issues/{key}/coverage", { params: { key: issue } }, options);
}

/** The project's issues in the server's order, lifecycle status then rank, every page of them. */
export async function listIssues(project: string, options: ApiOptions = {}) {
  return (
    await getWholeList(
      "/api/v2/issues",
      { query: { project: [project] } },
      { how: "by key", key: ({ key }) => key },
      options
    )
  ).items;
}

// The five priority routes. A priority belongs to no project, so each of these reads or writes
// the whole deployment's one order. Every caller here is the signed-in person rather than the
// agent bearer (the default `as`), because a priority's margin draws who made each act and a
// bearer would name a session there.

/** `GET /api/v2/priorities`, every page: every live priority in rank order with the work under
 *  each, and the two faults the same read answers. */
export function listPriorities(
  query: Omit<Query<"/api/v2/priorities", "get">, "limit" | "offset"> = {},
  options: ApiOptions = {}
) {
  return getWholeList("/api/v2/priorities", { query }, byId, options);
}

/** `POST /api/v2/priorities`: writes one, last in the order; the server derives its id from the
 *  title, as the title's slug cut to `PRIORITY_ID_MAX` (200) characters at the end of a word when
 *  it is longer, and refuses a second write of that id with 409 PRIORITY_EXISTS. */
export function createPriority(
  input: Body<"/api/v2/priorities", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/priorities", { body: input }, options);
}

/** `PATCH /api/v2/priorities/{id}`: writes the attributes the body names, and nothing else. */
export function patchPriority(
  id: string,
  input: Body<"/api/v2/priorities/{id}", "patch">,
  options: ApiOptions = {}
) {
  return patch("/api/v2/priorities/{id}", { body: input, params: { id } }, options);
}

/** `DELETE /api/v2/priorities/{id}`: retires one by writing the state `gone`, which removes no
 *  row, so the priority still answers its history. */
export function endPriority(id: string, options: ApiOptions = {}) {
  return del("/api/v2/priorities/{id}", { body: {}, params: { id } }, options);
}

/** `GET /api/v2/priorities/{id}/acts`, every page: the priority's own acts, newest first - every
 *  write of its attributes and every relation an issue stated or retracted on it - which the
 *  margin of its page draws. */
export async function getPriorityHistory(id: string, options: ApiOptions = {}) {
  return (
    await getWholeList(
      "/api/v2/priorities/{id}/acts",
      { params: { id } },
      { how: "by key", key: actKey },
      options
    )
  ).items;
}

/** The viewer's Inbox rows, as the SPA's own `["inbox"]` query reads them: every open ask they
 *  can see, each with its thread and their own mark of it (`GET /api/v2/asks`, every page,
 *  `include=thread,mark`). */
export async function getInbox(options: ApiOptions = {}): Promise<InboxRow[]> {
  const asks = await getWholeList(
    "/api/v2/asks",
    { query: { include: ["thread", "mark"] } },
    byId,
    options
  );
  return asks.items as InboxRow[];
}

/** `GET /api/v2/search-results`: the palette's own read, so a row's `href` here is the path a
 *  reader lands on by clicking that hit. */
export function search(query: string, options: ApiOptions = {}) {
  return get("/api/v2/search-results", { query: { q: query } }, options);
}

/** `GET /api/v2/me/answers`: the caller's own answers and ask replies, newest first, one page. */
export function listMyAnswers(
  page: Query<"/api/v2/me/answers", "get"> = {},
  options: ApiOptions = {}
) {
  return get("/api/v2/me/answers", { query: page }, options);
}

/** `GET /api/v2/me/threads`: the Inbox's thread rows - the threads the caller wrote in where
 *  someone else has written since they last read it, and, with `kind` naming it, their one-off
 *  messages to an agent session holding a reply - newest reply first, every page of them; a query
 *  that names a `limit` or an `offset` reads that one page. An absent `kind` is the route's own
 *  default, `reply` alone; an absent `state` is `unread`. `inbox` is every row of the caller's
 *  Inbox, read or not, less what they have dismissed, and `dismissed` is what they dismissed out
 *  of it, newest dismissal first. */
export async function listMyReplies(
  page: Query<"/api/v2/me/threads", "get"> = {},
  options: ApiOptions = {}
) {
  return page.limit === undefined && page.offset === undefined
    ? await getWholeList(
        "/api/v2/me/threads",
        { query: page },
        { how: "by key", key: ({ thread_id }) => thread_id },
        options
      )
    : await get("/api/v2/me/threads", { query: page }, options);
}

/** `PATCH /api/v2/me/marks/thread/{id}`: move the caller's read mark on one thread forward. */
export function markThreadRead(threadId: string, readThrough: string, options: ApiOptions = {}) {
  return patch(
    "/api/v2/me/marks/{kind}/{id}",
    { body: { read_through: readThrough }, params: { id: threadId, kind: "thread" } },
    options
  );
}

/** `PATCH /api/v2/me/marks`: the Inbox's **Mark all read**, its **Dismiss** and, with
 *  `set.dismissed: false`, its **Move to Inbox** - by the marks a page drew (`items`), or under
 *  the list's own narrowing (`filter`) with what to set on every thread it narrows to, the request
 *  **Select all** sends. Answers how many marks it changed. */
export function patchMarks(body: Body<"/api/v2/me/marks", "patch">, options: ApiOptions = {}) {
  return patch("/api/v2/me/marks", { body }, options);
}

/** `PATCH /api/v2/me/marks/ask/{id}`: the caller's own snooze on an Inbox row, until
 *  `snoozedUntil` (RFC 3339, in the future). */
export function snoozeAsk(id: string, snoozedUntil: string, options: ApiOptions = {}) {
  return patch(
    "/api/v2/me/marks/{kind}/{id}",
    { body: { snoozed_until: snoozedUntil }, params: { id, kind: "ask" } },
    options
  );
}

/** The Agents page's rows: every live Envoy session merged with its Dispatch activity, every
 *  page of them. */
export async function listAgents(options: ApiOptions = {}) {
  return (
    await getWholeList(
      "/api/v2/agents",
      {},
      { how: "after", id: ({ session_id }) => session_id },
      options
    )
  ).items;
}

/** A session's conversation as the Agents page reads it: its exchanges in the server's order,
 *  every page of them. */
export async function listAgentMessages(sessionID: string, options: ApiOptions = {}) {
  return (
    await getWholeList(
      "/api/v2/agents/{session_id}/messages",
      { params: { session_id: sessionID } },
      byId,
      options
    )
  ).items;
}

/** What people wrote that Dispatch delivered to one session (`GET
 *  /api/v2/agents/{session_id}/answers`), every page: read from the events whose
 *  published_destinations hold the session's own topic, so an item is there once the outbox has
 *  recorded the batch that published it there. An item is its `kind` and its `id` once. */
export function listSessionAnswers(sessionID: string, options: ApiOptions = {}) {
  return getWholeListAt(
    DRIVER_INSTANT_READS.listSessionAnswers,
    { params: { session_id: sessionID } },
    ({ id, kind }) => `${kind}:${id}`,
    options
  );
}

export function createIssue(input: Body<"/api/v2/issues", "post">, options: ApiOptions = {}) {
  return post("/api/v2/issues", { body: input }, options);
}

export function createAsk(
  issue: string,
  input: Body<"/api/v2/issues/{key}/asks", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/issues/{key}/asks", { body: input, params: { key: issue } }, options);
}

/** What `POST /api/v2/issues/{key}/asks` answers: the ask as the write stored it, which is not a
 *  row of `listIssueAsks`. */
export type CreatedAsk = Result<"/api/v2/issues/{key}/asks", "post">;

/** Every ask on the issue, whatever its state (the route's default `state=all`), every page. */
export async function listIssueAsks(issue: string, options: ApiOptions = {}) {
  return (
    await getWholeListAt(
      DRIVER_INSTANT_READS.listIssueAsks,
      { params: { key: issue } },
      byId.key,
      options
    )
  ).items;
}

export function createProjectDocument(
  project: string,
  input: Body<"/api/v2/projects/{key}/artifacts", "post">,
  options: ApiOptions = {}
) {
  return post(
    "/api/v2/projects/{key}/artifacts",
    { body: input, params: { key: project } },
    options
  );
}

export function createIssueArtifact(
  issue: string,
  input: Body<"/api/v2/issues/{key}/artifacts", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/issues/{key}/artifacts", { body: input, params: { key: issue } }, options);
}

/** A file as the dashboard's file picker and paste send it. */
interface FileUpload {
  bytes: Uint8Array<ArrayBuffer>;
  contentType: string;
  name: string;
}

/** Posts `input` to the route `pattern` names, as `login`, as the multipart form the dashboard
 *  sends a file in. The route's path parameters and its answer are the generated document's, as
 *  `post`'s are; `request` sends JSON alone, so the form goes out as its own fetch. */
async function postFile<P extends PathsOf<"post">>(
  pattern: P,
  params: PathParams<Op<P, "post">> & object,
  input: FileUpload,
  login: string
): Promise<Answer<Op<P, "post">>> {
  const address = routeUrl(pattern, params);
  const form = new FormData();
  form.append("name", input.name);
  form.append("file", new Blob([input.bytes], { type: input.contentType }), input.name);
  const response = await fetch(new URL(address, baseUrl), {
    body: form,
    headers: await userHeaders(login),
    method: "POST",
  });
  if (!response.ok) {
    const text = await response.text();
    throw new Error(`upload ${input.name} to ${address} failed: ${response.status} ${text}`);
  }
  return (await response.json()) as Answer<Op<P, "post">>;
}

/** Uploads bytes as an issue artifact through the multipart form the file picker posts. The JSON
 *  body `createIssueArtifact` sends carries text only, so an image can only be seeded this way. */
export function uploadIssueFile(issue: string, input: FileUpload, login = "alice") {
  return postFile("/api/v2/issues/{key}/artifacts", { key: issue }, input, login);
}

/** Uploads bytes to an agent session's conversation through the multipart form a paste on the
 *  Agents page posts; answers the server's upload answer. */
export function uploadAgentFile(sessionID: string, input: FileUpload, login = "alice") {
  return postFile("/api/v2/agents/{session_id}/artifacts", { session_id: sessionID }, input, login);
}

/** Uploads `ONE_PIXEL_PNG` to an agent session's conversation as alice, named `name`, as a paste
 *  on the Agents page does; answers its slug. */
export async function uploadAgentPicture(sessionID: string, name: string): Promise<string> {
  const uploaded = await uploadAgentFile(sessionID, {
    bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
    contentType: "image/png",
    name,
  });
  return uploaded.artifact.slug;
}

/** `GET /api/v2/issues/{key}/artifacts`, every page: every artifact the issue holds, as the
 *  Documents tab's own `["artifacts", key]` read lists them, each with its role and its latest
 *  version. */
export async function listIssueArtifacts(issue: string, options: ApiOptions = {}) {
  return (
    await getWholeListAt(
      DRIVER_INSTANT_READS.listIssueArtifacts,
      { params: { key: issue } },
      byId.key,
      options
    )
  ).items;
}

/** `GET /api/v2/projects/{key}/artifacts?issue=none`, every page: the documents, files and images
 *  the project holds of its own, which no issue holds, each with its latest version. */
export async function listProjectArtifacts(project: string, options: ApiOptions = {}) {
  return (
    await getWholeListAt(
      DRIVER_INSTANT_READS.listProjectArtifacts,
      { params: { key: project }, query: { issue: "none" } },
      byId.key,
      options
    )
  ).items;
}

/** The one document a list of documents holds where a slug names it, which a slug names at most
 *  one of; `named` says what was read, and a list that holds none is the 404 the slug's own route
 *  answered. */
function theDocument<T>(answered: { items: T[] | null }, named: string): T {
  const [document] = answered.items ?? [];
  if (document === undefined) throw new Error(`${named} names no document`);
  return document;
}

/** The project document at `slug` (`GET /api/v2/projects/{key}/artifacts?issue=none&slug=`). */
export async function getProjectArtifact(project: string, slug: string, options: ApiOptions = {}) {
  return theDocument(
    await get(
      "/api/v2/projects/{key}/artifacts",
      { params: { key: project }, query: { issue: "none", slug } },
      options
    ),
    `project ${project}'s slug ${slug}`
  );
}

export function createArtifactAsk(
  artifactID: string,
  input: Body<"/api/v2/artifacts/{id}/asks", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/artifacts/{id}/asks", { body: input, params: { id: artifactID } }, options);
}

export function createArtifactComment(
  artifactID: string,
  input: Body<"/api/v2/artifacts/{id}/comments", "post">,
  options: ApiOptions = {}
) {
  return post(
    "/api/v2/artifacts/{id}/comments",
    { body: input, params: { id: artifactID } },
    options
  );
}

export async function listArtifactComments(artifactID: string, options: ApiOptions = {}) {
  return (
    await getWholeListAt(
      DRIVER_INSTANT_READS.listArtifactComments,
      { params: { id: artifactID } },
      byId.key,
      options
    )
  ).items;
}

export function editAsk(
  id: string,
  input: Body<"/api/v2/asks/{id}", "patch">,
  options: ApiOptions = {}
) {
  return patch("/api/v2/asks/{id}", { body: input, params: { id } }, options);
}

/** `PUT /api/v2/asks/{id}/state` to `answered`: the options picked and the text. */
export function answerAsk(
  id: string,
  input: Omit<AnswerAskStateInput, "state">,
  options: ApiOptions = {}
) {
  return put(
    "/api/v2/asks/{id}/state",
    { body: { ...input, state: "answered" }, params: { id } },
    options
  );
}

/** `PATCH /api/v2/asks/{id}` with `asked_of`: hands the open ask `id` to `login`, as alice does
 *  from its card. */
export async function handAskOn(id: string, login: string): Promise<void> {
  // The person it is handed to has signed in, which the route requires of them.
  await userHeaders(login);
  await patch("/api/v2/asks/{id}", { body: { asked_of: login }, params: { id } });
}

/** A person declining to answer an ask, with the note they leave (c-decisions): `PUT
 *  /api/v2/asks/{id}/state` to `declined`. */
export function declineAsk(
  id: string,
  input: Omit<DeclineAskStateInput, "state">,
  options: ApiOptions = {}
) {
  return put(
    "/api/v2/asks/{id}/state",
    { body: { ...input, state: "declined" }, params: { id } },
    options
  );
}

/** A person keeping one decision as its text reads now (`getIssueDecisions`'s `text_sha256`), its
 *  state to `kept`: through the document the decisions read names for it (`entry.document`),
 *  `PUT /api/v2/artifacts/{id}/decisions/{block_id}/state`, which keeps the decision that document
 *  holds at the block, or, given no document, through the issue,
 *  `PUT /api/v2/issues/{key}/decisions/{block_id}/state`, which keeps the decision at that block of
 *  the oldest of the issue's documents that holds one. */
export function keepDecision(
  issue: string,
  block: string,
  textSha256: string,
  document: string | undefined,
  options: ApiOptions = {}
) {
  const body = { state: "kept", text_sha256: textSha256 } as const;
  return document === undefined
    ? put(
        "/api/v2/issues/{key}/decisions/{block_id}/state",
        { body, params: { block_id: block, key: issue } },
        options
      )
    : put(
        "/api/v2/artifacts/{id}/decisions/{block_id}/state",
        { body, params: { block_id: block, id: document } },
        options
      );
}

/** `DELETE /api/v2/comments/{id}`: the comment's author withdraws it. The row keeps its place in
 *  its thread, its body is cleared, and every read of it carries `deleted_at` and `deleted_by`. */
export function deleteComment(id: string, options: ApiOptions = {}) {
  return del("/api/v2/comments/{id}", { body: {}, params: { id } }, options);
}

/** `GET /api/v2/comments/{id}/corrections`, every page: every body an edit or a delete of the
 *  comment replaced, newest first, each with the actor that replaced it and the time, beside the
 *  deletion mark. */
export function getCommentHistory(id: string, options: ApiOptions = {}) {
  return getWholeListAt(
    DRIVER_INSTANT_READS.getCommentHistory,
    { params: { id } },
    ({ id }) => String(id),
    options
  );
}

/** `PUT /api/v2/asks/{id}/state` to `resolved`: the ask closed with the reason it needs no
 *  answer. */
export function resolveAsk(
  id: string,
  input: Omit<ResolveAskStateInput, "state">,
  options: ApiOptions = {}
) {
  return put(
    "/api/v2/asks/{id}/state",
    { body: { ...input, state: "resolved" }, params: { id } },
    options
  );
}

/** `PUT /api/v2/asks/{id}/state` to `retracted`: the asker takes the question back, with the
 *  reason. */
export function retractAsk(
  id: string,
  input: Omit<ResolveAskStateInput, "state">,
  options: ApiOptions = {}
) {
  return put(
    "/api/v2/asks/{id}/state",
    { body: { ...input, state: "retracted" }, params: { id } },
    options
  );
}

export function createComment(
  issue: string,
  input: Body<"/api/v2/issues/{key}/comments", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/issues/{key}/comments", { body: input, params: { key: issue } }, options);
}

/** `PUT /api/v2/comments/{id}/state` to `accepted`: the suggestion applied to its document. */
export function acceptSuggestion(id: string, options: ApiOptions = {}) {
  return put(
    "/api/v2/comments/{id}/state",
    { body: { state: "accepted" }, params: { id } },
    options
  );
}

/** `PUT /api/v2/comments/{id}/state` to `rejected`: the suggestion closed unapplied. */
export function rejectSuggestion(id: string, options: ApiOptions = {}) {
  return put(
    "/api/v2/comments/{id}/state",
    { body: { state: "rejected" }, params: { id } },
    options
  );
}

/** `PUT /api/v2/comments/{id}/state` to `resolved`. */
export function resolveComment(id: string, options: ApiOptions = {}) {
  return put(
    "/api/v2/comments/{id}/state",
    { body: { state: "resolved" }, params: { id } },
    options
  );
}

export function editComment(
  id: string,
  input: Body<"/api/v2/comments/{id}", "patch">,
  options: ApiOptions = {}
) {
  return patch("/api/v2/comments/{id}", { body: input, params: { id } }, options);
}

/** Every comment of the issue, or of one of its documents, every page, each page at the route's
 *  largest limit so that a seeded conversation of hundreds is a few reads. */
export async function listComments(
  issue: string,
  artifact: string | undefined = undefined,
  options: ApiOptions = {}
) {
  return (
    await getWholeListAt(
      DRIVER_INSTANT_READS.listComments,
      {
        params: { key: issue },
        query: { limit: 200, ...(artifact === undefined ? {} : { artifact }) },
      },
      byId.key,
      options
    )
  ).items;
}

/** One comment and its reply chain, as the server holds them now: its anchor's quote included. */
export function getComment(id: string, options: ApiOptions = {}) {
  return get("/api/v2/comments/{id}", { params: { id } }, options);
}

/** `GET /api/v2/comments/{id}?include=blocks`: the comment with its current blocks in body order,
 *  each with its span in the stored body and its revision. */
export function getCommentBlocks(id: string, options: ApiOptions = {}) {
  return get("/api/v2/comments/{id}", { params: { id }, query: { include: ["blocks"] } }, options);
}

/** A reply to comment `comment` of `issue` that answers its block `block` (`b2`): `reply_to`
 *  with `reply_to_block`. */
export function replyToCommentBlock(
  issue: string,
  comment: string,
  block: string,
  input: Omit<Body<"/api/v2/issues/{key}/comments", "post">, "reply_to" | "reply_to_block">,
  options: ApiOptions = {}
) {
  return createComment(issue, { ...input, reply_to: comment, reply_to_block: block }, options);
}

/** One ask with its thread - replies, rewordings, answers, followers, claimant and route
 *  (`include=thread`). */
export async function getAsk(id: string, options: ApiOptions = {}): Promise<AskWithThread> {
  return (await get(
    "/api/v2/asks/{id}",
    { params: { id }, query: { include: ["thread"] } },
    options
  )) as AskWithThread;
}

/** The sessions following an ask, as its thread names them. */
export async function listAskFollowers(id: string, options: ApiOptions = {}) {
  return (await getAsk(id, options)).thread.followers ?? [];
}

/** A session follows an ask: the bearer body names the session, which must equal the path. */
export function followAsk(id: string, sessionID: string, actor: Actor) {
  return put(
    "/api/v2/asks/{id}/followers/{session_id}",
    { body: {}, params: { id, session_id: sessionID } },
    { actor, as: "agent" }
  );
}

/** `options` with `Dispatch-Asks: 1` (`DISPATCH_ASKS_HEADER`), which every reader of this build
 *  that reads a text route's `asks` sends, the dashboard and `dispatch doc-read` among them: the
 *  route then serves markdown with none of an ask block's server-owned attributes, and each
 *  ask's state and answer in `asks`. A request without it is served the form kept for one release
 *  for the readers of the release before. */
function asTheDashboardReadsIt(options: ApiOptions): ApiOptions {
  return { ...options, headers: { ...options.headers, [DISPATCH_ASKS_HEADER]: "1" } };
}

/** The document's current canonical markdown, as the server's live room holds it
 *  (`include=text`), read as the dashboard reads it (`asTheDashboardReadsIt`). */
export async function getArtifactText(id: string, options: ApiOptions = {}): Promise<ArtifactText> {
  return (await get(
    "/api/v2/artifacts/{id}",
    { params: { id }, query: { include: ["text"] } },
    asTheDashboardReadsIt(options)
  )) as ArtifactText;
}

/** The base an upload replacing the document names: the token its live read answers, in the shape
 *  `CreateArtifactInput.precondition` takes. An upload over a document the owner already holds
 *  says which text it replaces, and the server checks it under the write's own lock. */
export async function documentBase(
  id: string,
  options: ApiOptions = {}
): Promise<{ readonly document: string }> {
  const { token } = await getArtifactText(id, options);
  if (token === undefined) {
    throw new Error(`document ${id} answers no document token`);
  }
  return { document: token };
}

/** `POST /api/v2/markdown-round-trips`: the markdown Dispatch would store for `input.markdown`,
 *  asked as an agent asks it, the most permissive replacement's answer unless `new_document` asks
 *  for a new document's refusals. It writes nothing. */
export function markdownRoundTrip(
  input: Body<"/api/v2/markdown-round-trips", "post">,
  options: ApiOptions = { as: "agent" }
) {
  return post("/api/v2/markdown-round-trips", { body: input }, options);
}

/** `GET /api/v2/asks?source=artifact:<id>`, every page: each question block a document's latest
 *  version declares, with the ask the server settled for it and that ask's address, which is what
 *  a `#id` in a text of that document's scope names. */
export function getDocumentQuestions(artifactID: string, options: ApiOptions = {}) {
  return getWholeList(
    "/api/v2/asks",
    { query: { source: `artifact:${artifactID}` } },
    { how: "by key", key: questionKey },
    options
  );
}

/** The blocks of the document's current version, each with the span of markdown it covers
 *  (`include=blocks`). */
export async function getArtifactBlocks(id: string, options: ApiOptions = {}) {
  const document = await get(
    "/api/v2/artifacts/{id}",
    { params: { id }, query: { include: ["blocks"] } },
    options
  );
  return document.blocks ?? [];
}

/** The same markdown by the issue's slug,
 *  `GET /api/v2/issues/{key}/artifacts?slug=&include=text`, read as the dashboard reads it
 *  (`asTheDashboardReadsIt`). */
export async function getIssueArtifactText(
  issue: string,
  slug: string,
  options: ApiOptions = {}
): Promise<ArtifactText> {
  return theDocument(
    await get(
      "/api/v2/issues/{key}/artifacts",
      { params: { key: issue }, query: { include: ["text"], slug } },
      asTheDashboardReadsIt(options)
    ),
    `issue ${issue}'s slug ${slug}`
  ) as ArtifactText;
}

export function getArtifact(id: string, options: ApiOptions = {}) {
  return get("/api/v2/artifacts/{id}", { params: { id } }, options);
}

/** `PATCH /api/v2/artifacts/{id}`: corrects a document's name, under an `Idempotency-Key` of its
 *  own unless `options` names one. Its slug, and so every reference to it, stays the one its
 *  first name gave it, so a document whose address is short can be named at any length. The route
 *  takes a person's credential alone. */
export function renameArtifact(
  id: string,
  input: Body<"/api/v2/artifacts/{id}", "patch">,
  options: ApiOptions = {}
) {
  return patch(
    "/api/v2/artifacts/{id}",
    { body: input, params: { id } },
    { idempotencyKey: crypto.randomUUID(), ...options }
  );
}

/** The document's versions, oldest first, every page (`GET /api/v2/artifacts/{id}/versions`). */
export async function listArtifactVersions(id: string, options: ApiOptions = {}) {
  return (
    await getWholeList(
      "/api/v2/artifacts/{id}/versions",
      { params: { id } },
      { how: "fixed" },
      options
    )
  ).items;
}

/** The number of the newest version of the document `id` (`latest_version`); it throws where the
 *  document holds none. */
export async function latestVersion(id: string): Promise<number> {
  const artifact = await getArtifact(id);
  if (artifact.latest_version === null) throw new Error(`document ${id} has no version`);
  return artifact.latest_version;
}

/**
 * `POST /api/v2/artifacts/{id}/approval-requests`: the request that asks a person to approve the
 * document's latest settled version, with an optional summary of what they are approving.
 *
 * `include_verification` asks for the issue's Verification document beside that document, each at
 * its own current settled version, so one card names both. The route takes it only on the issue's
 * primary document - its spec - and refuses it on any other with `409 NOT_SPEC_DOCUMENT`, and only
 * where that issue holds a `verification.md` with a settled version, refusing an issue that holds
 * none with `409 NO_VERIFICATION_DOCUMENT`.
 */
export function requestApproval(
  id: string,
  input: Body<"/api/v2/artifacts/{id}/approval-requests", "post"> = {},
  options: ApiOptions = {}
) {
  return post("/api/v2/artifacts/{id}/approval-requests", { body: input, params: { id } }, options);
}

/** What `POST /api/v2/artifacts/{id}/approval-requests` answers. */
export type ApprovalRequested = Result<"/api/v2/artifacts/{id}/approval-requests", "post">;

/** That answer with the ask the request opened, for a row that reads the ask: the route answers
 *  `ask: null` where the version it names is already approved, so it opened none, and a row that
 *  goes on to read the ask would otherwise read null. */
export function withOpenedAsk(
  requested: ApprovalRequested
): ApprovalRequested & { ask: NonNullable<ApprovalRequested["ask"]> } {
  const ask = requested.ask;
  if (ask === null) {
    throw new Error(
      `the approval request on ${requested.artifact_id} version ${requested.version} opened no ask`
    );
  }
  return { ...requested, ask };
}

/** `POST /api/v2/artifacts/{id}/plan-reviews`: the plan review's approval of one plan version,
 *  which is the only way a plan is approved. */
export function createPlanReview(
  id: string,
  version: number,
  options: ApiOptions = { as: "agent" }
) {
  return post(
    "/api/v2/artifacts/{id}/plan-reviews",
    { body: { version }, params: { id } },
    options
  );
}

/** Reviews the document's latest settled version as a person does from its header, with no
 *  approval request needed: Approve, or Request changes with a reason. */
export function reviewArtifact(
  id: string,
  input: Body<"/api/v2/artifacts/{id}/reviews", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/artifacts/{id}/reviews", { body: input, params: { id } }, options);
}

export function createNamedVersion(id: string, summary: string, options: ApiOptions = {}) {
  return post("/api/v2/artifacts/{id}/versions", { body: { summary }, params: { id } }, options);
}

export function getArtifactVersion(id: string, version: number, options: ApiOptions = {}) {
  return get(
    "/api/v2/artifacts/{id}/versions/{number}",
    { params: { id, number: String(version) } },
    options
  );
}

export function editArtifact(
  id: string,
  input: Body<"/api/v2/artifacts/{id}/edits", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/artifacts/{id}/edits", { body: input, params: { id } }, options);
}

/** `PUT /api/v2/issues/{key}/claim`: the claimant is the caller itself, so `options.actor`
 *  (the session a bearer names, as on every other write) is the holder recorded. */
export function claimIssue(issue: string, options: ApiOptions = {}) {
  return put("/api/v2/issues/{key}/claim", { body: {}, params: { key: issue } }, options);
}

/** `DELETE /api/v2/issues/{key}/claim`: the holder, `options.actor` with the agent bearer, gives
 *  the issue up. */
export function releaseClaim(issue: string, options: ApiOptions = {}) {
  return del("/api/v2/issues/{key}/claim", { body: {}, params: { key: issue } }, options);
}

export function createMessage(
  issue: string,
  input: Body<"/api/v2/issues/{key}/messages", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/issues/{key}/messages", { body: input, params: { key: issue } }, options);
}

/** Sends one message to a session as a human; `options.idempotencyKey` keys it. */
export function createAgentMessage(
  sessionID: string,
  input: Body<"/api/v2/agents/{session_id}/messages", "post">,
  options: ApiOptions = {}
) {
  return post(
    "/api/v2/agents/{session_id}/messages",
    { body: input, params: { session_id: sessionID } },
    options
  );
}

/** Sends one broadcast as a human; `options.idempotencyKey` keys it, as a row that repeats a
 *  request the page made does. */
export function createBroadcast(
  input: Body<"/api/v2/broadcasts", "post">,
  options: ApiOptions = {}
) {
  return post("/api/v2/broadcasts", { body: input }, options);
}

export async function listBroadcasts(options: ApiOptions = {}) {
  return (await getWholeList("/api/v2/broadcasts", {}, byId, options)).items;
}

export function getBroadcast(id: string, options: ApiOptions = {}) {
  return get("/api/v2/broadcasts/{id}", { params: { id } }, options);
}

/** `GET /api/v2/issues/{key}/messages`, every page: every root message of the issue, oldest
 *  first, each with its replies, as the Conversation reads them. */
export async function listIssueMessages(issue: string, options: ApiOptions = {}) {
  return (
    await getWholeListAt(
      DRIVER_INSTANT_READS.listIssueMessages,
      { params: { key: issue } },
      byId.key,
      options
    )
  ).items;
}

/** One message with its replies and its deliveries. */
export function getMessage(messageID: string, options: ApiOptions = {}) {
  return get("/api/v2/messages/{id}", { params: { id: messageID } }, options);
}

/** `PATCH /api/v2/messages/{id}`: the author of an issue message replaces its body. Every read
 *  of the message then carries `edited_at`. */
export function editMessage(
  id: string,
  input: Body<"/api/v2/messages/{id}", "patch">,
  options: ApiOptions = {}
) {
  return patch("/api/v2/messages/{id}", { body: input, params: { id } }, options);
}

/** `DELETE /api/v2/messages/{id}`: the author of an issue message withdraws it. The row keeps
 *  its place in its thread, its body is cleared, and every read carries `deleted_at` and
 *  `deleted_by`. */
export function deleteMessage(id: string, options: ApiOptions = {}) {
  return del("/api/v2/messages/{id}", { body: {}, params: { id } }, options);
}

/** `GET /api/v2/messages/{id}/corrections`, every page: every body an edit or a delete of the
 *  message replaced, newest first, each with the actor that replaced it and the time, beside the
 *  deletion mark. */
export function getMessageHistory(id: string, options: ApiOptions = {}) {
  return getWholeListAt(
    DRIVER_INSTANT_READS.getMessageHistory,
    { params: { id } },
    ({ id }) => String(id),
    options
  );
}

/** `GET /api/v2/messages/{id}?include=blocks`: the message with its blocks in body order, each
 *  with its span in the stored body. */
export function getMessageBlocks(id: string, options: ApiOptions = {}) {
  return get("/api/v2/messages/{id}", { params: { id }, query: { include: ["blocks"] } }, options);
}

/** A reply to message `message` of `issue` that answers its block `block` (`b2`): `in_reply_to`
 *  with `in_reply_to_block`. */
export function replyToMessageBlock(
  issue: string,
  message: string,
  block: string,
  input: Omit<Body<"/api/v2/issues/{key}/messages", "post">, "in_reply_to" | "in_reply_to_block">,
  options: ApiOptions = {}
) {
  return createMessage(
    issue,
    { ...input, in_reply_to: message, in_reply_to_block: block },
    options
  );
}

/** A session answers a targeted message's delivery. `followUp` is `dispatch message`'s
 *  `?follow_up=true`: once the attempt is answered, other text posts as a follow-up instead of
 *  handing back the stored reply. */
export function replyToMessageDelivery(
  messageID: string,
  input: Body<"/api/v2/messages/{id}/replies", "post">,
  actor: Actor,
  { followUp = false }: { followUp?: boolean } = {}
) {
  return post(
    "/api/v2/messages/{id}/replies",
    { body: input, params: { id: messageID }, query: followUp ? { follow_up: true } : {} },
    { actor, as: "agent" }
  );
}

/** `PUT /api/v2/messages/{id}/deliveries/{attempt}/state` to `accepted`: the session an attempt
 *  went to records that it took the message as a turn of its own live conversation. The Inbox
 *  lists no Agent row for such a message, however the session replies to it (`myAgentRows`). */
export function acceptAgentDelivery(messageID: string, attempt: number, actor: Actor) {
  return put(
    "/api/v2/messages/{id}/deliveries/{attempt}/state",
    { body: { state: "accepted" }, params: { attempt: String(attempt), id: messageID } },
    { actor, as: "agent" }
  );
}

/** A session answers a mention delivered to it, the way the callback path does. */
export function replyToCommentDelivery(
  commentID: string,
  input: Body<"/api/v2/comments/{id}/replies", "post">,
  actor: Actor
) {
  return post(
    "/api/v2/comments/{id}/replies",
    { body: input, params: { id: commentID } },
    { actor, as: "agent" }
  );
}

/** A session records the next version of `phase`'s handoff on the issue, as `dispatch
 *  handoff-write` does: under the agent bearer, naming itself in `actor`. `body` is sent as the
 *  one JSON object's text the server stores verbatim: an object as `JSON.stringify` writes it,
 *  and a string as itself, for a body the runner's own `JSON.stringify` cannot write, such as
 *  one nested deeper than its call stack reaches. */
export function createHandoff(
  issue: string,
  phase: string,
  body: object | string,
  actor: Actor = seedActor
) {
  return post(
    "/api/v2/issues/{key}/handoffs",
    {
      body: { body: typeof body === "string" ? body : JSON.stringify(body), phase },
      params: { key: issue },
    },
    { actor, as: "agent" }
  );
}

/** `GET /api/v2/issues/{key}/handoffs?include=body`, every page: every handoff record of the
 *  issue, newest first, each with the body Dispatch stores (the exact text its writer sent). The
 *  route answers the body only as `include` asks for it, so this read names the answer it makes
 *  present (`HandoffWithBody`). */
export async function listHandoffs(issue: string, options: ApiOptions = {}) {
  const handoffs = await getWholeList(
    "/api/v2/issues/{key}/handoffs",
    { params: { key: issue }, query: { include: ["body"] } },
    byId,
    options
  );
  return handoffs.items as HandoffWithBody[];
}

/** The actor the Legion daemon of `issue`'s project writes as: the session
 *  `legion-daemon:<PROJECT>`, `<PROJECT>` the key up to its first `-`, the server's own rule
 *  (`legionDaemonSessionOf`, `packages/envoy/internal/dispatch/api/issue_role_holders.go`). */
function legionDaemonOf(issue: string): Actor {
  return { id: `legion-daemon:${issue.slice(0, issue.indexOf("-"))}`, kind: "session" };
}

/** The person's marks of one kind, every page of them, by the id each names: an issue's key, a
 *  session's id. */
async function marksOf(
  kind: MarkV2["kind"],
  options: ApiOptions
): Promise<Readonly<Record<string, MarkV2>>> {
  const marks = await getWholeList("/api/v2/me/marks", { query: { kind } }, byMark, options);
  return Object.fromEntries(marks.items.map((mark) => [mark.id, mark]));
}

/** The Legion daemon of `issue`'s project writes one run of a step, as its outbox does: under the
 *  agent bearer, naming the session `legion-daemon:<PROJECT>`, the one writer the route admits
 *  for that project's issues, under an `Idempotency-Key` of its own. A field the record already
 *  holds is kept, so a start and an end may arrive in either order. */
export function putStep(
  issue: string,
  id: string,
  input: Body<"/api/v2/issues/{key}/steps/{id}", "put">
) {
  return put(
    "/api/v2/issues/{key}/steps/{id}",
    { body: input, params: { id, key: issue } },
    { actor: legionDaemonOf(issue), as: "agent", idempotencyKey: crypto.randomUUID() }
  );
}

/** `PUT /api/v2/issues/{key}/role-holder-set`: the session that holds each Legion role of `key`,
 *  the issue's whole set, published as the Legion daemon of its project publishes it - over the
 *  agent bearer, naming the session `legion-daemon:<PROJECT>`. The harness runs the server
 *  without `DISPATCH_LEGION_STATUS_SCOPE`, so the shared bearer may name that session in the
 *  body, and a project of the harness has `proven_sessions` off, so the session it names is taken
 *  at its word (the route's comment in `issue_role_holders.go`). The server reads the set where a
 *  role decides a write, such as the architect of a P0 issue filing a child under it with no p0,
 *  and for the role a recorded result stores: the role its recording session holds on the
 *  issue. */
export function putIssueRoleHolders(
  key: string,
  holders: NonNullable<Body<"/api/v2/issues/{key}/role-holder-set", "put">["holders"]>
) {
  return put(
    "/api/v2/issues/{key}/role-holder-set",
    { body: { holders }, params: { key } },
    { actor: legionDaemonOf(key), as: "agent" }
  );
}

/** The signed-in human's own per-agent conversation state, as another of their devices sets it
 *  (`PATCH /api/v2/me/marks/agent/{session_id}`). */
export function putAgentState(
  sessionID: string,
  input: AgentMarkV2Input,
  options: ApiOptions = {}
) {
  return patch(
    "/api/v2/me/marks/{kind}/{id}",
    { body: input, params: { id: sessionID, kind: "agent" } },
    options
  );
}

/** The signed-in human's own conversation state with every session, unread counts included
 *  (`GET /api/v2/me/marks?kind=agent`), by session id. */
export function getAgentStates(options: ApiOptions = {}) {
  return marksOf("agent", options);
}

/** The caller's last read version of a document (`PATCH /api/v2/me/marks/document/{id}`), the
 *  write the Spec tab makes when it shows that version (`useSpecMarks`). */
export function putDocumentRead(id: string, version: number, options: ApiOptions = {}) {
  return patch(
    "/api/v2/me/marks/{kind}/{id}",
    { body: { read_version: version }, params: { id, kind: "document" } },
    options
  );
}

/** The signed-in human's own state of one issue (`PATCH /api/v2/me/marks/issue/{key}`): its pin,
 *  its read mark and its pinned items. */
export function putIssueState(key: string, input: IssueMarkV2Input, options: ApiOptions = {}) {
  return patch(
    "/api/v2/me/marks/{kind}/{id}",
    { body: input, params: { id: key, kind: "issue" } },
    options
  );
}

/** `login`'s own state on every issue (`GET /api/v2/me/marks?kind=issue`), by issue key: each
 *  issue's pin, its read mark and its pinned items, as the page reads them. */
export function getMyState(login = "alice") {
  return marksOf("issue", { login });
}

/**
 * Forces every open live socket on the server closed, as if it had restarted.
 * Test-only endpoint (mounted when DISPATCH_TEST_HOOKS=1, see run-server.sh) that
 * proves the page resumes every subscription after an unplanned gap, on demand.
 */
export function disconnectLiveSockets(options: ApiOptions = {}) {
  return post("/api/v2/_test/live/disconnect", {}, { as: "agent", ...options });
}

/** Forces every open live socket closed with 4001, as its bounded age does. */
export function rotateLiveSockets(options: ApiOptions = {}) {
  return post("/api/v2/_test/live/rotate", {}, { as: "agent", ...options });
}

/**
 * Closes every live document on the server and waits for the settlements in flight, leaving it
 * able to load documents again. Test-only endpoint (mounted when DISPATCH_TEST_HOOKS=1, see
 * run-server.sh) that resetDatabase uses so its TRUNCATE cannot cross lock order with a
 * settlement still running from the scenario before it.
 */
export function quiesceDocuments(options: ApiOptions = {}) {
  return post("/api/v2/_test/artifacts/quiesce", {}, { as: "agent", ...options });
}

/**
 * Makes every keyed `method` request to `path` (the exact request path) take `delayMs` longer on
 * the server: once Dispatch has claimed its key, the run waits that long on the handler's own
 * context before the handler runs, so a write Dispatch is slow to finish is slow server-side
 * rather than held in the browser; a context that ends during the wait answers
 * `503 SLOW_WRITE_CUT_OFF` and the handler never runs. Each call replaces the delay for that
 * method and path, and `delayMs` 0 removes it. Test-only endpoint (mounted when
 * DISPATCH_TEST_HOOKS=1, see run-server.sh), called as a person: its body takes no `actor`.
 */
export function slowWrites(
  method: "PATCH" | "POST",
  path: string,
  delayMs: number,
  options: ApiOptions = {}
) {
  return post("/api/v2/_test/writes/slow", { body: { delay_ms: delayMs, method, path } }, options);
}

/**
 * `GET /api/v2/_test/messages/queued`: every targeted message the server queued itself for a
 * session that neither the listener's registry nor its known-session store held, oldest first,
 * each as the envelope that session's agent subject would hold. Test-only endpoint (mounted when
 * DISPATCH_TEST_HOOKS=1, see run-server.sh): the harness runs Dispatch with NATS disabled, so the
 * server keeps them in its own memory rather than on a stream, and keeps them for its whole life -
 * a database reset does not clear them, so a row reads its own message's (`queuedEnvelopesOf`).
 */
export function listQueuedMessages(options: ApiOptions = {}) {
  return get("/api/v2/_test/messages/queued", {}, options);
}

/** The envelopes the server queued for the message `messageId` (`listQueuedMessages`), oldest
 *  first: those whose dedupe key, `agent.<session>.<message id>:<mode>`, names it. The rows before
 *  a row share what the server queued, so this is what a row compares with its own message. */
export async function queuedEnvelopesOf(messageId: string, options: ApiOptions = {}) {
  return ((await listQueuedMessages(options)).queued ?? []).filter((envelope) =>
    envelope.dedupe_key.includes(messageId)
  );
}

/** Adds `repo`'s `.dispatch/architecture` on `branch` as one of `project`'s sources, or moves that
 *  source to `branch` (the fake GitHub serves it). */
export function putArchitectureSource(
  project: string,
  input: { branch: string; repo: string },
  options: ApiOptions = {}
) {
  return put(
    "/api/v2/projects/{key}/architecture-sources/{owner}/{repo}",
    { body: { branch: input.branch }, params: { key: project, ...repoParams(input.repo) } },
    options
  );
}

/** Moves the person a project's unowned new issues fall to, and whom a question on an issue
 *  nobody holds reaches (`PATCH /api/v2/projects/{key}` with `default_assignee`). A project
 *  always names somebody: an assignee that is blank is refused `400 INVALID_PROJECT`, so nothing
 *  here clears a default. */
export function putProjectDefaultAssignee(
  project: string,
  assignee: string,
  options: ApiOptions = {}
) {
  return patch(
    "/api/v2/projects/{key}",
    { body: { default_assignee: assignee }, params: { key: project } },
    options
  );
}

/** Every project with the person it defaults to, as the Settings page reads them
 *  (`GET /api/v2/projects?include=default_assignee`, every page): each project names somebody,
 *  so none is left out. */
export async function listProjectDefaultAssignees(options: ApiOptions = {}) {
  return (
    await getWholeList(
      "/api/v2/projects",
      { query: { include: ["default_assignee"] } },
      { how: "by key", key: ({ key }) => key },
      options
    )
  ).items;
}

/** Imports `project`'s source `repo` now (`POST /api/v2/projects/{key}/architecture-syncs`
 *  naming that one repository), answering the source as the sync left it: a rejected model
 *  answers 200 with the reason in `last_error`. */
export async function syncArchitectureSource(
  project: string,
  repo: string,
  options: ApiOptions = {}
) {
  const synced = await post(
    "/api/v2/projects/{key}/architecture-syncs",
    { body: { repos: [repo] }, params: { key: project } },
    options
  );
  const source = synced.items?.find((item) => item.repo === repo);
  if (source === undefined) throw new Error(`the sync of ${project} answered no source ${repo}`);
  return source;
}

export function getArchitecture(project: string, options: ApiOptions = {}) {
  return get("/api/v2/projects/{key}/architecture", { params: { key: project } }, options);
}

/** Retry one comment mention's delivery, the endpoint the "Mention deliveries" Retry posts to. */
export function retryCommentDelivery(
  comment: string,
  input: Body<"/api/v2/comments/{id}/deliveries", "post">,
  options: ApiOptions = {}
) {
  return post(
    "/api/v2/comments/{id}/deliveries",
    { body: input, params: { id: comment } },
    options
  );
}

/**
 * Test-only endpoint (mounted when DISPATCH_TEST_HOOKS=1, see run-server.sh): publishes one
 * frame to whoever is watching a session's conversation, or, with `as: "replay"`, sets what
 * that session answers a viewer's replay request with. The harness runs Dispatch with NATS
 * disabled, so there is no bus and no live session for a browser test of the conversation view
 * to take frames from.
 */
/** Whether a session answers the relay's replay request at all, with no history behind it: a
 *  live session that has produced nothing (true), or one whose plugin predates the live view or
 *  is no longer running (false). */
export function setAgentStreamResponder(
  sessionID: string,
  responding: boolean,
  options: ApiOptions = {}
) {
  return post(
    "/api/v2/_test/agents/{session_id}/stream/publish",
    { body: { responding }, params: { session_id: sessionID }, query: { as: "responder" } },
    options
  );
}

export function publishAgentStreamFrame(
  sessionID: string,
  frame: Record<string, unknown>,
  as: "frame" | "replay" | "drop" = "frame",
  options: ApiOptions = {}
) {
  return post(
    "/api/v2/_test/agents/{session_id}/stream/publish",
    { body: frame, params: { session_id: sessionID }, query: as === "frame" ? {} : { as } },
    options
  );
}

/** Ends every open agent viewer for a session. The page resubscribes its dropped view on the live
 * socket, which asks the session for its replay again and rebuilds the transcript: this is how a
 * test gets a second replay into a page that is already open, which a published frame alone
 * cannot do. */
export function dropAgentStreamViewers(sessionID: string, options: ApiOptions = {}) {
  return publishAgentStreamFrame(sessionID, {}, "drop", options);
}

/** A frame's own JSON beside its prose: the kind, the sequence, the version, and the message's
 *  id, role, time, streaming flag and part type. Measured on the frames below, rounded up, so
 *  the prose they carry is sized to leave room for it. */
const AGENT_STREAM_FRAME_BYTES = 192;

/** `chars` characters of plain prose beginning with `Turn <index>: `, so the turn a check is
 *  looking at names itself. */
function agentStreamTurnText(index: number, chars: number): string {
  const opening = `Turn ${index}: `;
  const sentence = "the relay carries this turn to the viewer. ";
  const repeats = Math.ceil((chars - opening.length) / sentence.length);
  return (opening + sentence.repeat(repeats)).slice(0, chars);
}

/**
 * One session's conversation at the stream's limit, as the session answers a viewer's replay
 * request with it: `AGENT_STREAM_LIMITS.historyMessages` turns, alternating the person's and the
 * session's, whose prose together fills `AGENT_STREAM_LIMITS.historyBytes`
 * (`packages/contracts/src/agent-stream.ts`). Both caps are the publisher's own, so this is the
 * heaviest transcript a live view can ever be handed, which is what a check of what an open view
 * costs needs behind every session it opens (INFRA-812).
 */
export function agentStreamConversationAtLimit(sessionID: string): Record<string, unknown> {
  const chars =
    Math.floor(AGENT_STREAM_LIMITS.historyBytes / AGENT_STREAM_LIMITS.historyMessages) -
    AGENT_STREAM_FRAME_BYTES;
  const frames = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) => ({
    kind: "message",
    message: {
      at: 1_000 + index * 1_000,
      id: `m${index}`,
      parts: [{ text: agentStreamTurnText(index, chars), type: "text" }],
      role: index % 2 === 0 ? "user" : "assistant",
      streaming: false,
    },
    seq: index + 1,
    v: 1,
  }));
  return { frames, session_id: sessionID, v: 1 };
}

/** Gives every one of `sessionIDs` a conversation at the stream's limit: what each session
 *  answers the next viewer's replay request with, seeded before any view is opened. Answering a
 *  replay at all makes a session a responder, as a running session with a streaming plugin is,
 *  so no `setAgentStreamResponder` is needed beside it. */
export async function seedAgentStreamConversations(
  sessionIDs: readonly string[],
  options: ApiOptions = {}
): Promise<void> {
  await Promise.all(
    sessionIDs.map((sessionID) =>
      publishAgentStreamFrame(
        sessionID,
        agentStreamConversationAtLimit(sessionID),
        "replay",
        options
      )
    )
  );
}
